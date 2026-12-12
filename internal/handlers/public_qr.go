package handlers

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"flowops-ai/internal/security"
	"flowops-ai/internal/settings"
	"github.com/jackc/pgx/v5"
)

func publicTrackURL(token string) string {
	base := strings.TrimRight(os.Getenv("FLOWOPS_PUBLIC_URL"), "/")
	if base == "" {
		base = "http://localhost:8080"
	}
	u, err := url.Parse(base)
	if err != nil || u.Host == "" {
		return "/?track=" + url.QueryEscape(token)
	}
	u.Path = "/"
	u.RawQuery = url.Values{"track": {token}}.Encode()
	return u.String()
}

func publicClientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err == nil && host != "" {
		return host
	}
	if ip := strings.TrimSpace(r.RemoteAddr); ip != "" {
		return ip
	}
	return "unknown"
}

type publicAssetRow struct {
	TenantID         string
	WorkspaceStatus  string
	OrganizationName string
	Asset            resolvedAssetContext
}

func (h *TicketsHandler) lookupPublicAsset(ctx context.Context, assetID string) (*publicAssetRow, error) {
	assetID = strings.TrimSpace(assetID)
	if h.db == nil || assetID == "" || len(assetID) > 64 {
		return nil, pgx.ErrNoRows
	}
	var out publicAssetRow
	err := h.db.QueryRow(ctx, `SELECT a.tenant_id, COALESCE(NULLIF(w.status,''),'active'), w.name,
 a.id, a.name, a.kind, a.unit_id, a.description, COALESCE(u.name,''), COALESCE(u.routing_code,'')
FROM organization_assets a
JOIN workspaces w ON w.tenant_id = a.tenant_id
LEFT JOIN organization_units u ON u.tenant_id = a.tenant_id AND u.id = a.unit_id AND u.active
WHERE a.id = $1 AND a.active`, assetID).Scan(
		&out.TenantID, &out.WorkspaceStatus, &out.OrganizationName,
		&out.Asset.Asset.ID, &out.Asset.Asset.Name, &out.Asset.Asset.Kind,
		&out.Asset.Asset.UnitID, &out.Asset.Asset.Description,
		&out.Asset.UnitName, &out.Asset.RoutingCode,
	)
	if err != nil {
		return nil, err
	}
	snap, err := json.Marshal(out.Asset.Asset)
	if err != nil {
		return nil, err
	}
	out.Asset.Snapshot = snap
	return &out, nil
}

// PublicAsset returns public metadata for an active QR asset so a campus
// student or staff member can submit an issue without signing in (when allowed).
func (h *TicketsHandler) PublicAsset(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()

	row, err := h.lookupPublicAsset(ctx, r.PathValue("id"))
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "Объект по QR-коду не найден или отключён.")
		return
	}
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "Не удалось загрузить данные объекта.")
		return
	}
	if strings.EqualFold(row.WorkspaceStatus, "suspended") {
		writeWorkspaceSuspended(w, security.WorkspaceSuspendedReply)
		return
	}
	cfg, err := settings.LoadPlatform(ctx, h.db, row.TenantID)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "Не удалось загрузить настройки организации.")
		return
	}
	cfg.RequesterAccess.Normalize()
	tgURL, maxURL := h.assetBotDeepLinks(ctx, row.TenantID, row.Asset.Asset.ID)

	writeJSON(w, http.StatusOK, map[string]any{
		"organization_name":     row.OrganizationName,
		"requester_access_mode": cfg.RequesterAccess.Mode,
		"allowed_domains":       cfg.RequesterAccess.AllowedDomains,
		"asset": map[string]any{
			"id":          row.Asset.Asset.ID,
			"name":        row.Asset.Asset.Name,
			"kind":        row.Asset.Asset.Kind,
			"unit_name":   row.Asset.UnitName,
			"description": row.Asset.Asset.Description,
		},
		"telegram_url": tgURL,
		"max_url":      maxURL,
	})
}

// PublicAssetOTPRequest sends a 6-digit OTP to a corporate email for Web QR
// submission in email_domain_otp mode.
func (h *TicketsHandler) PublicAssetOTPRequest(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()

	row, err := h.lookupPublicAsset(ctx, r.PathValue("id"))
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "Объект по QR-коду не найден или отключён.")
		return
	}
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "Не удалось проверить объект.")
		return
	}
	if strings.EqualFold(row.WorkspaceStatus, "suspended") {
		writeWorkspaceSuspended(w, security.WorkspaceSuspendedReply)
		return
	}

	var input struct {
		Email string `json:"email"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&input); err != nil {
		writeError(w, http.StatusBadRequest, "Укажите корректный email.")
		return
	}
	email, _, ok := security.NormalizeEmail(input.Email)
	if !ok {
		writeError(w, http.StatusBadRequest, "Укажите корректный корпоративный email.")
		return
	}
	if err := h.requestRequesterOTP(ctx, row.TenantID, "web_qr", "webqr:"+email, email); err != nil {
		switch {
		case errors.Is(err, security.ErrWorkspaceSuspended):
			writeWorkspaceSuspended(w, security.WorkspaceSuspendedReply)
		case errors.Is(err, security.ErrOTPDomainNotAllowed):
			writeError(w, http.StatusBadRequest, "Домен почты не входит в список разрешённых для этой организации.")
		case errors.Is(err, security.ErrOTPCooldown):
			writeError(w, http.StatusTooManyRequests, "Код уже отправлен. Повторная отправка доступна через 60 секунд.")
		case errors.Is(err, security.ErrOTPSenderNotConfigured):
			writeError(w, http.StatusServiceUnavailable, "Почтовый сервер организации не настроен для отправки кодов.")
		default:
			writeError(w, http.StatusServiceUnavailable, "Не удалось отправить код подтверждения.")
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":           "sent",
		"email":            email,
		"ttl_seconds":      int(security.RequesterOTPTTL.Seconds()),
		"cooldown_seconds": int(security.RequesterOTPCooldown.Seconds()),
	})
}

// PublicAssetOTPVerify validates a 6-digit OTP code and returns an opaque
// verification token scoped to (tenant_id, asset_id, verified_email).
func (h *TicketsHandler) PublicAssetOTPVerify(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()

	row, err := h.lookupPublicAsset(ctx, r.PathValue("id"))
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "Объект по QR-коду не найден или отключён.")
		return
	}
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "Не удалось проверить объект.")
		return
	}
	if strings.EqualFold(row.WorkspaceStatus, "suspended") {
		writeWorkspaceSuspended(w, security.WorkspaceSuspendedReply)
		return
	}

	var input struct {
		Email string `json:"email"`
		Code  string `json:"code"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&input); err != nil {
		writeError(w, http.StatusBadRequest, "Укажите email и 6-значный код.")
		return
	}
	email, _, ok := security.NormalizeEmail(input.Email)
	if !ok {
		writeError(w, http.StatusBadRequest, "Некорректный email.")
		return
	}
	profileID, verifiedEmail, err := h.verifyRequesterOTP(ctx, row.TenantID, "web_qr", "webqr:"+email, email, input.Code)
	if err != nil {
		switch {
		case errors.Is(err, security.ErrWorkspaceSuspended):
			writeWorkspaceSuspended(w, security.WorkspaceSuspendedReply)
		case errors.Is(err, security.ErrOTPExpired):
			writeError(w, http.StatusBadRequest, "Срок действия кода истёк. Запросите новый код.")
		case errors.Is(err, security.ErrOTPMaxAttempts):
			writeError(w, http.StatusTooManyRequests, "Превышено число попыток ввода кода (5). Запросите новый код.")
		case errors.Is(err, security.ErrOTPInvalid):
			writeError(w, http.StatusBadRequest, "Неверный код подтверждения.")
		default:
			writeError(w, http.StatusServiceUnavailable, "Не удалось проверить код подтверждения.")
		}
		return
	}

	rawToken, tokenHash, err := security.GenerateOpaqueToken("qrv_")
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "Не удалось выдать токен подтверждения.")
		return
	}
	expiresAt := h.nowUTC().Add(security.PublicQRVerifyTokenTTL)
	if _, err := h.db.Exec(ctx, `INSERT INTO public_qr_verifications(token_hash,tenant_id,asset_id,requester_profile_id,verified_email,expires_at) VALUES($1,$2,$3,$4,$5,$6)`,
		tokenHash, row.TenantID, row.Asset.Asset.ID, profileID, verifiedEmail, expiresAt); err != nil {
		writeError(w, http.StatusServiceUnavailable, "Не удалось сохранить подтверждение.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"verified":           true,
		"email":              verifiedEmail,
		"verification_token": rawToken,
		"expires_in_seconds": int(security.PublicQRVerifyTokenTTL.Seconds()),
	})
}

type parsedPublicTicketInput struct {
	Message           string
	ContactName       string
	VerificationToken string
	AttachmentName    string
	AttachmentMIME    string
	AttachmentBytes   []byte
}

func parsePublicTicketRequest(w http.ResponseWriter, r *http.Request) (parsedPublicTicketInput, int, string) {
	var out parsedPublicTicketInput
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if strings.HasPrefix(ct, "multipart/form-data") {
		r.Body = http.MaxBytesReader(w, r.Body, (5<<20)+(256<<10))
		if err := r.ParseMultipartForm(6 << 20); err != nil {
			return out, http.StatusBadRequest, "Размер обращения или вложения превышает допустимый лимит (5 МБ)."
		}
		out.Message = strings.TrimSpace(r.FormValue("message"))
		out.ContactName = strings.TrimSpace(r.FormValue("contact_name"))
		out.VerificationToken = strings.TrimSpace(r.FormValue("verification_token"))
		file, header, err := r.FormFile("attachment")
		if err != nil && errors.Is(err, http.ErrMissingFile) {
			file, header, err = r.FormFile("photo")
		}
		if err == nil && file != nil {
			defer file.Close()
			data, readErr := io.ReadAll(io.LimitReader(file, (5<<20)+1))
			if readErr != nil || len(data) == 0 || len(data) > 5<<20 {
				return out, http.StatusBadRequest, "Файл должен быть от 1 байта до 5 МБ."
			}
			kind := http.DetectContentType(data)
			if !hasValue(kind, "image/png", "image/jpeg", "application/pdf") {
				return out, http.StatusBadRequest, "Разрешены только фото (PNG, JPEG) или PDF."
			}
			name := filepath.Base(strings.ReplaceAll(header.Filename, "\\", "/"))
			if name == "." || name == "" || len([]rune(name)) > 180 || strings.ContainsAny(name, "\r\n") {
				name = "attachment"
			}
			out.AttachmentName = name
			out.AttachmentMIME = kind
			out.AttachmentBytes = data
		} else if err != nil && !errors.Is(err, http.ErrMissingFile) {
			return out, http.StatusBadRequest, "Не удалось прочитать вложение."
		}
		return out, 0, ""
	}

	var body struct {
		Message           string `json:"message"`
		ContactName       string `json:"contact_name"`
		VerificationToken string `json:"verification_token"`
		Attachment        *struct {
			Filename      string `json:"filename"`
			ContentBase64 string `json:"content_base64"`
		} `json:"attachment,omitempty"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		return out, http.StatusBadRequest, "Некорректный формат запроса."
	}
	out.Message = strings.TrimSpace(body.Message)
	out.ContactName = strings.TrimSpace(body.ContactName)
	out.VerificationToken = strings.TrimSpace(body.VerificationToken)
	if body.Attachment != nil && strings.TrimSpace(body.Attachment.ContentBase64) != "" {
		rawB64 := strings.TrimSpace(body.Attachment.ContentBase64)
		if idx := strings.Index(rawB64, ","); idx >= 0 && strings.HasPrefix(strings.ToLower(rawB64[:idx]), "data:") {
			rawB64 = rawB64[idx+1:]
		}
		data, err := base64.StdEncoding.DecodeString(rawB64)
		if err != nil || len(data) == 0 || len(data) > 5<<20 {
			return out, http.StatusBadRequest, "Файл должен быть от 1 байта до 5 МБ."
		}
		kind := http.DetectContentType(data)
		if !hasValue(kind, "image/png", "image/jpeg", "application/pdf") {
			return out, http.StatusBadRequest, "Разрешены только фото (PNG, JPEG) или PDF."
		}
		name := filepath.Base(strings.ReplaceAll(strings.TrimSpace(body.Attachment.Filename), "\\", "/"))
		if name == "." || name == "" || len([]rune(name)) > 180 || strings.ContainsAny(name, "\r\n") {
			name = "photo.jpg"
		}
		out.AttachmentName = name
		out.AttachmentMIME = kind
		out.AttachmentBytes = data
	}
	return out, 0, ""
}

// PublicAssetTicketCreate creates a ticket from a public QR form (in
// open_channels or verified email_domain_otp mode), optionally saves a photo
// attachment (<=5 MiB), and returns an opaque status-tracking token.
func (h *TicketsHandler) PublicAssetTicketCreate(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()

	row, err := h.lookupPublicAsset(ctx, r.PathValue("id"))
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "Объект по QR-коду не найден или отключён.")
		return
	}
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "Не удалось загрузить данные объекта.")
		return
	}
	if strings.EqualFold(row.WorkspaceStatus, "suspended") {
		writeWorkspaceSuspended(w, security.WorkspaceSuspendedReply)
		return
	}

	cfg, err := settings.LoadPlatform(ctx, h.db, row.TenantID)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "Не удалось загрузить настройки организации.")
		return
	}
	cfg.RequesterAccess.Normalize()
	if cfg.RequesterAccess.Mode == settings.RequesterAccessInviteOnly {
		writeJSON(w, http.StatusForbidden, map[string]string{
			"code":  "invite_only",
			"error": "В этой организации подача обращений доступна только авторизованным пользователям.",
		})
		return
	}

	input, statusErr, errMsg := parsePublicTicketRequest(w, r)
	if statusErr != 0 {
		writeError(w, statusErr, errMsg)
		return
	}
	if input.Message == "" || len(input.Message) > security.MaxTicketBytes {
		writeError(w, http.StatusBadRequest, "Опишите проблему (текст не может быть пустым или превышать лимит).")
		return
	}
	if len([]rune(input.ContactName)) > 160 {
		writeError(w, http.StatusBadRequest, "Слишком длинное имя контакта.")
		return
	}

	requesterProfileID := ""
	userEmail := "qr-requester@campus.local"
	rateIdentity := "web_qr:" + publicClientIP(r)

	switch cfg.RequesterAccess.Mode {
	case settings.RequesterAccessEmailDomainOTP:
		if input.VerificationToken == "" {
			writeJSON(w, http.StatusForbidden, map[string]string{
				"code":  "verification_required",
				"error": "Подтвердите корпоративную почту перед отправкой обращения.",
			})
			return
		}
		var profileID, verifiedEmail string
		err = h.db.QueryRow(ctx, `SELECT requester_profile_id, verified_email FROM public_qr_verifications
WHERE token_hash=$1 AND tenant_id=$2 AND asset_id=$3 AND expires_at > $4`,
			security.HashOpaqueToken(input.VerificationToken), row.TenantID, row.Asset.Asset.ID, h.nowUTC(),
		).Scan(&profileID, &verifiedEmail)
		if err != nil {
			writeJSON(w, http.StatusForbidden, map[string]string{
				"code":  "verification_required",
				"error": "Сессия подтверждения истекла. Подтвердите корпоративную почту заново.",
			})
			return
		}
		requesterProfileID = profileID
		userEmail = verifiedEmail
		rateIdentity = "web_qr:" + verifiedEmail
	case settings.RequesterAccessOpenChannels:
		extID := "qr_ip:" + publicClientIP(r)
		label := input.ContactName
		if label == "" {
			label = "Заявитель QR"
		}
		pid, pErr := h.upsertRequesterProfile(ctx, h.db, row.TenantID, "web_qr", extID, "", label)
		if pErr != nil {
			writeError(w, http.StatusServiceUnavailable, "Не удалось зарегистрировать сессию заявителя.")
			return
		}
		requesterProfileID = pid
	}

	// Personal anti-abuse rate limit BEFORE any AI analysis or quota charge.
	if err := h.checkRequesterRateLimit(row.TenantID, rateIdentity, cfg.RequesterAccess); err != nil {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{
			"code":  "rate_limited",
			"error": security.RequesterRateLimitReply,
		})
		return
	}

	rawText := strings.ToValidUTF8(input.Message, "")
	if input.ContactName != "" {
		rawText += "\n\nКонтакт заявителя: " + input.ContactName
	}
	rawText = appendAssetContextToText(rawText, &row.Asset)

	tenantCtx := security.WithTenantID(ctx, row.TenantID)
	analysis := h.analyzer.AnalyzeWithSender(tenantCtx, rawText, rateIdentity)
	if row.Asset.RoutingCode != "" && (strings.EqualFold(analysis.Department, "Unassigned") || strings.EqualFold(analysis.Department, "General") || analysis.Department == "") {
		analysis.Department = row.Asset.RoutingCode
	}
	status := initialTicketStatus(analysis)
	subject := autoTicketSubjectFromAnalysis(analysis.ExtractedSummary, rawText)

	tx, err := h.db.Begin(tenantCtx)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "Не удалось сохранить обращение.")
		return
	}
	defer tx.Rollback(tenantCtx)

	const insertQuery = `INSERT INTO tickets (
 requester_id, tenant_id, user_email, channel, subject, callback_url, raw_text,
 department, priority, extracted_summary, rag_answer, pii_masked_count, pii_masked_types,
 status, asset_id, asset_snapshot, ai_trace
) VALUES (
 $1, $2, $3, 'web', $4, NULL, $5,
 $6, $7, $8, $9, $10, $11,
 $12, $13, $14, $15
) RETURNING id, status, department, priority, rag_answer, pii_masked_count, pii_masked_types, created_at`

	var ticketID int
	var savedStatus, savedDept, savedPriority string
	var ragAnswer *string
	var piiCount int
	var piiTypes []string
	var createdAt time.Time
	err = tx.QueryRow(tenantCtx, insertQuery,
		requesterProfileID, row.TenantID, userEmail, subject, rawText,
		analysis.Department, analysis.Priority, analysis.ExtractedSummary, analysis.RAGAnswer,
		analysis.PIIMaskedCount, analysis.PIIMaskedTypes,
		status, row.Asset.Asset.ID, row.Asset.Snapshot, marshalAITrace(analysis.Trace),
	).Scan(&ticketID, &savedStatus, &savedDept, &savedPriority, &ragAnswer, &piiCount, &piiTypes, &createdAt)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Не удалось создать обращение.")
		return
	}

	attachmentSaved := false
	if len(input.AttachmentBytes) > 0 {
		var random [16]byte
		if _, rErr := rand.Read(random[:]); rErr != nil {
			writeError(w, http.StatusServiceUnavailable, "Не удалось сохранить вложение.")
			return
		}
		attID := hex.EncodeToString(random[:])
		if _, err := tx.Exec(tenantCtx, `INSERT INTO ticket_attachments(id,tenant_id,ticket_id,author_id,filename,mime,content) VALUES($1,$2,$3,$4,$5,$6,$7)`,
			attID, row.TenantID, ticketID, requesterProfileID, input.AttachmentName, input.AttachmentMIME, input.AttachmentBytes); err != nil {
			writeError(w, http.StatusServiceUnavailable, "Не удалось сохранить вложение.")
			return
		}
		attachmentSaved = true
	}

	rawTrack, trackHash, err := security.GenerateOpaqueToken("trk_")
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "Не удалось создать ссылку отслеживания.")
		return
	}
	if _, err := tx.Exec(tenantCtx, `INSERT INTO public_ticket_tokens(token_hash,tenant_id,ticket_id,requester_profile_id,expires_at) VALUES($1,$2,$3,$4,$5)`,
		trackHash, row.TenantID, ticketID, requesterProfileID, h.nowUTC().Add(security.PublicTicketTokenTTL)); err != nil {
		writeError(w, http.StatusServiceUnavailable, "Не удалось сохранить ссылку отслеживания.")
		return
	}

	if err := tx.Commit(tenantCtx); err != nil {
		writeError(w, http.StatusServiceUnavailable, "Не удалось подтвердить создание обращения.")
		return
	}

	h.auditPII(tenantCtx, ticketID, piiCount, piiTypes)

	writeJSON(w, http.StatusCreated, map[string]any{
		"ticket_id":        ticketID,
		"status":           savedStatus,
		"department":       savedDept,
		"priority":         savedPriority,
		"rag_answer":       ragAnswer,
		"attachment_saved": attachmentSaved,
		"asset":            row.Asset.Asset,
		"tracking_token":   rawTrack,
		"tracking_url":     publicTrackURL(rawTrack),
		"created_at":       createdAt,
	})
}

// PublicTicketStatus returns read-only status and public replies for a single
// ticket identified by its opaque tracking token. Never exposes other tickets
// or internal operator data.
func (h *TicketsHandler) PublicTicketStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()

	token := strings.TrimSpace(r.PathValue("token"))
	if h.db == nil || token == "" || len(token) > 128 {
		writeError(w, http.StatusNotFound, "Обращение не найдено.")
		return
	}
	tokenHash := security.HashOpaqueToken(token)

	var tenantID, wsStatus, orgName string
	var ticketID int
	var subject, status, department, priority string
	var ragAnswer, operatorReply *string
	var assetRaw []byte
	var createdAt time.Time
	err := h.db.QueryRow(ctx, `SELECT p.tenant_id, COALESCE(NULLIF(w.status,''),'active'), w.name,
 t.id, COALESCE(t.subject,''), t.status, t.department, t.priority,
 t.rag_answer, t.operator_reply, t.asset_snapshot, t.created_at
FROM public_ticket_tokens p
JOIN workspaces w ON w.tenant_id = p.tenant_id
JOIN tickets t ON t.tenant_id = p.tenant_id AND t.id = p.ticket_id
WHERE p.token_hash = $1 AND p.expires_at > $2`, tokenHash, h.nowUTC()).Scan(
		&tenantID, &wsStatus, &orgName,
		&ticketID, &subject, &status, &department, &priority,
		&ragAnswer, &operatorReply, &assetRaw, &createdAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "Обращение не найдено или ссылка устарела.")
		return
	}
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "Не удалось загрузить статус обращения.")
		return
	}
	if strings.EqualFold(wsStatus, "suspended") {
		writeWorkspaceSuspended(w, security.WorkspaceSuspendedReply)
		return
	}

	messages := []map[string]any{}
	if rows, qErr := h.db.Query(ctx, `SELECT id, role, body, created_at FROM ticket_messages WHERE tenant_id=$1 AND ticket_id=$2 AND role IN ('employee','assistant','operator') ORDER BY id ASC LIMIT 200`, tenantID, ticketID); qErr == nil {
		defer rows.Close()
		for rows.Next() {
			var msgID int64
			var role, body string
			var msgAt time.Time
			if rows.Scan(&msgID, &role, &body, &msgAt) == nil {
				messages = append(messages, map[string]any{"id": msgID, "role": role, "body": body, "created_at": msgAt})
			}
		}
	}

	attachments := []map[string]any{}
	if rows, qErr := h.db.Query(ctx, `SELECT id, filename, mime, octet_length(content) FROM ticket_attachments WHERE tenant_id=$1 AND ticket_id=$2 ORDER BY created_at, id LIMIT 20`, tenantID, ticketID); qErr == nil {
		defer rows.Close()
		for rows.Next() {
			var attID, filename, mimeType string
			var size int
			if rows.Scan(&attID, &filename, &mimeType, &size) == nil {
				attachments = append(attachments, map[string]any{"id": attID, "filename": filename, "mime": mimeType, "size": size})
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ticket_id":         ticketID,
		"organization_name": orgName,
		"subject":           subject,
		"status":            status,
		"department":        department,
		"priority":          priority,
		"rag_answer":        ragAnswer,
		"operator_reply":    operatorReply,
		"asset":             parseTicketAsset(assetRaw),
		"created_at":        createdAt,
		"messages":          messages,
		"attachments":       attachments,
	})
}
