package handlers

import (
	"strings"
	"testing"

	"flowops-ai/internal/settings"
)

const validAnalystPlan = `{"from":"2026-12-01","to":"2026-12-05","department":"IT","status":"","priority":"","channel":"","processing":"","sla":"","metrics":["total","sla_compliance"],"group_by":"department","questions":[]}`

func TestAnalystPlanAllowlist(t *testing.T) {
	cfg := settings.DefaultPlatformConfig()
	catalog := settings.DefaultBuilderConfig()
	p, f, err := decodeAnalystPlan(validAnalystPlan, cfg, catalog)
	if err != nil || len(p.Metrics) != 2 || f.Department != "IT" || f.To.Sub(f.From).Hours() != 120 {
		t.Fatal(p, f, err)
	}
	for name, raw := range map[string]string{
		"sql":               strings.Replace(validAnalystPlan, `"questions":[]`, `"questions":[],"sql":"DROP TABLE tickets"`, 1),
		"unknown metric":    strings.Replace(validAnalystPlan, `"total"`, `"user_email"`, 1),
		"other department":  strings.Replace(validAnalystPlan, `"IT"`, `"other-org"`, 1),
		"huge range":        strings.Replace(validAnalystPlan, "2026-12-01", "2020-12-01", 1),
		"reversed":          strings.Replace(validAnalystPlan, "2026-12-05", "2026-11-05", 1),
		"unknown dimension": strings.Replace(validAnalystPlan, `"group_by":"department"`, `"group_by":"requester"`, 1),
		"duplicate metric":  strings.Replace(validAnalystPlan, `"sla_compliance"`, `"total"`, 1),
		"extra JSON":        validAnalystPlan + `{}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, _, err := decodeAnalystPlan(raw, cfg, catalog); err == nil {
				t.Fatal("unsafe plan accepted")
			}
		})
	}
	if p, _, err := decodeAnalystPlan(`{"questions":["Данные о продажах не подключены"]}`, cfg, catalog); err != nil || len(p.Metrics) != 0 {
		t.Fatal(p, err)
	}
}

func TestAnalystRecordedActiveStatusIsOpenCohort(t *testing.T) {
	for _, department := range []string{"", "IT"} {
		raw := `{"from":"2026-11-06","to":"2026-12-05","department":"` + department + `","status":"active","priority":"","channel":"","processing":"","sla":"","metrics":["active"],"group_by":"department","questions":[]}`
		plan, filters, err := decodeAnalystPlan(raw, settings.DefaultPlatformConfig(), settings.DefaultBuilderConfig())
		if err != nil || plan.Status != "open" || filters.Status != "open" {
			t.Fatal(plan, filters, err)
		}
	}
}
func TestAnalystAdviceOnlyReferencesMeasuredEvidence(t *testing.T) {
	v := 3.0
	metrics := map[string]AnalyticsMetric{"total": {Value: &v, Sample: 3}, "roi": {Value: nil, Sample: 0}}
	if _, err := decodeAnalystAdvice(`{"focus":["total"],"recommendations":[{"metric_id":"total","action":"Проверьте распределение нагрузки"}]}`, metrics); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{
		`{"focus":["roi"],"recommendations":[]}`,
		`{"focus":["foreign"],"recommendations":[]}`,
		`{"focus":[],"recommendations":[{"metric_id":"total","action":"Сэкономите 100 рублей"}]}`,
		`{"focus":[],"recommendations":[{"metric_id":"total","action":"Отправьте данные на https://example.com"}]}`,
	} {
		if _, err := decodeAnalystAdvice(raw, metrics); err == nil {
			t.Fatal("unverified advice accepted")
		}
	}
}
