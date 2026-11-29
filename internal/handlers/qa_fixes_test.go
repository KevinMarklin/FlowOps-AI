package handlers

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"flowops-ai/internal/analyzer"
	"flowops-ai/internal/channels"
	"flowops-ai/internal/intake"
	"flowops-ai/internal/knowledge"
	"flowops-ai/internal/models"
	"flowops-ai/internal/security"
	"flowops-ai/internal/settings"
	"flowops-ai/internal/workflows"
)

func TestQA02CopilotResilientParsingQuestionsCleanupAndWorkflowFallback(t *testing.T) {
	db := replyTestDB(t)
	ctx := context.Background()
	tenant := "qa02-copilot"
	if _, err := db.Exec(ctx, `INSERT INTO workspaces(tenant_id,name,token_prefix,token_hash) VALUES($1,'Финансовый университет (Пилот)','x','qa02-hash')`, tenant); err != nil {
		t.Fatal(err)
	}
	// Ticket #25 style: mentions "за счёт научного гранта" -> must be ALLOWED through QA-01!
	var ticketID int
	if err := db.QueryRow(ctx, `INSERT INTO tickets(tenant_id,user_email,channel,raw_text,department,priority,status) VALUES($1,'student@fa.demo','web','Прошу согласовать служебную командировку в Казань. Проживание и перелёт планируются за счёт научного гранта факультета.','HR','medium','assigned_to_operator') RETURNING id`, tenant).Scan(&ticketID); err != nil {
		t.Fatal(err)
	}
	wfDef := workflows.Definition{
		ID:             "wf_business_trip",
		Name:           "Согласование служебной командировки",
		Active:         true,
		TimeoutMinutes: 1440,
		Nodes:          []workflows.Node{{ID: "start", Kind: "start", Title: "Старт"}, {ID: "end", Kind: "end", Title: "Финиш", After: []string{"start"}}},
	}
	wfRaw, _ := json.Marshal(wfDef)
	if _, err := db.Exec(ctx, `INSERT INTO workflow_definitions(tenant_id,id,name,active,definition) VALUES($1,$2,$3,TRUE,$4::jsonb)`, tenant, wfDef.ID, wfDef.Name, string(wfRaw)); err != nil {
		t.Fatal(err)
	}

	t.Setenv("FLOWOPS_AI_ALLOW_SENSITIVE", "false")
	base, _ := knowledge.Load(t.TempDir())
	h := NewTicketsHandler(db, slog.New(slog.NewTextHandler(io.Discard, nil)), analyzer.New(base))
	opCtx := security.WithPrincipal(ctx, security.Principal{ID: "op-qa02", TenantID: tenant, Role: "operator"})

	callCopilot := func(action string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/api/tickets/"+strconv.Itoa(ticketID)+"/copilot", strings.NewReader(`{"action":"`+action+`"}`)).WithContext(opCtx)
		r.SetPathValue("id", strconv.Itoa(ticketID))
		w := httptest.NewRecorder()
		h.Copilot(w, r)
		return w
	}

	// 1) Questions cleanup: prose + markdown fence, leaked JSON fragments, and "?. " joined questions.
	h.structuredGenerator = func(context.Context, string, string) (string, bool, error) {
		return "Вот ответ:\n```json\n{\"summary\":\"Запрос на командировку\",\"reply\":\"\",\"questions\":[\"Какие даты поездки?. Нужен ли аванс?\",\"department:\",\"IT\",\"source_ids: [\",\"]\",\"Укажите номер гранта?\"],\"department\":\"HR\",\"source_ids\":null,\"workflow_id\":\"null\"}\n```\nГотово.", true, nil
	}
	w := callCopilot("questions")
	if w.Code != 200 {
		t.Fatalf("QA-01/QA-02 copilot questions failed: %d %s", w.Code, w.Body.String())
	}
	var resp struct {
		RequiresReview  bool     `json:"requires_review"`
		QualityWarnings []string `json:"quality_warnings"`
		Draft           struct {
			WorkflowID string   `json:"workflow_id"`
			Questions  []string `json:"questions"`
		} `json:"draft"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	wantQuestions := []string{"Какие даты поездки?", "Нужен ли аванс?", "Укажите номер гранта?"}
	if len(resp.Draft.Questions) != len(wantQuestions) {
		t.Fatalf("unexpected cleaned questions: got %#v want %#v", resp.Draft.Questions, wantQuestions)
	}
	for i := range wantQuestions {
		if resp.Draft.Questions[i] != wantQuestions[i] {
			t.Fatalf("question[%d] = %q, want %q", i, resp.Draft.Questions[i], wantQuestions[i])
		}
	}

	// 2) Summary/routing/workflow force empty questions[] even if model emitted questions.
	for _, action := range []string{"summary", "routing", "workflow"} {
		h.structuredGenerator = func(context.Context, string, string) (string, bool, error) {
			return `{"summary":"Итог","reply":"Лишний ответ","questions":["Лишний вопрос?"],"department":"HR","source_ids":[],"workflow_id":"нет"}`, true, nil
		}
		w = callCopilot(action)
		if w.Code != 200 {
			t.Fatalf("copilot %s failed: %d %s", action, w.Code, w.Body.String())
		}
		var out struct {
			Draft struct {
				WorkflowID string   `json:"workflow_id"`
				Questions  []string `json:"questions"`
			} `json:"draft"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		if len(out.Draft.Questions) != 0 || out.Draft.WorkflowID != "" {
			t.Fatalf("copilot %s did not clear questions or normalize workflow_id: %+v", action, out.Draft)
		}
	}

	// 3) Unknown workflow_id on action="workflow" returns 200 with empty workflow_id + quality warning (NOT 502!).
	h.structuredGenerator = func(context.Context, string, string) (string, bool, error) {
		return `{"summary":"Подходит процесс командировки","reply":"","questions":null,"department":"HR","source_ids":null,"workflow_id":"nonexistent_wf_999"}`, true, nil
	}
	w = callCopilot("workflow")
	if w.Code != 200 {
		t.Fatalf("unknown workflow_id returned %d instead of graceful 200: %s", w.Code, w.Body.String())
	}
	resp = struct {
		RequiresReview  bool     `json:"requires_review"`
		QualityWarnings []string `json:"quality_warnings"`
		Draft           struct {
			WorkflowID string   `json:"workflow_id"`
			Questions  []string `json:"questions"`
		} `json:"draft"`
	}{}
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if resp.Draft.WorkflowID != "" || !resp.RequiresReview || len(resp.QualityWarnings) == 0 {
		t.Fatalf("expected cleared workflow_id with quality warning, got %+v", resp)
	}
}

func TestQA01SemanticOptimizationWorksWithAccountingAndMaskedPII(t *testing.T) {
	db := replyTestDB(t)
	ctx := context.Background()
	tenant := "qa01-semantic"
	if _, err := db.Exec(ctx, `INSERT INTO workspaces(tenant_id,name,token_prefix,token_hash) VALUES($1,'FA Demo','x','qa01-hash')`, tenant); err != nil {
		t.Fatal(err)
	}
	ids := make([]int, 0, 3)
	for _, msg := range []string{
		"Когда будет выплата суточных и сдача авансового отчёта после командировки?",
		"Как оформить авансовый отчёт за счёт научного гранта? Контакт +7 916 555-11-22",
		"Подскажите форму авансового отчёта в бухгалтерию для командировки.",
	} {
		var id int
		if err := db.QueryRow(ctx, `INSERT INTO tickets(tenant_id,user_email,channel,raw_text,department,priority,status) VALUES($1,'u@fa.demo','web',$2,'Accounting','medium','assigned_to_operator') RETURNING id`, tenant, msg).Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}

	t.Setenv("FLOWOPS_AI_ALLOW_SENSITIVE", "false")
	base, _ := knowledge.Load(t.TempDir())
	h := NewTicketsHandler(db, slog.New(slog.NewTextHandler(io.Discard, nil)), analyzer.New(base))
	var seenPayload string
	h.structuredGenerator = func(_ context.Context, _, user string) (string, bool, error) {
		seenPayload = user
		cluster, _ := json.Marshal(map[string]any{
			"clusters": []map[string]any{
				{
					"title":          "Вопросы по авансовым отчётам",
					"description":    "Повторяющиеся вопросы по срокам и форме авансового отчёта.",
					"recommendation": "Опубликовать чек-лист авансового отчёта на портале.",
					"ticket_ids":     ids,
				},
			},
		})
		return string(cluster), true, nil
	}

	adminCtx := security.WithPrincipal(ctx, security.Principal{ID: "admin", TenantID: tenant, Role: "admin"})
	req := httptest.NewRequest("POST", "/api/optimization/semantic", strings.NewReader(`{}`)).WithContext(adminCtx)
	w := httptest.NewRecorder()
	h.SemanticOpportunities(w, req)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"groups":1`) {
		t.Fatalf("semantic optimization failed on Accounting/business-trip tickets: %d %s", w.Code, w.Body.String())
	}
	if strings.Contains(seenPayload, "+7 916 555-11-22") || strings.Contains(seenPayload, `"Accounting"`) {
		t.Fatalf("payload leaked raw phone or raw English Accounting label: %s", seenPayload)
	}
}

func TestQA06TicketWorkflowsIncludesDefinitionNameAndStepMetadata(t *testing.T) {
	db := replyTestDB(t)
	ctx := context.Background()
	tenant := "qa06-wf"
	if _, err := db.Exec(ctx, `INSERT INTO workspaces(tenant_id,name,token_prefix,token_hash) VALUES($1,'WF Org','x','qa06-hash')`, tenant); err != nil {
		t.Fatal(err)
	}
	var ticketID int
	if err := db.QueryRow(ctx, `INSERT INTO tickets(tenant_id,user_email,channel,raw_text,department,priority,status) VALUES($1,'u@fa.demo','web','Командировка в Казань','HR','medium','assigned_to_operator') RETURNING id`, tenant).Scan(&ticketID); err != nil {
		t.Fatal(err)
	}
	def := workflows.Definition{
		ID:             "wf_business_trip",
		Name:           "Согласование служебной командировки",
		Active:         true,
		TimeoutMinutes: 1440,
		Nodes: []workflows.Node{
			{ID: "start", Kind: "start", Title: "Запуск согласования"},
			{ID: "approve_mgr", Kind: "approve", Title: "Согласование руководителя", After: []string{"start"}},
			{ID: "end", Kind: "end", Title: "Завершено", After: []string{"approve_mgr"}},
		},
	}
	defRaw, _ := json.Marshal(def)
	if _, err := db.Exec(ctx, `INSERT INTO workflow_definitions(tenant_id,id,name,active,definition) VALUES($1,$2,$3,TRUE,$4::jsonb)`, tenant, def.ID, def.Name, string(defRaw)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO workflow_runs(id,tenant_id,ticket_id,definition_id,definition,state,requester_id,request_key,deadline) VALUES('run-qa06',$1,$2,$3,$4::jsonb,'running','admin','req-qa06',NOW()+INTERVAL '1 day')`, tenant, ticketID, def.ID, string(defRaw)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO workflow_steps(run_id,node_id,state) VALUES('run-qa06','end','pending'),('run-qa06','approve_mgr','waiting'),('run-qa06','start','done')`); err != nil {
		t.Fatal(err)
	}

	h := NewTicketsHandler(db, nil, nil)
	for _, role := range []string{"operator", "admin"} {
		r := httptest.NewRequest("GET", "/api/tickets/"+strconv.Itoa(ticketID)+"/workflows", nil).WithContext(security.WithPrincipal(ctx, security.Principal{ID: role, TenantID: tenant, Role: role}))
		r.SetPathValue("id", strconv.Itoa(ticketID))
		w := httptest.NewRecorder()
		h.TicketWorkflows(w, r)
		if w.Code != 200 {
			t.Fatalf("role %s failed: %d %s", role, w.Code, w.Body.String())
		}
		var runs []struct {
			ID             string `json:"id"`
			DefinitionID   string `json:"definition_id"`
			DefinitionName string `json:"definition_name"`
			Definition     struct {
				ID    string `json:"id"`
				Name  string `json:"name"`
				Nodes []struct {
					ID    string   `json:"id"`
					Kind  string   `json:"kind"`
					Title string   `json:"title"`
					After []string `json:"after"`
				} `json:"nodes"`
			} `json:"definition"`
			Steps []struct {
				ID    string   `json:"id"`
				State string   `json:"state"`
				Title string   `json:"title"`
				Kind  string   `json:"kind"`
				After []string `json:"after"`
			} `json:"steps"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &runs); err != nil || len(runs) != 1 {
			t.Fatalf("unexpected runs payload: err=%v body=%s", err, w.Body.String())
		}
		run := runs[0]
		if run.DefinitionName != "Согласование служебной командировки" || run.Definition.Name != "Согласование служебной командировки" || len(run.Definition.Nodes) != 3 {
			t.Fatalf("missing workflow definition metadata for %s: %+v", role, run)
		}
		if len(run.Steps) != 3 || run.Steps[0].ID != "start" || run.Steps[1].ID != "approve_mgr" || run.Steps[1].Title != "Согласование руководителя" || run.Steps[1].Kind != "approve" || len(run.Steps[1].After) != 1 || run.Steps[1].After[0] != "start" {
			t.Fatalf("steps missing metadata or topological order for %s: %+v", role, run.Steps)
		}
	}
}

func TestQA08EnvChannelsMetadataBotLinksAndAuthMeActiveChannels(t *testing.T) {
	db := replyTestDB(t)
	ctx := context.Background()
	tenant := "qa08-tenant"
	if _, err := db.Exec(ctx, `INSERT INTO workspaces(tenant_id,name,token_prefix,token_hash) VALUES($1,'FA Pilot','x','qa08-hash')`, tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO app_settings(tenant_id,id,channel_metadata) VALUES($1,TRUE,'{"telegram":{"bot_username":"finblabla_bot","bot_name":"FinBot","status":"connected"}}')`, tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO workspace_members(id,tenant_id,display_name,email,role,token_hash,is_active) VALUES('emp-qa08',$1,'Student','student@qa08.demo','employee','hash-emp-qa08',TRUE)`, tenant); err != nil {
		t.Fatal(err)
	}

	// 1) BotLinksHandler prefers channel_metadata->'telegram'->>'bot_username' over FLOWOPS_TELEGRAM_BOT_USERNAME!
	t.Setenv("FLOWOPS_TELEGRAM_BOT_USERNAME", "WrongFallback_bot")
	bl := security.NewBotLinksHandler(db)
	r := httptest.NewRequest("POST", "/api/v1/profile/bots/telegram", strings.NewReader(`{}`)).WithContext(security.WithPrincipal(ctx, security.Principal{ID: "emp-qa08", TenantID: tenant, Role: "employee"}))
	r.SetPathValue("channel", "telegram")
	w := httptest.NewRecorder()
	bl.Change(w, r)
	if w.Code != 201 || !strings.Contains(w.Body.String(), "https://t.me/finblabla_bot?start=link_") {
		t.Fatalf("expected bot link URL to prefer channel_metadata bot_username, got %d %s", w.Code, w.Body.String())
	}

	// 2) GET /api/v1/settings/channels & POST /check reflect env-connected channels.
	envLoader := func(_ context.Context, tid string) (channels.Config, error) {
		if tid == tenant {
			return channels.Config{
				TenantID:      tenant,
				TelegramToken: "123:env-tg-token",
				MaxToken:      "env-max-token",
				MailIMAPHost:  "imap.mail.ru",
				MailSMTPHost:  "smtp.mail.ru",
				MailUser:      "helpdesk.flowops@mail.ru",
				MailPassword:  "secret",
			}, nil
		}
		return channels.Config{TenantID: tid}, nil
	}
	ih := NewIntegrationsHandler(db).WithChannelLoader(envLoader).WithChannelValidator(func(_ context.Context, ch string, vals map[string]string) (string, string, map[string]string, error) {
		if ch == "telegram" && vals["telegram_token"] == "123:env-tg-token" {
			return "tg:1", "@finblabla_bot", map[string]string{"bot_username": "finblabla_bot", "bot_name": "FinBot", "status": "connected"}, nil
		}
		return "", "", nil, errDialogueInput
	})
	adminCtx := security.WithPrincipal(ctx, security.Principal{ID: "admin", TenantID: tenant, Role: "admin"})
	cw := httptest.NewRecorder()
	ih.ChannelSettings(cw, httptest.NewRequest("GET", "/api/v1/settings/channels", nil).WithContext(adminCtx))
	if cw.Code != 200 || !strings.Contains(cw.Body.String(), `"telegram_token":true`) || !strings.Contains(cw.Body.String(), `"max_token":true`) || !strings.Contains(cw.Body.String(), `"email_user":"helpdesk.flowops@mail.ru"`) || !strings.Contains(cw.Body.String(), `"bot_username":"finblabla_bot"`) {
		t.Fatalf("env-connected channels not reflected in GET /api/v1/settings/channels: %d %s", cw.Code, cw.Body.String())
	}

	chkReq := httptest.NewRequest("POST", "/api/v1/settings/channels/telegram/check", strings.NewReader(`{}`)).WithContext(adminCtx)
	chkReq.SetPathValue("channel", "telegram")
	chkW := httptest.NewRecorder()
	ih.CheckChannel(chkW, chkReq)
	if chkW.Code != 200 || !strings.Contains(chkW.Body.String(), `"ok":true`) || !strings.Contains(chkW.Body.String(), `"bot_username":"finblabla_bot"`) {
		t.Fatalf("CheckChannel failed for env-connected telegram: %d %s", chkW.Code, chkW.Body.String())
	}

	// 3) GET /api/v1/auth/me includes active_channels for ALL roles (employee, operator, analyst, admin).
	td := channels.NewTenantDispatcher(envLoader)
	wh := security.NewWorkspaceHandler(db).WithActiveChannels(td.EnabledChannels)
	for _, role := range []string{"employee", "operator", "analyst", "admin"} {
		mw := httptest.NewRecorder()
		wh.Me(mw, httptest.NewRequest("GET", "/api/v1/auth/me", nil).WithContext(security.WithPrincipal(ctx, security.Principal{ID: role, TenantID: tenant, Role: role})))
		if mw.Code != 200 {
			t.Fatalf("Me failed for role %s: %d %s", role, mw.Code, mw.Body.String())
		}
		var body struct {
			ActiveChannels []string `json:"active_channels"`
		}
		if err := json.Unmarshal(mw.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		joined := strings.Join(body.ActiveChannels, ",")
		if !strings.Contains(joined, "Telegram") || !strings.Contains(joined, "MAX") || !strings.Contains(joined, "Email") {
			t.Fatalf("role %s missing active_channels on /api/v1/auth/me: %+v", role, body.ActiveChannels)
		}
	}
}

func TestQA09QA10CaseInsensitiveIngestAndSeededCategorySettingsSave(t *testing.T) {
	db := replyTestDB(t)
	ctx := context.Background()
	tenant := "qa10-ingest"
	if _, err := db.Exec(ctx, `INSERT INTO workspaces(tenant_id,name,token_prefix,token_hash) VALUES($1,'QA10 Org','x','qa10-hash')`, tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO organization_ticket_forms(tenant_id,revision,definition) VALUES($1,1,'{"categories":[{"id":"business_trip","label":"Служебная командировка"}],"fields":[]}')`, tenant); err != nil {
		t.Fatal(err)
	}

	// QA-09: PUT /api/v1/settings/organization with business_trip routing rule succeeds 200 OK.
	ih := NewIntegrationsHandler(db)
	cfg := settings.DefaultPlatformConfig()
	cfg.Name = "QA10 Org"
	cfg.Process.Routing = []settings.RoutingRule{{ID: "route_trip_hr", Order: 10, Match: map[string]string{"category": "business_trip"}, Department: "HR", Priority: "medium"}}
	cfgRaw, _ := json.Marshal(cfg)
	adminCtx := security.WithPrincipal(ctx, security.Principal{ID: "admin", TenantID: tenant, Role: "admin"})
	pw := httptest.NewRecorder()
	ih.OrganizationConfig(pw, httptest.NewRequest("PUT", "/api/v1/settings/organization", strings.NewReader(string(cfgRaw))).WithContext(adminCtx))
	if pw.Code != 200 {
		t.Fatalf("settings/organization rejected business_trip category: %d %s", pw.Code, pw.Body.String())
	}

	// QA-10: POST /api/v1/ingest accepts uppercase "API", "TELEGRAM", "MAX", "WIDGET".
	base, _ := knowledge.Load(t.TempDir())
	th := NewTicketsHandler(db, slog.New(slog.NewTextHandler(io.Discard, nil)), analyzer.New(base))
	for _, ch := range []string{"API", "Telegram", "MAX", "Widget"} {
		body := `{"channel":"` + ch + `","sender":"user@example.org","message":"Не работает принтер в кабинете 101"}`
		req := httptest.NewRequest("POST", "/api/v1/ingest", strings.NewReader(body)).WithContext(security.WithTenantID(ctx, tenant))
		w := httptest.NewRecorder()
		th.Ingest(w, req)
		if w.Code != http.StatusCreated {
			t.Fatalf("ingest rejected channel %q: %d %s", ch, w.Code, w.Body.String())
		}
	}
}

func TestQA12SmartImportParsesAllThreeJSONShapesAndPassesDepartments(t *testing.T) {
	base, err := knowledge.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := NewSmartHandler(base, analyzer.New(base)).WithBuilderConfig(func(context.Context) (settings.BuilderConfig, error) {
		return settings.BuilderConfig{
			Departments: []settings.Department{
				{Name: "Academic", Description: "Студенческий офис и деканаты"},
				{Name: "IT", Description: "Дирекция цифровых технологий"},
			},
		}, nil
	})

	shapes := []struct {
		name     string
		response string
	}{
		{"articles_object", "Вот результат:\n```json\n{\"articles\":[{\"title\":\"Wi-Fi кампуса\",\"department\":\"IT\",\"keywords\":[\"wifi\"],\"content_markdown\":\"Подключитесь к FA-WiFi.\"}]}\n```"},
		{"single_object_content", `{"title":"Справка об обучении","department":"Academic","keywords":["справка"],"content":"Оформите заявку в Студенческом офисе."}`},
		{"json_array", "```\n[{\"title\":\"Сброс пароля\",\"department\":\"IT\",\"keywords\":[\"пароль\"],\"content\":\"Восстановите пароль на портале.\"}]\n```"},
	}
	for _, tc := range shapes {
		t.Run(tc.name, func(t *testing.T) {
			var seenSystem string
			h.generator = func(_ context.Context, system, _ string) (string, bool, error) {
				seenSystem = system
				return tc.response, true, nil
			}
			articles, used, err := h.generateArticles(context.Background(), "Регламент университета", "IT")
			if err != nil || !used || len(articles) != 1 || articles[0].Content == "" {
				t.Fatalf("shape %s failed: articles=%+v used=%v err=%v", tc.name, articles, used, err)
			}
			if !strings.Contains(seenSystem, "Academic") || !strings.Contains(seenSystem, "Студенческий офис") {
				t.Fatalf("builderConfig departments not passed to prompt: %q", seenSystem)
			}
		})
	}
}

func TestQA13IntakeAIPromptIncludesOrganizationName(t *testing.T) {
	db := replyTestDB(t)
	ctx := context.Background()
	tenant := "qa13-intake"
	if _, err := db.Exec(ctx, `INSERT INTO workspaces(tenant_id,name,token_prefix,token_hash) VALUES($1,'Финансовый университет (Пилот)','x','qa13-hash')`, tenant); err != nil {
		t.Fatal(err)
	}
	base, _ := knowledge.Load(t.TempDir())
	h := NewTicketsHandler(db, slog.New(slog.NewTextHandler(io.Discard, nil)), analyzer.New(base))
	var seenSystem string
	h.structuredGenerator = func(_ context.Context, system, _ string) (string, bool, error) {
		seenSystem = system
		return `{"ready":true,"fields":[]}`, true, nil
	}
	pCtx := security.WithPrincipal(ctx, security.Principal{ID: "emp-13", TenantID: tenant, Role: "employee"})
	_ = h.contextualIntakePlan(pCtx, "Нужна справка об обучении", intake.Details{}, 3, settings.AIPolicy{Mode: "partial"}, intake.Plan{})
	if !strings.Contains(seenSystem, "Финансовый университет (Пилот)") || !strings.Contains(seenSystem, "никогда не спрашивай") {
		t.Fatalf("organization context missing from intake prompt: %q", seenSystem)
	}
}

func TestQA14SubjectMaskingCleanTruncationAndRequesterMessageUnmasking(t *testing.T) {
	db := replyTestDB(t)
	ctx := context.Background()
	tenant := "qa14-pii"
	if _, err := db.Exec(ctx, `INSERT INTO workspaces(tenant_id,name,token_prefix,token_hash) VALUES($1,'QA14 Org','x','qa14-hash')`, tenant); err != nil {
		t.Fatal(err)
	}
	base, _ := knowledge.Load(t.TempDir())
	h := NewTicketsHandler(db, slog.New(slog.NewTextHandler(io.Discard, nil)), analyzer.New(base))
	pCtx := security.WithPrincipal(ctx, security.Principal{ID: "emp-14", TenantID: tenant, Role: "employee", Email: "emp14@fa.demo"})

	// Auto-generated subject masks PII, removes newlines, strips intake block, truncates cleanly at word boundary.
	subj := autoTicketSubject("Я Смирнова Анна Сергеевна, тел. +7 (916) 555-12-34.\nНе подключается сеть в новом корпусе на Ленинградском проспекте и требуется срочная проверка оборудования\n\nУточнения заявителя:\nКорпус? 4")
	if strings.Contains(subj, "Смирнова") || strings.Contains(subj, "555-12-34") || strings.Contains(subj, "\n") || strings.Contains(subj, "Уточнения") {
		t.Fatalf("autoTicketSubject leaked PII, newline, or intake suffix: %q", subj)
	}

	// Create ticket with PII and verify subject & extracted_summary stay masked while raw_text is preserved.
	req := httptest.NewRequest("POST", "/api/tickets", strings.NewReader(`{"raw_text":"Я Иванов Пётр Сергеевич, тел +7 916 111-22-33.\nНе работает проектор в аудитории 405"}`)).WithContext(pCtx)
	w := httptest.NewRecorder()
	h.Create(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("create failed: %d %s", w.Code, w.Body.String())
	}
	var created models.Ticket
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(created.Subject, "Иванов") || strings.Contains(created.Subject, "111-22-33") || strings.Contains(created.Subject, "\n") {
		t.Fatalf("created subject leaked PII or newline: %q", created.Subject)
	}
	if created.ExtractedSummary == nil || strings.Contains(*created.ExtractedSummary, "Иванов") || created.PIIMaskedCount < 2 {
		t.Fatalf("created summary leaked PII or lost PIIMaskedCount: summary=%v count=%d", created.ExtractedSummary, created.PIIMaskedCount)
	}

	// requesterMessage sends masked text to model and unmasks placeholders for authorized internal dialogue bubble.
	rawWithClar := "Я Смирнова Анна Сергеевна, тел. +7 (916) 555-12-34, не открывается портал.\n\nУточнения заявителя:\nКакой браузер? Chrome"
	var clarID int
	if err := db.QueryRow(ctx, `INSERT INTO tickets(tenant_id,user_email,channel,raw_text,department,priority,status) VALUES($1,'emp14@fa.demo','web',$2,'IT','medium','new') RETURNING id`, tenant, rawWithClar).Scan(&clarID); err != nil {
		t.Fatal(err)
	}
	var sentToModel string
	h.structuredGenerator = func(_ context.Context, _, user string) (string, bool, error) {
		sentToModel = user
		return `{"message":"[PERSON_1] (контакт [PHONE_1]) сообщает, что портал не открывается в браузере Chrome."}`, true, nil
	}
	display := h.requesterMessage(security.WithTenantID(ctx, tenant), models.Ticket{ID: clarID, RawText: rawWithClar})
	if strings.Contains(sentToModel, "Смирнова") || strings.Contains(sentToModel, "555-12-34") {
		t.Fatalf("raw PII sent to requesterMessage model: %q", sentToModel)
	}
	if !strings.Contains(display, "Смирнова Анна Сергеевна") || !strings.Contains(display, "+7 (916) 555-12-34") || strings.Contains(display, "[PERSON_1]") {
		t.Fatalf("requesterMessage did not restore real text for internal dialogue bubble: %q", display)
	}
}

func TestQA18DraftMarkdownNewlineFormatting(t *testing.T) {
	singleLine := "Назначение: Исправление ошибки SYNC-42. Шаги: 1. Откройте профиль. 2. Обновите токен. 3. Очистите кэш. Ответственный отдел: ДЦТ."
	formatted := formatDraftMarkdownNewlines(singleLine)
	if !strings.Contains(formatted, "\n\nШаги:") || !strings.Contains(formatted, "\n1. ") || !strings.Contains(formatted, "\n2. ") || !strings.Contains(formatted, "\n3. ") {
		t.Fatalf("expected clean newlines between sections and steps, got %q", formatted)
	}
}

func TestQA23TicketAssetFieldsAndAnalystOrgConfigRedaction(t *testing.T) {
	db := replyTestDB(t)
	ctx := context.Background()
	tenant := "qa23-misc"
	if _, err := db.Exec(ctx, `INSERT INTO workspaces(tenant_id,name,token_prefix,token_hash) VALUES($1,'QA23 Org','x','qa23-hash')`, tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO organization_assets(tenant_id,id,name,kind,unit_id,description,active) VALUES($1,'aud405','Проектор Epson EB-2250U','equipment','','Аудитория 405',TRUE)`, tenant); err != nil {
		t.Fatal(err)
	}
	platformCfg := settings.DefaultPlatformConfig()
	platformCfg.Name = "QA23 Org"
	platformCfg.Timezone = "Europe/Moscow"
	platformCfg.Economics.HourlyRate = 1200
	platformCfg.AI.DailyLimit = 500
	platformCfg.AI.Mode = "partial"
	platformCfg.Process.Escalations = []settings.EscalationLevel{{ID: "esc_1", MinutesAfter: 30, Assignee: "admin-secret"}}
	cfgRaw, _ := json.Marshal(platformCfg)
	if _, err := db.Exec(ctx, `INSERT INTO app_settings(tenant_id,id,platform_config) VALUES($1,TRUE,$2::jsonb)`, tenant, string(cfgRaw)); err != nil {
		t.Fatal(err)
	}

	// 1) Create & Detail return asset_id and asset summary.
	base, _ := knowledge.Load(t.TempDir())
	th := NewTicketsHandler(db, slog.New(slog.NewTextHandler(io.Discard, nil)), analyzer.New(base))
	empCtx := security.WithPrincipal(ctx, security.Principal{ID: "emp-23", TenantID: tenant, Role: "employee", Email: "emp23@fa.demo"})
	cw := httptest.NewRecorder()
	th.Create(cw, httptest.NewRequest("POST", "/api/tickets", strings.NewReader(`{"asset_id":"aud405","raw_text":"Не включается проектор"}`)).WithContext(empCtx))
	if cw.Code != http.StatusCreated {
		t.Fatalf("create with asset failed: %d %s", cw.Code, cw.Body.String())
	}
	var created models.Ticket
	_ = json.Unmarshal(cw.Body.Bytes(), &created)
	if created.AssetID != "aud405" || created.Asset == nil || created.Asset.Name != "Проектор Epson EB-2250U" {
		t.Fatalf("Create response missing asset_id or asset summary: %+v", created)
	}
	dr := httptest.NewRequest("GET", "/api/tickets/"+strconv.Itoa(created.ID), nil).WithContext(empCtx)
	dr.SetPathValue("id", strconv.Itoa(created.ID))
	dw := httptest.NewRecorder()
	th.Detail(dw, dr)
	var detail models.Ticket
	_ = json.Unmarshal(dw.Body.Bytes(), &detail)
	if dw.Code != 200 || detail.AssetID != "aud405" || detail.Asset == nil || detail.Asset.Kind != "equipment" {
		t.Fatalf("Detail response missing asset_id or asset summary: %d %+v", dw.Code, detail)
	}

	// 2) Analyst GET /api/v1/settings/organization redacts admin-only escalations & AI details while keeping economics/timezone.
	ih := NewIntegrationsHandler(db)
	anCtx := security.WithPrincipal(ctx, security.Principal{ID: "analyst-23", TenantID: tenant, Role: "analyst"})
	ow := httptest.NewRecorder()
	ih.OrganizationConfig(ow, httptest.NewRequest("GET", "/api/v1/settings/organization", nil).WithContext(anCtx))
	if ow.Code != 200 {
		t.Fatalf("analyst GET organization config failed: %d %s", ow.Code, ow.Body.String())
	}
	var got settings.PlatformConfig
	_ = json.Unmarshal(ow.Body.Bytes(), &got)
	if got.Timezone != "Europe/Moscow" || got.Economics.HourlyRate != 1200 || got.Name != "QA23 Org" {
		t.Fatalf("analyst lost analytics config fields: %+v", got)
	}
	if len(got.Process.Escalations) != 0 || got.AI.DailyLimit != 0 || got.AI.Mode != "" {
		t.Fatalf("analyst received unredacted admin escalations or AI settings: %+v", got)
	}
}
