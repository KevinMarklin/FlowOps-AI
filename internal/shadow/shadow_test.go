package shadow

import (
	"flowops-ai/internal/analyzer"
	"flowops-ai/internal/evaluation"
	"testing"
)

func flag(v bool) *bool { return &v }
func TestOnlyHumanOutcomesCountAsAccuracyOrPotential(t *testing.T) {
	cfg := DefaultConfig()
	cfg.AssumedMinutes = 12
	cfg.HourlyRate = 600
	p := &Prediction{Department: "IT", Priority: "high", Source: "vpn.md", Answer: "Проверьте сеть", Mode: "external", ElapsedMS: 100}
	unreviewed := Record{State: "completed", Cohort: "captured", Prediction: p}
	report := Summarize([]Record{unreviewed}, cfg)
	if report.Summary.Department.Percent != nil || report.Summary.AcceptedAnswers != 0 || report.PotentialHours == nil || *report.PotentialHours != 0 || report.ActualSavingsProven {
		t.Fatal("unreviewed prediction became ground truth", report)
	}
	approved := unreviewed
	approved.Review = &Review{Department: "IT", Priority: "low", AnswerAcceptable: flag(true)}
	report = Summarize([]Record{unreviewed, approved}, cfg)
	if report.Summary.Department.Reviewed != 1 || report.Summary.Department.Matched != 1 || report.Summary.Priority.Matched != 0 || *report.PotentialHours != .2 || *report.PotentialValue != 120 {
		t.Fatal("incorrect reviewed metrics", report)
	}
	approved.Prediction = &Prediction{Department: "IT", Answer: "Неисточниковый текст", Mode: "local"}
	report = Summarize([]Record{approved}, cfg)
	if report.Summary.AcceptedAnswers != 0 {
		t.Fatal("unsupported answer became an automation candidate")
	}
}
func TestModesAndUnknownCostsAreNotMixed(t *testing.T) {
	cfg := DefaultConfig()
	p := &Prediction{Mode: "external", Usage: analyzer.Usage{Requests: 1, Reported: 1, InputTokens: 1000, OutputTokens: 500, Models: []string{"model"}}}
	records := []Record{{State: "completed", Cohort: "imported", Prediction: p, Prices: &evaluation.Prices{Input: 100, Output: 200, Currency: "RUB"}}, {State: "completed", Cohort: "captured", Prediction: &Prediction{Mode: "local"}}}
	r := Summarize(records, cfg)
	if r.Modes["external"].Count != 1 || r.Modes["local"].Count != 1 || r.Cohorts["imported"] != 1 || r.EstimatedModelCost == nil || *r.EstimatedModelCost != .2 {
		t.Fatal(r)
	}
	records = append(records, Record{State: "failed"})
	r = Summarize(records, cfg)
	if r.EstimatedModelCost != nil {
		t.Fatal("crashed job invented zero usage")
	}
	records = records[:2]
	records[0].Prices = nil
	r = Summarize(records, cfg)
	if r.EstimatedModelCost != nil {
		t.Fatal("missing price became free inference")
	}
}
func TestStableSamplingAndConfigValidation(t *testing.T) {
	if err := DefaultConfig().Validate(); err != nil {
		t.Fatal(err)
	}
	for _, percent := range []int{1, 20, 50, 100} {
		for n := 0; n < 10; n++ {
			if Sampled("org", "crm", "42", percent) != Sampled("org", "crm", "42", percent) {
				t.Fatal("unstable cohort")
			}
		}
	}
	if Sampled("org", "crm", "42", 0) || !Sampled("org", "crm", "42", 100) {
		t.Fatal("wrong selection bounds")
	}
	c := DefaultConfig()
	c.DailyLimit = 0
	if c.Validate() == nil {
		t.Fatal("unbounded daily limit allowed")
	}
	c = DefaultConfig()
	c.SamplePercent = 101
	if c.Validate() == nil {
		t.Fatal("invalid sampling")
	}
	r := Summarize(nil, DefaultConfig())
	if r.PotentialHours != nil || r.PotentialValue != nil || r.P50MS != nil {
		t.Fatal("empty sample invented economics or latency")
	}
}
