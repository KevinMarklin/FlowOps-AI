package platformadmin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"flowops-ai/internal/security"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PGStore implements Store against PostgreSQL.
type PGStore struct {
	db *pgxpool.Pool
}

// NewPGStore returns a PostgreSQL-backed platform admin store.
func NewPGStore(db *pgxpool.Pool) *PGStore {
	return &PGStore{db: db}
}

func (s *PGStore) CreateAdmin(ctx context.Context, rec AdminRecord) error {
	_, err := s.db.Exec(ctx,
		`INSERT INTO platform_admins(id,email,password_hash,totp_secret_ciphertext,totp_enabled,is_active,auth_version)
		 VALUES($1,$2,$3,$4,$5,$6,$7)`,
		rec.ID, strings.ToLower(strings.TrimSpace(rec.Email)), rec.PasswordHash,
		rec.TOTPSecretCiphertext, rec.TOTPEnabled, rec.IsActive, rec.AuthVersion,
	)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return ErrDuplicateEmail
	}
	return err
}

func (s *PGStore) GetAdminByEmail(ctx context.Context, email string) (AdminRecord, error) {
	var rec AdminRecord
	err := s.db.QueryRow(ctx,
		`SELECT id,email,password_hash,totp_secret_ciphertext,totp_enabled,is_active,auth_version,created_at
		 FROM platform_admins WHERE LOWER(email)=LOWER($1)`,
		strings.TrimSpace(email),
	).Scan(&rec.ID, &rec.Email, &rec.PasswordHash, &rec.TOTPSecretCiphertext, &rec.TOTPEnabled, &rec.IsActive, &rec.AuthVersion, &rec.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return AdminRecord{}, ErrNotFound
	}
	return rec, err
}

func (s *PGStore) GetAdminByID(ctx context.Context, id string) (AdminRecord, error) {
	var rec AdminRecord
	err := s.db.QueryRow(ctx,
		`SELECT id,email,password_hash,totp_secret_ciphertext,totp_enabled,is_active,auth_version,created_at
		 FROM platform_admins WHERE id=$1`,
		id,
	).Scan(&rec.ID, &rec.Email, &rec.PasswordHash, &rec.TOTPSecretCiphertext, &rec.TOTPEnabled, &rec.IsActive, &rec.AuthVersion, &rec.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return AdminRecord{}, ErrNotFound
	}
	return rec, err
}

func (s *PGStore) DisableAdmin(ctx context.Context, email string) (Admin, error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return Admin{}, err
	}
	defer tx.Rollback(ctx)

	var a Admin
	err = tx.QueryRow(ctx,
		`UPDATE platform_admins
		 SET is_active=FALSE, auth_version=auth_version+1
		 WHERE LOWER(email)=LOWER($1)
		 RETURNING id,email,totp_enabled,is_active,auth_version,created_at`,
		strings.TrimSpace(email),
	).Scan(&a.ID, &a.Email, &a.TOTPEnabled, &a.IsActive, &a.AuthVersion, &a.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Admin{}, ErrNotFound
	}
	if err != nil {
		return Admin{}, err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM platform_admin_sessions WHERE admin_id=$1`, a.ID); err != nil {
		return Admin{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return Admin{}, err
	}
	return a, nil
}

func (s *PGStore) ResetAdminTOTP(ctx context.Context, email, newCiphertext string) (Admin, error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return Admin{}, err
	}
	defer tx.Rollback(ctx)

	var a Admin
	err = tx.QueryRow(ctx,
		`UPDATE platform_admins
		 SET totp_secret_ciphertext=$2, totp_enabled=TRUE, auth_version=auth_version+1
		 WHERE LOWER(email)=LOWER($1)
		 RETURNING id,email,totp_enabled,is_active,auth_version,created_at`,
		strings.TrimSpace(email), newCiphertext,
	).Scan(&a.ID, &a.Email, &a.TOTPEnabled, &a.IsActive, &a.AuthVersion, &a.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Admin{}, ErrNotFound
	}
	if err != nil {
		return Admin{}, err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM platform_admin_sessions WHERE admin_id=$1`, a.ID); err != nil {
		return Admin{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return Admin{}, err
	}
	return a, nil
}

func (s *PGStore) CreateSession(ctx context.Context, sess Session) error {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `DELETE FROM platform_admin_sessions WHERE expires_at < NOW()`); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx,
		`INSERT INTO platform_admin_sessions(token_hash,csrf_hash,admin_id,auth_version,expires_at,ip,user_agent)
		 VALUES($1,$2,$3,$4,$5,$6,$7)`,
		sess.TokenHash, sess.CSRFHash, sess.AdminID, sess.AuthVersion, sess.ExpiresAt, sess.IP, sess.UserAgent,
	); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *PGStore) LookupSession(ctx context.Context, tokenHash string) (Admin, Session, error) {
	var a Admin
	var sess Session
	err := s.db.QueryRow(ctx,
		`SELECT a.id,a.email,a.totp_enabled,a.is_active,a.auth_version,a.created_at,
		        s.token_hash,s.csrf_hash,s.admin_id,s.auth_version,s.expires_at,s.ip,s.user_agent,s.created_at
		 FROM platform_admin_sessions s
		 JOIN platform_admins a ON a.id = s.admin_id
		 WHERE s.token_hash = $1
		   AND s.expires_at > NOW()
		   AND a.is_active = TRUE
		   AND a.totp_enabled = TRUE
		   AND s.auth_version = a.auth_version`,
		tokenHash,
	).Scan(
		&a.ID, &a.Email, &a.TOTPEnabled, &a.IsActive, &a.AuthVersion, &a.CreatedAt,
		&sess.TokenHash, &sess.CSRFHash, &sess.AdminID, &sess.AuthVersion, &sess.ExpiresAt, &sess.IP, &sess.UserAgent, &sess.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return Admin{}, Session{}, ErrNotFound
	}
	return a, sess, err
}

func (s *PGStore) DeleteSession(ctx context.Context, tokenHash string) error {
	_, err := s.db.Exec(ctx, `DELETE FROM platform_admin_sessions WHERE token_hash=$1`, tokenHash)
	return err
}

const workspaceSummarySelect = `
SELECT
	w.tenant_id,
	w.name,
	w.organization_type,
	w.status,
	w.pilot_stage,
	w.pilot_started_at,
	w.pilot_ends_at,
	COALESCE(
		CASE
			WHEN jsonb_typeof(a.platform_config->'ai'->'daily_limit') = 'number'
			THEN (a.platform_config->'ai'->>'daily_limit')::int
			ELSE 0
		END, 0
	) AS daily_ai_limit,
	w.monthly_budget_rub,
	COALESCE((SELECT COUNT(*) FROM tickets t WHERE t.tenant_id = w.tenant_id), 0) AS tickets_total,
	COALESCE((SELECT COUNT(*) FROM tickets t WHERE t.tenant_id = w.tenant_id AND t.created_at >= NOW() - INTERVAL '30 days'), 0) AS tickets_last_30d,
	COALESCE((SELECT COUNT(*) FROM tickets t WHERE t.tenant_id = w.tenant_id AND t.status NOT IN ('closed','auto_resolved','resolved')), 0) AS tickets_open,
	COALESCE((SELECT COUNT(*) FROM workspace_members m WHERE m.tenant_id = w.tenant_id AND m.is_active = TRUE), 0) AS active_users,
	COALESCE((SELECT calls FROM organization_ai_usage u WHERE u.tenant_id = w.tenant_id AND u.day = (NOW() AT TIME ZONE 'UTC')::date), 0) AS ai_calls_today,
	COALESCE((SELECT SUM(calls) FROM organization_ai_usage u WHERE u.tenant_id = w.tenant_id), 0) AS ai_calls_total,
	COALESCE((SELECT COUNT(*) FROM workspace_channel_connections c WHERE c.tenant_id = w.tenant_id AND c.enabled = TRUE AND c.status = 'connected'), 0) AS channels_connected,
	COALESCE((SELECT COUNT(*) FROM workspace_channel_connections c WHERE c.tenant_id = w.tenant_id AND c.status = 'error'), 0) AS channels_error,
	COALESCE((SELECT c.last_error FROM workspace_channel_connections c WHERE c.tenant_id = w.tenant_id AND c.status = 'error' AND c.last_error <> '' ORDER BY c.updated_at DESC LIMIT 1), '') AS last_channel_error,
	w.created_at
FROM workspaces w
LEFT JOIN app_settings a ON a.tenant_id = w.tenant_id AND a.id = TRUE
`

func scanWorkspaceSummary(row pgx.Row) (WorkspaceSummary, error) {
	var ws WorkspaceSummary
	err := row.Scan(
		&ws.TenantID, &ws.Name, &ws.OrganizationType, &ws.Status, &ws.PilotStage,
		&ws.PilotStartedAt, &ws.PilotEndsAt, &ws.DailyAILimit, &ws.MonthlyBudgetRub,
		&ws.TicketsTotal, &ws.TicketsLast30d, &ws.TicketsOpen, &ws.ActiveUsers, &ws.AICallsToday, &ws.AICallsTotal,
		&ws.ChannelsConnected, &ws.ChannelsError, &ws.LastChannelError,
		&ws.CreatedAt,
	)
	ws.LastChannelError = security.SafeChannelError(ws.LastChannelError)
	return ws, err
}

func (s *PGStore) ListWorkspaces(ctx context.Context) ([]WorkspaceSummary, error) {
	rows, err := s.db.Query(ctx, workspaceSummarySelect+`ORDER BY w.created_at DESC, w.tenant_id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]WorkspaceSummary, 0)
	for rows.Next() {
		ws, err := scanWorkspaceSummary(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, ws)
	}
	return out, rows.Err()
}

func (s *PGStore) UpdateWorkspace(ctx context.Context, tenantID string, patch WorkspacePatch) (WorkspaceSummary, error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return WorkspaceSummary{}, err
	}
	defer tx.Rollback(ctx)

	var status, pilotStage string
	var budget int64
	var startedAt, endsAt *time.Time
	err = tx.QueryRow(ctx,
		`SELECT status,pilot_stage,monthly_budget_rub,pilot_started_at,pilot_ends_at
		 FROM workspaces WHERE tenant_id=$1 FOR UPDATE`,
		tenantID,
	).Scan(&status, &pilotStage, &budget, &startedAt, &endsAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return WorkspaceSummary{}, ErrNotFound
	}
	if err != nil {
		return WorkspaceSummary{}, err
	}

	if patch.Status != nil {
		status = *patch.Status
	}
	if patch.PilotStage != nil {
		pilotStage = *patch.PilotStage
	}
	if patch.MonthlyBudgetRub != nil {
		budget = *patch.MonthlyBudgetRub
	}
	if patch.ClearPilotStartedAt {
		startedAt = nil
	} else if patch.PilotStartedAt != nil {
		v := patch.PilotStartedAt.UTC()
		startedAt = &v
	}
	if patch.ClearPilotEndsAt {
		endsAt = nil
	} else if patch.PilotEndsAt != nil {
		v := patch.PilotEndsAt.UTC()
		endsAt = &v
	}

	if _, err = tx.Exec(ctx,
		`UPDATE workspaces
		 SET status=$2, pilot_stage=$3, monthly_budget_rub=$4, pilot_started_at=$5, pilot_ends_at=$6
		 WHERE tenant_id=$1`,
		tenantID, status, pilotStage, budget, startedAt, endsAt,
	); err != nil {
		return WorkspaceSummary{}, err
	}

	if patch.DailyAILimit != nil {
		limitJSON := fmt.Sprintf(`{"ai":{"daily_limit":%d}}`, *patch.DailyAILimit)
		if _, err = tx.Exec(ctx,
			`INSERT INTO app_settings(tenant_id,id,platform_config)
			 VALUES($1,TRUE,$2::jsonb)
			 ON CONFLICT(tenant_id,id) DO UPDATE
			 SET platform_config = jsonb_set(
				CASE WHEN jsonb_typeof(app_settings.platform_config) = 'object' THEN app_settings.platform_config ELSE '{}'::jsonb END,
				'{ai}',
				(CASE WHEN jsonb_typeof(app_settings.platform_config->'ai') = 'object' THEN app_settings.platform_config->'ai' ELSE '{}'::jsonb END) || jsonb_build_object('daily_limit', $3::int),
				TRUE
			 )`,
			tenantID, limitJSON, *patch.DailyAILimit,
		); err != nil {
			return WorkspaceSummary{}, err
		}
	}

	if patch.Status != nil && *patch.Status == "suspended" {
		if _, err = tx.Exec(ctx,
			`DELETE FROM auth_sessions WHERE member_id IN (SELECT id FROM workspace_members WHERE tenant_id=$1)`,
			tenantID,
		); err != nil {
			return WorkspaceSummary{}, err
		}
	}

	ws, err := scanWorkspaceSummary(tx.QueryRow(ctx, workspaceSummarySelect+`WHERE w.tenant_id=$1`, tenantID))
	if err != nil {
		return WorkspaceSummary{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return WorkspaceSummary{}, err
	}
	return ws, nil
}

func (s *PGStore) ListProvisioningKeys(ctx context.Context) ([]ProvisioningKey, error) {
	rows, err := s.db.Query(ctx,
		`SELECT id,key_prefix,org_name_hint,organization_type,pilot_stage,daily_ai_limit,
		        monthly_budget_rub,expires_at,used_at,used_tenant_id,revoked_at,created_by,created_at
		 FROM workspace_provisioning_keys
		 ORDER BY created_at DESC, id DESC`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ProvisioningKey, 0)
	for rows.Next() {
		var k ProvisioningKey
		if err := rows.Scan(
			&k.ID, &k.KeyPrefix, &k.OrgNameHint, &k.OrganizationType, &k.PilotStage,
			&k.DailyAILimit, &k.MonthlyBudgetRub, &k.ExpiresAt, &k.UsedAt,
			&k.UsedTenantID, &k.RevokedAt, &k.CreatedBy, &k.CreatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

func (s *PGStore) CreateProvisioningKey(ctx context.Context, in CreateProvisioningKeyInput) (ProvisioningKey, error) {
	var k ProvisioningKey
	err := s.db.QueryRow(ctx,
		`INSERT INTO workspace_provisioning_keys(
			id,key_prefix,key_hash,org_name_hint,organization_type,pilot_stage,
			daily_ai_limit,monthly_budget_rub,expires_at,created_by
		) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
		RETURNING id,key_prefix,org_name_hint,organization_type,pilot_stage,daily_ai_limit,
		          monthly_budget_rub,expires_at,used_at,used_tenant_id,revoked_at,created_by,created_at`,
		in.ID, in.KeyPrefix, in.KeyHash, in.OrgNameHint, in.OrganizationType, in.PilotStage,
		in.DailyAILimit, in.MonthlyBudgetRub, in.ExpiresAt, in.CreatedBy,
	).Scan(
		&k.ID, &k.KeyPrefix, &k.OrgNameHint, &k.OrganizationType, &k.PilotStage,
		&k.DailyAILimit, &k.MonthlyBudgetRub, &k.ExpiresAt, &k.UsedAt,
		&k.UsedTenantID, &k.RevokedAt, &k.CreatedBy, &k.CreatedAt,
	)
	return k, err
}

func (s *PGStore) RevokeProvisioningKey(ctx context.Context, id string) (ProvisioningKey, error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return ProvisioningKey{}, err
	}
	defer tx.Rollback(ctx)

	var k ProvisioningKey
	err = tx.QueryRow(ctx,
		`SELECT id,key_prefix,org_name_hint,organization_type,pilot_stage,daily_ai_limit,
		        monthly_budget_rub,expires_at,used_at,used_tenant_id,revoked_at,created_by,created_at
		 FROM workspace_provisioning_keys WHERE id=$1 FOR UPDATE`,
		id,
	).Scan(
		&k.ID, &k.KeyPrefix, &k.OrgNameHint, &k.OrganizationType, &k.PilotStage,
		&k.DailyAILimit, &k.MonthlyBudgetRub, &k.ExpiresAt, &k.UsedAt,
		&k.UsedTenantID, &k.RevokedAt, &k.CreatedBy, &k.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return ProvisioningKey{}, ErrNotFound
	}
	if err != nil {
		return ProvisioningKey{}, err
	}
	if k.UsedAt != nil {
		return ProvisioningKey{}, ErrAlreadyUsed
	}
	if k.RevokedAt != nil {
		return ProvisioningKey{}, ErrAlreadyRevoked
	}
	var revokedAt time.Time
	if err = tx.QueryRow(ctx,
		`UPDATE workspace_provisioning_keys SET revoked_at=NOW() WHERE id=$1 RETURNING revoked_at`,
		id,
	).Scan(&revokedAt); err != nil {
		return ProvisioningKey{}, err
	}
	k.RevokedAt = &revokedAt
	if err = tx.Commit(ctx); err != nil {
		return ProvisioningKey{}, err
	}
	return k, nil
}

func (s *PGStore) RecordAudit(ctx context.Context, entry AuditEntry) error {
	details := entry.Details
	if details == nil {
		details = map[string]any{}
	}
	raw, err := json.Marshal(details)
	if err != nil {
		raw = []byte("{}")
	}
	_, err = s.db.Exec(ctx,
		`INSERT INTO platform_audit_logs(event_type,admin_id,admin_email,target_type,target_id,ip,details)
		 VALUES($1,$2,$3,$4,$5,$6,$7::jsonb)`,
		entry.EventType, entry.AdminID, entry.AdminEmail, entry.TargetType, entry.TargetID, entry.IP, string(raw),
	)
	return err
}

func (s *PGStore) ListAudit(ctx context.Context, limit int) ([]AuditEntry, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.db.Query(ctx,
		`SELECT id,created_at,event_type,admin_id,admin_email,target_type,target_id,ip,details
		 FROM platform_audit_logs
		 ORDER BY created_at DESC, id DESC
		 LIMIT $1`,
		limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]AuditEntry, 0, limit)
	for rows.Next() {
		var e AuditEntry
		var raw []byte
		if err := rows.Scan(&e.ID, &e.CreatedAt, &e.EventType, &e.AdminID, &e.AdminEmail, &e.TargetType, &e.TargetID, &e.IP, &raw); err != nil {
			return nil, err
		}
		e.Details = map[string]any{}
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &e.Details)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *PGStore) Health(ctx context.Context) (HealthData, error) {
	started := time.Now()
	if err := s.db.Ping(ctx); err != nil {
		return HealthData{
			DBStatus:    "down",
			DBLatencyMS: time.Since(started).Milliseconds(),
		}, err
	}
	latency := time.Since(started).Milliseconds()
	data := HealthData{
		DBStatus:    "ok",
		DBLatencyMS: latency,
	}
	err := s.db.QueryRow(ctx,
		`SELECT
			COALESCE(COUNT(*) FILTER (WHERE state = 'pending'), 0),
			COALESCE(COUNT(*) FILTER (WHERE state = 'processing'), 0),
			COALESCE(COUNT(*) FILTER (WHERE state = 'failed'), 0),
			COALESCE(COUNT(*) FILTER (WHERE state = 'sent' AND created_at >= NOW() - INTERVAL '24 hours'), 0),
			MIN(created_at) FILTER (WHERE state = 'pending')
		 FROM ticket_deliveries`,
	).Scan(
		&data.Deliveries.Pending,
		&data.Deliveries.Processing,
		&data.Deliveries.Failed,
		&data.Deliveries.SentLast24h,
		&data.Deliveries.OldestPendingAt,
	)
	if err != nil {
		return data, err
	}
	data.Channels.RecentErrors = []ChannelErrorSummary{}
	if chErr := s.db.QueryRow(ctx,
		`SELECT
			COALESCE(COUNT(*) FILTER (WHERE status <> 'unconfigured'), 0),
			COALESCE(COUNT(*) FILTER (WHERE enabled = TRUE AND status = 'connected'), 0),
			COALESCE(COUNT(*) FILTER (WHERE status = 'error'), 0),
			COALESCE(COUNT(*) FILTER (WHERE status = 'paused'), 0)
		 FROM workspace_channel_connections`,
	).Scan(
		&data.Channels.TotalConfigured,
		&data.Channels.Connected,
		&data.Channels.Errors,
		&data.Channels.Paused,
	); chErr == nil {
		if rows, rErr := s.db.Query(ctx,
			`SELECT tenant_id, channel_type, last_error, last_checked_at
			 FROM workspace_channel_connections
			 WHERE status = 'error' AND last_error <> ''
			 ORDER BY updated_at DESC
			 LIMIT 10`,
		); rErr == nil {
			defer rows.Close()
			for rows.Next() {
				var item ChannelErrorSummary
				if rows.Scan(&item.TenantID, &item.ChannelType, &item.LastError, &item.LastCheckedAt) == nil {
					item.LastError = security.SafeChannelError(item.LastError)
					data.Channels.RecentErrors = append(data.Channels.RecentErrors, item)
				}
			}
		}
	}
	return data, nil
}
