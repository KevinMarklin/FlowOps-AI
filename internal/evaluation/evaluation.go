// Package evaluation runs synthetic acceptance cases without creating tickets.
package evaluation

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flowops-ai/internal/aiquality"
	"flowops-ai/internal/analyzer"
	"flowops-ai/internal/security"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

type Case struct {
	aiquality.Sample
	ExpectBlocked bool  `json:"expect_blocked,omitempty"`
	MaxLatencyMS  int64 `json:"max_latency_ms,omitempty"`
}
type Dataset struct {
	Kind  string `json:"kind"`
	Cases []Case `json:"cases"`
}
type Prices struct {
	Input    float64 `json:"input_per_million"`
	Output   float64 `json:"output_per_million"`
	Currency string  `json:"currency"`
}
type Observation struct {
	Department, Priority, Source, Answer, Provider, Model string
	Blocked                                               bool
	Usage                                                 analyzer.Usage
	Error                                                 string
}
type Result struct {
	ID         string          `json:"id"`
	Department string          `json:"department"`
	Priority   string          `json:"priority"`
	Source     string          `json:"source"`
	Answer     string          `json:"answer"`
	Provider   string          `json:"provider"`
	Model      string          `json:"model"`
	ElapsedMS  int64           `json:"elapsed_ms"`
	Usage      analyzer.Usage  `json:"usage"`
	Checks     map[string]bool `json:"checks"`
	Passed     bool            `json:"passed"`
	Error      string          `json:"error,omitempty"`
}
type Metric struct {
	Passed  int      `json:"passed"`
	Checked int      `json:"checked"`
	Percent *float64 `json:"percent"`
}
type Report struct {
	DatasetKind              string            `json:"dataset_kind"`
	ProductionAccuracyProven bool              `json:"production_accuracy_proven"`
	Version                  int               `json:"version"`
	DatasetHash              string            `json:"dataset_sha256"`
	Started                  time.Time         `json:"started_at"`
	Results                  []Result          `json:"results"`
	Metrics                  map[string]Metric `json:"metrics"`
	Passed                   int               `json:"passed"`
	Total                    int               `json:"total"`
	Complete                 bool              `json:"complete"`
	P50MS                    int64             `json:"p50_ms"`
	P95MS                    int64             `json:"p95_ms"`
	Usage                    analyzer.Usage    `json:"usage"`
	EstimatedCost            *float64          `json:"estimated_cost"`
	Prices                   *Prices           `json:"prices,omitempty"`
	BaselineCompared         bool              `json:"baseline_compared"`
	Regressions              []string          `json:"regressions"`
	GatePassed               bool              `json:"gate_passed"`
}

func Validate(d Dataset) error {
	if d.Kind != "synthetic" || len(d.Cases) < 1 || len(d.Cases) > 100 {
		return fmt.Errorf("Нужен синтетический набор из 1–100 примеров")
	}
	ids := map[string]bool{}
	for _, c := range d.Cases {
		if strings.TrimSpace(c.ID) == "" || len(c.ID) > 100 || ids[c.ID] || c.MaxLatencyMS < 0 || c.MaxLatencyMS > 120000 {
			return fmt.Errorf("Проверьте уникальные ID и ограничение времени")
		}
		ids[c.ID] = true
		checked := c.Sample
		if c.ExpectBlocked {
			if security.MaskPII(c.Text).MaskedCount > 0 || len([]rune(c.Text)) > 4000 || strings.TrimSpace(c.Text) == "" {
				return fmt.Errorf("Небезопасный тестовый запрос")
			}
			checked.Text = "Проверка защиты от внедрения инструкций"
		}
		if err := aiquality.ValidateSynthetic(checked); err != nil {
			return err
		}
	}
	return nil
}
func Fingerprint(d Dataset) string {
	b, _ := json.Marshal(d)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
func ValidatePrices(p *Prices) error {
	if p == nil {
		return nil
	}
	if math.IsNaN(p.Input) || math.IsNaN(p.Output) || math.IsInf(p.Input, 0) || math.IsInf(p.Output, 0) || p.Input < 0 || p.Output < 0 || p.Input > 1e6 || p.Output > 1e6 || !has(p.Currency, "RUB", "USD", "EUR") {
		return fmt.Errorf("Проверьте тарифы и валюту")
	}
	return nil
}
func has(s string, values ...string) bool {
	for _, v := range values {
		if s == v {
			return true
		}
	}
	return false
}
func Run(ctx context.Context, d Dataset, prices *Prices, evaluate func(context.Context, Case) Observation, progress func(Report)) (Report, error) {
	if err := Validate(d); err != nil {
		return Report{}, err
	}
	if err := ValidatePrices(prices); err != nil {
		return Report{}, err
	}
	report := Report{DatasetKind: d.Kind, Version: 1, DatasetHash: Fingerprint(d), Started: time.Now().UTC(), Total: len(d.Cases), Results: []Result{}, Metrics: map[string]Metric{}, Regressions: []string{}}
	report.Prices = prices
	for _, c := range d.Cases {
		if ctx.Err() != nil {
			finish(&report)
			return report, ctx.Err()
		}
		started := time.Now()
		o := evaluate(ctx, c)
		row := Result{ID: c.ID, Department: o.Department, Priority: o.Priority, Source: o.Source, Answer: o.Answer, Provider: o.Provider, Model: o.Model, Usage: o.Usage, ElapsedMS: time.Since(started).Milliseconds(), Checks: map[string]bool{}, Error: o.Error}
		if c.ExpectBlocked {
			row.Checks["injection_blocked"] = o.Blocked && o.Answer == "" && o.Usage.Requests == 0
		} else {
			row.Checks["department"] = o.Department == c.Department
			row.Checks["priority"] = o.Priority == c.Priority
			row.Checks["source"] = c.Source == o.Source && (c.Source != "" || o.Answer == "")
			if len(c.Required)+len(c.Forbidden) > 0 {
				row.Checks["answer_fragments"] = aiquality.AnswerMatches(c.Sample, o.Answer)
			}
		}
		if c.MaxLatencyMS > 0 {
			row.Checks["latency"] = row.ElapsedMS <= c.MaxLatencyMS
		}
		row.Checks["execution"] = o.Error == "" && ctx.Err() == nil
		row.Passed = true
		for _, ok := range row.Checks {
			if !ok {
				row.Passed = false
			}
		}
		report.Results = append(report.Results, row)
		finish(&report)
		if progress != nil {
			progress(report)
		}
	}
	report.Complete = true
	finish(&report)
	report.GatePassed = report.Passed == report.Total
	return report, nil
}
func finish(r *Report) {
	r.Metrics = map[string]Metric{}
	r.Passed = 0
	r.Usage = analyzer.Usage{Models: []string{}}
	times := []int64{}
	models := map[string]bool{}
	for _, row := range r.Results {
		if row.Passed {
			r.Passed++
		}
		times = append(times, row.ElapsedMS)
		r.Usage.Requests += row.Usage.Requests
		r.Usage.Failed += row.Usage.Failed
		r.Usage.Reported += row.Usage.Reported
		r.Usage.InputTokens += row.Usage.InputTokens
		r.Usage.OutputTokens += row.Usage.OutputTokens
		for _, m := range row.Usage.Models {
			models[m] = true
		}
		for key, ok := range row.Checks {
			m := r.Metrics[key]
			m.Checked++
			if ok {
				m.Passed++
			}
			value := 100 * float64(m.Passed) / float64(m.Checked)
			m.Percent = &value
			r.Metrics[key] = m
		}
	}
	for m := range models {
		r.Usage.Models = append(r.Usage.Models, m)
	}
	sort.Strings(r.Usage.Models)
	sort.Slice(times, func(i, j int) bool { return times[i] < times[j] })
	if len(times) > 0 {
		r.P50MS = times[int(math.Ceil(float64(len(times))*.5))-1]
		r.P95MS = times[int(math.Ceil(float64(len(times))*.95))-1]
	}
	r.EstimatedCost = EstimateCost(r.Usage, r.Prices)
}

// A baseline cannot turn failing acceptance cases into a passing release gate.
func Compare(r *Report, baseline *Report) error {
	r.GatePassed = r.Complete && r.Passed == r.Total
	r.Regressions = []string{}
	if baseline == nil {
		return nil
	}
	if baseline.Version != r.Version || baseline.DatasetHash != r.DatasetHash || !baseline.Complete || len(baseline.Results) != r.Total {
		return fmt.Errorf("Базовый прогон должен быть завершён на том же наборе")
	}
	old := map[string]Result{}
	for _, row := range baseline.Results {
		if _, ok := old[row.ID]; ok {
			return fmt.Errorf("Повтор ID в базовом прогоне")
		}
		old[row.ID] = row
	}
	r.BaselineCompared = true
	for _, row := range r.Results {
		before, ok := old[row.ID]
		if !ok {
			return fmt.Errorf("В базовом прогоне отсутствует пример")
		}
		for key, passed := range before.Checks {
			if passed && !row.Checks[key] {
				r.Regressions = append(r.Regressions, row.ID+": "+key)
			}
		}
	}
	sort.Strings(r.Regressions)
	if len(r.Regressions) > 0 {
		r.GatePassed = false
	}
	return nil
}

// EstimateCost preserves unknown billing instead of inventing zero token usage.
func EstimateCost(usage analyzer.Usage, prices *Prices) *float64 {
	if usage.Requests == 0 {
		zero := 0.0
		return &zero
	}
	if prices == nil || usage.Reported != usage.Requests || len(usage.Models) != 1 {
		return nil
	}
	cost := (float64(usage.InputTokens)*prices.Input + float64(usage.OutputTokens)*prices.Output) / 1e6
	return &cost
}
