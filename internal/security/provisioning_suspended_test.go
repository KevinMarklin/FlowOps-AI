package security

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"flowops-ai/internal/settings"
)

type fakeProvisioningRecord struct {
	KeyHash          string
	OrganizationType string
	PilotStage       string
	DailyAILimit     int
	MonthlyBudgetRub int64
	ExpiresAt        time.Time
	UsedAt           *time.Time
	UsedTenantID     string
	RevokedAt        *time.Time
}

type fakeWorkspaceStore struct {
	mu   sync.Mutex
	keys map[string]*fakeProvisioningRecord
}

func (f *fakeWorkspaceStore) addKey(rawKey string, rec fakeProvisioningRecord) {
	sum := sha256.Sum256([]byte(rawKey))
	rec.KeyHash = hex.EncodeToString(sum[:])
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.keys == nil {
		f.keys = map[string]*fakeProvisioningRecord{}
	}
	copyRec := rec
	f.keys[rec.KeyHash] = &copyRec
}

func (f *fakeWorkspaceStore) CreateWorkspace(_ context.Context, req WorkspaceCreateRequest) (WorkspaceCreateResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	orgType := req.OrganizationType
	status := "active"
	pilotStage := "active"
	dailyLimit := 200

	if req.ProvisioningKey != "" {
		sum := sha256.Sum256([]byte(req.ProvisioningKey))
		keyHash := hex.EncodeToString(sum[:])
		rec, ok := f.keys[keyHash]
		if !ok {
			return WorkspaceCreateResult{}, ErrProvisioningKeyInvalid
		}
		if rec.RevokedAt != nil {
			return WorkspaceCreateResult{}, ErrProvisioningKeyRevoked
		}
		if rec.UsedAt != nil {
			return WorkspaceCreateResult{}, ErrProvisioningKeyUsed
		}
		if !rec.ExpiresAt.After(time.Now()) {
			return WorkspaceCreateResult{}, ErrProvisioningKeyExpired
		}
		now := time.Now().UTC()
		rec.UsedAt = &now
		rec.UsedTenantID = req.TenantID
		orgType = rec.OrganizationType
		pilotStage = rec.PilotStage
		dailyLimit = rec.DailyAILimit
		if pilotStage != "active" {
			status = "pilot"
		}
	}

	org, ok := settings.Organization(orgType)
	if !ok {
		return WorkspaceCreateResult{}, errInvalidOrganizationType
	}
	return WorkspaceCreateResult{
		TenantID:     req.TenantID,
		Name:         req.Name,
		Organization: org,
		Status:       status,
		PilotStage:   pilotStage,
		DailyAILimit: dailyLimit,
	}, nil
}

func TestControlledWorkspaceSignupRequiresValidProvisioningKey(t *testing.T) {
	t.Setenv("FLOWOPS_ALLOW_OPEN_WORKSPACE_SIGNUP", "false")
	store := &fakeWorkspaceStore{}
	now := time.Now().UTC()
	revokedAt := now.Add(-time.Minute)

	validKey := "flwp_valid_single_use_key_1234567890"
	expiredKey := "flwp_expired_key_1234567890"
	revokedKey := "flwp_revoked_key_1234567890"

	store.addKey(validKey, fakeProvisioningRecord{
		OrganizationType: "education",
		PilotStage:       "shadow",
		DailyAILimit:     350,
		MonthlyBudgetRub: 90000,
		ExpiresAt:        now.Add(24 * time.Hour),
	})
	store.addKey(expiredKey, fakeProvisioningRecord{
		OrganizationType: "education",
		PilotStage:       "audit",
		DailyAILimit:     100,
		ExpiresAt:        now.Add(-time.Hour),
	})
	store.addKey(revokedKey, fakeProvisioningRecord{
		OrganizationType: "education",
		PilotStage:       "active",
		DailyAILimit:     100,
		ExpiresAt:        now.Add(24 * time.Hour),
		RevokedAt:        &revokedAt,
	})

	h := NewWorkspaceHandler(nil).WithCreationStore(store)

	postSignup := func(remoteAddr string, payload map[string]string) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/workspaces", bytes.NewReader(raw))
		req.RemoteAddr = remoteAddr
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.Create(rec, req)
		return rec
	}

	// 1. Missing key -> 403.
	if rec := postSignup("10.0.0.1:1000", map[string]string{"name": "Вуз без ключа", "organization_type": "education"}); rec.Code != http.StatusForbidden {
		t.Fatalf("missing provisioning_key: expected 403, got %d body=%s", rec.Code, rec.Body.String())
	}
	// 2. Unknown key -> 403.
	if rec := postSignup("10.0.0.2:1000", map[string]string{"name": "Вуз неверный ключ", "provisioning_key": "flwp_unknown"}); rec.Code != http.StatusForbidden {
		t.Fatalf("unknown provisioning_key: expected 403, got %d body=%s", rec.Code, rec.Body.String())
	}
	// 3. Expired key -> 403.
	if rec := postSignup("10.0.0.3:1000", map[string]string{"name": "Вуз истёкший ключ", "provisioning_key": expiredKey}); rec.Code != http.StatusForbidden {
		t.Fatalf("expired provisioning_key: expected 403, got %d body=%s", rec.Code, rec.Body.String())
	}
	// 4. Revoked key -> 403.
	if rec := postSignup("10.0.0.4:1000", map[string]string{"name": "Вуз отозванный ключ", "provisioning_key": revokedKey}); rec.Code != http.StatusForbidden {
		t.Fatalf("revoked provisioning_key: expected 403, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 5. Valid key -> 201 and workspace inherits organization_type, pilot_stage, daily_ai_limit from key.
	rec := postSignup("10.0.0.5:1000", map[string]string{
		"name":              "Пилотный Университет",
		"organization_type": "bakery", // overridden by key's "education"
		"provisioning_key":  validKey,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("valid provisioning_key: expected 201, got %d body=%s", rec.Code, rec.Body.String())
	}
	var created struct {
		TenantID     string                `json:"tenant_id"`
		Status       string                `json:"status"`
		PilotStage   string                `json:"pilot_stage"`
		DailyAILimit int                   `json:"daily_ai_limit"`
		Organization settings.OrganizationTemplate `json:"organization"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if created.Organization.Type != "education" || created.PilotStage != "shadow" || created.DailyAILimit != 350 || created.Status != "pilot" {
		t.Fatalf("workspace did not inherit provisioning key settings: %+v", created)
	}

	// 6. Reusing the same single-use key MUST fail with 409 Conflict.
	reuse := postSignup("10.0.0.6:1000", map[string]string{
		"name":             "Повторная регистрация",
		"provisioning_key": validKey,
	})
	if reuse.Code != http.StatusConflict {
		t.Fatalf("reused provisioning_key: expected 409, got %d body=%s", reuse.Code, reuse.Body.String())
	}
}

func TestProvisioningKeySingleUseUnderConcurrency(t *testing.T) {
	t.Setenv("FLOWOPS_ALLOW_OPEN_WORKSPACE_SIGNUP", "false")
	store := &fakeWorkspaceStore{}
	raceKey := "flwp_concurrent_single_use_key_999"
	store.addKey(raceKey, fakeProvisioningRecord{
		OrganizationType: "education",
		PilotStage:       "active",
		DailyAILimit:     200,
		ExpiresAt:        time.Now().Add(time.Hour),
	})
	h := NewWorkspaceHandler(nil).WithCreationStore(store)

	const goroutines = 8
	codes := make(chan int, goroutines)
	var wg sync.WaitGroup
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			raw, _ := json.Marshal(map[string]string{
				"name":             "Concurrent Org",
				"provisioning_key": raceKey,
			})
			req := httptest.NewRequest(http.MethodPost, "/api/v1/workspaces", bytes.NewReader(raw))
			req.RemoteAddr = "10.0.1." + string(rune('1'+idx)) + ":2000"
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			h.Create(rec, req)
			codes <- rec.Code
		}(i)
	}
	wg.Wait()
	close(codes)

	createdCount, conflictCount := 0, 0
	for code := range codes {
		switch code {
		case http.StatusCreated:
			createdCount++
		case http.StatusConflict:
			conflictCount++
		default:
			t.Fatalf("unexpected status code in concurrent signup: %d", code)
		}
	}
	if createdCount != 1 || conflictCount != goroutines-1 {
		t.Fatalf("expected exactly 1 created and %d conflicts, got created=%d conflict=%d", goroutines-1, createdCount, conflictCount)
	}
}

func TestOpenWorkspaceSignupDefaultsFailClosed(t *testing.T) {
	t.Setenv("FLOWOPS_ALLOW_OPEN_WORKSPACE_SIGNUP", "")
	if OpenWorkspaceSignupAllowed() {
		t.Fatal("OpenWorkspaceSignupAllowed must default to false (fail-closed) when unset")
	}
	store := &fakeWorkspaceStore{}
	h := NewWorkspaceHandler(nil).WithCreationStore(store)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/workspaces", strings.NewReader(`{"name":"Unset Env Org","organization_type":"education"}`))
	req.RemoteAddr = "10.0.2.9:3000"
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.Create(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("unset FLOWOPS_ALLOW_OPEN_WORKSPACE_SIGNUP without key: expected 403, got %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestOpenWorkspaceSignupAllowedWhenTrue(t *testing.T) {
	t.Setenv("FLOWOPS_ALLOW_OPEN_WORKSPACE_SIGNUP", "true")
	store := &fakeWorkspaceStore{}
	h := NewWorkspaceHandler(nil).WithCreationStore(store)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/workspaces", strings.NewReader(`{"name":"Демо Колледж","organization_type":"education"}`))
	req.RemoteAddr = "10.0.2.1:3000"
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.Create(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("open signup mode: expected 201, got %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestSuspendedWorkspaceOverrideBlocksCheckWorkspaceActive(t *testing.T) {
	cleanup := RegisterWorkspaceStatusOverrideForTest("ws_suspended_test", "suspended")
	defer cleanup()

	if err := CheckWorkspaceActive(context.Background(), nil, "ws_suspended_test"); err != ErrWorkspaceSuspended {
		t.Fatalf("expected ErrWorkspaceSuspended, got %v", err)
	}
	if err := CheckWorkspaceActive(context.Background(), nil, "ws_other_active"); err != nil {
		t.Fatalf("expected active workspace to pass, got %v", err)
	}
}

func TestDemoAccountsExposesOpenWorkspaceSignupFlag(t *testing.T) {
	t.Setenv("FLOWOPS_DEMO_MODE", "false")
	pw := NewPasswordHandler(nil)

	t.Setenv("FLOWOPS_ALLOW_OPEN_WORKSPACE_SIGNUP", "")
	recClosed := httptest.NewRecorder()
	pw.DemoAccounts(recClosed, httptest.NewRequest(http.MethodGet, "/api/v1/demo/accounts", nil))
	if recClosed.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", recClosed.Code)
	}
	var closedPayload struct {
		Enabled             bool `json:"enabled"`
		OpenWorkspaceSignup bool `json:"open_workspace_signup"`
	}
	if err := json.Unmarshal(recClosed.Body.Bytes(), &closedPayload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if closedPayload.Enabled || closedPayload.OpenWorkspaceSignup {
		t.Fatalf("expected enabled=false & open_workspace_signup=false, got %+v", closedPayload)
	}

	t.Setenv("FLOWOPS_ALLOW_OPEN_WORKSPACE_SIGNUP", "true")
	recOpen := httptest.NewRecorder()
	pw.DemoAccounts(recOpen, httptest.NewRequest(http.MethodGet, "/api/v1/demo/accounts", nil))
	var openPayload struct {
		Enabled             bool `json:"enabled"`
		OpenWorkspaceSignup bool `json:"open_workspace_signup"`
	}
	if err := json.Unmarshal(recOpen.Body.Bytes(), &openPayload); err != nil {
		t.Fatalf("decode open response: %v", err)
	}
	if openPayload.Enabled || !openPayload.OpenWorkspaceSignup {
		t.Fatalf("expected enabled=false & open_workspace_signup=true, got %+v", openPayload)
	}
}
