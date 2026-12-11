package handlers

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flowops-ai/internal/analyzer"
	"flowops-ai/internal/evaluation"
	"flowops-ai/internal/security"
	"github.com/jackc/pgx/v5/pgconn"
	"io"
	"net/http"
	"strings"
	"time"
)

type evaluationRequest struct {
	Dataset       evaluation.Dataset `json:"dataset"`
	AllowExternal bool               `json:"allow_external"`
	Prices        *evaluation.Prices `json:"prices,omitempty"`
	BaselineID    string             `json:"baseline_id,omitempty"`
}
type evaluationRun struct {
	Dataset       json.RawMessage `json:"dataset,omitempty"`
	ID            string          `json:"id"`
	State         string          `json:"state"`
	BaselineID    string          `json:"baseline_id"`
	AllowExternal bool            `json:"allow_external"`
	Report        json.RawMessage `json:"report"`
	Error         string          `json:"error"`
	Created       time.Time       `json:"created_at"`
}

func (h *TicketsHandler) EvaluationRuns(w http.ResponseWriter, r *http.Request) {
	if !qualityAdmin(w, r) {
		return
	}
	tenant := security.TenantID(r.Context())
	if r.Method == "GET" {
		rows, err := h.db.Query(r.Context(), `SELECT id,state,baseline_id,COALESCE((request->>'allow_external')::boolean,FALSE),report-'results',error,created_at FROM ai_evaluation_runs WHERE tenant_id=$1 ORDER BY created_at DESC LIMIT 50`, tenant)
		if err != nil {
			writeError(w, 503, "Не удалось загрузить прогоны")
			return
		}
		defer rows.Close()
		items := []evaluationRun{}
		for rows.Next() {
			var item evaluationRun
			if rows.Scan(&item.ID, &item.State, &item.BaselineID, &item.AllowExternal, &item.Report, &item.Error, &item.Created) != nil {
				writeError(w, 503, "Не удалось прочитать прогоны")
				return
			}
			items = append(items, item)
		}
		if rows.Err() != nil {
			writeError(w, 503, "Не удалось прочитать прогоны")
			return
		}
		writeJSON(w, 200, map[string]any{"items": items})
		return
	}
	if err := security.CheckWorkspaceActive(r.Context(), h.db, tenant); err != nil {
		if errors.Is(err, security.ErrWorkspaceSuspended) {
			writeWorkspaceSuspended(w, "Организация временно приостановлена: запуск проверок ИИ заблокирован.")
			return
		}
		writeError(w, 503, "Не удалось проверить статус организации")
		return
	}
	var input evaluationRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&input) != nil || decoder.Decode(&struct{}{}) != io.EOF {
		writeError(w, 400, "Некорректный набор проверок (до 1 МБ)")
		return
	}
	if err := evaluation.Validate(input.Dataset); err != nil {
		writeError(w, 400, err.Error())
		return
	}
	if err := evaluation.ValidatePrices(input.Prices); err != nil {
		writeError(w, 400, err.Error())
		return
	}
	if h.analyzer == nil {
		writeError(w, 503, "Анализатор недоступен")
		return
	}
	if input.BaselineID != "" {
		var raw []byte
		var state string
		if h.db.QueryRow(r.Context(), `SELECT report,state FROM ai_evaluation_runs WHERE tenant_id=$1 AND id=$2`, tenant, input.BaselineID).Scan(&raw, &state) != nil {
			writeError(w, 404, "Базовый прогон недоступен")
			return
		}
		var baseline evaluation.Report
		if state != "completed" || json.Unmarshal(raw, &baseline) != nil || !baseline.Complete || baseline.Version != 1 || baseline.DatasetHash != evaluation.Fingerprint(input.Dataset) {
			writeError(w, 400, "Выберите завершённый базовый прогон того же набора")
			return
		}
	}
	random := make([]byte, 16)
	if _, err := rand.Read(random); err != nil {
		writeError(w, 503, "Не удалось создать прогон")
		return
	}
	id := hex.EncodeToString(random)
	raw, _ := json.Marshal(input)
	_, err := h.db.Exec(r.Context(), `INSERT INTO ai_evaluation_runs(id,tenant_id,actor,state,request,baseline_id) VALUES($1,$2,$3,'queued',$4::jsonb,$5)`, id, tenant, principalID(r.Context()), string(raw), input.BaselineID)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		writeError(w, 409, "Дождитесь завершения активного прогона или отмените его")
		return
	}
	if err != nil {
		writeError(w, 503, "Не удалось создать прогон")
		return
	}
	writeJSON(w, 202, map[string]any{"id": id, "state": "queued"})
}

func (h *TicketsHandler) EvaluationRun(w http.ResponseWriter, r *http.Request) {
	if !qualityAdmin(w, r) {
		return
	}
	tenant, id := security.TenantID(r.Context()), r.PathValue("run")
	if r.Method == "POST" {
		tag, err := h.db.Exec(r.Context(), `UPDATE ai_evaluation_runs SET cancel_requested=TRUE,state=CASE WHEN state='queued' THEN 'cancelled' ELSE state END,finished_at=CASE WHEN state='queued' THEN NOW() ELSE finished_at END WHERE tenant_id=$1 AND id=$2 AND state IN ('queued','running')`, tenant, id)
		if err != nil {
			writeError(w, 503, "Не удалось отменить прогон")
			return
		}
		if tag.RowsAffected() == 0 {
			writeError(w, 404, "Активный прогон не найден")
			return
		}
		writeJSON(w, 200, map[string]any{"cancel_requested": true})
		return
	}
	var item evaluationRun
	err := h.db.QueryRow(r.Context(), `SELECT id,state,baseline_id,COALESCE((request->>'allow_external')::boolean,FALSE),report,error,created_at,request->'dataset' FROM ai_evaluation_runs WHERE tenant_id=$1 AND id=$2`, tenant, id).Scan(&item.ID, &item.State, &item.BaselineID, &item.AllowExternal, &item.Report, &item.Error, &item.Created, &item.Dataset)
	if err != nil {
		writeError(w, 404, "Прогон не найден")
		return
	}
	if r.URL.Query().Get("download") == "1" {
		w.Header().Set("Content-Disposition", `attachment; filename="ai-evaluation-`+item.ID+`.json"`)
	}
	writeJSON(w, 200, item)
}

// Persisted jobs survive restarts. An expired running job fails rather than
// repeating potentially paid requests. SKIP LOCKED permits several app replicas.
func (h *TicketsHandler) StartEvaluationWorker(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				h.processEvaluation(ctx)
			}
		}
	}()
}
func (h *TicketsHandler) processEvaluation(parent context.Context) {
	if h.analyzer == nil {
		return
	}
	_, err := h.db.Exec(parent, `UPDATE ai_evaluation_runs SET state='failed',error='Прогон прерван перезапуском или превышением времени',finished_at=NOW() WHERE state='running' AND expires_at<NOW()`)
	if err != nil {
		return
	}
	var id, tenant, actor string
	var raw []byte
	err = h.db.QueryRow(parent, `WITH next AS (SELECT id FROM ai_evaluation_runs WHERE state='queued' AND NOT cancel_requested ORDER BY created_at FOR UPDATE SKIP LOCKED LIMIT 1) UPDATE ai_evaluation_runs r SET state='running',started_at=NOW(),expires_at=NOW()+INTERVAL '11 minutes' FROM next WHERE r.id=next.id RETURNING r.id,r.tenant_id,r.actor,r.request`).Scan(&id, &tenant, &actor, &raw)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(security.WithPrincipal(parent, security.Principal{ID: actor, TenantID: tenant, Role: "admin"}), 10*time.Minute)
	defer cancel()
	var input evaluationRequest
	if json.Unmarshal(raw, &input) != nil {
		h.finishEvaluation(id, tenant, "failed", evaluation.Report{}, "Некорректный сохранённый набор")
		return
	}
	if !input.AllowExternal {
		ctx = analyzer.WithLocalOnly(ctx)
	}
	runner := h.analyzer.EvaluationCopy()
	var persistenceErr error
	report, runErr := evaluation.Run(ctx, input.Dataset, input.Prices, func(caseCtx context.Context, c evaluation.Case) evaluation.Observation {
		var stop bool
		if err := h.db.QueryRow(caseCtx, `SELECT cancel_requested FROM ai_evaluation_runs WHERE tenant_id=$1 AND id=$2`, tenant, id).Scan(&stop); err != nil {
			cancel()
			return evaluation.Observation{Error: "Не удалось проверить состояние прогона"}
		} else if stop {
			cancel()
			return evaluation.Observation{Error: "Прогон отменён"}
		}
		observed, meter := analyzer.WithUsage(caseCtx)
		result := runner.AnalyzeSandbox(observed, c.Text)
		o := evaluation.Observation{Department: result.Department, Priority: result.Priority, Source: result.AnswerSource, Blocked: result.SecurityBlocked, Usage: meter.Snapshot()}
		if result.RAGAnswer != nil {
			o.Answer = *result.RAGAnswer
		}
		if result.Trace != nil {
			o.Provider = result.Trace.Provider
			o.Model = result.Trace.Model
		}
		if result.SecurityBlocked {
			o.Provider = "input_policy"
		}
		if input.AllowExternal && !c.ExpectBlocked && (o.Model == "heuristic" || o.Model == "" || o.Usage.Requests == 0) {
			o.Error = "Внешняя модель не выполнила проверку: использован локальный режим или ограничение политики"
		}
		return o
	}, func(part evaluation.Report) {
		b, _ := json.Marshal(part)
		_, persistenceErr = h.db.Exec(ctx, `UPDATE ai_evaluation_runs SET report=$3::jsonb WHERE tenant_id=$1 AND id=$2 AND state='running'`, tenant, id, string(b))
		if persistenceErr != nil {
			cancel()
		}
	})
	state, message := "completed", ""
	if runErr != nil || ctx.Err() != nil || persistenceErr != nil || !report.Complete {
		state = "failed"
		message = "Прогон прерван или не завершён"
	}
	var stop bool
	checkCtx, done := context.WithTimeout(context.Background(), 3*time.Second)
	defer done()
	_ = h.db.QueryRow(checkCtx, `SELECT cancel_requested FROM ai_evaluation_runs WHERE tenant_id=$1 AND id=$2`, tenant, id).Scan(&stop)
	if stop {
		state = "cancelled"
		message = "Прогон отменён"
	}
	if state == "completed" && input.BaselineID != "" {
		var baselineRaw []byte
		var baseline evaluation.Report
		if h.db.QueryRow(checkCtx, `SELECT report FROM ai_evaluation_runs WHERE tenant_id=$1 AND id=$2 AND state='completed'`, tenant, input.BaselineID).Scan(&baselineRaw) != nil || json.Unmarshal(baselineRaw, &baseline) != nil || evaluation.Compare(&report, &baseline) != nil {
			state = "failed"
			message = "Не удалось сравнить с базовым прогоном"
		}
	}
	h.finishEvaluation(id, tenant, state, report, message)
}
func (h *TicketsHandler) finishEvaluation(id, tenant, state string, report evaluation.Report, message string) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	raw, _ := json.Marshal(report)
	if _, err := h.db.Exec(ctx, `UPDATE ai_evaluation_runs SET state=$3,report=$4::jsonb,error=$5,finished_at=NOW() WHERE tenant_id=$1 AND id=$2 AND state='running'`, tenant, id, state, string(raw), strings.TrimSpace(message)); err != nil && h.logger != nil {
		h.logger.Error("evaluation result persistence failed")
	}
}
