package platformadmin

import (
	"context"
	"sort"
	"strings"
	"sync"
	"time"
)

// MemoryStore is an in-memory implementation of Store used in unit and HTTP
// tests without requiring a live PostgreSQL instance.
type MemoryStore struct {
	mu           sync.Mutex
	adminsByID   map[string]AdminRecord
	adminsByMail map[string]string
	sessions     map[string]Session
	workspaces   map[string]WorkspaceSummary
	keys         map[string]ProvisioningKey
	keyHashes    map[string]string
	audit        []AuditEntry
	nextAuditID  int64
	deliveries   DeliveryQueueHealth
	healthErr    error
}

// NewMemoryStore creates an initialized in-memory Store.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		adminsByID:   map[string]AdminRecord{},
		adminsByMail: map[string]string{},
		sessions:     map[string]Session{},
		workspaces:   map[string]WorkspaceSummary{},
		keys:         map[string]ProvisioningKey{},
		keyHashes:    map[string]string{},
	}
}

// SeedWorkspace adds or replaces a workspace summary for testing.
func (m *MemoryStore) SeedWorkspace(ws WorkspaceSummary) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if ws.CreatedAt.IsZero() {
		ws.CreatedAt = time.Now().UTC()
	}
	m.workspaces[ws.TenantID] = ws
}

// SetHealth allows tests to configure delivery queue stats and optional DB errors.
func (m *MemoryStore) SetHealth(d DeliveryQueueHealth, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.deliveries = d
	m.healthErr = err
}

// MarkKeyUsed simulates key consumption by workspace signup in tests.
func (m *MemoryStore) MarkKeyUsed(keyID, tenantID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if k, ok := m.keys[keyID]; ok {
		now := time.Now().UTC()
		k.UsedAt = &now
		t := tenantID
		k.UsedTenantID = &t
		m.keys[keyID] = k
	}
}

func (m *MemoryStore) CreateAdmin(_ context.Context, rec AdminRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	lower := strings.ToLower(strings.TrimSpace(rec.Email))
	if _, exists := m.adminsByMail[lower]; exists {
		return ErrDuplicateEmail
	}
	rec.Email = lower
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = time.Now().UTC()
	}
	m.adminsByID[rec.ID] = rec
	m.adminsByMail[lower] = rec.ID
	return nil
}

func (m *MemoryStore) GetAdminByEmail(_ context.Context, email string) (AdminRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id, ok := m.adminsByMail[strings.ToLower(strings.TrimSpace(email))]
	if !ok {
		return AdminRecord{}, ErrNotFound
	}
	return m.adminsByID[id], nil
}

func (m *MemoryStore) GetAdminByID(_ context.Context, id string) (AdminRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.adminsByID[id]
	if !ok {
		return AdminRecord{}, ErrNotFound
	}
	return rec, nil
}

func (m *MemoryStore) DisableAdmin(_ context.Context, email string) (Admin, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id, ok := m.adminsByMail[strings.ToLower(strings.TrimSpace(email))]
	if !ok {
		return Admin{}, ErrNotFound
	}
	rec := m.adminsByID[id]
	rec.IsActive = false
	rec.AuthVersion++
	m.adminsByID[id] = rec
	for tok, sess := range m.sessions {
		if sess.AdminID == id {
			delete(m.sessions, tok)
		}
	}
	return rec.Admin, nil
}

func (m *MemoryStore) ResetAdminTOTP(_ context.Context, email, newCiphertext string) (Admin, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id, ok := m.adminsByMail[strings.ToLower(strings.TrimSpace(email))]
	if !ok {
		return Admin{}, ErrNotFound
	}
	rec := m.adminsByID[id]
	rec.TOTPSecretCiphertext = newCiphertext
	rec.TOTPEnabled = true
	rec.AuthVersion++
	m.adminsByID[id] = rec
	for tok, sess := range m.sessions {
		if sess.AdminID == id {
			delete(m.sessions, tok)
		}
	}
	return rec.Admin, nil
}

func (m *MemoryStore) CreateSession(_ context.Context, sess Session) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if sess.CreatedAt.IsZero() {
		sess.CreatedAt = time.Now().UTC()
	}
	m.sessions[sess.TokenHash] = sess
	return nil
}

func (m *MemoryStore) LookupSession(_ context.Context, tokenHash string) (Admin, Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	sess, ok := m.sessions[tokenHash]
	if !ok || !sess.ExpiresAt.After(time.Now()) {
		return Admin{}, Session{}, ErrNotFound
	}
	rec, ok := m.adminsByID[sess.AdminID]
	if !ok || !rec.IsActive || !rec.TOTPEnabled || rec.AuthVersion != sess.AuthVersion {
		return Admin{}, Session{}, ErrNotFound
	}
	return rec.Admin, sess, nil
}

func (m *MemoryStore) DeleteSession(_ context.Context, tokenHash string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.sessions, tokenHash)
	return nil
}

func (m *MemoryStore) ListWorkspaces(_ context.Context) ([]WorkspaceSummary, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]WorkspaceSummary, 0, len(m.workspaces))
	for _, ws := range m.workspaces {
		out = append(out, ws)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].TenantID < out[j].TenantID
		}
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	return out, nil
}

func (m *MemoryStore) UpdateWorkspace(_ context.Context, tenantID string, patch WorkspacePatch) (WorkspaceSummary, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ws, ok := m.workspaces[tenantID]
	if !ok {
		return WorkspaceSummary{}, ErrNotFound
	}
	if patch.Status != nil {
		ws.Status = *patch.Status
	}
	if patch.PilotStage != nil {
		ws.PilotStage = *patch.PilotStage
	}
	if patch.DailyAILimit != nil {
		ws.DailyAILimit = *patch.DailyAILimit
	}
	if patch.MonthlyBudgetRub != nil {
		ws.MonthlyBudgetRub = *patch.MonthlyBudgetRub
	}
	if patch.ClearPilotStartedAt {
		ws.PilotStartedAt = nil
	} else if patch.PilotStartedAt != nil {
		t := patch.PilotStartedAt.UTC()
		ws.PilotStartedAt = &t
	}
	if patch.ClearPilotEndsAt {
		ws.PilotEndsAt = nil
	} else if patch.PilotEndsAt != nil {
		t := patch.PilotEndsAt.UTC()
		ws.PilotEndsAt = &t
	}
	m.workspaces[tenantID] = ws
	return ws, nil
}

func (m *MemoryStore) ListProvisioningKeys(_ context.Context) ([]ProvisioningKey, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]ProvisioningKey, 0, len(m.keys))
	for _, k := range m.keys {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].ID > out[j].ID
		}
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	return out, nil
}

func (m *MemoryStore) CreateProvisioningKey(_ context.Context, in CreateProvisioningKeyInput) (ProvisioningKey, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := ProvisioningKey{
		ID:               in.ID,
		KeyPrefix:        in.KeyPrefix,
		OrgNameHint:      in.OrgNameHint,
		OrganizationType: in.OrganizationType,
		PilotStage:       in.PilotStage,
		DailyAILimit:     in.DailyAILimit,
		MonthlyBudgetRub: in.MonthlyBudgetRub,
		ExpiresAt:        in.ExpiresAt.UTC(),
		CreatedBy:        in.CreatedBy,
		CreatedAt:        time.Now().UTC(),
	}
	m.keys[k.ID] = k
	m.keyHashes[k.ID] = in.KeyHash
	return k, nil
}

func (m *MemoryStore) RevokeProvisioningKey(_ context.Context, id string) (ProvisioningKey, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k, ok := m.keys[id]
	if !ok {
		return ProvisioningKey{}, ErrNotFound
	}
	if k.UsedAt != nil {
		return ProvisioningKey{}, ErrAlreadyUsed
	}
	if k.RevokedAt != nil {
		return ProvisioningKey{}, ErrAlreadyRevoked
	}
	now := time.Now().UTC()
	k.RevokedAt = &now
	m.keys[id] = k
	return k, nil
}

func (m *MemoryStore) RecordAudit(_ context.Context, entry AuditEntry) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nextAuditID++
	entry.ID = m.nextAuditID
	if entry.CreatedAt.IsZero() {
		entry.CreatedAt = time.Now().UTC()
	}
	if entry.Details == nil {
		entry.Details = map[string]any{}
	}
	m.audit = append(m.audit, entry)
	return nil
}

func (m *MemoryStore) ListAudit(_ context.Context, limit int) ([]AuditEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	out := make([]AuditEntry, 0, min(limit, len(m.audit)))
	for i := len(m.audit) - 1; i >= 0 && len(out) < limit; i-- {
		out = append(out, m.audit[i])
	}
	return out, nil
}

func (m *MemoryStore) Health(_ context.Context) (HealthData, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.healthErr != nil {
		return HealthData{DBStatus: "down"}, m.healthErr
	}
	return HealthData{
		DBStatus:    "ok",
		DBLatencyMS: 1,
		Deliveries:  m.deliveries,
	}, nil
}
