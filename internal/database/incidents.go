package database

const IncidentsSchema = `
CREATE UNIQUE INDEX IF NOT EXISTS tickets_tenant_id_unique ON tickets(tenant_id,id);
CREATE TABLE IF NOT EXISTS mass_incidents(
 id BIGSERIAL PRIMARY KEY, tenant_id TEXT NOT NULL, title TEXT NOT NULL, department TEXT NOT NULL,
 state TEXT NOT NULL DEFAULT 'investigating' CHECK(state IN ('investigating','monitoring','resolved')),
 public_message TEXT NOT NULL DEFAULT '',seed_text TEXT NOT NULL,auto_match BOOLEAN NOT NULL DEFAULT FALSE,last_matched_at TIMESTAMPTZ,
 revision BIGINT NOT NULL DEFAULT 1,created_by TEXT NOT NULL,created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
 creation_key TEXT NOT NULL,creation_payload TEXT NOT NULL,UNIQUE(tenant_id,id),UNIQUE(tenant_id,creation_key)
);
CREATE TABLE IF NOT EXISTS mass_incident_tickets(
 tenant_id TEXT NOT NULL, incident_id BIGINT NOT NULL,ticket_id INTEGER NOT NULL,source TEXT NOT NULL CHECK(source IN ('manual','automatic')),
 linked_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),PRIMARY KEY(tenant_id,ticket_id),
 FOREIGN KEY(tenant_id,incident_id) REFERENCES mass_incidents(tenant_id,id) ON DELETE CASCADE,
 FOREIGN KEY(tenant_id,ticket_id) REFERENCES tickets(tenant_id,id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS mass_incident_members ON mass_incident_tickets(tenant_id,incident_id);
CREATE TABLE IF NOT EXISTS mass_incident_exclusions(
 tenant_id TEXT NOT NULL,incident_id BIGINT NOT NULL,ticket_id INTEGER NOT NULL,PRIMARY KEY(tenant_id,incident_id,ticket_id),
 FOREIGN KEY(tenant_id,incident_id) REFERENCES mass_incidents(tenant_id,id) ON DELETE CASCADE,
 FOREIGN KEY(tenant_id,ticket_id) REFERENCES tickets(tenant_id,id) ON DELETE CASCADE
);
CREATE TABLE IF NOT EXISTS mass_incident_events(
 id BIGSERIAL PRIMARY KEY,tenant_id TEXT NOT NULL,incident_id BIGINT NOT NULL,request_key TEXT NOT NULL,
 payload TEXT NOT NULL,actor TEXT NOT NULL,created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
 UNIQUE(tenant_id,incident_id,request_key),FOREIGN KEY(tenant_id,incident_id) REFERENCES mass_incidents(tenant_id,id) ON DELETE CASCADE
);
`
