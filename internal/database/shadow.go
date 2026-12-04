package database

const ShadowSchema = `
CREATE TABLE IF NOT EXISTS ai_shadow_settings (
 tenant_id TEXT PRIMARY KEY,
 config JSONB NOT NULL,
 revision BIGINT NOT NULL DEFAULT 1,
 capture_since TIMESTAMPTZ,
 last_ticket_id INTEGER NOT NULL DEFAULT 0,
 updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE TABLE IF NOT EXISTS ai_shadow_items (
 id BIGSERIAL PRIMARY KEY,
 tenant_id TEXT NOT NULL,
 source TEXT NOT NULL,
 source_key TEXT NOT NULL,
 cohort TEXT NOT NULL CHECK(cohort IN ('imported','captured')),
 ticket_id INTEGER,
 raw_text TEXT NOT NULL,
 state TEXT NOT NULL CHECK(state IN ('queued','running','completed','failed','cancelled')),
 prediction JSONB,
 review JSONB,
 reviewer TEXT NOT NULL DEFAULT '',
 review_revision BIGINT NOT NULL DEFAULT 0,
 config_snapshot JSONB,
 config_revision BIGINT,
 attempts INTEGER NOT NULL DEFAULT 0,
 error TEXT NOT NULL DEFAULT '',
 created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
 started_at TIMESTAMPTZ,
 finished_at TIMESTAMPTZ,
 expires_at TIMESTAMPTZ,
 UNIQUE(tenant_id,source,source_key)
);
CREATE INDEX IF NOT EXISTS ai_shadow_queue ON ai_shadow_items(created_at) WHERE state='queued';
CREATE INDEX IF NOT EXISTS ai_shadow_history ON ai_shadow_items(tenant_id,created_at DESC);
CREATE TABLE IF NOT EXISTS ai_shadow_daily (
 tenant_id TEXT NOT NULL,
 day DATE NOT NULL,
 analyses INTEGER NOT NULL DEFAULT 0,
 PRIMARY KEY(tenant_id,day)
);
`
