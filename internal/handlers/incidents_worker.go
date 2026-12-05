package handlers

import (
	"context"
	"flowops-ai/internal/incidents"
	"flowops-ai/internal/security"
	"time"
)

func (h *TicketsHandler) StartIncidentWorker(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				rows, err := h.db.Query(ctx, `SELECT tenant_id FROM mass_incidents WHERE auto_match AND state<>'resolved' GROUP BY tenant_id ORDER BY MIN(COALESCE(last_matched_at,'epoch'::timestamptz)) LIMIT 20`)
				if err != nil {
					continue
				}
				tenants := []string{}
				for rows.Next() {
					var t string
					if rows.Scan(&t) == nil {
						tenants = append(tenants, t)
					}
				}
				rows.Close()
				for _, t := range tenants {
					job, cancel := context.WithTimeout(ctx, 10*time.Second)
					h.matchIncidents(job, t)
					cancel()
				}
			}
		}
	}()
}
func (h *TicketsHandler) matchIncidents(ctx context.Context, tenant string) error {
	tx, err := h.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `SELECT id,department,seed_text,created_at,(SELECT COUNT(*) FROM mass_incident_tickets m WHERE m.tenant_id=i.tenant_id AND m.incident_id=i.id) FROM mass_incidents i WHERE tenant_id=$1 AND auto_match AND state<>'resolved' ORDER BY id FOR UPDATE`, tenant)
	if err != nil {
		return err
	}
	type rule struct {
		id         int64
		dept, seed string
		created    time.Time
		count      int
	}
	rules := []rule{}
	for rows.Next() {
		var r rule
		if err = rows.Scan(&r.id, &r.dept, &r.seed, &r.created, &r.count); err != nil {
			break
		}
		rules = append(rules, r)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return err
	}
	if len(rules) == 0 {
		return nil
	}
	rows, err = tx.Query(ctx, `SELECT t.id,COALESCE(t.department,'Unassigned'),t.raw_text,(t.created_at AT TIME ZONE 'UTC') FROM tickets t WHERE t.tenant_id=$1 AND t.status NOT IN ('closed','auto_resolved') AND t.created_at>=NOW()-INTERVAL '72 hours' AND NOT EXISTS(SELECT 1 FROM mass_incident_tickets m WHERE m.tenant_id=t.tenant_id AND m.ticket_id=t.id) ORDER BY t.id DESC LIMIT 500`, tenant)
	if err != nil {
		return err
	}
	type ticket struct {
		id         int
		dept, text string
		created    time.Time
	}
	tickets := []ticket{}
	for rows.Next() {
		var t ticket
		if err = rows.Scan(&t.id, &t.dept, &t.text, &t.created); err != nil {
			break
		}
		tickets = append(tickets, t)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return err
	}
	changed := map[int64]bool{}
	for _, t := range tickets {
		matched := -1
		ambiguous := false
		for i, r := range rules {
			if r.dept == t.dept && !t.created.Before(r.created) && incidents.Score(r.seed, security.MaskPII(t.text).MaskedText) >= .85 {
				if matched >= 0 {
					ambiguous = true
					break
				}
				matched = i
			}
		}
		if matched < 0 || ambiguous || rules[matched].count >= 100 {
			continue
		}
		r := &rules[matched]
		var excluded bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM mass_incident_exclusions WHERE tenant_id=$1 AND incident_id=$2 AND ticket_id=$3)`, tenant, r.id, t.id).Scan(&excluded); err != nil {
			return err
		}
		if excluded {
			continue
		}
		// Recheck closure under the ticket lock; membership never changes ticket state.
		var status string
		if err = tx.QueryRow(ctx, `SELECT status FROM tickets WHERE tenant_id=$1 AND id=$2 FOR UPDATE`, tenant, t.id).Scan(&status); err != nil {
			return err
		}
		if dialogueClosed(status) {
			continue
		}
		tag, e := tx.Exec(ctx, `INSERT INTO mass_incident_tickets(tenant_id,incident_id,ticket_id,source) VALUES($1,$2,$3,'automatic') ON CONFLICT(tenant_id,ticket_id) DO NOTHING`, tenant, r.id, t.id)
		if e != nil {
			return e
		}
		if tag.RowsAffected() > 0 {
			r.count++
			changed[r.id] = true
		}
	}
	for _, r := range rules {
		increment := 0
		if changed[r.id] {
			increment = 1
		}
		if _, err = tx.Exec(ctx, `UPDATE mass_incidents SET last_matched_at=NOW(),revision=revision+$3,updated_at=CASE WHEN $3=1 THEN NOW() ELSE updated_at END WHERE tenant_id=$1 AND id=$2`, tenant, r.id, increment); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}
