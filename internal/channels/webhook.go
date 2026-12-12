package channels

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/smtp"
	"strconv"
	"strings"
	"sync"
	"time"

	"flowops-ai/internal/models"
	"flowops-ai/internal/security"
	"flowops-ai/internal/settings"
)

// SetAllowLoopbackMailForTest allows loopback mail addresses in isolated unit tests.
func SetAllowLoopbackMailForTest(allow bool) func() {
	prev := allowLoopbackMailForTest
	allowLoopbackMailForTest = allow
	return func() { allowLoopbackMailForTest = prev }
}

// SetTelegramAPIBaseForTest overrides the Telegram Bot API endpoint for tests.
func SetTelegramAPIBaseForTest(base string) func() {
	prev := telegramAPIBase
	telegramAPIBase = base
	return func() { telegramAPIBase = prev }
}

// CheckTelegramConnection verifies the bot token via getMe with a strict <=10s timeout.
func CheckTelegramConnection(ctx context.Context, token string) (botID int64, username string, firstName string, err error) {
	if strings.TrimSpace(token) == "" {
		return 0, "", "", errors.New("укажите токен Telegram-бота")
	}
	checkCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return fetchTelegramBotInfo(checkCtx, strings.TrimSpace(token))
}

// RegisterTelegramWebhook registers a per-tenant Telegram webhook URL + secret_token
// with a strict <=10s timeout.
func RegisterTelegramWebhook(ctx context.Context, token, webhookURL, secretToken string) error {
	if strings.TrimSpace(token) == "" {
		return errors.New("укажите токен Telegram-бота")
	}
	if strings.TrimSpace(webhookURL) == "" {
		return errors.New("укажите URL вебхука")
	}
	checkCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	payload := map[string]any{
		"url": webhookURL,
	}
	if strings.TrimSpace(secretToken) != "" {
		payload["secret_token"] = strings.TrimSpace(secretToken)
	}
	return telegramCommand(checkCtx, strings.TrimSpace(token), "setWebhook", payload)
}

// DeleteTelegramWebhook clears any registered Telegram webhook (e.g. when switching to polling).
func DeleteTelegramWebhook(ctx context.Context, token string) error {
	if strings.TrimSpace(token) == "" {
		return nil
	}
	checkCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return telegramCommand(checkCtx, strings.TrimSpace(token), "deleteWebhook", map[string]any{})
}

// CheckMaxConnection verifies the MAX bot token via GET /me with a strict <=10s timeout.
func CheckMaxConnection(ctx context.Context, cfg Config) (botID int64, username string, name string, err error) {
	if strings.TrimSpace(cfg.MaxToken) == "" {
		return 0, "", "", errors.New("укажите токен MAX-бота")
	}
	checkCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return fetchMaxBotInfo(checkCtx, cfg)
}

// RegisterMaxWebhook subscribes a MAX bot to webhook delivery with a per-channel secret.
func RegisterMaxWebhook(ctx context.Context, cfg Config, webhookURL, secretToken string) error {
	if strings.TrimSpace(cfg.MaxToken) == "" {
		return errors.New("укажите токен MAX-бота")
	}
	if strings.TrimSpace(webhookURL) == "" {
		return errors.New("укажите URL вебхука")
	}
	checkCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	body := map[string]any{
		"url":          webhookURL,
		"update_types": []string{"message_created", "bot_started", "message_callback"},
	}
	if strings.TrimSpace(secretToken) != "" {
		body["secret"] = strings.TrimSpace(secretToken)
	}
	resp, err := maxRequest(checkCtx, cfg, http.MethodPost, "/subscriptions", nil, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("MAX /subscriptions returned %s: %s", resp.Status, strings.TrimSpace(string(raw)))
	}
	return nil
}

// CheckEmailConnection validates IMAP and SMTP connectivity/authentication
// within a strict 10-second timeout while enforcing mail host safety rules.
func CheckEmailConnection(ctx context.Context, cfg Config) error {
	checkCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if strings.TrimSpace(cfg.MailSMTPHost) == "" && strings.TrimSpace(cfg.MailIMAPHost) == "" {
		return errors.New("укажите серверы IMAP и SMTP")
	}
	if strings.TrimSpace(cfg.MailIMAPHost) != "" {
		imapUser := strings.TrimSpace(cfg.MailIMAPUser)
		if imapUser == "" {
			imapUser = strings.TrimSpace(cfg.MailUser)
		}
		imapPass := cfg.MailIMAPPassword
		if imapPass == "" {
			imapPass = cfg.MailPassword
		}
		session, err := connectIMAP(checkCtx, cfg.MailIMAPHost)
		if err != nil {
			return localizeEmailError("IMAP", err)
		}
		defer session.cleanup()
		qUser, err := quoteIMAP(imapUser)
		if err != nil {
			return err
		}
		qPass, err := quoteIMAP(imapPass)
		if err != nil {
			return err
		}
		if _, err := session.command(checkCtx, "LOGIN "+qUser+" "+qPass); err != nil {
			return localizeEmailError("IMAP", err)
		}
		_, _ = session.command(checkCtx, "LOGOUT")
	}
	if strings.TrimSpace(cfg.MailSMTPHost) != "" {
		conn, cleanup, err := dialMail(checkCtx, cfg.MailSMTPHost)
		if err != nil {
			return localizeEmailError("SMTP", err)
		}
		defer cleanup()
		client, err := smtp.NewClient(conn, hostName(cfg.MailSMTPHost))
		if err != nil {
			return localizeEmailError("SMTP", err)
		}
		defer client.Close()
		if strings.TrimSpace(cfg.MailUser) != "" {
			if err := client.Auth(smtp.PlainAuth("", cfg.MailUser, cfg.MailPassword, hostName(cfg.MailSMTPHost))); err != nil {
				return localizeEmailError("SMTP", err)
			}
		}
		_ = client.Quit()
	}
	return nil
}

// WebhookDraftStore keeps thread-safe per-tenant Telegram webhook draft sessions.
type WebhookDraftStore struct {
	mu     sync.Mutex
	byKey  map[string]*telegramDrafts
	maxKey map[string]*maxWebhookState
}

type maxWebhookState struct {
	mu       sync.Mutex
	drafts   *intakeDrafts
	receipts *messageReceipts
	assets   map[int64]string
	otp      map[int64]otpPending
}

func NewWebhookDraftStore() *WebhookDraftStore {
	return &WebhookDraftStore{
		byKey:  make(map[string]*telegramDrafts),
		maxKey: make(map[string]*maxWebhookState),
	}
}

func (s *WebhookDraftStore) telegramDrafts(channelID string) *telegramDrafts {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.byKey[channelID]
	if !ok {
		d = newTelegramDrafts()
		s.byKey[channelID] = d
	}
	return d
}

func (s *WebhookDraftStore) maxState(channelID string) *maxWebhookState {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.maxKey[channelID]
	if !ok {
		st = &maxWebhookState{
			drafts:   newIntakeDrafts(),
			receipts: newMessageReceipts(),
			assets:   make(map[int64]string),
			otp:      make(map[int64]otpPending),
		}
		s.maxKey[channelID] = st
	}
	return st
}

// HandleTelegramWebhookUpdate decodes a single Telegram webhook JSON update and
// processes it in the tenant's context.
func HandleTelegramWebhookUpdate(
	ctx context.Context,
	tenantID string,
	channelID string,
	token string,
	payload []byte,
	builderConfig settings.Loader,
	service EmployeeTickets,
	ingest IngestFunc,
	store *WebhookDraftStore,
	commandOverride ...func(context.Context, string, any) error,
) error {
	var update telegramUpdate
	if err := json.Unmarshal(payload, &update); err != nil {
		return fmt.Errorf("invalid telegram webhook payload: %w", err)
	}
	ctx = security.WithTenantID(ctx, tenantID)
	var drafts *telegramDrafts
	if store != nil {
		drafts = store.telegramDrafts(channelID)
	} else {
		drafts = newTelegramDrafts()
	}
	cmd := func(c context.Context, method string, body any) error {
		return telegramCommand(c, token, method, body)
	}
	if len(commandOverride) > 0 && commandOverride[0] != nil {
		cmd = commandOverride[0]
	}
	return handleTelegramEmployee(ctx, update, service, builderConfig, ingest, cmd, drafts)
}

// HandleMaxWebhookUpdate decodes a single MAX webhook JSON update and processes
// bot_started, message_callback, and message_created events in tenant context.
func HandleMaxWebhookUpdate(
	ctx context.Context,
	tenantID string,
	channelID string,
	cfg Config,
	payload []byte,
	service EmployeeTickets,
	ingest IngestFunc,
	store *WebhookDraftStore,
	sendOverride ...func(context.Context, string, string, string) error,
) error {
	var update maxUpdate
	if err := json.Unmarshal(payload, &update); err != nil {
		return fmt.Errorf("invalid max webhook payload: %w", err)
	}
	ctx = security.WithTenantID(ctx, tenantID)
	cfg.TenantID = tenantID

	var st *maxWebhookState
	if store != nil {
		st = store.maxState(channelID)
	} else {
		st = &maxWebhookState{
			drafts:   newIntakeDrafts(),
			receipts: newMessageReceipts(),
			assets:   make(map[int64]string),
			otp:      make(map[int64]otpPending),
		}
	}
	st.mu.Lock()
	defer st.mu.Unlock()

	sendText := func(targetType, targetID, text string) error {
		if len(sendOverride) > 0 && sendOverride[0] != nil {
			return sendOverride[0](ctx, targetType, targetID, text)
		}
		return sendMaxMessage(ctx, cfg, targetType, targetID, text)
	}

	if update.UpdateType == "message_callback" {
		if update.Callback != nil {
			st.drafts.close(update.Callback.User.UserID)
			delete(st.assets, update.Callback.User.UserID)
			delete(st.otp, update.Callback.User.UserID)
		}
		if len(sendOverride) > 0 && sendOverride[0] != nil {
			return nil
		}
		return handleMaxCallback(ctx, cfg, update, service)
	}

	if update.UpdateType == "bot_started" {
		userID := update.User.UserID
		if userID == 0 {
			userID = update.Message.Sender.UserID
		}
		st.drafts.close(userID)
		delete(st.assets, userID)
		delete(st.otp, userID)
		if userID == 0 {
			return nil
		}
		sender := fmt.Sprintf("max:%d", userID)
		p := strings.TrimSpace(update.Payload)
		if strings.HasPrefix(p, "asset_") {
			if accessSvc, ok := service.(BotRequesterAccess); ok {
				if access, err := accessSvc.BotAccessCheck(ctx, sender); err == nil {
					if access.Suspended {
						return sendText("user_id", strconv.FormatInt(userID, 10), security.WorkspaceSuspendedReply)
					}
					if assetID, okAsset := parseAssetDeepLink(p); okAsset {
						if asset, aErr := accessSvc.BotAssetInfo(ctx, assetID); aErr == nil {
							st.assets[userID] = asset.ID
							return sendText("user_id", strconv.FormatInt(userID, 10), formatAssetPrompt(asset))
						}
					}
				}
			}
		}
		return sendText("user_id", strconv.FormatInt(userID, 10), StartReplyText(ctx, cfg.BuilderConfig))
	}

	if update.UpdateType != "message_created" || update.Message.Sender.IsBot {
		return nil
	}
	text := strings.TrimSpace(update.Message.Body.Text)
	if text == "" {
		return nil
	}
	userID := update.Message.Sender.UserID
	if userID == 0 {
		return nil
	}
	sender := fmt.Sprintf("max:%d", userID)
	targetID := strconv.FormatInt(userID, 10)
	if update.Message.Body.MID != "" && !st.receipts.accept(sender+"\x00"+update.Message.Body.MID) {
		return nil
	}

	if accessSvc, ok := service.(BotRequesterAccess); ok {
		if access, err := accessSvc.BotAccessCheck(ctx, sender); err == nil {
			if access.Suspended {
				return sendText("user_id", targetID, security.WorkspaceSuspendedReply)
			}
			if assetID, okAsset := parseAssetDeepLink(text); okAsset {
				if asset, aErr := accessSvc.BotAssetInfo(ctx, assetID); aErr == nil {
					st.assets[userID] = asset.ID
					return sendText("user_id", targetID, formatAssetPrompt(asset))
				}
				return sendText("user_id", targetID, "Объект по QR-коду не найден или отключён.")
			}
		}
	}

	req := models.IngestRequest{
		Channel:             "bot",
		Sender:              sender,
		AssetID:             st.assets[userID],
		Message:             text,
		RequireConfirmation: true,
	}
	if update.Message.Body.MID != "" {
		req.IdempotencyKey = "max-message:" + update.Message.Body.MID
	}
	res, err := ingest(ctx, req)
	if err != nil {
		return sendText("user_id", targetID, botIngestErrorMessage(err))
	}
	delete(st.assets, userID)
	return sendText("user_id", targetID, res.ReplyText)
}
