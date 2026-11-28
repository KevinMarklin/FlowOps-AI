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

func TestAIQualityReviewIsolationAndApproval(t *testing.T) {
	db := replyTestDB(t)
	h := &TicketsHandler{db: db}
	ctx := context.Background()
	var ticket int
	var message int64
	if err := db.QueryRow(ctx, `INSERT INTO tickets(tenant_id,raw_text) VALUES('default','Тестовый запрос') RETURNING id`).Scan(&ticket); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(ctx, `INSERT INTO ticket_messages(tenant_id,ticket_id,role,body,source_key) VALUES('default',$1,'assistant','Тестовый ответ','quality') RETURNING id`, ticket).Scan(&message); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO ticket_answer_ratings(message_id,actor,score,comment) VALUES($1,'employee',1,'ivan@example.com')`, message); err != nil {
		t.Fatal(err)
	}
	request := func(role, tenant, method, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/api/optimization/ai-quality", strings.NewReader(body))
		r.SetPathValue("message", strconv.FormatInt(message, 10))
		r = r.WithContext(security.WithPrincipal(ctx, security.Principal{ID: "reviewer", TenantID: tenant, Role: role}))
		w := httptest.NewRecorder()
		if method == "POST" {
			h.ReviewAIQuality(w, r)
		} else {
			h.AIQuality(w, r)
		}
		return w
	}
	if w := request("employee", "default", "GET", ""); w.Code != 403 {
		t.Fatal("employee accessed reviews", w.Code)
	}
	if w := request("admin", "other", "GET", ""); strings.Contains(w.Body.String(), "Тестовый запрос") {
		t.Fatal("cross tenant leak")
	}
	if w := request("admin", "default", "GET", ""); w.Code != 200 || strings.Contains(w.Body.String(), "ivan@example.com") {
		t.Fatal("review leak", w.Code, w.Body.String())
	}
	body := `{"category":"wrong_source","note":"Проверено","approved":true,"revision":0,"sample":{"text":"Нужна справка","department":"HR","priority":"low","source":""}}`
	if w := request("admin", "other", "POST", body); w.Code != 409 {
		t.Fatal("cross tenant review", w.Code)
	}
	if w := request("admin", "default", "POST", strings.Replace(body, "Нужна справка", "Почта ivan@example.com", 1)); w.Code != 400 {
		t.Fatal("PII sample accepted", w.Code)
	}
	if w := request("admin", "default", "POST", body); w.Code != 200 {
		t.Fatal("review failed", w.Code, w.Body.String())
	}
	if w := request("admin", "default", "POST", body); w.Code != 409 {
		t.Fatal("stale overwrite allowed", w.Code)
	}
	r := httptest.NewRequest("GET", "/api/optimization/ai-quality/export", nil).WithContext(security.WithPrincipal(ctx, security.Principal{ID: "reviewer", TenantID: "default", Role: "admin"}))
	w := httptest.NewRecorder()
	h.ExportAIQuality(w, r)
	var exported struct {
		Cases []map[string]any `json:"cases"`
	}
	if json.Unmarshal(w.Body.Bytes(), &exported) != nil || len(exported.Cases) != 1 || exported.Cases[0]["text"] != "Нужна справка" {
		t.Fatal("approved export failed", w.Body.String())
	}
	body = strings.Replace(body, `"revision":0`, `"revision":1`, 1)
	body = strings.Replace(body, `"approved":true`, `"approved":false`, 1)
	if w := request("admin", "default", "POST", body); w.Code != 200 {
		t.Fatal("revoke failed", w.Body.String())
	}
	w = httptest.NewRecorder()
	h.ExportAIQuality(w, r)
	if strings.Contains(w.Body.String(), "Нужна справка") {
		t.Fatal("revoked sample exported")
	}
}
