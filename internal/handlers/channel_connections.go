package handlers

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"flowops-ai/internal/channels"
	"flowops-ai/internal/cryptobox"
	"flowops-ai/internal/security"
	"flowops-ai/internal/settings"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ChannelConnectionsHandler serves encrypted per-tenant channel configuration
// APIs (/api/v1/channels*) and dynamic per-channel webhooks (/api/v1/webhooks/*).
type ChannelConnectionsHandler struct {
	db              *pgxpool.Pool
	store           channels.ConnectionStore
	manager         *channels.ChannelManager
	ingest          channels.IngestFunc
	employeeTickets channels.EmployeeTickets
	builderConfig   func(tenant string) settings.Loader
	envFallback     channels.Config
	envTenant       string
	masterKey       string // optional override for tests; defaults to cryptobox.MasterKeyFromEnv()
	drafts          *channels.WebhookDraftStore
	workspaceActive func(ctx context.Context, tenantID string) error
	tgCommandFn     func(ctx context.Context, method string, body any) error
	maxSendFn       func(ctx context.Context, targetType, targetID, text string) error
	nowFn           func() time.Time
}

func NewChannelConnectionsHandler(
	db *pgxpool.Pool,
	store channels.ConnectionStore,
	manager *channels.ChannelManager,
	ingest channels.IngestFunc,
	employeeTickets channels.EmployeeTickets,
) *ChannelConnectionsHandler {
	return &ChannelConnectionsHandler{
		db:              db,
		store:           store,
		manager:         manager,
		ingest:          ingest,
		employeeTickets: employeeTickets,
		drafts:          channels.NewWebhookDraftStore(),
	}
}

func (h *ChannelConnectionsHandler) WithEnvFallback(envTenant string, cfg channels.Config) *ChannelConnectionsHandler {
	h.envTenant = strings.TrimSpace(envTenant)
	if h.envTenant == "" {
		h.envTenant = "default"
	}
	h.envFallback = cfg
	return h
}

func (h *ChannelConnectionsHandler) WithBuilderConfigLoader(fn func(tenant string) settings.Loader) *ChannelConnectionsHandler {
	h.builderConfig = fn
	return h
}

func (h *ChannelConnectionsHandler) WithMasterKey(base64Key string) *ChannelConnectionsHandler {
	h.masterKey = strings.TrimSpace(base64Key)
	return h
}

func (h *ChannelConnectionsHandler) WithWorkspaceActiveCheck(fn func(ctx context.Context, tenantID string) error) *ChannelConnectionsHandler {
	h.workspaceActive = fn
	return h
}

func (h *ChannelConnectionsHandler) WithWebhookHooks(
	tgCmd func(ctx context.Context, method string, body any) error,
	maxSend func(ctx context.Context, targetType, targetID, text string) error,
) *ChannelConnectionsHandler {
	h.tgCommandFn = tgCmd
	h.maxSendFn = maxSend
	return h
}

func (h *ChannelConnectionsHandler) secretKey() string {
	if h.masterKey != "" {
		return h.masterKey
	}
	return cryptobox.MasterKeyFromEnv()
}

func (h *ChannelConnectionsHandler) now() time.Time {
	if h.nowFn != nil {
		return h.nowFn().UTC()
	}
	return time.Now().UTC()
}

func (h *ChannelConnectionsHandler) checkWorkspaceActive(ctx context.Context, tenantID string) error {
	if h.workspaceActive != nil {
		return h.workspaceActive(ctx, tenantID)
	}
	if h.db != nil {
		return security.CheckWorkspaceActive(ctx, h.db, tenantID)
	}
	return nil
}

func (h *ChannelConnectionsHandler) authorizeAdmin(w http.ResponseWriter, r *http.Request) (string, bool) {
	if p, ok := security.CurrentPrincipal(r.Context()); ok {
		if p.Role != "admin" {
			writeError(w, http.StatusForbidden, "Настройки каналов доступны только администратору организации.")
			return "", false
		}
		if !security.HasPermission(p, "integrations_manage") && !security.HasPermission(p, "settings_manage") {
			writeError(w, http.StatusForbidden, "Недостаточно прав для управления каналами.")
			return "", false
		}
		return p.TenantID, true
	}
	if security.IsOperatorAuthenticated(r.Context()) {
		return security.TenantID(r.Context()), true
	}
	writeError(w, http.StatusUnauthorized, "Необходима авторизация администратора.")
	return "", false
}

func (h *ChannelConnectionsHandler) envFallbackConfigured(tenantID, channelType string) bool {
	envTenant := h.envTenant
	if envTenant == "" {
		envTenant = "default"
	}
	if tenantID != envTenant {
		return false
	}
	switch channelType {
	case channels.ChannelTypeTelegram:
		return strings.TrimSpace(h.envFallback.TelegramToken) != ""
	case channels.ChannelTypeMax:
		return strings.TrimSpace(h.envFallback.MaxToken) != ""
	case channels.ChannelTypeEmail:
		return strings.TrimSpace(h.envFallback.MailIMAPHost) != "" && strings.TrimSpace(h.envFallback.MailSMTPHost) != "" && strings.TrimSpace(h.envFallback.MailUser) != ""
	default:
		return false
	}
}

func (h *ChannelConnectionsHandler) buildRuntimeConfig(tenantID string, conn channels.ChannelConnection, secrets channels.ChannelSecrets) channels.Config {
	base := channels.Config{
		TenantID:  tenantID,
		MaxAPIURL: strings.TrimSpace(os.Getenv("MAX_API_URL")),
		MaxCAFile: strings.TrimSpace(os.Getenv("MAX_CA_FILE")),
	}
	if h.envFallback.MaxAPIURL != "" {
		base.MaxAPIURL = h.envFallback.MaxAPIURL
	}
	if h.envFallback.MaxCAFile != "" {
		base.MaxCAFile = h.envFallback.MaxCAFile
	}
	if h.builderConfig != nil {
		base.BuilderConfig = h.builderConfig(tenantID)
	}
	return conn.ApplyToRuntimeConfig(base, secrets)
}

// List handles GET /api/v1/channels and returns secret-redacted views for
// Telegram, MAX, and Email. Raw tokens/passwords are never returned.
func (h *ChannelConnectionsHandler) List(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	tenantID, ok := h.authorizeAdmin(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()

	rows, err := h.store.ListByTenant(ctx, tenantID)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "Не удалось загрузить настройки каналов.")
		return
	}
	byType := map[string]channels.ChannelConnection{}
	for _, row := range rows {
		byType[row.ChannelType] = row
	}

	views := make([]channels.ChannelConnectionView, 0, 3)
	for _, ct := range []string{channels.ChannelTypeTelegram, channels.ChannelTypeMax, channels.ChannelTypeEmail} {
		if conn, exists := byType[ct]; exists {
			secrets, decErr := channels.OpenChannelSecrets(h.secretKey(), tenantID, ct, conn.SecretCiphertext)
			view := conn.ToView(secrets)
			if decErr != nil {
				view.Status = channels.ChannelStatusError
				view.LastError = "Не удалось расшифровать сохранённые учётные данные. Проверьте FLOWOPS_MASTER_SECRET_KEY или сохраните токен заново."
			}
			views = append(views, view)
			continue
		}
		fallback := h.envFallbackConfigured(tenantID, ct)
		status := channels.ChannelStatusUnconfigured
		if fallback {
			status = channels.ChannelStatusConnected
		}
		pub := channels.PublicConfig{}
		if ct == channels.ChannelTypeTelegram && fallback {
			pub.BotUsername = strings.TrimPrefix(strings.TrimSpace(os.Getenv("FLOWOPS_TELEGRAM_BOT_USERNAME")), "@")
		}
		if ct == channels.ChannelTypeEmail && fallback {
			pub.SMTPHost = h.envFallback.MailSMTPHost
			pub.IMAPHost = h.envFallback.MailIMAPHost
			pub.SMTPFrom = h.envFallback.MailUser
			pub.SMTPTLS = true
		}
		views = append(views, channels.ChannelConnectionView{
			ChannelType:      ct,
			Enabled:          fallback,
			DeliveryMode:     channels.DefaultDeliveryMode(ct),
			PublicConfig:     pub,
			Status:           status,
			UsingEnvFallback: fallback,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{"channels": views})
}

type updateChannelRequest struct {
	Enabled             *bool                 `json:"enabled"`
	DeliveryMode        string                `json:"delivery_mode"`
	PublicConfig        channels.PublicConfig `json:"public_config"`
	BotToken            string                `json:"bot_token"`
	WebhookSecret       string                `json:"webhook_secret"`
	SMTPUsername        string                `json:"smtp_username"`
	SMTPPassword        string                `json:"smtp_password"`
	IMAPUsername        string                `json:"imap_username"`
	IMAPPassword        string                `json:"imap_password"`
	ClearBotToken       bool                  `json:"clear_bot_token"`
	ClearWebhookSecret  bool                  `json:"clear_webhook_secret"`
	ClearSMTPPassword   bool                  `json:"clear_smtp_password"`
	ClearIMAPPassword   bool                  `json:"clear_imap_password"`
	RegenerateSecret    bool                  `json:"regenerate_webhook_secret"`
}

// Upsert handles PUT /api/v1/channels/{type}. Empty secret fields preserve
// previously stored encrypted secrets.
func (h *ChannelConnectionsHandler) Upsert(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	tenantID, ok := h.authorizeAdmin(w, r)
	if !ok {
		return
	}
	channelType := strings.ToLower(strings.TrimSpace(r.PathValue("type")))
	if !channels.ValidChannelType(channelType) {
		writeError(w, http.StatusBadRequest, "Неизвестный тип канала (допустимы telegram, max, email).")
		return
	}

	var req updateChannelRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Некорректный формат настроек канала.")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()

	existing, err := h.store.GetByTenantAndType(ctx, tenantID, channelType)
	hasExisting := err == nil
	if err != nil && !errors.Is(err, channels.ErrChannelNotFound) {
		writeError(w, http.StatusServiceUnavailable, "Не удалось прочитать текущую конфигурацию канала.")
		return
	}

	var secrets channels.ChannelSecrets
	if hasExisting && strings.TrimSpace(existing.SecretCiphertext) != "" {
		opened, openErr := channels.OpenChannelSecrets(h.secretKey(), tenantID, channelType, existing.SecretCiphertext)
		if openErr == nil {
			secrets = opened
		}
	}

	mode := strings.ToLower(strings.TrimSpace(req.DeliveryMode))
	if mode == "" {
		if hasExisting && existing.DeliveryMode != "" {
			mode = existing.DeliveryMode
		} else {
			mode = channels.DefaultDeliveryMode(channelType)
		}
	}
	if !channels.ValidDeliveryMode(channelType, mode) {
		writeError(w, http.StatusBadRequest, "Недопустимый режим доставки для выбранного канала.")
		return
	}

	enabled := false
	if req.Enabled != nil {
		enabled = *req.Enabled
	} else if hasExisting {
		enabled = existing.Enabled
	}

	pub := req.PublicConfig
	pub.BotUsername = strings.TrimPrefix(strings.TrimSpace(pub.BotUsername), "@")
	pub.BotName = strings.TrimSpace(pub.BotName)
	pub.WebhookBaseURL = strings.TrimRight(strings.TrimSpace(pub.WebhookBaseURL), "/")
	pub.SMTPHost = strings.TrimSpace(pub.SMTPHost)
	pub.SMTPFrom = strings.TrimSpace(pub.SMTPFrom)
	pub.IMAPHost = strings.TrimSpace(pub.IMAPHost)
	pub.IMAPFolder = strings.TrimSpace(pub.IMAPFolder)

	// Preserve discovered bot_username / bot_name if client didn't overwrite them.
	if hasExisting {
		if pub.BotUsername == "" {
			pub.BotUsername = existing.PublicConfig.BotUsername
		}
		if pub.BotName == "" {
			pub.BotName = existing.PublicConfig.BotName
		}
	}

	// Merge secrets: empty incoming secret preserves existing encrypted secret.
	if req.ClearBotToken {
		secrets.BotToken = ""
	} else if v := strings.TrimSpace(req.BotToken); v != "" {
		if len(v) > 4096 || strings.ContainsAny(v, "\r\n\x00") {
			writeError(w, http.StatusBadRequest, "Некорректный формат токена.")
			return
		}
		secrets.BotToken = v
	}

	if req.ClearWebhookSecret {
		secrets.WebhookSecret = ""
	} else if req.RegenerateSecret {
		secrets.WebhookSecret = channels.GenerateWebhookSecret()
	} else if v := strings.TrimSpace(req.WebhookSecret); v != "" {
		if len(v) > 512 || strings.ContainsAny(v, "\r\n\x00") {
			writeError(w, http.StatusBadRequest, "Некорректный секрет вебхука.")
			return
		}
		secrets.WebhookSecret = v
	}

	if v := strings.TrimSpace(req.SMTPUsername); v != "" {
		if len(v) > 320 || strings.ContainsAny(v, "\r\n\x00") {
			writeError(w, http.StatusBadRequest, "Некорректный логин SMTP.")
			return
		}
		secrets.SMTPUsername = v
	}
	if req.ClearSMTPPassword {
		secrets.SMTPPassword = ""
	} else if req.SMTPPassword != "" {
		if len(req.SMTPPassword) > 4096 || strings.ContainsAny(req.SMTPPassword, "\r\n\x00") {
			writeError(w, http.StatusBadRequest, "Некорректный пароль SMTP.")
			return
		}
		secrets.SMTPPassword = req.SMTPPassword
	}

	if v := strings.TrimSpace(req.IMAPUsername); v != "" {
		if len(v) > 320 || strings.ContainsAny(v, "\r\n\x00") {
			writeError(w, http.StatusBadRequest, "Некорректный логин IMAP.")
			return
		}
		secrets.IMAPUsername = v
	}
	if req.ClearIMAPPassword {
		secrets.IMAPPassword = ""
	} else if req.IMAPPassword != "" {
		if len(req.IMAPPassword) > 4096 || strings.ContainsAny(req.IMAPPassword, "\r\n\x00") {
			writeError(w, http.StatusBadRequest, "Некорректный пароль IMAP.")
			return
		}
		secrets.IMAPPassword = req.IMAPPassword
	}

	// Channel-specific validation.
	switch channelType {
	case channels.ChannelTypeTelegram, channels.ChannelTypeMax:
		if mode == channels.DeliveryModeWebhook && strings.TrimSpace(secrets.WebhookSecret) == "" {
			secrets.WebhookSecret = channels.GenerateWebhookSecret()
		}
		if enabled && strings.TrimSpace(secrets.BotToken) == "" {
			writeError(w, http.StatusBadRequest, "Укажите токен бота перед включением канала.")
			return
		}
	case channels.ChannelTypeEmail:
		if pub.SMTPFrom != "" {
			normFrom, fErr := channels.NormalizeEmailFrom(pub.SMTPFrom)
			if fErr != nil {
				writeError(w, http.StatusBadRequest, fErr.Error())
				return
			}
			pub.SMTPFrom = normFrom
		}
		if pub.SMTPHost != "" {
			port := pub.SMTPPort
			if port == 0 {
				port = 465
			}
			if _, vErr := channels.ValidateMailEndpoint(ctx, pub.SMTPHost, port); vErr != nil {
				writeError(w, http.StatusBadRequest, "SMTP: "+vErr.Error())
				return
			}
			pub.SMTPPort = port
		}
		if pub.IMAPHost != "" {
			port := pub.IMAPPort
			if port == 0 {
				port = 993
			}
			if _, vErr := channels.ValidateMailEndpoint(ctx, pub.IMAPHost, port); vErr != nil {
				writeError(w, http.StatusBadRequest, "IMAP: "+vErr.Error())
				return
			}
			pub.IMAPPort = port
		}
		if pub.IMAPFolder == "" {
			pub.IMAPFolder = "INBOX"
		}
		if enabled && pub.SMTPHost == "" && pub.IMAPHost == "" {
			writeError(w, http.StatusBadRequest, "Укажите адрес сервера SMTP или IMAP перед включением почты.")
			return
		}
	}

	ciphertext, sealErr := channels.SealChannelSecrets(h.secretKey(), tenantID, channelType, secrets)
	if sealErr != nil {
		writeError(w, http.StatusServiceUnavailable, sealErr.Error())
		return
	}

	status := channels.ChannelStatusPaused
	if !enabled {
		if ciphertext == "" && pub.SMTPHost == "" && pub.IMAPHost == "" {
			status = channels.ChannelStatusUnconfigured
		}
	} else if hasExisting && existing.Status == channels.ChannelStatusConnected {
		status = channels.ChannelStatusConnected
	} else {
		status = channels.ChannelStatusConnected
	}

	record := channels.ChannelConnection{
		ID:               existing.ID,
		TenantID:         tenantID,
		ChannelType:      channelType,
		Enabled:          enabled,
		DeliveryMode:     mode,
		PublicConfig:     pub,
		SecretCiphertext: ciphertext,
		Status:           status,
		LastCheckedAt:    existing.LastCheckedAt,
		LastError:        "",
	}
	saved, saveErr := h.store.Upsert(ctx, record)
	if saveErr != nil {
		writeError(w, http.StatusServiceUnavailable, "Не удалось сохранить настройки канала.")
		return
	}

	// Hot-reload polling worker in ChannelManager without server restart.
	if h.manager != nil {
		runtimeCfg := h.buildRuntimeConfig(tenantID, saved, secrets)
		h.manager.ConfigureChannel(tenantID, channelType, runtimeCfg)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"saved":   true,
		"channel": saved.ToView(secrets),
	})
}

// Delete handles DELETE /api/v1/channels/{type}: disables the channel and stops
// its background worker immediately.
func (h *ChannelConnectionsHandler) Delete(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	tenantID, ok := h.authorizeAdmin(w, r)
	if !ok {
		return
	}
	channelType := strings.ToLower(strings.TrimSpace(r.PathValue("type")))
	if !channels.ValidChannelType(channelType) {
		writeError(w, http.StatusBadRequest, "Неизвестный тип канала.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()

	if err := h.store.Disable(ctx, tenantID, channelType); err != nil {
		writeError(w, http.StatusServiceUnavailable, "Не удалось отключить канал.")
		return
	}
	if h.manager != nil {
		h.manager.Stop(tenantID, channelType)
	}
	writeJSON(w, http.StatusOK, map[string]any{"disabled": true, "channel_type": channelType})
}

// Test handles POST /api/v1/channels/{type}/test: verifies connectivity within
// <=10s, optionally registers Telegram/MAX webhook, auto-saves bot_username, and
// updates status/last_checked_at/last_error.
func (h *ChannelConnectionsHandler) Test(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	tenantID, ok := h.authorizeAdmin(w, r)
	if !ok {
		return
	}
	channelType := strings.ToLower(strings.TrimSpace(r.PathValue("type")))
	if !channels.ValidChannelType(channelType) {
		writeError(w, http.StatusBadRequest, "Неизвестный тип канала.")
		return
	}

	var input struct {
		RegisterWebhook bool `json:"register_webhook"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&input)
	}

	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()

	conn, err := h.store.GetByTenantAndType(ctx, tenantID, channelType)
	if errors.Is(err, channels.ErrChannelNotFound) {
		writeError(w, http.StatusBadRequest, "Сначала сохраните настройки канала.")
		return
	}
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "Не удалось загрузить настройки канала.")
		return
	}

	secrets, decErr := channels.OpenChannelSecrets(h.secretKey(), tenantID, channelType, conn.SecretCiphertext)
	if decErr != nil {
		_ = h.store.UpdateHealth(ctx, tenantID, channelType, channels.ChannelStatusError, decErr.Error(), h.now(), "", "")
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "status": channels.ChannelStatusError, "message": security.SafeChannelError(decErr.Error())})
		return
	}

	checkedAt := h.now()
	var botUsername, botName string
	var checkErr error
	webhookRegistered := false

	switch channelType {
	case channels.ChannelTypeTelegram:
		_, botUsername, botName, checkErr = channels.CheckTelegramConnection(ctx, secrets.BotToken)
		if checkErr == nil && input.RegisterWebhook && conn.DeliveryMode == channels.DeliveryModeWebhook {
			whURL := channels.BuildWebhookURL(conn.PublicConfig.WebhookBaseURL, channelType, conn.ID)
			if whErr := channels.RegisterTelegramWebhook(ctx, secrets.BotToken, whURL, secrets.WebhookSecret); whErr != nil {
				checkErr = whErr
			} else {
				webhookRegistered = true
			}
		}
	case channels.ChannelTypeMax:
		runtimeCfg := h.buildRuntimeConfig(tenantID, conn, secrets)
		runtimeCfg.MaxToken = secrets.BotToken
		_, botUsername, botName, checkErr = channels.CheckMaxConnection(ctx, runtimeCfg)
		if checkErr == nil && input.RegisterWebhook && conn.DeliveryMode == channels.DeliveryModeWebhook {
			whURL := channels.BuildWebhookURL(conn.PublicConfig.WebhookBaseURL, channelType, conn.ID)
			if whErr := channels.RegisterMaxWebhook(ctx, runtimeCfg, whURL, secrets.WebhookSecret); whErr != nil {
				checkErr = whErr
			} else {
				webhookRegistered = true
			}
		}
	case channels.ChannelTypeEmail:
		runtimeCfg := h.buildRuntimeConfig(tenantID, conn, secrets)
		// Allow testing even while enabled=false by temporarily applying endpoints/creds.
		tempConn := conn
		tempConn.Enabled = true
		runtimeCfg = h.buildRuntimeConfig(tenantID, tempConn, secrets)
		checkErr = channels.CheckEmailConnection(ctx, runtimeCfg)
	}

	if checkErr != nil {
		safeMsg := security.SafeChannelError(checkErr.Error())
		_ = h.store.UpdateHealth(ctx, tenantID, channelType, channels.ChannelStatusError, safeMsg, checkedAt, botUsername, botName)
		updated, _ := h.store.GetByTenantAndType(ctx, tenantID, channelType)
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":      false,
			"status":  channels.ChannelStatusError,
			"message": safeMsg,
			"channel": updated.ToView(secrets),
		})
		return
	}

	nextStatus := channels.ChannelStatusConnected
	if !conn.Enabled {
		nextStatus = channels.ChannelStatusPaused
	}
	_ = h.store.UpdateHealth(ctx, tenantID, channelType, nextStatus, "", checkedAt, botUsername, botName)
	updated, _ := h.store.GetByTenantAndType(ctx, tenantID, channelType)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                 true,
		"status":             nextStatus,
		"bot_username":       botUsername,
		"bot_name":           botName,
		"webhook_registered": webhookRegistered,
		"channel":            updated.ToView(secrets),
	})
}

// TelegramWebhook handles POST /api/v1/webhooks/telegram/{channel_id}.
func (h *ChannelConnectionsHandler) TelegramWebhook(w http.ResponseWriter, r *http.Request) {
	h.handleWebhook(w, r, channels.ChannelTypeTelegram)
}

// MaxWebhook handles POST /api/v1/webhooks/max/{channel_id}.
func (h *ChannelConnectionsHandler) MaxWebhook(w http.ResponseWriter, r *http.Request) {
	h.handleWebhook(w, r, channels.ChannelTypeMax)
}

func (h *ChannelConnectionsHandler) handleWebhook(w http.ResponseWriter, r *http.Request, expectedType string) {
	w.Header().Set("Cache-Control", "no-store")
	channelID := strings.TrimSpace(r.PathValue("channel_id"))
	if channelID == "" || len(channelID) > 128 {
		writeError(w, http.StatusNotFound, "Канал не найден.")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()

	conn, err := h.store.GetByID(ctx, channelID)
	if err != nil || conn.ChannelType != expectedType || !conn.Enabled || conn.DeliveryMode != channels.DeliveryModeWebhook {
		writeError(w, http.StatusNotFound, "Канал не найден или отключён.")
		return
	}

	if err := h.checkWorkspaceActive(ctx, conn.TenantID); err != nil {
		if errors.Is(err, security.ErrWorkspaceSuspended) {
			writeWorkspaceSuspended(w, security.WorkspaceSuspendedReply)
			return
		}
		writeError(w, http.StatusServiceUnavailable, "Не удалось проверить статус организации.")
		return
	}

	secrets, decErr := channels.OpenChannelSecrets(h.secretKey(), conn.TenantID, expectedType, conn.SecretCiphertext)
	if decErr != nil || strings.TrimSpace(secrets.WebhookSecret) == "" {
		writeError(w, http.StatusUnauthorized, "Секрет вебхука не настроен.")
		return
	}

	providedSecret := ""
	if expectedType == channels.ChannelTypeTelegram {
		providedSecret = strings.TrimSpace(r.Header.Get("X-Telegram-Bot-Api-Secret-Token"))
	} else {
		providedSecret = strings.TrimSpace(r.Header.Get("X-Max-Bot-Api-Secret"))
		if providedSecret == "" {
			providedSecret = strings.TrimSpace(r.Header.Get("X-Max-Webhook-Secret"))
		}
	}
	if subtle.ConstantTimeCompare([]byte(secrets.WebhookSecret), []byte(providedSecret)) != 1 {
		writeError(w, http.StatusUnauthorized, "Неверный секретный заголовок вебхука.")
		return
	}

	payload, readErr := io.ReadAll(http.MaxBytesReader(w, r.Body, 2<<20))
	if readErr != nil || len(payload) == 0 {
		writeError(w, http.StatusBadRequest, "Пустое или слишком большое тело вебхука.")
		return
	}

	var builderLoader settings.Loader
	if h.builderConfig != nil {
		builderLoader = h.builderConfig(conn.TenantID)
	}

	var handleErr error
	switch expectedType {
	case channels.ChannelTypeTelegram:
		handleErr = channels.HandleTelegramWebhookUpdate(
			ctx, conn.TenantID, conn.ID, secrets.BotToken, payload,
			builderLoader, h.employeeTickets, h.ingest, h.drafts, h.tgCommandFn,
		)
	case channels.ChannelTypeMax:
		runtimeCfg := h.buildRuntimeConfig(conn.TenantID, conn, secrets)
		handleErr = channels.HandleMaxWebhookUpdate(
			ctx, conn.TenantID, conn.ID, runtimeCfg, payload,
			h.employeeTickets, h.ingest, h.drafts, h.maxSendFn,
		)
	}
	if handleErr != nil {
		writeError(w, http.StatusBadRequest, "Не удалось обработать событие вебхука.")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
