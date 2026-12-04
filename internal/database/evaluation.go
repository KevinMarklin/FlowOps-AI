package database

const EvaluationSchema = `
CREATE TABLE IF NOT EXISTS ai_evaluation_runs (
 id TEXT PRIMARY KEY,
 tenant_id TEXT NOT NULL,
 actor TEXT NOT NULL,
 state TEXT NOT NULL CHECK(state IN ('queued','running','completed','failed','cancelled')),
 request JSONB NOT NULL,
 report JSONB NOT NULL DEFAULT '{}'::jsonb,
 baseline_id TEXT NOT NULL DEFAULT '',
 cancel_requested BOOLEAN NOT NULL DEFAULT FALSE,
 error TEXT NOT NULL DEFAULT '',
 created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
 started_at TIMESTAMPTZ,
 finished_at TIMESTAMPTZ,
 expires_at TIMESTAMPTZ
);
CREATE UNIQUE INDEX IF NOT EXISTS ai_evaluation_one_active ON ai_evaluation_runs(tenant_id) WHERE state IN ('queued','running');
CREATE INDEX IF NOT EXISTS ai_evaluation_history ON ai_evaluation_runs(tenant_id,created_at DESC);
`
