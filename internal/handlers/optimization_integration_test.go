package handlers

import (
	"context"
	"encoding/json"
	"flowops-ai/internal/analyzer"
	"flowops-ai/internal/knowledge"
	"flowops-ai/internal/security"
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOptimizationEvidenceDecisionsAndTenantIsolation(t *testing.T) {
	db := replyTestDB(t)
	ctx := context.Background()
	_, err := db.Exec(ctx, `INSERT INTO workspaces(tenant_id,name,token_prefix,token_hash) VALUES('opt-a','A','x','opt-a'),('opt-b','B','x','opt-b')`)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if _, err = db.Exec(ctx, `INSERT INTO tickets(tenant_id,user_email,raw_text,department,status,operator_reply) VALUES('opt-a','x@example.org','Printer problem','IT','closed','Restarted')`); err != nil {
			t.Fatal(err)
		}
	}
	base, _ := knowledge.Load(t.TempDir())
	h := NewTicketsHandler(db, slog.New(slog.NewTextHandler(io.Discard, nil)), analyzer.New(base))
	call := func(tenant, role, method, id, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/api/optimization", strings.NewReader(body)).WithContext(security.WithPrincipal(ctx, security.Principal{ID: role, Role: role, TenantID: tenant}))
		w := httptest.NewRecorder()
		if id != "" {
			r.SetPathValue("id", id)
			h.DecideOpportunity(w, r)
		} else {
			h.Opportunities(w, r)
		}
		return w
	}
	w := call("opt-a", "admin", "GET", "", "")
	if w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	var data struct {
		Items []Opportunity `json:"items"`
	}
	json.Unmarshal(w.Body.Bytes(), &data)
	if len(data.Items) != 2 {
		t.Fatal("missing evidence", w.Body.String())
	}
	item := data.Items[0]
	if item.Count != 3 || len(item.TicketIDs) != 3 {
		t.Fatal(item)
	}
	body := `{"state":"accepted","revision":0,"tasks":[{"id":"task","title":"Review procedure","state":"todo"}]}`
	w = call("opt-a", "admin", "PUT", item.ID, body)
	if w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	w = call("opt-a", "admin", "PUT", item.ID, body)
	if w.Code != 409 {
		t.Fatal("lost update", w.Code)
	}
	w = call("opt-b", "admin", "PUT", item.ID, body)
	if w.Code != 404 {
		t.Fatal("tenant leak", w.Code)
	}
	w = call("opt-a", "analyst", "PUT", item.ID, body)
	if w.Code != 403 {
		t.Fatal("analyst mutation")
	}
	w = call("opt-a", "analyst", "GET", "", "")
	data.Items = nil
	json.Unmarshal(w.Body.Bytes(), &data)
	for _, item := range data.Items {
		if len(item.TicketIDs) > 0 {
			t.Fatal("analyst ticket detail leak")
		}
	}
	// A real-generator seam is injected only in the test. Foreign IDs from model
	// output must not become evidence or persistent groups.
	h.structuredGenerator = func(context.Context, string, string) (string, bool, error) {
		return `{"clusters":[{"title":"Wrong source","description":"Test","ticket_ids":[99991,99992,99993]}]}`, true, nil
	}
	sr := httptest.NewRequest("POST", "/api/optimization/semantic", strings.NewReader("{}")).WithContext(security.WithPrincipal(ctx, security.Principal{ID: "admin", Role: "admin", TenantID: "opt-a"}))
	sw := httptest.NewRecorder()
	h.SemanticOpportunities(sw, sr)
	if sw.Code != 502 {
		t.Fatal("unvalidated model IDs", sw.Code, sw.Body.String())
	}
	var stored int
	if err = db.QueryRow(ctx, `SELECT COUNT(*) FROM optimization_semantic_clusters WHERE tenant_id='opt-a'`).Scan(&stored); err != nil || stored != 0 {
		t.Fatal("invalid semantic group stored", stored, err)
	}

}

func TestOptimizationGroupsTopicsAndUsesOnlyConfirmedDraftEvidence(t *testing.T) {
	db := replyTestDB(t)
	ctx := security.WithPrincipal(context.Background(), security.Principal{TenantID: "opt-cycle", ID: "reviewer", Role: "admin"})
	if _, err := db.Exec(ctx, `INSERT INTO workspaces(tenant_id,name,token_prefix,token_hash) VALUES('opt-cycle','Synthetic cycle','q','opt-cycle')`); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if _, err := db.Exec(ctx, `INSERT INTO tickets(tenant_id,raw_text,department,status,operator_reply,requester_closed) VALUES('opt-cycle','Ошибка печати принтера','IT','closed','Проверьте кабель',TRUE)`); err != nil {
			t.Fatal(err)
		}
	}
	for _, text := range []string{"Нет звука в конференции", "Не работает камера", "Ошибка синхронизации"} {
		if _, err := db.Exec(ctx, `INSERT INTO tickets(tenant_id,raw_text,department,status,operator_reply,requester_closed) VALUES('opt-cycle',$1,'IT','closed','Отдельное решение',TRUE)`, text); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 2; i++ {
		var id int
		var message int64
		if err := db.QueryRow(ctx, `INSERT INTO tickets(tenant_id,raw_text,department,status,rag_answer) VALUES('opt-cycle','Проблема с сетевым профилем','IT','awaiting_confirmation','Неудачный ответ') RETURNING id`).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRow(ctx, `INSERT INTO ticket_messages(tenant_id,ticket_id,role,body,source_key) VALUES('opt-cycle',$1,'assistant','Неудачный ответ','test-answer') RETURNING id`, id).Scan(&message); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(ctx, `INSERT INTO ticket_answer_ratings(message_id,actor,score) VALUES($1,'employee',1)`, message); err != nil {
			t.Fatal(err)
		}
	}
	base, _ := knowledge.Load(t.TempDir())
	h := NewTicketsHandler(db, slog.New(slog.NewTextHandler(io.Discard, nil)), analyzer.New(base))
	req := httptest.NewRequest("GET", "/api/optimization", nil).WithContext(ctx)
	w := httptest.NewRecorder()
	h.Opportunities(w, req)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	var response struct {
		Items []Opportunity `json:"items"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	gaps, rejected := 0, 0
	for _, item := range response.Items {
		if item.Recommendation == "" {
			t.Error("missing actionable recommendation", item.Kind)
		}
		if item.Kind == "knowledge_gap" {
			gaps++
			if item.Count != 3 || len(item.DraftTicketIDs) != 3 {
				t.Errorf("unrelated topics merged or confirmed draft evidence lost: %+v", item)
			}
		}
		if item.Kind == "rejected_answer" {
			rejected++
			if item.Count != 2 || len(item.DraftTicketIDs) != 0 {
				t.Errorf("rejected solutions used as knowledge: %+v", item)
			}
		}
	}
	if gaps != 1 || rejected != 1 {
		t.Fatal("missing signals", gaps, rejected)
	}
}
