// Package shadow measures read-only predictions against explicitly reviewed outcomes.
package shadow

import (
	"crypto/sha256"
	"encoding/binary"
	"flowops-ai/internal/analyzer"
	"flowops-ai/internal/evaluation"
	"fmt"
	"math"
	"sort"
	"strings"
)

type Config struct {
	Enabled        bool               `json:"enabled"`
	CaptureTickets bool               `json:"capture_tickets"`
	AllowExternal  bool               `json:"allow_external"`
	SamplePercent  int                `json:"sample_percent"`
	DailyLimit     int                `json:"daily_limit"`
	AssumedMinutes float64            `json:"assumed_minutes"`
	HourlyRate     float64            `json:"hourly_rate"`
	Currency       string             `json:"currency"`
	Prices         *evaluation.Prices `json:"prices,omitempty"`
}

func DefaultConfig() Config { return Config{SamplePercent: 100, DailyLimit: 100, Currency: "RUB"} }
func (c Config) Validate() error {
	if c.SamplePercent < 1 || c.SamplePercent > 100 || c.DailyLimit < 1 || c.DailyLimit > 500 {
		return fmt.Errorf("Выборка должна быть 1–100%%, лимит — 1–500 анализов в сутки")
	}
	if math.IsNaN(c.AssumedMinutes) || math.IsInf(c.AssumedMinutes, 0) || c.AssumedMinutes < 0 || c.AssumedMinutes > 1440 || math.IsNaN(c.HourlyRate) || math.IsInf(c.HourlyRate, 0) || c.HourlyRate < 0 || c.HourlyRate > 1e6 {
		return fmt.Errorf("Проверьте допущения по времени и стоимости часа")
	}
	if c.Currency != "RUB" && c.Currency != "USD" && c.Currency != "EUR" {
		return fmt.Errorf("Выберите RUB, USD или EUR")
	}
	return evaluation.ValidatePrices(c.Prices)
}
func Sampled(tenant, source, key string, percent int) bool {
	if percent <= 0 {
		return false
	}
	if percent >= 100 {
		return true
	}
	sum := sha256.Sum256([]byte(tenant + "\x00" + source + "\x00" + key))
	return int(binary.BigEndian.Uint64(sum[:8])%100) < percent
}

type Prediction struct {
	Department string         `json:"department"`
	Priority   string         `json:"priority"`
	Answer     string         `json:"answer"`
	Source     string         `json:"source"`
	Provider   string         `json:"provider"`
	Model      string         `json:"model"`
	Mode       string         `json:"mode"`
	ElapsedMS  int64          `json:"elapsed_ms"`
	Blocked    bool           `json:"blocked"`
	Note       string         `json:"note,omitempty"`
	Usage      analyzer.Usage `json:"usage"`
}
type Review struct {
	Department       string `json:"department"`
	Priority         string `json:"priority"`
	AnswerAcceptable *bool  `json:"answer_acceptable"`
	Comment          string `json:"comment"`
}

func (r Review) Validate() error {
	if len([]rune(r.Department)) > 100 || len([]rune(r.Comment)) > 2000 || strings.ContainsRune(r.Department, 0) {
		return fmt.Errorf("Слишком длинное решение специалиста")
	}
	if r.Priority != "" && r.Priority != "low" && r.Priority != "medium" && r.Priority != "high" {
		return fmt.Errorf("Некорректный фактический приоритет")
	}
	return nil
}

type Record struct {
	State      string
	Cohort     string
	Prediction *Prediction
	Review     *Review
	Prices     *evaluation.Prices
}
type Metric struct {
	Matched  int      `json:"matched"`
	Reviewed int      `json:"reviewed"`
	Percent  *float64 `json:"percent"`
}
type Summary struct {
	Count           int    `json:"count"`
	Reviewed        int    `json:"reviewed"`
	Department      Metric `json:"department"`
	Priority        Metric `json:"priority"`
	Answer          Metric `json:"answer"`
	ProposedAnswers int    `json:"proposed_answers"`
	AcceptedAnswers int    `json:"accepted_answers"`
}
type Report struct {
	SampleSize          int                `json:"sample_size"`
	States              map[string]int     `json:"states"`
	Summary             Summary            `json:"summary"`
	Modes               map[string]Summary `json:"modes"`
	Cohorts             map[string]int     `json:"cohorts"`
	P50MS               *int64             `json:"p50_ms"`
	P95MS               *int64             `json:"p95_ms"`
	Usage               analyzer.Usage     `json:"usage"`
	EstimatedModelCost  *float64           `json:"estimated_model_cost"`
	CostCurrency        string             `json:"cost_currency,omitempty"`
	PotentialHours      *float64           `json:"potential_hours"`
	PotentialValue      *float64           `json:"potential_value"`
	PotentialCurrency   string             `json:"potential_currency"`
	AssumedMinutes      float64            `json:"assumed_minutes"`
	HourlyRate          float64            `json:"hourly_rate"`
	ActualSavingsProven bool               `json:"actual_savings_proven"`
}

func metric(m *Metric, match bool) {
	m.Reviewed++
	if match {
		m.Matched++
	}
	v := 100 * float64(m.Matched) / float64(m.Reviewed)
	m.Percent = &v
}
func summarize(s *Summary, r Record) {
	s.Count++
	p := r.Prediction
	if p == nil {
		return
	}
	if p.Answer != "" && p.Source != "" && !p.Blocked {
		s.ProposedAnswers++
	}
	if r.Review == nil {
		return
	}
	v := r.Review
	if v.Department != "" || v.Priority != "" || v.AnswerAcceptable != nil {
		s.Reviewed++
	}
	if v.Department != "" {
		metric(&s.Department, v.Department == p.Department)
	}
	if v.Priority != "" {
		metric(&s.Priority, v.Priority == p.Priority)
	}
	if v.AnswerAcceptable != nil && p.Answer != "" && p.Source != "" && !p.Blocked {
		metric(&s.Answer, *v.AnswerAcceptable)
		if *v.AnswerAcceptable {
			s.AcceptedAnswers++
		}
	}
}

// Forecasts apply only to reviewed, accepted answers in this sample. No
// extrapolation to all incoming requests and no claim of achieved savings.
func Summarize(records []Record, cfg Config) Report {
	r := Report{SampleSize: len(records), States: map[string]int{}, Modes: map[string]Summary{}, Cohorts: map[string]int{}, PotentialCurrency: cfg.Currency, AssumedMinutes: cfg.AssumedMinutes, HourlyRate: cfg.HourlyRate, Usage: analyzer.Usage{Models: []string{}}}
	times := []int64{}
	models := map[string]bool{}
	allCostsKnown := true
	cost := 0.0
	costCurrency := ""
	for _, item := range records {
		r.States[item.State]++
		r.Cohorts[item.Cohort]++
		if item.Prediction == nil {
			if item.State == "failed" || item.State == "cancelled" || item.State == "running" {
				allCostsKnown = false
			}
			continue
		}
		p := item.Prediction
		if item.State == "completed" {
			summarize(&r.Summary, item)
			group := r.Modes[p.Mode]
			summarize(&group, item)
			r.Modes[p.Mode] = group
			times = append(times, p.ElapsedMS)
		}
		r.Usage.Requests += p.Usage.Requests
		r.Usage.Failed += p.Usage.Failed
		r.Usage.Reported += p.Usage.Reported
		r.Usage.InputTokens += p.Usage.InputTokens
		r.Usage.OutputTokens += p.Usage.OutputTokens
		for _, model := range p.Usage.Models {
			models[model] = true
		}
		estimated := evaluation.EstimateCost(p.Usage, item.Prices)
		if estimated == nil {
			allCostsKnown = false
		} else {
			cost += *estimated
		}
		if p.Usage.Requests > 0 {
			if item.Prices == nil {
				allCostsKnown = false
			} else if costCurrency != "" && costCurrency != item.Prices.Currency {
				allCostsKnown = false
			} else {
				costCurrency = item.Prices.Currency
			}
		}
	}
	for model := range models {
		r.Usage.Models = append(r.Usage.Models, model)
	}
	sort.Strings(r.Usage.Models)
	if allCostsKnown {
		r.EstimatedModelCost = &cost
		r.CostCurrency = costCurrency
	}
	sort.Slice(times, func(i, j int) bool { return times[i] < times[j] })
	if len(times) > 0 {
		p50 := times[int(math.Ceil(float64(len(times))*.5))-1]
		p95 := times[int(math.Ceil(float64(len(times))*.95))-1]
		r.P50MS = &p50
		r.P95MS = &p95
	}
	if cfg.AssumedMinutes > 0 {
		hours := float64(r.Summary.AcceptedAnswers) * cfg.AssumedMinutes / 60
		r.PotentialHours = &hours
		if cfg.HourlyRate > 0 {
			value := hours * cfg.HourlyRate
			r.PotentialValue = &value
		}
	}
	return r
}
