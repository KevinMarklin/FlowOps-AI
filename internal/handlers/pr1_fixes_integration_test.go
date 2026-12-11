package handlers

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"flowops-ai/internal/analyzer"
	"flowops-ai/internal/channels"
	"flowops-ai/internal/intake"
	"flowops-ai/internal/knowledge"
	"flowops-ai/internal/models"
	"flowops-ai/internal/onec"
	"flowops-ai/internal/security"
	"flowops-ai/internal/settings"
)

func TestDemoRoleSwitcherGatedByEnvAndDomain(t *testing.T) {
	db := replyTestDB(t)
	ctx := context.Background()
	tenant := "demo-switch-test"
	if _, err := db.Exec(ctx, `INSERT INTO workspaces(tenant_id,name,token_prefix,token_hash) VALUES($1,'Demo Org','x','demo-switch-hash')`, tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO workspace_members(id,tenant_id,display_name,email,role,token_hash,is_active) VALUES
		('demo-op',$1,'Оператор Демо','operator@fa.demo','operator','hash-demo-op',TRUE),
		('real-op',$1,'Обычный Пользователь','real@example.org','operator','hash-real-op',TRUE)`, tenant); err != nil {
		t.Fatal(err)
	}

	pw := security.NewPasswordHandler(db)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/demo/accounts", pw.DemoAccounts)
	mux.HandleFunc("POST /api/v1/demo/switch", pw.DemoSwitch)
	handler := security.ProtectOperatorTenants(mux, db)

	// Disabled by default -> 403.
	t.Setenv("FLOWOPS_DEMO_MODE", "")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest("POST", "/api/v1/demo/switch", strings.NewReader(`{"email":"operator@fa.demo"}`)))
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when FLOWOPS_DEMO_MODE unset, got %d %s", w.Code, w.Body.String())
	}
	t.Setenv("FLOWOPS_DEMO_MODE", "false")
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/demo/accounts", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"enabled":false`) {
		t.Fatalf("expected enabled=false when FLOWOPS_DEMO_MODE=false, got %d %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest("POST", "/api/v1/demo/switch", strings.NewReader(`{"email":"operator@fa.demo"}`)))
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on switch when FLOWOPS_DEMO_MODE=false, got %d %s", w.Code, w.Body.String())
	}

	// Enabled -> lists .demo accounts and issues real session + CSRF cookies.
	t.Setenv("FLOWOPS_DEMO_MODE", "true")
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/demo/accounts", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "operator@fa.demo") || strings.Contains(w.Body.String(), "real@example.org") {
		t.Fatalf("unexpected demo accounts response: %d %s", w.Code, w.Body.String())
	}

	// Non-.demo account is rejected even in demo mode.
	nonDemoReq := httptest.NewRequest("POST", "/api/v1/demo/switch", strings.NewReader(`{"email":"real@example.org"}`))
	nonDemoReq.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, nonDemoReq)
	if w.Code != http.StatusBadRequest && w.Code != http.StatusForbidden {
		t.Fatalf("non-.demo account allowed in demo switch: %d %s", w.Code, w.Body.String())
	}

	// Valid .demo switch succeeds with flowops_session + flowops_csrf cookies.
	demoReq := httptest.NewRequest("POST", "/api/v1/demo/switch", strings.NewReader(`{"email":"operator@fa.demo"}`))
	demoReq.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, demoReq)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"user"`) {
		t.Fatalf("demo switch failed: %d %s", w.Code, w.Body.String())
	}
	var hasSession, hasCSRF bool
	for _, c := range w.Result().Cookies() {
		if c.Name == "flowops_session" && c.Value != "" {
			hasSession = true
		}
		if c.Name == "flowops_csrf" && c.Value != "" {
			hasCSRF = true
		}
	}
	if !hasSession || !hasCSRF {
		t.Fatalf("demo switch missing cookies: session=%v csrf=%v", hasSession, hasCSRF)
	}
}

func TestTicketOneCContextEndpoint(t *testing.T) {
	db := replyTestDB(t)
	ctx := context.Background()
	tenant := "onec-ctx-test"
	if _, err := db.Exec(ctx, `INSERT INTO workspaces(tenant_id,name,token_prefix,token_hash) VALUES($1,'1C Org','x','onec-ctx-hash')`, tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO workspace_members(id,tenant_id,display_name,email,role,token_hash,is_active) VALUES
		('op-1c',$1,'Оператор','op@fa.local','operator','hash-op-1c',TRUE),
		('emp-1c',$1,'Петров Пётр','petrov@fa.local','employee','hash-emp-1c',TRUE)`, tenant); err != nil {
		t.Fatal(err)
	}
	var ticketID int
	if err := db.QueryRow(ctx, `INSERT INTO tickets(tenant_id,requester_id,user_email,channel,raw_text,department,priority,status) VALUES($1,'emp-1c','petrov@fa.local','web','Нужен доступ','IT','medium','assigned_to_operator') RETURNING id`, tenant).Scan(&ticketID); err != nil {
		t.Fatal(err)
	}

	base, _ := knowledge.Load(t.TempDir())
	h := NewTicketsHandler(db, slog.New(slog.NewTextHandler(io.Discard, nil)), analyzer.New(base))
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/tickets/{id}/onec-context", h.TicketOneCContext)

	opPrincipal := security.Principal{ID: "op-1c", TenantID: tenant, Role: "operator", Email: "op@fa.local"}
	empPrincipal := security.Principal{ID: "emp-1c", TenantID: tenant, Role: "employee", Email: "petrov@fa.local"}

	// Employee cannot access operator 1C context -> 403.
	req := httptest.NewRequest("GET", "/api/tickets/"+strconv.Itoa(ticketID)+"/onec-context", nil).WithContext(security.WithPrincipal(ctx, empPrincipal))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("employee accessed 1C context: %d", w.Code)
	}

	// Unconfigured workspace -> 200 {"configured":false,"found":false}.
	req = httptest.NewRequest("GET", "/api/tickets/"+strconv.Itoa(ticketID)+"/onec-context", nil).WithContext(security.WithPrincipal(ctx, opPrincipal))
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"configured":false`) || !strings.Contains(w.Body.String(), `"found":false`) {
		t.Fatalf("unexpected unconfigured 1C response: %d %s", w.Code, w.Body.String())
	}

	// Configure mock 1C OData server returning employee record.
	var failUpstream atomic.Bool
	mock1C := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failUpstream.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"value": []map[string]any{
				{
					"Description": "Петров Пётр Петрович",
					"Email":       "petrov@fa.local",
					"Department":  "ИТ-департамент",
					"Position":    "Инженер",
					"Code":        "ТН-00421",
					"Building":    "Корпус 4, ауд. 210",
				},
			},
		})
	}))
	defer mock1C.Close()

	secretKey := base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))
	t.Setenv("FLOWOPS_1C_ALLOWED_URLS", mock1C.URL)
	t.Setenv("FLOWOPS_1C_SECRET_KEY", secretKey)
	cfgJSON, _ := json.Marshal(onec.Config{Mode: "odata", BaseURL: mock1C.URL, Auth: "none"})
	if _, err := db.Exec(ctx, `INSERT INTO onec_connections(tenant_id,config,secret_ciphertext) VALUES($1,$2,'')`, tenant, cfgJSON); err != nil {
		t.Fatal(err)
	}

	req = httptest.NewRequest("GET", "/api/tickets/"+strconv.Itoa(ticketID)+"/onec-context", nil).WithContext(security.WithPrincipal(ctx, opPrincipal))
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"found":true`) || !strings.Contains(w.Body.String(), "ТН-00421") {
		t.Fatalf("expected 1C employee match, got %d %s", w.Code, w.Body.String())
	}

	// Upstream failure degrades gracefully without 5xx.
	failUpstream.Store(true)
	req = httptest.NewRequest("GET", "/api/tickets/"+strconv.Itoa(ticketID)+"/onec-context", nil).WithContext(security.WithPrincipal(ctx, opPrincipal))
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"configured":true`) || !strings.Contains(w.Body.String(), `"found":false`) {
		t.Fatalf("expected graceful degradation on 1C error, got %d %s", w.Code, w.Body.String())
	}
}

func TestExternalIngestFeedbackAndSameOriginWidgetConfig(t *testing.T) {
	db := replyTestDB(t)
	ctx := context.Background()
	tenant := "auth-edge-test"
	if _, err := db.Exec(ctx, `INSERT INTO workspaces(tenant_id,name,token_prefix,token_hash) VALUES($1,'Edge Org','x','auth-edge-hash')`, tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO app_settings(tenant_id,id,widget_title,widget_color,widget_greeting) VALUES($1,TRUE,'Помощь','#0b5367','Здравствуйте!')`, tenant); err != nil {
		t.Fatal(err)
	}
	rawIngestKey := "flw_ingest_test_key_1234567890abcdef"
	ingestSum := sha256.Sum256([]byte(rawIngestKey))
	if _, err := db.Exec(ctx, `INSERT INTO api_keys(tenant_id,name,key_prefix,key_hash,scope,allowed_origin,is_active) VALUES($1,'API','flw_ingest_t',$2,'ingest','',TRUE)`, tenant, hex.EncodeToString(ingestSum[:])); err != nil {
		t.Fatal(err)
	}
	rawWidgetKey := "flw_widget_test_key_1234567890abcdef"
	widgetSum := sha256.Sum256([]byte(rawWidgetKey))
	if _, err := db.Exec(ctx, `INSERT INTO api_keys(tenant_id,name,key_prefix,key_hash,scope,allowed_origin,is_active) VALUES($1,'Widget','flw_widget_t',$2,'widget','https://portal.example.org',TRUE)`, tenant, hex.EncodeToString(widgetSum[:])); err != nil {
		t.Fatal(err)
	}
	var ticketID int
	if err := db.QueryRow(ctx, `INSERT INTO tickets(tenant_id,user_email,channel,raw_text,department,priority,rag_answer,status) VALUES($1,'ext@example.org','api','Как сбросить пароль','IT','medium','Откройте портал сброса.','awaiting_confirmation') RETURNING id`, tenant).Scan(&ticketID); err != nil {
		t.Fatal(err)
	}

	base, _ := knowledge.Load(t.TempDir())
	th := NewTicketsHandler(db, slog.New(slog.NewTextHandler(io.Discard, nil)), analyzer.New(base))
	ih := NewIntegrationsHandler(db)
	mux := http.NewServeMux()
	mux.Handle("POST /api/tickets/{id}/feedback", security.ProtectIngestWithKeys(http.HandlerFunc(th.Feedback), "", db))
	mux.HandleFunc("GET /api/v1/widget/config", ih.WidgetConfig)
	handler := security.ProtectOperatorTenants(mux, db)

	// External ingest API key without Origin succeeds on feedback.
	req := httptest.NewRequest("POST", "/api/tickets/"+strconv.Itoa(ticketID)+"/feedback", strings.NewReader(`{"resolved":true}`))
	req.Header.Set("Authorization", "Bearer "+rawIngestKey)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"auto_resolved"`) {
		t.Fatalf("external ingest key failed on feedback: %d %s", w.Code, w.Body.String())
	}

	// Same-origin GET /api/v1/widget/config with empty Origin + matching Referer succeeds.
	wReq := httptest.NewRequest("GET", "https://portal.example.org/api/v1/widget/config", nil)
	wReq.Host = "portal.example.org"
	wReq.Header.Set("Authorization", "Bearer "+rawWidgetKey)
	wReq.Header.Set("Referer", "https://portal.example.org/support")
	w2 := httptest.NewRecorder()
	handler.ServeHTTP(w2, wReq)
	if w2.Code != 200 || !strings.Contains(w2.Body.String(), `#0b5367`) {
		t.Fatalf("same-origin widget config without Origin failed: %d %s", w2.Code, w2.Body.String())
	}

	// Mismatched Referer still rejected.
	badReq := httptest.NewRequest("GET", "https://portal.example.org/api/v1/widget/config", nil)
	badReq.Host = "portal.example.org"
	badReq.Header.Set("Authorization", "Bearer "+rawWidgetKey)
	badReq.Header.Set("Referer", "https://evil.example.org/phish")
	w3 := httptest.NewRecorder()
	handler.ServeHTTP(w3, badReq)
	if w3.Code != 401 {
		t.Fatalf("mismatched Referer accepted on widget config: %d", w3.Code)
	}
}

func TestCopilotReadOnlyAndSemanticOptimizationSkipIneligible(t *testing.T) {
	db := replyTestDB(t)
	ctx := context.Background()
	tenant := "policy-edge-test"
	if _, err := db.Exec(ctx, `INSERT INTO workspaces(tenant_id,name,token_prefix,token_hash) VALUES($1,'Policy Org','x','policy-edge-hash')`, tenant); err != nil {
		t.Fatal(err)
	}
	var sensitiveID, normalID int
	if err := db.QueryRow(ctx, `INSERT INTO tickets(tenant_id,user_email,channel,raw_text,department,priority,status) VALUES($1,'u@example.org','web','Вопрос по зарплате и премии','HR','medium','assigned_to_operator') RETURNING id`, tenant).Scan(&sensitiveID); err != nil {
		t.Fatal(err)
	}
	for _, msg := range []string{
		"Не работает принтер в кабинете 5",
		"Не печатает принтер на третьем этаже",
		"Закончился тонер в принтере кабинета 12",
	} {
		if err := db.QueryRow(ctx, `INSERT INTO tickets(tenant_id,user_email,channel,raw_text,department,priority,status) VALUES($1,'u@example.org','web',$2,'Facilities','medium','assigned_to_operator') RETURNING id`, tenant, msg).Scan(&normalID); err != nil {
			t.Fatal(err)
		}
	}

	t.Setenv("FLOWOPS_AI_ALLOW_SENSITIVE", "false")
	base, _ := knowledge.Load(t.TempDir())
	h := NewTicketsHandler(db, slog.New(slog.NewTextHandler(io.Discard, nil)), analyzer.New(base))
	h.structuredGenerator = func(_ context.Context, _, text string) (string, bool, error) {
		if strings.Contains(text, "зарплат") {
			t.Fatal("sensitive ticket leaked into semantic optimization batch")
		}
		return `{"opportunities":[]}`, true, nil
	}

	adminPrincipal := security.Principal{ID: "owner", TenantID: tenant, Role: "admin", Owner: true}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/tickets/{id}/copilot", h.Copilot)
	mux.HandleFunc("POST /api/optimization/semantic", h.SemanticOpportunities)

	// GET copilot MUST NOT return 400 on a sensitive ticket.
	req := httptest.NewRequest("GET", "/api/tickets/"+strconv.Itoa(sensitiveID)+"/copilot", nil).WithContext(security.WithPrincipal(ctx, adminPrincipal))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("GET /copilot blocked read-only lookup on sensitive ticket: %d %s", w.Code, w.Body.String())
	}

	// POST /api/optimization/semantic skips sensitive ticket and succeeds for batch.
	req2 := httptest.NewRequest("POST", "/api/optimization/semantic", strings.NewReader(`{}`)).WithContext(security.WithPrincipal(ctx, adminPrincipal))
	w2 := httptest.NewRecorder()
	mux.ServeHTTP(w2, req2)
	if w2.Code != 200 {
		t.Fatalf("semantic optimization aborted batch on sensitive ticket: %d %s", w2.Code, w2.Body.String())
	}
}

func TestRequesterMessageAllowsQuestionMarkAndCachesTerminalFallback(t *testing.T) {
	db := replyTestDB(t)
	ctx := context.Background()
	tenant := "req-msg-test"
	if _, err := db.Exec(ctx, `INSERT INTO workspaces(tenant_id,name,token_prefix,token_hash) VALUES($1,'ReqMsg Org','x','req-msg-hash')`, tenant); err != nil {
		t.Fatal(err)
	}
	rawText := "Как оформить справку?\n\nУточнения заявителя:\n- Для какой цели нужна справка?: Для банка"
	var ticket1, ticket2 int
	if err := db.QueryRow(ctx, `INSERT INTO tickets(tenant_id,user_email,channel,raw_text,department,priority,status) VALUES($1,'u@example.org','web',$2,'General','medium','new') RETURNING id`, tenant, rawText).Scan(&ticket1); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(ctx, `INSERT INTO tickets(tenant_id,user_email,channel,raw_text,department,priority,status) VALUES($1,'u@example.org','web',$2,'General','medium','new') RETURNING id`, tenant, rawText).Scan(&ticket2); err != nil {
		t.Fatal(err)
	}

	base, _ := knowledge.Load(t.TempDir())
	h := NewTicketsHandler(db, slog.New(slog.NewTextHandler(io.Discard, nil)), analyzer.New(base))
	tCtx := security.WithTenantID(ctx, tenant)

	// 1) Message containing '?' is accepted cleanly.
	h.structuredGenerator = func(context.Context, string, string) (string, bool, error) {
		return `{"message":"Подскажите, пожалуйста, как оформить справку для банка?"}`, true, nil
	}
	composed := h.requesterMessage(tCtx, models.Ticket{ID: ticket1, RawText: rawText})
	if !strings.Contains(composed, "для банка?") {
		t.Fatalf("expected composed message with '?' to be accepted, got %q", composed)
	}

	// 2) Failed/invalid generation persists terminal fallback version so polls don't hammer LLM.
	var calls atomic.Int32
	h.structuredGenerator = func(context.Context, string, string) (string, bool, error) {
		calls.Add(1)
		return `not-valid-json`, true, nil
	}
	_ = h.requesterMessage(tCtx, models.Ticket{ID: ticket2, RawText: rawText})
	_ = h.requesterMessage(tCtx, models.Ticket{ID: ticket2, RawText: rawText})
	if calls.Load() != 1 {
		t.Fatalf("expected terminal fallback to stop retries after 1 attempt, got %d calls", calls.Load())
	}
}

func TestConversationClarificationBudgetAndIntakePreviewSubmitFlow(t *testing.T) {
	db := replyTestDB(t)
	ctx := context.Background()
	tenant := "clarify-flow-test"
	if _, err := db.Exec(ctx, `INSERT INTO workspaces(tenant_id,name,token_prefix,token_hash) VALUES($1,'Clarify Org','x','clarify-flow-hash')`, tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO app_settings(tenant_id,id,platform_config) VALUES($1,TRUE,'{"ai":{"clarification_limit":1}}')`, tenant); err != nil {
		t.Fatal(err)
	}
	base, _ := knowledge.Load(t.TempDir())
	h := NewTicketsHandler(db, slog.New(slog.NewTextHandler(io.Discard, nil)), analyzer.New(base))
	var qNum atomic.Int32
	h.structuredGenerator = func(context.Context, string, string) (string, bool, error) {
		n := qNum.Add(1)
		return `{"ready":false,"fields":[{"label":"Уточняющий вопрос №` + strconv.Itoa(int(n)) + `?","hint":""}]}`, true, nil
	}
	emp := security.Principal{ID: "emp-c", TenantID: tenant, Role: "employee", Email: "emp@example.org"}
	pCtx := security.WithPrincipal(ctx, emp)

	// Preview -> answer returned question -> POST /api/tickets succeeds without 400 loop.
	prevReq := httptest.NewRequest("POST", "/api/v1/intake/preview", strings.NewReader(`{"message":"Нужна выписка из приказа"}`)).WithContext(pCtx)
	pw := httptest.NewRecorder()
	h.IntakePreview(pw, prevReq)
	var plan intake.Plan
	if pw.Code != 200 || json.Unmarshal(pw.Body.Bytes(), &plan) != nil || len(plan.Fields) != 1 {
		t.Fatalf("preview failed: %d %s", pw.Code, pw.Body.String())
	}
	createBody, _ := json.Marshal(models.CreateTicketRequest{
		RawText: "Нужна выписка из приказа",
		Intake: &intake.Details{
			Answers: []intake.Answer{{Key: plan.Fields[0].Key, Question: plan.Fields[0].Label, Answer: "За 2025 год"}},
		},
	})
	cw := httptest.NewRecorder()
	h.Create(cw, httptest.NewRequest("POST", "/api/tickets", strings.NewReader(string(createBody))).WithContext(pCtx))
	if cw.Code != 201 {
		t.Fatalf("create failed after answering preview: %d %s", cw.Code, cw.Body.String())
	}

	// Conversation clarification budget: limit=1 means 1 prior assistant clarification turn caps further questions.
	prevTicket := models.Ticket{
		ID:      1,
		RawText: "Нужна помощь с доступом",
		Messages: []models.TicketMessage{
			{ID: 1, Role: "employee", Body: "Нужна помощь с доступом"},
			{ID: 2, Role: "assistant", Body: "Какой именно сервис не открывается?"},
		},
	}
	ans, isQ, _ := h.prepareDialogueAnswer(pCtx, prevTicket, "Не открывается портал")
	if ans != nil || isQ {
		t.Fatalf("clarification budget cap ignored: ans=%v isQ=%v", ans, isQ)
	}

	// Explicit ClarificationLimit: 0 disables clarifications cleanly.
	if _, err := db.Exec(ctx, `UPDATE app_settings SET platform_config='{"ai":{"clarification_limit":0}}' WHERE tenant_id=$1`, tenant); err != nil {
		t.Fatal(err)
	}
	zeroPlan := h.IntakePlan(pCtx, "Нужна справка", intake.Details{})
	if !zeroPlan.Ready || zeroPlan.Source != "disabled" {
		t.Fatalf("explicit ClarificationLimit=0 did not disable clarifications: %+v", zeroPlan)
	}
}

func TestOmnichannelClosureEmailThreadingAndAITrace(t *testing.T) {
	db := replyTestDB(t)
	ctx := context.Background()
	tenant := "omni-trace-test"
	if _, err := db.Exec(ctx, `INSERT INTO workspaces(tenant_id,name,token_prefix,token_hash) VALUES($1,'Omni Org','x','omni-trace-hash')`, tenant); err != nil {
		t.Fatal(err)
	}
	// Configure an org ticket form with a REQUIRED web field.
	formDef := `{"fields":[{"id":"room","label":"Аудитория","type":"text","required":true}],"statuses":[],"categories":[],"types":[],"priorities":[],"tags":[]}`
	if _, err := db.Exec(ctx, `INSERT INTO organization_ticket_forms(tenant_id,revision,definition) VALUES($1,1,$2::jsonb)`, tenant, formDef); err != nil {
		t.Fatal(err)
	}
	base, _ := knowledge.Load(t.TempDir())
	if _, err := base.Add("IT", "Подключение к Wi-Fi", []string{"wifi", "wi-fi"}, "1. Выберите сеть EduRoam.\n2. Войдите под корпоративной почтой."); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FLOWOPS_AI_PROVIDERS", "")
	h := NewTicketsHandler(db, slog.New(slog.NewTextHandler(io.Discard, nil)), analyzer.New(base))
	tCtx := security.WithTenantID(ctx, tenant)

	// Create email ticket via IngestMessage -> must strip required web fields and save ai_trace.
	res, err := h.IngestMessage(tCtx, models.IngestRequest{
		Channel:        "email",
		Sender:         "student@fa.local",
		Subject:        "Проблема с Wi-Fi",
		Message:        "Не подключается Wi-Fi в корпусе",
		IdempotencyKey: "mail-thread-1",
	})
	if err != nil || res.TicketID <= 0 {
		t.Fatalf("email ingest failed: %v", err)
	}

	// Email reply referencing the same ticket ID appends to existing dialogue (no duplicate ticket).
	res2, err := h.IngestMessage(tCtx, models.IngestRequest{
		Channel:         "email",
		Sender:          "student@fa.local",
		Subject:         "Re: [Заявка #" + strconv.Itoa(res.TicketID) + "] Проблема с Wi-Fi",
		Message:         "Инструкция не помогла, ошибка сертификата",
		IdempotencyKey:  "mail-thread-2",
		ReplyToTicketID: res.TicketID,
	})
	if err != nil || res2.TicketID != res.TicketID {
		t.Fatalf("email reply created duplicate ticket instead of threading: first=%d second=%d err=%v", res.TicketID, res2.TicketID, err)
	}

	// Operator can reply & close omnichannel ticket even though org form has required web fields.
	opCtx := security.WithPrincipal(ctx, security.Principal{ID: "owner", TenantID: tenant, Role: "admin", Owner: true})
	mux := http.NewServeMux()
	mux.HandleFunc("PATCH /api/tickets/{id}", h.Update)
	mux.HandleFunc("GET /api/tickets/{id}", h.Detail)
	mux.HandleFunc("GET /api/tickets", h.List)
	mux.HandleFunc("GET /api/tickets/{id}/messages", h.Messages)

	pw := httptest.NewRecorder()
	mux.ServeHTTP(pw, httptest.NewRequest("PATCH", "/api/tickets/"+strconv.Itoa(res.TicketID), strings.NewReader(`{"status":"closed","closure_reason":"solved"}`)).WithContext(opCtx))
	if pw.Code != 200 {
		t.Fatalf("omnichannel ticket closure blocked by required web form field: %d %s", pw.Code, pw.Body.String())
	}

	// Detail, List, and Messages all include ai_trace.
	for _, endpoint := range []string{"/api/tickets/" + strconv.Itoa(res.TicketID), "/api/tickets", "/api/tickets/" + strconv.Itoa(res.TicketID) + "/messages"} {
		rw := httptest.NewRecorder()
		mux.ServeHTTP(rw, httptest.NewRequest("GET", endpoint, nil).WithContext(opCtx))
		if rw.Code != 200 || !strings.Contains(rw.Body.String(), `"ai_trace"`) {
			t.Fatalf("expected ai_trace in %s: %d %s", endpoint, rw.Code, rw.Body.String())
		}
	}
}

func TestAuditScopeDelegatedAdminStatsChannelsWorkflowsAndWorkspaceDefaults(t *testing.T) {
	db := replyTestDB(t)
	ctx := context.Background()
	tenant := "p1-misc-test"
	if _, err := db.Exec(ctx, `INSERT INTO workspaces(tenant_id,name,token_prefix,token_hash) VALUES($1,'Misc Org','x','p1-misc-hash')`, tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO app_settings(tenant_id,id) VALUES($1,TRUE)`, tenant); err != nil {
		t.Fatal(err)
	}
	// Restricted-scope custom role member.
	if _, err := db.Exec(ctx, `INSERT INTO workspace_members(id,tenant_id,display_name,email,role,token_hash,is_active) VALUES
		('scoped-admin',$1,'Scoped Admin','sa@example.org','admin','hash-sa',TRUE),
		('ai-admin',$1,'AI Admin','ai@example.org','admin','hash-ai',TRUE),
		('op-wf',$1,'Op WF','opwf@example.org','operator','hash-opwf',TRUE),
		('analyst-wf',$1,'Analyst WF','anwf@example.org','analyst','hash-anwf',TRUE)`, tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO organization_access_roles(tenant_id,id,name,base_role,scope,permissions) VALUES
		($1,'dept-scope','Dept Admin','admin','units','["settings_manage"]'),
		($1,'ai-only','AI Only','admin','organization','["ai_configure"]')`, tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO organization_member_roles(tenant_id,member_id,role_id) VALUES
		($1,'scoped-admin','dept-scope'),
		($1,'ai-admin','ai-only')`, tenant); err != nil {
		t.Fatal(err)
	}

	base, _ := knowledge.Load(t.TempDir())
	th := NewTicketsHandler(db, slog.New(slog.NewTextHandler(io.Discard, nil)), analyzer.New(base))
	ih := NewIntegrationsHandler(db)
	ih.WithChannelValidator(func(context.Context, string, map[string]string) (string, string, map[string]string, error) {
		return "tg:999", "@demo_bot", map[string]string{"status": "connected"}, nil
	})
	wh := security.NewWorkspaceHandler(db)

	// 1) Restricted-scope role cannot read /api/audit.
	auditMux := http.NewServeMux()
	auditMux.HandleFunc("GET /api/audit", th.Audit)
	protected := security.ProtectOperatorTenants(auditMux, db)
	rawToken := "scoped-token-for-audit-test"
	sum := sha256.Sum256([]byte(rawToken))
	if _, err := db.Exec(ctx, `UPDATE workspace_members SET token_hash=$1 WHERE id='scoped-admin'`, hex.EncodeToString(sum[:])); err != nil {
		t.Fatal(err)
	}
	areq := httptest.NewRequest("GET", "/api/audit", nil)
	areq.Header.Set("Authorization", "Bearer "+rawToken)
	aw := httptest.NewRecorder()
	protected.ServeHTTP(aw, areq)
	if aw.Code != 403 {
		t.Fatalf("restricted-scope role accessed /api/audit: %d %s", aw.Code, aw.Body.String())
	}

	// 2) Delegated admin with ai_configure saves AI config even when nil vs empty slices differ on untouched sections.
	aiPerms := []string{"ai_configure"}
	aiPrincipal := security.Principal{ID: "ai-admin", TenantID: tenant, Role: "admin", Permissions: &aiPerms}
	cfg, err := settings.LoadPlatform(ctx, db, tenant)
	if err != nil {
		t.Fatal(err)
	}
	cfg.AI.DailyLimit = 150
	cfg.Calendar.Holidays = nil // nil vs []string{} in loaded default
	cfg.Economics.DepartmentRates = nil
	cfg.Process.Routing = []settings.RoutingRule{}
	cfgBody, _ := json.Marshal(cfg)
	pw := httptest.NewRecorder()
	ih.OrganizationConfig(pw, httptest.NewRequest("PUT", "/api/v1/settings/organization", strings.NewReader(string(cfgBody))).WithContext(security.WithPrincipal(ctx, aiPrincipal)))
	if pw.Code != 200 {
		t.Fatalf("delegated admin got false error on nil vs empty slice diff: %d %s", pw.Code, pw.Body.String())
	}

	// 3) Stats includes waiting_employee in open & active_by_department and reads TenantDispatcher channels.
	if _, err := db.Exec(ctx, `INSERT INTO tickets(tenant_id,user_email,channel,raw_text,department,priority,status) VALUES($1,'w@example.org','web','Ожидаем ответ','IT','medium','waiting_employee')`, tenant); err != nil {
		t.Fatal(err)
	}
	td := channels.NewTenantDispatcher(func(context.Context, string) (channels.Config, error) {
		return channels.Config{TelegramToken: "tg-enabled"}, nil
	})
	th.WithTenantDispatcher(td)
	sw := httptest.NewRecorder()
	th.Stats(sw, httptest.NewRequest("GET", "/api/stats", nil).WithContext(security.WithPrincipal(ctx, security.Principal{ID: "owner", TenantID: tenant, Role: "admin", Owner: true})))
	var stats struct {
		Open               int            `json:"open"`
		ActiveByDepartment map[string]int `json:"active_by_department"`
		ActiveChannels     []string       `json:"active_channels"`
	}
	if sw.Code != 200 || json.Unmarshal(sw.Body.Bytes(), &stats) != nil {
		t.Fatalf("stats failed: %d %s", sw.Code, sw.Body.String())
	}
	if stats.Open != 1 || stats.ActiveByDepartment["IT"] != 1 {
		t.Fatalf("waiting_employee excluded from open counts: %+v", stats)
	}
	if !strings.Contains(strings.Join(stats.ActiveChannels, ","), "Telegram") {
		t.Fatalf("expected TenantDispatcher channels in stats, got %+v", stats.ActiveChannels)
	}

	// 4) ChannelSettings rejects CRLF and encrypts saved secrets at rest.
	adminCtx := security.WithPrincipal(ctx, security.Principal{ID: "owner", TenantID: tenant, Role: "admin", Owner: true})
	t.Setenv("FLOWOPS_SECRET_KEY", "unit-test-secret-key-for-db-encryption!!")
	badCh := httptest.NewRecorder()
	ih.ChannelSettings(badCh, httptest.NewRequest("PUT", "/api/v1/settings/channels", strings.NewReader(`{"telegram_token":"123:abc\r\ninject"}`)).WithContext(adminCtx))
	if badCh.Code != 400 {
		t.Fatalf("channel settings accepted CRLF: %d", badCh.Code)
	}
	okCh := httptest.NewRecorder()
	ih.ChannelSettings(okCh, httptest.NewRequest("PUT", "/api/v1/settings/channels", strings.NewReader(`{"telegram_token":"123456:valid-secret-token"}`)).WithContext(adminCtx))
	if okCh.Code != 200 {
		t.Fatalf("channel save failed: %d %s", okCh.Code, okCh.Body.String())
	}
	var storedRaw string
	if err := db.QueryRow(ctx, `SELECT channel_config::text FROM app_settings WHERE tenant_id=$1 AND id=TRUE`, tenant).Scan(&storedRaw); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(storedRaw, "123456:valid-secret-token") || !strings.Contains(storedRaw, "enc:v1:") {
		t.Fatalf("expected channel token to be encrypted at rest, got %s", storedRaw)
	}

	// 5) Workflows: POST rejects revision>0, PUT rejects revision=0, analyst gets ticket_access=false, operator sees & completes unassigned task.
	wfMux := http.NewServeMux()
	wfMux.HandleFunc("POST /api/v1/workflows", th.WorkflowDefinitions)
	wfMux.HandleFunc("PUT /api/v1/workflows/{id}", th.WorkflowDefinitions)
	wfMux.HandleFunc("GET /api/v1/workflow-tasks", th.WorkflowTasks)
	wfMux.HandleFunc("POST /api/v1/workflow-tasks/{id}", th.WorkflowTasks)

	badPost := httptest.NewRecorder()
	wfMux.ServeHTTP(badPost, httptest.NewRequest("POST", "/api/v1/workflows", strings.NewReader(`{"id":"wf1","name":"Test","active":true,"revision":1,"timeout_minutes":60,"nodes":[{"id":"n1","kind":"task","title":"Do it"}]}`)).WithContext(adminCtx))
	if badPost.Code != 400 {
		t.Fatalf("POST workflow with revision=1 should be 400, got %d", badPost.Code)
	}
	badPut := httptest.NewRecorder()
	wfMux.ServeHTTP(badPut, httptest.NewRequest("PUT", "/api/v1/workflows/wf1", strings.NewReader(`{"id":"wf1","name":"Test","active":true,"revision":0,"timeout_minutes":60,"nodes":[{"id":"n1","kind":"task","title":"Do it"}]}`)).WithContext(adminCtx))
	if badPut.Code != 400 {
		t.Fatalf("PUT workflow with revision=0 should be 400, got %d", badPut.Code)
	}

	var wfTicket int
	if err := db.QueryRow(ctx, `INSERT INTO tickets(tenant_id,user_email,channel,raw_text,department,priority,status) VALUES($1,'wf@example.org','web','Процесс','IT','medium','assigned_to_operator') RETURNING id`, tenant).Scan(&wfTicket); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO workflow_definitions(tenant_id,id,name,active,definition) VALUES($1,'wf1','Test',TRUE,'{}')`, tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO workflow_runs(id,tenant_id,ticket_id,definition_id,definition,requester_id,request_key,state,deadline) VALUES('run-unassigned',$1,$2,'wf1','{}','owner','k1','running',NOW()+INTERVAL '1 hour')`, tenant, wfTicket); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO workflow_steps(run_id,node_id) VALUES('run-unassigned','n1'),('run-unassigned','n2')`); err != nil {
		t.Fatal(err)
	}
	var unassignedTaskID, analystTaskID int64
	if err := db.QueryRow(ctx, `INSERT INTO workflow_tasks(tenant_id,run_id,node_id,ticket_id,kind,title,assignee_id,state) VALUES($1,'run-unassigned','n1',$2,'task','Unassigned Task','','open') RETURNING id`, tenant, wfTicket).Scan(&unassignedTaskID); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(ctx, `INSERT INTO workflow_tasks(tenant_id,run_id,node_id,ticket_id,kind,title,assignee_id,state) VALUES($1,'run-unassigned','n2',$2,'task','Analyst Task','analyst-wf','open') RETURNING id`, tenant, wfTicket).Scan(&analystTaskID); err != nil {
		t.Fatal(err)
	}

	analystCtx := security.WithPrincipal(ctx, security.Principal{ID: "analyst-wf", TenantID: tenant, Role: "analyst"})
	anW := httptest.NewRecorder()
	wfMux.ServeHTTP(anW, httptest.NewRequest("GET", "/api/v1/workflow-tasks", nil).WithContext(analystCtx))
	if anW.Code != 200 || !strings.Contains(anW.Body.String(), `"ticket_access":false`) {
		t.Fatalf("expected analyst ticket_access=false, got %d %s", anW.Code, anW.Body.String())
	}

	opCtx := security.WithPrincipal(ctx, security.Principal{ID: "op-wf", TenantID: tenant, Role: "operator"})
	opList := httptest.NewRecorder()
	wfMux.ServeHTTP(opList, httptest.NewRequest("GET", "/api/v1/workflow-tasks", nil).WithContext(opCtx))
	if opList.Code != 200 || !strings.Contains(opList.Body.String(), "Unassigned Task") {
		t.Fatalf("operator cannot see unassigned workflow task: %d %s", opList.Code, opList.Body.String())
	}
	opComplete := httptest.NewRecorder()
	wfMux.ServeHTTP(opComplete, httptest.NewRequest("POST", "/api/v1/workflow-tasks/"+strconv.Itoa(int(unassignedTaskID)), strings.NewReader(`{"action":"complete"}`)).WithContext(opCtx))
	if opComplete.Code != 200 {
		t.Fatalf("operator failed to complete unassigned workflow task: %d %s", opComplete.Code, opComplete.Body.String())
	}

	// 6) Scheduled report /run triggers immediate generation with split transactions.
	if _, err := db.Exec(ctx, `INSERT INTO report_schedules(tenant_id,id,owner_id,name,filters,format,period_days,interval_days,active,next_run) VALUES($1,'sched-1','owner','Weekly','{}','csv',7,7,TRUE,NOW()+INTERVAL '1 day')`, tenant); err != nil {
		t.Fatal(err)
	}
	repMux := http.NewServeMux()
	repMux.HandleFunc("POST /api/analytics/reports/{id}/run", th.ReportSchedules)
	rw := httptest.NewRecorder()
	repMux.ServeHTTP(rw, httptest.NewRequest("POST", "/api/analytics/reports/sched-1/run", nil).WithContext(adminCtx))
	if rw.Code != 202 {
		t.Fatalf("report /run failed: %d %s", rw.Code, rw.Body.String())
	}
	// Wait briefly for immediate background generation to produce artifact.
	deadline := time.Now().Add(5 * time.Second)
	var artifactCount int
	for time.Now().Before(deadline) {
		_ = db.QueryRow(ctx, `SELECT COUNT(*) FROM report_artifacts WHERE tenant_id=$1 AND schedule_id='sched-1'`, tenant).Scan(&artifactCount)
		if artifactCount > 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if artifactCount == 0 {
		t.Fatal("report /run did not trigger immediate report generation")
	}

	// 7) Newly created workspace gets default ai.daily_limit == 200.
	t.Setenv("FLOWOPS_ALLOW_OPEN_WORKSPACE_SIGNUP", "true")
	wsReq := httptest.NewRequest("POST", "/api/v1/workspaces", strings.NewReader(`{"name":"New Quota Co"}`))
	wsW := httptest.NewRecorder()
	wh.Create(wsW, wsReq)
	if wsW.Code != 201 {
		t.Fatalf("workspace creation failed: %d %s", wsW.Code, wsW.Body.String())
	}
	var created struct {
		TenantID string `json:"tenant_id"`
	}
	_ = json.Unmarshal(wsW.Body.Bytes(), &created)
	newCfg, err := settings.LoadPlatform(ctx, db, created.TenantID)
	if err != nil || newCfg.AI.DailyLimit != 200 {
		t.Fatalf("expected new workspace ai.daily_limit=200, got %d err=%v", newCfg.AI.DailyLimit, err)
	}
}
