package handlers

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"flowops-ai/internal/delivery"
	"flowops-ai/internal/incidents"
	"flowops-ai/internal/security"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type MassIncident struct {
	ID            int64     `json:"id"`
	Title         string    `json:"title"`
	Department    string    `json:"department"`
	State         string    `json:"state"`
	PublicMessage string    `json:"public_message"`
	AutoMatch     bool      `json:"auto_match"`
	Revision      int64     `json:"revision"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
	TicketIDs     []int     `json:"ticket_ids"`
	Requesters    int       `json:"requesters"`
}

const incidentColumns = `i.id,i.title,i.department,i.state,i.public_message,i.auto_match,i.revision,i.created_at,i.updated_at,ARRAY(SELECT m.ticket_id FROM mass_incident_tickets m WHERE m.tenant_id=i.tenant_id AND m.incident_id=i.id ORDER BY m.ticket_id), (SELECT COUNT(DISTINCT NULLIF(COALESCE(NULLIF(t.requester_id,''),t.user_email),'')) FROM mass_incident_tickets m JOIN tickets t ON t.tenant_id=m.tenant_id AND t.id=m.ticket_id WHERE m.tenant_id=i.tenant_id AND m.incident_id=i.id)`

func scanIncident(row pgx.Row) (MassIncident, error) {
	var i MassIncident
	err := row.Scan(&i.ID, &i.Title, &i.Department, &i.State, &i.PublicMessage, &i.AutoMatch, &i.Revision, &i.CreatedAt, &i.UpdatedAt, &i.TicketIDs, &i.Requesters)
	return i, err
}
func incidentAdmin(w http.ResponseWriter, r *http.Request) bool {
	p, ok := security.CurrentPrincipal(r.Context())
	if !ok || p.Role != "admin" {
		writeError(w, 403, "Управление инцидентами доступно администратору")
		return false
	}
	w.Header().Set("Cache-Control", "no-store")
	return true
}
func incidentFailure(w http.ResponseWriter, err error) {
	var pgerr *pgconn.PgError
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		writeError(w, 404, "Инцидент или обращение не найдены")
	case errors.Is(err, errRequestConflict):
		writeError(w, 409, "Данные изменились или тикет уже связан с инцидентом. Обновите список")
	case errors.As(err, &pgerr) && pgerr.Code == "23505":
		writeError(w, 409, "Тикет уже связан с другим инцидентом")
	default:
		writeError(w, 503, "Не удалось сохранить инцидент")
	}
}

var incidentKey = regexp.MustCompile(`^[a-zA-Z0-9._:-]{1,120}$`)

func incidentID(r *http.Request) (int64, error) {
	id, e := strconv.ParseInt(r.PathValue("incident"), 10, 64)
	if e != nil || id < 1 {
		return 0, pgx.ErrNoRows
	}
	return id, nil
}
func memberIDs(ids []int) ([]int, bool) {
	if len(ids) < 1 || len(ids) > 100 {
		return nil, false
	}
	set := map[int]bool{}
	out := []int{}
	for _, id := range ids {
		if id < 1 {
			return nil, false
		}
		if !set[id] {
			set[id] = true
			out = append(out, id)
		}
	}
	sort.Ints(out)
	return out, true
}
func (h *TicketsHandler) IncidentCandidates(w http.ResponseWriter, r *http.Request) {
	if !incidentAdmin(w, r) {
		return
	}
	ctx := r.Context()
	tenant := security.TenantID(ctx)
	rows, err := h.db.Query(ctx, `SELECT t.id,COALESCE(t.department,'Unassigned'),t.raw_text,COALESCE(NULLIF(t.requester_id,''),t.user_email,'') FROM tickets t WHERE t.tenant_id=$1 AND t.status NOT IN ('closed','auto_resolved') AND t.created_at>=NOW()-INTERVAL '72 hours' AND NOT EXISTS(SELECT 1 FROM mass_incident_tickets m WHERE m.tenant_id=t.tenant_id AND m.ticket_id=t.id) ORDER BY t.id DESC LIMIT 501`, tenant)
	if err != nil {
		incidentFailure(w, err)
		return
	}
	reports := []incidents.Report{}
	for rows.Next() {
		var x incidents.Report
		if err = rows.Scan(&x.ID, &x.Department, &x.Text, &x.Requester); err != nil {
			break
		}
		x.Text = security.MaskPII(x.Text).MaskedText
		reports = append(reports, x)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		incidentFailure(w, err)
		return
	}
	truncated := len(reports) > 500
	if truncated {
		reports = reports[:500]
	}
	writeJSON(w, 200, map[string]any{"candidates": incidents.Detect(reports), "truncated": truncated, "window_hours": 72, "scanned": len(reports)})
}
func (h *TicketsHandler) Incidents(w http.ResponseWriter, r *http.Request) {
	if !incidentAdmin(w, r) {
		return
	}
	ctx := r.Context()
	tenant := security.TenantID(ctx)
	if r.Method == "GET" {
		rows, err := h.db.Query(ctx, `SELECT `+incidentColumns+` FROM mass_incidents i WHERE i.tenant_id=$1 ORDER BY (i.state='resolved'),i.updated_at DESC LIMIT 101`, tenant)
		if err != nil {
			incidentFailure(w, err)
			return
		}
		list := []MassIncident{}
		for rows.Next() {
			x, e := scanIncident(rows)
			if e != nil {
				err = e
				break
			}
			list = append(list, x)
		}
		if err == nil {
			err = rows.Err()
		}
		rows.Close()
		if err != nil {
			incidentFailure(w, err)
			return
		}
		truncated := len(list) > 100
		if truncated {
			list = list[:100]
		}
		writeJSON(w, 200, map[string]any{"incidents": list, "truncated": truncated})
		return
	}
	var in struct {
		Title      string `json:"title"`
		Department string `json:"department"`
		TicketIDs  []int  `json:"ticket_ids"`
		AutoMatch  bool   `json:"auto_match"`
		Key        string `json:"request_key"`
	}
	if !decodeDialogue(w, r, &in) {
		return
	}
	in.Title = strings.TrimSpace(in.Title)
	ids, ok := memberIDs(in.TicketIDs)
	if !ok || len([]rune(in.Title)) < 3 || len([]rune(in.Title)) > 200 || in.Department == "" || len(in.Department) > 200 || !incidentKey.MatchString(in.Key) {
		writeError(w, 400, "Укажите название, отдел, 1–100 тикетов и ключ запроса")
		return
	}
	in.TicketIDs = ids
	raw, _ := json.Marshal(in)
	tx, err := h.db.Begin(ctx)
	if err != nil {
		incidentFailure(w, err)
		return
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, tenant+":incidents"); err != nil {
		incidentFailure(w, err)
		return
	}
	var existing int64
	var payload string
	err = tx.QueryRow(ctx, `SELECT id,creation_payload FROM mass_incidents WHERE tenant_id=$1 AND creation_key=$2`, tenant, in.Key).Scan(&existing, &payload)
	if err == nil {
		if payload != string(raw) {
			incidentFailure(w, errRequestConflict)
			return
		}
		writeJSON(w, 200, map[string]any{"id": existing})
		return
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		incidentFailure(w, err)
		return
	}
	var count int
	if err = tx.QueryRow(ctx, `SELECT COUNT(*) FROM mass_incidents WHERE tenant_id=$1 AND state<>'resolved'`, tenant).Scan(&count); err != nil {
		incidentFailure(w, err)
		return
	}
	if count >= 50 {
		writeError(w, 409, "Закройте завершённые инциденты: одновременно доступны 50 активных")
		return
	}
	var seed string
	for _, id := range ids {
		var text, dept, status string
		err = tx.QueryRow(ctx, `SELECT raw_text,COALESCE(department,'Unassigned'),status FROM tickets WHERE tenant_id=$1 AND id=$2 FOR UPDATE`, tenant, id).Scan(&text, &dept, &status)
		if err != nil {
			incidentFailure(w, err)
			return
		}
		if dialogueClosed(status) || dept != in.Department {
			writeError(w, 409, "Все исходные тикеты должны быть открыты и относиться к выбранному отделу")
			return
		}
		if seed == "" {
			seed = security.MaskPII(text).MaskedText
		}
	}
	principal, _ := security.CurrentPrincipal(ctx)
	var id int64
	err = tx.QueryRow(ctx, `INSERT INTO mass_incidents(tenant_id,title,department,seed_text,auto_match,created_by,creation_key,creation_payload) VALUES($1,$2,$3,$4,$5,$6,$7,$8) RETURNING id`, tenant, in.Title, in.Department, seed, in.AutoMatch, principal.ID, in.Key, string(raw)).Scan(&id)
	if err == nil {
		for _, ticket := range ids {
			_, err = tx.Exec(ctx, `INSERT INTO mass_incident_tickets(tenant_id,incident_id,ticket_id,source) VALUES($1,$2,$3,'manual')`, tenant, id, ticket)
			if err != nil {
				break
			}
		}
	}
	if err == nil {
		_, err = tx.Exec(ctx, `INSERT INTO mass_incident_events(tenant_id,incident_id,request_key,payload,actor) VALUES($1,$2,'created',$3,$4)`, tenant, id, string(raw), principal.ID)
	}
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		incidentFailure(w, err)
		return
	}
	writeJSON(w, 201, map[string]any{"id": id})
}
func (h *TicketsHandler) IncidentUpdate(w http.ResponseWriter, r *http.Request) {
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
		State     string `json:"state"`
		Message   string `json:"message"`
		Notify    bool   `json:"notify"`
		AutoMatch bool   `json:"auto_match"`
		Key       string `json:"request_key"`
	}
	if !decodeDialogue(w, r, &in) {
		return
	}
	in.Message = strings.TrimSpace(in.Message)
	if !hasValue(in.State, "investigating", "monitoring", "resolved") || len([]rune(in.Message)) > 2000 || in.Notify && in.Message == "" || !incidentKey.MatchString(in.Key) {
		writeError(w, 400, "Проверьте статус, сообщение до 2000 символов и ключ запроса")
		return
	}
	ctx := r.Context()
	tenant := security.TenantID(ctx)
	raw, _ := json.Marshal(in)
	tx, err := h.db.Begin(ctx)
	if err != nil {
		incidentFailure(w, err)
		return
	}
	defer tx.Rollback(ctx)
	var revision int64
	var state string
	err = tx.QueryRow(ctx, `SELECT revision,state FROM mass_incidents WHERE tenant_id=$1 AND id=$2 FOR UPDATE`, tenant, id).Scan(&revision, &state)
	if err != nil {
		incidentFailure(w, err)
		return
	}
	var previous string
	err = tx.QueryRow(ctx, `SELECT payload FROM mass_incident_events WHERE tenant_id=$1 AND incident_id=$2 AND request_key=$3`, tenant, id, in.Key).Scan(&previous)
	if err == nil {
		if previous != string(raw) {
			incidentFailure(w, errRequestConflict)
			return
		}
		writeJSON(w, 200, map[string]any{"id": id, "duplicate": true})
		return
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		incidentFailure(w, err)
		return
	}
	if revision != in.Revision || state == "resolved" {
		incidentFailure(w, errRequestConflict)
		return
	}
	principal, _ := security.CurrentPrincipal(ctx)
	notified := 0
	if in.Notify {
		rows, e := tx.Query(ctx, `SELECT t.id FROM mass_incident_tickets m JOIN tickets t ON t.tenant_id=m.tenant_id AND t.id=m.ticket_id WHERE m.tenant_id=$1 AND m.incident_id=$2 AND t.status NOT IN ('closed','auto_resolved') ORDER BY t.id`, tenant, id)
		if e != nil {
			incidentFailure(w, e)
			return
		}
		ids := []int{}
		for rows.Next() {
			var ticket int
			if err = rows.Scan(&ticket); err != nil {
				break
			}
			ids = append(ids, ticket)
		}
		if err == nil {
			err = rows.Err()
		}
		rows.Close()
		if err != nil {
			incidentFailure(w, err)
			return
		}
		for _, ticket := range ids {
			t, e := h.lockDialogue(ctx, tx, ticket, dialogueActor{id: principal.ID, operator: true})
			if e != nil {
				incidentFailure(w, e)
				return
			}
			if dialogueClosed(t.Status) {
				continue
			}
			if e = h.callbacks.Validate(t.CallbackURL); e != nil {
				writeError(w, 400, "Не удалось проверить адрес доставки одного из тикетов")
				return
			}
			body := fmt.Sprintf("Обновление инцидента #%d: %s", id, in.Message)
			var mid int64
			if e = h.seedDialogue(ctx, tx, t); e == nil {
				e = tx.QueryRow(ctx, `INSERT INTO ticket_messages(tenant_id,ticket_id,role,actor,body,source_key) VALUES($1,$2,'system',$3,$4,$5) RETURNING id`, tenant, ticket, principal.ID, body, fmt.Sprintf("incident:%d:%s", id, in.Key)).Scan(&mid)
			}
			if e == nil {
				e = delivery.EnqueueConversationMessage(ctx, tx, ticket, mid, t.Channel, t.UserEmail, t.CallbackURL, body)
			}
			if e != nil {
				incidentFailure(w, e)
				return
			}
			notified++
		}
	}
	_, err = tx.Exec(ctx, `UPDATE mass_incidents SET state=$3,public_message=$4,auto_match=$5,revision=revision+1,updated_at=NOW() WHERE tenant_id=$1 AND id=$2`, tenant, id, in.State, in.Message, in.AutoMatch && in.State != "resolved")
	if err == nil {
		_, err = tx.Exec(ctx, `INSERT INTO mass_incident_events(tenant_id,incident_id,request_key,payload,actor) VALUES($1,$2,$3,$4,$5)`, tenant, id, in.Key, string(raw), principal.ID)
	}
	if err == nil {
		_, err = tx.Exec(ctx, `INSERT INTO audit_logs(tenant_id,event_type,actor,details) VALUES($1,'INCIDENT_UPDATED',$2,$3)`, tenant, principal.ID, fmt.Sprintf("incident=%d state=%s notified=%d", id, in.State, notified))
	}
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		incidentFailure(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"id": id, "notified_tickets": notified})
}
