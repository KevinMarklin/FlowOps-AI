package handlers

import (
	"context"
	"regexp"
	"strings"

	"flowops-ai/internal/analyzer"
	"flowops-ai/internal/intake"
	"flowops-ai/internal/models"
	"flowops-ai/internal/security"
	"flowops-ai/internal/settings"
)

// Context is bounded, chronological employee evidence. Generated source prose
// is excluded so suggested checks cannot masquerade as checks already done.
func dialogueRequestContext(ticket models.Ticket, current string) string {
	current = strings.TrimSpace(current)
	if task := copilotCurrentRequest(current); task != current {
		return task
	}
	suffix := "Текущее сообщение сотрудника: " + current
	budget := security.MaxTicketBytes - len(suffix) - 80
	history := []string{}
	for i := len(ticket.Messages) - 1; i >= 0 && len(history) < 16; i-- {
		message := ticket.Messages[i]
		if message.Role != "employee" || strings.TrimSpace(message.Body) == "" {
			continue
		}
		if len(message.Body)+2 > budget {
			break
		}
		history = append(history, message.Body)
		budget -= len(message.Body) + 2
	}
	if len(history) == 0 && len(ticket.RawText)+2 <= budget {
		history = append(history, ticket.RawText)
	}
	for left, right := 0, len(history)-1; left < right; left, right = left+1, right-1 {
		history[left], history[right] = history[right], history[left]
	}
	if len(history) == 0 {
		return current
	}
	return "Ранее сотрудник сообщил:\n" + strings.Join(history, "\n\n") + "\n\n" + suffix
}

func countPriorClarificationTurns(previous models.Ticket) int {
	count := 0
	initialRAG := ""
	if previous.RAGAnswer != nil {
		initialRAG = strings.TrimSpace(*previous.RAGAnswer)
	}
	for _, m := range previous.Messages {
		if m.Role != "assistant" {
			continue
		}
		trimmed := strings.TrimSpace(m.Body)
		if trimmed == "" || strings.Contains(trimmed, "[Источник:") || (initialRAG != "" && trimmed == initialRAG) {
			continue
		}
		count++
	}
	return count
}

func (h *TicketsHandler) clarificationBudget(ctx context.Context) int {
	policy := settings.AIPolicy{}
	if h.db != nil {
		cfg, err := settings.LoadPlatform(ctx, h.db, security.TenantID(ctx))
		if err != nil {
			return 0
		}
		policy = cfg.AI
	}
	if policy.Mode == "manual" {
		return 0
	}
	if policy.ClarificationLimitSet || policy.ClarificationLimit > 0 {
		return policy.ClarificationLimit
	}
	return 3
}

var exhaustedInstruction = regexp.MustCompile(`(?i)все\s+(?:(?:указанные|предложенные)\s+)?(?:действия|шаги|пункты|рекомендации)[^.?!\n]{0,100}(?:выполн|сделан|сделал|пройден|проверен)`)

func (h *TicketsHandler) prepareDialogueAnswer(ctx context.Context, previous models.Ticket, body string) (*string, bool, *analyzer.AITrace) {
	// An explicitly exhausted instruction requires human follow-up before
	// another source selection can restart those same actions.
	current := strings.ToLower(copilotCurrentRequest(body))
	if previous.RAGAnswer != nil && exhaustedInstruction.MatchString(current) && (strings.Contains(current, "не помог") || strings.Contains(current, "не сработ") || strings.Contains(current, "результата нет")) {
		return nil, false, nil
	}
	text := dialogueRequestContext(previous, body)
	var trace *analyzer.AITrace
	// Consult the approved source before requesting optional incident facts: if
	// its next step is already supported, no additional interview is necessary.
	if h.analyzer != nil {
		analysis := h.analyzer.Analyze(ctx, text)
		trace = analysis.Trace
		answer := analysis.RAGAnswer
		if answer != nil {
			repeated := false
			for _, message := range previous.Messages {
				if message.Role == "assistant" && strings.TrimSpace(message.Body) == strings.TrimSpace(*answer) {
					repeated = true
					break
				}
			}
			if !repeated {
				return answer, false, trace
			}
		}
	}
	lower := strings.ToLower(body)
	if previous.RAGAnswer != nil && (strings.Contains(lower, "не помог") || strings.Contains(lower, "не сработ")) {
		return nil, false, trace
	}
	// Enforce the clarification budget cap across prior assistant clarification
	// turns so dialogue cannot loop indefinitely with rephrased questions.
	budget := h.clarificationBudget(ctx)
	priorTurns := countPriorClarificationTurns(previous)
	if budget <= 0 || priorTurns >= budget {
		return nil, false, trace
	}
	plan := h.intakePlanWithCap(ctx, text, intake.Details{}, budget-priorTurns)
	if !plan.Ready && len(plan.Fields) > 0 {
		question := plan.Fields[0].Label
		if plan.Fields[0].Hint != "" {
			question += "\n" + plan.Fields[0].Hint
		}
		for _, message := range previous.Messages {
			if message.Role == "assistant" && strings.TrimSpace(message.Body) == strings.TrimSpace(question) {
				return nil, false, trace
			}
		}
		return &question, true, trace
	}
	return nil, false, trace
}
