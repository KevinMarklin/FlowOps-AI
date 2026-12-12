package database

const ChannelConnectionsSchema = `
CREATE TABLE IF NOT EXISTS workspace_channel_connections (
 id TEXT PRIMARY KEY,
 tenant_id TEXT NOT NULL REFERENCES workspaces(tenant_id) ON DELETE CASCADE,
 channel_type TEXT NOT NULL CHECK (channel_type IN ('telegram','max','email')),
 enabled BOOLEAN NOT NULL DEFAULT FALSE,
 delivery_mode TEXT NOT NULL DEFAULT 'polling' CHECK (delivery_mode IN ('webhook','polling','imap_smtp')),
 public_config JSONB NOT NULL DEFAULT '{}'::jsonb,
 secret_ciphertext TEXT NOT NULL DEFAULT '',
 status TEXT NOT NULL DEFAULT 'unconfigured' CHECK (status IN ('unconfigured','connected','error','paused')),
 last_checked_at TIMESTAMPTZ,
 last_error TEXT NOT NULL DEFAULT '',
 updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
 UNIQUE (tenant_id, channel_type)
);
CREATE INDEX IF NOT EXISTS workspace_channel_connections_tenant ON workspace_channel_connections(tenant_id);
CREATE INDEX IF NOT EXISTS workspace_channel_connections_status ON workspace_channel_connections(status);
`
