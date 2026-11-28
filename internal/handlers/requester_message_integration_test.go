package handlers

import (
	"bufio"
	"context"
	"flowops-ai/internal/analyzer"
	"flowops-ai/internal/knowledge"
	"flowops-ai/internal/models"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRequesterMessagePresentationIsCachedWithoutChangingEvidence(t *testing.T) {
	db := replyTestDB(t)
	h := &TicketsHandler{db: db}
	ctx := context.Background()
	raw := "Прорвало трубу\n\nУточнения заявителя:\nГде прорвало трубу? На 2 этаже\nЕсть угроза затопления? Да\nВызвана аварийная служба? Нет"
	var id int
	if err := db.QueryRow(ctx, `INSERT INTO tickets(raw_text) VALUES($1) RETURNING id`, raw).Scan(&id); err != nil {
		t.Fatal(err)
	}
	calls := 0
	h.structuredGenerator = func(context.Context, string, string) (string, bool, error) {
		calls++
		return `{"message":"Прорвало трубу на 2 этаже. Имеется угроза затопления. Аварийная служба не вызвана."}`, true, nil
	}
	ticket := models.Ticket{ID: id, RawText: raw}
	first := h.requesterMessage(ctx, ticket)
	if first == "" || first != h.requesterMessage(ctx, ticket) || calls != 1 {
		t.Fatal("presentation/cache failed", first, calls)
	}
	var stored string
	if err := db.QueryRow(ctx, `SELECT raw_text FROM tickets WHERE id=$1`, id).Scan(&stored); err != nil || stored != raw {
		t.Fatal("original evidence changed", err)
	}
	h.structuredGenerator = func(context.Context, string, string) (string, bool, error) {
		t.Fatal("plain request called model")
		return "", false, nil
	}
	ticket.RawText = "Простой запрос"
	if h.requesterMessage(ctx, ticket) != "" {
		t.Fatal("unnecessary rewrite")
	}
}

func TestLiveRequesterMessage(t *testing.T) {
	if os.Getenv("FLOWOPS_LIVE_YANDEX_QUALITY") != "true" {
		t.Skip("explicit synthetic live check")
	}
	f, err := os.Open(filepath.Join("..", "..", ".env"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		key, value, ok := strings.Cut(scanner.Text(), "=")
		key = strings.TrimSpace(key)
		if ok && (key == "YANDEX_API_KEY" || key == "YANDEX_FOLDER_ID" || key == "YANDEX_MODEL") {
			t.Setenv(key, strings.Trim(strings.TrimSpace(value), "\"'"))
		}
	}
	t.Setenv("FLOWOPS_AI_PROVIDERS", "yandex")
	t.Setenv("FLOWOPS_AI_ALLOW_SENSITIVE", "false")
	db := replyTestDB(t)
	base, err := knowledge.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a := analyzer.New(base)
	h := &TicketsHandler{db: db, structuredGenerator: a.GenerateStructured}
	raw := "Прорвало трубу\n\nУточнения заявителя:\nГде прорвало трубу? На 2 этаже\nЕсть угроза затопления? Да\nВызвана аварийная служба? Нет"
	var id int
	if err = db.QueryRow(context.Background(), `INSERT INTO tickets(raw_text) VALUES($1) RETURNING id`, raw).Scan(&id); err != nil {
		t.Fatal(err)
	}
	text := h.requesterMessage(context.Background(), models.Ticket{ID: id, RawText: raw})
	lower := strings.ToLower(text)
	if !strings.Contains(lower, "2") || !strings.Contains(lower, "затоплен") || !strings.Contains(lower, "не вызван") || strings.Contains(lower, "?") {
		t.Fatal("facts lost in generated message", text)
	}
	t.Log("Synthetic ready message:", text)
}
