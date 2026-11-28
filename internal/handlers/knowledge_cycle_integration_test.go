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

func TestDraftArticleFromTicketsConfirmedEvidence(t *testing.T) {
	db := replyTestDB(t)
	ctx := security.WithPrincipal(context.Background(), security.Principal{ID: "owner", TenantID: "default", Role: "admin"})
	if _, err := db.Exec(ctx, `INSERT INTO workspaces(tenant_id,name,token_prefix,token_hash) VALUES('default','Synthetic','x','cycle-default') ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	var good, unconfirmed, foreign int
	for _, item := range []struct {
		tenant    string
		confirmed bool
		target    *int
	}{{"default", true, &good}, {"default", false, &unconfirmed}, {"other", true, &foreign}} {
		if err := db.QueryRow(ctx, `INSERT INTO tickets(tenant_id,raw_text,department,status,operator_reply,requester_closed) VALUES($1,'Принтер не печатает, contact@example.org','IT','closed','Проверен кабель и восстановлена печать',$2) RETURNING id`, item.tenant, item.confirmed).Scan(item.target); err != nil {
			t.Fatal(err)
		}
	}
	h := NewTicketsHandler(db, nil, nil)
	calls := 0
	h.structuredGenerator = func(_ context.Context, system, input string) (string, bool, error) {
		calls++
		if strings.Contains(input, "contact@example.org") {
			t.Error("PII sent to generator")
		}
		return `{"title":"Проверка подключения принтера","department":"IT","keywords":["принтер"],"content":"Проверьте кабель подключения принтера. Если печать не восстановилась, требуется проверка специалистом.","source_ticket_ids":[` + strconv.Itoa(good) + `]}`, true, nil
	}
	call := func(ids []int) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(map[string]any{"ticket_ids": ids})
		r := httptest.NewRequest("POST", "/api/v1/kb/from-tickets", strings.NewReader(string(raw))).WithContext(ctx)
		w := httptest.NewRecorder()
		h.DraftArticleFromTickets(w, r)
		return w
	}
	if w := call([]int{unconfirmed}); w.Code != 400 || calls != 0 {
		t.Errorf("unconfirmed solution used: %d %s calls=%d", w.Code, w.Body.String(), calls)
	}
	if w := call([]int{foreign}); w.Code != 404 || calls != 0 {
		t.Errorf("foreign evidence used: %d %s calls=%d", w.Code, w.Body.String(), calls)
	}
	w := call([]int{good})
	if w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	var article ManagedArticle
	if err := json.Unmarshal(w.Body.Bytes(), &article); err != nil {
		t.Fatal(err)
	}
	if article.State != "draft" || article.PublishedRevision != nil || len(article.Document.Sources) != 1 || article.Document.Sources[0].ID != strconv.Itoa(good) || article.Document.Sources[0].Digest == "" {
		t.Errorf("invalid draft evidence: %+v", article)
	}
	h.structuredGenerator = func(context.Context, string, string) (string, bool, error) {
		return `{"title":"Принтер","department":"IT","keywords":["принтер"],"content":"Проверьте подключение принтера и питание устройства.","source_ticket_ids":[999999]}`, true, nil
	}
	if w = call([]int{good}); w.Code != 502 {
		t.Errorf("fabricated source accepted: %d %s", w.Code, w.Body.String())
	}
	var lastAnswer int64
	if err := db.QueryRow(ctx, `INSERT INTO ticket_messages(tenant_id,ticket_id,role,body,source_key) VALUES('default',$1,'operator','Последний ответ','quality-last-answer') RETURNING id`, good).Scan(&lastAnswer); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO ticket_answer_ratings(message_id,actor,score) VALUES($1,'owner',1)`, lastAnswer); err != nil {
		t.Fatal(err)
	}
	before := calls
	if w = call([]int{good}); w.Code != 400 || calls != before {
		t.Errorf("rejected final answer reused: %d %s", w.Code, w.Body.String())
	}
	var count int
	if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM kb_articles WHERE tenant_id='default'`).Scan(&count); err != nil || count != 1 {
		t.Errorf("invalid output stored: count=%d err=%v", count, err)
	}
}
