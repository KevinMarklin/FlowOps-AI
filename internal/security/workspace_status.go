package security

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"flowops-ai/internal/settings"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrWorkspaceSuspended      = errors.New("Доступ к организации временно приостановлен. Обратитесь к администратору платформы.")
	ErrProvisioningKeyRequired = errors.New("Открытая регистрация организаций отключена. Укажите действительный мастер-ключ активации.")
	ErrProvisioningKeyInvalid  = errors.New("Мастер-ключ активации недействителен, отозван или истёк.")
	ErrProvisioningKeyExpired  = errors.New("Срок действия мастер-ключа активации истёк.")
	ErrProvisioningKeyRevoked  = errors.New("Мастер-ключ активации отозван.")
	ErrProvisioningKeyUsed     = errors.New("Мастер-ключ активации уже использован.")
)

var (
	workspaceStatusOverrideMu sync.RWMutex
	workspaceStatusOverrides  = map[string]string{}
)

// RegisterWorkspaceStatusOverrideForTest registers a temporary status override
// (e.g. "suspended") for DB-less unit tests and returns a cleanup function.
func RegisterWorkspaceStatusOverrideForTest(tenantID, status string) func() {
	workspaceStatusOverrideMu.Lock()
	workspaceStatusOverrides[tenantID] = status
	workspaceStatusOverrideMu.Unlock()
	return func() {
		workspaceStatusOverrideMu.Lock()
		delete(workspaceStatusOverrides, tenantID)
		workspaceStatusOverrideMu.Unlock()
	}
}

// OpenWorkspaceSignupAllowed reports whether public workspace self-registration
// without a provisioning key is permitted. Fails closed (false) when
// FLOWOPS_ALLOW_OPEN_WORKSPACE_SIGNUP is unset or invalid so production
// deployments never expose open signup accidentally. Demo configs
// (docker-compose.demo.yml) and open-signup tests explicitly set true.
func OpenWorkspaceSignupAllowed() bool {
	raw := strings.TrimSpace(os.Getenv("FLOWOPS_ALLOW_OPEN_WORKSPACE_SIGNUP"))
	if raw == "" {
		return false
	}
	parsed, err := strconv.ParseBool(raw)
	if err != nil {
		return false
	}
	return parsed
}

// CheckWorkspaceActive returns ErrWorkspaceSuspended if the workspace exists and
// has status='suspended'. Missing rows (pgx.ErrNoRows) and nil db without test
// overrides are treated as active to preserve legacy 'default' fixtures.
func CheckWorkspaceActive(ctx context.Context, db *pgxpool.Pool, tenantID string) error {
	tenantID = strings.TrimSpace(tenantID)
	if tenantID == "" {
		tenantID = "default"
	}
	workspaceStatusOverrideMu.RLock()
	if override, ok := workspaceStatusOverrides[tenantID]; ok {
		workspaceStatusOverrideMu.RUnlock()
		if override == "suspended" {
			return ErrWorkspaceSuspended
		}
		return nil
	}
	workspaceStatusOverrideMu.RUnlock()

	if db == nil {
		return nil
	}
	var status string
	err := db.QueryRow(ctx, `SELECT status FROM workspaces WHERE tenant_id=$1`, tenantID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if status == "suspended" {
		return ErrWorkspaceSuspended
	}
	return nil
}

func writeSuspendedError(w http.ResponseWriter, message string) {
	if strings.TrimSpace(message) == "" {
		message = ErrWorkspaceSuspended.Error()
	}
	w.Header().Set("Cache-Control", "no-store")
	roleJSON(w, http.StatusForbidden, map[string]string{
		"code":  "workspace_suspended",
		"error": message,
	})
}

// WorkspaceCreateRequest holds inputs for atomic workspace creation.
type WorkspaceCreateRequest struct {
	TenantID         string
	Name             string
	OrganizationType string
	TokenPrefix      string
	TokenHash        string
	ProvisioningKey  string
	ClientIP         string
}

// WorkspaceCreateResult holds the resolved metadata of a newly created workspace.
type WorkspaceCreateResult struct {
	TenantID         string
	Name             string
	Status           string
	PilotStage       string
	DailyAILimit     int
	MonthlyBudgetRub int64
	Organization     settings.OrganizationTemplate
}

// WorkspaceCreationStore abstracts transactional workspace creation + atomic
// provisioning key consumption so both PostgreSQL and DB-less tests share the
// exact same handler logic.
type WorkspaceCreationStore interface {
	CreateWorkspace(ctx context.Context, req WorkspaceCreateRequest) (WorkspaceCreateResult, error)
}

type pgWorkspaceCreationStore struct {
	db *pgxpool.Pool
}

func (s pgWorkspaceCreationStore) CreateWorkspace(ctx context.Context, req WorkspaceCreateRequest) (WorkspaceCreateResult, error) {
	if s.db == nil {
		return WorkspaceCreateResult{}, errors.New("database unavailable")
	}
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return WorkspaceCreateResult{}, err
	}
	defer tx.Rollback(ctx)

	orgType := req.OrganizationType
	wsStatus := "active"
	pilotStage := "active"
	var pilotStartedAt *time.Time
	dailyAILimit := 200
	var monthlyBudgetRub int64
	var keyID, keyPrefix string

	if req.ProvisioningKey != "" {
		var (
			usedAt    *time.Time
			revokedAt *time.Time
			isExpired bool
		)
		err = tx.QueryRow(ctx, `
			SELECT id, key_prefix, organization_type, pilot_stage, daily_ai_limit, monthly_budget_rub,
			       used_at, revoked_at, (expires_at <= NOW())
			FROM workspace_provisioning_keys
			WHERE key_hash = $1
			FOR UPDATE
		`, digest(req.ProvisioningKey)).Scan(
			&keyID, &keyPrefix, &orgType, &pilotStage, &dailyAILimit, &monthlyBudgetRub,
			&usedAt, &revokedAt, &isExpired,
		)
		if errors.Is(err, pgx.ErrNoRows) {
			return WorkspaceCreateResult{}, ErrProvisioningKeyInvalid
		}
		if err != nil {
			return WorkspaceCreateResult{}, err
		}
		if revokedAt != nil {
			return WorkspaceCreateResult{}, ErrProvisioningKeyRevoked
		}
		if usedAt != nil {
			return WorkspaceCreateResult{}, ErrProvisioningKeyUsed
		}
		if isExpired {
			return WorkspaceCreateResult{}, ErrProvisioningKeyExpired
		}
		now := time.Now().UTC()
		wsStatus = "pilot"
		pilotStartedAt = &now
	}

	organization, valid := settings.Organization(orgType)
	if !valid {
		return WorkspaceCreateResult{}, errInvalidOrganizationType
	}
	snapshot, err := json.Marshal(organization)
	if err != nil {
		return WorkspaceCreateResult{}, err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO workspaces(tenant_id, name, token_prefix, token_hash, organization_type, template_snapshot, status, pilot_stage, pilot_started_at, monthly_budget_rub)
		VALUES($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
	`, req.TenantID, req.Name, req.TokenPrefix, req.TokenHash, organization.Type, snapshot, wsStatus, pilotStage, pilotStartedAt, monthlyBudgetRub)
	if err != nil {
		return WorkspaceCreateResult{}, err
	}

	builderRaw, err := json.Marshal(organization.Builder)
	if err != nil {
		return WorkspaceCreateResult{}, err
	}
	platformCfg := settings.DefaultPlatformConfig()
	platformCfg.Name = req.Name
	platformCfg.AI.DailyLimit = dailyAILimit
	platformRaw, err := json.Marshal(platformCfg)
	if err != nil {
		return WorkspaceCreateResult{}, err
	}
	if _, err = tx.Exec(ctx, `
		INSERT INTO app_settings(tenant_id, id, builder_config, widget_greeting, platform_config)
		VALUES($1, TRUE, $2, $3, $4)
	`, req.TenantID, builderRaw, organization.Builder.StartTemplate, platformRaw); err != nil {
		return WorkspaceCreateResult{}, err
	}

	if keyID != "" {
		tag, err := tx.Exec(ctx, `
			UPDATE workspace_provisioning_keys
			SET used_at = NOW(), used_tenant_id = $2
			WHERE id = $1 AND used_at IS NULL AND revoked_at IS NULL AND expires_at > NOW()
		`, keyID, req.TenantID)
		if err != nil {
			return WorkspaceCreateResult{}, err
		}
		if tag.RowsAffected() != 1 {
			return WorkspaceCreateResult{}, ErrProvisioningKeyUsed
		}
		auditDetails, _ := json.Marshal(map[string]any{
			"provisioning_key_id": keyID,
			"key_prefix":          keyPrefix,
			"organization_type":   organization.Type,
			"pilot_stage":         pilotStage,
			"daily_ai_limit":      dailyAILimit,
			"monthly_budget_rub":  monthlyBudgetRub,
		})
		if _, err = tx.Exec(ctx, `
			INSERT INTO platform_audit_logs(event_type, admin_id, admin_email, target_type, target_id, ip, details)
			VALUES('PROVISIONING_KEY_USED', '', '', 'workspace', $1, $2, $3::jsonb)
		`, req.TenantID, req.ClientIP, string(auditDetails)); err != nil {
			return WorkspaceCreateResult{}, err
		}
	}

	if err = os.MkdirAll("knowledge_base", 0700); err != nil {
		return WorkspaceCreateResult{}, err
	}
	directory := filepath.Join("knowledge_base", req.TenantID)
	if err = organization.Seed(directory); err != nil {
		return WorkspaceCreateResult{}, err
	}
	committed := false
	defer func() {
		if !committed {
			_ = os.RemoveAll(directory)
		}
	}()
	if err = tx.Commit(ctx); err != nil {
		return WorkspaceCreateResult{}, err
	}
	committed = true

	return WorkspaceCreateResult{
		TenantID:         req.TenantID,
		Name:             req.Name,
		Status:           wsStatus,
		PilotStage:       pilotStage,
		DailyAILimit:     dailyAILimit,
		MonthlyBudgetRub: monthlyBudgetRub,
		Organization:     organization,
	}, nil
}

var errInvalidOrganizationType = errors.New("Выберите допустимый тип организации")
