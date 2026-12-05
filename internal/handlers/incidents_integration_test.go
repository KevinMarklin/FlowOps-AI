package handlers

import (
	"context"
	"encoding/json"
	"flowops-ai/internal/security"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func incidentCall(h *TicketsHandler, tenant, role, action string, id int64, input any) *httptest.ResponseRecorder {
	raw, _ := json.Marshal(input)
	method := "POST"
	if action == "list" || action == "candidates" {
		method = "GET"
	}
	r := httptest.NewRequest(method, "/api/optimization/incidents", strings.NewReader(string(raw)))
	r.SetPathValue("incident", strconv.FormatInt(id, 10))
	r = r.WithContext(security.WithPrincipal(r.Context(), security.Principal{TenantID: tenant, ID: "admin", Role: role}))
	w := httptest.NewRecorder()
	switch action {
	case "list", "create":
		h.Incidents(w, r)
	case "update":
		h.IncidentUpdate(w, r)
	case "members":
		h.IncidentMembers(w, r)
	case "candidates":
		h.IncidentCandidates(w, r)
	}
	return w
}
func TestIncidentsIsolationNotificationAndRetry(t *testing.T) {
	db := replyTestDB(t)
	h := &TicketsHandler{db: db}
	ctx := context.Background()
	ids := []int{}
	for _, tenant := range []string{"incident-a", "incident-a", "incident-a", "incident-b"} {
		var id int
		if err := db.QueryRow(ctx, `INSERT INTO tickets(tenant_id,user_email,requester_id,raw_text,department,status,channel) VALUES($1,'tg:synthetic','employee','Сервер Moodle не работает ошибка 503','IT','assigned_to_operator','bot') RETURNING id`, tenant).Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	input := map[string]any{"title": "Сбой Moodle", "department": "IT", "ticket_ids": ids[:3], "auto_match": true, "request_key": "create-1"}
	if w := incidentCall(h, "incident-a", "employee", "create", 0, input); w.Code != 403 {
		t.Fatal(w.Code)
	}
	w := incidentCall(h, "incident-a", "admin", "candidates", 0, nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"scanned":3`) {
		t.Fatal(w.Code, w.Body.String())
	}
	w = incidentCall(h, "incident-a", "admin", "create", 0, input)
	if w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	var result struct {
		ID int64 `json:"id"`
	}
	json.Unmarshal(w.Body.Bytes(), &result)
	if w = incidentCall(h, "incident-a", "admin", "create", 0, input); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w = incidentCall(h, "incident-b", "admin", "update", result.ID, map[string]any{"revision": 1, "state": "resolved", "message": "готово", "request_key": "x"}); w.Code != 404 {
		t.Fatal(w.Code, w.Body.String())
	}
	bad := map[string]any{"revision": 1, "action": "add", "ticket_ids": []int{ids[3]}}
	if w = incidentCall(h, "incident-a", "admin", "members", result.ID, bad); w.Code != 404 {
		t.Fatal(w.Code, w.Body.String())
	}
	update := map[string]any{"revision": 1, "state": "monitoring", "message": "Восстанавливаем доступ. Повторять обращение не нужно.", "notify": true, "auto_match": true, "request_key": "publish-1"}
	if _, err := db.Exec(ctx, `UPDATE tickets SET callback_url='http://127.0.0.1/unapproved' WHERE id=$1`, ids[2]); err != nil {
		t.Fatal(err)
	}
	if w = incidentCall(h, "incident-a", "admin", "update", result.ID, update); w.Code != 400 {
		t.Fatal(w.Code, w.Body.String())
	}
	var partial int
	if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM ticket_messages WHERE source_key LIKE 'incident:%'`).Scan(&partial); err != nil || partial != 0 {
		t.Fatal("partial notification survived rollback", partial, err)
	}
	if _, err := db.Exec(ctx, `UPDATE tickets SET callback_url='' WHERE id=$1`, ids[2]); err != nil {
		t.Fatal(err)
	}
	w = incidentCall(h, "incident-a", "admin", "update", result.ID, update)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"notified_tickets":3`) {
		t.Fatal(w.Code, w.Body.String())
	}
	w = incidentCall(h, "incident-a", "admin", "update", result.ID, update)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"duplicate":true`) {
		t.Fatal(w.Code, w.Body.String())
	}
	var messages, deliveries, unchanged int
	if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM ticket_messages WHERE source_key LIKE 'incident:%'`).Scan(&messages); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM ticket_deliveries`).Scan(&deliveries); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM tickets WHERE tenant_id='incident-a' AND status='assigned_to_operator'`).Scan(&unchanged); err != nil {
		t.Fatal(err)
	}
	if messages != 3 || deliveries != 3 || unchanged != 3 {
		t.Fatal(messages, deliveries, unchanged)
	}
	update["request_key"] = "stale"
	if w = incidentCall(h, "incident-a", "admin", "update", result.ID, update); w.Code != 409 {
		t.Fatal(w.Code, w.Body.String())
	}
	tkt, err := h.readDialogue(security.WithPrincipal(ctx, security.Principal{TenantID: "incident-a", ID: "employee", Role: "employee"}), ids[0], dialogueActor{id: "employee"}, 0)
	if err != nil || tkt.Incident == nil || tkt.Incident.ID != result.ID {
		t.Fatal(tkt.Incident, err)
	}
}
func TestIncidentAutomaticMembershipExclusionAndResolution(t *testing.T) {
	db := replyTestDB(t)
	h := &TicketsHandler{db: db}
	ctx := context.Background()
	var seed int
	err := db.QueryRow(ctx, `INSERT INTO tickets(tenant_id,raw_text,department,status) VALUES('default','Сервер Moodle не работает ошибка 503','IT','new') RETURNING id`).Scan(&seed)
	if err != nil {
		t.Fatal(err)
	}
	w := incidentCall(h, "default", "admin", "create", 0, map[string]any{"title": "Сбой Moodle", "department": "IT", "ticket_ids": []int{seed}, "auto_match": true, "request_key": "auto"})
	if w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	var out struct {
		ID int64 `json:"id"`
	}
	json.Unmarshal(w.Body.Bytes(), &out)
	var next int
	db.QueryRow(ctx, `INSERT INTO tickets(tenant_id,raw_text,department,status,created_at) VALUES('default','Ошибка 503 сервер Moodle не работает','IT','new',NOW()+INTERVAL '1 second') RETURNING id`).Scan(&next)
	if err = h.matchIncidents(ctx, "default"); err != nil {
		t.Fatal(err)
	}
	var n int
	var revision int64
	db.QueryRow(ctx, `SELECT COUNT(*) FROM mass_incident_tickets`).Scan(&n)
	db.QueryRow(ctx, `SELECT revision FROM mass_incidents WHERE id=$1`, out.ID).Scan(&revision)
	if n != 2 {
		t.Fatal(n)
	}
	if w = incidentCall(h, "default", "admin", "members", out.ID, map[string]any{"revision": revision, "action": "remove", "ticket_ids": []int{next}}); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if err = h.matchIncidents(ctx, "default"); err != nil {
		t.Fatal(err)
	}
	db.QueryRow(ctx, `SELECT COUNT(*) FROM mass_incident_tickets`).Scan(&n)
	if n != 1 {
		t.Fatal("excluded member reattached", n)
	}
	db.QueryRow(ctx, `SELECT revision FROM mass_incidents WHERE id=$1`, out.ID).Scan(&revision)
	if w = incidentCall(h, "default", "admin", "update", out.ID, map[string]any{"revision": revision, "state": "resolved", "message": "Устранено", "request_key": "resolved"}); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	var enabled bool
	db.QueryRow(ctx, `SELECT auto_match FROM mass_incidents WHERE id=$1`, out.ID).Scan(&enabled)
	if enabled {
		t.Fatal("resolved incident still matching")
	}
}
