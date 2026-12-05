package handlers

import (
	"flowops-ai/internal/security"
	"fmt"
	"net/http"
)

func (h *TicketsHandler) IncidentMembers(w http.ResponseWriter, r *http.Request) {
	if !incidentAdmin(w, r) {
		return
	}
	id, err := incidentID(r)
	if err != nil {
		incidentFailure(w, err)
		return
	}
	var in struct {
		Revision  int64  `json:"revision"`
		TicketIDs []int  `json:"ticket_ids"`
		Action    string `json:"action"`
	}
	if !decodeDialogue(w, r, &in) {
		return
	}
	ids, ok := memberIDs(in.TicketIDs)
	if !ok || !hasValue(in.Action, "add", "remove") {
		writeError(w, 400, "Укажите действие и 1–100 номеров тикетов")
		return
	}
	ctx := r.Context()
	tenant := security.TenantID(ctx)
	tx, err := h.db.Begin(ctx)
	if err != nil {
		incidentFailure(w, err)
		return
	}
	defer tx.Rollback(ctx)
	var revision int64
	var state, dept string
	err = tx.QueryRow(ctx, `SELECT revision,state,department FROM mass_incidents WHERE tenant_id=$1 AND id=$2 FOR UPDATE`, tenant, id).Scan(&revision, &state, &dept)
	if err != nil {
		incidentFailure(w, err)
		return
	}
	if revision != in.Revision || state == "resolved" {
		incidentFailure(w, errRequestConflict)
		return
	}
	for _, ticket := range ids {
		var d, s string
		err = tx.QueryRow(ctx, `SELECT COALESCE(department,'Unassigned'),status FROM tickets WHERE tenant_id=$1 AND id=$2 FOR UPDATE`, tenant, ticket).Scan(&d, &s)
		if err != nil {
			incidentFailure(w, err)
			return
		}
		if in.Action == "add" {
			if dialogueClosed(s) || d != dept {
				writeError(w, 409, "Можно добавить только открытый тикет того же отдела")
				return
			}
			_, err = tx.Exec(ctx, `INSERT INTO mass_incident_tickets(tenant_id,incident_id,ticket_id,source) VALUES($1,$2,$3,'manual') ON CONFLICT(tenant_id,ticket_id) DO UPDATE SET source='manual' WHERE mass_incident_tickets.incident_id=EXCLUDED.incident_id`, tenant, id, ticket)
			if err == nil {
				var owner int64
				err = tx.QueryRow(ctx, `SELECT incident_id FROM mass_incident_tickets WHERE tenant_id=$1 AND ticket_id=$2`, tenant, ticket).Scan(&owner)
				if err == nil && owner != id {
					err = errRequestConflict
				}
			}
			if err == nil {
				_, err = tx.Exec(ctx, `DELETE FROM mass_incident_exclusions WHERE tenant_id=$1 AND incident_id=$2 AND ticket_id=$3`, tenant, id, ticket)
			}
		} else {
			var tag interface{ RowsAffected() int64 }
			tag, err = tx.Exec(ctx, `DELETE FROM mass_incident_tickets WHERE tenant_id=$1 AND incident_id=$2 AND ticket_id=$3`, tenant, id, ticket)
			if err == nil && tag.RowsAffected() == 0 {
				err = errRequestConflict
			}
			if err == nil {
				_, err = tx.Exec(ctx, `INSERT INTO mass_incident_exclusions VALUES($1,$2,$3) ON CONFLICT DO NOTHING`, tenant, id, ticket)
			}
		}
		if err != nil {
			incidentFailure(w, err)
			return
		}
	}
	var count int
	err = tx.QueryRow(ctx, `SELECT COUNT(*) FROM mass_incident_tickets WHERE tenant_id=$1 AND incident_id=$2`, tenant, id).Scan(&count)
	if err != nil {
		incidentFailure(w, err)
		return
	}
	if count > 100 {
		writeError(w, 409, "Лимит инцидента — 100 тикетов")
		return
	}
	_, err = tx.Exec(ctx, `UPDATE mass_incidents SET revision=revision+1,updated_at=NOW() WHERE tenant_id=$1 AND id=$2`, tenant, id)
	principal, _ := security.CurrentPrincipal(ctx)
	if err == nil {
		_, err = tx.Exec(ctx, `INSERT INTO mass_incident_events(tenant_id,incident_id,request_key,payload,actor) VALUES($1,$2,$3,$4,$5)`, tenant, id, fmt.Sprintf("members:%d", revision), fmt.Sprintf("%s:%v", in.Action, ids), principal.ID)
	}
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		incidentFailure(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"id": id})
}
