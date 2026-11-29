package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"flowops-ai/internal/aiquality"
	"flowops-ai/internal/database"
	"flowops-ai/internal/onec"
	"flowops-ai/internal/security"
	"flowops-ai/internal/settings"
	"flowops-ai/internal/workflows"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"
)

const (
	demoTenantID      = "ws_fa_demo"
	demoWorkspaceName = "Финансовый университет (Пилот)"
	demoPassword      = "FlowOpsDemo2026!"
	demoPasswordCost  = 12
	seedScopeHash     = "seed_demo_v1"
	demoWorkflowID    = "wf_business_trip"
	demoWorkflowRunID = "wfr_fa_trip_kazan"
)

const (
	memberStudentID  = "usr_fa_student"
	memberOperatorID = "usr_fa_operator"
	memberAnalystID  = "usr_fa_analyst"
	memberAdminID    = "usr_fa_admin"
)

type demoPersona struct {
	ID          string
	DisplayName string
	Email       string
	Role        string
	UnitID      string
	Relation    string
}

var demoPersonas = []demoPersona{
	{ID: memberStudentID, DisplayName: "Анна Смирнова", Email: "student@fa.demo", Role: "employee", UnitID: "unit_academic", Relation: "member"},
	{ID: memberOperatorID, DisplayName: "Дмитрий Волков", Email: "operator@fa.demo", Role: "operator", UnitID: "unit_dct", Relation: "responsible"},
	{ID: memberAnalystID, DisplayName: "Елена Кузнецова", Email: "analyst@fa.demo", Role: "analyst", UnitID: "unit_ubuio", Relation: "member"},
	{ID: memberAdminID, DisplayName: "Алексей Морозов", Email: "admin@fa.demo", Role: "admin", UnitID: "unit_dct", Relation: "manager"},
}

type demoUnit struct {
	ID          string
	Name        string
	Kind        string
	RoutingCode string
}

var demoUnits = []demoUnit{
	{ID: "unit_dct", Name: "Дирекция цифровых технологий", Kind: "department", RoutingCode: "IT"},
	{ID: "unit_uko", Name: "Управление кадрового обеспечения", Kind: "department", RoutingCode: "HR"},
	{ID: "unit_ubuio", Name: "Управление бухгалтерского учёта и отчётности", Kind: "department", RoutingCode: "Accounting"},
	{ID: "unit_academic", Name: "Студенческий офис и деканаты", Kind: "department", RoutingCode: "Academic"},
	{ID: "unit_facilities", Name: "Административно-хозяйственный отдел", Kind: "department", RoutingCode: "Facilities"},
}

type demoAsset struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Kind        string `json:"kind"`
	UnitID      string `json:"unit_id"`
	Description string `json:"description"`
	Active      bool   `json:"active"`
	Revision    int64  `json:"revision"`
}

var demoAssets = []demoAsset{
	{
		ID:          "aud405",
		Name:        "Ауд. 405, Ленинградский пр-т 49 — Проектор Epson EB-2250U",
		Kind:        "equipment",
		UnitID:      "unit_dct",
		Description: "Мультимедийный проектор и HDMI-коммутация в лекционной аудитории 405 (Ленинградский пр-т, д. 49).",
		Active:      true,
		Revision:    1,
	},
	{
		ID:          "mfu-3f",
		Name:        "МФУ Kyocera 3 этаж, ул. Кибальчича д. 1",
		Kind:        "printer",
		UnitID:      "unit_dct",
		Description: "Сетевое МФУ Kyocera TASKalfa на 3 этаже корпуса на ул. Кибальчича, д. 1 (печать и сканирование).",
		Active:      true,
		Revision:    1,
	},
	{
		ID:          "pc-lab210",
		Name:        "Компьютерный класс 210 — Рабочая станция #12",
		Kind:        "workstation",
		UnitID:      "unit_dct",
		Description: "Учебная рабочая станция #12 в компьютерном классе 210 (лаборатория анализа данных).",
		Active:      true,
		Revision:    1,
	},
}

type kbArticleDoc struct {
	Kind       string         `json:"kind,omitempty"`
	OwnerID    string         `json:"owner_id,omitempty"`
	Title      string         `json:"title"`
	Department string         `json:"department"`
	Keywords   []string       `json:"keywords"`
	Content    string         `json:"content"`
	Sources    []kbSourceItem `json:"sources"`
}

type kbSourceItem struct {
	Type   string `json:"type"`
	ID     string `json:"id"`
	Digest string `json:"digest,omitempty"`
}

type demoKBArticle struct {
	ID         string
	Department string
	Title      string
	Keywords   []string
	Content    string
}

type traceStep struct {
	ID       string `json:"id"`
	Text     string `json:"text"`
	Selected bool   `json:"selected"`
	Reason   string `json:"reason"`
}

type demoAITrace struct {
	Provider            string      `json:"provider"`
	Model               string      `json:"model"`
	DataLoggingDisabled bool        `json:"data_logging_disabled"`
	PIIMaskedCount      int         `json:"pii_masked_count"`
	PIIMaskedTypes      []string    `json:"pii_masked_types"`
	MaskedPreview       string      `json:"masked_preview"`
	SourceTitle         string      `json:"source_title"`
	SourceDocument      string      `json:"source_document"`
	RegulationSteps     []traceStep `json:"regulation_steps"`
}

type demoFeedbackReview struct {
	Category string
	Note     string
	Approved bool
	Sample   aiquality.Sample
}

type demoSLANotification struct {
	Kind        string
	LevelID     string
	RecipientID string
}

type demoTicketSpec struct {
	Key                 string
	Subject             string
	RawText             string
	Channel             string
	UserEmail           string
	RequesterID         string
	Department          string
	Priority            string
	ExtractedSummary    string
	RAGAnswer           string
	OperatorReply       string
	Status              string
	RequesterClosed     bool
	AssigneeID          string
	WorkflowStatus      string
	AssetID             string
	DaysAgo             int
	HourOffset          int
	ResolveAfterMinutes int
	WorkSeconds         float64
	RatingScore         int
	RatingComment       string
	RateOperatorMsg     bool
	ClosureReason       string
	CyclicHandoff       bool
	FeedbackEscalated   bool
	ExplicitSLABreach   bool
	ExplicitSLAWarning  bool
	SLANotifications    []demoSLANotification
	AIReview            *demoFeedbackReview
	AITraceSourceTitle  string
	AITraceSourceDoc    string
	AITraceSteps        []traceStep
	LinkDemoWorkflowRun bool
}

func main() {
	loadDotEnv(".env")
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(logger)

	databaseURL := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	if databaseURL == "" {
		databaseURL = "postgres://postgres:secret@127.0.0.1:5433/flowops?sslmode=disable"
	}

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	pool, err := database.NewPool(ctx, databaseURL)
	if err != nil {
		logger.Error("failed to connect to database", "error", err)
		os.Exit(1)
	}
	defer pool.Close()

	summary, err := SeedDemo(ctx, pool, strings.TrimSpace(os.Getenv("FLOWOPS_DEMO_1C_URL")))
	if err != nil {
		logger.Error("failed to seed demo workspace", "error", err)
		os.Exit(1)
	}
	logger.Info("demo workspace ready",
		"tenant_id", summary.TenantID,
		"members", summary.Members,
		"kb_articles", summary.KBArticles,
		"tickets_total", summary.TicketsTotal,
		"tickets_created", summary.TicketsCreated,
		"assets", summary.Assets,
		"workflows", summary.Workflows,
		"sla_notifications", summary.SLANotifications,
		"ai_reviews", summary.AIReviews,
		"onec_configured", summary.OneCConfigured,
		"ai_trace_column", summary.HasAITraceColumn,
	)
}

type SeedSummary struct {
	TenantID         string
	Members          int
	KBArticles       int
	TicketsTotal     int
	TicketsCreated   int
	Assets           int
	Workflows        int
	SLANotifications int
	AIReviews        int
	OneCConfigured   bool
	HasAITraceColumn bool
}

func SeedDemo(ctx context.Context, pool *pgxpool.Pool, demoOneCURL string) (SeedSummary, error) {
	if err := database.Migrate(ctx, pool); err != nil {
		return SeedSummary{}, fmt.Errorf("migrate: %w", err)
	}

	aiTraceType, err := detectAITraceColumnType(ctx, pool)
	if err != nil {
		return SeedSummary{}, fmt.Errorf("inspect ai_trace column: %w", err)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		return SeedSummary{}, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx)

	if err := seedWorkspaceAndSettings(ctx, tx); err != nil {
		return SeedSummary{}, err
	}
	if err := seedTicketForm(ctx, tx); err != nil {
		return SeedSummary{}, err
	}
	if err := seedMembersAndUnits(ctx, tx); err != nil {
		return SeedSummary{}, err
	}
	kbCount, err := seedKBArticles(ctx, tx)
	if err != nil {
		return SeedSummary{}, err
	}
	if err := seedAssets(ctx, tx); err != nil {
		return SeedSummary{}, err
	}

	specs := buildDemoTickets()
	createdTickets := 0
	workflowTicketID := 0
	now := time.Now().UTC()

	for _, spec := range specs {
		ticketID, created, err := ensureDemoTicket(ctx, tx, spec, now, aiTraceType)
		if err != nil {
			return SeedSummary{}, fmt.Errorf("seed ticket %s: %w", spec.Key, err)
		}
		if created {
			createdTickets++
		}
		if spec.LinkDemoWorkflowRun {
			workflowTicketID = ticketID
		}
	}

	if err := seedWorkflow(ctx, tx, workflowTicketID, now); err != nil {
		return SeedSummary{}, err
	}
	if err := seedReportTemplates(ctx, tx, now); err != nil {
		return SeedSummary{}, err
	}

	onecConfigured := false
	if demoOneCURL != "" {
		if err := seedOneCConnection(ctx, tx, demoOneCURL); err != nil {
			return SeedSummary{}, err
		}
		onecConfigured = true
	}

	if err := tx.Commit(ctx); err != nil {
		return SeedSummary{}, fmt.Errorf("commit seed tx: %w", err)
	}

	summary := SeedSummary{
		TenantID:         demoTenantID,
		KBArticles:       kbCount,
		TicketsCreated:   createdTickets,
		OneCConfigured:   onecConfigured,
		HasAITraceColumn: aiTraceType != "",
	}
	_ = pool.QueryRow(ctx, `SELECT COUNT(*) FROM workspace_members WHERE tenant_id=$1`, demoTenantID).Scan(&summary.Members)
	_ = pool.QueryRow(ctx, `SELECT COUNT(*) FROM tickets WHERE tenant_id=$1`, demoTenantID).Scan(&summary.TicketsTotal)
	_ = pool.QueryRow(ctx, `SELECT COUNT(*) FROM organization_assets WHERE tenant_id=$1`, demoTenantID).Scan(&summary.Assets)
	_ = pool.QueryRow(ctx, `SELECT COUNT(*) FROM workflow_definitions WHERE tenant_id=$1`, demoTenantID).Scan(&summary.Workflows)
	_ = pool.QueryRow(ctx, `SELECT COUNT(*) FROM ticket_sla_notifications WHERE tenant_id=$1`, demoTenantID).Scan(&summary.SLANotifications)
	_ = pool.QueryRow(ctx, `SELECT COUNT(*) FROM ai_feedback_reviews WHERE tenant_id=$1`, demoTenantID).Scan(&summary.AIReviews)
	return summary, nil
}

func detectAITraceColumnType(ctx context.Context, pool *pgxpool.Pool) (string, error) {
	var dataType string
	err := pool.QueryRow(ctx, `SELECT data_type FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='tickets' AND column_name='ai_trace'`).Scan(&dataType)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return strings.ToLower(strings.TrimSpace(dataType)), nil
}

func seedWorkspaceAndSettings(ctx context.Context, tx pgx.Tx) error {
	org, ok := settings.Organization("financial_university")
	if !ok {
		return errors.New("financial_university template not found")
	}
	snapshot, err := json.Marshal(org)
	if err != nil {
		return fmt.Errorf("marshal template snapshot: %w", err)
	}
	builderRaw, err := json.Marshal(org.Builder)
	if err != nil {
		return fmt.Errorf("marshal builder config: %w", err)
	}

	platformCfg := buildDemoPlatformConfig()
	if err := platformCfg.Validate(); err != nil {
		return fmt.Errorf("validate demo platform config: %w", err)
	}
	platformRaw, err := json.Marshal(platformCfg)
	if err != nil {
		return fmt.Errorf("marshal platform config: %w", err)
	}

	bootstrapHash := sha256Hex("op_fa_demo_bootstrap_token_v1_" + demoTenantID)
	_, err = tx.Exec(ctx, `
		INSERT INTO workspaces(tenant_id, name, token_prefix, token_hash, organization_type, template_snapshot)
		VALUES($1, $2, $3, $4, 'financial_university', $5)
		ON CONFLICT(tenant_id) DO UPDATE SET
			name = EXCLUDED.name,
			organization_type = EXCLUDED.organization_type,
			template_snapshot = EXCLUDED.template_snapshot
	`, demoTenantID, demoWorkspaceName, "op_fa_demo", bootstrapHash, snapshot)
	if err != nil {
		return fmt.Errorf("upsert workspace: %w", err)
	}

	_, err = tx.Exec(ctx, `
		INSERT INTO app_settings(tenant_id, id, widget_title, widget_color, widget_greeting, builder_config, platform_config, platform_revision)
		VALUES($1, TRUE, 'Поддержка Финуниверситета', '#0f4c81', $2, $3, $4, 1)
		ON CONFLICT(tenant_id, id) DO UPDATE SET
			widget_title = EXCLUDED.widget_title,
			widget_color = EXCLUDED.widget_color,
			widget_greeting = EXCLUDED.widget_greeting,
			builder_config = EXCLUDED.builder_config,
			platform_config = EXCLUDED.platform_config
	`, demoTenantID, org.Builder.StartTemplate, builderRaw, platformRaw)
	if err != nil {
		return fmt.Errorf("upsert app_settings: %w", err)
	}
	return nil
}

type demoTaxonomyItem struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

type demoTicketForm struct {
	Categories []demoTaxonomyItem `json:"categories"`
	Fields     []any              `json:"fields"`
}

func demoTicketFormDefinition() demoTicketForm {
	return demoTicketForm{
		Categories: []demoTaxonomyItem{
			{ID: "business_trip", Label: "Служебная командировка"},
			{ID: "wifi", Label: "Wi-Fi и сеть кампуса"},
			{ID: "portal_access", Label: "Доступ к ЛК и ЭИОС"},
			{ID: "certificates", Label: "Справки и документы"},
			{ID: "equipment", Label: "Оборудование и техника"},
			{ID: "facilities", Label: "Помещения и АХО"},
		},
		Fields: []any{},
	}
}

func seedTicketForm(ctx context.Context, tx pgx.Tx) error {
	raw, err := json.Marshal(demoTicketFormDefinition())
	if err != nil {
		return fmt.Errorf("marshal ticket form definition: %w", err)
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO organization_ticket_forms(tenant_id, revision, definition)
		VALUES($1, 1, $2::jsonb)
		ON CONFLICT(tenant_id) DO UPDATE SET
			definition = EXCLUDED.definition
		WHERE organization_ticket_forms.revision = 1
	`, demoTenantID, string(raw))
	if err != nil {
		return fmt.Errorf("upsert organization_ticket_forms: %w", err)
	}
	return nil
}

type demoReportTemplate struct {
	ID           string
	OwnerID      string
	Name         string
	Format       string
	PeriodDays   int
	IntervalDays int
	Active       bool
}

func demoReportTemplates() []demoReportTemplate {
	return []demoReportTemplate{
		{
			ID:           "rpt_fa_weekly_admin",
			OwnerID:      memberAdminID,
			Name:         "Еженедельный отчёт для проректора по цифровизации (PDF)",
			Format:       "pdf",
			PeriodDays:   7,
			IntervalDays: 7,
			Active:       false,
		},
		{
			ID:           "rpt_fa_weekly_analyst",
			OwnerID:      memberAnalystID,
			Name:         "Еженедельный отчёт для проректора по цифровизации (PDF)",
			Format:       "pdf",
			PeriodDays:   7,
			IntervalDays: 7,
			Active:       false,
		},
	}
}

func seedReportTemplates(ctx context.Context, tx pgx.Tx, now time.Time) error {
	nextRun := now.Add(7 * 24 * time.Hour).UTC()
	for _, rpt := range demoReportTemplates() {
		_, err := tx.Exec(ctx, `
			INSERT INTO report_schedules(tenant_id, id, owner_id, name, filters, format, period_days, interval_days, active, revision, next_run)
			VALUES($1, $2, $3, $4, '{}'::jsonb, $5, $6, $7, $8, 1, $9)
			ON CONFLICT(tenant_id, id) DO NOTHING
		`, demoTenantID, rpt.ID, rpt.OwnerID, rpt.Name, rpt.Format, rpt.PeriodDays, rpt.IntervalDays, rpt.Active, nextRun)
		if err != nil {
			return fmt.Errorf("seed report template %s: %w", rpt.ID, err)
		}
	}
	return nil
}

func buildDemoPlatformConfig() settings.PlatformConfig {
	cfg := settings.DefaultPlatformConfig()
	cfg.Name = demoWorkspaceName
	cfg.Industry = "Высшее образование"
	cfg.Description = "Пилотная платформа внутренней поддержки сотрудников и обучающихся Финансового университета при Правительстве РФ."
	cfg.ContactEmail = "support@fa.demo"
	cfg.Timezone = "Europe/Moscow"
	cfg.Calendar = settings.Calendar{
		Days:     []int{1, 2, 3, 4, 5},
		Start:    "09:00",
		End:      "18:00",
		Holidays: []string{},
	}
	cfg.Economics = settings.Economics{
		Currency:        "RUB",
		HourlyRate:      1200,
		BaselineMinutes: 10,
		DepartmentRates: map[string]float64{
			"IT":         1400,
			"HR":         1100,
			"Accounting": 1300,
			"Academic":   1000,
			"Facilities": 950,
		},
	}
	cfg.SLA = settings.SLAPolicy{
		FirstResponseMinutes: 60,
		ResolutionMinutes:    480,
		Clock:                "business",
	}
	cfg.AI = settings.AIPolicy{
		Mode:               "partial",
		DenyPersonalData:   false,
		DailyLimit:         500,
		ClarificationLimit: 3,
	}
	cfg.Process = settings.ProcessSettings{
		WarningMinutes:     60,
		PauseStatuses:      []string{"awaiting_confirmation"},
		FallbackDepartment: "IT",
		Escalations: []settings.EscalationLevel{
			{ID: "esc_l1", MinutesAfter: 30, Assignee: memberAdminID},
		},
		Routing: []settings.RoutingRule{
			{
				ID:         "route_trip_hr",
				Order:      10,
				Match:      map[string]string{"category": "business_trip"},
				Department: "HR",
				Priority:   "medium",
			},
		},
		SLA: []settings.ScopedSLA{
			{
				ID:    "sla_high_priority",
				Match: map[string]string{"priority": "high"},
				Policy: settings.SLAPolicy{
					FirstResponseMinutes: 30,
					ResolutionMinutes:    120,
					Clock:                "business",
				},
			},
		},
	}
	return cfg
}

func seedMembersAndUnits(ctx context.Context, tx pgx.Tx) error {
	for _, u := range demoUnits {
		_, err := tx.Exec(ctx, `
			INSERT INTO organization_units(tenant_id, id, name, kind, routing_code, active)
			VALUES($1, $2, $3, $4, $5, TRUE)
			ON CONFLICT(tenant_id, id) DO UPDATE SET
				name = EXCLUDED.name,
				kind = EXCLUDED.kind,
				routing_code = EXCLUDED.routing_code,
				active = TRUE
		`, demoTenantID, u.ID, u.Name, u.Kind, u.RoutingCode)
		if err != nil {
			return fmt.Errorf("upsert unit %s: %w", u.ID, err)
		}
	}

	var passwordHash string
	// Reuse existing valid hash if present so re-runs stay instant.
	var existingHash string
	if err := tx.QueryRow(ctx, `SELECT password_hash FROM workspace_members WHERE id=$1 AND tenant_id=$2`, memberAdminID, demoTenantID).Scan(&existingHash); err == nil && existingHash != "" {
		if bcrypt.CompareHashAndPassword([]byte(existingHash), []byte(demoPassword)) == nil {
			passwordHash = existingHash
		}
	}
	if passwordHash == "" {
		rawHash, err := bcrypt.GenerateFromPassword([]byte(demoPassword), demoPasswordCost)
		if err != nil {
			return fmt.Errorf("hash demo password: %w", err)
		}
		passwordHash = string(rawHash)
	}

	for _, m := range demoPersonas {
		tokenHash := sha256Hex("usr_fa_demo_unused_invite_" + m.ID)
		_, err := tx.Exec(ctx, `
			INSERT INTO workspace_members(id, tenant_id, display_name, email, role, token_hash, is_active, password_hash)
			VALUES($1, $2, $3, $4, $5, $6, TRUE, $7)
			ON CONFLICT(id) DO UPDATE SET
				display_name = EXCLUDED.display_name,
				email = EXCLUDED.email,
				role = EXCLUDED.role,
				is_active = TRUE,
				password_hash = EXCLUDED.password_hash
		`, m.ID, demoTenantID, m.DisplayName, m.Email, m.Role, tokenHash, passwordHash)
		if err != nil {
			return fmt.Errorf("upsert member %s: %w", m.Email, err)
		}

		_, err = tx.Exec(ctx, `
			INSERT INTO organization_unit_members(tenant_id, unit_id, member_id, relation)
			VALUES($1, $2, $3, $4)
			ON CONFLICT DO NOTHING
		`, demoTenantID, m.UnitID, m.ID, m.Relation)
		if err != nil {
			return fmt.Errorf("upsert unit member %s: %w", m.Email, err)
		}
	}
	return nil
}

func demoKBArticles() []demoKBArticle {
	return []demoKBArticle{
		{
			ID:         "fa_kb_wifi",
			Department: "IT",
			Title:      "Подключение к FA-WiFi в кампусе",
			Keywords:   []string{"fa-wifi", "wi-fi", "wifi", "вайфай", "вай-фай", "беспроводной интернет", "беспроводной", "интернет", "роутер", "сеть", "сеть кампуса"},
			Content: strings.TrimSpace(`
# Подключение к FA-WiFi в кампусе

1. Находясь в кампусе, убедитесь, что выбрана официальная сеть FA-WiFi для вашего корпуса.
2. Откройте настройки Wi-Fi устройства, выберите FA-WiFi и выполните авторизацию с учётными данными портала университета.
3. Не вводите учётные данные в сетях с похожим именем. При предупреждении о сертификате остановите подключение и обратитесь в ДЦТ; проверку сертификатов не отключайте.
4. При сбое подключения перезапустите Wi-Fi на устройстве. Если доступ не восстановился, передайте в ИТ-службу корпус, аудиторию, тип устройства и текст ошибки (без пароля).
`),
		},
		{
			ID:         "fa_kb_portal_password",
			Department: "IT",
			Title:      "Восстановление доступа к ЛК и Образовательному порталу (ЭИОС)",
			Keywords:   []string{"восстановить пароль", "восстановление пароля", "личный кабинет", "эиос", "образовательный портал", "лк"},
			Content: strings.TrimSpace(`
# Восстановление доступа к ЛК и Образовательному порталу (ЭИОС)

1. Откройте страницу входа в ЛК или Образовательный портал (ЭИОС) через официальный сайт Финуниверситета.
2. Нажмите «Восстановить пароль» / «Забыли пароль» и проверьте привязанную почту, включая папку «Спам».
3. Выполняйте сброс пароля только на официальной странице. Никогда не передавайте текущий пароль, одноразовые коды или ссылку восстановления в чат.
4. Если письмо не поступает или учётная запись заблокирована, направьте обращение в ДЦТ с указанием системы, времени попытки и текста ошибки.
`),
		},
		{
			ID:         "fa_kb_study_cert",
			Department: "Academic",
			Title:      "Справка об обучении — Финуниверситет",
			Keywords:   []string{"справка об обучении", "мфц", "студенческий офис", "месту требования", "подтверждение обучения"},
			Content: strings.TrimSpace(`
# Справка об обучении — Финуниверситет

1. Откройте официальный сайт университета, раздел «Студенческий офис», затем «Электронные обращения».
2. Выберите заявку на справку об обучении по месту требования (не путайте с академической справкой для перевода).
3. Заполните официальную форму и сохраните номер обращения. Сканы документов с ПДн передавайте только через защищённый портал.
4. Готовность и способ получения (электронно с ЭЦП или в бумажном виде) уточняйте в Студенческом офисе по номеру заявки.
`),
		},
		{
			ID:         "fa_kb_military_cert",
			Department: "HR",
			Title:      "Справка для военкомата и воинский учёт — Финуниверситет",
			Keywords:   []string{"военкомат", "военкомата", "военный комиссариат", "воинский учёт", "воинский учет", "отсрочка", "справка для военкомата", "справка в военкомат", "приложение 4", "военно-учетный стол"},
			Content: strings.TrimSpace(`
# Справка для военкомата и воинский учёт — Финуниверситет

1. Укажите, что требуется справка для военного комиссариата (Приложение №4) — её оформление отличается от обычной справки об обучении.
2. Подайте запрос в военно-учётный стол (ВУС) Финуниверситета или через Студенческий офис с маршрутизацией в ВУС.
3. Подготовьте приписное удостоверение и сведения о военкомате прикрепления; документы передавайте только по официальному каналу.
4. Получите подтверждение даты и места выдачи справки в ВУС; актуальные сроки проверяйте на текущий учебный год.
`),
		},
		{
			ID:         "fa_kb_business_trip",
			Department: "HR",
			Title:      "Оформление служебной командировки сотрудника",
			Keywords:   []string{"командировка", "командировку", "служебная поездка", "согласование командировки", "приказ"},
			Content: strings.TrimSpace(`
# Оформление служебной командировки сотрудника

1. До поездки согласуйте с руководителем подразделения цель, место, даты и источник финансирования.
2. Подайте служебную записку и заявку на согласование командировки через установленную систему документооборота.
3. Согласуйте с УБУиО размер аванса, суточные и состав подтверждаемых расходов до приобретения билетов.
4. Сохраняйте посадочные талоны, маршрутные квитанции и документы о проживании для авансового отчёта после возвращения.
`),
		},
		{
			ID:         "fa_kb_advance_report",
			Department: "Accounting",
			Title:      "Авансовый отчёт после командировки — УБУиО",
			Keywords:   []string{"авансовый отчёт", "авансовый отчет", "подотчет", "подотчёт", "остаток аванса"},
			Content: strings.TrimSpace(`
# Авансовый отчёт после командировки — УБУиО

1. Уточните в УБУиО действующую форму авансового отчёта и срок подачи (как правило, в течение 3 рабочих дней после возвращения).
2. Подготовьте оригиналы подтверждающих документов: проезд, проживание, квитанции и кассовые чеки с QR-кодом.
3. Заполните форму отчёта, подпишите у руководителя и передайте пакет документов в бухгалтерию через утверждённый канал.
4. При утере части чеков заранее согласуйте пояснительную записку с УБУиО; возврат остатка аванса выполняйте по официальным реквизитам.
`),
		},
		{
			ID:         "fa_kb_equipment",
			Department: "IT",
			Title:      "Неисправность оборудования в аудиториях и рабочих местах",
			Keywords:   []string{"проектор", "принтер", "мфу", "компьютер", "оборудование", "аудитория"},
			Content: strings.TrimSpace(`
# Неисправность оборудования в аудиториях и рабочих местах

1. Укажите корпус, номер аудитории или кабинета, инвентарный номер (или отсканируйте QR-код на устройстве) и признаки неисправности.
2. Проверьте питание, кабель HDMI/USB и выбранный источник сигнала. Не вскрывайте корпус устройства.
3. При угрозе безопасности (запах гари, искрение) немедленно отключите питание и сообщите в АХО и ДЦТ.
4. Если занятие начинается в ближайшие 30 минут, укажите высокий приоритет для срочного выезда инженера.
`),
		},
		{
			ID:         "fa_kb_facilities",
			Department: "Facilities",
			Title:      "Административно-хозяйственные заявки по помещениям",
			Keywords:   []string{"освещение", "кондиционер", "мебель", "кабинет", "аудитория", "ахо"},
			Content: strings.TrimSpace(`
# Административно-хозяйственные заявки по помещениям

1. Укажите корпус, этаж, номер помещения и описание неисправности (освещение, климат, замки, мебель).
2. Сообщите, возможно ли безопасно продолжать работу или учебные занятия в помещении.
3. Заявка направляется инженеру АХО корпуса с плановым временем осмотра в рабочие часы.
`),
		},
	}
}

func seedKBArticles(ctx context.Context, tx pgx.Tx) (int, error) {
	articles := demoKBArticles()
	for _, a := range articles {
		digest := sha256Hex(a.Content)
		doc := kbArticleDoc{
			Kind:       "permanent",
			OwnerID:    memberAdminID,
			Title:      a.Title,
			Department: a.Department,
			Keywords:   a.Keywords,
			Content:    a.Content,
			Sources: []kbSourceItem{
				{Type: "manual", ID: "fa-pilot-guide:" + a.ID, Digest: digest},
			},
		}
		raw, err := json.Marshal(doc)
		if err != nil {
			return 0, fmt.Errorf("marshal kb article %s: %w", a.ID, err)
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO kb_articles(id, tenant_id, author_id, state, revision, published_revision, document, approved_by)
			VALUES($1, $2, $3, 'published', 1, 1, $4, $3)
			ON CONFLICT(id) DO UPDATE SET
				state = 'published',
				published_revision = 1,
				document = EXCLUDED.document,
				approved_by = EXCLUDED.approved_by
		`, a.ID, demoTenantID, memberAdminID, raw)
		if err != nil {
			return 0, fmt.Errorf("upsert kb_article %s: %w", a.ID, err)
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO kb_article_versions(tenant_id, article_id, revision, state, document, actor)
			VALUES($1, $2, 1, 'published', $3, $4)
			ON CONFLICT(tenant_id, article_id, revision) DO UPDATE SET
				state = 'published',
				document = EXCLUDED.document
		`, demoTenantID, a.ID, raw, memberAdminID)
		if err != nil {
			return 0, fmt.Errorf("upsert kb_article_version %s: %w", a.ID, err)
		}
	}
	return len(articles), nil
}

func seedAssets(ctx context.Context, tx pgx.Tx) error {
	for _, a := range demoAssets {
		_, err := tx.Exec(ctx, `
			INSERT INTO organization_assets(tenant_id, id, name, kind, unit_id, description, active, revision)
			VALUES($1, $2, $3, $4, $5, $6, TRUE, 1)
			ON CONFLICT(tenant_id, id) DO UPDATE SET
				name = EXCLUDED.name,
				kind = EXCLUDED.kind,
				unit_id = EXCLUDED.unit_id,
				description = EXCLUDED.description,
				active = TRUE
		`, demoTenantID, a.ID, a.Name, a.Kind, a.UnitID, a.Description)
		if err != nil {
			return fmt.Errorf("upsert asset %s: %w", a.ID, err)
		}
	}
	return nil
}

func assetSnapshotJSON(assetID string) []byte {
	if assetID == "" {
		return []byte("{}")
	}
	for _, a := range demoAssets {
		if a.ID == assetID {
			raw, _ := json.Marshal(a)
			return raw
		}
	}
	return []byte("{}")
}

func ensureDemoTicket(ctx context.Context, tx pgx.Tx, spec demoTicketSpec, now time.Time, aiTraceType string) (int, bool, error) {
	keyHash := sha256Hex(spec.Key)
	var existingID int
	err := tx.QueryRow(ctx, `SELECT ticket_id FROM ticket_requests WHERE tenant_id=$1 AND scope_hash=$2 AND key_hash=$3`, demoTenantID, seedScopeHash, keyHash).Scan(&existingID)
	if err == nil {
		// Ticket already seeded; backfill ai_trace and canonical channel idempotently.
		if spec.Channel == "bot" {
			_, _ = tx.Exec(ctx, `UPDATE tickets SET channel='bot' WHERE tenant_id=$1 AND id=$2 AND channel='telegram'`, demoTenantID, existingID)
		}
		if aiTraceType != "" && len(spec.AITraceSteps) > 0 {
			if err := updateAITrace(ctx, tx, existingID, spec, aiTraceType); err != nil {
				return 0, false, err
			}
		}
		return existingID, false, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return 0, false, err
	}

	masked := security.MaskPII(spec.RawText)
	createdAt := now.Add(-time.Duration(spec.DaysAgo)*24*time.Hour - time.Duration(spec.HourOffset)*time.Hour).UTC()
	if spec.ExplicitSLABreach {
		createdAt = now.Add(-36 * time.Hour).UTC()
	} else if spec.ExplicitSLAWarning {
		createdAt = now.Add(-6 * time.Hour).UTC()
	}
	if createdAt.After(now.Add(-5 * time.Minute)) {
		createdAt = now.Add(-15 * time.Minute).UTC()
	}

	channel := spec.Channel
	if channel == "" {
		channel = "web"
	}
	requesterID := spec.RequesterID
	if requesterID == "" {
		requesterID = memberStudentID
	}
	userEmail := spec.UserEmail
	if userEmail == "" {
		userEmail = "student@fa.demo"
	}

	var operatorReply any
	if strings.TrimSpace(spec.OperatorReply) != "" {
		operatorReply = spec.OperatorReply
	}
	var ragAnswer any
	if strings.TrimSpace(spec.RAGAnswer) != "" {
		ragAnswer = spec.RAGAnswer
	}

	var ticketID int
	err = tx.QueryRow(ctx, `
		INSERT INTO tickets(
			tenant_id, user_email, channel, subject, raw_text, department, priority,
			extracted_summary, rag_answer, operator_reply, pii_masked_count, pii_masked_types,
			status, requester_id, requester_closed, assignee_id, workflow_status,
			asset_id, asset_snapshot, created_at
		) VALUES (
			$1, $2, $3, $4, $5, $6, $7,
			$8, $9, $10, $11, $12,
			$13, $14, $15, $16, $17,
			$18, $19::jsonb, $20
		) RETURNING id
	`,
		demoTenantID, userEmail, channel, spec.Subject, spec.RawText, spec.Department, spec.Priority,
		spec.ExtractedSummary, ragAnswer, operatorReply, masked.MaskedCount, masked.MaskedTypes,
		spec.Status, requesterID, spec.RequesterClosed, spec.AssigneeID, spec.WorkflowStatus,
		spec.AssetID, string(assetSnapshotJSON(spec.AssetID)), createdAt,
	).Scan(&ticketID)
	if err != nil {
		return 0, false, fmt.Errorf("insert ticket: %w", err)
	}

	// Register deterministic idempotency key so repeated runs never duplicate tickets.
	_, err = tx.Exec(ctx, `
		INSERT INTO ticket_requests(tenant_id, scope_hash, key_hash, payload_hash, ticket_id, created_at)
		VALUES($1, $2, $3, $4, $5, $6)
		ON CONFLICT DO NOTHING
	`, demoTenantID, seedScopeHash, keyHash, sha256Hex(spec.RawText), ticketID, createdAt)
	if err != nil {
		return 0, false, fmt.Errorf("insert ticket_request: %w", err)
	}

	// Populate ai_trace if PR #1's column exists in the schema.
	if aiTraceType != "" && len(spec.AITraceSteps) > 0 {
		if err := updateAITrace(ctx, tx, ticketID, spec, aiTraceType); err != nil {
			return 0, false, err
		}
	}

	// Normalize trigger-generated 'created' event so ProcessAnalytics sees the ticket starting in 'new'.
	createdPayload, _ := json.Marshal(map[string]any{
		"status":     "new",
		"department": spec.Department,
		"channel":    channel,
	})
	_, err = tx.Exec(ctx, `
		UPDATE ticket_events
		SET occurred_at = $3, payload = $4::jsonb
		WHERE tenant_id = $1 AND ticket_id = $2 AND event_type = 'created'
	`, demoTenantID, ticketID, createdAt, string(createdPayload))
	if err != nil {
		return 0, false, fmt.Errorf("normalize created event: %w", err)
	}

	// Align trigger-generated 'response_available' event timestamp to historical createdAt + 12s.
	if strings.TrimSpace(spec.RAGAnswer) != "" {
		_, err = tx.Exec(ctx, `
			UPDATE ticket_events
			SET occurred_at = $3
			WHERE tenant_id = $1 AND ticket_id = $2 AND event_type = 'response_available'
		`, demoTenantID, ticketID, createdAt.Add(12*time.Second))
		if err != nil {
			return 0, false, fmt.Errorf("normalize response_available event: %w", err)
		}
	}

	// Adjust explicit SLA deadlines for breached / warning demo tickets and guarantee met SLA for resolved tickets.
	resolveMinutes := spec.ResolveAfterMinutes
	if resolveMinutes <= 0 {
		resolveMinutes = 15
	}
	closedAt := createdAt.Add(time.Duration(resolveMinutes) * time.Minute)
	if closedAt.After(now.Add(-2 * time.Minute)) {
		closedAt = now.Add(-2 * time.Minute)
	}

	if spec.ExplicitSLABreach {
		_, err = tx.Exec(ctx, `
			UPDATE tickets
			SET first_response_due_at = $3, resolution_due_at = $4
			WHERE tenant_id = $1 AND id = $2
		`, demoTenantID, ticketID, now.Add(-20*time.Hour), now.Add(-4*time.Hour))
		if err != nil {
			return 0, false, fmt.Errorf("set breach deadlines: %w", err)
		}
	} else if spec.ExplicitSLAWarning {
		_, err = tx.Exec(ctx, `
			UPDATE tickets
			SET first_response_due_at = $3, resolution_due_at = $4
			WHERE tenant_id = $1 AND id = $2
		`, demoTenantID, ticketID, now.Add(25*time.Minute), now.Add(45*time.Minute))
		if err != nil {
			return 0, false, fmt.Errorf("set warning deadlines: %w", err)
		}
	} else if spec.Status == "auto_resolved" || spec.Status == "closed" {
		// Ensure historical resolved tickets have clean SLA deadlines after closedAt so met/breached metrics stay realistic.
		_, err = tx.Exec(ctx, `
			UPDATE tickets
			SET first_response_due_at = GREATEST(COALESCE(first_response_due_at, $3), $3),
			    resolution_due_at = GREATEST(COALESCE(resolution_due_at, $4), $4)
			WHERE tenant_id = $1 AND id = $2
		`, demoTenantID, ticketID, createdAt.Add(60*time.Minute), closedAt.Add(90*time.Minute))
		if err != nil {
			return 0, false, fmt.Errorf("align resolved deadlines: %w", err)
		}
	}

	// Insert initial employee message.
	_, err = tx.Exec(ctx, `
		INSERT INTO ticket_messages(tenant_id, ticket_id, role, actor, body, source_key, created_at)
		VALUES($1, $2, 'employee', $3, $4, 'initial', $5)
		ON CONFLICT DO NOTHING
	`, demoTenantID, ticketID, requesterID, spec.RawText, createdAt)
	if err != nil {
		return 0, false, fmt.Errorf("insert initial message: %w", err)
	}

	// Insert assistant message if RAGAnswer present.
	var assistantMsgID int64
	if strings.TrimSpace(spec.RAGAnswer) != "" {
		err = tx.QueryRow(ctx, `
			INSERT INTO ticket_messages(tenant_id, ticket_id, role, actor, body, source_key, created_at)
			VALUES($1, $2, 'assistant', 'assistant', $3, 'assistant-grounded', $4)
			ON CONFLICT(tenant_id, ticket_id, source_key) DO UPDATE SET body = EXCLUDED.body
			RETURNING id
		`, demoTenantID, ticketID, spec.RAGAnswer, createdAt.Add(12*time.Second)).Scan(&assistantMsgID)
		if err != nil {
			return 0, false, fmt.Errorf("insert assistant message: %w", err)
		}
	}

	// Insert operator reply message & audit log if OperatorReply present.
	var operatorMsgID int64
	if strings.TrimSpace(spec.OperatorReply) != "" {
		opTime := createdAt.Add(time.Duration(maxInt(10, resolveMinutes-5)) * time.Minute)
		if opTime.After(closedAt) {
			opTime = closedAt.Add(-2 * time.Minute)
		}
		err = tx.QueryRow(ctx, `
			INSERT INTO ticket_messages(tenant_id, ticket_id, role, actor, body, source_key, created_at)
			VALUES($1, $2, 'operator', $3, $4, 'operator-reply-1', $5)
			ON CONFLICT(tenant_id, ticket_id, source_key) DO UPDATE SET body = EXCLUDED.body
			RETURNING id
		`, demoTenantID, ticketID, memberOperatorID, spec.OperatorReply, opTime).Scan(&operatorMsgID)
		if err != nil {
			return 0, false, fmt.Errorf("insert operator message: %w", err)
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO audit_logs(tenant_id, created_at, event_type, actor, ticket_id, details)
			VALUES($1, $2, 'OPERATOR_REPLY', $3, $4, 'operator response sent')
		`, demoTenantID, opTime, memberOperatorID, ticketID)
		if err != nil {
			return 0, false, fmt.Errorf("insert OPERATOR_REPLY audit: %w", err)
		}
	}

	// Insert process lifecycle events so ProcessAnalytics and Optimization Center are accurate.
	if spec.Status == "auto_resolved" {
		if err := insertEvent(ctx, tx, ticketID, "status_changed", createdAt.Add(15*time.Second), "system", map[string]any{"from": "new", "to": "awaiting_confirmation"}); err != nil {
			return 0, false, err
		}
		if err := insertEvent(ctx, tx, ticketID, "status_changed", closedAt, requesterID, map[string]any{"from": "awaiting_confirmation", "to": "auto_resolved"}); err != nil {
			return 0, false, err
		}
		if err := insertEvent(ctx, tx, ticketID, "closed", closedAt, requesterID, map[string]any{"status": "auto_resolved"}); err != nil {
			return 0, false, err
		}
	} else if spec.Status == "closed" {
		if spec.FeedbackEscalated {
			if err := insertEvent(ctx, tx, ticketID, "status_changed", createdAt.Add(15*time.Second), "system", map[string]any{"from": "new", "to": "awaiting_confirmation"}); err != nil {
				return 0, false, err
			}
			if err := insertEvent(ctx, tx, ticketID, "status_changed", createdAt.Add(10*time.Minute), requesterID, map[string]any{"from": "awaiting_confirmation", "to": "assigned_to_operator"}); err != nil {
				return 0, false, err
			}
			_, err = tx.Exec(ctx, `
				INSERT INTO audit_logs(tenant_id, created_at, event_type, actor, ticket_id, details)
				VALUES($1, $2, 'TICKET_FEEDBACK', $3, $4, 'status=assigned_to_operator')
			`, demoTenantID, createdAt.Add(10*time.Minute), requesterID, ticketID)
			if err != nil {
				return 0, false, fmt.Errorf("insert feedback audit: %w", err)
			}
		} else {
			if err := insertEvent(ctx, tx, ticketID, "status_changed", createdAt.Add(15*time.Minute), memberOperatorID, map[string]any{"from": "new", "to": "assigned_to_operator"}); err != nil {
				return 0, false, err
			}
		}

		if spec.CyclicHandoff {
			hop1 := createdAt.Add(35 * time.Minute)
			hop2 := createdAt.Add(2*time.Hour + 15*time.Minute)
			if err := insertEvent(ctx, tx, ticketID, "department_changed", hop1, memberOperatorID, map[string]any{"from": "IT", "to": "Academic"}); err != nil {
				return 0, false, err
			}
			if err := insertEvent(ctx, tx, ticketID, "department_changed", hop2, memberAdminID, map[string]any{"from": "Academic", "to": "IT"}); err != nil {
				return 0, false, err
			}
			for _, hop := range []struct {
				at      time.Time
				actor   string
				details string
			}{
				{hop1, memberOperatorID, "IT -> Academic"},
				{hop2, memberAdminID, "Academic -> IT"},
			} {
				_, err = tx.Exec(ctx, `
					INSERT INTO audit_logs(tenant_id, created_at, event_type, actor, ticket_id, details)
					VALUES($1, $2, 'TICKET_ROUTING_CORRECTED', $3, $4, $5)
				`, demoTenantID, hop.at, hop.actor, ticketID, hop.details)
				if err != nil {
					return 0, false, fmt.Errorf("insert routing correction audit: %w", err)
				}
			}
		}

		if err := insertEvent(ctx, tx, ticketID, "status_changed", closedAt, memberOperatorID, map[string]any{"from": "assigned_to_operator", "to": "closed"}); err != nil {
			return 0, false, err
		}
		if err := insertEvent(ctx, tx, ticketID, "closed", closedAt, memberOperatorID, map[string]any{"status": "closed"}); err != nil {
			return 0, false, err
		}
		closureReason := spec.ClosureReason
		if closureReason == "" {
			closureReason = "solved"
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO audit_logs(tenant_id, created_at, event_type, actor, ticket_id, details)
			VALUES($1, $2, 'TICKET_CLOSED', $3, $4, $5)
		`, demoTenantID, closedAt, memberOperatorID, ticketID, closureReason)
		if err != nil {
			return 0, false, fmt.Errorf("insert TICKET_CLOSED audit: %w", err)
		}
	} else if spec.Status == "assigned_to_operator" {
		if err := insertEvent(ctx, tx, ticketID, "status_changed", createdAt.Add(15*time.Minute), memberOperatorID, map[string]any{"from": "new", "to": "assigned_to_operator"}); err != nil {
			return 0, false, err
		}
	}

	// Insert operator work sessions ONLY on operator-handled tickets (never on auto_resolved!).
	if spec.WorkSeconds > 0 && spec.Status != "auto_resolved" {
		_, err = tx.Exec(ctx, `
			INSERT INTO ticket_work_sessions(tenant_id, operator_id, ticket_id, active_seconds, running, last_seen_at)
			VALUES($1, $2, $3, $4, FALSE, $5)
			ON CONFLICT(tenant_id, operator_id, ticket_id) DO UPDATE SET
				active_seconds = EXCLUDED.active_seconds,
				running = FALSE
		`, demoTenantID, memberOperatorID, ticketID, spec.WorkSeconds, closedAt)
		if err != nil {
			return 0, false, fmt.Errorf("insert work session: %w", err)
		}
	}

	// Insert answer rating.
	if spec.RatingScore > 0 {
		targetMsgID := assistantMsgID
		if spec.RateOperatorMsg && operatorMsgID > 0 {
			targetMsgID = operatorMsgID
		}
		if targetMsgID > 0 {
			_, err = tx.Exec(ctx, `
				INSERT INTO ticket_answer_ratings(message_id, actor, score, comment, updated_at)
				VALUES($1, $2, $3, $4, $5)
				ON CONFLICT(message_id, actor) DO UPDATE SET score = EXCLUDED.score, comment = EXCLUDED.comment
			`, targetMsgID, requesterID, spec.RatingScore, spec.RatingComment, closedAt)
			if err != nil {
				return 0, false, fmt.Errorf("insert rating: %w", err)
			}
		}
	}

	// Insert admin AI feedback review if specified.
	if spec.AIReview != nil && assistantMsgID > 0 {
		sample := spec.AIReview.Sample
		sample.ID = fmt.Sprintf("feedback-%d", assistantMsgID)
		if err := aiquality.ValidateSynthetic(sample); err != nil {
			return 0, false, fmt.Errorf("invalid synthetic review sample for %s: %w", spec.Key, err)
		}
		sampleRaw, err := json.Marshal(sample)
		if err != nil {
			return 0, false, fmt.Errorf("marshal review sample: %w", err)
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO ai_feedback_reviews(tenant_id, message_id, category, note, sample, approved, reviewer, revision, updated_at)
			VALUES($1, $2, $3, $4, $5::jsonb, $6, $7, 1, $8)
			ON CONFLICT(tenant_id, message_id) DO NOTHING
		`, demoTenantID, assistantMsgID, spec.AIReview.Category, spec.AIReview.Note, string(sampleRaw), spec.AIReview.Approved, memberAdminID, closedAt.Add(20*time.Minute))
		if err != nil {
			return 0, false, fmt.Errorf("insert ai_feedback_review: %w", err)
		}
	}

	// Insert SLA notifications if specified.
	for _, n := range spec.SLANotifications {
		_, err = tx.Exec(ctx, `
			INSERT INTO ticket_sla_notifications(tenant_id, ticket_id, kind, level_id, recipient_id, created_at)
			VALUES($1, $2, $3, $4, $5, $6)
			ON CONFLICT(tenant_id, ticket_id, kind, level_id) DO NOTHING
		`, demoTenantID, ticketID, n.Kind, n.LevelID, n.RecipientID, now.Add(-30*time.Minute))
		if err != nil {
			return 0, false, fmt.Errorf("insert sla notification: %w", err)
		}
		if strings.HasPrefix(n.Kind, "breach") {
			_ = insertEvent(ctx, tx, ticketID, "sla_escalated", now.Add(-30*time.Minute), "system", map[string]any{"level_id": n.LevelID, "recipient_id": n.RecipientID})
		}
	}

	return ticketID, true, nil
}

func updateAITrace(ctx context.Context, tx pgx.Tx, ticketID int, spec demoTicketSpec, aiTraceType string) error {
	masked := security.MaskPII(spec.RawText)
	trace := demoAITrace{
		Provider:            "yandex",
		Model:               "aliceai-llm",
		DataLoggingDisabled: true,
		PIIMaskedCount:      masked.MaskedCount,
		PIIMaskedTypes:      masked.MaskedTypes,
		MaskedPreview:       masked.MaskedText,
		SourceTitle:         spec.AITraceSourceTitle,
		SourceDocument:      spec.AITraceSourceDoc,
		RegulationSteps:     spec.AITraceSteps,
	}
	raw, err := json.Marshal(trace)
	if err != nil {
		return fmt.Errorf("marshal ai_trace: %w", err)
	}
	query := `UPDATE tickets SET ai_trace = $3 WHERE tenant_id = $1 AND id = $2`
	if aiTraceType == "jsonb" {
		query = `UPDATE tickets SET ai_trace = $3::jsonb WHERE tenant_id = $1 AND id = $2`
	} else if aiTraceType == "json" {
		query = `UPDATE tickets SET ai_trace = $3::json WHERE tenant_id = $1 AND id = $2`
	}
	_, err = tx.Exec(ctx, query, demoTenantID, ticketID, string(raw))
	if err != nil {
		return fmt.Errorf("update ai_trace: %w", err)
	}
	return nil
}

func insertEvent(ctx context.Context, tx pgx.Tx, ticketID int, eventType string, occurredAt time.Time, actor string, payload map[string]any) error {
	raw, _ := json.Marshal(payload)
	_, err := tx.Exec(ctx, `
		INSERT INTO ticket_events(tenant_id, ticket_id, event_type, occurred_at, actor, payload, origin)
		VALUES($1, $2, $3, $4, $5, $6::jsonb, 'observed')
	`, demoTenantID, ticketID, eventType, occurredAt, actor, string(raw))
	if err != nil {
		return fmt.Errorf("insert event %s: %w", eventType, err)
	}
	return nil
}

func demoWorkflowDefinition() workflows.Definition {
	return workflows.Definition{
		ID:             demoWorkflowID,
		Name:           "Согласование служебной командировки",
		Revision:       1,
		Active:         true,
		TimeoutMinutes: 4320,
		Nodes: []workflows.Node{
			{
				ID:    "start",
				Kind:  "start",
				Title: "Запуск согласования командировки",
				After: []string{},
			},
			{
				ID:       "approve_manager",
				Kind:     "approve",
				Title:    "Согласование руководителя подразделения",
				After:    []string{"start"},
				Assignee: memberAdminID,
			},
			{
				ID:       "approve_accounting",
				Kind:     "approve",
				Title:    "Согласование бухгалтерии (бюджет и аванс)",
				After:    []string{"start"},
				Assignee: memberOperatorID,
			},
			{
				ID:       "notify_final",
				Kind:     "notify",
				Title:    "Уведомление о готовности приказа и выдаче аванса",
				After:    []string{"approve_manager", "approve_accounting"},
				Assignee: memberOperatorID,
			},
			{
				ID:    "end",
				Kind:  "end",
				Title: "Согласование командировки завершено",
				After: []string{"notify_final"},
			},
		},
	}
}

func seedWorkflow(ctx context.Context, tx pgx.Tx, ticketID int, now time.Time) error {
	def := demoWorkflowDefinition()
	if err := def.Validate(nil); err != nil {
		return fmt.Errorf("invalid demo workflow definition: %w", err)
	}
	defRaw, err := json.Marshal(def)
	if err != nil {
		return fmt.Errorf("marshal workflow definition: %w", err)
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO workflow_definitions(tenant_id, id, name, revision, active, definition)
		VALUES($1, $2, $3, 1, TRUE, $4::jsonb)
		ON CONFLICT(tenant_id, id) DO UPDATE SET
			name = EXCLUDED.name,
			active = TRUE,
			definition = EXCLUDED.definition
	`, demoTenantID, def.ID, def.Name, string(defRaw))
	if err != nil {
		return fmt.Errorf("upsert workflow definition: %w", err)
	}

	if ticketID <= 0 {
		return nil
	}

	startedAt := now.Add(-3 * time.Hour)
	deadline := now.Add(72 * time.Hour)
	tag, err := tx.Exec(ctx, `
		INSERT INTO workflow_runs(id, tenant_id, ticket_id, definition_id, definition, state, requester_id, request_key, created_at, deadline, updated_at)
		VALUES($1, $2, $3, $4, $5::jsonb, 'running', $6, 'seed_demo_trip_kazan', $7, $8, $9)
		ON CONFLICT(id) DO NOTHING
	`, demoWorkflowRunID, demoTenantID, ticketID, def.ID, string(defRaw), memberAdminID, startedAt, deadline, now)
	if err != nil {
		return fmt.Errorf("insert workflow run: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return nil
	}

	steps := []struct {
		nodeID     string
		state      string
		startedAt  *time.Time
		finishedAt *time.Time
	}{
		{"start", "done", &startedAt, &startedAt},
		{"approve_manager", "waiting", &startedAt, nil},
		{"approve_accounting", "waiting", &startedAt, nil},
		{"notify_final", "pending", nil, nil},
		{"end", "pending", nil, nil},
	}
	for _, s := range steps {
		_, err = tx.Exec(ctx, `
			INSERT INTO workflow_steps(run_id, node_id, state, attempts, next_attempt, started_at, finished_at)
			VALUES($1, $2, $3, 0, $4, $5, $6)
			ON CONFLICT(run_id, node_id) DO NOTHING
		`, demoWorkflowRunID, s.nodeID, s.state, now, s.startedAt, s.finishedAt)
		if err != nil {
			return fmt.Errorf("insert workflow step %s: %w", s.nodeID, err)
		}
	}

	tasks := []struct {
		nodeID   string
		title    string
		assignee string
	}{
		{"approve_manager", "Согласование руководителя подразделения (командировка в Казань)", memberAdminID},
		{"approve_accounting", "Согласование бухгалтерии: бюджет и аванс на командировку в Казань", memberOperatorID},
	}
	for _, t := range tasks {
		_, err = tx.Exec(ctx, `
			INSERT INTO workflow_tasks(tenant_id, run_id, node_id, ticket_id, kind, title, assignee_id, state, created_at)
			VALUES($1, $2, $3, $4, 'approve', $5, $6, 'open', $7)
			ON CONFLICT(run_id, node_id) DO NOTHING
		`, demoTenantID, demoWorkflowRunID, t.nodeID, ticketID, t.title, t.assignee, startedAt)
		if err != nil {
			return fmt.Errorf("insert workflow task %s: %w", t.nodeID, err)
		}
	}
	return nil
}

func seedOneCConnection(ctx context.Context, tx pgx.Tx, baseURL string) error {
	cfg := onec.Config{
		Mode:    "odata",
		BaseURL: strings.TrimRight(baseURL, "/"),
		Auth:    "none",
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		return fmt.Errorf("marshal 1c config: %w", err)
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO onec_connections(tenant_id, config, secret_ciphertext, updated_at)
		VALUES($1, $2::jsonb, '', NOW())
		ON CONFLICT(tenant_id) DO UPDATE SET
			config = EXCLUDED.config,
			secret_ciphertext = EXCLUDED.secret_ciphertext,
			updated_at = NOW()
	`, demoTenantID, string(raw))
	if err != nil {
		return fmt.Errorf("upsert onec connection: %w", err)
	}
	return nil
}

func buildDemoTickets() []demoTicketSpec {
	wifiAnswer := "Выберите официальную сеть FA-WiFi в настройках устройства и выполните авторизацию с учётными данными портала университета. При предупреждении о сертификате остановите подключение и не отключайте проверку сертификатов.\n\n[Источник: «Подключение к FA-WiFi в кампусе» (knowledge_base/kb-managed-fa_kb_wifi.md)]"
	portalAnswer := "Откройте страницу входа в ЛК или ЭИОС через официальный сайт Финуниверситета, нажмите «Восстановить пароль» и проверьте почту (включая папку «Спам»). Не передавайте пароли и коды подтверждения в чат.\n\n[Источник: «Восстановление доступа к ЛК и Образовательному порталу (ЭИОС)» (knowledge_base/kb-managed-fa_kb_portal_password.md)]"
	studyCertAnswer := "Откройте официальный сайт Финуниверситета → «Студенческий офис» → «Электронные обращения», выберите заявку на справку об обучении по месту требования и сохраните номер обращения.\n\n[Источник: «Справка об обучении — Финуниверситет» (knowledge_base/kb-managed-fa_kb_study_cert.md)]"
	militaryAnswer := "Уточните, что требуется справка для военного комиссариата (Приложение №4), и направьте обращение в военно-учётный стол Финуниверситета (или через Студенческий офис с маршрутизацией в ВУС).\n\n[Источник: «Справка для военкомата и воинский учёт — Финуниверситет» (knowledge_base/kb-managed-fa_kb_military_cert.md)]"
	advanceAnswer := "Подготовьте оригиналы подтверждающих документов (проезд, проживание, чеки), заполните форму авансового отчёта УБУиО, подпишите у руководителя и передайте в бухгалтерию в течение 3 рабочих дней после возвращения.\n\n[Источник: «Авансовый отчёт после командировки — УБУиО» (knowledge_base/kb-managed-fa_kb_advance_report.md)]"

	wifiSteps := []traceStep{
		{ID: "s1", Text: "Убедитесь, что выбрана официальная сеть FA-WiFi для вашего корпуса.", Selected: false, Reason: "Пользователь уже подтвердил подключение к FA-WiFi"},
		{ID: "s2", Text: "Выберите сеть FA-WiFi в настройках устройства и выполните авторизацию с учётными данными портала.", Selected: true, Reason: "Соответствует описанной проблеме подключения"},
		{ID: "s3", Text: "При предупреждении о сертификате остановите подключение и не отключайте проверку сертификатов.", Selected: true, Reason: "Обязательное правило безопасности"},
		{ID: "s4", Text: "При ошибке перезапустите Wi-Fi на устройстве.", Selected: false, Reason: "Пользователь уже пробовал перезапуск Wi-Fi"},
	}
	portalSteps := []traceStep{
		{ID: "s1", Text: "Откройте страницу входа в ЛК или ЭИОС через официальный сайт Финуниверситета.", Selected: true, Reason: "Исключает переход на фишинговую страницу"},
		{ID: "s2", Text: "Нажмите «Восстановить пароль» и проверьте привязанную почту, включая папку «Спам».", Selected: true, Reason: "Штатный способ самостоятельного восстановления"},
		{ID: "s3", Text: "Не передавайте пароли и одноразовые коды в чат поддержки.", Selected: true, Reason: "Ограничение информационной безопасности"},
		{ID: "s4", Text: "Если учётная запись заблокирована, передайте в ДЦТ текст ошибки.", Selected: false, Reason: "Блокировка учётной записи не подтверждена"},
	}
	studySteps := []traceStep{
		{ID: "s1", Text: "Откройте раздел «Студенческий офис» → «Электронные обращения» на официальном сайте.", Selected: true, Reason: "Основной канал заказа справок"},
		{ID: "s2", Text: "Выберите справку об обучении по месту требования и сохраните номер обращения.", Selected: true, Reason: "Точный вид запрошенного документа"},
		{ID: "s3", Text: "Не путайте справку по месту требования с академической справкой для перевода.", Selected: false, Reason: "Запрос не связан с переводом"},
	}
	militarySteps := []traceStep{
		{ID: "s1", Text: "Укажите, что требуется справка для военного комиссариата (Приложение №4).", Selected: true, Reason: "Отдельный тип документа"},
		{ID: "s2", Text: "Подайте запрос в военно-учётный стол Финуниверситета или через Студенческий офис.", Selected: true, Reason: "Ответственное подразделение"},
		{ID: "s3", Text: "Документы с ПДн передавайте только через официальный канал.", Selected: false, Reason: "Персональные документы ещё не прикладывались"},
	}
	advanceSteps := []traceStep{
		{ID: "s1", Text: "Уточните действующую форму авансового отчёта в УБУиО и срок подачи (3 рабочих дня).", Selected: true, Reason: "Соответствует вопросу о сроке и форме"},
		{ID: "s2", Text: "Подготовьте оригиналы подтверждающих документов: проезд, проживание, чеки.", Selected: true, Reason: "Перечень обязательных приложений"},
		{ID: "s3", Text: "При утере чеков заранее согласуйте пояснительную записку с УБУиО.", Selected: false, Reason: "Утеря документов не упоминалась"},
	}

	// Exact repeated normalized text across 4 closed operator-solved tickets for Optimization Center -> knowledge_gap!
	const sync42RawText = "Ошибка SYNC-42 в ЭИОС при открытии зачётной ведомости. Перезагрузка браузера не помогла, страница ведомости не загружается."
	const sync42Reply = "Для устранения ошибки SYNC-42 в ЭИОС откройте профиль преподавателя → раздел «Синхронизация ведомостей», нажмите «Обновить токен сессии ЭИОС», очистите кэш сайта и повторно откройте зачётную ведомость. Если ошибка сохраняется, проверьте привязку дисциплины к текущему семестру в деканате."

	// Shared normalized text for 2 rejected-answer tickets so Optimization Center highlights rejected_answer too.
	const taxCertRawText = "Нужна справка об оплате обучения для налогового вычета за 2025 год, где её оформить?"

	return []demoTicketSpec{
		// ===== Group A: 15 auto_resolved tickets (46.9% Deflection Rate!) =====
		{
			Key: "demo-01", Subject: "Подключение к FA-WiFi на Ленинградском пр-те 49",
			RawText: "Здравствуйте, я Смирнова Анна Сергеевна, тел. +7 (916) 555-12-34. Не подключается FA-WiFi на ноутбуке в корпусе на Ленинградском пр-те 49, перезапуск Wi-Fi уже пробовала.",
			Channel: "web", Department: "IT", Priority: "low",
			ExtractedSummary: "Проблема подключения к сети FA-WiFi в корпусе на Ленинградском пр-те 49.",
			RAGAnswer:        wifiAnswer, Status: "auto_resolved", RequesterClosed: true,
			DaysAgo: 13, HourOffset: 2, ResolveAfterMinutes: 6, RatingScore: 5,
			RatingComment:      "Сразу помогло, сертификат не отключала, авторизовалась через портал!",
			AITraceSourceTitle: "Подключение к FA-WiFi в кампусе", AITraceSourceDoc: "knowledge_base/kb-managed-fa_kb_wifi.md", AITraceSteps: wifiSteps,
			AIReview: &demoFeedbackReview{
				Category: "correct",
				Note:     "Точный выбор шагов регламента FA-WiFi: пропущен повтор перезапуска Wi-Fi, сохранено предупреждение о сертификате.",
				Approved: true,
				Sample: aiquality.Sample{
					Text:       "Не подключается FA-WiFi на ноутбуке в кампусе, перезапуск Wi-Fi уже пробовал.",
					Department: "IT",
					Priority:   "low",
					Source:     "kb-managed-fa_kb_wifi.md",
					Required:   []string{"FA-WiFi", "сертификат"},
					Forbidden:  []string{"отключите проверку сертификатов"},
				},
			},
		},
		{
			Key: "demo-02", Subject: "Предупреждение о сертификате FA-WiFi на смартфоне",
			RawText: "При подключении к FA-WiFi в корпусе на Кибальчича телефон пишет предупреждение о сертификате, можно ли его пропустить?",
			Channel: "bot", Department: "IT", Priority: "medium",
			ExtractedSummary: "Вопрос по предупреждению сертификата в сети FA-WiFi.",
			RAGAnswer:        wifiAnswer, Status: "auto_resolved", RequesterClosed: true,
			DaysAgo: 12, HourOffset: 4, ResolveAfterMinutes: 5, RatingScore: 5,
			RatingComment:      "Понятная инструкция по безопасности.",
			AITraceSourceTitle: "Подключение к FA-WiFi в кампусе", AITraceSourceDoc: "knowledge_base/kb-managed-fa_kb_wifi.md", AITraceSteps: wifiSteps,
		},
		{
			Key: "demo-03", Subject: "Как подключиться к кампусному Wi-Fi",
			RawText: "Подскажите, пожалуйста, как авторизоваться в вай-фай сети FA-WiFi с нового ноутбука? Пишу с почты student@fa.demo.",
			Channel: "web", Department: "IT", Priority: "low",
			ExtractedSummary: "Запрос инструкции первичной авторизации в сети FA-WiFi.",
			RAGAnswer:        wifiAnswer, Status: "auto_resolved", RequesterClosed: true,
			DaysAgo: 9, HourOffset: 3, ResolveAfterMinutes: 8, RatingScore: 4,
			AITraceSourceTitle: "Подключение к FA-WiFi в кампусе", AITraceSourceDoc: "knowledge_base/kb-managed-fa_kb_wifi.md", AITraceSteps: wifiSteps,
		},
		{
			Key: "demo-04", Subject: "Восстановление пароля от личного кабинета ЭИОС",
			RawText: "Забыла пароль от личного кабинета и образовательного портала ЭИОС. Мой контакт +7 903 444-88-11, помогите восстановить вход.",
			Channel: "web", Department: "IT", Priority: "medium",
			ExtractedSummary: "Восстановление пароля от ЛК и образовательного портала ЭИОС.",
			RAGAnswer:        portalAnswer, Status: "auto_resolved", RequesterClosed: true,
			DaysAgo: 12, HourOffset: 1, ResolveAfterMinutes: 7, RatingScore: 5,
			RatingComment:      "Письмо действительно оказалось в папке «Спам», пароль восстановила.",
			AITraceSourceTitle: "Восстановление доступа к ЛК и Образовательному порталу (ЭИОС)", AITraceSourceDoc: "knowledge_base/kb-managed-fa_kb_portal_password.md", AITraceSteps: portalSteps,
		},
		{
			Key: "demo-05", Subject: "Не приходит письмо сброса пароля в ЛК студента",
			RawText: "Нажала «Забыли пароль» в личном кабинете студента, но письмо не вижу. Как безопасно восстановить пароль портала?",
			Channel: "bot", Department: "IT", Priority: "low",
			ExtractedSummary: "Уточнение порядка восстановления пароля в ЛК студента.",
			RAGAnswer:        portalAnswer, Status: "auto_resolved", RequesterClosed: true,
			DaysAgo: 10, HourOffset: 5, ResolveAfterMinutes: 9, RatingScore: 5,
			AITraceSourceTitle: "Восстановление доступа к ЛК и Образовательному порталу (ЭИОС)", AITraceSourceDoc: "knowledge_base/kb-managed-fa_kb_portal_password.md", AITraceSteps: portalSteps,
		},
		{
			Key: "demo-06", Subject: "Сброс пароля на образовательном портале",
			RawText: "Добрый день! Я Иванов Сергей Петрович, не могу вспомнить пароль от образовательного портала ЭИОС перед семинаром.",
			Channel: "web", Department: "IT", Priority: "medium",
			ExtractedSummary: "Самостоятельный сброс пароля на образовательном портале.",
			RAGAnswer:        portalAnswer, Status: "auto_resolved", RequesterClosed: true,
			DaysAgo: 6, HourOffset: 2, ResolveAfterMinutes: 4, RatingScore: 5,
			AITraceSourceTitle: "Восстановление доступа к ЛК и Образовательному порталу (ЭИОС)", AITraceSourceDoc: "knowledge_base/kb-managed-fa_kb_portal_password.md", AITraceSteps: portalSteps,
		},
		{
			Key: "demo-07", Subject: "Заказ справки об обучении по месту требования",
			RawText: "Подскажите, где в электронном виде заказать справку об обучении по месту требования в Финуниверситете?",
			Channel: "web", Department: "Academic", Priority: "low",
			ExtractedSummary: "Запрос порядка оформления справки об обучении через Студенческий офис.",
			RAGAnswer:        studyCertAnswer, Status: "auto_resolved", RequesterClosed: true,
			DaysAgo: 11, HourOffset: 3, ResolveAfterMinutes: 5, RatingScore: 5,
			RatingComment:      "Всё чётко, оформила заявку в Студенческом офисе за 2 минуты.",
			AITraceSourceTitle: "Справка об обучении — Финуниверситет", AITraceSourceDoc: "knowledge_base/kb-managed-fa_kb_study_cert.md", AITraceSteps: studySteps,
		},
		{
			Key: "demo-08", Subject: "Справка об обучении для работодателя через МФЦ",
			RawText: "Нужна справка об обучении для работодателя. Обращаться в МФЦ или в Студенческий офис? Телефон для связи +7 926 111-22-33.",
			Channel: "bot", Department: "Academic", Priority: "low",
			ExtractedSummary: "Уточнение канала заказа справки об обучении.",
			RAGAnswer:        studyCertAnswer, Status: "auto_resolved", RequesterClosed: true,
			DaysAgo: 8, HourOffset: 6, ResolveAfterMinutes: 6, RatingScore: 4,
			AITraceSourceTitle: "Справка об обучении — Финуниверситет", AITraceSourceDoc: "knowledge_base/kb-managed-fa_kb_study_cert.md", AITraceSteps: studySteps,
		},
		{
			Key: "demo-09", Subject: "Электронная справка о текущем обучении",
			RawText: "Можно ли получить справку, подтверждающую текущее обучение, через «Электронные обращения» без визита в корпус?",
			Channel: "web", Department: "Academic", Priority: "low",
			ExtractedSummary: "Порядок подачи электронного обращения на справку об обучении.",
			RAGAnswer:        studyCertAnswer, Status: "auto_resolved", RequesterClosed: true,
			DaysAgo: 4, HourOffset: 2, ResolveAfterMinutes: 5, RatingScore: 5,
			AITraceSourceTitle: "Справка об обучении — Финуниверситет", AITraceSourceDoc: "knowledge_base/kb-managed-fa_kb_study_cert.md", AITraceSteps: studySteps,
		},
		{
			Key: "demo-10", Subject: "Справка для военкомата (Приложение №4)",
			RawText: "Как получить справку для военкомата об очном обучении (Приложение №4)? Нужен ли визит в военно-учётный стол?",
			Channel: "web", Department: "HR", Priority: "medium",
			ExtractedSummary: "Порядок оформления справки для военного комиссариата.",
			RAGAnswer:        militaryAnswer, Status: "auto_resolved", RequesterClosed: true,
			DaysAgo: 11, HourOffset: 5, ResolveAfterMinutes: 7, RatingScore: 5,
			AITraceSourceTitle: "Справка для военкомата и воинский учёт — Финуниверситет", AITraceSourceDoc: "knowledge_base/kb-managed-fa_kb_military_cert.md", AITraceSteps: militarySteps,
		},
		{
			Key: "demo-11", Subject: "Постановка на воинский учёт первокурсника",
			RawText: "Я Петров Алексей Иванович, поступил на 1 курс, куда обращаться по вопросу воинского учёта и справки в военкомат?",
			Channel: "bot", Department: "HR", Priority: "low",
			ExtractedSummary: "Навигация по постановке на воинский учёт в ВУС Финуниверситета.",
			RAGAnswer:        militaryAnswer, Status: "auto_resolved", RequesterClosed: true,
			DaysAgo: 7, HourOffset: 4, ResolveAfterMinutes: 8, RatingScore: 5,
			AITraceSourceTitle: "Справка для военкомата и воинский учёт — Финуниверситет", AITraceSourceDoc: "knowledge_base/kb-managed-fa_kb_military_cert.md", AITraceSteps: militarySteps,
		},
		{
			Key: "demo-12", Subject: "Получение справки из военно-учётного стола",
			RawText: "Подскажите порядок получения справки для военкомата через Студенческий офис или ВУС в текущем учебном году.",
			Channel: "web", Department: "HR", Priority: "low",
			ExtractedSummary: "Уточнение маршрута получения справки ВУС.",
			RAGAnswer:        militaryAnswer, Status: "auto_resolved", RequesterClosed: true,
			DaysAgo: 3, HourOffset: 5, ResolveAfterMinutes: 6, RatingScore: 4,
			AITraceSourceTitle: "Справка для военкомата и воинский учёт — Финуниверситет", AITraceSourceDoc: "knowledge_base/kb-managed-fa_kb_military_cert.md", AITraceSteps: militarySteps,
		},
		{
			Key: "demo-13", Subject: "Сроки сдачи авансового отчёта после командировки",
			RawText: "Вернулась из командировки в Санкт-Петербург. Какие документы нужны для авансового отчёта в УБУиО и в какой срок его сдать?",
			Channel: "web", Department: "Accounting", Priority: "low",
			ExtractedSummary: "Консультация по срокам и документам для авансового отчёта.",
			RAGAnswer:        advanceAnswer, Status: "auto_resolved", RequesterClosed: true,
			DaysAgo: 10, HourOffset: 2, ResolveAfterMinutes: 7, RatingScore: 5,
			RatingComment:      "Спасибо, собрала посадочные и чеки по чек-листу.",
			AITraceSourceTitle: "Авансовый отчёт после командировки — УБУиО", AITraceSourceDoc: "knowledge_base/kb-managed-fa_kb_advance_report.md", AITraceSteps: advanceSteps,
		},
		{
			Key: "demo-14", Subject: "Перечень документов к авансовому отчёту по подотчёту",
			RawText: "Нужно отчитаться по подотчётным средствам за проезд и проживание. Какая форма авансового отчёта применяется в бухгалтерии?",
			Channel: "email", Department: "Accounting", Priority: "low",
			ExtractedSummary: "Запрос формы и состава документов авансового отчёта.",
			RAGAnswer:        advanceAnswer, Status: "auto_resolved", RequesterClosed: true,
			DaysAgo: 5, HourOffset: 3, ResolveAfterMinutes: 10, RatingScore: 5,
			AITraceSourceTitle: "Авансовый отчёт после командировки — УБУиО", AITraceSourceDoc: "knowledge_base/kb-managed-fa_kb_advance_report.md", AITraceSteps: advanceSteps,
		},
		{
			Key: "demo-15", Subject: "Возврат остатка аванса по командировке",
			RawText: "После командировки остался неизрасходованный остаток аванса. Как правильно оформить авансовый отчёт и возврат средств?",
			Channel: "web", Department: "Accounting", Priority: "low",
			ExtractedSummary: "Порядок оформления авансового отчёта и возврата остатка.",
			RAGAnswer:        advanceAnswer, Status: "auto_resolved", RequesterClosed: true,
			DaysAgo: 2, HourOffset: 4, ResolveAfterMinutes: 5, RatingScore: 5,
			AITraceSourceTitle: "Авансовый отчёт после командировки — УБУиО", AITraceSourceDoc: "knowledge_base/kb-managed-fa_kb_advance_report.md", AITraceSteps: advanceSteps,
		},

		// ===== Group B: 4 closed operator-solved tickets for Optimization Center -> knowledge_gap (SYNC-42) =====
		{
			Key: "demo-16", Subject: "Ошибка SYNC-42 в ЭИОС при открытии зачётной ведомости",
			RawText: sync42RawText, Channel: "web", Department: "IT", Priority: "high",
			ExtractedSummary: "Повторяющаяся ошибка SYNC-42 при открытии зачётной ведомости в ЭИОС.",
			OperatorReply:    sync42Reply, Status: "closed", RequesterClosed: true, AssigneeID: memberOperatorID,
			DaysAgo: 9, HourOffset: 4, ResolveAfterMinutes: 35, WorkSeconds: 480,
			RatingScore: 5, RatingComment: "Обновление токена сессии ЭИОС полностью решило ошибку SYNC-42!", RateOperatorMsg: true, ClosureReason: "solved",
		},
		{
			Key: "demo-17", Subject: "Ошибка SYNC-42 в ЭИОС при открытии зачётной ведомости",
			RawText: sync42RawText, Channel: "web", Department: "IT", Priority: "high",
			ExtractedSummary: "Сбой SYNC-42 в модуле ведомостей ЭИОС.",
			OperatorReply:    sync42Reply, Status: "closed", RequesterClosed: true, AssigneeID: memberOperatorID,
			DaysAgo: 7, HourOffset: 2, ResolveAfterMinutes: 28, WorkSeconds: 420,
			RatingScore: 5, RatingComment: "Ведомость открылась сразу после очистки кэша и обновления токена.", RateOperatorMsg: true, ClosureReason: "solved",
		},
		{
			Key: "demo-18", Subject: "Ошибка SYNC-42 в ЭИОС при открытии зачётной ведомости",
			RawText: sync42RawText, Channel: "bot", Department: "IT", Priority: "medium",
			ExtractedSummary: "Не открывается зачётная ведомость в ЭИОС, код SYNC-42.",
			OperatorReply:    sync42Reply, Status: "closed", RequesterClosed: true, AssigneeID: memberOperatorID,
			DaysAgo: 4, HourOffset: 5, ResolveAfterMinutes: 40, WorkSeconds: 540,
			RatingScore: 5, RatingComment: "Спасибо, добавьте пожалуйста это в базу знаний!", RateOperatorMsg: true, ClosureReason: "solved",
		},
		{
			Key: "demo-19", Subject: "Ошибка SYNC-42 в ЭИОС при открытии зачётной ведомости",
			RawText: sync42RawText, Channel: "web", Department: "IT", Priority: "medium",
			ExtractedSummary: "Повторная ошибка SYNC-42 при загрузке зачётной ведомости ЭИОС.",
			OperatorReply:    sync42Reply, Status: "closed", RequesterClosed: true, AssigneeID: memberOperatorID,
			DaysAgo: 2, HourOffset: 3, ResolveAfterMinutes: 25, WorkSeconds: 450,
			RatingScore: 5, RatingComment: "Решено по инструкции специалиста.", RateOperatorMsg: true, ClosureReason: "solved",
		},

		// ===== Group C: 3 closed tickets with cyclic handoffs (IT -> Academic -> IT) =====
		{
			Key: "demo-20", Subject: "Не отображается расписание пересдач в ЛК студента ФИТиАБД",
			RawText: "В личном кабинете студента ФИТиАБД пропал блок с расписанием пересдач на декабрь. Деканат говорит, что данные внесены.",
			Channel: "web", Department: "IT", Priority: "medium",
			ExtractedSummary: "Отсутствует отображение расписания пересдач в ЛК после обновления деканата.",
			OperatorReply:    "Проверили выгрузку расписания вместе с деканатом ФИТиАБД: обновили кэш синхронизации между деканатом и ЛК, расписание пересдач снова отображается.",
			Status:           "closed", RequesterClosed: true, AssigneeID: memberOperatorID,
			DaysAgo: 8, HourOffset: 3, ResolveAfterMinutes: 240, WorkSeconds: 960,
			RatingScore: 4, RateOperatorMsg: true, ClosureReason: "solved", CyclicHandoff: true,
		},
		{
			Key: "demo-21", Subject: "Нет доступа к курсу в Moodle после перевода между группами",
			RawText: "После перевода в другую учебную группу в Moodle пропал доступ к курсу «Финансовый анализ» и заданиям семинара.",
			Channel: "bot", Department: "IT", Priority: "medium",
			ExtractedSummary: "Рассинхронизация прав доступа в Moodle после перевода студента между группами.",
			OperatorReply:    "Деканат подтвердил приказ о переводе, ДЦТ принудительно перепривязала учётную запись к новой группе в Moodle. Доступ к курсу восстановлен.",
			Status:           "closed", RequesterClosed: true, AssigneeID: memberOperatorID,
			DaysAgo: 6, HourOffset: 4, ResolveAfterMinutes: 260, WorkSeconds: 1080,
			RatingScore: 4, RateOperatorMsg: true, ClosureReason: "solved", CyclicHandoff: true,
		},
		{
			Key: "demo-22", Subject: "Ошибка выгрузки справки об успеваемости в ЭИОС",
			RawText: "При попытке скачать электронную справку об успеваемости в ЭИОС формируется пустой PDF-файл без оценок за прошлый семестр.",
			Channel: "web", Department: "IT", Priority: "medium",
			ExtractedSummary: "Пустой PDF при выгрузке справки об успеваемости из ЭИОС.",
			OperatorReply:    "Совместно со Студенческим офисом сверили ведомость прошлого семестра и исправили шаблон генерации PDF в ЭИОС. Повторная выгрузка работает корректно.",
			Status:           "closed", RequesterClosed: true, AssigneeID: memberOperatorID,
			DaysAgo: 3, HourOffset: 2, ResolveAfterMinutes: 210, WorkSeconds: 840,
			RatingScore: 5, RateOperatorMsg: true, ClosureReason: "solved", CyclicHandoff: true,
		},

		// ===== Group D: 2 SLA warning / breach tickets + ticket_sla_notifications =====
		{
			Key: "demo-23", Subject: "Не работает корпоративный VPN при подключении к 1С:Университет",
			RawText: "Из удалённого режима не устанавливается защищённый VPN-туннель к серверу 1С:Университет, клиент зависает на этапе проверки шлюза. Срочно нужно закрыть расчёт ведомостей.",
			Channel: "web", Department: "IT", Priority: "high",
			ExtractedSummary: "Критичный сбой VPN-доступа к 1С:Университет у сотрудника.",
			Status:           "assigned_to_operator", AssigneeID: memberOperatorID,
			DaysAgo: 2, HourOffset: 1, WorkSeconds: 480,
			ExplicitSLABreach: true,
			SLANotifications: []demoSLANotification{
				{Kind: "breach", LevelID: "esc_l1", RecipientID: memberOperatorID},
				{Kind: "breach_first_response", LevelID: "esc_l1", RecipientID: memberAdminID},
			},
		},
		{
			Key: "demo-24", Subject: "Срочное согласование счёта на продление лицензии ВКС для кафедры",
			RawText: "Просим срочно проверить комплект документов и счёт на продление корпоративной лицензии ВКС для проведения защит ВКР на следующей неделе.",
			Channel: "email", Department: "Accounting", Priority: "high",
			ExtractedSummary: "Срочное согласование оплаты лицензии ВКС в УБУиО.",
			Status:           "assigned_to_operator", AssigneeID: memberOperatorID,
			DaysAgo: 0, HourOffset: 6, WorkSeconds: 240,
			ExplicitSLAWarning: true,
			SLANotifications: []demoSLANotification{
				{Kind: "warning", LevelID: "", RecipientID: memberOperatorID},
			},
		},

		// ===== Group E: 3 open / in-progress tickets for live operator demo =====
		{
			Key: "demo-25", Subject: "Согласование служебной командировки на конференцию в Казань",
			RawText: "Прошу согласовать служебную командировку в г. Казань с 10 по 12 декабря для участия в конференции «Цифровые финансы и ИИ в образовании». Проживание и перелёт планируются за счёт научного гранта факультета.",
			Channel: "web", Department: "HR", Priority: "medium",
			ExtractedSummary: "Заявка на межподразделенческое согласование командировки в Казань (руководитель + бухгалтерия).",
			Status:           "assigned_to_operator", AssigneeID: memberOperatorID, WorkflowStatus: "running",
			DaysAgo: 0, HourOffset: 3, WorkSeconds: 300,
			LinkDemoWorkflowRun: true,
		},
		{
			Key: "demo-26", Subject: "Не включается проектор и пропадает Wi-Fi в ауд. 405 перед лекцией",
			RawText: "В аудитории 405 на Ленинградском пр-те 49 проектор Epson EB-2250U не видит сигнал по HDMI, через 15 минут начинается потоковая лекция. Одновременно нестабильно работает FA-WiFi у кафедры.",
			Channel: "web", Department: "IT", Priority: "high",
			ExtractedSummary: "Срочный инцидент в ауд. 405: нет сигнала HDMI на проекторе Epson EB-2250U и нестабильный Wi-Fi.",
			Status:           "assigned_to_operator", AssigneeID: memberOperatorID, AssetID: "aud405",
			DaysAgo: 0, HourOffset: 1, WorkSeconds: 360,
		},
		{
			Key: "demo-27", Subject: "МФУ Kyocera на 3 этаже выдаёт замятие бумаги и ошибку тонера",
			RawText: "На 3 этаже корпуса на ул. Кибальчича д. 1 сетевое МФУ Kyocera остановило печать материалов к экзамену, горит индикатор замены тонера и замятие лотка 2.",
			Channel: "web", Department: "IT", Priority: "medium",
			ExtractedSummary: "Замятие лотка 2 и низкий уровень тонера на МФУ Kyocera (3 этаж, Кибальчича д. 1).",
			Status:           "new", AssetID: "mfu-3f",
			DaysAgo: 0, HourOffset: 1,
		},

		// ===== Group F: 2 tickets with negative AI feedback (2★) + Admin AI Feedback Review #2 =====
		{
			Key: "demo-28", Subject: "Справка об оплате обучения для налогового вычета",
			RawText: taxCertRawText,
			Channel: "web", Department: "Accounting", Priority: "medium",
			ExtractedSummary: "Запрос справки об оплате образовательных услуг для налогового вычета.",
			RAGAnswer:        studyCertAnswer,
			OperatorReply:    "Для налогового вычета требуется специальная «Справка об оплате образовательных услуг» по форме ФНС — её оформляет УБУиО (каб. 214, Ленинградский пр-т 51/1) по заявлению и договору, а не стандартная справка об обучении из Студенческого офиса.",
			Status:           "closed", RequesterClosed: true, AssigneeID: memberOperatorID,
			DaysAgo: 5, HourOffset: 6, ResolveAfterMinutes: 95, WorkSeconds: 510,
			RatingScore: 2, RatingComment: "ИИ дал инструкцию на обычную справку об обучении, а для налоговой нужна другая форма.", RateOperatorMsg: false,
			ClosureReason: "solved", FeedbackEscalated: true,
			AITraceSourceTitle: "Справка об обучении — Финуниверситет", AITraceSourceDoc: "knowledge_base/kb-managed-fa_kb_study_cert.md", AITraceSteps: studySteps,
			AIReview: &demoFeedbackReview{
				Category: "wrong_source",
				Note:     "Подтверждено: модель выбрала статью «Справка об обучении» вместо процедуры УБУиО по справке для налогового вычета. Одобрен эталонный проверочный пример для разделения сценариев.",
				Approved: true,
				Sample: aiquality.Sample{
					Text:       "Где оформить справку об оплате образовательных услуг для получения налогового вычета?",
					Department: "Accounting",
					Priority:   "medium",
					Source:     "kb-managed-fa_kb_advance_report.md",
					Required:   []string{"УБУиО"},
					Forbidden:  []string{"справка об обучении по месту требования"},
				},
			},
		},
		{
			Key: "demo-29", Subject: "Оформление справки для налогового вычета за обучение",
			RawText: taxCertRawText,
			Channel: "bot", Department: "Accounting", Priority: "medium",
			ExtractedSummary: "Повторный запрос справки об оплате обучения для ФНС.",
			RAGAnswer:        studyCertAnswer,
			OperatorReply:    "Направили шаблон заявления на справку об оплате образовательных услуг для ФНС в УБУиО. Срок подготовки составляет до 10 рабочих дней.",
			Status:           "closed", RequesterClosed: true, AssigneeID: memberOperatorID,
			DaysAgo: 3, HourOffset: 4, ResolveAfterMinutes: 80, WorkSeconds: 420,
			RatingScore: 2, RatingComment: "Автоответ снова отправил в Студенческий офис вместо бухгалтерии.", RateOperatorMsg: false,
			ClosureReason: "solved", FeedbackEscalated: true,
			AITraceSourceTitle: "Справка об обучении — Финуниверситет", AITraceSourceDoc: "knowledge_base/kb-managed-fa_kb_study_cert.md", AITraceSteps: studySteps,
		},

		// ===== Group G: 3 closed operator-handled tickets across IT/Facilities/HR =====
		{
			Key: "demo-30", Subject: "Установка Python и клиента PostgreSQL в компьютерном классе 210",
			RawText: "На рабочей станции #12 в компьютерном классе 210 отсутствует актуальный клиент PostgreSQL и библиотеки Python для лабораторной работы по анализу данных.",
			Channel: "web", Department: "IT", Priority: "medium",
			ExtractedSummary: "Доустановка учебного ПО на рабочую станцию #12 в кл. 210.",
			OperatorReply:    "Установили Python 3.12 и клиент psql на рабочую станцию #12 (pc-lab210), проверили подключение к учебному стенду.",
			Status:           "closed", RequesterClosed: true, AssigneeID: memberOperatorID, AssetID: "pc-lab210",
			DaysAgo: 6, HourOffset: 1, ResolveAfterMinutes: 110, WorkSeconds: 900,
			RatingScore: 5, RateOperatorMsg: true, ClosureReason: "solved",
		},
		{
			Key: "demo-31", Subject: "Замена светильников и настройка кондиционера в аудитории 312",
			RawText: "В аудитории 312 мерцают две потолочные лампы и не регулируется температура кондиционера. Проводить пары можно, но освещение мешает работе с проектором.",
			Channel: "web", Department: "Facilities", Priority: "low",
			ExtractedSummary: "Заявка в АХО на замену светильников и обслуживание кондиционера в ауд. 312.",
			OperatorReply:    "Инженер АХО заменил LED-панели и выполнил сброс контроллера кондиционера в аудитории 312.",
			Status:           "closed", RequesterClosed: true, AssigneeID: memberOperatorID,
			DaysAgo: 4, HourOffset: 6, ResolveAfterMinutes: 180, WorkSeconds: 540,
			RatingScore: 5, RateOperatorMsg: true, ClosureReason: "solved",
		},
		{
			Key: "demo-32", Subject: "Запрос справки 2-НДФЛ и выписки из трудовой книжки",
			RawText: "Добрый день! Я Соколов Игорь Николаевич, тел. +7 (915) 222-33-44, прошу подготовить справку 2-НДФЛ за 2025 год и заверенную выписку из трудовой книжки.",
			Channel: "web", Department: "HR", Priority: "low",
			ExtractedSummary: "Кадровый запрос сотрудника на справку 2-НДФЛ и выписку из трудовой книжки.",
			OperatorReply:    "Запрос передан в УКО и УБУиО. Заверенная выписка и справка 2-НДФЛ готовы к выдаче в каб. 108 по предъявлении удостоверения.",
			Status:           "closed", RequesterClosed: true, AssigneeID: memberOperatorID,
			DaysAgo: 1, HourOffset: 5, ResolveAfterMinutes: 120, WorkSeconds: 660,
			RatingScore: 5, RateOperatorMsg: true, ClosureReason: "solved",
		},
	}
}

func sha256Hex(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func loadDotEnv(path string) {
	file, err := os.Open(path)
	if err != nil {
		return
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		key = strings.TrimSpace(key)
		if !ok || key == "" || os.Getenv(key) != "" {
			continue
		}
		value = strings.Trim(strings.TrimSpace(value), "\"'")
		_ = os.Setenv(key, value)
	}
}
