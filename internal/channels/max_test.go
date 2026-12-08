package channels

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"flowops-ai/internal/models"
	"flowops-ai/internal/settings"
)

type maxDialogueTestService struct {
	*dialogueServiceFake
}

func (s *maxDialogueTestService) BotContinue(ctx context.Context, sender, text, key string) (models.Ticket, error) {
	if s.active == 0 {
		return models.Ticket{}, ErrNoActiveDialogue
	}
	return s.dialogueServiceFake.BotContinue(ctx, sender, text, key)
}

func TestSendMaxMessageUsesAuthorizationHeader(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/messages" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.String())
		}
		if got := r.Header.Get("Authorization"); got != "test-max-token" {
			t.Errorf("Authorization = %q", got)
		}
		if r.URL.Query().Get("user_id") != "1234" {
			t.Errorf("user_id = %q", r.URL.Query().Get("user_id"))
		}
		if _, ok := r.URL.Query()["access_token"]; ok {
			t.Error("token must not be sent in query parameters")
		}
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode body: %v", err)
		}
		if body["text"] != "Ответ" {
			t.Errorf("message text = %q", body["text"])
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	maxClients.Store(false, server.Client())
	t.Cleanup(func() { maxClients.Delete(false) })
	cfg := Config{MaxToken: "test-max-token", MaxAPIURL: server.URL}
	if err := sendMaxMessage(context.Background(), cfg, "user_id", "1234", "Ответ"); err != nil {
		t.Fatal(err)
	}
}

type maxSentMessage struct {
	UserID      string
	Text        string
	Attachments []struct {
		Type    string `json:"type"`
		Payload struct {
			Buttons [][]struct {
				Type    string `json:"type"`
				Text    string `json:"text"`
				Payload string `json:"payload"`
			} `json:"buttons"`
		} `json:"payload"`
	} `json:"attachments"`
}

func assertMaxUnifiedMainMenu(t *testing.T, msg maxSentMessage, greeting string) {
	t.Helper()
	for _, want := range []string{
		greeting,
		"**Поддержка сотрудников**",
		"Выберите действие ниже. Для отправки заявки нажмите «Новое обращение».",
	} {
		if !strings.Contains(msg.Text, want) {
			t.Fatalf("missing %q in MAX menu text: %q", want, msg.Text)
		}
	}
	if len(msg.Attachments) != 1 || msg.Attachments[0].Type != "inline_keyboard" {
		t.Fatalf("expected inline_keyboard attachment, got %+v", msg.Attachments)
	}
	expected := []struct{ text, payload string }{
		{"✍️ Новое обращение", "emp:new"},
		{"📁 Мои обращения", "emp:list:0"},
		{"🔍 Найти по номеру", "emp:find"},
		{"ℹ️ Как работает поддержка", "emp:help"},
		{"🔗 Подключить аккаунт сайта", "emp:account"},
	}
	buttons := msg.Attachments[0].Payload.Buttons
	if len(buttons) != len(expected) {
		t.Fatalf("expected %d button rows, got %+v", len(expected), buttons)
	}
	for i, exp := range expected {
		if len(buttons[i]) != 1 || buttons[i][0].Type != "callback" || buttons[i][0].Text != exp.text || buttons[i][0].Payload != exp.payload {
			t.Fatalf("MAX row %d mismatch: got %+v, want %+v", i, buttons[i], exp)
		}
	}
}

func TestMaxBotStartedAndStartCommandSendUnifiedMainMenu(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	greeting := "Здравствуйте! Это служба поддержки: Финансовый университет. Опишите ваш вопрос без паролей и конфиденциальных данных."
	loader := func(context.Context) (settings.BuilderConfig, error) {
		cfg := settings.DefaultBuilderConfig()
		cfg.StartTemplate = greeting
		return cfg, nil
	}

	code := "link_" + strings.Repeat("b", 43)
	var botStarted maxUpdate
	botStarted.UpdateType = "bot_started"
	botStarted.User.UserID = 77

	var startCmd maxUpdate
	startCmd.UpdateType = "message_created"
	startCmd.Message.Sender.UserID = 77
	startCmd.Message.Recipient.ChatID = 77
	startCmd.Message.Recipient.ChatType = "dialog"
	startCmd.Message.Body.MID = "start-1"
	startCmd.Message.Body.Text = "/start"

	var startLink maxUpdate
	startLink.UpdateType = "message_created"
	startLink.Message.Sender.UserID = 77
	startLink.Message.Recipient.ChatID = 77
	startLink.Message.Recipient.ChatType = "dialog"
	startLink.Message.Body.MID = "start-link"
	startLink.Message.Body.Text = "/start " + code

	var linkCmd maxUpdate
	linkCmd.UpdateType = "message_created"
	linkCmd.Message.Sender.UserID = 77
	linkCmd.Message.Recipient.ChatID = 77
	linkCmd.Message.Recipient.ChatType = "dialog"
	linkCmd.Message.Body.MID = "link-1"
	linkCmd.Message.Body.Text = "/link " + code

	var mu sync.Mutex
	var sent []maxSentMessage
	polls := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/updates":
			polls++
			if polls > 1 {
				cancel()
				_ = json.NewEncoder(w).Encode(map[string]any{"updates": []maxUpdate{}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"updates": []maxUpdate{botStarted, startCmd, startLink, linkCmd}, "marker": 1})
		case "/messages":
			var msg maxSentMessage
			if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
				t.Errorf("decode /messages: %v", err)
			}
			msg.UserID = r.URL.Query().Get("user_id")
			mu.Lock()
			sent = append(sent, msg)
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		default:
			t.Errorf("unexpected endpoint %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	maxClients.Store(false, server.Client())
	t.Cleanup(func() { maxClients.Delete(false) })

	service := &dialogueServiceFake{}
	ingest := func(context.Context, models.IngestRequest) (IngestResult, error) {
		t.Fatal("/start or /link must not create tickets")
		return IngestResult{}, nil
	}
	cfg := Config{TenantID: "default", MaxToken: "synthetic-max-token", MaxAPIURL: server.URL, BuilderConfig: loader}
	runMax(ctx, cfg, ingest, slog.New(slog.NewTextHandler(io.Discard, nil)), service)

	mu.Lock()
	defer mu.Unlock()
	if len(sent) != 4 {
		t.Fatalf("expected 4 MAX messages (bot_started, /start, /start link, /link), got %d", len(sent))
	}
	assertMaxUnifiedMainMenu(t, sent[0], greeting)
	assertMaxUnifiedMainMenu(t, sent[1], greeting)

	if service.linkCalls != 2 || service.sender != "max:77" {
		t.Fatalf("expected both /start link_ and /link to bind max:77, got calls=%d sender=%s", service.linkCalls, service.sender)
	}
	for _, idx := range []int{2, 3} {
		if !strings.Contains(sent[idx].Text, "Аккаунт привязан к сайту") || !strings.Contains(sent[idx].Text, "В MAX") {
			t.Fatalf("expected MAX link confirmation in message %d, got %q", idx, sent[idx].Text)
		}
		if len(sent[idx].Attachments) != 1 || len(sent[idx].Attachments[0].Payload.Buttons) != 5 {
			t.Fatalf("expected 5-button main menu after linking in message %d, got %+v", idx, sent[idx].Attachments)
		}
	}
}

func TestMaxAllFiveMenuCallbacksAndTicketLookup(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	cbUpdate := func(id, payload string) maxUpdate {
		var u maxUpdate
		u.UpdateType = "message_callback"
		u.Message.Recipient.ChatType = "dialog"
		u.Message.Recipient.ChatID = 77
		var cb struct {
			ID      string `json:"callback_id"`
			Payload string `json:"payload"`
			User    struct {
				UserID int64 `json:"user_id"`
			} `json:"user"`
		}
		cb.ID = id
		cb.Payload = payload
		cb.User.UserID = 77
		u.Callback = &cb
		return u
	}

	var lookupNumber maxUpdate
	lookupNumber.UpdateType = "message_created"
	lookupNumber.Message.Sender.UserID = 77
	lookupNumber.Message.Recipient.ChatID = 77
	lookupNumber.Message.Recipient.ChatType = "dialog"
	lookupNumber.Message.Body.MID = "num-1"
	lookupNumber.Message.Body.Text = "42"

	var newProblem maxUpdate
	newProblem.UpdateType = "message_created"
	newProblem.Message.Sender.UserID = 77
	newProblem.Message.Recipient.ChatID = 77
	newProblem.Message.Recipient.ChatType = "dialog"
	newProblem.Message.Body.MID = "prob-1"
	newProblem.Message.Body.Text = "Не открывается корпоративный портал"

	updates := []maxUpdate{
		cbUpdate("cb-list", "emp:list:0"),
		cbUpdate("cb-help", "emp:help"),
		cbUpdate("cb-account", "emp:account"),
		cbUpdate("cb-find", "emp:find"),
		lookupNumber,
		cbUpdate("cb-new", "emp:new"),
		newProblem,
	}

	var mu sync.Mutex
	var sent []maxSentMessage
	var answers []string
	polls := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/updates":
			polls++
			if polls > 1 {
				cancel()
				_ = json.NewEncoder(w).Encode(map[string]any{"updates": []maxUpdate{}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"updates": updates, "marker": 1})
		case "/answers":
			mu.Lock()
			answers = append(answers, r.URL.Query().Get("callback_id"))
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		case "/messages":
			var msg maxSentMessage
			if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
				t.Errorf("decode /messages: %v", err)
			}
			mu.Lock()
			sent = append(sent, msg)
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	maxClients.Store(false, server.Client())
	t.Cleanup(func() { maxClients.Delete(false) })

	service := &maxDialogueTestService{
		dialogueServiceFake: &dialogueServiceFake{
			employeeServiceFake: employeeServiceFake{
				tickets: []models.Ticket{{ID: 42, Status: "new", RawText: "Не работает VPN"}},
				ticket:  models.Ticket{ID: 42, Status: "new", Department: "IT", Priority: "medium", RawText: "Не работает VPN"},
			},
		},
	}
	service.active = 99 // simulate previously open ticket dialogue before pressing emp:new
	createdTickets := 0
	ingest := func(_ context.Context, r models.IngestRequest) (IngestResult, error) {
		createdTickets++
		if r.Message != "Не открывается корпоративный портал" {
			t.Errorf("unexpected ingest text: %q", r.Message)
		}
		return IngestResult{TicketID: 42, Status: "assigned_to_operator", ReplyText: "Передано специалисту."}, nil
	}
	cfg := Config{TenantID: "default", MaxToken: "synthetic-max-token", MaxAPIURL: server.URL}
	runMax(ctx, cfg, ingest, slog.New(slog.NewTextHandler(io.Discard, nil)), service)

	mu.Lock()
	defer mu.Unlock()
	if len(answers) != 5 {
		t.Fatalf("expected 5 callback acknowledgements, got %v", answers)
	}
	if len(sent) != 7 {
		t.Fatalf("expected 7 MAX responses, got %d: %+v", len(sent), sent)
	}
	if !strings.Contains(sent[0].Text, "Мои обращения") || sent[0].Attachments[0].Payload.Buttons[0][0].Payload != "emp:ticket:42" {
		t.Fatalf("emp:list:0 failed: %+v", sent[0])
	}
	if !strings.Contains(sent[1].Text, "Опишите проблему") {
		t.Fatalf("emp:help failed: %q", sent[1].Text)
	}
	for _, want := range []string{"Настройки пользователя → Подключённые аккаунты", "MAX", "10 минут", "Почта и пароль от сайта не нужны"} {
		if !strings.Contains(sent[2].Text, want) {
			t.Fatalf("emp:account missing %q: %q", want, sent[2].Text)
		}
	}
	if !strings.Contains(sent[3].Text, "Отправьте номер обращения") {
		t.Fatalf("emp:find failed: %q", sent[3].Text)
	}
	if !strings.Contains(sent[4].Text, "Обращение #42") {
		t.Fatalf("numeric ticket lookup after emp:find failed: %q", sent[4].Text)
	}
	if !strings.Contains(sent[5].Text, "Новое обращение") {
		t.Fatalf("emp:new failed: %q", sent[5].Text)
	}
	if createdTickets != 1 || service.active != 42 {
		t.Fatalf("expected new ticket creation after emp:new, created=%d active=%d", createdTickets, service.active)
	}
}
