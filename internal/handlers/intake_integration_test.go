package handlers

import (
	"context"
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"

	"flowops-ai/internal/analyzer"
	"flowops-ai/internal/knowledge"
	"flowops-ai/internal/security"
)

func TestUniversityContextPersistsAndRetriesDoNotDuplicate(t *testing.T) {
	db := replyTestDB(t)
	base, _ := knowledge.Load(t.TempDir())
	h := NewTicketsHandler(db, slog.New(slog.NewTextHandler(io.Discard, nil)), analyzer.New(base))
	h.structuredGenerator = func(_ context.Context, system, text string) (string, bool, error) {
		if strings.Contains(text, "аудитория 313") {
			return `{"ready":true,"fields":[]}`, true, nil
		}
		return `{"ready":false,"fields":[{"label":"Что именно происходит с проектором?","hint":""}]}`, true, nil
	}
	ctx := security.WithPrincipal(context.Background(), security.Principal{ID: "employee-1", TenantID: "default", Role: "employee", Email: "synthetic@example.org"})
	call := func(body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/api/tickets", strings.NewReader(body))
		r.Header.Set("Idempotency-Key", "university-test")
		r = r.WithContext(ctx)
		w := httptest.NewRecorder()
		h.Create(w, r)
		return w
	}
	incomplete := `{"raw_text":"Не работает проектор","intake":{"location":"Корпус А"}}`
	if w := call(incomplete); w.Code != 400 {
		t.Fatalf("incomplete saved: %s", w.Body.String())
	}
	body := `{"raw_text":"Не работает проектор","intake":{"location":"Корпус А, аудитория 313","symptom":"Не включается","impact":"Занятие уже идёт","tried":"Пока ничего"}}`
	for i := 0; i < 2; i++ {
		if w := call(body); w.Code != 201 {
			t.Fatalf("create failed %d: %s", w.Code, w.Body.String())
		}
	}
	var count int
	var text, requester string
	if err := db.QueryRow(ctx, `SELECT COUNT(*),MIN(raw_text),MIN(requester_id) FROM tickets`).Scan(&count, &text, &requester); err != nil {
		t.Fatal(err)
	}
	if count != 1 || requester != "employee-1" || !strings.Contains(text, "аудитория 313") || !strings.Contains(text, "Занятие уже идёт") {
		t.Fatal("context, identity or idempotency lost")
	}
}

func TestSkipClarificationsCreatesTicketWithoutReasking(t *testing.T) {
	db := replyTestDB(t)
	if _, err := db.Exec(context.Background(), `INSERT INTO workspaces(tenant_id,name,token_prefix,token_hash) VALUES('default','Default','def','default') ON CONFLICT(tenant_id) DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(context.Background(), `INSERT INTO organization_ticket_forms(tenant_id,revision,definition) VALUES('default',0,'{"categories":[{"id":"equipment","label":"Оборудование"}],"fields":[]}') ON CONFLICT(tenant_id) DO UPDATE SET revision=0,definition=EXCLUDED.definition`); err != nil {
		t.Fatal(err)
	}
	base, _ := knowledge.Load(t.TempDir())
	h := NewTicketsHandler(db, slog.New(slog.NewTextHandler(io.Discard, nil)), analyzer.New(base))
	calls := 0
	h.structuredGenerator = func(_ context.Context, _, _ string) (string, bool, error) {
		calls++
		return `{"ready":false,"fields":[{"label":"Где нужна помощь?","hint":""}]}`, true, nil
	}
	ctx := security.WithPrincipal(context.Background(), security.Principal{ID: "employee-2", TenantID: "default", Role: "employee", Email: "skip@example.org"})
	body := `{"raw_text":"Не работает проектор","category":"equipment","intake":{"skip":true}}`
	r := httptest.NewRequest("POST", "/api/tickets", strings.NewReader(body))
	r.Header.Set("Idempotency-Key", "skip-clarifications-test")
	r = r.WithContext(ctx)
	w := httptest.NewRecorder()
	h.Create(w, r)
	if w.Code != 201 {
		t.Fatalf("skip create failed %d: %s", w.Code, w.Body.String())
	}
	if calls != 0 {
		t.Fatalf("expected structuredGenerator not to run when skip=true, got %d calls", calls)
	}
	var text, category string
	if err := db.QueryRow(ctx, `SELECT raw_text, category FROM tickets WHERE requester_id=$1`, "employee-2").Scan(&text, &category); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(text, "Не работает проектор") || !strings.Contains(text, "Уточнения пропущены:") {
		t.Fatalf("unexpected stored raw_text: %q", text)
	}
	if category != "equipment" {
		t.Fatalf("expected category equipment, got %q", category)
	}
}
