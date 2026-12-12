package channels

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"html"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"flowops-ai/internal/models"
	"flowops-ai/internal/security"
	"golang.org/x/text/encoding/htmlindex"
)

func runEmail(ctx context.Context, cfg Config, ingest IngestFunc, logger interface {
	Info(string, ...any)
	Error(string, ...any)
}) {
	ctx = security.WithTenantID(ctx, cfg.TenantID)
	cfg.updateStatus("email", "starting", "")
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		if err := pollEmail(ctx, cfg, ingest, logger); err != nil && ctx.Err() == nil {
			cfg.updateStatus("email", "error", localizeEmailError("IMAP", err).Error())
			logger.Error("email polling failed", "error", err.Error())
		} else if ctx.Err() == nil {
			cfg.updateStatus("email", "connected", "")
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

type imapSession struct {
	conn    net.Conn
	reader  *bufio.Reader
	next    int
	cleanup func()
}

func connectIMAP(ctx context.Context, address string) (*imapSession, error) {
	conn, cleanup, err := dialIMAP(ctx, address)
	if err != nil {
		return nil, err
	}
	session := &imapSession{conn: conn, reader: bufio.NewReader(conn), next: 1, cleanup: cleanup}
	if _, err := readIMAPLine(session.reader); err != nil {
		cleanup()
		return nil, err
	}
	return session, nil
}

func hostName(address string) string {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return strings.Split(address, ":")[0]
	}
	return host
}

func (s *imapSession) command(ctx context.Context, command string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	deadline := time.Now().Add(30 * time.Second)
	if limit, ok := ctx.Deadline(); ok && limit.Before(deadline) {
		deadline = limit
	}
	_ = s.conn.SetDeadline(deadline)
	tag := fmt.Sprintf("A%04d", s.next)
	s.next++
	if _, err := fmt.Fprintf(s.conn, "%s %s\r\n", tag, command); err != nil {
		return nil, err
	}
	var result bytes.Buffer
	for {
		line, err := readIMAPLine(s.reader)
		if err != nil {
			return nil, err
		}
		if result.Len()+len(line) > 32<<20 {
			return nil, fmt.Errorf("IMAP response exceeds limits")
		}
		result.WriteString(line)
		trimmed := strings.TrimRight(line, "\r\n")
		if strings.HasPrefix(trimmed, tag+" ") {
			if !strings.Contains(strings.ToUpper(trimmed), " OK") {
				return result.Bytes(), fmt.Errorf("IMAP command failed: %s", trimmed)
			}
			return result.Bytes(), nil
		}
		if open := strings.LastIndex(trimmed, "{"); open >= 0 && strings.HasSuffix(trimmed, "}") {
			n, parseErr := strconv.Atoi(strings.TrimSuffix(trimmed[open+1:], "}"))
			if parseErr != nil || n < 0 || n > 32<<20 || result.Len()+n > 32<<20 {
				return nil, fmt.Errorf("IMAP response exceeds limits")
			}
			if n >= 0 {
				literal := make([]byte, n)
				if _, err := io.ReadFull(s.reader, literal); err != nil {
					return nil, err
				}
				result.Write(literal)
				ending, err := readIMAPLine(s.reader)
				if err != nil {
					return nil, err
				}
				result.WriteString(ending)
			}
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
}

func pollEmail(ctx context.Context, cfg Config, ingest IngestFunc, logger interface {
	Info(string, ...any)
	Error(string, ...any)
}) error {
	session, err := connectIMAP(ctx, cfg.MailIMAPHost)
	if err != nil {
		return err
	}
	defer session.cleanup()
	return pollIMAPMailbox(ctx, session, cfg, ingest, logger, sendEmail)
}

type emailSender func(context.Context, Config, string, string, int, string, string, bool) error

func quoteIMAP(value string) (string, error) {
	if strings.ContainsAny(value, "\r\n\x00") {
		return "", errors.New("mail credentials contain invalid control characters")
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(value) + `"`, nil
}

var (
	replySubjectTicketPattern = regexp.MustCompile(`(?i)\[Заявка\s*#(\d+)\]`)
	replyHeaderTicketPattern  = regexp.MustCompile(`(?i)<(?:flowops-)?ticket-(\d+)(?:-[^@>]*)?@[^>]+>`)
)

func parseEmailReplyTicketID(subject, inReplyTo, references string) int {
	for _, candidate := range []struct {
		pattern *regexp.Regexp
		value   string
	}{
		{replySubjectTicketPattern, subject},
		{replyHeaderTicketPattern, inReplyTo},
		{replyHeaderTicketPattern, references},
	} {
		if m := candidate.pattern.FindStringSubmatch(candidate.value); len(m) == 2 {
			if id, err := strconv.Atoi(m[1]); err == nil && id > 0 {
				return id
			}
		}
	}
	return 0
}

func formatReplySubject(ticketID int, subject string) string {
	clean := strings.TrimSpace(subject)
	if replySubjectTicketPattern.MatchString(clean) {
		if strings.HasPrefix(strings.ToLower(clean), "re:") {
			return clean
		}
		return "Re: " + clean
	}
	if clean == "" {
		clean = "Ответ службы поддержки FlowOps AI"
	}
	return fmt.Sprintf("Re: [Заявка #%d] %s", ticketID, clean)
}

func pollIMAPMailbox(ctx context.Context, session *imapSession, cfg Config, ingest IngestFunc, logger interface {
	Info(string, ...any)
	Error(string, ...any)
}, send emailSender) error {
	imapUser := strings.TrimSpace(cfg.MailIMAPUser)
	if imapUser == "" {
		imapUser = cfg.MailUser
	}
	imapPass := cfg.MailIMAPPassword
	if imapPass == "" {
		imapPass = cfg.MailPassword
	}
	quotedUser, err := quoteIMAP(imapUser)
	if err != nil {
		return err
	}
	quotedPass, err := quoteIMAP(imapPass)
	if err != nil {
		return err
	}
	if _, err = session.command(ctx, "LOGIN "+quotedUser+" "+quotedPass); err != nil {
		return err
	}
	folder := strings.TrimSpace(cfg.MailIMAPFolder)
	if folder == "" {
		folder = "INBOX"
	}
	if strings.ContainsAny(folder, "\r\n\x00\"") {
		return errors.New("invalid IMAP folder")
	}
	selectCmd := "SELECT " + folder
	if strings.ContainsAny(folder, " \t") {
		if qf, qErr := quoteIMAP(folder); qErr == nil {
			selectCmd = "SELECT " + qf
		}
	}
	selected, err := session.command(ctx, selectCmd)
	if err != nil {
		return err
	}
	validity := emailUIDValidity(selected)
	if validity == "" {
		return errors.New("mailbox UIDVALIDITY missing or invalid")
	}
	result, err := session.command(ctx, "UID SEARCH UNSEEN")
	if err != nil {
		return err
	}
	var processingErr error
	ids := parseIMAPSearch(string(result))
	for _, id := range ids {
		fetched, fetchErr := session.command(ctx, fmt.Sprintf("UID FETCH %d (BODY.PEEK[])", id))
		if fetchErr != nil {
			return fmt.Errorf("email fetch failed: %w", fetchErr)
		}
		raw := extractIMAPLiteral(fetched)
		message, parseErr := mail.ReadMessage(bytes.NewReader(raw))
		if parseErr != nil {
			logger.Error("email parse failed", "message_uid", id)
			processingErr = errors.Join(processingErr, errors.New("email parse failed"))
			continue
		}
		from, parseErr := mail.ParseAddress(message.Header.Get("From"))
		if parseErr != nil {
			logger.Error("email sender parse failed", "message_uid", id)
			processingErr = errors.Join(processingErr, errors.New("email sender invalid; message retained unread"))
			continue
		}
		if isSystemEmailSender(from.Address) {
			if _, err := session.command(ctx, fmt.Sprintf("UID STORE %d +FLAGS (\\Seen)", id)); err != nil {
				logger.Error("email acknowledgement failed", "message_uid", id, "error", err.Error())
			}
			continue
		}
		decoder := mime.WordDecoder{CharsetReader: decodeCharset}
		subject, _ := decoder.DecodeHeader(message.Header.Get("Subject"))
		bodyText, bodyErr := decodeMIMEBody(message.Header.Get("Content-Type"), message.Header.Get("Content-Transfer-Encoding"), message.Body)
		if bodyErr != nil {
			logger.Error("email body decode failed", "message_uid", id)
			processingErr = errors.Join(processingErr, errors.New("email body decode failed"))
			continue
		}
		bodyText = cleanEmailText(bodyText)
		bodyText = trimEmailQuote(bodyText)
		if strings.TrimSpace(bodyText) == "" {
			bodyText = "(Письмо без текстового содержимого)"
		}
		replyTicketID := parseEmailReplyTicketID(subject, message.Header.Get("In-Reply-To"), message.Header.Get("References"))
		result, ingestErr := ingest(ctx, models.IngestRequest{Channel: "email", Sender: from.Address, Subject: subject, Message: bodyText, IdempotencyKey: emailRequestKey(cfg, validity, id), ReplyToTicketID: replyTicketID})
		if ingestErr != nil {
			logger.Error("email ingest failed", "message_uid", id, "error", ingestErr.Error())
			processingErr = errors.Join(processingErr, errors.New("email ingest failed; message retained unread"))
			continue
		}
		if err := send(ctx, cfg, from.Address, formatReplySubject(result.TicketID, subject), result.TicketID, html.EscapeString(bodyText), result.ReplyText, result.AutoReplied); err != nil {
			LogOutgoing(logger, "email", from.Address, result.TicketID, "AI", err)
			processingErr = errors.Join(processingErr, errors.New("email reply failed; message retained unread"))
			continue
		} else {
			LogOutgoing(logger, "email", from.Address, result.TicketID, "AI", nil)
		}
		if _, err := session.command(ctx, fmt.Sprintf("UID STORE %d +FLAGS (\\Seen)", id)); err != nil {
			return fmt.Errorf("email acknowledgement failed: %w", err)
		}
	}
	return processingErr
}

var uidValidityPattern = regexp.MustCompile(`(?i)\[UIDVALIDITY ([0-9]+)\]`)

func emailUIDValidity(response []byte) string {
	match := uidValidityPattern.FindSubmatch(response)
	if len(match) != 2 {
		return ""
	}
	value, err := strconv.ParseUint(string(match[1]), 10, 32)
	if err != nil || value == 0 {
		return ""
	}
	return strconv.FormatUint(value, 10)
}

func emailRequestKey(cfg Config, validity string, uid int) string {
	identity := fmt.Sprintf("%s\x00%s\x00INBOX\x00%s\x00%d", cfg.MailIMAPHost, cfg.MailUser, validity, uid)
	return fmt.Sprintf("mail:%x", sha256.Sum256([]byte(identity)))
}

// CheckEmailCredentials verifies both mailbox login and SMTP authentication
// before credentials are stored. Connections are TLS-only, matching workers.
func CheckEmailCredentials(ctx context.Context, imapHost, smtpHost, user, password string) error {
	if strings.ContainsAny(imapHost+smtpHost+user+password, "\r\n\x00") {
		return errors.New("Учётные данные почты содержат недопустимые управляющие символы.")
	}
	quotedUser, err := quoteIMAP(user)
	if err != nil {
		return errors.New("Учётные данные почты содержат недопустимые управляющие символы.")
	}
	quotedPass, err := quoteIMAP(password)
	if err != nil {
		return errors.New("Учётные данные почты содержат недопустимые управляющие символы.")
	}
	session, err := connectIMAP(ctx, imapHost)
	if err != nil {
		return localizeEmailError("IMAP", err)
	}
	_, loginErr := session.command(ctx, "LOGIN "+quotedUser+" "+quotedPass)
	session.cleanup()
	if loginErr != nil {
		if isTimeoutError(loginErr) {
			return errors.New("Превышено время ожидания ответа при авторизации на сервере IMAP.")
		}
		if strings.Contains(loginErr.Error(), "IMAP command failed") {
			return errors.New("Не удалось авторизоваться на сервере IMAP. Проверьте почту, пароль приложения и доступ по IMAP.")
		}
		return localizeEmailError("IMAP", loginErr)
	}
	conn, cleanup, err := dialMail(ctx, smtpHost)
	if err != nil {
		return localizeEmailError("SMTP", err)
	}
	defer cleanup()
	client, err := smtp.NewClient(conn, hostName(smtpHost))
	if err != nil {
		if isTimeoutError(err) {
			return errors.New("Превышено время ожидания ответа от сервера SMTP.")
		}
		return errors.New("Сервер SMTP вернул некорректный ответ при подключении. Проверьте адрес и порт SMTP.")
	}
	defer client.Close()
	if err := client.Auth(smtp.PlainAuth("", user, password, hostName(smtpHost))); err != nil {
		if isTimeoutError(err) {
			return errors.New("Превышено время ожидания ответа при авторизации на сервере SMTP.")
		}
		return errors.New("Не удалось авторизоваться на сервере SMTP. Проверьте адрес почты и пароль приложения.")
	}
	return nil
}

func localizeEmailError(stage string, err error) error {
	if err == nil {
		return nil
	}
	example := "imap.mail.ru:993"
	if stage == "SMTP" {
		example = "smtp.mail.ru:465"
	}
	var dialErr *mailDialError
	if errors.As(err, &dialErr) {
		switch dialErr.Kind {
		case "format":
			return fmt.Errorf("Некорректный адрес сервера %s: укажите хост и порт (например, %s).", stage, example)
		case "forbidden":
			return fmt.Errorf("Адрес сервера %s запрещён политикой безопасности.", stage)
		case "dns":
			return fmt.Errorf("Не удалось определить адрес сервера %s (ошибка DNS). Проверьте имя хоста.", stage)
		case "timeout":
			return fmt.Errorf("Превышено время ожидания ответа от сервера %s. Проверьте адрес, порт и доступ к сети.", stage)
		case "tls":
			return fmt.Errorf("Ошибка защищённого TLS-соединения с сервером %s. Проверьте порт TLS и сертификаты.", stage)
		default:
			return fmt.Errorf("Сервер %s недоступен. Проверьте адрес, порт и доступ к сети.", stage)
		}
	}
	if isTimeoutError(err) {
		return fmt.Errorf("Превышено время ожидания ответа от сервера %s.", stage)
	}
	msg := err.Error()
	if strings.Contains(msg, "IMAP command failed") {
		return errors.New("Ошибка авторизации или чтения почтового ящика IMAP. Проверьте почту и пароль приложения.")
	}
	return fmt.Errorf("Ошибка подключения к серверу %s. Проверьте настройки почтового канала.", stage)
}

func isSystemEmailSender(address string) bool {
	parsed, err := mail.ParseAddress(address)
	if err == nil {
		address = parsed.Address
	}
	address = strings.ToLower(strings.TrimSpace(address))
	local, domain, ok := strings.Cut(address, "@")
	if !ok {
		local, domain = address, ""
	}
	if domain == "e.mail.ru" || domain == "corp.mail.ru" {
		return true
	}
	switch local {
	case "noreply", "no-reply", "mailer-daemon", "postmaster":
		return true
	default:
		return false
	}
}

func cleanEmailText(text string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, text)
}

// trimEmailQuote removes the most common reply separators before a user message
// is stored, preventing previously sent support templates from being duplicated.
func trimEmailQuote(text string) string {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		lower := strings.ToLower(trimmed)
		if trimmed == "---" || strings.HasPrefix(lower, "-----original message-----") ||
			strings.HasPrefix(lower, "----- forwarded message -----") ||
			strings.HasPrefix(lower, "от:") || strings.HasPrefix(lower, "from:") ||
			strings.HasPrefix(lower, "в ") && (strings.Contains(lower, "писал") || strings.Contains(lower, "wrote:")) ||
			strings.HasPrefix(lower, "on ") && strings.Contains(lower, "wrote:") || strings.HasPrefix(trimmed, ">") {
			return strings.TrimSpace(strings.Join(lines[:i], "\n"))
		}
	}
	return strings.TrimSpace(text)
}

func parseIMAPSearch(response string) []int {
	for _, line := range strings.Split(response, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) > 2 && fields[0] == "*" && strings.EqualFold(fields[1], "SEARCH") {
			fields = fields[2:]
			ids := make([]int, 0, len(fields))
			for _, field := range fields {
				if id, err := strconv.Atoi(field); err == nil && id > 0 {
					ids = append(ids, id)
				}
			}
			return ids
		}
	}
	return nil
}

func extractIMAPLiteral(response []byte) []byte {
	for open := bytes.IndexByte(response, '{'); open >= 0; {
		closeOffset := bytes.IndexByte(response[open+1:], '}')
		if closeOffset < 0 {
			break
		}
		close := open + 1 + closeOffset
		n, err := strconv.Atoi(string(response[open+1 : close]))
		if err == nil && n >= 0 {
			start := close + 1
			for start < len(response) && (response[start] == '\r' || response[start] == '\n') {
				start++
			}
			if start+n <= len(response) {
				return response[start : start+n]
			}
		}
		next := bytes.IndexByte(response[open+1:], '{')
		if next < 0 {
			break
		}
		open += 1 + next
	}
	return response
}

func decodeCharset(label string, input io.Reader) (io.Reader, error) {
	encoding, err := htmlindex.Get(label)
	if err != nil {
		return nil, err
	}
	return encoding.NewDecoder().Reader(input), nil
}

func decodeMIMEBody(contentType, transferEncoding string, body io.Reader) (string, error) {
	return decodeMIMEBodyDepth(contentType, transferEncoding, body, 0)
}

func decodeMIMEBodyDepth(contentType, transferEncoding string, body io.Reader, depth int) (string, error) {
	plain, htmlText, err := decodeMIMEBodyParts(contentType, transferEncoding, body, depth)
	if strings.TrimSpace(plain) != "" {
		return plain, err
	}
	if strings.TrimSpace(htmlText) != "" {
		return stripHTMLToText(htmlText), err
	}
	return "", err
}

var (
	htmlBlockRe = regexp.MustCompile(`(?is)<(script|style)[^>]*>.*?</(script|style)>`)
	htmlBreakRe = regexp.MustCompile(`(?i)<(br|/?p|/?div|/?tr|/?li)[^>]*>`)
	htmlTagRe   = regexp.MustCompile(`(?s)<[^>]+>`)
)

func stripHTMLToText(input string) string {
	cleaned := htmlBlockRe.ReplaceAllString(input, " ")
	cleaned = htmlBreakRe.ReplaceAllString(cleaned, "\n")
	cleaned = htmlTagRe.ReplaceAllString(cleaned, " ")
	return html.UnescapeString(cleaned)
}

func decodeMIMEBodyParts(contentType, transferEncoding string, body io.Reader, depth int) (string, string, error) {
	if depth > 16 {
		return "", "", fmt.Errorf("MIME nesting exceeds limits")
	}
	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		mediaType = "text/plain"
		params = nil
	}
	mediaType = strings.ToLower(strings.TrimSpace(mediaType))
	if strings.HasPrefix(mediaType, "multipart/") {
		boundary := params["boundary"]
		if boundary == "" {
			return "", "", nil
		}
		reader := multipart.NewReader(body, boundary)
		var fallbackHTML string
		for {
			part, nextErr := reader.NextPart()
			if nextErr == io.EOF {
				return "", fallbackHTML, nil
			}
			if nextErr != nil {
				return "", fallbackHTML, nextErr
			}
			disp, _, _ := mime.ParseMediaType(part.Header.Get("Content-Disposition"))
			if strings.EqualFold(disp, "attachment") {
				part.Close()
				continue
			}
			plain, htmlPart, partErr := decodeMIMEBodyParts(part.Header.Get("Content-Type"), part.Header.Get("Content-Transfer-Encoding"), part, depth+1)
			part.Close()
			if partErr != nil {
				continue
			}
			if strings.TrimSpace(plain) != "" {
				return plain, fallbackHTML, nil
			}
			if fallbackHTML == "" && strings.TrimSpace(htmlPart) != "" {
				fallbackHTML = htmlPart
			}
		}
	}
	if mediaType != "text/plain" && mediaType != "text/html" {
		return "", "", nil
	}
	var reader io.Reader = body
	switch strings.ToLower(strings.TrimSpace(transferEncoding)) {
	case "base64":
		reader = base64.NewDecoder(base64.StdEncoding, body)
	case "quoted-printable":
		reader = quotedprintable.NewReader(body)
	}
	data, err := io.ReadAll(io.LimitReader(reader, 4<<20))
	if err != nil {
		return "", "", err
	}
	if charset := params["charset"]; charset != "" && !strings.EqualFold(charset, "utf-8") && !strings.EqualFold(charset, "us-ascii") {
		decoded, decodeErr := decodeCharset(charset, bytes.NewReader(data))
		if decodeErr == nil {
			data, err = io.ReadAll(decoded)
		}
	}
	decodedText := strings.ToValidUTF8(string(data), "\uFFFD")
	if mediaType == "text/html" {
		return "", decodedText, err
	}
	return decodedText, "", err
}

func sendEmail(ctx context.Context, cfg Config, to, subject string, ticketID int, originalMessage, replyBody string, isAutoReply bool) error {
	if strings.ContainsAny(to+cfg.MailUser+cfg.MailPassword+cfg.MailSMTPHost, "\r\n\x00") {
		return errors.New("email parameters contain invalid control characters")
	}
	address, err := mail.ParseAddress(to)
	if err != nil {
		return err
	}
	conn, cleanup, err := dialMail(ctx, cfg.MailSMTPHost)
	if err != nil {
		return err
	}
	defer cleanup()
	client, err := smtp.NewClient(conn, hostName(cfg.MailSMTPHost))
	if err != nil {
		conn.Close()
		return err
	}
	defer client.Close()
	if cfg.MailUser != "" {
		if err := client.Auth(smtp.PlainAuth("", cfg.MailUser, cfg.MailPassword, hostName(cfg.MailSMTPHost))); err != nil {
			return err
		}
	}
	fromAddr := strings.TrimSpace(cfg.MailFrom)
	if fromAddr == "" {
		fromAddr = cfg.MailUser
	}
	from, err := mail.ParseAddress(fromAddr)
	if err != nil {
		from = &mail.Address{Address: fromAddr}
	}
	if err := client.Mail(from.Address); err != nil {
		return err
	}
	if err := client.Rcpt(address.Address); err != nil {
		return err
	}
	writer, err := client.Data()
	if err != nil {
		return err
	}
	cleanSubject := strings.NewReplacer("\r", " ", "\n", " ", "\x00", "").Replace(formatReplySubject(ticketID, subject))
	encodedSubject := mime.QEncoding.Encode("UTF-8", cleanSubject)
	msgDomain := "flowops.local"
	if _, d, ok := strings.Cut(from.Address, "@"); ok && strings.TrimSpace(d) != "" && !strings.ContainsAny(d, "\r\n<> ") {
		msgDomain = strings.TrimSpace(d)
	}
	messageID := fmt.Sprintf("<flowops-ticket-%d-%d@%s>", ticketID, time.Now().UnixNano(), msgDomain)
	htmlBody := FormatEmailHTML(ticketID, originalMessage, replyBody, isAutoReply)
	message := "From: " + from.String() + "\r\nTo: " + address.String() + "\r\nMessage-ID: " + messageID + "\r\nSubject: " + encodedSubject + "\r\nMIME-Version: 1.0\r\nContent-Type: text/html; charset=\"UTF-8\"\r\nContent-Transfer-Encoding: base64\r\n\r\n" + base64.StdEncoding.EncodeToString([]byte(htmlBody)) + "\r\n"
	if _, err := io.WriteString(writer, message); err != nil {
		writer.Close()
		return err
	}
	if err := writer.Close(); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
	}
	return client.Quit()
}

// SendOTPEmail sends a 6-digit verification code to a requester's corporate email
// using the tenant's configured SMTP transport.
func SendOTPEmail(ctx context.Context, cfg Config, to, orgName, code string) error {
	if strings.TrimSpace(cfg.MailSMTPHost) == "" || strings.TrimSpace(cfg.MailUser) == "" {
		return security.ErrOTPSenderNotConfigured
	}
	if strings.ContainsAny(to+cfg.MailUser+cfg.MailPassword+cfg.MailSMTPHost+orgName+code, "\r\n\x00") {
		return errors.New("email parameters contain invalid control characters")
	}
	address, err := mail.ParseAddress(strings.TrimSpace(to))
	if err != nil {
		return err
	}
	conn, cleanup, err := dialMail(ctx, cfg.MailSMTPHost)
	if err != nil {
		return err
	}
	defer cleanup()
	client, err := smtp.NewClient(conn, hostName(cfg.MailSMTPHost))
	if err != nil {
		conn.Close()
		return err
	}
	defer client.Close()
	if cfg.MailUser != "" {
		if err := client.Auth(smtp.PlainAuth("", cfg.MailUser, cfg.MailPassword, hostName(cfg.MailSMTPHost))); err != nil {
			return err
		}
	}
	fromAddr := strings.TrimSpace(cfg.MailFrom)
	if fromAddr == "" {
		fromAddr = cfg.MailUser
	}
	from, err := mail.ParseAddress(fromAddr)
	if err != nil {
		from = &mail.Address{Address: fromAddr}
	}
	if err := client.Mail(from.Address); err != nil {
		return err
	}
	if err := client.Rcpt(address.Address); err != nil {
		return err
	}
	writer, err := client.Data()
	if err != nil {
		return err
	}
	title := strings.TrimSpace(orgName)
	if title == "" {
		title = "FlowOps AI"
	}
	subject := fmt.Sprintf("Код подтверждения для службы поддержки (%s)", title)
	encodedSubject := mime.QEncoding.Encode("UTF-8", subject)
	bodyText := fmt.Sprintf("Здравствуйте!\n\nВаш одноразовый код подтверждения корпоративной почты для службы поддержки «%s»: %s\n\nКод действует 10 минут. Никому не сообщайте этот код.\nЕсли вы не запрашивали подтверждение, просто проигнорируйте это письмо.\n", title, code)
	message := "From: " + from.String() + "\r\nTo: " + address.String() + "\r\nSubject: " + encodedSubject + "\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=\"UTF-8\"\r\nContent-Transfer-Encoding: base64\r\n\r\n" + base64.StdEncoding.EncodeToString([]byte(bodyText)) + "\r\n"
	if _, err := io.WriteString(writer, message); err != nil {
		writer.Close()
		return err
	}
	if err := writer.Close(); err != nil {
		return err
	}
	return client.Quit()
}

// ReadSlice prevents an unterminated protocol line from allocating without limit.
func readIMAPLine(reader *bufio.Reader) (string, error) {
	var line []byte
	for {
		part, err := reader.ReadSlice('\n')
		if len(line)+len(part) > 64<<10 {
			return "", fmt.Errorf("IMAP line exceeds limits")
		}
		line = append(line, part...)
		if err == bufio.ErrBufferFull {
			continue
		}
		return string(line), err
	}
}
