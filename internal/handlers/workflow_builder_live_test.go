package handlers

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"flowops-ai/internal/analyzer"
	"flowops-ai/internal/knowledge"
	"flowops-ai/internal/security"
)

func TestLiveWorkflowBuilder(t *testing.T) {
	if os.Getenv("FLOWOPS_LIVE_WORKFLOW_BUILDER") != "true" {
		t.Skip("explicit synthetic Yandex test only")
	}
	f, err := os.Open("../../.env")
	if err != nil {
		t.Fatal("live configuration unavailable")
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		key, value, ok := strings.Cut(scanner.Text(), "=")
		key = strings.TrimSpace(key)
		if ok && hasValue(key, "YANDEX_API_KEY", "YANDEX_FOLDER_ID", "YANDEX_MODEL") {
			t.Setenv(key, strings.Trim(strings.TrimSpace(value), "\"'"))
		}
	}
	if scanner.Err() != nil || os.Getenv("YANDEX_API_KEY") == "" {
		t.Fatal("incomplete live configuration")
	}
	t.Setenv("FLOWOPS_AI_PROVIDERS", "yandex")
	base, err := knowledge.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a := analyzer.New(base)
	h := NewTicketsHandler(nil, nil, a)
	h.structuredGenerator = func(ctx context.Context, system, input string) (string, bool, error) {
		answer, used, err := a.GenerateStructured(ctx, system, input)
		if used && err == nil {
			t.Logf("Synthetic draft: %s", answer)
		}
		return answer, used, err
	}
	for _, probe := range []struct {
		name, description string
		kinds             []string
	}{
		{"purchase", "После заявки на оборудование создать задачу подготовки предложения, затем согласовать закупку, после согласования уведомить автора. Общий срок 120 минут.", []string{"task", "approve", "notify"}},
		{"parallel", "После заявки параллельно создать две задачи: проверить оборудование и проверить наличие на складе. После обеих проверок согласовать выдачу. Срок 180 минут.", []string{"task", "approve"}},
	} {
		t.Run(probe.name, func(t *testing.T) {
			raw, _ := json.Marshal(map[string]string{"description": probe.description})
			r := httptest.NewRequest("POST", "/api/v1/workflows/draft", strings.NewReader(string(raw))).WithContext(security.WithPrincipal(context.Background(), security.Principal{ID: "synthetic-admin", TenantID: "synthetic", Role: "admin"}))
			w := httptest.NewRecorder()
			h.WorkflowDraft(w, r)
			if w.Code != 200 {
				t.Fatal(w.Code, w.Body.String())
			}
			var result workflowDraft
			if json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Definition == nil {
				t.Fatal("missing draft")
			}
			for _, kind := range probe.kinds {
				found := false
				for _, node := range result.Definition.Nodes {
					found = found || node.Kind == kind
				}
				if !found {
					t.Errorf("missing required step kind %s", kind)
				}
			}
			if result.Definition.Active {
				t.Fatal("draft is active")
			}
			if probe.name == "parallel" {
				parallel := false
				nodes := result.Definition.Nodes
				for i, a := range nodes {
					for _, b := range nodes[i+1:] {
						if a.Kind == "task" && b.Kind == "task" && strings.Join(a.After, ",") == strings.Join(b.After, ",") {
							parallel = true
						}
					}
				}
				if !parallel {
					t.Fatal("parallel tasks were serialized")
				}
			}
		})
	}
}
