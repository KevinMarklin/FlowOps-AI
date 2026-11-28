// Package aiquality manages human-reviewed regression examples, not model training.
package aiquality

import (
	"flowops-ai/internal/security"
	"fmt"
	"strings"
	"unicode/utf8"
)

type Sample struct {
	ID         string   `json:"id"`
	Text       string   `json:"text"`
	Department string   `json:"department"`
	Priority   string   `json:"priority"`
	Source     string   `json:"source"`
	Required   []string `json:"required,omitempty"`
	Forbidden  []string `json:"forbidden,omitempty"`
}

// ValidateSynthetic is deliberately conservative: a review must supply a new,
// sanitized example, not automatically promote a customer's original message.
func ValidateSynthetic(s Sample) error {
	if strings.TrimSpace(s.Text) == "" || strings.TrimSpace(s.Department) == "" || (s.Priority != "low" && s.Priority != "medium" && s.Priority != "high") {
		return fmt.Errorf("Укажите обезличенный пример, отдел и приоритет")
	}
	if len(s.Required) > 10 || len(s.Forbidden) > 10 {
		return fmt.Errorf("Слишком много условий проверки")
	}
	values := append([]string{s.Text, s.Department, s.Source}, s.Required...)
	values = append(values, s.Forbidden...)
	for _, value := range values {
		if !utf8.ValidString(value) || len([]rune(value)) > 4000 || strings.ContainsRune(value, 0) || security.CheckPromptInput(value, security.MaxTicketBytes) != "" || security.MaskPII(value).MaskedCount > 0 {
			return fmt.Errorf("Удалите персональные данные и небезопасные инструкции из примера")
		}
	}
	for _, list := range [][]string{s.Required, s.Forbidden} {
		for _, v := range list {
			if strings.TrimSpace(v) == "" {
				return fmt.Errorf("Условия ответа не должны быть пустыми")
			}
		}
	}
	return nil
}

func AnswerMatches(s Sample, answer string) bool {
	lower := strings.ToLower(answer)
	for _, term := range s.Required {
		if !strings.Contains(lower, strings.ToLower(term)) {
			return false
		}
	}
	for _, term := range s.Forbidden {
		if strings.Contains(lower, strings.ToLower(term)) {
			return false
		}
	}
	return true
}
