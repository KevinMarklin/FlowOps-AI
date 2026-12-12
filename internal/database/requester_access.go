package database

const RequesterAccessSchema = `
ALTER TABLE app_settings ADD COLUMN IF NOT EXISTS requester_access_mode TEXT NOT NULL DEFAULT 'invite_only';
DO $$ BEGIN
 IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid = 'app_settings'::regclass AND conname = 'app_settings_requester_access_mode_check') THEN
  ALTER TABLE app_settings ADD CONSTRAINT app_settings_requester_access_mode_check CHECK (requester_access_mode IN ('invite_only','open_channels','email_domain_otp'));
 END IF;
END $$;

CREATE TABLE IF NOT EXISTS requester_profiles (
 id TEXT PRIMARY KEY,
 tenant_id TEXT NOT NULL REFERENCES workspaces(tenant_id) ON DELETE CASCADE,
 channel TEXT NOT NULL,
 external_user_id TEXT NOT NULL,
 verified_email TEXT NOT NULL DEFAULT '',
 display_label TEXT NOT NULL DEFAULT '',
 created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
 last_seen_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
 UNIQUE(tenant_id, channel, external_user_id)
);
CREATE INDEX IF NOT EXISTS requester_profiles_tenant_email ON requester_profiles(tenant_id, LOWER(verified_email)) WHERE verified_email <> '';

CREATE TABLE IF NOT EXISTS requester_otp_challenges (
 id TEXT PRIMARY KEY,
 tenant_id TEXT NOT NULL REFERENCES workspaces(tenant_id) ON DELETE CASCADE,
 channel TEXT NOT NULL,
 external_user_id TEXT NOT NULL,
 email TEXT NOT NULL,
 code_hash TEXT NOT NULL,
 attempts INTEGER NOT NULL DEFAULT 0,
 max_attempts INTEGER NOT NULL DEFAULT 5,
 expires_at TIMESTAMPTZ NOT NULL,
 consumed_at TIMESTAMPTZ,
 created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS requester_otp_lookup ON requester_otp_challenges(tenant_id, channel, external_user_id, created_at DESC);
CREATE INDEX IF NOT EXISTS requester_otp_expiry ON requester_otp_challenges(expires_at);

CREATE TABLE IF NOT EXISTS public_ticket_tokens (
 token_hash TEXT PRIMARY KEY,
 tenant_id TEXT NOT NULL REFERENCES workspaces(tenant_id) ON DELETE CASCADE,
 ticket_id INTEGER NOT NULL REFERENCES tickets(id) ON DELETE CASCADE,
 requester_profile_id TEXT NOT NULL DEFAULT '',
 expires_at TIMESTAMPTZ NOT NULL,
 created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS public_ticket_tokens_ticket ON public_ticket_tokens(tenant_id, ticket_id);

CREATE TABLE IF NOT EXISTS public_qr_verifications (
 token_hash TEXT PRIMARY KEY,
 tenant_id TEXT NOT NULL REFERENCES workspaces(tenant_id) ON DELETE CASCADE,
 asset_id TEXT NOT NULL,
 requester_profile_id TEXT NOT NULL,
 verified_email TEXT NOT NULL,
 expires_at TIMESTAMPTZ NOT NULL,
 created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS public_qr_verifications_expiry ON public_qr_verifications(expires_at);
`
