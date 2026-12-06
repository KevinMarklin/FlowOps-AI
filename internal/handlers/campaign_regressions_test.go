package handlers

import (
	"context"
	"encoding/json"
	"flowops-ai/internal/analyzer"
	"flowops-ai/internal/knowledge"
	"flowops-ai/internal/models"
	"flowops-ai/internal/security"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDialogueDoesNotRestartExplicitlyExhaustedInstruction(t *testing.T) {
	t.Setenv("FLOWOPS_AI_PROVIDERS", "")
	db := replyTestDB(t)
	base, err := knowledge.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	source := "Проверьте сеть и перезапустите клиент VPN. Если ошибка осталась, передайте специалисту."
	base.SetManagedLoader(func(string) ([]knowledge.Document, error) {
		return []knowledge.Document{{Filename: "vpn-exhausted", Title: "VPN", Department: "IT", Keywords: []string{"VPN"}, Content: source}}, nil
	})
	h := NewTicketsHandler(db, nil, analyzer.New(base))
	ctx := security.WithPrincipal(context.Background(), security.Principal{ID: "employee", TenantID: "default", Role: "employee"})
	previous := models.Ticket{RawText: "Не подключается VPN.", RAGAnswer: &source, Department: "IT"}
	answer, question, _ := h.prepareDialogueAnswer(ctx, previous, "Все действия из инструкции выполнены, результата нет, не помогло.")
	if answer != nil || question {
		t.Fatalf("exhausted instruction restarted: answer=%v question=%v", answer, question)
	}
}

func TestKnowledgeCheckGovernanceMatrix(t *testing.T) {
	db := replyTestDB(t)
	ctx := security.WithPrincipal(context.Background(), security.Principal{ID: "owner", TenantID: "checks", Role: "admin"})
	_, err := db.Exec(ctx, `INSERT INTO workspaces(tenant_id,name,token_prefix,token_hash) VALUES('checks','Checks','c','checks');INSERT INTO kb_articles(id,tenant_id,author_id,state,revision,published_revision,document) VALUES('check-a','checks','owner','published',1,1,'{}'),('check-b','checks','owner','published',1,1,'{}');INSERT INTO kb_article_versions(tenant_id,article_id,revision,state,document,actor) VALUES('checks','check-a',1,'published','{}','owner'),('checks','check-b',1,'published','{}','owner')`)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []struct {
		name, mode, content, model string
		deny, archived, foreign    bool
		status, calls              int
	}{
		{"manual", "manual", "Инструкция", `{"findings":[]}`, false, false, false, 503, 0},
		{"deny-pii", "partial", "Обратитесь на person@example.org", `{"findings":[]}`, true, false, false, 400, 0},
		{"mask-pii", "partial", "Обратитесь на person@example.org", `{"findings":[]}`, false, false, false, 200, 1},
		{"secret", "partial", "Пароль: NeverExportSecret123", `{"findings":[]}`, false, false, false, 400, 0},
		{"archived", "partial", "Инструкция", `{"findings":[]}`, false, true, false, 400, 0},
		{"foreign", "partial", "Инструкция", `{"findings":[]}`, false, false, true, 400, 0},
		{"unknown-reference", "partial", "Инструкция", `{"findings":[{"article_ids":["foreign"],"kind":"conflict","description":"Проверить"}]}`, false, false, false, 502, 1},
		{"malformed", "partial", "Инструкция", `not JSON`, false, false, false, 502, 1},
		{"valid", "partial", "Инструкция", `{"findings":[]}`, false, false, false, 200, 1},
		{"unavailable", "partial", "Инструкция", "", false, false, false, 503, 1},
	} {
		t.Run(p.name, func(t *testing.T) {
			cfg, _ := json.Marshal(map[string]any{"ai": map[string]any{"mode": p.mode, "deny_personal_data": p.deny}})
			if _, e := db.Exec(ctx, `INSERT INTO app_settings(tenant_id,platform_config) VALUES('checks',$1) ON CONFLICT(tenant_id,id) DO UPDATE SET platform_config=EXCLUDED.platform_config`, cfg); e != nil {
				t.Fatal(e)
			}
			state := "published"
			if p.archived {
				state = "archived"
			}
			doc, _ := json.Marshal(ArticleDocument{Title: "Synthetic", Department: "IT", Content: p.content})
			if _, e := db.Exec(ctx, `UPDATE kb_articles SET state=$1 WHERE tenant_id='checks'`, state); e != nil {
				t.Fatal(e)
			}
			if _, e := db.Exec(ctx, `UPDATE kb_article_versions SET document=$1 WHERE tenant_id='checks'`, doc); e != nil {
				t.Fatal(e)
			}
			h := NewTicketsHandler(db, nil, nil)
			calls := 0
			h.structuredGenerator = func(_ context.Context, _, input string) (string, bool, error) {
				calls++
				if strings.Contains(input, "person@example.org") || strings.Contains(input, "NeverExportSecret123") {
					t.Fatal("source privacy bypass")
				}
				return p.model, p.model != "", nil
			}
			ids := []string{"check-a", "check-b"}
			if p.foreign {
				ids[1] = "foreign"
			}
			raw, _ := json.Marshal(map[string]any{"article_ids": ids})
			r := httptest.NewRequest("POST", "/api/v1/kb/checks", strings.NewReader(string(raw))).WithContext(ctx)
			w := httptest.NewRecorder()
			h.KnowledgeChecks(w, r)
			if w.Code != p.status || calls != p.calls {
				t.Fatal(w.Code, w.Body.String(), calls)
			}
		})
	}
}
