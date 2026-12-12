package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/mail"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	documentation "flowops-ai/docs"
	"flowops-ai/internal/analyzer"
	"flowops-ai/internal/channels"
	"flowops-ai/internal/database"
	"flowops-ai/internal/delivery"
	"flowops-ai/internal/handlers"
	"flowops-ai/internal/knowledge"
	"flowops-ai/internal/platformadmin"
	"flowops-ai/internal/security"
	"flowops-ai/internal/settings"
	"flowops-ai/internal/workflows"
)

func main() {
	loadDotEnv(".env")
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(logger)

	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		databaseURL = "postgres://postgres:secret@127.0.0.1:5433/flowops?sslmode=disable"
	}
	pool, err := database.NewPool(context.Background(), databaseURL)
	if err != nil {
		logger.Error("failed to connect to database", "error", err)
		os.Exit(1)
	}
	defer pool.Close()

	if err := database.Migrate(context.Background(), pool); err != nil {
		logger.Error("failed to initialize database", "error", err)
		os.Exit(1)
	}
	if err := database.SyncDefaultWorkspace(context.Background(), pool, os.Getenv("FLOWOPS_OPERATOR_TOKEN")); err != nil {
		logger.Error("failed to synchronize default workspace", "error", err)
		os.Exit(1)
	}
	integrationsHandler := handlers.NewIntegrationsHandler(pool)
	loadBuilderConfig := func(ctx context.Context) (settings.BuilderConfig, error) {
		return integrationsHandler.LoadBuilderConfig(ctx)
	}

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}

	if err := knowledge.MigrateRootMarkdown("knowledge_base"); err != nil {
		logger.Error("failed to migrate default knowledge base", "error", err)
		os.Exit(1)
	}
	knowledgeBase, err := knowledge.Load("knowledge_base/default")
	if err != nil {
		logger.Error("failed to load knowledge base", "error", err)
		os.Exit(1)
	}
	knowledgeHandler := handlers.NewKnowledgeHandler(knowledgeBase, pool).WithGovernedWrites()
	channelContext, stopChannels := context.WithCancel(context.Background())
	defer stopChannels()
	if err := knowledgeBase.PurgeExpired(); err != nil {
		logger.Error("failed to purge knowledge at startup", "error", security.SafeLogError(err))
	}
	go func() {
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-channelContext.Done():
				return
			case <-ticker.C:
				if err := knowledgeBase.PurgeExpired(); err != nil {
					logger.Error("knowledge TTL purge failed", "error", security.SafeLogError(err))
				}
			}
		}
	}()
	envChannelTenant := resolveEnvChannelTenant(context.Background(), func(ctx context.Context, tenantID string) bool {
		var exists bool
		return pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM workspaces WHERE tenant_id=$1)`, tenantID).Scan(&exists) == nil && exists
	})
	logger.Info("env channel target tenant resolved", "tenant_id", envChannelTenant)
	envChannelConfig := channels.Config{
		TenantID:      envChannelTenant,
		TelegramToken: os.Getenv("TELEGRAM_BOT_TOKEN"),
		MaxToken:      os.Getenv("MAX_BOT_TOKEN"),
		MaxAPIURL:     os.Getenv("MAX_API_URL"),
		MaxCAFile:     os.Getenv("MAX_CA_FILE"),
		MailIMAPHost:  os.Getenv("MAIL_IMAP_HOST"), MailSMTPHost: os.Getenv("MAIL_SMTP_HOST"),
		MailUser: os.Getenv("MAIL_USER"), MailPassword: os.Getenv("MAIL_PASSWORD"),
		BuilderConfig: loadBuilderConfig,
	}
	callbacks, err := security.NewCallbacks(os.Getenv("FLOWOPS_CALLBACK_URLS"))
	if err != nil {
		logger.Error("invalid callback allowlist")
		os.Exit(1)
	}
	ticketAnalyzer := analyzer.New(knowledgeBase).WithBuilderConfig(loadBuilderConfig).WithAIPolicy(pool)
	mode, configuredProvider, _ := ticketAnalyzer.ActiveProvider()
	primaryProvider := "Local Heuristic only"
	if mode == "llm" {
		primaryProvider = strings.TrimSuffix(configuredProvider, " (РФ контур)")
	}
	externalLLMAllowed := mode == "llm"
	logger.Info("[AI] Configuration",
		"primary_provider", primaryProvider,
		"anonymized_data_to_external_llm", externalLLMAllowed,
		"sensitive_data_to_external_llm", envBool("FLOWOPS_AI_ALLOW_SENSITIVE", false),
	)
	ticketsHandler := handlers.NewTicketsHandler(pool, logger, ticketAnalyzer).WithCallbacks(callbacks).WithBuilderConfig(loadBuilderConfig).WithBackgroundContext(channelContext)
	ticketsHandler.StartEvaluationWorker(channelContext)
	ticketsHandler.StartShadowWorker(channelContext)
	ticketsHandler.StartIncidentWorker(channelContext)
	go func() {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-channelContext.Done():
				return
			case <-ticker.C:
				ctx, cancel := context.WithTimeout(channelContext, 20*time.Second)
				if err := ticketsHandler.EvaluateSLA(ctx); err != nil {
					logger.Error("SLA evaluation failed", "error", security.SafeLogError(err))
				}
				cancel()
			}
		}
	}()
	go func() {
		engine := workflows.Engine{DB: pool, Callbacks: callbacks}
		ticker := time.NewTicker(3 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-channelContext.Done():
				return
			case <-ticker.C:
				ctx, cancel := context.WithTimeout(channelContext, 20*time.Second)
				if err := engine.Tick(ctx); err != nil {
					logger.Error("Workflow evaluation failed", "error", security.SafeLogError(err))
				}
				cancel()
			}
		}
	}()
	go func() {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-channelContext.Done():
				return
			case <-ticker.C:
				ctx, cancel := context.WithTimeout(channelContext, 40*time.Second)
				if err := ticketsHandler.GenerateScheduledReports(ctx); err != nil {
					logger.Error("Scheduled report generation failed", "error", security.SafeLogError(err))
				}
				cancel()
			}
		}
	}()
	smartHandler := handlers.NewSmartHandler(knowledgeBase, ticketAnalyzer).WithBuilderConfig(loadBuilderConfig).WithDraftStore(knowledgeHandler.ImportDraft).WithLogger(logger)
	go delivery.New(pool, ticketsHandler.Deliver).Run(channelContext, logger)
	channelConnStore := channels.NewPGConnectionStore(pool)
	ticketsHandler.WithChannelConnections(channelConnStore)
	channelStatusUpdate := func(tenant, channel, status, lastError string) {
		safeErr := security.SafeChannelError(lastError)
		entry := map[string]string{"status": status, "last_error": safeErr}
		_, _ = pool.Exec(context.Background(), `INSERT INTO app_settings(tenant_id,id,channel_metadata) VALUES($3,TRUE,jsonb_build_object($1::text,$2::jsonb)) ON CONFLICT(tenant_id,id) DO UPDATE SET channel_metadata=jsonb_set(app_settings.channel_metadata,ARRAY[$1],COALESCE(app_settings.channel_metadata->$1,'{}'::jsonb)||$2::jsonb,TRUE)`, channel, mustJSON(entry), tenant)
		connStatus := channels.ChannelStatusConnected
		if status == "error" {
			connStatus = channels.ChannelStatusError
		} else if status == "paused" || status == "disabled" {
			connStatus = channels.ChannelStatusPaused
		}
		_ = channelConnStore.UpdateHealth(context.Background(), tenant, channel, connStatus, safeErr, time.Now().UTC(), "", "")
	}
	channelMetadataUpdate := func(tenant, channel string, fields map[string]string) {
		if len(fields) == 0 {
			return
		}
		safe := make(map[string]string, len(fields))
		for k, v := range fields {
			if k == "last_error" {
				v = security.SafeChannelError(v)
			}
			safe[k] = v
		}
		_, _ = pool.Exec(context.Background(), `INSERT INTO app_settings(tenant_id,id,channel_metadata) VALUES($3,TRUE,jsonb_build_object($1::text,$2::jsonb)) ON CONFLICT(tenant_id,id) DO UPDATE SET channel_metadata=jsonb_set(app_settings.channel_metadata,ARRAY[$1],COALESCE(app_settings.channel_metadata->$1,'{}'::jsonb)||$2::jsonb,TRUE)`, channel, mustJSON(safe), tenant)
		if safe["bot_username"] != "" || safe["bot_name"] != "" || safe["status"] != "" {
			st := channels.ChannelStatusConnected
			if safe["status"] == "error" {
				st = channels.ChannelStatusError
			}
			_ = channelConnStore.UpdateHealth(context.Background(), tenant, channel, st, safe["last_error"], time.Now().UTC(), safe["bot_username"], safe["bot_name"])
		}
	}
	channelManager := channels.NewManager(channelContext, ticketsHandler.IngestMessage, logger, channelStatusUpdate).WithEmployeeTickets(ticketsHandler).WithMetadataUpdate(channelMetadataUpdate)
	loadTenantChannels := func(ctx context.Context, tenant string) (channels.Config, error) {
		base := channels.Config{TenantID: tenant, MaxAPIURL: os.Getenv("MAX_API_URL"), MaxCAFile: os.Getenv("MAX_CA_FILE"), BuilderConfig: func(ctx context.Context) (settings.BuilderConfig, error) {
			return integrationsHandler.LoadBuilderConfig(security.WithTenantID(ctx, tenant))
		}}
		var raw []byte
		_ = pool.QueryRow(ctx, `SELECT channel_config FROM app_settings WHERE tenant_id=$1 AND id=TRUE`, tenant).Scan(&raw)
		values := map[string]string{}
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &values)
			values = security.OpenChannelConfig(tenant, values)
		}
		cfg := channels.ForTenant(tenant, envChannelConfig, base, values)
		// Encrypted per-tenant workspace_channel_connections takes precedence over legacy/global .env config.
		if conns, err := channelConnStore.ListByTenant(ctx, tenant); err == nil {
			for _, conn := range conns {
				secrets, decErr := channels.OpenChannelSecrets("", tenant, conn.ChannelType, conn.SecretCiphertext)
				if decErr != nil {
					continue
				}
				cfg = conn.ApplyToRuntimeConfig(cfg, secrets)
			}
		}
		return cfg, nil
	}
	channelConnectionsHandler := handlers.NewChannelConnectionsHandler(pool, channelConnStore, channelManager, ticketsHandler.IngestMessage, ticketsHandler).
		WithEnvFallback(envChannelTenant, envChannelConfig).
		WithBuilderConfigLoader(func(tenant string) settings.Loader {
			return func(ctx context.Context) (settings.BuilderConfig, error) {
				return integrationsHandler.LoadBuilderConfig(security.WithTenantID(ctx, tenant))
			}
		})
	integrationsHandler.WithChannelLoader(loadTenantChannels)
	tenantDispatcher := channels.NewTenantDispatcher(loadTenantChannels)
	ticketsHandler.WithTenantDispatcher(tenantDispatcher)
	rows, err := pool.Query(context.Background(), `SELECT tenant_id FROM workspaces ORDER BY tenant_id`)
	if err != nil {
		logger.Error("failed to load workspaces for channel workers", "error", err)
		os.Exit(1)
	}
	var tenants []string
	for rows.Next() {
		var tenant string
		if rows.Scan(&tenant) == nil {
			tenants = append(tenants, tenant)
		}
	}
	rows.Close()
	for _, tenant := range tenants {
		config, loadErr := loadTenantChannels(context.Background(), tenant)
		if loadErr == nil {
			channelManager.Configure(tenant, config)
		}
	}
	// Seed uniqueness reservations for environment credentials on envChannelTenant
	// (migrating stale legacy "default" bindings when envChannelTenant != "default").
	envTargetConfig, _ := loadTenantChannels(context.Background(), envChannelTenant)
	for _, entry := range []struct{ channel, token string }{{"telegram", envTargetConfig.TelegramToken}, {"max", envTargetConfig.MaxToken}} {
		if strings.TrimSpace(entry.token) == "" {
			continue
		}
		identity := channels.ChannelTokenIdentity(entry.channel, entry.token)
		if _, err := pool.Exec(context.Background(), `INSERT INTO channel_bindings(identity,tenant_id,channel) VALUES($1,$2,$3) ON CONFLICT(identity) DO UPDATE SET tenant_id=EXCLUDED.tenant_id WHERE channel_bindings.tenant_id='default'`, identity, envChannelTenant, entry.channel); err != nil {
			logger.Error("failed to reserve env channel identity", "tenant_id", envChannelTenant, "channel", entry.channel, "error", err)
		}
	}
	if parsed, parseErr := mail.ParseAddress(envTargetConfig.MailUser); parseErr == nil && strings.TrimSpace(envTargetConfig.MailIMAPHost) != "" {
		identity := "mail:" + strings.ToLower(parsed.Address) + "@" + strings.ToLower(strings.TrimSpace(envTargetConfig.MailIMAPHost))
		if _, err := pool.Exec(context.Background(), `INSERT INTO channel_bindings(identity,tenant_id,channel) VALUES($1,$2,'email') ON CONFLICT(identity) DO UPDATE SET tenant_id=EXCLUDED.tenant_id WHERE channel_bindings.tenant_id='default'`, identity, envChannelTenant); err != nil {
			logger.Error("failed to reserve env email identity", "tenant_id", envChannelTenant, "error", err)
		}
		channelMetadataUpdate(envChannelTenant, "email", map[string]string{"email_user": parsed.Address})
	}
	integrationsHandler.WithChannelRestart(func(tenant string, values map[string]string) {
		config, loadErr := loadTenantChannels(context.Background(), tenant)
		if loadErr == nil {
			// A settings update changes only the channel represented by this save.
			changed := ""
			for _, channel := range []string{"telegram", "max", "email"} {
				keys := map[string][]string{"telegram": {"telegram_token"}, "max": {"max_token"}, "email": {"mail_user"}}
				for _, key := range keys[channel] {
					if _, exists := values[key]; exists {
						changed = channel
						break
					}
				}
			}
			if changed != "" {
				channelManager.ConfigureChannel(tenant, changed, config)
			}
		}
	})
	mux := http.NewServeMux()
	workspaceHandler := security.NewWorkspaceHandler(pool).WithActiveChannels(tenantDispatcher.EnabledChannels)
	passwordHandler := security.NewPasswordHandler(pool)
	botLinksHandler := security.NewBotLinksHandler(pool)
	mux.HandleFunc("GET /api/health", healthHandler(pool.Ping))
	mux.HandleFunc("GET /api/v1/demo/accounts", passwordHandler.DemoAccounts)
	mux.HandleFunc("POST /api/v1/demo/switch", passwordHandler.DemoSwitch)
	mux.HandleFunc("GET /api/v1/profile/bots", botLinksHandler.Status)
	mux.HandleFunc("POST /api/v1/profile/bots/{channel}", botLinksHandler.Change)
	mux.HandleFunc("DELETE /api/v1/profile/bots/{channel}", botLinksHandler.Change)
	mux.HandleFunc("POST /api/v1/auth/login", passwordHandler.Login)
	mux.HandleFunc("POST /api/v1/auth/activate", passwordHandler.Activate)
	mux.HandleFunc("POST /api/v1/auth/logout", passwordHandler.Logout)
	mux.HandleFunc("GET /api/v1/auth/me", workspaceHandler.Me)
	mux.HandleFunc("GET /api/v1/members", workspaceHandler.Members)
	mux.HandleFunc("POST /api/v1/members", workspaceHandler.Members)
	mux.HandleFunc("PATCH /api/v1/members/{id}", workspaceHandler.UpdateMember)
	mux.HandleFunc("POST /api/v1/members/{id}/rotate", workspaceHandler.RotateMember)
	mux.HandleFunc("POST /api/v1/workspaces", workspaceHandler.Create)
	mux.HandleFunc("GET /api/v1/organization/directory", integrationsHandler.Directory)
	mux.HandleFunc("GET /api/v1/organization/ticket-form", integrationsHandler.TicketForm)
	mux.HandleFunc("PUT /api/v1/organization/ticket-form", integrationsHandler.TicketForm)
	mux.HandleFunc("GET /api/v1/organization/roles", integrationsHandler.AccessRoles)
	mux.HandleFunc("POST /api/v1/organization/roles", integrationsHandler.AccessRoles)
	mux.HandleFunc("POST /api/v1/organization/roles/assign", integrationsHandler.AssignAccessRole)
	mux.HandleFunc("GET /api/v1/organization/units", integrationsHandler.OrganizationUnits)
	mux.HandleFunc("POST /api/v1/organization/units", integrationsHandler.OrganizationUnits)
	mux.HandleFunc("PUT /api/v1/organization/units/{id}", integrationsHandler.OrganizationUnits)
	mux.HandleFunc("GET /api/v1/organization", integrationsHandler.OrganizationPublic)
	mux.HandleFunc("GET /api/v1/settings/organization", integrationsHandler.OrganizationConfig)
	mux.HandleFunc("PUT /api/v1/settings/organization", integrationsHandler.OrganizationConfig)
	mux.HandleFunc("GET /api/tickets", ticketsHandler.List)
	mux.HandleFunc("GET /api/v1/notifications/sla", ticketsHandler.SLANotifications)
	mux.HandleFunc("GET /api/tickets/{id}", ticketsHandler.Detail)
	mux.HandleFunc("GET /api/tickets/{id}/onec-context", ticketsHandler.TicketOneCContext)
	mux.HandleFunc("GET /api/tickets/{id}/fields", ticketsHandler.CustomFields)
	mux.HandleFunc("PUT /api/tickets/{id}/fields", ticketsHandler.CustomFields)
	mux.HandleFunc("GET /api/tickets/{id}/attachments", ticketsHandler.Attachments)
	mux.HandleFunc("POST /api/tickets/{id}/attachments", ticketsHandler.Attachments)
	mux.HandleFunc("GET /api/tickets/{id}/attachments/{attachment}", ticketsHandler.Attachments)
	mux.HandleFunc("POST /api/tickets", ticketsHandler.Create)
	mux.HandleFunc("POST /api/v1/intake/preview", ticketsHandler.IntakePreview)
	mux.HandleFunc("GET /api/optimization/ai-quality", ticketsHandler.AIQuality)
	mux.HandleFunc("GET /api/optimization/evaluations", ticketsHandler.EvaluationRuns)
	mux.HandleFunc("GET /api/optimization/shadow/settings", ticketsHandler.ShadowSettings)
	mux.HandleFunc("PUT /api/optimization/shadow/settings", ticketsHandler.ShadowSettings)
	mux.HandleFunc("POST /api/optimization/shadow/import", ticketsHandler.ImportShadow)
	mux.HandleFunc("GET /api/optimization/shadow/items", ticketsHandler.ShadowItems)
	mux.HandleFunc("POST /api/optimization/shadow/items/{item}/review", ticketsHandler.ReviewShadow)
	mux.HandleFunc("GET /api/optimization/shadow/report", ticketsHandler.ShadowReport)
	mux.HandleFunc("GET /api/optimization/incidents/candidates", ticketsHandler.IncidentCandidates)
	mux.HandleFunc("GET /api/optimization/incidents", ticketsHandler.Incidents)
	mux.HandleFunc("POST /api/optimization/incidents", ticketsHandler.Incidents)
	mux.HandleFunc("POST /api/optimization/incidents/{incident}/update", ticketsHandler.IncidentUpdate)
	mux.HandleFunc("POST /api/optimization/incidents/{incident}/members", ticketsHandler.IncidentMembers)
	mux.HandleFunc("POST /api/optimization/evaluations", ticketsHandler.EvaluationRuns)
	mux.HandleFunc("GET /api/optimization/evaluations/{run}", ticketsHandler.EvaluationRun)
	mux.HandleFunc("POST /api/optimization/evaluations/{run}/cancel", ticketsHandler.EvaluationRun)
	mux.HandleFunc("POST /api/optimization/ai-quality/{message}", ticketsHandler.ReviewAIQuality)
	mux.HandleFunc("GET /api/optimization/ai-quality/export", ticketsHandler.ExportAIQuality)
	mux.Handle("POST /api/v1/ingest", security.ProtectIngestWithKeys(http.HandlerFunc(ticketsHandler.Ingest), os.Getenv("FLOWOPS_INGEST_TOKEN"), pool))
	mux.Handle("OPTIONS /api/v1/ingest", security.ProtectIngestWithKeys(http.HandlerFunc(ticketsHandler.Ingest), os.Getenv("FLOWOPS_INGEST_TOKEN"), pool))
	mux.HandleFunc("GET /api/v1/keys", integrationsHandler.Keys)
	mux.HandleFunc("POST /api/v1/keys", integrationsHandler.Keys)
	mux.HandleFunc("DELETE /api/v1/keys/{id}", integrationsHandler.RevokeKey)
	mux.HandleFunc("GET /api/v1/widget/config", integrationsHandler.WidgetConfig)
	mux.HandleFunc("PUT /api/v1/widget/config", integrationsHandler.WidgetConfig)
	mux.HandleFunc("OPTIONS /api/v1/widget/config", integrationsHandler.WidgetConfig)
	mux.HandleFunc("POST /api/v1/kb/smart-import", smartHandler.SmartImport)
	mux.HandleFunc("POST /api/v1/settings/preview", smartHandler.Preview)
	mux.HandleFunc("GET /api/v1/settings/builder", integrationsHandler.BuilderSettings)
	mux.HandleFunc("PUT /api/v1/settings/builder", integrationsHandler.BuilderSettings)
	mux.HandleFunc("GET /api/v1/settings/channels", integrationsHandler.ChannelSettings)
	mux.HandleFunc("PUT /api/v1/settings/channels", integrationsHandler.ChannelSettings)
	mux.HandleFunc("DELETE /api/v1/settings/channels/{channel}", integrationsHandler.DeleteChannel)
	mux.HandleFunc("POST /api/v1/settings/channels/{channel}/check", integrationsHandler.CheckChannel)
	mux.HandleFunc("GET /api/v1/channels", channelConnectionsHandler.List)
	mux.HandleFunc("PUT /api/v1/channels/{type}", channelConnectionsHandler.Upsert)
	mux.HandleFunc("POST /api/v1/channels/{type}/test", channelConnectionsHandler.Test)
	mux.HandleFunc("DELETE /api/v1/channels/{type}", channelConnectionsHandler.Delete)
	mux.HandleFunc("POST /api/v1/webhooks/telegram/{channel_id}", channelConnectionsHandler.TelegramWebhook)
	mux.HandleFunc("POST /api/v1/webhooks/max/{channel_id}", channelConnectionsHandler.MaxWebhook)
	mux.HandleFunc("GET /api/v1/integrations/1c", integrationsHandler.OneC)
	mux.HandleFunc("PUT /api/v1/integrations/1c", integrationsHandler.OneC)
	mux.HandleFunc("POST /api/v1/integrations/1c/check", integrationsHandler.OneC)
	mux.HandleFunc("GET /api/v1/integrations/1c/data", integrationsHandler.OneC)
	registerSectionRoutes(mux)
	documentation.Register(mux, "LICENSE")
	mux.HandleFunc("GET /license/{$}", func(w http.ResponseWriter, r *http.Request) {
		cloned := r.Clone(r.Context())
		u := *r.URL
		u.Path = "/license"
		cloned.URL = &u
		mux.ServeHTTP(w, cloned)
	})
	mux.Handle("GET /widget.js", noStoreFileServer(http.Dir("web")))
	mux.Handle("GET /", noStoreFileServer(http.Dir("web")))
	mux.Handle("POST /api/tickets/{id}/feedback", security.ProtectIngestWithKeys(http.HandlerFunc(ticketsHandler.Feedback), os.Getenv("FLOWOPS_INGEST_TOKEN"), pool))
	mux.Handle("OPTIONS /api/tickets/{id}/feedback", security.ProtectIngestWithKeys(http.HandlerFunc(ticketsHandler.Feedback), os.Getenv("FLOWOPS_INGEST_TOKEN"), pool))
	mux.HandleFunc("POST /api/tickets/{id}/reply", ticketsHandler.Reply)
	mux.HandleFunc("GET /api/tickets/{id}/messages", ticketsHandler.Messages)
	mux.HandleFunc("POST /api/tickets/{id}/messages", ticketsHandler.Messages)
	mux.HandleFunc("POST /api/tickets/{id}/decision", ticketsHandler.Decision)
	mux.HandleFunc("POST /api/tickets/{id}/read", ticketsHandler.MarkRead)
	mux.HandleFunc("POST /api/tickets/{id}/messages/{message}/rating", ticketsHandler.RateAnswer)
	mux.HandleFunc("POST /api/tickets/{id}/work", ticketsHandler.Work)
	mux.HandleFunc("PATCH /api/tickets/{id}", ticketsHandler.Update)
	mux.HandleFunc("POST /api/tickets/queue/clear", ticketsHandler.ClearQueue)
	mux.HandleFunc("GET /api/v1/assets", ticketsHandler.Assets)
	mux.HandleFunc("POST /api/v1/assets", ticketsHandler.Assets)
	mux.HandleFunc("PUT /api/v1/assets/{id}", ticketsHandler.Assets)
	mux.HandleFunc("GET /api/v1/assets/{id}/context", ticketsHandler.Assets)
	mux.HandleFunc("GET /api/v1/assets/{id}/qr", ticketsHandler.Assets)
	mux.HandleFunc("GET /api/v1/public/assets/{id}", ticketsHandler.PublicAsset)
	mux.HandleFunc("POST /api/v1/public/assets/{id}/otp/request", ticketsHandler.PublicAssetOTPRequest)
	mux.HandleFunc("POST /api/v1/public/assets/{id}/otp/verify", ticketsHandler.PublicAssetOTPVerify)
	mux.HandleFunc("POST /api/v1/public/assets/{id}/tickets", ticketsHandler.PublicAssetTicketCreate)
	mux.HandleFunc("GET /api/v1/public/tickets/{token}", ticketsHandler.PublicTicketStatus)
	mux.HandleFunc("GET /api/v1/workflows", ticketsHandler.WorkflowDefinitions)
	mux.HandleFunc("POST /api/v1/workflows", ticketsHandler.WorkflowDefinitions)
	mux.HandleFunc("PUT /api/v1/workflows/{id}", ticketsHandler.WorkflowDefinitions)
	mux.HandleFunc("POST /api/v1/workflows/draft", ticketsHandler.WorkflowDraft)
	mux.HandleFunc("GET /api/tickets/{id}/workflows", ticketsHandler.TicketWorkflows)
	mux.HandleFunc("POST /api/tickets/{id}/workflows", ticketsHandler.TicketWorkflows)
	mux.HandleFunc("GET /api/v1/workflow-tasks", ticketsHandler.WorkflowTasks)
	mux.HandleFunc("POST /api/v1/workflow-tasks/{id}", ticketsHandler.WorkflowTasks)
	mux.HandleFunc("POST /api/v1/workflow-runs/{id}/cancel", ticketsHandler.CancelWorkflow)
	mux.HandleFunc("GET /api/analytics/reports", ticketsHandler.ReportSchedules)
	mux.HandleFunc("POST /api/analytics/reports", ticketsHandler.ReportSchedules)
	mux.HandleFunc("PUT /api/analytics/reports/{id}", ticketsHandler.ReportSchedules)
	mux.HandleFunc("POST /api/analytics/reports/{id}/run", ticketsHandler.ReportSchedules)
	mux.HandleFunc("GET /api/analytics/reports/artifacts/{artifact}", ticketsHandler.ReportSchedules)
	mux.HandleFunc("GET /api/analytics/dashboards", ticketsHandler.Dashboards)
	mux.HandleFunc("POST /api/analytics/dashboards", ticketsHandler.Dashboards)
	mux.HandleFunc("PUT /api/analytics/dashboards/{id}", ticketsHandler.ChangeDashboard)
	mux.HandleFunc("DELETE /api/analytics/dashboards/{id}", ticketsHandler.ChangeDashboard)
	mux.HandleFunc("POST /api/optimization/semantic", ticketsHandler.SemanticOpportunities)
	mux.HandleFunc("GET /api/optimization", ticketsHandler.Opportunities)
	mux.HandleFunc("PUT /api/optimization/{id}", ticketsHandler.DecideOpportunity)
	mux.HandleFunc("GET /api/analytics/explore", ticketsHandler.Analytics)
	mux.HandleFunc("POST /api/analytics/assistant", ticketsHandler.AIAnalyst)
	mux.HandleFunc("GET /api/analytics/processes", ticketsHandler.ProcessAnalytics)
	mux.HandleFunc("GET /api/analytics/digital-twin", ticketsHandler.DigitalTwin)
	mux.HandleFunc("GET /api/tickets/{id}/copilot", ticketsHandler.Copilot)
	mux.HandleFunc("POST /api/tickets/{id}/copilot", ticketsHandler.Copilot)
	mux.HandleFunc("GET /api/tickets/{id}/events", ticketsHandler.ProcessEvents)
	mux.HandleFunc("GET /api/stats", ticketsHandler.Stats)
	mux.HandleFunc("GET /api/audit", ticketsHandler.Audit)
	mux.HandleFunc("GET /api/v1/kb/articles", knowledgeHandler.Articles)
	mux.HandleFunc("POST /api/v1/kb/articles", knowledgeHandler.Articles)
	mux.HandleFunc("PUT /api/v1/kb/articles/{id}", knowledgeHandler.ChangeArticle)
	mux.HandleFunc("GET /api/v1/kb/articles/{id}/versions", knowledgeHandler.ArticleVersions)
	mux.HandleFunc("POST /api/v1/kb/from-tickets", ticketsHandler.DraftArticleFromTickets)
	mux.HandleFunc("GET /api/v1/kb/checks", ticketsHandler.KnowledgeChecks)
	mux.HandleFunc("POST /api/v1/kb/checks", ticketsHandler.KnowledgeChecks)
	mux.HandleFunc("GET /api/knowledge", knowledgeHandler.List)
	mux.HandleFunc("POST /api/knowledge", knowledgeHandler.Create)
	mux.HandleFunc("PATCH /api/knowledge/{filename}", knowledgeHandler.Update)
	mux.HandleFunc("DELETE /api/knowledge/{filename}", knowledgeHandler.Delete)

	superAdminCfg, err := platformadmin.ConfigFromEnv()
	if err != nil {
		logger.Error("invalid superadmin configuration", "error", security.SafeLogError(err))
		os.Exit(1)
	}
	superAdminHandler := platformadmin.NewHandler(platformadmin.NewPGStore(pool), superAdminCfg, ticketAnalyzer.ActiveProvider).WithBrandAssets(os.DirFS("web/assets"))
	var superAdminServer *http.Server
	if superAdminCfg.Enabled && superAdminCfg.BindAddr != "" {
		// Dedicated VPN/internal listener: main listener always returns 404 for /platform-admin*.
		mux.Handle("/platform-admin", http.NotFoundHandler())
		mux.Handle("/platform-admin/", http.NotFoundHandler())
		superAdminMux := http.NewServeMux()
		superAdminMux.Handle("/platform-admin", superAdminHandler)
		superAdminMux.Handle("/platform-admin/", superAdminHandler)
		superAdminServer = &http.Server{
			Addr:              superAdminCfg.BindAddr,
			Handler:           loggingMiddleware(logger, securityHeadersMiddleware(superAdminMux)),
			ReadHeaderTimeout: 5 * time.Second,
			ReadTimeout:       10 * time.Second,
			WriteTimeout:      30 * time.Second,
			IdleTimeout:       60 * time.Second,
		}
	} else {
		mux.Handle("/platform-admin", superAdminHandler)
		mux.Handle("/platform-admin/", superAdminHandler)
	}

	bindAddr := strings.TrimSpace(os.Getenv("FLOWOPS_BIND_ADDR"))
	server := &http.Server{
		Addr:              bindAddr + ":" + port,
		Handler:           loggingMiddleware(logger, securityHeadersMiddleware(security.ProtectOperatorTenants(mux, pool))),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      45 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	serverErrors := make(chan error, 2)
	go func() {
		logger.Info("server started", "addr", server.Addr)
		serverErrors <- server.ListenAndServe()
	}()
	if superAdminServer != nil {
		go func() {
			logger.Info("superadmin server started", "addr", superAdminServer.Addr)
			serverErrors <- superAdminServer.ListenAndServe()
		}()
	}

	shutdownSignal := make(chan os.Signal, 1)
	signal.Notify(shutdownSignal, os.Interrupt, syscall.SIGTERM)
	select {
	case err := <-serverErrors:
		stopChannels()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(ctx)
		if superAdminServer != nil {
			_ = superAdminServer.Shutdown(ctx)
		}
		if !errors.Is(err, http.ErrServerClosed) {
			logger.Error("server stopped unexpectedly", "error", security.SafeLogError(err))
			os.Exit(1)
		}
	case sig := <-shutdownSignal:
		logger.Info("shutting down server", "signal", sig.String())
		stopChannels()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := channelManager.Shutdown(ctx); err != nil {
			logger.Error("channel manager shutdown timed out", "error", security.SafeLogError(err))
		}
		if err := server.Shutdown(ctx); err != nil {
			logger.Error("graceful shutdown failed", "error", security.SafeLogError(err))
		}
		if superAdminServer != nil {
			if err := superAdminServer.Shutdown(ctx); err != nil {
				logger.Error("superadmin graceful shutdown failed", "error", security.SafeLogError(err))
			}
		}
	}
}

func healthHandler(ping func(context.Context) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if ping == nil || ping(ctx) != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"status":"degraded"}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}
}

func securityHeadersMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		path := r.URL.Path
		if path != "/widget.js" && !strings.HasPrefix(path, "/api/v1/widget/") {
			w.Header().Set("X-Frame-Options", "DENY")
		}
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; script-src 'self'")
		next.ServeHTTP(w, r)
	})
}

func resolveEnvChannelTenant(ctx context.Context, workspaceExists func(context.Context, string) bool) string {
	if explicit := strings.TrimSpace(os.Getenv("FLOWOPS_ENV_CHANNEL_TENANT")); explicit != "" {
		return explicit
	}
	if strings.EqualFold(strings.TrimSpace(os.Getenv("FLOWOPS_DEMO_MODE")), "true") && workspaceExists != nil && workspaceExists(ctx, "ws_fa_demo") {
		return "ws_fa_demo"
	}
	return "default"
}

func envBool(name string, fallback bool) bool {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return fallback
	}
	parsed, err := strconv.ParseBool(value)
	if err != nil {
		return fallback
	}
	return parsed
}

func applyChannelConfig(config channels.Config, values map[string]string) channels.Config {
	if value, ok := values["telegram_token"]; ok {
		config.TelegramToken = value
	}
	if value, ok := values["max_token"]; ok {
		config.MaxToken = value
	}
	if value, ok := values["mail_imap_host"]; ok {
		config.MailIMAPHost = value
	}
	if value, ok := values["mail_smtp_host"]; ok {
		config.MailSMTPHost = value
	}
	if value, ok := values["mail_user"]; ok {
		config.MailUser = value
	}
	if value, ok := values["mail_password"]; ok {
		config.MailPassword = value
	}
	return config
}

func mustJSON(value any) string { data, _ := json.Marshal(value); return string(data) }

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
		if !ok || strings.TrimSpace(key) == "" || os.Getenv(strings.TrimSpace(key)) != "" {
			continue
		}
		value = strings.Trim(strings.TrimSpace(value), "\"'")
		_ = os.Setenv(strings.TrimSpace(key), value)
	}
}

func loggingMiddleware(logger *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		writer := &statusWriter{ResponseWriter: w}
		next.ServeHTTP(writer, r)
		if !(r.Method == http.MethodGet && writer.status >= 200 && writer.status < 300 && isNoisyPollingPath(r.URL.Path)) {
			logger.Info("http request", "method", r.Method, "path", r.URL.Path, "status", writer.status, "duration_ms", time.Since(started).Microseconds()/1000, "response_bytes", writer.bytes)
		}
	})
}

func isNoisyPollingPath(path string) bool {
	switch path {
	case "/api/tickets", "/api/stats", "/api/audit":
		return true
	default:
		return false
	}
}

type statusWriter struct {
	http.ResponseWriter
	status int
	bytes  int
}

func (w *statusWriter) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusWriter) Write(data []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	n, err := w.ResponseWriter.Write(data)
	w.bytes += n
	return n, err
}

func noStoreFileServer(root http.Dir) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		http.FileServer(root).ServeHTTP(w, r)
	})
}
