package platformadmin

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"flowops-ai/internal/cryptobox"
	"flowops-ai/internal/security"
)

func setupTestSuperAdmin(t *testing.T, enabled bool, cidrs string) (*Handler, *MemoryStore, string) {
	t.Helper()
	t.Setenv("FLOWOPS_MASTER_SECRET_KEY", base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef")))
	t.Setenv("FLOWOPS_TRUSTED_PROXIES", "")

	prefixes, err := ParseAllowCIDRs(cidrs)
	if err != nil {
		t.Fatalf("ParseAllowCIDRs: %v", err)
	}
	store := NewMemoryStore()
	_, totpSecret, _, err := CreateAdminWithTOTP(
		context.Background(),
		store,
		"superadmin@platform.local",
		"SuperAdminPass!2026",
		DefaultTOTPIssuer,
	)
	if err != nil {
		t.Fatalf("CreateAdminWithTOTP: %v", err)
	}
	cfg := Config{Enabled: enabled, AllowCIDRs: prefixes}
	providerStatus := func() (string, string, string) {
		return "llm", "Yandex AI Studio (РФ контур)", "aliceai-llm"
	}
	h := NewHandler(store, cfg, providerStatus)
	return h, store, totpSecret
}

func doSuperAdminLogin(t *testing.T, h *Handler, remoteAddr, email, password, totpCode string) *httptest.ResponseRecorder {
	t.Helper()
	body, _ := json.Marshal(map[string]string{
		"email":     email,
		"password":  password,
		"totp_code": totpCode,
	})
	req := httptest.NewRequest(http.MethodPost, "/platform-admin/api/login", bytes.NewReader(body))
	req.RemoteAddr = remoteAddr
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func extractPlatformAuth(t *testing.T, res *http.Response) (*http.Cookie, *http.Cookie, string) {
	t.Helper()
	var sessCookie, csrfCookie *http.Cookie
	for _, c := range res.Cookies() {
		switch c.Name {
		case SessionCookieName:
			sessCookie = c
		case CSRFCookieName:
			csrfCookie = c
		}
	}
	if sessCookie == nil || csrfCookie == nil {
		t.Fatalf("expected %s and %s cookies, got %v", SessionCookieName, CSRFCookieName, res.Cookies())
	}
	return sessCookie, csrfCookie, csrfCookie.Value
}

func TestSuperAdminDisabledReturns404(t *testing.T) {
	h, _, _ := setupTestSuperAdmin(t, false, DefaultAllowCIDRs)

	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/platform-admin/api/me"},
		{http.MethodPost, "/platform-admin/api/login"},
		{http.MethodGet, "/platform-admin/api/health"},
		{http.MethodGet, "/platform-admin"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		req.RemoteAddr = "127.0.0.1:45678"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s %s when disabled: expected 404, got %d", tc.method, tc.path, rec.Code)
		}
	}
}

func TestSuperAdminCIDRIsolationReturns404(t *testing.T) {
	h, _, totpSecret := setupTestSuperAdmin(t, true, "10.100.0.0/24,127.0.0.1/32,::1/128")
	code, err := cryptobox.TOTPCodeAt(totpSecret, time.Now())
	if err != nil {
		t.Fatalf("TOTPCodeAt: %v", err)
	}

	// Disallowed public IP MUST receive 404 without disclosing route existence.
	disallowed := doSuperAdminLogin(t, h, "203.0.113.55:44321", "superadmin@platform.local", "SuperAdminPass!2026", code)
	if disallowed.Code != http.StatusNotFound {
		t.Fatalf("disallowed IP: expected 404, got %d body=%s", disallowed.Code, disallowed.Body.String())
	}

	// Spoofed X-Forwarded-For from an untrusted peer MUST still receive 404.
	req := httptest.NewRequest(http.MethodGet, "/platform-admin/api/me", nil)
	req.RemoteAddr = "203.0.113.55:12345"
	req.Header.Set("X-Forwarded-For", "127.0.0.1")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("spoofed XFF from untrusted peer: expected 404, got %d", rec.Code)
	}

	// Allowed WireGuard VPN subnet succeeds on login.
	allowedVPN := doSuperAdminLogin(t, h, "10.100.0.42:55555", "superadmin@platform.local", "SuperAdminPass!2026", code)
	if allowedVPN.Code != http.StatusOK {
		t.Fatalf("allowed VPN IP: expected 200, got %d body=%s", allowedVPN.Code, allowedVPN.Body.String())
	}

	// Allowed IPv6 loopback gets past CIDR check (401 because unauthenticated, NOT 404).
	ipv6Req := httptest.NewRequest(http.MethodGet, "/platform-admin/api/me", nil)
	ipv6Req.RemoteAddr = "[::1]:54321"
	ipv6Rec := httptest.NewRecorder()
	h.ServeHTTP(ipv6Rec, ipv6Req)
	if ipv6Rec.Code != http.StatusUnauthorized {
		t.Fatalf("allowed IPv6 loopback unauthenticated: expected 401, got %d", ipv6Rec.Code)
	}

	// Trusted reverse proxy forwarding an allowed client IP is accepted,
	// while forwarding a disallowed client IP returns 404.
	t.Setenv("FLOWOPS_TRUSTED_PROXIES", "172.18.0.1/32")
	proxiedOK := httptest.NewRequest(http.MethodGet, "/platform-admin/api/me", nil)
	proxiedOK.RemoteAddr = "172.18.0.1:40000"
	proxiedOK.Header.Set("X-Forwarded-For", "10.100.0.9")
	proxiedOKRec := httptest.NewRecorder()
	h.ServeHTTP(proxiedOKRec, proxiedOK)
	if proxiedOKRec.Code != http.StatusUnauthorized {
		t.Fatalf("trusted proxy with allowed XFF: expected 401, got %d", proxiedOKRec.Code)
	}

	proxiedBlocked := httptest.NewRequest(http.MethodGet, "/platform-admin/api/me", nil)
	proxiedBlocked.RemoteAddr = "172.18.0.1:40000"
	proxiedBlocked.Header.Set("X-Forwarded-For", "198.51.100.12")
	proxiedBlockedRec := httptest.NewRecorder()
	h.ServeHTTP(proxiedBlockedRec, proxiedBlocked)
	if proxiedBlockedRec.Code != http.StatusNotFound {
		t.Fatalf("trusted proxy with disallowed XFF: expected 404, got %d", proxiedBlockedRec.Code)
	}
}

func TestSuperAdminRejectsRegularTenantAdmin(t *testing.T) {
	// 1. RBAC layer explicitly denies regular workspace admin on /platform-admin*.
	for _, path := range []string{"/platform-admin", "/platform-admin/api/me", "/platform-admin/api/workspaces", "/platform-admin/api/provisioning-keys"} {
		if security.AllowRequest("admin", http.MethodGet, path) {
			t.Fatalf("regular tenant admin must NOT be allowed on %s", path)
		}
	}

	// 2. HTTP layer ignores tenant cookies and Bearer tokens completely.
	h, _, _ := setupTestSuperAdmin(t, true, DefaultAllowCIDRs)
	for _, endpoint := range []string{
		"/platform-admin/api/me",
		"/platform-admin/api/workspaces",
		"/platform-admin/api/provisioning-keys",
		"/platform-admin/api/audit",
		"/platform-admin/api/health",
	} {
		req := httptest.NewRequest(http.MethodGet, endpoint, nil)
		req.RemoteAddr = "127.0.0.1:50000"
		req.AddCookie(&http.Cookie{Name: "flowops_session", Value: "tenant-admin-session-token"})
		req.AddCookie(&http.Cookie{Name: "flowops_csrf", Value: "tenant-admin-csrf-token"})
		req.Header.Set("Authorization", "Bearer flw_tenant_admin_token_12345678901234567890")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("tenant admin credentials on %s: expected 401, got %d body=%s", endpoint, rec.Code, rec.Body.String())
		}
	}
}

func TestSuperAdminNoPublicSignupOrPasswordReset(t *testing.T) {
	h, _, _ := setupTestSuperAdmin(t, true, DefaultAllowCIDRs)
	for _, path := range []string{
		"/platform-admin/api/register",
		"/platform-admin/api/signup",
		"/platform-admin/api/reset-password",
		"/platform-admin/api/admins",
	} {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{}`))
		req.RemoteAddr = "127.0.0.1:50001"
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("expected 404 on %s, got %d", path, rec.Code)
		}
	}
}

func TestSuperAdminAuthTOTPCookieCSRFWorkspacesKeysAuditAndHealth(t *testing.T) {
	h, store, totpSecret := setupTestSuperAdmin(t, true, DefaultAllowCIDRs)
	store.SeedWorkspace(WorkspaceSummary{
		TenantID:         "ws_uni_1",
		Name:             "Университет Альфа",
		OrganizationType: "education",
		Status:           "pilot",
		PilotStage:       "shadow",
		DailyAILimit:     150,
		MonthlyBudgetRub: 50000,
		TicketsTotal:     42,
		TicketsLast30d:   19,
		TicketsOpen:      7,
		ActiveUsers:      12,
		AICallsToday:     18,
		AICallsTotal:     320,
	})
	store.SetHealth(DeliveryQueueHealth{Pending: 2, Processing: 1, Failed: 0, SentLast24h: 19}, nil)

	// Login without valid TOTP MUST fail.
	badTOTP := doSuperAdminLogin(t, h, "127.0.0.1:51000", "superadmin@platform.local", "SuperAdminPass!2026", "000000")
	if badTOTP.Code != http.StatusUnauthorized {
		t.Fatalf("bad TOTP: expected 401, got %d", badTOTP.Code)
	}

	// Valid TOTP login succeeds and issues HttpOnly/SameSite=Strict cookies.
	code, err := cryptobox.TOTPCodeAt(totpSecret, time.Now())
	if err != nil {
		t.Fatalf("TOTPCodeAt: %v", err)
	}
	loginRec := doSuperAdminLogin(t, h, "127.0.0.1:51000", "superadmin@platform.local", "SuperAdminPass!2026", code)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("valid login: expected 200, got %d body=%s", loginRec.Code, loginRec.Body.String())
	}
	sessCookie, csrfCookie, csrfToken := extractPlatformAuth(t, loginRec.Result())
	if !sessCookie.HttpOnly || sessCookie.SameSite != http.SameSiteStrictMode || sessCookie.Path != "/platform-admin" {
		t.Fatalf("unexpected session cookie attributes: %+v", sessCookie)
	}
	if csrfCookie.SameSite != http.SameSiteStrictMode || csrfCookie.Path != "/platform-admin" {
		t.Fatalf("unexpected csrf cookie attributes: %+v", csrfCookie)
	}

	// GET /me works with platform session cookie.
	meReq := httptest.NewRequest(http.MethodGet, "/platform-admin/api/me", nil)
	meReq.RemoteAddr = "127.0.0.1:51000"
	meReq.AddCookie(sessCookie)
	meRec := httptest.NewRecorder()
	h.ServeHTTP(meRec, meReq)
	if meRec.Code != http.StatusOK || !strings.Contains(meRec.Body.String(), "superadmin@platform.local") {
		t.Fatalf("GET /me: expected 200 with email, got %d %s", meRec.Code, meRec.Body.String())
	}

	// GET /workspaces returns aggregate stats ONLY (no raw_text / messages / PII fields).
	wsReq := httptest.NewRequest(http.MethodGet, "/platform-admin/api/workspaces", nil)
	wsReq.RemoteAddr = "127.0.0.1:51000"
	wsReq.AddCookie(sessCookie)
	wsRec := httptest.NewRecorder()
	h.ServeHTTP(wsRec, wsReq)
	if wsRec.Code != http.StatusOK {
		t.Fatalf("GET /workspaces: expected 200, got %d", wsRec.Code)
	}
	wsBody := wsRec.Body.String()
	for _, forbidden := range []string{"raw_text", "user_email", "messages", "password_hash", "totp_secret"} {
		if strings.Contains(wsBody, forbidden) {
			t.Fatalf("GET /workspaces leaked forbidden field %q in %s", forbidden, wsBody)
		}
	}
	if !strings.Contains(wsBody, `"tickets_total":42`) || !strings.Contains(wsBody, `"tickets_last_30d":19`) || !strings.Contains(wsBody, `"ai_calls_today":18`) {
		t.Fatalf("GET /workspaces missing expected aggregates: %s", wsBody)
	}

	// PATCH /workspaces/{tenant_id} WITHOUT CSRF token MUST be rejected with 403.
	noCSRF := httptest.NewRequest(http.MethodPatch, "/platform-admin/api/workspaces/ws_uni_1", strings.NewReader(`{"status":"suspended"}`))
	noCSRF.RemoteAddr = "127.0.0.1:51000"
	noCSRF.Header.Set("Content-Type", "application/json")
	noCSRF.AddCookie(sessCookie)
	noCSRF.AddCookie(csrfCookie)
	noCSRFRec := httptest.NewRecorder()
	h.ServeHTTP(noCSRFRec, noCSRF)
	if noCSRFRec.Code != http.StatusForbidden {
		t.Fatalf("PATCH without CSRF header: expected 403, got %d", noCSRFRec.Code)
	}

	// PATCH /workspaces/{tenant_id} WITH CSRF token succeeds.
	patchBody := `{"status":"suspended","pilot_stage":"paused","daily_ai_limit":50,"monthly_budget_rub":120000,"pilot_started_at":"2026-09-01T00:00:00Z","pilot_ends_at":"2026-12-31T23:59:59Z"}`
	patchReq := httptest.NewRequest(http.MethodPatch, "/platform-admin/api/workspaces/ws_uni_1", strings.NewReader(patchBody))
	patchReq.RemoteAddr = "127.0.0.1:51000"
	patchReq.Header.Set("Content-Type", "application/json")
	patchReq.Header.Set(CSRFHeaderName, csrfToken)
	patchReq.AddCookie(sessCookie)
	patchReq.AddCookie(csrfCookie)
	patchRec := httptest.NewRecorder()
	h.ServeHTTP(patchRec, patchReq)
	if patchRec.Code != http.StatusOK {
		t.Fatalf("PATCH /workspaces/ws_uni_1: expected 200, got %d body=%s", patchRec.Code, patchRec.Body.String())
	}
	if !strings.Contains(patchRec.Body.String(), `"status":"suspended"`) || !strings.Contains(patchRec.Body.String(), `"daily_ai_limit":50`) {
		t.Fatalf("unexpected PATCH response: %s", patchRec.Body.String())
	}

	// POST /provisioning-keys returns raw_key ONCE.
	createKeyBody := `{"org_name_hint":"МГТУ Тест","organization_type":"education","pilot_stage":"shadow","daily_ai_limit":300,"monthly_budget_rub":75000,"expires_in_hours":48}`
	createKeyReq := httptest.NewRequest(http.MethodPost, "/platform-admin/api/provisioning-keys", strings.NewReader(createKeyBody))
	createKeyReq.RemoteAddr = "127.0.0.1:51000"
	createKeyReq.Header.Set("Content-Type", "application/json")
	createKeyReq.Header.Set(CSRFHeaderName, csrfToken)
	createKeyReq.AddCookie(sessCookie)
	createKeyReq.AddCookie(csrfCookie)
	createKeyRec := httptest.NewRecorder()
	h.ServeHTTP(createKeyRec, createKeyReq)
	if createKeyRec.Code != http.StatusCreated {
		t.Fatalf("POST /provisioning-keys: expected 201, got %d body=%s", createKeyRec.Code, createKeyRec.Body.String())
	}
	var keyResp struct {
		Key    ProvisioningKey `json:"key"`
		RawKey string          `json:"raw_key"`
	}
	if err := json.Unmarshal(createKeyRec.Body.Bytes(), &keyResp); err != nil {
		t.Fatalf("unmarshal key response: %v", err)
	}
	if !strings.HasPrefix(keyResp.RawKey, "flwp_") || keyResp.Key.KeyPrefix != keyResp.RawKey[:12] {
		t.Fatalf("unexpected raw key / prefix: raw=%q prefix=%q", keyResp.RawKey, keyResp.Key.KeyPrefix)
	}

	// GET /provisioning-keys MUST NOT expose raw_key or key_hash.
	listKeysReq := httptest.NewRequest(http.MethodGet, "/platform-admin/api/provisioning-keys", nil)
	listKeysReq.RemoteAddr = "127.0.0.1:51000"
	listKeysReq.AddCookie(sessCookie)
	listKeysRec := httptest.NewRecorder()
	h.ServeHTTP(listKeysRec, listKeysReq)
	if listKeysRec.Code != http.StatusOK {
		t.Fatalf("GET /provisioning-keys: expected 200, got %d", listKeysRec.Code)
	}
	if strings.Contains(listKeysRec.Body.String(), keyResp.RawKey) || strings.Contains(listKeysRec.Body.String(), "key_hash") {
		t.Fatalf("GET /provisioning-keys leaked secret material: %s", listKeysRec.Body.String())
	}

	// DELETE /provisioning-keys/{id} revokes unused key; second revoke returns 409.
	delReq := httptest.NewRequest(http.MethodDelete, "/platform-admin/api/provisioning-keys/"+keyResp.Key.ID, nil)
	delReq.RemoteAddr = "127.0.0.1:51000"
	delReq.Header.Set(CSRFHeaderName, csrfToken)
	delReq.AddCookie(sessCookie)
	delReq.AddCookie(csrfCookie)
	delRec := httptest.NewRecorder()
	h.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusOK {
		t.Fatalf("DELETE /provisioning-keys: expected 200, got %d body=%s", delRec.Code, delRec.Body.String())
	}
	delAgainRec := httptest.NewRecorder()
	h.ServeHTTP(delAgainRec, delReq)
	if delAgainRec.Code != http.StatusConflict {
		t.Fatalf("second DELETE /provisioning-keys: expected 409, got %d", delAgainRec.Code)
	}

	// Create a second key, mark it used, and verify DELETE returns 409 Conflict.
	createKey2Rec := httptest.NewRecorder()
	createKey2Req := httptest.NewRequest(http.MethodPost, "/platform-admin/api/provisioning-keys", strings.NewReader(createKeyBody))
	createKey2Req.RemoteAddr = "127.0.0.1:51000"
	createKey2Req.Header.Set("Content-Type", "application/json")
	createKey2Req.Header.Set(CSRFHeaderName, csrfToken)
	createKey2Req.AddCookie(sessCookie)
	createKey2Req.AddCookie(csrfCookie)
	h.ServeHTTP(createKey2Rec, createKey2Req)
	var keyResp2 struct {
		Key ProvisioningKey `json:"key"`
	}
	_ = json.Unmarshal(createKey2Rec.Body.Bytes(), &keyResp2)
	store.MarkKeyUsed(keyResp2.Key.ID, "ws_new_uni")

	delUsedReq := httptest.NewRequest(http.MethodDelete, "/platform-admin/api/provisioning-keys/"+keyResp2.Key.ID, nil)
	delUsedReq.RemoteAddr = "127.0.0.1:51000"
	delUsedReq.Header.Set(CSRFHeaderName, csrfToken)
	delUsedReq.AddCookie(sessCookie)
	delUsedReq.AddCookie(csrfCookie)
	delUsedRec := httptest.NewRecorder()
	h.ServeHTTP(delUsedRec, delUsedReq)
	if delUsedRec.Code != http.StatusConflict {
		t.Fatalf("DELETE used provisioning key: expected 409, got %d", delUsedRec.Code)
	}

	// GET /audit captures login, workspace patch, key creation and key revocation.
	auditReq := httptest.NewRequest(http.MethodGet, "/platform-admin/api/audit?limit=20", nil)
	auditReq.RemoteAddr = "127.0.0.1:51000"
	auditReq.AddCookie(sessCookie)
	auditRec := httptest.NewRecorder()
	h.ServeHTTP(auditRec, auditReq)
	if auditRec.Code != http.StatusOK {
		t.Fatalf("GET /audit: expected 200, got %d", auditRec.Code)
	}
	for _, ev := range []string{"LOGIN_FAILED", "LOGIN_SUCCESS", "WORKSPACE_UPDATED", "PROVISIONING_KEY_CREATED", "PROVISIONING_KEY_REVOKED"} {
		if !strings.Contains(auditRec.Body.String(), ev) {
			t.Fatalf("GET /audit missing event %q: %s", ev, auditRec.Body.String())
		}
	}

	// GET /health reports DB, AI provider, and ticket_deliveries queue.
	healthReq := httptest.NewRequest(http.MethodGet, "/platform-admin/api/health", nil)
	healthReq.RemoteAddr = "127.0.0.1:51000"
	healthReq.AddCookie(sessCookie)
	healthRec := httptest.NewRecorder()
	h.ServeHTTP(healthRec, healthReq)
	if healthRec.Code != http.StatusOK {
		t.Fatalf("GET /health: expected 200, got %d body=%s", healthRec.Code, healthRec.Body.String())
	}
	if !strings.Contains(healthRec.Body.String(), `"aliceai-llm"`) || !strings.Contains(healthRec.Body.String(), `"sent_last_24h":19`) {
		t.Fatalf("unexpected /health payload: %s", healthRec.Body.String())
	}

	// POST /logout invalidates session immediately.
	logoutReq := httptest.NewRequest(http.MethodPost, "/platform-admin/api/logout", nil)
	logoutReq.RemoteAddr = "127.0.0.1:51000"
	logoutReq.Header.Set(CSRFHeaderName, csrfToken)
	logoutReq.AddCookie(sessCookie)
	logoutReq.AddCookie(csrfCookie)
	logoutRec := httptest.NewRecorder()
	h.ServeHTTP(logoutRec, logoutReq)
	if logoutRec.Code != http.StatusOK {
		t.Fatalf("POST /logout: expected 200, got %d", logoutRec.Code)
	}

	meAfterLogout := httptest.NewRecorder()
	h.ServeHTTP(meAfterLogout, meReq)
	if meAfterLogout.Code != http.StatusUnauthorized {
		t.Fatalf("GET /me after logout: expected 401, got %d", meAfterLogout.Code)
	}
}

func TestSuperAdminDisableAndResetTOTPRevokeSessions(t *testing.T) {
	h, store, totpSecret := setupTestSuperAdmin(t, true, DefaultAllowCIDRs)
	code, _ := cryptobox.TOTPCodeAt(totpSecret, time.Now())
	loginRec := doSuperAdminLogin(t, h, "127.0.0.1:52000", "superadmin@platform.local", "SuperAdminPass!2026", code)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("login failed: %d", loginRec.Code)
	}
	sessCookie, _, _ := extractPlatformAuth(t, loginRec.Result())

	// Resetting TOTP revokes existing session and invalidates old TOTP secret.
	_, newSecret, _, err := ResetAdminTOTPAccount(context.Background(), store, "superadmin@platform.local", DefaultTOTPIssuer)
	if err != nil {
		t.Fatalf("ResetAdminTOTPAccount: %v", err)
	}
	meReq := httptest.NewRequest(http.MethodGet, "/platform-admin/api/me", nil)
	meReq.RemoteAddr = "127.0.0.1:52000"
	meReq.AddCookie(sessCookie)
	meRec := httptest.NewRecorder()
	h.ServeHTTP(meRec, meReq)
	if meRec.Code != http.StatusUnauthorized {
		t.Fatalf("session must be revoked after reset-totp, got %d", meRec.Code)
	}

	// Login with new TOTP works.
	newCode, _ := cryptobox.TOTPCodeAt(newSecret, time.Now())
	login2 := doSuperAdminLogin(t, h, "127.0.0.1:52000", "superadmin@platform.local", "SuperAdminPass!2026", newCode)
	if login2.Code != http.StatusOK {
		t.Fatalf("login with new TOTP failed: %d %s", login2.Code, login2.Body.String())
	}
	sessCookie2, _, _ := extractPlatformAuth(t, login2.Result())

	// Disabling admin revokes session and blocks future logins.
	if _, err := DisableAdminAccount(context.Background(), store, "superadmin@platform.local"); err != nil {
		t.Fatalf("DisableAdminAccount: %v", err)
	}
	meReq2 := httptest.NewRequest(http.MethodGet, "/platform-admin/api/me", nil)
	meReq2.RemoteAddr = "127.0.0.1:52000"
	meReq2.AddCookie(sessCookie2)
	meRec2 := httptest.NewRecorder()
	h.ServeHTTP(meRec2, meReq2)
	if meRec2.Code != http.StatusUnauthorized {
		t.Fatalf("session must be revoked after disable, got %d", meRec2.Code)
	}
	loginDisabled := doSuperAdminLogin(t, h, "127.0.0.1:52000", "superadmin@platform.local", "SuperAdminPass!2026", newCode)
	if loginDisabled.Code != http.StatusUnauthorized {
		t.Fatalf("disabled admin login must fail with 401, got %d", loginDisabled.Code)
	}
}

func TestSuperAdminLoginRateLimit(t *testing.T) {
	h, store, totpSecret := setupTestSuperAdmin(t, true, "10.100.0.0/24,127.0.0.1/32")
	current := time.Now().UTC()
	h.nowFunc = func() time.Time { return current }

	// 10 failed login attempts from one VPN NAT IP hit the per-IP limit (10/min).
	for i := 0; i < 10; i++ {
		rec := doSuperAdminLogin(t, h, "10.100.0.5:40000", "superadmin@platform.local", "WrongPassword1234", "000000")
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: expected 401, got %d", i+1, rec.Code)
		}
	}

	// 11th attempt from same IP must return 429 even with valid password + TOTP.
	code, err := cryptobox.TOTPCodeAt(totpSecret, current)
	if err != nil {
		t.Fatalf("TOTPCodeAt: %v", err)
	}
	limitedIP := doSuperAdminLogin(t, h, "10.100.0.5:40001", "superadmin@platform.local", "SuperAdminPass!2026", code)
	if limitedIP.Code != http.StatusTooManyRequests {
		t.Fatalf("11th attempt from same IP: expected 429, got %d body=%s", limitedIP.Code, limitedIP.Body.String())
	}

	// Another IP targeting the same email also hits the per-email limit (10/min).
	limitedEmail := doSuperAdminLogin(t, h, "10.100.0.9:40002", "superadmin@platform.local", "SuperAdminPass!2026", code)
	if limitedEmail.Code != http.StatusTooManyRequests {
		t.Fatalf("attempt on rate-limited email from another IP: expected 429, got %d body=%s", limitedEmail.Code, limitedEmail.Body.String())
	}

	// Audit log must record LOGIN_RATE_LIMITED.
	entries, err := store.ListAudit(context.Background(), 20)
	if err != nil {
		t.Fatalf("ListAudit: %v", err)
	}
	foundRateLimitAudit := false
	for _, e := range entries {
		if e.EventType == "LOGIN_RATE_LIMITED" {
			foundRateLimitAudit = true
			break
		}
	}
	if !foundRateLimitAudit {
		t.Fatal("expected LOGIN_RATE_LIMITED entry in platform_audit_logs")
	}

	// After 61 seconds the rate-limit window expires and valid login succeeds.
	current = current.Add(61 * time.Second)
	freshCode, _ := cryptobox.TOTPCodeAt(totpSecret, current)
	recovered := doSuperAdminLogin(t, h, "10.100.0.5:40003", "superadmin@platform.local", "SuperAdminPass!2026", freshCode)
	if recovered.Code != http.StatusOK {
		t.Fatalf("login after rate-limit window reset: expected 200, got %d body=%s", recovered.Code, recovered.Body.String())
	}
}

func TestSuperAdminHTMLAndAssetsCIDRIsolation(t *testing.T) {
	brandFS := fstest.MapFS{
		"flowops-mark.png":    &fstest.MapFile{Data: []byte("\x89PNG\r\n\x1a\nfake")},
		"fonts/golos-400.ttf": &fstest.MapFile{Data: []byte("fake-ttf-400")},
	}
	assetChecks := []struct {
		path        string
		contentType string
		contains    string
	}{
		{"/platform-admin", "text/html", "sa-login-form"},
		{"/platform-admin/", "text/html", "Панель суперадминистратора"},
		{"/platform-admin/assets/platform-admin.css", "text/css", "--blue-dark: #075b65"},
		{"/platform-admin/assets/platform-admin.js", "application/javascript", "X-Platform-CSRF-Token"},
		{"/platform-admin/assets/theme.js", "application/javascript", "flowops_theme"},
		{"/platform-admin/assets/flowops-mark.png", "image/png", "PNG"},
		{"/platform-admin/assets/fonts/golos-400.ttf", "font/ttf", "fake-ttf-400"},
	}

	// 1. When FLOWOPS_SUPERADMIN_ENABLED=false, HTML and ALL assets MUST return 404.
	disabledHandler, _, _ := setupTestSuperAdmin(t, false, DefaultAllowCIDRs)
	disabledHandler.WithBrandAssets(brandFS)
	for _, tc := range assetChecks {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		req.RemoteAddr = "127.0.0.1:41234"
		rec := httptest.NewRecorder()
		disabledHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("disabled %s: expected 404, got %d", tc.path, rec.Code)
		}
	}

	// 2. When enabled, disallowed IPs (and spoofed XFF) MUST receive 404 on HTML and ALL assets.
	enabledHandler, _, _ := setupTestSuperAdmin(t, true, "10.100.0.0/24,127.0.0.1/32")
	enabledHandler.WithBrandAssets(brandFS)
	for _, tc := range assetChecks {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		req.RemoteAddr = "198.51.100.77:51234"
		req.Header.Set("X-Forwarded-For", "127.0.0.1")
		rec := httptest.NewRecorder()
		enabledHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("disallowed IP %s: expected 404, got %d", tc.path, rec.Code)
		}
	}

	// 3. Allowed VPN CIDR receives 200 with exact Content-Type and Cache-Control: no-store.
	for _, tc := range assetChecks {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		req.RemoteAddr = "10.100.0.15:51234"
		rec := httptest.NewRecorder()
		enabledHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("allowed IP %s: expected 200, got %d body=%s", tc.path, rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Header().Get("Content-Type"), tc.contentType) {
			t.Fatalf("allowed IP %s: expected Content-Type %q, got %q", tc.path, tc.contentType, rec.Header().Get("Content-Type"))
		}
		if rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("allowed IP %s: expected Cache-Control no-store, got %q", tc.path, rec.Header().Get("Cache-Control"))
		}
		if !strings.Contains(rec.Body.String(), tc.contains) {
			t.Fatalf("allowed IP %s: response missing %q", tc.path, tc.contains)
		}
	}

	// 4. Path traversal and unknown asset paths MUST return 404 even from allowed IP.
	for _, badPath := range []string{
		"/platform-admin/assets/../handler.go",
		"/platform-admin/assets/unknown.js",
		"/platform-admin/nonexistent",
	} {
		req := httptest.NewRequest(http.MethodGet, badPath, nil)
		req.RemoteAddr = "10.100.0.15:51235"
		rec := httptest.NewRecorder()
		enabledHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("bad asset path %s: expected 404, got %d", badPath, rec.Code)
		}
	}
}
