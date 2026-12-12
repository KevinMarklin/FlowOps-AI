package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"flowops-ai/internal/analyzer"
	"flowops-ai/internal/models"
	"flowops-ai/internal/security"
	"flowops-ai/internal/settings"
)

func TestRequesterAccessSettingsValidation(t *testing.T) {
	cfg := settings.DefaultPlatformConfig()
	cfg.Name = "Финансовый университет"
	if cfg.RequesterAccess.Mode != settings.RequesterAccessInviteOnly {
		t.Fatalf("expected default mode invite_only, got %q", cfg.RequesterAccess.Mode)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("default config should validate: %v", err)
	}

	cfg.RequesterAccess.Mode = settings.RequesterAccessEmailDomainOTP
	cfg.RequesterAccess.AllowedDomains = nil
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected email_domain_otp without allowed_domains to fail validation")
	}

	cfg.RequesterAccess.AllowedDomains = []string{"@FA.RU", "edu.fa.ru", "fa.ru"}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("valid email_domain_otp config failed: %v", err)
	}
	if len(cfg.RequesterAccess.AllowedDomains) != 2 || cfg.RequesterAccess.AllowedDomains[0] != "fa.ru" || cfg.RequesterAccess.AllowedDomains[1] != "edu.fa.ru" {
		t.Fatalf("expected normalized deduplicated domains, got %+v", cfg.RequesterAccess.AllowedDomains)
	}

	cfg.RequesterAccess.AllowedDomains = []string{"not a domain"}
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected invalid domain to fail validation")
	}

	cfg.RequesterAccess.AllowedDomains = []string{"fa.ru"}
	cfg.RequesterAccess.RateLimit5m = 50
	cfg.RequesterAccess.RateLimit24h = 20
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected rate_limit_24h < rate_limit_5m to fail validation")
	}
}

func makeSamplePNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func TestSeamlessRequesterModesOTPQRRateLimitAndSuspendedPostgres(t *testing.T) {
	pool := replyTestDB(t)
	ctx := context.Background()

	// Create two separate university tenants to verify strict tenant isolation.
	for _, ws := range []struct {
		id, name, hash string
	}{
		{"uni-a", "Университет А", "hash-uni-a-seamless"},
		{"uni-b", "Университет Б", "hash-uni-b-seamless"},
	} {
		if _, err := pool.Exec(ctx, `INSERT INTO workspaces(tenant_id,name,token_prefix,token_hash,status) VALUES($1,$2,'tok',$3,'active') ON CONFLICT (tenant_id) DO UPDATE SET name=EXCLUDED.name,status='active'`, ws.id, ws.name, ws.hash); err != nil {
			t.Fatalf("insert workspace %s: %v", ws.id, err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO app_settings(tenant_id,id) VALUES($1,TRUE) ON CONFLICT DO NOTHING`, ws.id); err != nil {
			t.Fatalf("insert app_settings %s: %v", ws.id, err)
		}
	}

	// Create active unit with routing_code and QR asset in uni-a.
	if _, err := pool.Exec(ctx, `INSERT INTO organization_units(tenant_id,id,name,kind,routing_code,active) VALUES('uni-a','unit-d103','Аудитория Д103','room','IT',TRUE) ON CONFLICT DO NOTHING`); err != nil {
		t.Fatalf("insert unit: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO organization_assets(tenant_id,id,name,kind,unit_id,description,active) VALUES('uni-a','asset-d103','Компьютер в аудитории Д103','computer','unit-d103','Рабочее место преподавателя',TRUE) ON CONFLICT DO NOTHING`); err != nil {
		t.Fatalf("insert asset: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO organization_assets(tenant_id,id,name,kind,unit_id,description,active) VALUES('uni-b','asset-b1','Принтер Б1','printer','','Холл 1 этаж',TRUE) ON CONFLICT DO NOTHING`); err != nil {
		t.Fatalf("insert asset uni-b: %v", err)
	}

	var yandexCalls atomic.Int32
	fakeYandex := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		yandexCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"result":{"alternatives":[{"message":{"text":"{\"department\":\"IT\",\"priority\":\"medium\",\"extracted_summary\":\"Проблема с оборудованием\"}"}}]}}`))
	}))
	defer fakeYandex.Close()

	t.Setenv("YANDEX_API_KEY", "test-key")
	t.Setenv("YANDEX_FOLDER_ID", "test-folder")
	t.Setenv("YANDEX_ENDPOINT", fakeYandex.URL)

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	a := analyzer.New(nil).WithAIPolicy(pool)
	h := NewTicketsHandler(pool, logger, a)

	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	h.WithClock(func() time.Time { return now })

	var lastOTPCode string
	var lastOTPEmail string
	h.WithOTPSender(func(_ context.Context, _ string, to, _ string, code string) error {
		lastOTPEmail = to
		lastOTPCode = code
		return nil
	})

	setAccess := func(tenant string, ra settings.RequesterAccessSettings) {
		t.Helper()
		cfg := settings.DefaultPlatformConfig()
		cfg.Name = tenant
		cfg.RequesterAccess = ra
		raw, _ := json.Marshal(cfg)
		if _, err := pool.Exec(ctx, `UPDATE app_settings SET platform_config=$2,requester_access_mode=$3 WHERE tenant_id=$1 AND id=TRUE`, tenant, raw, ra.Mode); err != nil {
			t.Fatalf("set access %s: %v", tenant, err)
		}
	}

	// Build mux for public QR endpoints wrapped by ProtectOperatorTenants.
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/public/assets/{id}", h.PublicAsset)
	mux.HandleFunc("POST /api/v1/public/assets/{id}/otp/request", h.PublicAssetOTPRequest)
	mux.HandleFunc("POST /api/v1/public/assets/{id}/otp/verify", h.PublicAssetOTPVerify)
	mux.HandleFunc("POST /api/v1/public/assets/{id}/tickets", h.PublicAssetTicketCreate)
	mux.HandleFunc("GET /api/v1/public/tickets/{token}", h.PublicTicketStatus)
	handler := security.ProtectOperatorTenants(mux, pool)

	// 1) invite_only mode: public QR ticket submission is blocked (403 invite_only).
	setAccess("uni-a", settings.RequesterAccessSettings{Mode: settings.RequesterAccessInviteOnly, RateLimit5m: 10, RateLimit24h: 40})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/v1/public/assets/asset-d103/tickets", strings.NewReader(`{"message":"Не работает компьютер"}`))
	req.Header.Set("Content-Type", "application/json")
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "invite_only") {
		t.Fatalf("expected 403 invite_only, got %d: %s", rec.Code, rec.Body.String())
	}

	// 2) open_channels mode: seamless Web QR submission with PNG photo attachment <=5MB + status tracking token.
	setAccess("uni-a", settings.RequesterAccessSettings{Mode: settings.RequesterAccessOpenChannels, RateLimit5m: 2, RateLimit24h: 4})
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/public/assets/asset-d103", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Компьютер в аудитории Д103") {
		t.Fatalf("expected 200 public asset, got %d: %s", rec.Code, rec.Body.String())
	}

	var mpBody bytes.Buffer
	mp := multipart.NewWriter(&mpBody)
	_ = mp.WriteField("message", "Не включается системный блок")
	_ = mp.WriteField("contact_name", "Студент Пётр")
	fw, _ := mp.CreateFormFile("attachment", "screen.png")
	_, _ = fw.Write(makeSamplePNG(t))
	_ = mp.Close()

	rec = httptest.NewRecorder()
	req = httptest.NewRequest("POST", "/api/v1/public/assets/asset-d103/tickets", &mpBody)
	req.Header.Set("Content-Type", mp.FormDataContentType())
	req.RemoteAddr = "198.51.100.10:40001"
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 public QR ticket, got %d: %s", rec.Code, rec.Body.String())
	}
	var qrResp struct {
		TicketID        int    `json:"ticket_id"`
		Department      string `json:"department"`
		AttachmentSaved bool   `json:"attachment_saved"`
		TrackingToken   string `json:"tracking_token"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &qrResp); err != nil {
		t.Fatalf("decode qr response: %v", err)
	}
	if qrResp.TicketID <= 0 || !qrResp.AttachmentSaved || qrResp.TrackingToken == "" || qrResp.Department != "IT" {
		t.Fatalf("unexpected QR ticket response: %+v", qrResp)
	}

	// Verify asset_id, asset_snapshot, and ticket_attachments persisted in PostgreSQL.
	var storedAssetID string
	var attCount int
	if err := pool.QueryRow(ctx, `SELECT asset_id FROM tickets WHERE tenant_id='uni-a' AND id=$1`, qrResp.TicketID).Scan(&storedAssetID); err != nil || storedAssetID != "asset-d103" {
		t.Fatalf("expected stored asset_id=asset-d103, got %q err=%v", storedAssetID, err)
	}
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM ticket_attachments WHERE tenant_id='uni-a' AND ticket_id=$1`, qrResp.TicketID).Scan(&attCount); err != nil || attCount != 1 {
		t.Fatalf("expected 1 stored attachment, got %d err=%v", attCount, err)
	}

	// Tracking token returns ONLY that ticket; invalid token returns 404.
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/public/tickets/"+qrResp.TrackingToken, nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "screen.png") {
		t.Fatalf("expected 200 ticket tracker with attachment, got %d: %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/public/tickets/trk_wrong_token", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for wrong tracking token, got %d", rec.Code)
	}

	// 3) Personal rate-limiter triggers on 3rd message within 5m WITHOUT calling Yandex AI or incrementing organization_ai_usage!
	rec = httptest.NewRecorder()
	req = httptest.NewRequest("POST", "/api/v1/public/assets/asset-d103/tickets", strings.NewReader(`{"message":"Второе сообщение по компьютеру"}`))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "198.51.100.10:40002"
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 2nd request within limit to succeed, got %d", rec.Code)
	}

	callsBeforeLimit := yandexCalls.Load()
	var usageBefore int
	_ = pool.QueryRow(ctx, `SELECT COALESCE(SUM(calls),0) FROM organization_ai_usage WHERE tenant_id='uni-a'`).Scan(&usageBefore)

	rec = httptest.NewRecorder()
	req = httptest.NewRequest("POST", "/api/v1/public/assets/asset-d103/tickets", strings.NewReader(`{"message":"Третье сообщение должно быть ограничено"}`))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "198.51.100.10:40003"
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 rate limited, got %d: %s", rec.Code, rec.Body.String())
	}
	var usageAfter int
	_ = pool.QueryRow(ctx, `SELECT COALESCE(SUM(calls),0) FROM organization_ai_usage WHERE tenant_id='uni-a'`).Scan(&usageAfter)
	if yandexCalls.Load() != callsBeforeLimit || usageAfter != usageBefore {
		t.Fatalf("rate-limited request must not call Yandex AI (%d->%d) or consume quota (%d->%d)", callsBeforeLimit, yandexCalls.Load(), usageBefore, usageAfter)
	}

	// 4) Bot deep link (/start asset_d103) in open_channels + cross-tenant isolation.
	uniACtx := security.WithTenantID(ctx, "uni-a")
	botRes, err := h.IngestMessage(uniACtx, models.IngestRequest{
		Channel: "bot",
		Sender:  "tg:9001",
		AssetID: "asset-d103",
		Message: "Не работает клавиатура",
	})
	if err != nil || botRes.TicketID <= 0 || botRes.Department != "IT" {
		t.Fatalf("bot open_channels asset ingest failed: res=%+v err=%v", botRes, err)
	}
	// Cross-tenant isolation: tg:9001 in uni-b sees 0 tickets from uni-a.
	uniBCtx := security.WithTenantID(ctx, "uni-b")
	bTickets, err := h.BotTickets(uniBCtx, "tg:9001", 0)
	if err != nil || len(bTickets) != 0 {
		t.Fatalf("expected 0 uni-b tickets for tg:9001, got %d err=%v", len(bTickets), err)
	}
	aTickets, err := h.BotTickets(uniACtx, "tg:9001", 0)
	if err != nil || len(aTickets) != 1 || aTickets[0].ID != botRes.TicketID {
		t.Fatalf("expected 1 uni-a ticket for tg:9001, got %+v err=%v", aTickets, err)
	}

	// 5) email_domain_otp full lifecycle: disallowed domain, cooldown, 5-attempt lockout, expiry, permanent binding.
	setAccess("uni-a", settings.RequesterAccessSettings{
		Mode:           settings.RequesterAccessEmailDomainOTP,
		AllowedDomains: []string{"fa.ru", "edu.fa.ru"},
		RateLimit5m:    10,
		RateLimit24h:   40,
	})
	// Unverified bot sender blocked from ingest.
	if _, err := h.IngestMessage(uniACtx, models.IngestRequest{Channel: "bot", Sender: "tg:9002", Message: "Нужен доступ в Moodle"}); !errors.Is(err, security.ErrRequesterVerificationNeeded) {
		t.Fatalf("expected ErrRequesterVerificationNeeded for unverified bot user, got %v", err)
	}
	// Disallowed domain rejected.
	if err := h.BotRequestOTP(uniACtx, "tg:9002", "evil@gmail.com"); !errors.Is(err, security.ErrOTPDomainNotAllowed) {
		t.Fatalf("expected ErrOTPDomainNotAllowed, got %v", err)
	}
	// Valid corporate email sends OTP and stores ONLY hash in DB.
	if err := h.BotRequestOTP(uniACtx, "tg:9002", "student@fa.ru"); err != nil {
		t.Fatalf("BotRequestOTP failed: %v", err)
	}
	if lastOTPEmail != "student@fa.ru" || len(lastOTPCode) != 6 {
		t.Fatalf("unexpected OTP sent: email=%q code=%q", lastOTPEmail, lastOTPCode)
	}
	var storedHash string
	if err := pool.QueryRow(ctx, `SELECT code_hash FROM requester_otp_challenges WHERE tenant_id='uni-a' AND external_user_id='tg:9002' ORDER BY created_at DESC LIMIT 1`).Scan(&storedHash); err != nil || storedHash == lastOTPCode || len(storedHash) != 64 {
		t.Fatalf("expected only SHA-256 hash stored, got %q err=%v", storedHash, err)
	}
	// Resend within 60s blocked by cooldown.
	if err := h.BotRequestOTP(uniACtx, "tg:9002", "student@fa.ru"); !errors.Is(err, security.ErrOTPCooldown) {
		t.Fatalf("expected ErrOTPCooldown within 60s, got %v", err)
	}
	// 5 failed attempts lock out the challenge.
	wrongCode := "000000"
	if lastOTPCode == wrongCode {
		wrongCode = "999999"
	}
	for attempt := 1; attempt <= 4; attempt++ {
		if _, err := h.BotVerifyOTP(uniACtx, "tg:9002", "student@fa.ru", wrongCode); !errors.Is(err, security.ErrOTPInvalid) {
			t.Fatalf("attempt %d: expected ErrOTPInvalid, got %v", attempt, err)
		}
	}
	if _, err := h.BotVerifyOTP(uniACtx, "tg:9002", "student@fa.ru", wrongCode); !errors.Is(err, security.ErrOTPMaxAttempts) {
		t.Fatalf("5th failed attempt: expected ErrOTPMaxAttempts, got %v", err)
	}
	// Even the right code fails once max attempts reached.
	if _, err := h.BotVerifyOTP(uniACtx, "tg:9002", "student@fa.ru", lastOTPCode); !errors.Is(err, security.ErrOTPMaxAttempts) {
		t.Fatalf("locked challenge must reject valid code, got %v", err)
	}

	// Advance clock 61s -> new OTP allowed -> advance 11m -> expired!
	now = now.Add(61 * time.Second)
	if err := h.BotRequestOTP(uniACtx, "tg:9002", "student@fa.ru"); err != nil {
		t.Fatalf("BotRequestOTP after cooldown failed: %v", err)
	}
	expiredCode := lastOTPCode
	now = now.Add(11 * time.Minute)
	if _, err := h.BotVerifyOTP(uniACtx, "tg:9002", "student@fa.ru", expiredCode); !errors.Is(err, security.ErrOTPExpired) {
		t.Fatalf("expected ErrOTPExpired after 11m, got %v", err)
	}

	// Request fresh OTP and verify -> permanent binding within uni-a (NOT uni-b!).
	if err := h.BotRequestOTP(uniACtx, "tg:9002", "student@fa.ru"); err != nil {
		t.Fatalf("fresh BotRequestOTP failed: %v", err)
	}
	verified, err := h.BotVerifyOTP(uniACtx, "tg:9002", "student@fa.ru", lastOTPCode)
	if err != nil || verified != "student@fa.ru" {
		t.Fatalf("expected verified student@fa.ru, got %q err=%v", verified, err)
	}
	// Now tg:9002 can submit in uni-a, while still unverified in uni-b.
	if _, err := h.IngestMessage(uniACtx, models.IngestRequest{Channel: "bot", Sender: "tg:9002", Message: "Помогите восстановить доступ к почте"}); err != nil {
		t.Fatalf("verified OTP bot submit in uni-a failed: %v", err)
	}
	setAccess("uni-b", settings.RequesterAccessSettings{Mode: settings.RequesterAccessEmailDomainOTP, AllowedDomains: []string{"fa.ru"}, RateLimit5m: 10, RateLimit24h: 40})
	if _, err := h.IngestMessage(uniBCtx, models.IngestRequest{Channel: "bot", Sender: "tg:9002", Message: "Запрос в другой вуз"}); !errors.Is(err, security.ErrRequesterVerificationNeeded) {
		t.Fatalf("verification in uni-a must NOT leak to uni-b, got %v", err)
	}

	// 6) Suspended workspace blocks seamless QR, OTP, tracking, and bot submission.
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET status='suspended' WHERE tenant_id='uni-a'`); err != nil {
		t.Fatalf("suspend uni-a: %v", err)
	}
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/public/assets/asset-d103", nil))
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "workspace_suspended") {
		t.Fatalf("expected 403 workspace_suspended for public QR asset, got %d: %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/public/tickets/"+qrResp.TrackingToken, nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 workspace_suspended for public tracker, got %d", rec.Code)
	}
	if _, err := h.IngestMessage(uniACtx, models.IngestRequest{Channel: "bot", Sender: "tg:9002", Message: "Заявка в приостановленный вуз"}); !errors.Is(err, security.ErrWorkspaceSuspended) {
		t.Fatalf("expected ErrWorkspaceSuspended for suspended bot ingest, got %v", err)
	}
}
