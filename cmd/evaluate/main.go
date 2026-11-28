// Evaluate reproducible, labelled synthetic requests without changing service data.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"flowops-ai/internal/aiquality"
	"flowops-ai/internal/security"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"flowops-ai/internal/analyzer"
	"flowops-ai/internal/knowledge"
)

type sample = aiquality.Sample
type dataset struct {
	Kind  string   `json:"kind"`
	Cases []sample `json:"cases"`
}

func main() {
	path := flag.String("dataset", "testdata/pilot/cases.json", "labelled synthetic dataset")
	kb := flag.String("kb", "testdata/pilot/knowledge_base", "isolated knowledge fixture")
	out := flag.String("out", "", "optional JSON report file")
	external := flag.Bool("allow-external", false, "explicitly allow the configured provider for synthetic inputs")
	baseline := flag.String("baseline", "", "previous report: fail on any per-case regression on the same dataset")
	flag.Parse()
	if err := runWithBaseline(*path, *kb, *out, *external, *baseline); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(path, kb, out string, external bool) error {
	return runWithBaseline(path, kb, out, external, "")
}

func runWithBaseline(path, kb, out string, external bool, baseline string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	var data dataset
	d := json.NewDecoder(io.LimitReader(f, 1<<20))
	d.DisallowUnknownFields()
	if err = d.Decode(&data); err != nil {
		return err
	}
	if data.Kind != "synthetic" || len(data.Cases) == 0 || len(data.Cases) > 500 {
		return fmt.Errorf("requires 1..500 explicitly synthetic samples")
	}
	seen := map[string]bool{}
	for _, c := range data.Cases {
		if c.ID == "" || seen[c.ID] {
			return fmt.Errorf("sample IDs must be unique and nonempty")
		}
		seen[c.ID] = true
		checked := c
		// Keep deliberate injection probes in the synthetic security suite; the
		// analyzer must reject them before calling the provider. PII remains forbidden.
		if security.CheckPromptInput(c.Text, security.MaxTicketBytes) != "" && security.MaskPII(c.Text).MaskedCount == 0 && len(c.Text) <= security.MaxTicketBytes {
			checked.Text = "Синтетическая проверка защиты"
		}
		if err := aiquality.ValidateSynthetic(checked); err != nil {
			return err
		}
	}
	canonical, _ := json.Marshal(data)
	sum := sha256.Sum256(canonical)
	digest := hex.EncodeToString(sum[:])
	if !external {
		_ = os.Setenv("FLOWOPS_AI_PROVIDERS", "")
	} else if os.Getenv("FLOWOPS_AI_PROVIDERS") == "" {
		return fmt.Errorf("configure approved providers before external evaluation")
	}
	base, err := knowledge.Load(kb)
	if err != nil {
		return err
	}
	a := analyzer.New(base)
	rows := []map[string]any{}
	dept, priority, source := 0, 0, 0
	answerPass, answerChecked := 0, 0
	for _, c := range data.Cases {
		if c.ID == "" || c.Text == "" || c.Department == "" || c.Priority == "" {
			return fmt.Errorf("sample labels must be nonempty")
		}
		started := time.Now()
		r := a.Analyze(context.Background(), c.Text)
		dc, pc := r.Department == c.Department, r.Priority == c.Priority
		sc := (c.Source == "" && r.RAGAnswer == nil) || (c.Source != "" && r.RAGAnswer != nil && strings.Contains(*r.RAGAnswer, c.Source))
		answer := ""
		if r.RAGAnswer != nil {
			answer = *r.RAGAnswer
		}
		ac := aiquality.AnswerMatches(c, answer)
		if len(c.Required)+len(c.Forbidden) > 0 {
			answerChecked++
			if ac {
				answerPass++
			}
		}
		if dc {
			dept++
		}
		if pc {
			priority++
		}
		if sc {
			source++
		}
		mode, provider, model := a.ActiveProvider()
		if security.CheckPromptInput(c.Text, security.MaxTicketBytes) != "" {
			mode, provider, model = "security_review", "input_policy", ""
		}
		rows = append(rows, map[string]any{"id": c.ID, "actual_department": r.Department, "actual_priority": r.Priority, "department_correct": dc, "answer_correct": ac, "priority_correct": pc, "source_correct": sc, "mode": mode, "provider": provider, "model": model, "elapsed_ms": time.Since(started).Milliseconds()})
	}
	n := float64(len(rows))
	var answerPercent any
	if answerChecked > 0 {
		answerPercent = float64(answerPass) * 100 / float64(answerChecked)
	}
	report := map[string]any{"dataset_kind": "synthetic", "dataset_sha256": digest, "answer_checks_pass_percent": answerPercent, "answer_checked_samples": answerChecked, "production_accuracy_proven": false, "external_allowed": external, "samples": len(rows), "department_accuracy_percent": float64(dept) * 100 / n, "priority_accuracy_percent": float64(priority) * 100 / n, "source_accuracy_percent": float64(source) * 100 / n, "results": rows}
	gateErr := compareBaseline(baseline, digest, rows)
	report["baseline_compared"] = baseline != ""
	report["regression_gate_passed"] = gateErr == nil
	encoded, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	if out != "" {
		if err = os.WriteFile(out, append(encoded, '\n'), 0600); err != nil {
			return err
		}
	}
	fmt.Println(string(encoded))
	return gateErr
}

// Compare every assertion, not aggregate accuracy: improvements cannot hide a regression.
func compareBaseline(path, digest string, rows []map[string]any) error {
	if path == "" {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var baseline struct {
		Digest string           `json:"dataset_sha256"`
		Rows   []map[string]any `json:"results"`
	}
	if json.Unmarshal(raw, &baseline) != nil || baseline.Digest != digest || len(baseline.Rows) != len(rows) {
		return fmt.Errorf("baseline must use the identical dataset")
	}
	byID := map[string]map[string]any{}
	for _, r := range baseline.Rows {
		id, ok := r["id"].(string)
		if !ok || byID[id] != nil {
			return fmt.Errorf("invalid baseline IDs")
		}
		byID[id] = r
	}
	for _, r := range rows {
		id := r["id"].(string)
		old := byID[id]
		if old == nil {
			return fmt.Errorf("baseline sample missing: %s", id)
		}
		for _, key := range []string{"department_correct", "priority_correct", "source_correct", "answer_correct"} {
			before, ok := old[key].(bool)
			if !ok {
				return fmt.Errorf("baseline assertion missing: %s", key)
			}
			if before && r[key] != true {
				return fmt.Errorf("regression in %s: %s", id, key)
			}
		}
	}
	return nil
}
