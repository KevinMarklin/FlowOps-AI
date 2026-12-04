package handlers

import (
	"context"
	"encoding/json"
	"flowops-ai/internal/analyzer"
	"flowops-ai/internal/knowledge"
	"flowops-ai/internal/security"
	"flowops-ai/internal/shadow"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func shadowRequest(h *TicketsHandler, role, tenant, action string, id int64, input any) *httptest.ResponseRecorder {
	body, _ := json.Marshal(input)
	method := "GET"
	if action == "settings-put" {
		method = "PUT"
	} else if action == "import" || action == "review" {
		method = "POST"
	}
	r := httptest.NewRequest(method, "/api/optimization/shadow", strings.NewReader(string(body)))
	r.SetPathValue("item", strconv.FormatInt(id, 10))
	r = r.WithContext(security.WithPrincipal(context.Background(), security.Principal{ID: "owner", TenantID: tenant, Role: role}))
	w := httptest.NewRecorder()
	switch action {
	case "settings", "settings-put":
		h.ShadowSettings(w, r)
	case "import":
		h.ImportShadow(w, r)
	case "review":
		h.ReviewShadow(w, r)
	case "report":
		h.ShadowReport(w, r)
	case "items":
		h.ShadowItems(w, r)
	}
	return w
}

func TestShadowPrivacyAndConcurrentQuota(t *testing.T) {
	t.Setenv("FLOWOPS_AI_PROVIDERS", "")
	t.Setenv("FLOWOPS_AI_ALLOW_SENSITIVE", "true")
	db := replyTestDB(t)
	base, err := knowledge.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := &TicketsHandler{db: db, analyzer: analyzer.New(base)}
	ctx := context.Background()
	cfg := shadow.DefaultConfig()
	cfg.Enabled = true
	cfg.AllowExternal = true
	cfg.DailyLimit = 1
	if w := shadowRequest(h, "admin", "default", "settings-put", 0, map[string]any{"config": cfg, "revision": 0}); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	input := map[string]any{"source": "crm", "items": []map[string]string{{"id": "private", "text": "Не работает VPN. Моя почта ivan@example.com"}, {"id": "other", "text": "Нужна помощь"}}}
	if w := shadowRequest(h, "admin", "default", "import", 0, input); w.Code != 202 {
		t.Fatal(w.Body.String())
	}
	// Keep the privacy example first without relying on equal timestamp ordering.
	if _, err = db.Exec(ctx, `UPDATE ai_shadow_items SET created_at=NOW()-INTERVAL '1 minute' WHERE source_key='private'`); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for n := 0; n < 3; n++ {
		wg.Add(1)
		go func() { defer wg.Done(); h.processShadow(ctx) }()
	}
	wg.Wait()
	var count int
	db.QueryRow(ctx, `SELECT COUNT(*) FROM ai_shadow_items WHERE state='completed'`).Scan(&count)
	if count != 1 {
		t.Fatal("concurrent workers exceeded daily quota", count)
	}
	var raw []byte
	if db.QueryRow(ctx, `SELECT prediction FROM ai_shadow_items WHERE source_key='private'`).Scan(&raw) != nil {
		t.Fatal("missing private prediction")
	}
	var p shadow.Prediction
	if json.Unmarshal(raw, &p) != nil || p.Mode != "local_privacy" || p.Usage.Requests != 0 {
		t.Fatal("PII escaped local mode", string(raw))
	}
	w := shadowRequest(h, "admin", "default", "items", 0, nil)
	if strings.Contains(w.Body.String(), "ivan@example.com") {
		t.Fatal("PII exposed in preview")
	}
	w = shadowRequest(h, "admin", "default", "report", 0, nil)
	if strings.Contains(w.Body.String(), "ivan@example.com") {
		t.Fatal("PII exposed in aggregate report")
	}
}
func TestShadowAnalysisAndHumanReviewNeverModifyWorkingTickets(t *testing.T) {
	db := replyTestDB(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "vpn.md"), []byte("---\ndepartment: IT\nkeywords: vpn, 809\n---\n# VPN\nПроверьте сеть и перезапустите VPN."), 0600); err != nil {
		t.Fatal(err)
	}
	base, err := knowledge.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	h := &TicketsHandler{db: db, analyzer: analyzer.New(base)}
	ctx := context.Background()
	var ticket int
	if err = db.QueryRow(ctx, `INSERT INTO tickets(raw_text,department,priority,status) VALUES('Рабочее обращение','HR','low','new') RETURNING id`).Scan(&ticket); err != nil {
		t.Fatal(err)
	}
	var before string
	if db.QueryRow(ctx, `SELECT row_to_json(t)::text FROM tickets t WHERE id=$1`, ticket).Scan(&before) != nil {
		t.Fatal("snapshot failed")
	}
	cfg := shadow.DefaultConfig()
	cfg.Enabled = true
	cfg.AssumedMinutes = 12
	cfg.HourlyRate = 600
	if w := shadowRequest(h, "employee", "default", "settings-put", 0, map[string]any{"config": cfg, "revision": 0}); w.Code != 403 {
		t.Fatal("employee enabled mode", w.Code)
	}
	if w := shadowRequest(h, "admin", "default", "settings-put", 0, map[string]any{"config": cfg, "revision": 0}); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	input := map[string]any{"source": "crm", "items": []map[string]string{{"id": "one", "text": "Не работает VPN, ошибка 809"}}}
	if w := shadowRequest(h, "admin", "default", "import", 0, input); w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := shadowRequest(h, "admin", "default", "import", 0, input); w.Code != 202 || !strings.Contains(w.Body.String(), `"duplicates":1`) {
		t.Fatal("repeat duplicated observation", w.Body.String())
	}
	changed := map[string]any{"source": "crm", "items": []map[string]string{{"id": "one", "text": "Другой запрос"}}}
	if w := shadowRequest(h, "admin", "default", "import", 0, changed); w.Code != 409 {
		t.Fatal("source snapshot overwritten", w.Code)
	}
	h.processShadow(ctx)
	var id int64
	var state string
	var prediction []byte
	if db.QueryRow(ctx, `SELECT id,state,prediction FROM ai_shadow_items WHERE tenant_id='default'`).Scan(&id, &state, &prediction) != nil || state != "completed" {
		t.Fatal("analysis incomplete", state)
	}
	var p shadow.Prediction
	if json.Unmarshal(prediction, &p) != nil || p.Department != "IT" || p.Source != "vpn.md" || p.Usage.Requests != 0 || p.Mode != "local" {
		t.Fatal("wrong prediction", string(prediction))
	}
	if w := shadowRequest(h, "admin", "other", "items", 0, nil); w.Code != 200 || strings.Contains(w.Body.String(), "ошибка 809") {
		t.Fatal("cross-tenant observation leak")
	}
	positive := true
	review := map[string]any{"revision": 0, "review": shadow.Review{Department: "IT", Priority: "low", AnswerAcceptable: &positive}}
	if w := shadowRequest(h, "admin", "other", "review", id, review); w.Code != 409 {
		t.Fatal("cross-tenant review", w.Code)
	}
	if w := shadowRequest(h, "admin", "default", "review", id, review); w.Code != 200 {
		t.Fatal("review failed", w.Body.String())
	}
	if w := shadowRequest(h, "admin", "default", "review", id, review); w.Code != 409 {
		t.Fatal("stale review overwrote decision")
	}
	w := shadowRequest(h, "admin", "default", "report", 0, nil)
	var report struct {
		Report shadow.Report `json:"report"`
	}
	if json.Unmarshal(w.Body.Bytes(), &report) != nil || report.Report.Summary.Department.Matched != 1 || report.Report.Summary.Priority.Matched != 0 || report.Report.PotentialHours == nil || *report.Report.PotentialHours != .2 || report.Report.ActualSavingsProven {
		t.Fatal("wrong report", w.Body.String())
	}
	var after string
	db.QueryRow(ctx, `SELECT row_to_json(t)::text FROM tickets t WHERE id=$1`, ticket).Scan(&after)
	if before != after {
		t.Fatal("Shadow modified a working ticket")
	}
	var count int
	db.QueryRow(ctx, `SELECT COUNT(*) FROM tickets`).Scan(&count)
	if count != 1 {
		t.Fatal("Shadow created tickets")
	}
	db.QueryRow(ctx, `SELECT COUNT(*) FROM ticket_messages`).Scan(&count)
	if count != 0 {
		t.Fatal("Shadow sent messages")
	}
	db.QueryRow(ctx, `SELECT COUNT(*) FROM ticket_deliveries`).Scan(&count)
	if count != 0 {
		t.Fatal("Shadow queued delivery")
	}
}
func TestShadowCaptureStartsAtEnableAndStopsWhenDisabled(t *testing.T) {
	db := replyTestDB(t)
	h := &TicketsHandler{db: db}
	ctx := context.Background()
	if _, err := db.Exec(ctx, `INSERT INTO tickets(tenant_id,raw_text,created_at) VALUES('default','Старый тикет',NOW()-INTERVAL '1 day')`); err != nil {
		t.Fatal(err)
	}
	cfg := shadow.DefaultConfig()
	cfg.Enabled = true
	cfg.CaptureTickets = true
	if w := shadowRequest(h, "admin", "default", "settings-put", 0, map[string]any{"config": cfg, "revision": 0}); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	if _, err := db.Exec(ctx, `INSERT INTO tickets(tenant_id,raw_text) VALUES('default','Новый тикет'),('other','Чужой тикет')`); err != nil {
		t.Fatal(err)
	}

	if err := h.captureShadowTenant(ctx, "default"); err != nil {
		t.Fatal(err)
	}
	if err := h.captureShadowTenant(ctx, "default"); err != nil {
		t.Fatal(err)
	}
	var count int
	var text string
	if db.QueryRow(ctx, `SELECT COUNT(*),MIN(raw_text) FROM ai_shadow_items`).Scan(&count, &text) != nil || count != 1 || text != "Новый тикет" {
		t.Fatal("capture crossed enable boundary, duplicated or leaked", count, text)
	}
	cfg.Enabled = false
	if w := shadowRequest(h, "admin", "default", "settings-put", 0, map[string]any{"config": cfg, "revision": 1}); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	if _, err := db.Exec(ctx, `INSERT INTO tickets(tenant_id,raw_text) VALUES('default','После остановки')`); err != nil {
		t.Fatal(err)
	}
	if err := h.captureShadowTenant(ctx, "default"); err != nil {
		t.Fatal(err)
	}
	db.QueryRow(ctx, `SELECT COUNT(*) FROM ai_shadow_items`).Scan(&count)
	if count != 1 {
		t.Fatal("disabled mode captured data")
	}
	if w := shadowRequest(h, "admin", "default", "settings-put", 0, map[string]any{"config": cfg, "revision": 1}); w.Code != 409 {
		t.Fatal("stale settings accepted")
	}
}
func TestShadowDailyLimitAndExpiredJobsFailClosed(t *testing.T) {
	db := replyTestDB(t)
	base, err := knowledge.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := &TicketsHandler{db: db, analyzer: analyzer.New(base)}
	ctx := context.Background()
	cfg := shadow.DefaultConfig()
	cfg.Enabled = true
	cfg.DailyLimit = 1
	if w := shadowRequest(h, "admin", "default", "settings-put", 0, map[string]any{"config": cfg, "revision": 0}); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	input := map[string]any{"source": "crm", "items": []map[string]string{{"id": "one", "text": "Нужна помощь"}, {"id": "two", "text": "Другой запрос"}}}
	if w := shadowRequest(h, "admin", "default", "import", 0, input); w.Code != 202 {
		t.Fatal(w.Body.String())
	}
	h.processShadow(ctx)
	h.processShadow(ctx)
	var completed, queued int
	db.QueryRow(ctx, `SELECT COUNT(*) FILTER(WHERE state='completed'),COUNT(*) FILTER(WHERE state='queued') FROM ai_shadow_items`).Scan(&completed, &queued)
	if completed != 1 || queued != 1 {
		t.Fatal("daily limit ignored", completed, queued)
	}
	if _, err := db.Exec(ctx, `UPDATE ai_shadow_items SET state='running',expires_at=NOW()-INTERVAL '1 minute' WHERE state='queued'`); err != nil {
		t.Fatal(err)
	}
	h.processShadow(ctx)
	var failed int
	db.QueryRow(ctx, `SELECT COUNT(*) FROM ai_shadow_items WHERE state='failed'`).Scan(&failed)
	if failed != 1 {
		t.Fatal("expired job repeated or left active")
	}
}
