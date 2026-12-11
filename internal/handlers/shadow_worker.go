package handlers

import (
	"context"
	"encoding/json"
	"flowops-ai/internal/analyzer"
	"flowops-ai/internal/security"
	"flowops-ai/internal/shadow"
	"strconv"
	"sync/atomic"
	"time"
)

func (h *TicketsHandler) StartShadowWorker(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				h.captureShadow(ctx)
			}
		}
	}()
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				h.processShadow(ctx)
			}
		}
	}()
}
func (h *TicketsHandler) captureShadow(ctx context.Context) {
	rows, err := h.db.Query(ctx, `SELECT s.tenant_id FROM ai_shadow_settings s LEFT JOIN workspaces w ON w.tenant_id=s.tenant_id WHERE s.config->>'enabled'='true' AND s.config->>'capture_tickets'='true' AND COALESCE(w.status,'active')<>'suspended' ORDER BY s.tenant_id LIMIT 100`)
	if err != nil {
		return
	}
	tenants := []string{}
	for rows.Next() {
		var tenant string
		if rows.Scan(&tenant) != nil {
			rows.Close()
			return
		}
		tenants = append(tenants, tenant)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return
	}
	for _, tenant := range tenants {
		if ctx.Err() != nil {
			return
		}
		if err := h.captureShadowTenant(ctx, tenant); err != nil && h.logger != nil {
			h.logger.Error("shadow capture failed", "error", security.SafeLogError(err))
		}
	}
}
func (h *TicketsHandler) captureShadowTenant(ctx context.Context, tenant string) error {
	tx, err := h.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var raw []byte
	var revision int64
	var since *time.Time
	var cursor int
	if err = tx.QueryRow(ctx, `SELECT config,revision,capture_since,last_ticket_id FROM ai_shadow_settings WHERE tenant_id=$1 FOR UPDATE`, tenant).Scan(&raw, &revision, &since, &cursor); err != nil {
		return err
	}
	var cfg shadow.Config
	if json.Unmarshal(raw, &cfg) != nil || cfg.Validate() != nil || !cfg.Enabled || !cfg.CaptureTickets || since == nil {
		return nil
	}
	var pending int
	if err = tx.QueryRow(ctx, `SELECT COUNT(*) FROM ai_shadow_items WHERE tenant_id=$1 AND state='queued'`, tenant).Scan(&pending); err != nil {
		return err
	}
	if pending >= 1000 {
		return nil
	}
	rows, err := tx.Query(ctx, `SELECT id,raw_text FROM tickets WHERE tenant_id=$1 AND id>$2 AND created_at>=$3::timestamptz ORDER BY id LIMIT 25`, tenant, cursor, since)
	if err != nil {
		return err
	}
	type sourceTicket struct {
		ID   int
		Text string
	}
	tickets := []sourceTicket{}
	for rows.Next() {
		var item sourceTicket
		if err = rows.Scan(&item.ID, &item.Text); err != nil {
			rows.Close()
			return err
		}
		tickets = append(tickets, item)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, ticket := range tickets {
		if pending >= 1000 {
			break
		}
		key := "ticket:" + strconv.Itoa(ticket.ID)
		if shadow.Sampled(tenant, "flowops", key, cfg.SamplePercent) {
			tag, e := tx.Exec(ctx, `INSERT INTO ai_shadow_items(tenant_id,source,source_key,cohort,ticket_id,raw_text,state) VALUES($1,'flowops',$2,'captured',$3,$4,'queued') ON CONFLICT(tenant_id,source,source_key) DO NOTHING`, tenant, key, ticket.ID, ticket.Text)
			if e != nil {
				return e
			}
			pending += int(tag.RowsAffected())
		}
		cursor = ticket.ID
	}
	if _, err = tx.Exec(ctx, `UPDATE ai_shadow_settings SET last_ticket_id=$2 WHERE tenant_id=$1 AND revision=$3`, tenant, cursor, revision); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
func (h *TicketsHandler) processShadow(parent context.Context) {
	if h.analyzer == nil {
		return
	}
	if _, err := h.db.Exec(parent, `UPDATE ai_shadow_items SET state='failed',error='Анализ прерван перезапуском или превышением времени',finished_at=NOW() WHERE state='running' AND expires_at<NOW()`); err != nil {
		return
	}
	tx, err := h.db.Begin(parent)
	if err != nil {
		return
	}
	defer tx.Rollback(parent)
	var id, revision int64
	var tenant, text string
	var configRaw []byte
	err = tx.QueryRow(parent, `SELECT i.id,i.tenant_id,i.raw_text,s.config,s.revision FROM ai_shadow_items i JOIN ai_shadow_settings s ON s.tenant_id=i.tenant_id LEFT JOIN workspaces w ON w.tenant_id=i.tenant_id WHERE i.state='queued' AND s.config->>'enabled'='true' AND COALESCE(w.status,'active')<>'suspended' AND COALESCE((SELECT analyses FROM ai_shadow_daily d WHERE d.tenant_id=i.tenant_id AND d.day=(NOW() AT TIME ZONE 'UTC')::date),0)<(s.config->>'daily_limit')::int ORDER BY i.created_at FOR UPDATE OF i,s SKIP LOCKED LIMIT 1`).Scan(&id, &tenant, &text, &configRaw, &revision)
	if err != nil {
		return
	}
	var cfg shadow.Config
	if json.Unmarshal(configRaw, &cfg) != nil || cfg.Validate() != nil || !cfg.Enabled {
		return
	}
	tag, err := tx.Exec(parent, `INSERT INTO ai_shadow_daily(tenant_id,day,analyses) VALUES($1,(NOW() AT TIME ZONE 'UTC')::date,1) ON CONFLICT(tenant_id,day) DO UPDATE SET analyses=ai_shadow_daily.analyses+1 WHERE ai_shadow_daily.analyses<$2`, tenant, cfg.DailyLimit)
	if err != nil || tag.RowsAffected() == 0 {
		return
	}
	if _, err = tx.Exec(parent, `UPDATE ai_shadow_items SET state='running',started_at=NOW(),expires_at=NOW()+INTERVAL '90 seconds',config_snapshot=$3::jsonb,config_revision=$4,attempts=attempts+1 WHERE tenant_id=$1 AND id=$2`, tenant, id, string(configRaw), revision); err != nil {
		return
	}
	if tx.Commit(parent) != nil {
		return
	}
	ctx, cancel := context.WithTimeout(security.WithPrincipal(parent, security.Principal{ID: "shadow-worker", TenantID: tenant, Role: "admin"}), 45*time.Second)
	defer cancel()
	var configChanged atomic.Bool
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				var active bool
				if e := h.db.QueryRow(ctx, `SELECT config->>'enabled'='true' AND revision=$2 FROM ai_shadow_settings WHERE tenant_id=$1`, tenant, revision).Scan(&active); e != nil || !active {
					configChanged.Store(true)
					cancel()
					return
				}
			}
		}
	}()
	modelCtx := ctx
	privacyAllowed := analyzer.ExternalModelInputAllowed(text) && security.MaskPII(text).MaskedCount == 0
	if !cfg.AllowExternal || !privacyAllowed {
		modelCtx = analyzer.WithLocalOnly(modelCtx)
	}
	observed, meter := analyzer.WithUsage(modelCtx)
	started := time.Now()
	runner := h.analyzer.EvaluationCopy()
	result := runner.AnalyzeSandbox(observed, text)
	p := shadow.Prediction{Department: result.Department, Priority: result.Priority, Source: result.AnswerSource, Mode: "local", Blocked: result.SecurityBlocked, ElapsedMS: time.Since(started).Milliseconds(), Usage: meter.Snapshot()}
	if result.RAGAnswer != nil {
		p.Answer = *result.RAGAnswer
	}
	if result.Trace != nil {
		p.Provider = result.Trace.Provider
		p.Model = result.Trace.Model
	}
	if cfg.AllowExternal {
		if !privacyAllowed {
			p.Mode = "local_privacy"
			p.Note = "Внешняя обработка ограничена политикой чувствительных данных"
		} else if p.Model != "heuristic" && p.Model != "" && p.Usage.Requests > 0 {
			p.Mode = "external"
		} else {
			p.Mode = "local_fallback"
			p.Note = "Внешняя модель недоступна или отключена политикой; сохранён локальный прогноз"
		}
	}
	if p.Blocked {
		p.Mode = "blocked"
		p.Provider = "input_policy"
		p.Model = ""
	}
	contextErr := ctx.Err()
	cancel()
	<-watchDone
	state, message := "completed", ""
	if contextErr != nil {
		state = "failed"
		message = "Анализ прерван или превышено время"
	}
	if configChanged.Load() || parent.Err() != nil {
		state = "cancelled"
		message = "Анализ остановлен изменением настроек или выключением сервиса"
	}
	persistCtx, done := context.WithTimeout(context.Background(), 3*time.Second)
	defer done()
	prediction, _ := json.Marshal(p)
	if _, err = h.db.Exec(persistCtx, `UPDATE ai_shadow_items SET state=$3,prediction=$4::jsonb,error=$5,finished_at=NOW() WHERE tenant_id=$1 AND id=$2 AND state='running'`, tenant, id, state, string(prediction), message); err != nil && h.logger != nil {
		h.logger.Error("shadow prediction persistence failed")
	}
}
