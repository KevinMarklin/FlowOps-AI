package handlers

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"flowops-ai/internal/security"
)

func TestAnalystTenantIsolationAndAggregateOnlyModelContext(t *testing.T) {
	db := replyTestDB(t)
	ctx := context.Background()
	_, err := db.Exec(ctx, `INSERT INTO tickets(tenant_id,user_email,raw_text,department,created_at,status) VALUES('analyst-a','private-person@example.org','SECRET_CANARY_TEXT','IT','2026-12-02','new'),('analyst-b','foreign@example.org','FOREIGN_CANARY_TEXT','IT','2026-12-02','new')`)
	if err != nil {
		t.Fatal(err)
	}
	h := NewTicketsHandler(db, nil, nil)
	calls := 0
	h.structuredGenerator = func(_ context.Context, system, input string) (string, bool, error) {
		calls++
		if strings.Contains(input, "CANARY") || strings.Contains(input, "private-person") || strings.Contains(input, "foreign@example") {
			t.Fatal("private ticket data sent to model")
		}
		if calls%2 == 1 {
			return validAnalystPlan, true, nil
		}
		return `{"focus":["total"],"recommendations":[{"metric_id":"total","action":"Проверьте распределение нагрузки"}]}`, true, nil
	}
	request := func(role, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/api/analytics/assistant", strings.NewReader(body)).WithContext(security.WithPrincipal(ctx, security.Principal{ID: "analyst", TenantID: "analyst-a", Role: role}))
		w := httptest.NewRecorder()
		h.AIAnalyst(w, r)
		return w
	}
	for _, role := range []string{"admin", "analyst"} {
		w := request(role, `{"question":"Сколько обращений в IT за указанный период?"}`)
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
		var result analystResult
		if json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Report == nil {
			t.Fatal("missing report")
		}
		if *result.Report.Metrics["total"].Value != 1 || len(result.Report.Tickets) != 0 || len(result.Report.Metrics) != 2 {
			t.Fatal("tenant leak or unexpected metric expansion")
		}
		if strings.Contains(w.Body.String(), "CANARY") || strings.Contains(w.Body.String(), "private-person") {
			t.Fatal("private data in response")
		}
	}
	before := calls
	for _, role := range []string{"operator", "employee"} {
		if w := request(role, `{"question":"Сколько обращений?"}`); w.Code != 403 {
			t.Fatal(w.Code)
		}
	}
	if calls != before {
		t.Fatal("model called without access")
	}
	failedAdviceCalls := 0
	h.structuredGenerator = func(context.Context, string, string) (string, bool, error) {
		failedAdviceCalls++
		if failedAdviceCalls == 1 {
			return validAnalystPlan, true, nil
		}
		return `{"focus":["invented_metric"],"recommendations":[]}`, true, nil
	}
	fallback := request("analyst", `{"question":"Сколько обращений?"}`)
	var fallbackResult analystResult
	if fallback.Code != 200 || json.Unmarshal(fallback.Body.Bytes(), &fallbackResult) != nil || fallbackResult.Report == nil || fallbackResult.Advice != nil || len(fallbackResult.Warnings) < 2 {
		t.Fatal("verified report lost after invalid advice", fallback.Code, fallback.Body.String())
	}
	emptyCalls := 0
	h.structuredGenerator = func(context.Context, string, string) (string, bool, error) {
		emptyCalls++
		return strings.ReplaceAll(validAnalystPlan, "2026-12", "2025-12"), true, nil
	}
	empty := request("analyst", `{"question":"Сколько обращений?"}`)
	if empty.Code != 200 || emptyCalls != 1 {
		t.Fatal("empty report requested speculative advice", empty.Code, emptyCalls)
	}
	h.structuredGenerator = func(context.Context, string, string) (string, bool, error) {
		return `{"questions":["Данные о продажах не подключены"]}`, true, nil
	}
	w := request("analyst", `{"question":"Сколько продаж было вчера?"}`)
	if w.Code != 200 || strings.Contains(w.Body.String(), `"report"`) {
		t.Fatal(w.Code, w.Body.String())
	}
	h.structuredGenerator = func(context.Context, string, string) (string, bool, error) {
		return strings.Replace(validAnalystPlan, `"metrics":`, `"sql":"SELECT * FROM tickets","metrics":`, 1), true, nil
	}
	if w := request("analyst", `{"question":"Сколько обращений?"}`); w.Code != 502 {
		t.Fatal(w.Code)
	}
}

func TestAnalyticsOpenFilterIncludesNewAndInProgress(t *testing.T) {
	db := replyTestDB(t)
	ctx := security.WithPrincipal(context.Background(), security.Principal{ID: "reader", TenantID: "open-filter", Role: "analyst"})
	if _, err := db.Exec(ctx, `INSERT INTO tickets(tenant_id,raw_text,status) VALUES('open-filter','new sample','new'),('open-filter','active sample','assigned_to_operator'),('open-filter','closed sample','closed')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `UPDATE tickets SET operator_reply='Взято в работу' WHERE tenant_id='open-filter' AND raw_text='active sample'`); err != nil {
		t.Fatal(err)
	}
	h := NewTicketsHandler(db, nil, nil)
	w := httptest.NewRecorder()
	h.Analytics(w, httptest.NewRequest("GET", "/api/analytics/explore?status=open", nil).WithContext(ctx))
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	var report AnalyticsReport
	if json.Unmarshal(w.Body.Bytes(), &report) != nil || *report.Metrics["total"].Value != 2 || *report.Metrics["new"].Value != 1 || *report.Metrics["active"].Value != 2 {
		t.Fatal("wrong open cohort", w.Body.String())
	}
}
