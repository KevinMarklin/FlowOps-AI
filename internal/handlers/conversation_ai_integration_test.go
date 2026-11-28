package handlers

import (
	"context"
	"flowops-ai/internal/analyzer"
	"flowops-ai/internal/knowledge"
	"flowops-ai/internal/models"
	"flowops-ai/internal/security"
	"io"
	"log/slog"
	"strings"
	"testing"
)

func TestDialogueContextContainsEvidenceNotGeneratedClaims(t *testing.T) {
	ticket := models.Ticket{RawText: "Исходный вопрос", Messages: []models.TicketMessage{{Role: "employee", Body: "Не работает сервис Альфа"}, {Role: "assistant", Body: "Перезагрузите компьютер"}, {Role: "employee", Body: "Ошибка 531"}}}
	text := dialogueRequestContext(ticket, "Пока ничего не пробовал")
	if !strings.Contains(text, "сервис Альфа") || !strings.Contains(text, "531") || strings.Contains(text, "Перезагрузите") {
		t.Fatal(text)
	}
	if text = dialogueRequestContext(ticket, "VPN уже работает. Сейчас нужно оформить отпуск."); strings.Contains(text, "Альфа") || strings.Contains(text, "VPN") {
		t.Fatal("historical task retained", text)
	}
	ticket.Messages = []models.TicketMessage{{Role: "employee", Body: strings.Repeat("я", 50000)}}
	if text = dialogueRequestContext(ticket, "Новое сообщение"); len(text) > security.MaxTicketBytes {
		t.Fatal("unbounded context")
	}
}
func TestDialogueAsksContextThenHandsOffWithoutRepeating(t *testing.T) {
	t.Setenv("FLOWOPS_AI_PROVIDERS", "")
	db := replyTestDB(t)
	ctx := security.WithPrincipal(context.Background(), security.Principal{TenantID: "default", ID: "context-employee", Role: "employee"})
	base, err := knowledge.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := NewTicketsHandler(db, slog.New(slog.NewTextHandler(io.Discard, nil)), analyzer.New(base))
	var id int
	if err = db.QueryRow(ctx, `INSERT INTO tickets(tenant_id,requester_id,raw_text,rag_answer,status) VALUES('default','context-employee','Не открывается сервис Альфа','Первоначальный ответ','awaiting_confirmation') RETURNING id`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	calls := 0
	h.structuredGenerator = func(_ context.Context, system, text string) (string, bool, error) {
		calls++
		if !strings.Contains(text, "Альфа") || !strings.Contains(text, "531") {
			t.Error("context facts lost", text)
		}
		return `{"ready":false,"fields":[{"key":"tried","label":"Что уже проверили?","hint":"Назовите выполненные действия"}]}`, true, nil
	}
	actor := dialogueActor{id: "context-employee"}
	if _, err = h.appendDialogue(ctx, id, actor, "Вижу ошибку 531", "context-1", false); err != nil {
		t.Fatal(err)
	}
	ticket, err := h.readDialogue(ctx, id, actor, 0)
	if err != nil {
		t.Fatal(err)
	}
	if ticket.Status != "new" || ticket.RAGAnswer != nil || ticket.Messages[len(ticket.Messages)-1].Body != "Что уже проверили?\nНазовите выполненные действия" {
		t.Fatalf("clarification treated as solution: %+v", ticket)
	}
	if _, err = h.appendDialogue(ctx, id, actor, "Вижу ошибку 531", "context-1", false); err != nil || calls != 1 {
		t.Fatal("retry regenerated", calls, err)
	}
	h.structuredGenerator = func(_ context.Context, system, text string) (string, bool, error) {
		if !strings.Contains(text, "531") || !strings.Contains(text, "Перезапускал") {
			t.Error("conversation evidence lost", text)
		}
		return `{"ready":true,"fields":[]}`, true, nil
	}
	if _, err = h.appendDialogue(ctx, id, actor, "Перезапускал, ошибка осталась", "context-2", false); err != nil {
		t.Fatal(err)
	}
	ticket, err = h.readDialogue(ctx, id, actor, 0)
	if err != nil || ticket.Status != "assigned_to_operator" {
		t.Fatal("unsupported answer did not handoff", ticket.Status, err)
	}
}
func TestSmartImportAcceptsStructuredObject(t *testing.T) {
	h := &SmartHandler{generator: func(context.Context, string, string) (string, bool, error) {
		return `{"articles":[{"title":"VPN","department":"IT","keywords":["vpn"],"content_markdown":"Подключите корпоративный профиль."}]}`, true, nil
	}}
	articles, used, err := h.generateArticles(context.Background(), "Публичная инструкция", "IT")
	if err != nil || !used || len(articles) != 1 {
		t.Fatal("object contract failed", articles, used, err)
	}
}

func TestDialogueDoesNotSendPreparedQuestionAfterOperatorTakesOver(t *testing.T) {
	db := replyTestDB(t)
	ctx := security.WithTenantID(context.Background(), "default")
	base, err := knowledge.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := NewTicketsHandler(db, slog.New(slog.NewTextHandler(io.Discard, nil)), analyzer.New(base))
	var id int
	if err = db.QueryRow(ctx, `INSERT INTO tickets(tenant_id,requester_id,raw_text,status) VALUES('default','employee-race','Не открывается сервис Альфа','new') RETURNING id`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	h.structuredGenerator = func(context.Context, string, string) (string, bool, error) {
		if _, err := h.appendDialogue(ctx, id, dialogueActor{id: "operator-race", operator: true}, "Специалист уже разбирается", "operator-takeover", false); err != nil {
			t.Fatal(err)
		}
		return `{"ready":false,"fields":[{"key":"tried","label":"Что проверили?","hint":""}]}`, true, nil
	}
	actor := dialogueActor{id: "employee-race"}
	if _, err = h.appendDialogue(ctx, id, actor, "Появилась ошибка 531", "employee-race", false); err != nil {
		t.Fatal(err)
	}
	ticket, err := h.readDialogue(ctx, id, actor, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, message := range ticket.Messages {
		if message.Role == "assistant" && strings.Contains(message.Body, "Что проверили") {
			t.Fatal("stale automation interrupted operator")
		}
	}
	if ticket.OperatorReply == nil || *ticket.OperatorReply != "Специалист уже разбирается" {
		t.Fatal("operator response lost")
	}
}
