package handlers

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"flowops-ai/internal/analyzer"
	"flowops-ai/internal/channels"
	"flowops-ai/internal/models"
	"flowops-ai/internal/security"
)

func testChannelMasterKey() string {
	raw := make([]byte, 32)
	for i := range raw {
		raw[i] = byte(100 + i)
	}
	return base64.StdEncoding.EncodeToString(raw)
}

func withAdminPrincipal(req *http.Request, tenantID string) *http.Request {
	perms := []string{"integrations_manage", "settings_manage"}
	p := security.Principal{
		ID:          "admin-" + tenantID,
		TenantID:    tenantID,
		Email:       "admin@" + tenantID + ".ru",
		Role:        "admin",
		Permissions: &perms,
	}
	ctx := security.WithPrincipal(security.WithTenantID(req.Context(), tenantID), p)
	return req.WithContext(ctx)
}

func TestChannelConnectionsEncryptionRedactionAndPartialUpdate(t *testing.T) {
	store := channels.NewMemConnectionStore()
	mgr := channels.NewManager(context.Background(), nil, nil).WithWorkerStarter(func(ctx context.Context, _, _ string, _ channels.Config) {
		<-ctx.Done()
	})
	defer mgr.StopAll()

	h := NewChannelConnectionsHandler(nil, store, mgr, nil, nil).WithMasterKey(testChannelMasterKey())
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/channels", h.List)
	mux.HandleFunc("PUT /api/v1/channels/{type}", h.Upsert)
	mux.HandleFunc("DELETE /api/v1/channels/{type}", h.Delete)

	// 1) Save Telegram channel with raw token and explicit webhook secret.
	rawToken := "987654321:AA_RAW_SECRET_BOT_TOKEN_1234"
	rawSecret := "my-secret-header-value"
	body := map[string]any{
		"enabled":        true,
		"delivery_mode":  "webhook",
		"bot_token":      rawToken,
		"webhook_secret": rawSecret,
		"public_config":  map[string]any{"bot_username": "uni_a_bot"},
	}
	buf, _ := json.Marshal(body)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, withAdminPrincipal(httptest.NewRequest("PUT", "/api/v1/channels/telegram", bytes.NewReader(buf)), "uni-a"))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT telegram failed (%d): %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), rawToken) || strings.Contains(rec.Body.String(), rawSecret) {
		t.Fatalf("PUT response leaked raw secrets: %s", rec.Body.String())
	}

	// Verify DB row stores ONLY encrypted ciphertext (never plaintext token/secret).
	stored, err := store.GetByTenantAndType(context.Background(), "uni-a", channels.ChannelTypeTelegram)
	if err != nil {
		t.Fatalf("GetByTenantAndType failed: %v", err)
	}
	if stored.SecretCiphertext == "" || strings.Contains(stored.SecretCiphertext, rawToken) || strings.Contains(stored.SecretCiphertext, rawSecret) {
		t.Fatalf("expected encrypted ciphertext without raw secrets, got %q", stored.SecretCiphertext)
	}

	// 2) GET /api/v1/channels never returns raw token/secret — only flags and last-4 hint.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, withAdminPrincipal(httptest.NewRequest("GET", "/api/v1/channels", nil), "uni-a"))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET channels failed (%d): %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), rawToken) || strings.Contains(rec.Body.String(), rawSecret) {
		t.Fatalf("GET response leaked raw secrets: %s", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"has_bot_token":true`) || !strings.Contains(rec.Body.String(), `"bot_token_hint":"…1234"`) {
		t.Fatalf("expected redacted token flags and hint, got: %s", rec.Body.String())
	}

	// 3) Partial update with EMPTY secret fields preserves existing encrypted token & webhook_secret.
	partial := map[string]any{
		"enabled":       true,
		"delivery_mode": "polling",
		"public_config": map[string]any{"bot_username": "uni_a_bot_renamed"},
	}
	buf, _ = json.Marshal(partial)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, withAdminPrincipal(httptest.NewRequest("PUT", "/api/v1/channels/telegram", bytes.NewReader(buf)), "uni-a"))
	if rec.Code != http.StatusOK {
		t.Fatalf("partial PUT failed (%d): %s", rec.Code, rec.Body.String())
	}
	after, _ := store.GetByTenantAndType(context.Background(), "uni-a", channels.ChannelTypeTelegram)
	opened, err := channels.OpenChannelSecrets(testChannelMasterKey(), "uni-a", channels.ChannelTypeTelegram, after.SecretCiphertext)
	if err != nil {
		t.Fatalf("decrypt after partial update failed: %v", err)
	}
	if opened.BotToken != rawToken || opened.WebhookSecret != rawSecret {
		t.Fatalf("partial update lost existing secrets: got %+v", opened)
	}
	if mgr.ActiveWorkerCount() != 1 {
		t.Fatalf("expected polling worker started after switching to polling, got %d", mgr.ActiveWorkerCount())
	}

	// 4) DELETE /api/v1/channels/telegram disables channel and stops polling worker immediately.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, withAdminPrincipal(httptest.NewRequest("DELETE", "/api/v1/channels/telegram", nil), "uni-a"))
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE failed (%d): %s", rec.Code, rec.Body.String())
	}
	if mgr.ActiveWorkerCount() != 0 {
		t.Fatalf("expected 0 active workers after DELETE, got %d", mgr.ActiveWorkerCount())
	}
}

func TestDynamicWebhooksMultiTenantRoutingSecretAndSuspended(t *testing.T) {
	store := channels.NewMemConnectionStore()
	masterKey := testChannelMasterKey()

	var mu sync.Mutex
	var received []struct {
		tenant  string
		sender  string
		message string
	}
	ingest := func(ctx context.Context, req models.IngestRequest) (channels.IngestResult, error) {
		mu.Lock()
		received = append(received, struct {
			tenant  string
			sender  string
			message string
		}{security.TenantID(ctx), req.Sender, req.Message})
		mu.Unlock()
		return channels.IngestResult{TicketID: len(received), Department: "IT", Priority: "medium", Status: "assigned_to_operator", ReplyText: "Заявка принята"}, nil
	}

	suspendedTenants := map[string]bool{}
	h := NewChannelConnectionsHandler(nil, store, nil, ingest, &webhookOpenService{}).
		WithMasterKey(masterKey).
		WithWorkspaceActiveCheck(func(_ context.Context, tenantID string) error {
			if suspendedTenants[tenantID] {
				return security.ErrWorkspaceSuspended
			}
			return nil
		}).
		WithWebhookHooks(
			func(context.Context, string, any) error { return nil },
			func(context.Context, string, string, string) error { return nil },
		)

	mux := http.NewServeMux()
	mux.HandleFunc("PUT /api/v1/channels/{type}", h.Upsert)
	mux.HandleFunc("POST /api/v1/webhooks/telegram/{channel_id}", h.TelegramWebhook)
	mux.HandleFunc("POST /api/v1/webhooks/max/{channel_id}", h.MaxWebhook)

	// Provision Telegram webhook for uni-a and MAX webhook for uni-b.
	save := func(tenant, chType, secret string) string {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{
			"enabled":        true,
			"delivery_mode":  "webhook",
			"bot_token":      "tok-" + tenant + "-" + chType,
			"webhook_secret": secret,
		})
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, withAdminPrincipal(httptest.NewRequest("PUT", "/api/v1/channels/"+chType, bytes.NewReader(raw)), tenant))
		if rec.Code != http.StatusOK {
			t.Fatalf("save %s/%s failed (%d): %s", tenant, chType, rec.Code, rec.Body.String())
		}
		var out struct {
			Channel channels.ChannelConnectionView `json:"channel"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out.Channel.ID
	}

	uniATgID := save("uni-a", "telegram", "secret-uni-a-tg")
	uniBMaxID := save("uni-b", "max", "secret-uni-b-max")

	tgPayload := `{"update_id":1,"message":{"message_id":10,"from":{"id":401},"chat":{"id":401,"type":"private"},"text":"Не работает проектор в Д103"}}`
	maxPayload := `{"update_type":"message_created","message":{"sender":{"user_id":502,"is_bot":false},"recipient":{"chat_id":502,"chat_type":"dialog"},"body":{"mid":"m1","text":"Нет Wi-Fi в корпусе Б"}}}`

	// 1) Wrong secret header -> 401 Unauthorized without processing.
	req := httptest.NewRequest("POST", "/api/v1/webhooks/telegram/"+uniATgID, strings.NewReader(tgPayload))
	req.Header.Set("X-Telegram-Bot-Api-Secret-Token", "wrong-secret")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on wrong Telegram secret, got %d", rec.Code)
	}

	// 2) Valid Telegram webhook -> routes strictly to uni-a.
	req = httptest.NewRequest("POST", "/api/v1/webhooks/telegram/"+uniATgID, strings.NewReader(tgPayload))
	req.Header.Set("X-Telegram-Bot-Api-Secret-Token", "secret-uni-a-tg")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on valid Telegram webhook, got %d: %s", rec.Code, rec.Body.String())
	}

	// 3) Valid MAX webhook -> routes strictly to uni-b.
	req = httptest.NewRequest("POST", "/api/v1/webhooks/max/"+uniBMaxID, strings.NewReader(maxPayload))
	req.Header.Set("X-Max-Bot-Api-Secret", "secret-uni-b-max")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on valid MAX webhook, got %d: %s", rec.Code, rec.Body.String())
	}

	mu.Lock()
	if len(received) != 2 || received[0].tenant != "uni-a" || received[1].tenant != "uni-b" {
		t.Fatalf("expected isolated routing [uni-a, uni-b], got %+v", received)
	}
	mu.Unlock()

	// 4) Suspended workspace -> 403 workspace_suspended without processing.
	suspendedTenants["uni-a"] = true
	req = httptest.NewRequest("POST", "/api/v1/webhooks/telegram/"+uniATgID, strings.NewReader(tgPayload))
	req.Header.Set("X-Telegram-Bot-Api-Secret-Token", "secret-uni-a-tg")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "workspace_suspended") {
		t.Fatalf("expected 403 workspace_suspended, got %d: %s", rec.Code, rec.Body.String())
	}
	mu.Lock()
	if len(received) != 2 {
		t.Fatalf("suspended webhook must not ingest messages, got %d", len(received))
	}
	mu.Unlock()
}

func TestChannelTestEndpointSavesBotUsernameAndRegistersWebhook(t *testing.T) {
	var setWebhookCalled bool
	var capturedSecret string
	tgServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/getMe"):
			_, _ = w.Write([]byte(`{"ok":true,"result":{"id":777,"username":"finuni_support_bot","first_name":"Финуниверситет Бот"}}`))
		case strings.HasSuffix(r.URL.Path, "/setWebhook"):
			setWebhookCalled = true
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			capturedSecret, _ = body["secret_token"].(string)
			_, _ = w.Write([]byte(`{"ok":true,"result":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer tgServer.Close()
	restore := channels.SetTelegramAPIBaseForTest(tgServer.URL)
	defer restore()

	store := channels.NewMemConnectionStore()
	h := NewChannelConnectionsHandler(nil, store, nil, nil, nil).WithMasterKey(testChannelMasterKey())
	mux := http.NewServeMux()
	mux.HandleFunc("PUT /api/v1/channels/{type}", h.Upsert)
	mux.HandleFunc("POST /api/v1/channels/{type}/test", h.Test)

	saveBody := `{"enabled":true,"delivery_mode":"webhook","bot_token":"123:TESTTOKEN","webhook_secret":"wh_sec_42"}`
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, withAdminPrincipal(httptest.NewRequest("PUT", "/api/v1/channels/telegram", strings.NewReader(saveBody)), "uni-a"))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT failed: %d %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, withAdminPrincipal(httptest.NewRequest("POST", "/api/v1/channels/telegram/test", strings.NewReader(`{"register_webhook":true}`)), "uni-a"))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST test failed: %d %s", rec.Code, rec.Body.String())
	}
	if !setWebhookCalled || capturedSecret != "wh_sec_42" {
		t.Fatalf("expected setWebhook with secret_token=wh_sec_42, called=%v secret=%q", setWebhookCalled, capturedSecret)
	}
	saved, _ := store.GetByTenantAndType(context.Background(), "uni-a", channels.ChannelTypeTelegram)
	if saved.PublicConfig.BotUsername != "finuni_support_bot" || saved.Status != channels.ChannelStatusConnected || saved.LastCheckedAt == nil {
		t.Fatalf("expected auto-saved bot_username and connected health, got %+v", saved)
	}
}

func TestPerTenantBotUsernameInAssetsAndEnvFallbackAndPerTenantSMTPResolution(t *testing.T) {
	t.Setenv("FLOWOPS_TELEGRAM_BOT_USERNAME", "global_demo_bot")
	t.Setenv("FLOWOPS_MAX_BOT_USERNAME", "global_max_bot")

	store := channels.NewMemConnectionStore()
	_, _ = store.Upsert(context.Background(), channels.ChannelConnection{
		TenantID:     "uni-a",
		ChannelType:  channels.ChannelTypeTelegram,
		Enabled:      true,
		DeliveryMode: channels.DeliveryModeWebhook,
		PublicConfig: channels.PublicConfig{BotUsername: "uni_a_custom_bot"},
		Status:       channels.ChannelStatusConnected,
	})

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	th := NewTicketsHandler(nil, logger, analyzer.New(nil)).WithChannelConnections(store)

	// Tenant uni-a gets its per-tenant bot_username for Telegram, and .env fallback for MAX.
	tgA, maxA := th.assetBotDeepLinks(context.Background(), "uni-a", "asset42")
	if tgA != "https://t.me/uni_a_custom_bot?start=asset_asset42" {
		t.Fatalf("expected per-tenant Telegram deep link, got %q", tgA)
	}
	if maxA != "https://max.ru/global_max_bot?start=asset_asset42" {
		t.Fatalf("expected .env fallback for MAX deep link, got %q", maxA)
	}

	// Tenant uni-b without per-tenant config falls back cleanly to global .env.
	tgB, _ := th.assetBotDeepLinks(context.Background(), "uni-b", "asset42")
	if tgB != "https://t.me/global_demo_bot?start=asset_asset42" {
		t.Fatalf("expected global .env fallback for uni-b, got %q", tgB)
	}

	// Verify per-tenant SMTP takes precedence over global .env in TenantDispatcher config resolution.
	masterKey := testChannelMasterKey()
	cipher, err := channels.SealChannelSecrets(masterKey, "uni-a", channels.ChannelTypeEmail, channels.ChannelSecrets{
		SMTPUsername: "help@uni-a.ru",
		SMTPPassword: "uni-a-smtp-password",
	})
	if err != nil {
		t.Fatalf("seal email secrets: %v", err)
	}
	_, _ = store.Upsert(context.Background(), channels.ChannelConnection{
		TenantID:         "uni-a",
		ChannelType:      channels.ChannelTypeEmail,
		Enabled:          true,
		DeliveryMode:     channels.DeliveryModeIMAPSMTP,
		PublicConfig:     channels.PublicConfig{SMTPHost: "smtp.uni-a.ru", SMTPPort: 465, SMTPFrom: "support@uni-a.ru"},
		SecretCiphertext: cipher,
		Status:           channels.ChannelStatusConnected,
	})

	envCfg := channels.Config{
		TenantID:     "default",
		MailSMTPHost: "smtp.global.ru:465",
		MailUser:     "global@demo.ru",
		MailPassword: "global-password",
	}
	resolve := func(ctx context.Context, tenant string) channels.Config {
		cfg := channels.ForTenant(tenant, envCfg, channels.Config{TenantID: tenant}, nil)
		if conns, err := store.ListByTenant(ctx, tenant); err == nil {
			for _, conn := range conns {
				if sec, err := channels.OpenChannelSecrets(masterKey, tenant, conn.ChannelType, conn.SecretCiphertext); err == nil {
					cfg = conn.ApplyToRuntimeConfig(cfg, sec)
				}
			}
		}
		return cfg
	}

	uniACfg := resolve(context.Background(), "uni-a")
	if uniACfg.MailSMTPHost != "smtp.uni-a.ru:465" || uniACfg.MailUser != "help@uni-a.ru" || uniACfg.MailFrom != "support@uni-a.ru" {
		t.Fatalf("expected per-tenant SMTP config for uni-a, got %+v", uniACfg)
	}
	defaultCfg := resolve(context.Background(), "default")
	if defaultCfg.MailSMTPHost != "smtp.global.ru:465" || defaultCfg.MailUser != "global@demo.ru" {
		t.Fatalf("expected global .env fallback for default tenant, got %+v", defaultCfg)
	}
}

type webhookOpenService struct{}

func (webhookOpenService) BotTickets(context.Context, string, int) ([]models.Ticket, error) {
	return nil, nil
}
func (webhookOpenService) BotTicket(context.Context, string, int) (models.Ticket, error) {
	return models.Ticket{}, nil
}
func (webhookOpenService) BotFeedback(context.Context, string, int, bool) (models.Ticket, error) {
	return models.Ticket{}, nil
}
func (webhookOpenService) BotAccessCheck(context.Context, string) (channels.BotAccessStatus, error) {
	return channels.BotAccessStatus{Mode: "open_channels", Verified: true}, nil
}
func (webhookOpenService) BotAssetInfo(context.Context, string) (channels.BotAssetSummary, error) {
	return channels.BotAssetSummary{}, nil
}
func (webhookOpenService) BotRequestOTP(context.Context, string, string) error { return nil }
func (webhookOpenService) BotVerifyOTP(context.Context, string, string, string) (string, error) {
	return "", nil
}
