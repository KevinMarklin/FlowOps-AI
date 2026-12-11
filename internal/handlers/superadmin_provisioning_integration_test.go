package handlers

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"flowops-ai/internal/analyzer"
	"flowops-ai/internal/cryptobox"
	"flowops-ai/internal/knowledge"
	"flowops-ai/internal/models"
	"flowops-ai/internal/platformadmin"
	"flowops-ai/internal/security"
)

func TestSuspendedWorkspaceBlocksTicketCreationIntakeAndYandexAI(t *testing.T) {
	const suspendedTenant = "ws_suspended_unit"
	cleanup := security.RegisterWorkspaceStatusOverrideForTest(suspendedTenant, "suspended")
	defer cleanup()

	// Configure a mock Yandex AI endpoint and assert ZERO upstream HTTP calls
	// are ever made for a suspended workspace.
	var yandexCalls atomic.Int32
	yandexMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		yandexCalls.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"result":{"alternatives":[{"message":{"text":"{\"summary\":\"ok\"}"}}]}}`))
	}))
	defer yandexMock.Close()

	t.Setenv("FLOWOPS_AI_PROVIDERS", "yandex")
	t.Setenv("YANDEX_API_KEY", "test-yandex-key-1234567890")
	t.Setenv("YANDEX_FOLDER_ID", "test-folder-id")
	t.Setenv("YANDEX_API_URL", yandexMock.URL)

	kb, err := knowledge.Load(t.TempDir())
	if err != nil {
		t.Fatalf("knowledge.Load: %v", err)
	}
	an := analyzer.New(kb)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	h := NewTicketsHandler(nil, logger, an)

	suspendedCtx := security.WithPrincipal(context.Background(), security.Principal{
		ID:       "usr_emp_1",
		TenantID: suspendedTenant,
		Role:     "employee",
		Email:    "emp@suspended.edu",
	})

	// 1. POST /api/tickets -> 403 workspace_suspended.
	createReq := httptest.NewRequest(http.MethodPost, "/api/tickets", strings.NewReader(`{"raw_text":"Не работает проектор в аудитории 301"}`)).WithContext(suspendedCtx)
	createReq.Header.Set("Content-Type", "application/json")
	createRec := httptest.NewRecorder()
	h.Create(createRec, createReq)
	if createRec.Code != http.StatusForbidden || !strings.Contains(createRec.Body.String(), "workspace_suspended") {
		t.Fatalf("Create on suspended workspace: expected 403 workspace_suspended, got %d %s", createRec.Code, createRec.Body.String())
	}

	// 2. POST /api/v1/intake/preview -> 403 workspace_suspended.
	intakeReq := httptest.NewRequest(http.MethodPost, "/api/v1/intake/preview", strings.NewReader(`{"message":"Не работает принтер"}`)).WithContext(suspendedCtx)
	intakeReq.Header.Set("Content-Type", "application/json")
	intakeRec := httptest.NewRecorder()
	h.IntakePreview(intakeRec, intakeReq)
	if intakeRec.Code != http.StatusForbidden || !strings.Contains(intakeRec.Body.String(), "workspace_suspended") {
		t.Fatalf("IntakePreview on suspended workspace: expected 403 workspace_suspended, got %d %s", intakeRec.Code, intakeRec.Body.String())
	}

	// 3. IngestMessage -> ErrWorkspaceSuspended.
	_, ingestErr := h.IngestMessage(suspendedCtx, models.IngestRequest{
		Channel: "api",
		Sender:  "emp@suspended.edu",
		Message: "Не могу войти в личный кабинет",
	})
	if !errors.Is(ingestErr, security.ErrWorkspaceSuspended) {
		t.Fatalf("IngestMessage on suspended workspace: expected ErrWorkspaceSuspended, got %v", ingestErr)
	}

	// 4. Direct Yandex AI structured generation -> ErrWorkspaceSuspended and 0 HTTP calls.
	_, used, aiErr := an.GenerateStructured(suspendedCtx, "system", "user prompt")
	if !errors.Is(aiErr, security.ErrWorkspaceSuspended) || used {
		t.Fatalf("GenerateStructured on suspended workspace: expected ErrWorkspaceSuspended & used=false, got used=%v err=%v", used, aiErr)
	}

	// 5. Analyzer.Analyze -> does not invoke Yandex AI for suspended workspace.
	_ = an.Analyze(suspendedCtx, "Сбросьте пароль от корпоративной почты")
	if got := yandexCalls.Load(); got != 0 {
		t.Fatalf("expected 0 upstream Yandex AI HTTP calls for suspended workspace, got %d", got)
	}
}

// TestSuperAdminAndProvisioningPostgresIntegration verifies the full end-to-end
// PostgreSQL lifecycle when FLOWOPS_TEST_DATABASE_URL is configured (e.g. in CI):
// SuperAdmin login with TOTP -> issue provisioning key -> atomic workspace signup
// -> suspend workspace -> verify active sessions, login, ticket intake, and AI are blocked.
func TestSuperAdminAndProvisioningPostgresIntegration(t *testing.T) {
	db := replyTestDB(t)
	t.Chdir(t.TempDir())
	t.Setenv("FLOWOPS_MASTER_SECRET_KEY", base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef")))
	t.Setenv("FLOWOPS_ALLOW_OPEN_WORKSPACE_SIGNUP", "false")
	t.Setenv("FLOWOPS_TRUSTED_PROXIES", "")

	store := platformadmin.NewPGStore(db)
	email := "root_" + strings.ReplaceAll(time.Now().UTC().Format("150405.000000"), ".", "") + "@platform.test"
	_, totpSecret, _, err := platformadmin.CreateAdminWithTOTP(context.Background(), store, email, "SuperAdminPGPass!2026", platformadmin.DefaultTOTPIssuer)
	if err != nil {
		t.Fatalf("CreateAdminWithTOTP: %v", err)
	}
	prefixes, err := platformadmin.ParseAllowCIDRs(platformadmin.DefaultAllowCIDRs)
	if err != nil {
		t.Fatalf("ParseAllowCIDRs: %v", err)
	}
	saHandler := platformadmin.NewHandler(store, platformadmin.Config{Enabled: true, AllowCIDRs: prefixes}, func() (string, string, string) {
		return "llm", "Yandex AI Studio (РФ контур)", "aliceai-llm"
	})

	// 1. Login as SuperAdmin with RFC 6238 TOTP.
	totpCode, err := cryptobox.TOTPCodeAt(totpSecret, time.Now())
	if err != nil {
		t.Fatalf("TOTPCodeAt: %v", err)
	}
	loginBody, _ := json.Marshal(map[string]string{"email": email, "password": "SuperAdminPGPass!2026", "totp_code": totpCode})
	loginReq := httptest.NewRequest(http.MethodPost, "/platform-admin/api/login", bytes.NewReader(loginBody))
	loginReq.RemoteAddr = "127.0.0.1:41000"
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	saHandler.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("superadmin login: expected 200, got %d %s", loginRec.Code, loginRec.Body.String())
	}
	var sessCookie, csrfCookie *http.Cookie
	for _, c := range loginRec.Result().Cookies() {
		if c.Name == platformadmin.SessionCookieName {
			sessCookie = c
		}
		if c.Name == platformadmin.CSRFCookieName {
			csrfCookie = c
		}
	}
	if sessCookie == nil || csrfCookie == nil {
		t.Fatalf("missing platform admin cookies")
	}

	// 2. Issue a single-use provisioning key via SuperAdmin API.
	keyReq := httptest.NewRequest(http.MethodPost, "/platform-admin/api/provisioning-keys", strings.NewReader(`{"org_name_hint":"ВУЗ Интеграция","organization_type":"education","pilot_stage":"shadow","daily_ai_limit":77,"monthly_budget_rub":45000,"expires_in_hours":24}`))
	keyReq.RemoteAddr = "127.0.0.1:41000"
	keyReq.Header.Set("Content-Type", "application/json")
	keyReq.Header.Set(platformadmin.CSRFHeaderName, csrfCookie.Value)
	keyReq.AddCookie(sessCookie)
	keyReq.AddCookie(csrfCookie)
	keyRec := httptest.NewRecorder()
	saHandler.ServeHTTP(keyRec, keyReq)
	if keyRec.Code != http.StatusCreated {
		t.Fatalf("create provisioning key: expected 201, got %d %s", keyRec.Code, keyRec.Body.String())
	}
	var issued struct {
		Key    platformadmin.ProvisioningKey `json:"key"`
		RawKey string                        `json:"raw_key"`
	}
	if err := json.Unmarshal(keyRec.Body.Bytes(), &issued); err != nil {
		t.Fatalf("unmarshal issued key: %v", err)
	}

	// 3. Signup without key must fail (403); signup with valid key succeeds (201); reuse fails (409).
	wsHandler := security.NewWorkspaceHandler(db)
	noKeyRec := httptest.NewRecorder()
	noKeyReq := httptest.NewRequest(http.MethodPost, "/api/v1/workspaces", strings.NewReader(`{"name":"No Key Org","organization_type":"education"}`))
	noKeyReq.RemoteAddr = "127.0.0.1:41001"
	wsHandler.Create(noKeyRec, noKeyReq)
	if noKeyRec.Code != http.StatusForbidden {
		t.Fatalf("signup without key: expected 403, got %d %s", noKeyRec.Code, noKeyRec.Body.String())
	}

	signupPayload, _ := json.Marshal(map[string]string{"name": "ВУЗ Интеграция", "provisioning_key": issued.RawKey})
	okRec := httptest.NewRecorder()
	okReq := httptest.NewRequest(http.MethodPost, "/api/v1/workspaces", bytes.NewReader(signupPayload))
	okReq.RemoteAddr = "127.0.0.1:41002"
	wsHandler.Create(okRec, okReq)
	if okRec.Code != http.StatusCreated {
		t.Fatalf("signup with valid key: expected 201, got %d %s", okRec.Code, okRec.Body.String())
	}
	var createdWS struct {
		TenantID     string `json:"tenant_id"`
		Token        string `json:"token"`
		Status       string `json:"status"`
		PilotStage   string `json:"pilot_stage"`
		DailyAILimit int    `json:"daily_ai_limit"`
	}
	if err := json.Unmarshal(okRec.Body.Bytes(), &createdWS); err != nil {
		t.Fatalf("unmarshal created workspace: %v", err)
	}
	if createdWS.PilotStage != "shadow" || createdWS.DailyAILimit != 77 || createdWS.Status != "pilot" {
		t.Fatalf("unexpected provisioned workspace attributes: %+v", createdWS)
	}

	reuseRec := httptest.NewRecorder()
	reuseReq := httptest.NewRequest(http.MethodPost, "/api/v1/workspaces", bytes.NewReader(signupPayload))
	reuseReq.RemoteAddr = "127.0.0.1:41003"
	wsHandler.Create(reuseRec, reuseReq)
	if reuseRec.Code != http.StatusConflict {
		t.Fatalf("reusing single-use key: expected 409, got %d %s", reuseRec.Code, reuseRec.Body.String())
	}

	// 4. Activate owner account, verify login works, then suspend via SuperAdmin PATCH.
	pwHandler := security.NewPasswordHandler(db)
	actPayload, _ := json.Marshal(map[string]string{
		"code":     createdWS.Token,
		"email":    "rector@vuz.test",
		"password": "RectorPassword!2026",
	})
	actReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/activate", bytes.NewReader(actPayload))
	actReq.Header.Set("Content-Type", "application/json")
	actRec := httptest.NewRecorder()
	pwHandler.Activate(actRec, actReq)
	if actRec.Code != http.StatusOK {
		t.Fatalf("activate workspace owner: expected 200, got %d %s", actRec.Code, actRec.Body.String())
	}

	// Suspend workspace via SuperAdmin PATCH.
	suspendReq := httptest.NewRequest(http.MethodPatch, "/platform-admin/api/workspaces/"+createdWS.TenantID, strings.NewReader(`{"status":"suspended"}`))
	suspendReq.RemoteAddr = "127.0.0.1:41000"
	suspendReq.Header.Set("Content-Type", "application/json")
	suspendReq.Header.Set(platformadmin.CSRFHeaderName, csrfCookie.Value)
	suspendReq.AddCookie(sessCookie)
	suspendReq.AddCookie(csrfCookie)
	suspendRec := httptest.NewRecorder()
	saHandler.ServeHTTP(suspendRec, suspendReq)
	if suspendRec.Code != http.StatusOK {
		t.Fatalf("suspend workspace: expected 200, got %d %s", suspendRec.Code, suspendRec.Body.String())
	}

	// Login for suspended workspace MUST now fail with 403 workspace_suspended.
	userLoginBody, _ := json.Marshal(map[string]string{"email": "rector@vuz.test", "password": "RectorPassword!2026"})
	userLoginReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", bytes.NewReader(userLoginBody))
	userLoginReq.RemoteAddr = "127.0.0.1:41004"
	userLoginReq.Header.Set("Content-Type", "application/json")
	userLoginRec := httptest.NewRecorder()
	pwHandler.Login(userLoginRec, userLoginReq)
	if userLoginRec.Code != http.StatusForbidden || !strings.Contains(userLoginRec.Body.String(), "workspace_suspended") {
		t.Fatalf("login on suspended workspace: expected 403 workspace_suspended, got %d %s", userLoginRec.Code, userLoginRec.Body.String())
	}

	// CheckWorkspaceActive returns ErrWorkspaceSuspended against real PostgreSQL.
	if err := security.CheckWorkspaceActive(context.Background(), db, createdWS.TenantID); !errors.Is(err, security.ErrWorkspaceSuspended) {
		t.Fatalf("CheckWorkspaceActive on suspended tenant: expected ErrWorkspaceSuspended, got %v", err)
	}

	// SuperAdmin /workspaces lists the provisioned workspace with aggregates and limits.
	listWSReq := httptest.NewRequest(http.MethodGet, "/platform-admin/api/workspaces", nil)
	listWSReq.RemoteAddr = "127.0.0.1:41000"
	listWSReq.AddCookie(sessCookie)
	listWSRec := httptest.NewRecorder()
	saHandler.ServeHTTP(listWSRec, listWSReq)
	if listWSRec.Code != http.StatusOK || !strings.Contains(listWSRec.Body.String(), createdWS.TenantID) || !strings.Contains(listWSRec.Body.String(), `"daily_ai_limit":77`) {
		t.Fatalf("superadmin /workspaces: expected 200 with %s, got %d %s", createdWS.TenantID, listWSRec.Code, listWSRec.Body.String())
	}

	// SuperAdmin /health returns 200 against real PostgreSQL.
	healthReq := httptest.NewRequest(http.MethodGet, "/platform-admin/api/health", nil)
	healthReq.RemoteAddr = "127.0.0.1:41000"
	healthReq.AddCookie(sessCookie)
	healthRec := httptest.NewRecorder()
	saHandler.ServeHTTP(healthRec, healthReq)
	if healthRec.Code != http.StatusOK || !strings.Contains(healthRec.Body.String(), `"status":"ok"`) || !strings.Contains(healthRec.Body.String(), `"ticket_deliveries"`) {
		t.Fatalf("superadmin /health: expected 200 ok, got %d %s", healthRec.Code, healthRec.Body.String())
	}
}
