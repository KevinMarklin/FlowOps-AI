package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"

	"flowops-ai/internal/channels"
	"flowops-ai/internal/security"
)

type memoryChannelStore struct {
	mu       sync.Mutex
	configs  map[string]map[string]string
	metadata map[string]map[string]map[string]string
	bindings map[string]struct {
		tenant  string
		channel string
	}
}

func newMemoryChannelStore() *memoryChannelStore {
	return &memoryChannelStore{
		configs:  map[string]map[string]string{},
		metadata: map[string]map[string]map[string]string{},
		bindings: map[string]struct {
			tenant  string
			channel string
		}{},
	}
}

func (s *memoryChannelStore) LoadChannelSettings(_ context.Context, tenant string) ([]byte, []byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg := s.configs[tenant]
	if cfg == nil {
		cfg = map[string]string{}
	}
	meta := s.metadata[tenant]
	if meta == nil {
		meta = map[string]map[string]string{}
	}
	raw, _ := json.Marshal(cfg)
	metaRaw, _ := json.Marshal(meta)
	return raw, metaRaw, nil
}

func (s *memoryChannelStore) SaveChannelSettings(_ context.Context, tenant, channel string, identities []string, label string, sealedValues map[string]string, metadata map[string]string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range identities {
		if existing, ok := s.bindings[id]; ok && existing.tenant != tenant {
			return &channelConflictError{label: label}
		}
	}
	for id, existing := range s.bindings {
		if existing.tenant == tenant && existing.channel == channel {
			delete(s.bindings, id)
		}
	}
	for _, id := range identities {
		s.bindings[id] = struct {
			tenant  string
			channel string
		}{tenant: tenant, channel: channel}
	}
	if s.configs[tenant] == nil {
		s.configs[tenant] = map[string]string{}
	}
	for k, v := range sealedValues {
		s.configs[tenant][k] = v
	}
	if s.metadata[tenant] == nil {
		s.metadata[tenant] = map[string]map[string]string{}
	}
	copied := make(map[string]string, len(metadata))
	for k, v := range metadata {
		copied[k] = v
	}
	s.metadata[tenant][channel] = copied
	return nil
}

func (s *memoryChannelStore) DeleteChannelSettings(_ context.Context, tenant, channel string, keys []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.configs[tenant] == nil {
		s.configs[tenant] = map[string]string{}
	}
	for _, key := range keys {
		s.configs[tenant][key] = ""
	}
	if s.metadata[tenant] != nil {
		delete(s.metadata[tenant], channel)
	}
	for id, existing := range s.bindings {
		if existing.tenant == tenant && existing.channel == channel {
			delete(s.bindings, id)
		}
	}
	return nil
}

func (s *memoryChannelStore) SaveChannelMetadata(_ context.Context, tenant, channel string, metadata map[string]string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.metadata[tenant] == nil {
		s.metadata[tenant] = map[string]map[string]string{}
	}
	if s.metadata[tenant][channel] == nil {
		s.metadata[tenant][channel] = map[string]string{}
	}
	for k, v := range metadata {
		s.metadata[tenant][channel][k] = v
	}
	return nil
}

func containsCyrillic(text string) bool {
	for _, r := range text {
		if unicode.In(r, unicode.Cyrillic) {
			return true
		}
	}
	return false
}

func assertRussianWithoutSecrets(t *testing.T, msg string, secrets ...string) {
	t.Helper()
	if strings.TrimSpace(msg) == "" || !containsCyrillic(msg) {
		t.Fatalf("expected Russian message, got %q", msg)
	}
	for _, bad := range []string{
		"Telegram token is invalid",
		"MAX token is invalid",
		"IMAP/SMTP login validation failed",
		"unknown channel",
		"remote check returned",
		"failed to ",
		"invalid JSON",
	} {
		if strings.Contains(msg, bad) {
			t.Fatalf("message still contains legacy English %q: %q", bad, msg)
		}
	}
	for _, secret := range secrets {
		if secret != "" && strings.Contains(msg, secret) {
			t.Fatalf("message leaked secret %q in %q", secret, msg)
		}
	}
}

func adminContext(tenant string) context.Context {
	return security.WithPrincipal(context.Background(), security.Principal{
		ID:       "admin-1",
		TenantID: tenant,
		Role:     "admin",
	})
}

func TestTelegramChannelCheckSaveRestartDisableAndErrors(t *testing.T) {
	t.Setenv("FLOWOPS_SECRET_KEY", "test-secret-key-for-channel-tests-32!!")
	validToken := "123456789:AAFakeValidTelegramToken_0123456789"
	rejectedToken := "987654321:AAFakeRejectedToken_01234567890"
	webhookURL := ""

	tgServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bot" + validToken + "/getMe":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"result": map[string]any{
					"id":         555001,
					"username":   "flowops_support_bot",
					"first_name": "FlowOps Bot",
				},
			})
		case "/bot" + validToken + "/getWebhookInfo":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":     true,
				"result": map[string]any{"url": webhookURL},
			})
		case "/bot" + rejectedToken + "/getMe":
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error_code": 401, "description": "Unauthorized"})
		default:
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error_code": 404, "description": "Not Found"})
		}
	}))
	defer tgServer.Close()

	store := newMemoryChannelStore()
	var restarted []map[string]string
	h := NewIntegrationsHandler(nil).WithChannelRestart(func(_ string, vals map[string]string) {
		restarted = append(restarted, vals)
	})
	h.channelStore = store
	h.httpClient = tgServer.Client()
	h.telegramAPIBase = tgServer.URL

	ctx := adminContext("t-tg")

	// 1. Check with empty saved config -> Russian prompt.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/settings/channels/telegram/check", strings.NewReader(`{}`)).WithContext(ctx)
	req.SetPathValue("channel", "telegram")
	w := httptest.NewRecorder()
	h.CheckChannel(w, req)
	var checkResp map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &checkResp)
	if w.Code != 200 || checkResp["ok"] != false {
		t.Fatalf("expected ok=false for missing telegram token, got %d %s", w.Code, w.Body.String())
	}
	assertRussianWithoutSecrets(t, checkResp["message"].(string))

	// 2. Save with malformed token -> 400 Russian format error, secret redacted.
	badToken := "bad-token-secret"
	w = httptest.NewRecorder()
	h.ChannelSettings(w, httptest.NewRequest(http.MethodPut, "/api/v1/settings/channels", strings.NewReader(`{"telegram_token":"`+badToken+`"}`)).WithContext(ctx))
	if w.Code != 400 {
		t.Fatalf("expected 400 for malformed token, got %d %s", w.Code, w.Body.String())
	}
	var errResp map[string]string
	_ = json.Unmarshal(w.Body.Bytes(), &errResp)
	assertRussianWithoutSecrets(t, errResp["error"], badToken)

	// 3. Save with rejected token (401) -> 400 Russian rejected error, no secret leaked.
	w = httptest.NewRecorder()
	h.ChannelSettings(w, httptest.NewRequest(http.MethodPut, "/api/v1/settings/channels", strings.NewReader(`{"telegram_token":"`+rejectedToken+`"}`)).WithContext(ctx))
	if w.Code != 400 {
		t.Fatalf("expected 400 for rejected token, got %d %s", w.Code, w.Body.String())
	}
	_ = json.Unmarshal(w.Body.Bytes(), &errResp)
	assertRussianWithoutSecrets(t, errResp["error"], rejectedToken)
	if !strings.Contains(errResp["error"], "401") {
		t.Fatalf("expected HTTP 401 hint in Russian error, got %q", errResp["error"])
	}

	// 4. Save valid token with surrounding whitespace -> trims, encrypts, restarts worker.
	w = httptest.NewRecorder()
	h.ChannelSettings(w, httptest.NewRequest(http.MethodPut, "/api/v1/settings/channels", strings.NewReader(`{"telegram_token":"  `+validToken+`  "}`)).WithContext(ctx))
	if w.Code != 200 {
		t.Fatalf("expected 200 on save, got %d %s", w.Code, w.Body.String())
	}
	if len(restarted) != 1 || restarted[0]["telegram_token"] != validToken {
		t.Fatalf("expected trimmed token in restart callback, got %+v", restarted)
	}
	if stored := store.configs["t-tg"]["telegram_token"]; !strings.HasPrefix(stored, "enc:v1:") || strings.Contains(stored, validToken) {
		t.Fatalf("expected encrypted stored token, got %q", stored)
	}

	// 5. Check saved channel -> ok=true, bot_username returned; also test webhook warning.
	webhookURL = "https://example.invalid/webhook"
	req = httptest.NewRequest(http.MethodPost, "/api/v1/settings/channels/telegram/check", strings.NewReader(`{}`)).WithContext(ctx)
	req.SetPathValue("channel", "telegram")
	w = httptest.NewRecorder()
	h.CheckChannel(w, req)
	_ = json.Unmarshal(w.Body.Bytes(), &checkResp)
	if w.Code != 200 || checkResp["ok"] != true || checkResp["bot_username"] != "flowops_support_bot" {
		t.Fatalf("unexpected check success payload: %d %s", w.Code, w.Body.String())
	}
	if !strings.Contains(checkResp["message"].(string), "Установлен webhook") {
		t.Fatalf("expected webhook warning in message, got %v", checkResp["message"])
	}

	// 6. Timeout and unreachable server -> Russian network errors, no secret leaked.
	slowServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(150 * time.Millisecond)
	}))
	defer slowServer.Close()
	h.httpClient = &http.Client{Transport: slowServer.Client().Transport, Timeout: 30 * time.Millisecond}
	h.telegramAPIBase = slowServer.URL
	req = httptest.NewRequest(http.MethodPost, "/api/v1/settings/channels/telegram/check", strings.NewReader(`{}`)).WithContext(ctx)
	req.SetPathValue("channel", "telegram")
	w = httptest.NewRecorder()
	h.CheckChannel(w, req)
	_ = json.Unmarshal(w.Body.Bytes(), &checkResp)
	if checkResp["ok"] != false || !strings.Contains(checkResp["message"].(string), "время ожидания") {
		t.Fatalf("expected Russian timeout error, got %s", w.Body.String())
	}
	assertRussianWithoutSecrets(t, checkResp["message"].(string), validToken)

	// Unreachable server.
	h.telegramAPIBase = "https://127.0.0.1:1"
	req = httptest.NewRequest(http.MethodPost, "/api/v1/settings/channels/telegram/check", strings.NewReader(`{}`)).WithContext(ctx)
	req.SetPathValue("channel", "telegram")
	w = httptest.NewRecorder()
	h.CheckChannel(w, req)
	_ = json.Unmarshal(w.Body.Bytes(), &checkResp)
	if checkResp["ok"] != false {
		t.Fatalf("expected ok=false for unreachable server, got %s", w.Body.String())
	}
	assertRussianWithoutSecrets(t, checkResp["message"].(string), validToken)

	// 7. Disable channel -> clears token and triggers restart with empty token.
	delReq := httptest.NewRequest(http.MethodDelete, "/api/v1/settings/channels/telegram", nil).WithContext(ctx)
	delReq.SetPathValue("channel", "telegram")
	w = httptest.NewRecorder()
	h.DeleteChannel(w, delReq)
	if w.Code != 200 || len(restarted) != 2 || restarted[1]["telegram_token"] != "" {
		t.Fatalf("expected disable + empty restart, got %d %s %+v", w.Code, w.Body.String(), restarted)
	}
}

func TestMaxChannelCheckSaveRestartDisableAndErrors(t *testing.T) {
	t.Setenv("FLOWOPS_SECRET_KEY", "test-secret-key-for-channel-tests-32!!")
	validToken := "max-valid-token-123456"
	rejectedToken := "max-rejected-token-123"

	maxServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/me" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		switch r.Header.Get("Authorization") {
		case validToken:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"user_id":  777001,
				"username": "flowops_max_bot",
				"name":     "MAX Support",
			})
		default:
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	defer maxServer.Close()

	store := newMemoryChannelStore()
	var restarted []map[string]string
	h := NewIntegrationsHandler(nil).WithChannelRestart(func(_ string, vals map[string]string) {
		restarted = append(restarted, vals)
	})
	h.channelStore = store
	h.httpClient = maxServer.Client()
	h.maxAPIBase = maxServer.URL

	ctx := adminContext("t-max")

	// Empty token rejected with Russian message.
	w := httptest.NewRecorder()
	h.ChannelSettings(w, httptest.NewRequest(http.MethodPut, "/api/v1/settings/channels", strings.NewReader(`{"max_token":""}`)).WithContext(ctx))
	if w.Code != 400 {
		t.Fatalf("expected 400 for empty max token, got %d", w.Code)
	}
	var errResp map[string]string
	_ = json.Unmarshal(w.Body.Bytes(), &errResp)
	assertRussianWithoutSecrets(t, errResp["error"])

	// Rejected token (401).
	w = httptest.NewRecorder()
	h.ChannelSettings(w, httptest.NewRequest(http.MethodPut, "/api/v1/settings/channels", strings.NewReader(`{"max_token":"`+rejectedToken+`"}`)).WithContext(ctx))
	if w.Code != 400 {
		t.Fatalf("expected 400 for rejected max token, got %d", w.Code)
	}
	_ = json.Unmarshal(w.Body.Bytes(), &errResp)
	assertRussianWithoutSecrets(t, errResp["error"], rejectedToken)

	// Valid save & check.
	w = httptest.NewRecorder()
	h.ChannelSettings(w, httptest.NewRequest(http.MethodPut, "/api/v1/settings/channels", strings.NewReader(`{"max_token":" `+validToken+` "}`)).WithContext(ctx))
	if w.Code != 200 || len(restarted) != 1 || restarted[0]["max_token"] != validToken {
		t.Fatalf("save max failed: %d %s %+v", w.Code, w.Body.String(), restarted)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/settings/channels/max/check", strings.NewReader(`{}`)).WithContext(ctx)
	req.SetPathValue("channel", "max")
	w = httptest.NewRecorder()
	h.CheckChannel(w, req)
	var checkResp map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &checkResp)
	if w.Code != 200 || checkResp["ok"] != true || checkResp["bot_username"] != "flowops_max_bot" {
		t.Fatalf("check max failed: %d %s", w.Code, w.Body.String())
	}

	// Untrusted TLS cert (client without server CA).
	h.httpClient = &http.Client{Timeout: 500 * time.Millisecond}
	req = httptest.NewRequest(http.MethodPost, "/api/v1/settings/channels/max/check", strings.NewReader(`{}`)).WithContext(ctx)
	req.SetPathValue("channel", "max")
	w = httptest.NewRecorder()
	h.CheckChannel(w, req)
	_ = json.Unmarshal(w.Body.Bytes(), &checkResp)
	if checkResp["ok"] != false || !strings.Contains(checkResp["message"].(string), "TLS") {
		t.Fatalf("expected Russian TLS error for MAX, got %s", w.Body.String())
	}
	assertRussianWithoutSecrets(t, checkResp["message"].(string), validToken)

	// Disable MAX.
	delReq := httptest.NewRequest(http.MethodDelete, "/api/v1/settings/channels/max", nil).WithContext(ctx)
	delReq.SetPathValue("channel", "max")
	w = httptest.NewRecorder()
	h.DeleteChannel(w, delReq)
	if w.Code != 200 || len(restarted) != 2 || restarted[1]["max_token"] != "" {
		t.Fatalf("disable max failed: %d %s", w.Code, w.Body.String())
	}
}

func TestEmailChannelCheckSaveRestartDisableAndSavedPasswordReuse(t *testing.T) {
	t.Setenv("FLOWOPS_SECRET_KEY", "test-secret-key-for-channel-tests-32!!")
	store := newMemoryChannelStore()
	var restarted []map[string]string
	var emailCheckErr error
	var lastCheckedUser, lastCheckedPass string

	h := NewIntegrationsHandler(nil).WithChannelRestart(func(_ string, vals map[string]string) {
		restarted = append(restarted, vals)
	})
	h.channelStore = store
	h.checkEmail = func(_ context.Context, imapHost, smtpHost, user, password string) error {
		lastCheckedUser = user
		lastCheckedPass = password
		return emailCheckErr
	}

	ctx := adminContext("t-mail")
	secretPass := "mail-app-secret-42"

	// 1. Missing password on initial save -> Russian error.
	w := httptest.NewRecorder()
	h.ChannelSettings(w, httptest.NewRequest(http.MethodPut, "/api/v1/settings/channels", strings.NewReader(`{"mail_imap_host":"imap.mail.ru:993","mail_smtp_host":"smtp.mail.ru:465","mail_user":"support@example.ru","mail_password":""}`)).WithContext(ctx))
	if w.Code != 400 {
		t.Fatalf("expected 400 for missing initial mail password, got %d", w.Code)
	}
	var errResp map[string]string
	_ = json.Unmarshal(w.Body.Bytes(), &errResp)
	assertRussianWithoutSecrets(t, errResp["error"])

	// 2. Auth failure from verifier -> Russian error, password redacted.
	emailCheckErr = errors.New("Не удалось авторизоваться на сервере IMAP. Проверьте почту, пароль приложения и доступ по IMAP.")
	w = httptest.NewRecorder()
	h.ChannelSettings(w, httptest.NewRequest(http.MethodPut, "/api/v1/settings/channels", strings.NewReader(`{"mail_imap_host":"imap.mail.ru:993","mail_smtp_host":"smtp.mail.ru:465","mail_user":"support@example.ru","mail_password":"`+secretPass+`"}`)).WithContext(ctx))
	if w.Code != 400 {
		t.Fatalf("expected 400 on IMAP auth error, got %d", w.Code)
	}
	_ = json.Unmarshal(w.Body.Bytes(), &errResp)
	assertRussianWithoutSecrets(t, errResp["error"], secretPass)

	// 3. Valid email save -> returns 200, GET exposes non-secret hosts/user but never password.
	emailCheckErr = nil
	w = httptest.NewRecorder()
	h.ChannelSettings(w, httptest.NewRequest(http.MethodPut, "/api/v1/settings/channels", strings.NewReader(`{"mail_imap_host":" imap.mail.ru:993 ","mail_smtp_host":" smtp.mail.ru:465 ","mail_user":"Support@Example.RU","mail_password":"`+secretPass+`"}`)).WithContext(ctx))
	if w.Code != 200 || len(restarted) != 1 || lastCheckedUser != "support@example.ru" || lastCheckedPass != secretPass {
		t.Fatalf("email save failed: %d %s", w.Code, w.Body.String())
	}

	w = httptest.NewRecorder()
	h.ChannelSettings(w, httptest.NewRequest(http.MethodGet, "/api/v1/settings/channels", nil).WithContext(ctx))
	if w.Code != 200 || strings.Contains(w.Body.String(), secretPass) {
		t.Fatalf("GET leaked email password or failed: %d %s", w.Code, w.Body.String())
	}
	var getResp struct {
		Channels map[string]map[string]string `json:"channels"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &getResp)
	if getResp.Channels["email"]["mail_imap_host"] != "imap.mail.ru:993" || getResp.Channels["email"]["mail_smtp_host"] != "smtp.mail.ru:465" {
		t.Fatalf("GET did not expose non-secret mail hosts: %+v", getResp.Channels["email"])
	}

	// 4. Re-save with empty password when hosts+user match saved -> reuses saved password and restarts!
	lastCheckedPass = ""
	w = httptest.NewRecorder()
	h.ChannelSettings(w, httptest.NewRequest(http.MethodPut, "/api/v1/settings/channels", strings.NewReader(`{"mail_imap_host":"imap.mail.ru:993","mail_smtp_host":"smtp.mail.ru:465","mail_user":"support@example.ru","mail_password":""}`)).WithContext(ctx))
	if w.Code != 200 || lastCheckedPass != secretPass || len(restarted) != 2 {
		t.Fatalf("expected saved password reuse on matching email re-save, got %d %s lastPass=%q", w.Code, w.Body.String(), lastCheckedPass)
	}

	// 5. Changing email host/user with empty password -> rejected with Russian prompt (never sends old password to new server).
	lastCheckedPass = ""
	w = httptest.NewRecorder()
	h.ChannelSettings(w, httptest.NewRequest(http.MethodPut, "/api/v1/settings/channels", strings.NewReader(`{"mail_imap_host":"imap.yandex.ru:993","mail_smtp_host":"smtp.yandex.ru:465","mail_user":"support@example.ru","mail_password":""}`)).WithContext(ctx))
	if w.Code != 400 || lastCheckedPass != "" {
		t.Fatalf("expected 400 when host changed without password, got %d %s", w.Code, w.Body.String())
	}
	_ = json.Unmarshal(w.Body.Bytes(), &errResp)
	assertRussianWithoutSecrets(t, errResp["error"], secretPass)

	// 6. Check saved email channel -> ok=true; unreachable failure -> ok=false with Russian error.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/settings/channels/email/check", strings.NewReader(`{}`)).WithContext(ctx)
	req.SetPathValue("channel", "email")
	w = httptest.NewRecorder()
	h.CheckChannel(w, req)
	var checkResp map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &checkResp)
	if checkResp["ok"] != true || checkResp["email_user"] != "support@example.ru" {
		t.Fatalf("expected email check ok=true, got %s", w.Body.String())
	}

	emailCheckErr = errors.New("Сервер IMAP недоступен. Проверьте адрес, порт и доступ к сети.")
	req = httptest.NewRequest(http.MethodPost, "/api/v1/settings/channels/email/check", strings.NewReader(`{}`)).WithContext(ctx)
	req.SetPathValue("channel", "email")
	w = httptest.NewRecorder()
	h.CheckChannel(w, req)
	_ = json.Unmarshal(w.Body.Bytes(), &checkResp)
	if checkResp["ok"] != false {
		t.Fatalf("expected ok=false on check failure, got %s", w.Body.String())
	}
	assertRussianWithoutSecrets(t, checkResp["message"].(string), secretPass)

	// 7. Disable Email -> clears all 4 fields.
	delReq := httptest.NewRequest(http.MethodDelete, "/api/v1/settings/channels/email", nil).WithContext(ctx)
	delReq.SetPathValue("channel", "email")
	w = httptest.NewRecorder()
	h.DeleteChannel(w, delReq)
	if w.Code != 200 || len(restarted) != 3 || restarted[2]["mail_user"] != "" || restarted[2]["mail_password"] != "" {
		t.Fatalf("disable email failed: %d %s", w.Code, w.Body.String())
	}
}

func TestCrossChannelSecretRedactionInChannelErrors(t *testing.T) {
	ctx := adminContext("t-redact")
	store := newMemoryChannelStore()
	h := NewIntegrationsHandler(nil)
	h.channelStore = store
	token := "123456:AAFakeSecretTokenValue123456"
	h.channelLoader = func(context.Context, string) (channels.Config, error) {
		return channels.Config{TenantID: "t-redact", TelegramToken: token}, nil
	}
	h.validateChannel = func(context.Context, string, map[string]string) (string, string, map[string]string, error) {
		return "", "", nil, errors.New(`Get "https://api.telegram.org/bot` + token + `/getMe": dial tcp: timeout`)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/settings/channels/telegram/check", strings.NewReader(`{}`)).WithContext(ctx)
	req.SetPathValue("channel", "telegram")
	w := httptest.NewRecorder()
	h.CheckChannel(w, req)
	if strings.Contains(w.Body.String(), token) {
		t.Fatalf("CheckChannel leaked token in response body: %s", w.Body.String())
	}
}
