package handlers

import (
	"context"
	"strings"

	"flowops-ai/internal/intake"
	"flowops-ai/internal/models"
	"flowops-ai/internal/security"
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

func (h *TicketsHandler) prepareDialogueAnswer(ctx context.Context, previous models.Ticket, body string) (*string, bool) {
	text := dialogueRequestContext(previous, body)
	// Consult the approved source before requesting optional incident facts: if
	// its next step is already supported, no additional interview is necessary.
	if h.analyzer != nil {
		answer := h.analyzer.Analyze(ctx, text).RAGAnswer
		if answer != nil {
			repeated := false
			for _, message := range previous.Messages {
				if message.Role == "assistant" && strings.TrimSpace(message.Body) == strings.TrimSpace(*answer) {
					repeated = true
					break
				}
			}
			if !repeated {
				return answer, false
			}
		}
	}
	lower := strings.ToLower(body)
	if previous.RAGAnswer != nil && (strings.Contains(lower, "не помог") || strings.Contains(lower, "не сработ")) {
		return nil, false
	}
	plan := h.IntakePlan(ctx, text, intake.Details{})
	if !plan.Ready && len(plan.Fields) > 0 {
		question := plan.Fields[0].Label
		if plan.Fields[0].Hint != "" {
			question += "\n" + plan.Fields[0].Hint
		}
		for _, message := range previous.Messages {
			if message.Role == "assistant" && strings.TrimSpace(message.Body) == strings.TrimSpace(question) {
				return nil, false
			}
		}
		return &question, true
	}
	return nil, false
}
