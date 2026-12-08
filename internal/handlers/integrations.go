package handlers

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/mail"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"flowops-ai/internal/channels"
	"flowops-ai/internal/security"
	"flowops-ai/internal/settings"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

type IntegrationsHandler struct {
	db              *pgxpool.Pool
	restartChannels func(string, map[string]string)
	channelLoader   func(context.Context, string) (channels.Config, error)
	validateChannel func(context.Context, string, map[string]string) (string, string, map[string]string, error)
	httpClient      *http.Client
	telegramAPIBase string
	maxAPIBase      string
	checkEmail      func(context.Context, string, string, string, string) error
	channelStore    channelSettingsStore
}

type channelSettingsStore interface {
	LoadChannelSettings(ctx context.Context, tenant string) (raw []byte, metadataRaw []byte, err error)
	SaveChannelSettings(ctx context.Context, tenant, channel string, identities []string, label string, sealedValues map[string]string, metadata map[string]string) error
	DeleteChannelSettings(ctx context.Context, tenant, channel string, keys []string) error
	SaveChannelMetadata(ctx context.Context, tenant, channel string, metadata map[string]string) error
}

var errChannelConflict = errors.New("channel conflict")

type channelConflictError struct {
	label string
}

func (e *channelConflictError) Error() string {
	return fmt.Sprintf("Этот канал (%s) уже используется в другом рабочем пространстве", e.label)
}

func (e *channelConflictError) Unwrap() error { return errChannelConflict }

func NewIntegrationsHandler(db *pgxpool.Pool) *IntegrationsHandler {
	return &IntegrationsHandler{db: db}
}

func (h *IntegrationsHandler) WithChannelRestart(restart func(string, map[string]string)) *IntegrationsHandler {
	h.restartChannels = restart
	return h
}

func (h *IntegrationsHandler) WithChannelLoader(loader func(context.Context, string) (channels.Config, error)) *IntegrationsHandler {
	h.channelLoader = loader
	return h
}

func (h *IntegrationsHandler) WithChannelValidator(validate func(context.Context, string, map[string]string) (string, string, map[string]string, error)) *IntegrationsHandler {
	h.validateChannel = validate
	return h
}

func (h *IntegrationsHandler) LoadBuilderConfig(ctx context.Context) (settings.BuilderConfig, error) {
	return settings.LoadBuilderConfig(ctx, func(ctx context.Context) ([]byte, error) {
		var raw []byte
		err := h.db.QueryRow(ctx, `SELECT builder_config FROM app_settings WHERE tenant_id=$1 AND id=TRUE`, security.TenantID(ctx)).Scan(&raw)
		return raw, err
	})
}

type apiKey struct {
	ID            int    `json:"id"`
	Name          string `json:"name"`
	KeyPrefix     string `json:"key_prefix"`
	Scope         string `json:"scope"`
	AllowedOrigin string `json:"allowed_origin"`
	IsActive      bool   `json:"is_active"`
	CreatedAt     any    `json:"created_at"`
	LastUsedAt    any    `json:"last_used_at"`
}

func (h *IntegrationsHandler) Keys(w http.ResponseWriter, r *http.Request) {
	if !h.operatorAuthorized(w, r) {
		return
	}
	switch r.Method {
	case http.MethodGet:
		rows, err := h.db.Query(r.Context(), `SELECT id,name,key_prefix,scope,allowed_origin,is_active,created_at,last_used_at FROM api_keys WHERE tenant_id=$1 ORDER BY created_at DESC,id DESC`, security.TenantID(r.Context()))
		if err != nil {
			writeError(w, 500, "failed to list API keys")
			return
		}
		defer rows.Close()
		keys := make([]apiKey, 0)
		for rows.Next() {
			var key apiKey
			if err := rows.Scan(&key.ID, &key.Name, &key.KeyPrefix, &key.Scope, &key.AllowedOrigin, &key.IsActive, &key.CreatedAt, &key.LastUsedAt); err != nil {
				writeError(w, 500, "failed to read API keys")
				return
			}
			keys = append(keys, key)
		}
		writeJSON(w, 200, keys)
	case http.MethodPost:
		var request struct {
			Name          string `json:"name"`
			Scope         string `json:"scope"`
			AllowedOrigin string `json:"allowed_origin"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&request); err != nil {
			writeError(w, 400, "invalid JSON body")
			return
		}
		request.Name = strings.TrimSpace(request.Name)
		request.AllowedOrigin = strings.TrimSpace(request.AllowedOrigin)
		if request.Name == "" || len(request.Name) > 120 || (request.Scope != "widget" && request.Scope != "ingest") {
			writeError(w, 400, "name and valid scope (widget or ingest) are required")
			return
		}
		if request.Scope == "widget" {
			canonical, err := canonicalOrigin(request.AllowedOrigin)
			if err != nil {
				writeError(w, 400, "widget keys require an allowed_origin origin (http/https scheme and host only)")
				return
			}
			request.AllowedOrigin = canonical
		} else if request.AllowedOrigin != "" {
			writeError(w, 400, "allowed_origin is only supported for widget keys")
			return
		}
		secret := make([]byte, 32)
		if _, err := rand.Read(secret); err != nil {
			writeError(w, 500, "failed to generate API key")
			return
		}
		full := "flw_" + base64.RawURLEncoding.EncodeToString(secret)
		sum := sha256.Sum256([]byte(full))
		prefix := full[:12]
		var id int
		if err := h.db.QueryRow(r.Context(), `INSERT INTO api_keys(tenant_id,name,key_prefix,key_hash,scope,allowed_origin) VALUES($1,$2,$3,$4,$5,$6) RETURNING id`, security.TenantID(r.Context()), request.Name, prefix, hex.EncodeToString(sum[:]), request.Scope, request.AllowedOrigin).Scan(&id); err != nil {
			writeError(w, 500, "failed to issue API key")
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"id": id, "name": request.Name, "key_prefix": prefix, "scope": request.Scope, "allowed_origin": request.AllowedOrigin, "key": full})
	default:
		w.Header().Set("Allow", "GET, POST")
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func canonicalOrigin(value string) (string, error) {
	parsed, err := url.ParseRequestURI(value)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.User != nil || parsed.Path != "" && parsed.Path != "/" || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", errors.New("invalid origin")
	}
	host := strings.ToLower(parsed.Hostname())
	if host == "" {
		return "", errors.New("invalid origin")
	}
	port := parsed.Port()
	if port != "" && !((parsed.Scheme == "https" && port == "443") || (parsed.Scheme == "http" && port == "80")) {
		host = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return strings.ToLower(parsed.Scheme) + "://" + host, nil
}

var hexColor = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

func (h *IntegrationsHandler) WidgetConfig(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, OPTIONS, PUT")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
	w.Header().Set("Vary", "Origin")
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method == http.MethodPut {
		var input struct {
			Title    string `json:"title"`
			Color    string `json:"color"`
			Greeting string `json:"greeting"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&input); err != nil {
			writeError(w, 400, "invalid JSON body")
			return
		}
		input.Title = strings.TrimSpace(input.Title)
		input.Greeting = strings.TrimSpace(input.Greeting)
		if input.Title == "" || len(input.Title) > 100 || input.Greeting == "" || len(input.Greeting) > 500 || !hexColor.MatchString(input.Color) {
			writeError(w, 400, "title, greeting and a six-digit HEX color are required")
			return
		}
		if _, err := h.db.Exec(r.Context(), `INSERT INTO app_settings(tenant_id,id,widget_title,widget_color,widget_greeting) VALUES($4,TRUE,$1,$2,$3) ON CONFLICT (tenant_id,id) DO UPDATE SET widget_title=EXCLUDED.widget_title,widget_color=EXCLUDED.widget_color,widget_greeting=EXCLUDED.widget_greeting`, input.Title, input.Color, input.Greeting, security.TenantID(r.Context())); err != nil {
			writeError(w, 500, "failed to save widget settings")
			return
		}
		writeJSON(w, 200, map[string]string{"title": input.Title, "color": input.Color, "greeting": input.Greeting})
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET, OPTIONS, PUT")
		writeError(w, 405, "method not allowed")
		return
	}
	var title, color, greeting string
	if err := h.db.QueryRow(r.Context(), `SELECT widget_title,widget_color,widget_greeting FROM app_settings WHERE tenant_id=$1 AND id=TRUE`, security.TenantID(r.Context())).Scan(&title, &color, &greeting); err != nil {
		writeError(w, 500, "failed to load widget settings")
		return
	}
	writeJSON(w, 200, map[string]string{"title": title, "color": color, "greeting": greeting})
}

func (h *IntegrationsHandler) RevokeKey(w http.ResponseWriter, r *http.Request) {
	if !h.operatorAuthorized(w, r) {
		return
	}
	id, err := strconv.Atoi(r.PathValue("id"))
	if err != nil || id < 1 {
		writeError(w, 400, "invalid API key id")
		return
	}
	tag, err := h.db.Exec(r.Context(), `UPDATE api_keys SET is_active=FALSE WHERE id=$1 AND tenant_id=$2 AND is_active=TRUE`, id, security.TenantID(r.Context()))
	if err != nil {
		writeError(w, 500, "failed to revoke API key")
		return
	}
	if tag.RowsAffected() == 0 {
		writeError(w, 404, "API key not found")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *IntegrationsHandler) BuilderSettings(w http.ResponseWriter, r *http.Request) {
	if !h.operatorAuthorized(w, r) {
		return
	}
	if r.Method == http.MethodGet {
		config, err := h.LoadBuilderConfig(r.Context())
		if err != nil {
			writeError(w, 500, "failed to load constructor settings")
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(config)
		return
	}
	if r.Method != http.MethodPut {
		w.Header().Set("Allow", "GET, PUT")
		writeError(w, 405, "method not allowed")
		return
	}
	var input struct {
		Departments []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
		} `json:"departments"`
		Tone            string `json:"tone"`
		StartTemplate   string `json:"start_template"`
		HandoffTemplate string `json:"handoff_template"`
		Signature       string `json:"signature"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<18))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		writeError(w, 400, "invalid JSON body")
		return
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		writeError(w, 400, "invalid JSON body")
		return
	}
	if len(input.Departments) > 1000 || (input.Tone != "friendly" && input.Tone != "formal" && input.Tone != "concise" && input.Tone != "warm") || len(input.StartTemplate) > 2000 || len(input.HandoffTemplate) > 2000 || len(input.Signature) > 500 {
		writeError(w, 400, "constructor settings are invalid or exceed limits")
		return
	}
	seen := map[string]bool{}
	for index, department := range input.Departments {
		name := strings.TrimSpace(department.Name)
		if !validDepartment(name) || len(name) > 80 || len(department.Description) > 500 || seen[strings.ToLower(name)] {
			writeError(w, 400, "department names must be unique and valid")
			return
		}
		seen[strings.ToLower(name)] = true
		input.Departments[index].Name = name
	}
	data, err := json.Marshal(input)
	if err != nil {
		writeError(w, 400, "invalid settings")
		return
	}
	if _, err := h.db.Exec(r.Context(), `INSERT INTO app_settings(tenant_id,id,builder_config) VALUES($2,TRUE,$1::jsonb) ON CONFLICT (tenant_id,id) DO UPDATE SET builder_config=EXCLUDED.builder_config`, string(data), security.TenantID(r.Context())); err != nil {
		writeError(w, 500, "failed to save constructor settings")
		return
	}
	writeJSON(w, 200, map[string]bool{"saved": true})
}

// Channel settings are operator-only; secret values are never returned by GET.
func (h *IntegrationsHandler) ChannelSettings(w http.ResponseWriter, r *http.Request) {
	if !h.operatorAuthorized(w, r) {
		return
	}
	if r.Method == http.MethodGet {
		tenant := security.TenantID(r.Context())
		raw, metadataRaw, err := h.store().LoadChannelSettings(r.Context(), tenant)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			writeError(w, 500, "Не удалось загрузить настройки каналов связи")
			return
		}
		values := h.effectiveChannelValues(r.Context(), tenant, raw)
		configured := map[string]bool{}
		for _, key := range []string{"telegram_token", "max_token", "mail_user", "mail_imap_host", "mail_smtp_host"} {
			configured[key] = strings.TrimSpace(values[key]) != ""
		}
		metadata := map[string]map[string]string{}
		if len(metadataRaw) > 0 {
			_ = json.Unmarshal(metadataRaw, &metadata)
		}
		ensureChannelMeta := func(ch string) map[string]string {
			entry := metadata[ch]
			if entry == nil {
				entry = map[string]string{}
				metadata[ch] = entry
			}
			if strings.TrimSpace(entry["status"]) == "" {
				entry["status"] = "connected"
			}
			return entry
		}
		if configured["telegram_token"] {
			ensureChannelMeta("telegram")
		}
		if configured["max_token"] {
			ensureChannelMeta("max")
		}
		if configured["mail_user"] && configured["mail_imap_host"] && configured["mail_smtp_host"] {
			entry := ensureChannelMeta("email")
			if strings.TrimSpace(entry["email_user"]) == "" {
				entry["email_user"] = strings.TrimSpace(values["mail_user"])
			}
			if strings.TrimSpace(entry["mail_imap_host"]) == "" {
				entry["mail_imap_host"] = strings.TrimSpace(values["mail_imap_host"])
			}
			if strings.TrimSpace(entry["mail_smtp_host"]) == "" {
				entry["mail_smtp_host"] = strings.TrimSpace(values["mail_smtp_host"])
			}
		}
		for _, channel := range metadata {
			channel["last_error"] = security.SafeChannelError(channel["last_error"])
		}
		writeJSON(w, 200, map[string]any{"configured": configured, "channels": metadata})
		return
	}
	if r.Method != http.MethodPut {
		w.Header().Set("Allow", "GET, PUT")
		writeError(w, 405, "Метод не поддерживается")
		return
	}
	var values map[string]string
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&values); err != nil {
		writeError(w, 400, "Некорректный формат JSON")
		return
	}
	for key, value := range values {
		if key != "telegram_token" && key != "max_token" && key != "mail_imap_host" && key != "mail_smtp_host" && key != "mail_user" && key != "mail_password" || len(value) > 4096 || strings.ContainsAny(value, "\r\n\x00") {
			writeError(w, 400, "Некорректные параметры канала связи")
			return
		}
	}
	tenant := security.TenantID(r.Context())
	channel := channelFromSubmission(values)
	if channel == "" {
		writeError(w, 400, "Передайте настройки только одного канала за один запрос")
		return
	}
	switch channel {
	case "telegram":
		values["telegram_token"] = strings.TrimSpace(values["telegram_token"])
	case "max":
		values["max_token"] = strings.TrimSpace(values["max_token"])
	case "email":
		values["mail_imap_host"] = strings.TrimSpace(values["mail_imap_host"])
		values["mail_smtp_host"] = strings.TrimSpace(values["mail_smtp_host"])
		values["mail_user"] = strings.ToLower(strings.TrimSpace(values["mail_user"]))
		if strings.TrimSpace(values["mail_password"]) == "" {
			saved := h.loadChannelConfig(r.Context(), tenant)
			savedIMAP := strings.TrimSpace(saved["mail_imap_host"])
			savedSMTP := strings.TrimSpace(saved["mail_smtp_host"])
			savedUser := strings.ToLower(strings.TrimSpace(saved["mail_user"]))
			savedPass := saved["mail_password"]
			if values["mail_imap_host"] == "" && values["mail_smtp_host"] == "" && values["mail_user"] == "" &&
				savedIMAP != "" && savedSMTP != "" && savedUser != "" && strings.TrimSpace(savedPass) != "" {
				values["mail_imap_host"] = savedIMAP
				values["mail_smtp_host"] = savedSMTP
				values["mail_user"] = savedUser
				values["mail_password"] = savedPass
			} else if strings.EqualFold(values["mail_imap_host"], savedIMAP) &&
				strings.EqualFold(values["mail_smtp_host"], savedSMTP) &&
				strings.EqualFold(values["mail_user"], savedUser) &&
				strings.TrimSpace(savedPass) != "" {
				values["mail_password"] = savedPass
			} else if savedIMAP != "" || savedSMTP != "" || savedUser != "" {
				if values["mail_imap_host"] != "" && values["mail_smtp_host"] != "" && values["mail_user"] != "" {
					writeError(w, http.StatusBadRequest, "При изменении почтового ящика или серверов IMAP/SMTP укажите пароль приложения заново.")
					return
				}
			}
		}
	}
	identity, label, metadata, err := h.validateChannelIdentity(r.Context(), channel, values)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	identities := []string{identity}
	if channel == "telegram" || channel == "max" {
		tokenKey := "telegram_token"
		if channel == "max" {
			tokenKey = "max_token"
		}
		identities = append(identities, channels.ChannelTokenIdentity(channel, values[tokenKey]))
	}
	sealedValues, sealErr := security.SealChannelConfig(tenant, values)
	if sealErr != nil {
		writeError(w, 500, "Не удалось зашифровать учётные данные канала")
		return
	}
	if err := h.store().SaveChannelSettings(r.Context(), tenant, channel, identities, label, sealedValues, metadata); err != nil {
		if errors.Is(err, errChannelConflict) {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		writeError(w, 500, "Не удалось сохранить настройки канала")
		return
	}
	if h.restartChannels != nil {
		h.restartChannels(tenant, values)
	}
	writeJSON(w, 200, map[string]bool{"saved": true, "restart_required": true})
}

func (h *IntegrationsHandler) DeleteChannel(w http.ResponseWriter, r *http.Request) {
	if !h.operatorAuthorized(w, r) {
		return
	}
	channel := r.PathValue("channel")
	keys := map[string][]string{"telegram": {"telegram_token"}, "max": {"max_token"}, "email": {"mail_imap_host", "mail_smtp_host", "mail_user", "mail_password"}}
	selected, ok := keys[channel]
	if !ok {
		writeError(w, http.StatusBadRequest, "Неизвестный канал связи")
		return
	}
	tenant := security.TenantID(r.Context())
	if err := h.store().DeleteChannelSettings(r.Context(), tenant, channel, selected); err != nil {
		writeError(w, 500, "Не удалось отключить канал связи")
		return
	}
	if h.restartChannels != nil {
		changed := make(map[string]string, len(selected))
		for _, key := range selected {
			changed[key] = ""
		}
		h.restartChannels(tenant, changed)
	}
	writeJSON(w, http.StatusOK, map[string]bool{"disabled": true})
}

func mustJSON(value any) string { data, _ := json.Marshal(value); return string(data) }

func channelFromSubmission(values map[string]string) string {
	if len(values) == 0 {
		return ""
	}
	seen := map[string]bool{}
	for key := range values {
		switch key {
		case "telegram_token":
			seen["telegram"] = true
		case "max_token":
			seen["max"] = true
		case "mail_imap_host", "mail_smtp_host", "mail_user", "mail_password":
			seen["email"] = true
		}
	}
	if len(seen) != 1 {
		return ""
	}
	for ch := range seen {
		return ch
	}
	return ""
}

func (h *IntegrationsHandler) loadChannelConfig(ctx context.Context, tenant string) map[string]string {
	raw, _, _ := h.store().LoadChannelSettings(ctx, tenant)
	return h.effectiveChannelValues(ctx, tenant, raw)
}

func (h *IntegrationsHandler) effectiveChannelValues(ctx context.Context, tenant string, raw []byte) map[string]string {
	values := map[string]string{}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &values)
		values = security.OpenChannelConfig(tenant, values)
	}
	if h.channelLoader != nil {
		if cfg, err := h.channelLoader(ctx, tenant); err == nil {
			values["telegram_token"] = cfg.TelegramToken
			values["max_token"] = cfg.MaxToken
			values["mail_imap_host"] = cfg.MailIMAPHost
			values["mail_smtp_host"] = cfg.MailSMTPHost
			values["mail_user"] = cfg.MailUser
			values["mail_password"] = cfg.MailPassword
		}
	}
	return values
}

var telegramTokenPattern = regexp.MustCompile(`^[0-9]{3,20}:[A-Za-z0-9_-]{10,256}$`)

func (h *IntegrationsHandler) validateAndIdentifyChannel(ctx context.Context, channel string, values map[string]string) (string, string, map[string]string, error) {
	switch channel {
	case "telegram":
		token := strings.TrimSpace(values["telegram_token"])
		if token == "" {
			return "", "", nil, errors.New("Укажите токен Telegram-бота (его можно получить у @BotFather).")
		}
		if !telegramTokenPattern.MatchString(token) {
			return "", "", nil, errors.New("Неверный формат токена Telegram-бота. Укажите токен вида 123456789:AAH... без префикса bot и пробелов.")
		}
		tgBase := strings.TrimRight(strings.TrimSpace(h.telegramAPIBase), "/")
		if tgBase == "" {
			if envBase := strings.TrimRight(strings.TrimSpace(os.Getenv("TELEGRAM_API_URL")), "/"); envBase != "" {
				tgBase = envBase
			} else {
				tgBase = "https://api.telegram.org"
			}
		}
		var payload struct {
			OK     bool `json:"ok"`
			Result struct {
				ID        int64  `json:"id"`
				Username  string `json:"username"`
				FirstName string `json:"first_name"`
			} `json:"result"`
			Description string `json:"description"`
		}
		if err := h.getJSON(ctx, tgBase+"/bot"+token+"/getMe", "", &payload, false); err != nil {
			return "", "", nil, errors.New(classifyRemoteAPIError("Telegram", err))
		}
		if !payload.OK || payload.Result.ID == 0 {
			return "", "", nil, errors.New("Сервер Telegram не подтвердил данные бота. Проверьте актуальность токена у @BotFather.")
		}
		var webhook struct {
			OK     bool `json:"ok"`
			Result struct {
				URL string `json:"url"`
			} `json:"result"`
		}
		_ = h.getJSON(ctx, tgBase+"/bot"+token+"/getWebhookInfo", "", &webhook, false)
		identity := fmt.Sprintf("tg:%d", payload.Result.ID)
		label := "@" + payload.Result.Username
		if payload.Result.Username == "" {
			label = payload.Result.FirstName
		}
		meta := map[string]string{"bot_id": fmt.Sprint(payload.Result.ID), "bot_username": payload.Result.Username, "bot_name": payload.Result.FirstName, "status": "connected", "last_error": ""}
		if webhook.Result.URL != "" {
			meta["last_error"] = "Установлен webhook: " + webhook.Result.URL
			meta["status"] = "warning"
		}
		return identity, label, meta, nil
	case "max":
		token := strings.TrimSpace(values["max_token"])
		if token == "" {
			return "", "", nil, errors.New("Укажите токен бота MAX.")
		}
		if strings.ContainsAny(token, " \t\r\n\x00") || len(token) < 8 {
			return "", "", nil, errors.New("Неверный формат токена бота MAX. Удалите пробелы и проверьте токен.")
		}
		var payload struct {
			UserID    int64  `json:"user_id"`
			ID        int64  `json:"id"`
			Username  string `json:"username"`
			Name      string `json:"name"`
			FirstName string `json:"first_name"`
		}
		maxBase := strings.TrimRight(strings.TrimSpace(h.maxAPIBase), "/")
		if maxBase == "" {
			maxBase = strings.TrimRight(strings.TrimSpace(os.Getenv("MAX_API_URL")), "/")
		}
		if maxBase == "" {
			maxBase = "https://platform-api2.max.ru"
		}
		if !strings.HasPrefix(strings.ToLower(maxBase), "https://") {
			return "", "", nil, errors.New("Адрес MAX API должен использовать протокол HTTPS.")
		}
		if err := h.getJSON(ctx, maxBase+"/me", token, &payload, true); err != nil {
			return "", "", nil, errors.New(classifyRemoteAPIError("MAX", err))
		}
		id := payload.UserID
		if id == 0 {
			id = payload.ID
		}
		if id == 0 {
			return "", "", nil, errors.New("Сервер MAX не вернул идентификатор бота. Проверьте права и актуальность токена.")
		}
		name := payload.Name
		if name == "" {
			name = payload.FirstName
		}
		username := payload.Username
		if username != "" {
			username = "@" + username
		}
		if username == "" {
			username = name
		}
		return fmt.Sprintf("max:%d", id), username, map[string]string{"bot_id": fmt.Sprint(id), "bot_username": payload.Username, "bot_name": name, "status": "connected", "last_error": ""}, nil
	case "email":
		imapHost := strings.TrimSpace(values["mail_imap_host"])
		smtpHost := strings.TrimSpace(values["mail_smtp_host"])
		if imapHost == "" || smtpHost == "" {
			return "", "", nil, errors.New("Укажите адреса серверов IMAP и SMTP через «/», например: imap.mail.ru:993 / smtp.mail.ru:465.")
		}
		user := strings.TrimSpace(values["mail_user"])
		parsedUser, err := mail.ParseAddress(user)
		if err != nil || user == "" {
			return "", "", nil, errors.New("Укажите корректный адрес почтового ящика.")
		}
		if strings.TrimSpace(values["mail_password"]) == "" {
			return "", "", nil, errors.New("Укажите пароль приложения для почтового ящика.")
		}
		verifier := h.checkEmail
		if verifier == nil {
			verifier = channels.CheckEmailCredentials
		}
		if err := verifier(ctx, imapHost, smtpHost, user, values["mail_password"]); err != nil {
			safe := security.SafeChannelError(err.Error())
			if safe == "" {
				safe = "Не удалось проверить подключение к почтовым серверам IMAP/SMTP."
			}
			return "", "", nil, errors.New(safe)
		}
		host := strings.ToLower(imapHost)
		identity := "mail:" + strings.ToLower(parsedUser.Address) + "@" + host
		return identity, strings.ToLower(parsedUser.Address), map[string]string{
			"email_user":     parsedUser.Address,
			"mail_imap_host": imapHost,
			"mail_smtp_host": smtpHost,
			"status":         "connected",
			"last_error":     "",
		}, nil
	}
	return "", "", nil, errors.New("Неизвестный канал связи")
}

func (h *IntegrationsHandler) validateChannelIdentity(ctx context.Context, channel string, values map[string]string) (string, string, map[string]string, error) {
	if h.validateChannel != nil {
		return h.validateChannel(ctx, channel, values)
	}
	return h.validateAndIdentifyChannel(ctx, channel, values)
}

type remoteHTTPStatusError struct {
	Code int
}

func (e *remoteHTTPStatusError) Error() string {
	return fmt.Sprintf("HTTP %d", e.Code)
}

func (h *IntegrationsHandler) clientFor(useMaxCA bool) *http.Client {
	if h.httpClient != nil {
		return h.httpClient
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if useMaxCA {
		if caFile := strings.TrimSpace(os.Getenv("MAX_CA_FILE")); caFile != "" {
			roots, err := x509.SystemCertPool()
			if err != nil || roots == nil {
				roots = x509.NewCertPool()
			}
			if pemData, readErr := os.ReadFile(caFile); readErr == nil && roots.AppendCertsFromPEM(pemData) {
				tlsCfg.RootCAs = roots
			}
		}
	}
	transport.TLSClientConfig = tlsCfg
	return &http.Client{
		Timeout:   10 * time.Second,
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func (h *IntegrationsHandler) getJSON(ctx context.Context, endpoint, authorization string, target any, useMaxCA bool) error {
	checkCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(checkCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	if authorization != "" {
		request.Header.Set("Authorization", authorization)
	}
	response, err := h.clientFor(useMaxCA).Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
		return &remoteHTTPStatusError{Code: response.StatusCode}
	}
	return json.NewDecoder(io.LimitReader(response.Body, 8192)).Decode(target)
}

func classifyRemoteAPIError(service string, err error) string {
	if err == nil {
		return ""
	}
	var statusErr *remoteHTTPStatusError
	if errors.As(err, &statusErr) {
		switch statusErr.Code {
		case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
			if service == "Telegram" {
				return fmt.Sprintf("Токен Telegram-бота отклонён сервером Telegram (HTTP %d). Проверьте токен у @BotFather.", statusErr.Code)
			}
			return fmt.Sprintf("Токен бота %s отклонён сервером (HTTP %d). Проверьте актуальность токена.", service, statusErr.Code)
		case http.StatusTooManyRequests:
			return fmt.Sprintf("Сервер %s временно ограничил частоту запросов (HTTP 429). Повторите проверку через минуту.", service)
		default:
			if statusErr.Code >= 500 {
				return fmt.Sprintf("Сервер %s временно недоступен (HTTP %d). Повторите попытку позже.", service, statusErr.Code)
			}
			return fmt.Sprintf("Сервер %s вернул ошибку (HTTP %d). Проверьте параметры подключения.", service, statusErr.Code)
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Sprintf("Превышено время ожидания ответа от сервера %s. Проверьте доступ к сети, прокси или настройки файрвола.", service)
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return fmt.Sprintf("Превышено время ожидания ответа от сервера %s. Проверьте доступ к сети, прокси или настройки файрвола.", service)
	}
	var certInvalid x509.CertificateInvalidError
	var unknownAuth x509.UnknownAuthorityError
	var hostnameErr x509.HostnameError
	var recordErr tls.RecordHeaderError
	if errors.As(err, &certInvalid) || errors.As(err, &unknownAuth) || errors.As(err, &hostnameErr) || errors.As(err, &recordErr) {
		return fmt.Sprintf("Ошибка защищённого TLS-соединения с сервером %s. Проверьте сертификаты CA и системное время.", service)
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return fmt.Sprintf("Не удалось определить адрес сервера %s (ошибка DNS). Проверьте доступ к сети и настройки DNS.", service)
	}
	var syntaxErr *json.SyntaxError
	var typeErr *json.UnmarshalTypeError
	if errors.As(err, &syntaxErr) || errors.As(err, &typeErr) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return fmt.Sprintf("Сервер %s вернул некорректный ответ. Проверьте адрес API и параметры подключения.", service)
	}
	// Never echo *url.Error directly because Telegram URLs contain the bot token.
	if service == "Telegram" {
		return "Не удалось подключиться к серверу Telegram. Проверьте доступность api.telegram.org из сети сервера или контейнера."
	}
	return fmt.Sprintf("Не удалось подключиться к серверу %s. Проверьте сетевой доступ и адрес API.", service)
}

func (h *IntegrationsHandler) CheckChannel(w http.ResponseWriter, r *http.Request) {
	if !h.operatorAuthorized(w, r) {
		return
	}
	channel := r.PathValue("channel")
	if channel != "telegram" && channel != "max" && channel != "email" {
		writeError(w, 400, "Неизвестный канал связи")
		return
	}
	tenant := security.TenantID(r.Context())
	values := h.loadChannelConfig(r.Context(), tenant)
	_, _, metadata, err := h.validateChannelIdentity(r.Context(), channel, values)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "channel": channel, "message": security.SafeChannelError(err.Error())})
		return
	}
	if len(metadata) > 0 {
		_ = h.store().SaveChannelMetadata(r.Context(), tenant, channel, metadata)
	}
	response := map[string]any{"ok": true, "channel": channel, "metadata": metadata, "message": metadata["last_error"]}
	if v := strings.TrimSpace(metadata["bot_username"]); v != "" {
		response["bot_username"] = v
	}
	if v := strings.TrimSpace(metadata["bot_name"]); v != "" {
		response["bot_name"] = v
	}
	if v := strings.TrimSpace(metadata["email_user"]); v != "" {
		response["email_user"] = v
	}
	writeJSON(w, http.StatusOK, response)
}

func (h *IntegrationsHandler) store() channelSettingsStore {
	if h.channelStore != nil {
		return h.channelStore
	}
	return pgChannelSettingsStore{db: h.db}
}

type pgChannelSettingsStore struct {
	db *pgxpool.Pool
}

func (s pgChannelSettingsStore) LoadChannelSettings(ctx context.Context, tenant string) ([]byte, []byte, error) {
	if s.db == nil {
		return nil, nil, nil
	}
	var raw, metadataRaw []byte
	err := s.db.QueryRow(ctx, `SELECT channel_config,channel_metadata FROM app_settings WHERE tenant_id=$1 AND id=TRUE`, tenant).Scan(&raw, &metadataRaw)
	return raw, metadataRaw, err
}

func (s pgChannelSettingsStore) SaveChannelSettings(ctx context.Context, tenant, channel string, identities []string, label string, sealedValues map[string]string, metadata map[string]string) error {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	_, _ = tx.Exec(ctx, `DELETE FROM channel_bindings WHERE tenant_id=$1 AND channel=$2`, tenant, channel)
	for _, bindingIdentity := range identities {
		if _, err = tx.Exec(ctx, `INSERT INTO channel_bindings(identity,tenant_id,channel) VALUES($1,$2,$3)`, bindingIdentity, tenant, channel); err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23505" {
				_ = tx.Rollback(ctx)
				return &channelConflictError{label: label}
			}
			return err
		}
	}
	if _, err = tx.Exec(ctx, `INSERT INTO app_settings(tenant_id,id,channel_config,channel_metadata) VALUES($1,TRUE,$2::jsonb,$3::jsonb) ON CONFLICT (tenant_id,id) DO UPDATE SET channel_config=app_settings.channel_config || EXCLUDED.channel_config,channel_metadata=jsonb_set(app_settings.channel_metadata,ARRAY[$4],COALESCE(app_settings.channel_metadata->$4,'{}'::jsonb)||$5::jsonb,TRUE)`, tenant, mustJSON(sealedValues), `{}`, channel, mustJSON(metadata)); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s pgChannelSettingsStore) DeleteChannelSettings(ctx context.Context, tenant, channel string, selected []string) error {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var raw, metadataRaw []byte
	if err = tx.QueryRow(ctx, `SELECT channel_config,channel_metadata FROM app_settings WHERE tenant_id=$1 AND id=TRUE FOR UPDATE`, tenant).Scan(&raw, &metadataRaw); err != nil {
		return err
	}
	values, metadata := map[string]string{}, map[string]map[string]string{}
	_ = json.Unmarshal(raw, &values)
	_ = json.Unmarshal(metadataRaw, &metadata)
	for _, key := range selected {
		// Empty values explicitly suppress the default workspace .env fallback.
		values[key] = ""
	}
	delete(metadata, channel)
	if _, err = tx.Exec(ctx, `UPDATE app_settings SET channel_config=$1::jsonb,channel_metadata=$2::jsonb WHERE tenant_id=$3 AND id=TRUE`, mustJSON(values), mustJSON(metadata), tenant); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM channel_bindings WHERE tenant_id=$1 AND channel=$2`, tenant, channel); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s pgChannelSettingsStore) SaveChannelMetadata(ctx context.Context, tenant, channel string, metadata map[string]string) error {
	if s.db == nil {
		return nil
	}
	_, err := s.db.Exec(ctx, `INSERT INTO app_settings(tenant_id,id,channel_metadata) VALUES($3,TRUE,jsonb_build_object($1::text,$2::jsonb)) ON CONFLICT (tenant_id,id) DO UPDATE SET channel_metadata=jsonb_set(app_settings.channel_metadata,ARRAY[$1],COALESCE(app_settings.channel_metadata->$1,'{}'::jsonb)||$2::jsonb,TRUE)`, channel, mustJSON(metadata), tenant)
	return err
}

func (h *IntegrationsHandler) operatorAuthorized(w http.ResponseWriter, r *http.Request) bool {
	if p, ok := security.CurrentPrincipal(r.Context()); ok {
		if p.Role == "admin" {
			return true
		}
		writeError(w, http.StatusForbidden, "administrator access required")
		return false
	}
	if security.IsOperatorAuthenticated(r.Context()) {
		return true
	}
	// Keep handler-level callers safe when mounted in isolated unit tests; the
	// production router authenticates every request and supplies its tenant.
	token := os.Getenv("FLOWOPS_OPERATOR_TOKEN")
	supplied, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if len(token) < 32 || !ok || subtle.ConstantTimeCompare([]byte(token), []byte(supplied)) != 1 {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeError(w, http.StatusUnauthorized, "operator authorization required")
		return false
	}
	return true
}
