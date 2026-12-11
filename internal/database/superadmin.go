package database

const SuperAdminSchema = `
CREATE TABLE IF NOT EXISTS platform_admins (
    id TEXT PRIMARY KEY,
    email TEXT NOT NULL UNIQUE,
    password_hash TEXT NOT NULL,
    totp_secret_ciphertext TEXT NOT NULL DEFAULT '',
    totp_enabled BOOLEAN NOT NULL DEFAULT FALSE,
    is_active BOOLEAN NOT NULL DEFAULT TRUE,
    auth_version BIGINT NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE UNIQUE INDEX IF NOT EXISTS platform_admins_email_lower ON platform_admins(LOWER(email));

CREATE TABLE IF NOT EXISTS platform_admin_sessions (
    token_hash TEXT PRIMARY KEY,
    csrf_hash TEXT NOT NULL,
    admin_id TEXT NOT NULL REFERENCES platform_admins(id) ON DELETE CASCADE,
    auth_version BIGINT NOT NULL DEFAULT 0,
    expires_at TIMESTAMPTZ NOT NULL,
    ip TEXT NOT NULL DEFAULT '',
    user_agent TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS platform_admin_sessions_admin ON platform_admin_sessions(admin_id);
CREATE INDEX IF NOT EXISTS platform_admin_sessions_expiry ON platform_admin_sessions(expires_at);

ALTER TABLE workspaces ADD COLUMN IF NOT EXISTS status TEXT NOT NULL DEFAULT 'active';
ALTER TABLE workspaces ADD COLUMN IF NOT EXISTS pilot_stage TEXT NOT NULL DEFAULT 'active';
ALTER TABLE workspaces ADD COLUMN IF NOT EXISTS pilot_started_at TIMESTAMPTZ;
ALTER TABLE workspaces ADD COLUMN IF NOT EXISTS pilot_ends_at TIMESTAMPTZ;
ALTER TABLE workspaces ADD COLUMN IF NOT EXISTS monthly_budget_rub BIGINT NOT NULL DEFAULT 0;
DO $$ BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid = 'workspaces'::regclass AND conname = 'workspaces_status_check') THEN
        ALTER TABLE workspaces ADD CONSTRAINT workspaces_status_check CHECK (status IN ('active','pilot','suspended'));
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid = 'workspaces'::regclass AND conname = 'workspaces_pilot_stage_check') THEN
        ALTER TABLE workspaces ADD CONSTRAINT workspaces_pilot_stage_check CHECK (pilot_stage IN ('audit','shadow','active','paused'));
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid = 'workspaces'::regclass AND conname = 'workspaces_monthly_budget_rub_check') THEN
        ALTER TABLE workspaces ADD CONSTRAINT workspaces_monthly_budget_rub_check CHECK (monthly_budget_rub >= 0);
    END IF;
END $$;

CREATE TABLE IF NOT EXISTS workspace_provisioning_keys (
    id TEXT PRIMARY KEY,
    key_prefix TEXT NOT NULL,
    key_hash TEXT NOT NULL UNIQUE,
    org_name_hint TEXT NOT NULL DEFAULT '',
    organization_type TEXT NOT NULL DEFAULT 'education',
    pilot_stage TEXT NOT NULL DEFAULT 'active' CHECK (pilot_stage IN ('audit','shadow','active','paused')),
    daily_ai_limit INTEGER NOT NULL DEFAULT 200 CHECK (daily_ai_limit >= 0 AND daily_ai_limit <= 100000),
    monthly_budget_rub BIGINT NOT NULL DEFAULT 0 CHECK (monthly_budget_rub >= 0),
    expires_at TIMESTAMPTZ NOT NULL,
    used_at TIMESTAMPTZ,
    used_tenant_id TEXT REFERENCES workspaces(tenant_id) ON DELETE SET NULL,
    revoked_at TIMESTAMPTZ,
    created_by TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
ALTER TABLE workspace_provisioning_keys ADD COLUMN IF NOT EXISTS revoked_at TIMESTAMPTZ;
CREATE INDEX IF NOT EXISTS workspace_provisioning_keys_created ON workspace_provisioning_keys(created_at DESC);

CREATE TABLE IF NOT EXISTS platform_audit_logs (
    id BIGSERIAL PRIMARY KEY,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    event_type TEXT NOT NULL,
    admin_id TEXT NOT NULL DEFAULT '',
    admin_email TEXT NOT NULL DEFAULT '',
    target_type TEXT NOT NULL DEFAULT '',
    target_id TEXT NOT NULL DEFAULT '',
    ip TEXT NOT NULL DEFAULT '',
    details JSONB NOT NULL DEFAULT '{}'::jsonb
);
CREATE INDEX IF NOT EXISTS platform_audit_logs_created ON platform_audit_logs(created_at DESC, id DESC);
`
