package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"flowops-ai/internal/settings"
	"io"
	"net/http"

	"flowops-ai/internal/intake"
	"flowops-ai/internal/security"
)

// IntakePreview never creates or changes tickets. Governed model generation may
// consume organization AI quota; unavailable generation sends no invented questions.
func (h *TicketsHandler) IntakePreview(w http.ResponseWriter, r *http.Request) {
	if err := security.CheckWorkspaceActive(r.Context(), h.db, security.TenantID(r.Context())); err != nil {
		if errors.Is(err, security.ErrWorkspaceSuspended) {
			writeWorkspaceSuspended(w, "Организация временно приостановлена: приём новых заявок отключён.")
			return
		}
		writeError(w, http.StatusServiceUnavailable, "Не удалось проверить статус организации")
		return
	}
	var input struct {
		Message string         `json:"message"`
		Details intake.Details `json:"details"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, security.MaxTicketBytes+8192))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		writeError(w, 400, "Некорректное обращение.")
		return
	}
	if decoder.Decode(&struct{}{}) != io.EOF {
		writeError(w, 400, "Ожидается одно обращение.")
		return
	}
	if security.CheckPromptInput(input.Message, security.MaxTicketBytes) != "" {
		writeError(w, 400, "Обращение требует ручной проверки.")
		return
	}
	if err := intake.Validate(input.Message, input.Details); err != nil {
		writeError(w, 400, err.Error())
		return
	}
	plan := h.IntakePlan(r.Context(), input.Message, input.Details)
	if !plan.Ready && len(plan.Fields) > 0 {
		h.intakeAI.recordPreview(r.Context(), input.Message, plan.Fields)
	}
	writeJSON(w, 200, plan)
}

func (h *TicketsHandler) IntakePlan(ctx context.Context, message string, details intake.Details) intake.Plan {
	return h.intakePlanWithCap(ctx, message, details, -1)
}

func (h *TicketsHandler) intakePlanWithCap(ctx context.Context, message string, details intake.Details, maxCap int) intake.Plan {
	policy := settings.AIPolicy{}
	if h.db != nil {
		cfg, err := settings.LoadPlatform(ctx, h.db, security.TenantID(ctx))
		if err != nil {
			return intake.Plan{Kind: "contextual", Title: "Обращение готово к передаче специалисту", Fields: []intake.Field{}, Ready: true, Source: "unavailable"}
		}
		policy = cfg.AI
	}
	limit := -1
	if policy.ClarificationLimitSet || policy.ClarificationLimit > 0 {
		limit = policy.ClarificationLimit
	}
	if maxCap >= 0 {
		if limit < 0 || maxCap < limit {
			limit = maxCap
		}
	}
	fallback := intake.Plan{}
	return h.contextualIntakePlan(ctx, message, details, limit, policy, fallback)
}
func (h *TicketsHandler) BotIntakePlan(ctx context.Context, sender, message string, details intake.Details) intake.Plan {
	if h.db == nil {
		return h.IntakePlan(ctx, message, details)
	}
	bound, err := security.BotContext(ctx, h.db, sender)
	if err != nil {
		return intake.Plan{Kind: "contextual", Title: "Обращение готово к передаче специалисту", Fields: []intake.Field{}, Ready: true, Source: "unavailable"}
	}
	ctx = bound
	return h.IntakePlan(ctx, message, details)
}
