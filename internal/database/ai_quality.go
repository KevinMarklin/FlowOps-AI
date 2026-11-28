package database

const AIQualitySchema = `
CREATE TABLE IF NOT EXISTS ai_feedback_reviews (
 tenant_id TEXT NOT NULL,
 message_id BIGINT NOT NULL REFERENCES ticket_messages(id) ON DELETE CASCADE,
 category TEXT NOT NULL,
 note TEXT NOT NULL DEFAULT '',
 sample JSONB NOT NULL,
 approved BOOLEAN NOT NULL DEFAULT FALSE,
 reviewer TEXT NOT NULL,
 revision INTEGER NOT NULL DEFAULT 1,
 updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
 PRIMARY KEY(tenant_id,message_id)
);`
