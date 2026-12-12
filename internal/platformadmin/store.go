package platformadmin

import (
	"context"
	"errors"
	"time"
)

var (
	ErrNotFound       = errors.New("not found")
	ErrDuplicateEmail = errors.New("platform admin email already exists")
	ErrAlreadyUsed    = errors.New("provisioning key has already been used")
	ErrAlreadyRevoked = errors.New("provisioning key has already been revoked")
)

// Admin represents a platform-level SuperAdmin account (stored separately from
// tenant workspace_members).
type Admin struct {
	ID          string    `json:"id"`
	Email       string    `json:"email"`
	TOTPEnabled bool      `json:"totp_enabled"`
	IsActive    bool      `json:"is_active"`
	AuthVersion int64     `json:"auth_version"`
	CreatedAt   time.Time `json:"created_at"`
}

// AdminRecord includes sensitive credential fields used internally for
// authentication and CLI management. Never serialize directly to HTTP responses.
type AdminRecord struct {
	Admin
	PasswordHash         string
	TOTPSecretCiphertext string
}

// Session represents an authenticated SuperAdmin cookie session.
type Session struct {
	TokenHash   string
	CSRFHash    string
	AdminID     string
	AuthVersion int64
	ExpiresAt   time.Time
	IP          string
	UserAgent   string
	CreatedAt   time.Time
}

// WorkspaceSummary exposes aggregate-only operational metrics for a tenant
// workspace without any ticket texts, chat messages, or PII.
type WorkspaceSummary struct {
	TenantID         string     `json:"tenant_id"`
	Name             string     `json:"name"`
	OrganizationType string     `json:"organization_type"`
	Status           string     `json:"status"`
	PilotStage       string     `json:"pilot_stage"`
	PilotStartedAt   *time.Time `json:"pilot_started_at"`
	PilotEndsAt      *time.Time `json:"pilot_ends_at"`
	DailyAILimit     int        `json:"daily_ai_limit"`
	MonthlyBudgetRub int64      `json:"monthly_budget_rub"`
	TicketsTotal     int64      `json:"tickets_total"`
	TicketsLast30d   int64      `json:"tickets_last_30d"`
	TicketsOpen      int64      `json:"tickets_open"`
	ActiveUsers      int64      `json:"active_users"`
	AICallsToday      int64      `json:"ai_calls_today"`
	AICallsTotal      int64      `json:"ai_calls_total"`
	ChannelsConnected int64      `json:"channels_connected"`
	ChannelsError     int64      `json:"channels_error"`
	LastChannelError  string     `json:"last_channel_error,omitempty"`
	CreatedAt         time.Time  `json:"created_at"`
}

// WorkspacePatch carries validated updates for PATCH /platform-admin/api/workspaces/{tenant_id}.
type WorkspacePatch struct {
	Status              *string
	PilotStage          *string
	DailyAILimit        *int
	MonthlyBudgetRub    *int64
	PilotStartedAt      *time.Time
	ClearPilotStartedAt bool
	PilotEndsAt         *time.Time
	ClearPilotEndsAt    bool
}

// ProvisioningKey is a single-use activation key for controlled organization signup.
// KeyHash is never exposed via JSON.
type ProvisioningKey struct {
	ID               string     `json:"id"`
	KeyPrefix        string     `json:"key_prefix"`
	OrgNameHint      string     `json:"org_name_hint"`
	OrganizationType string     `json:"organization_type"`
	PilotStage       string     `json:"pilot_stage"`
	DailyAILimit     int        `json:"daily_ai_limit"`
	MonthlyBudgetRub int64      `json:"monthly_budget_rub"`
	ExpiresAt        time.Time  `json:"expires_at"`
	UsedAt           *time.Time `json:"used_at"`
	UsedTenantID     *string    `json:"used_tenant_id"`
	RevokedAt        *time.Time `json:"revoked_at"`
	CreatedBy        string     `json:"created_by"`
	CreatedAt        time.Time  `json:"created_at"`
}

// CreateProvisioningKeyInput holds fields required to store a new provisioning key.
type CreateProvisioningKeyInput struct {
	ID               string
	KeyPrefix        string
	KeyHash          string
	OrgNameHint      string
	OrganizationType string
	PilotStage       string
	DailyAILimit     int
	MonthlyBudgetRub int64
	ExpiresAt        time.Time
	CreatedBy        string
}

// AuditEntry represents a row in platform_audit_logs.
type AuditEntry struct {
	ID         int64          `json:"id"`
	CreatedAt  time.Time      `json:"created_at"`
	EventType  string         `json:"event_type"`
	AdminID    string         `json:"admin_id"`
	AdminEmail string         `json:"admin_email"`
	TargetType string         `json:"target_type"`
	TargetID   string         `json:"target_id"`
	IP         string         `json:"ip"`
	Details    map[string]any `json:"details"`
}

// DeliveryQueueHealth aggregates ticket_deliveries queue states without message bodies.
type DeliveryQueueHealth struct {
	Pending         int64      `json:"pending"`
	Processing      int64      `json:"processing"`
	Failed          int64      `json:"failed"`
	SentLast24h     int64      `json:"sent_last_24h"`
	OldestPendingAt *time.Time `json:"oldest_pending_at,omitempty"`
}

// ChannelErrorSummary exposes a redacted channel error without secrets or PII.
type ChannelErrorSummary struct {
	TenantID      string     `json:"tenant_id"`
	ChannelType   string     `json:"channel_type"`
	LastError     string     `json:"last_error"`
	LastCheckedAt *time.Time `json:"last_checked_at,omitempty"`
}

// ChannelHealthSummary aggregates per-tenant channel states for SuperAdmin monitoring.
type ChannelHealthSummary struct {
	TotalConfigured int64                 `json:"total_configured"`
	Connected       int64                 `json:"connected"`
	Errors          int64                 `json:"errors"`
	Paused          int64                 `json:"paused"`
	RecentErrors    []ChannelErrorSummary `json:"recent_errors"`
}

// HealthData reports DB health, delivery queue metrics, and channel connectivity.
type HealthData struct {
	DBStatus    string               `json:"db_status"`
	DBLatencyMS int64                `json:"db_latency_ms"`
	Deliveries  DeliveryQueueHealth  `json:"deliveries"`
	Channels    ChannelHealthSummary `json:"channels"`
}

// Store abstracts persistence for the Platform SuperAdmin contour.
type Store interface {
	CreateAdmin(ctx context.Context, rec AdminRecord) error
	GetAdminByEmail(ctx context.Context, email string) (AdminRecord, error)
	GetAdminByID(ctx context.Context, id string) (AdminRecord, error)
	DisableAdmin(ctx context.Context, email string) (Admin, error)
	ResetAdminTOTP(ctx context.Context, email, newCiphertext string) (Admin, error)

	CreateSession(ctx context.Context, sess Session) error
	LookupSession(ctx context.Context, tokenHash string) (Admin, Session, error)
	DeleteSession(ctx context.Context, tokenHash string) error

	ListWorkspaces(ctx context.Context) ([]WorkspaceSummary, error)
	UpdateWorkspace(ctx context.Context, tenantID string, patch WorkspacePatch) (WorkspaceSummary, error)

	ListProvisioningKeys(ctx context.Context) ([]ProvisioningKey, error)
	CreateProvisioningKey(ctx context.Context, in CreateProvisioningKeyInput) (ProvisioningKey, error)
	RevokeProvisioningKey(ctx context.Context, id string) (ProvisioningKey, error)

	RecordAudit(ctx context.Context, entry AuditEntry) error
	ListAudit(ctx context.Context, limit int) ([]AuditEntry, error)

	Health(ctx context.Context) (HealthData, error)
}
