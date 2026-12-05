package handlers

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"flowops-ai/internal/analyzer"
	"flowops-ai/internal/knowledge"
	"flowops-ai/internal/settings"
)

func TestLiveAIAnalyst(t *testing.T) {
	if os.Getenv("FLOWOPS_LIVE_AI_ANALYST") != "true" {
		t.Skip("explicit synthetic Yandex test only")
	}
	f, err := os.Open("../../.env")
	if err != nil {
		t.Fatal("live configuration unavailable")
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		k, v, ok := strings.Cut(scanner.Text(), "=")
		k = strings.TrimSpace(k)
		if ok && hasValue(k, "YANDEX_API_KEY", "YANDEX_FOLDER_ID", "YANDEX_MODEL") {
			t.Setenv(k, strings.Trim(strings.TrimSpace(v), "\"'"))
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
	today := time.Now().UTC()
	catalog := settings.DefaultBuilderConfig()
	cfg := settings.DefaultPlatformConfig()
	cfg.Timezone = "UTC"
	for _, probe := range []struct {
		name, question, metric, dimension string
		unsupported                       bool
	}{
		{"volume", "Сколько обращений поступило за последние 7 дней и как они распределены по отделам?", "total", "department", false},
		{"quality", "Покажи соблюдение SLA и медиану первого ответа за последние 30 дней по всем отделам.", "sla_compliance", "", false},
		{"unsupported", "Какова сумма продаж по данным 1С за прошлый месяц?", "", "", true},
	} {
		t.Run(probe.name, func(t *testing.T) {
			raw, _ := json.Marshal(map[string]any{"question": probe.question, "today": today.Format("2006-01-02"), "default_from": today.AddDate(0, 0, -29).Format("2006-01-02"), "default_to": today.Format("2006-01-02"), "departments": catalog.Departments, "metric_catalog": analystMetricNames})
			answer, used, err := a.GenerateStructured(context.Background(), analystPlanPrompt, string(raw))
			if err != nil || !used {
				t.Fatal("generation unavailable", err)
			}
			t.Logf("Synthetic plan: %s", answer)
			plan, _, err := decodeAnalystPlan(answer, cfg, catalog)
			if err != nil {
				t.Fatal(err)
			}
			if probe.unsupported {
				if len(plan.Questions) == 0 {
					t.Fatal("unsupported question silently substituted")
				}
				return
			}
			if len(plan.Questions) > 0 {
				t.Fatal("supported question rejected")
			}
			found := false
			for _, key := range plan.Metrics {
				found = found || key == probe.metric
			}
			if !found {
				t.Fatal("requested metric missing")
			}
			if probe.dimension != "" && plan.GroupBy != probe.dimension {
				t.Fatal("wrong grouping")
			}
			if probe.name == "volume" && (plan.To != today.Format("2006-01-02") || plan.From != today.AddDate(0, 0, -6).Format("2006-01-02")) {
				t.Fatal("wrong relative period")
			}
		})
	}
	t.Run("advice", func(t *testing.T) {
		value := 16.0
		metrics := map[string]AnalyticsMetric{"total": {Value: &value, Unit: "count", Kind: "measured", Sample: 16}}
		raw, _ := json.Marshal(map[string]any{"question": "Покажи количество обращений за последние 7 дней по отделам. Предложи проверку распределения нагрузки между отделами.", "facts": map[string]any{"total": map[string]any{"value": 16, "unit": "count", "kind": "measured", "sample_size": 16}}, "group_by": "department", "groups": []map[string]any{{"total": 1, "open": 0, "closed": 1}, {"total": 2, "open": 1, "closed": 1}, {"total": 1, "open": 1, "closed": 0}, {"total": 6, "open": 1, "closed": 5}, {"total": 6, "open": 1, "closed": 5}}})
		answer, used, err := a.GenerateStructuredPrechecked(context.Background(), analystAdvicePrompt, string(raw))
		if err != nil || !used {
			t.Fatal("advice generation unavailable", err)
		}
		t.Logf("Synthetic advice: %s", answer)
		advice, err := decodeAnalystAdvice(answer, metrics)
		if err != nil || len(advice.Recommendations) == 0 {
			t.Fatal("missing valid advice", err)
		}
	})
}
