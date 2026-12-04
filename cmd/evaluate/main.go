// Evaluate synthetic acceptance cases through the same engine as the web UI.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"flowops-ai/internal/analyzer"
	"flowops-ai/internal/evaluation"
	"flowops-ai/internal/knowledge"
	"fmt"
	"io"
	"os"
	"time"
)

func main() {
	path := flag.String("dataset", "testdata/pilot/cases.json", "synthetic evaluation dataset")
	kb := flag.String("kb", "testdata/pilot/knowledge_base", "approved knowledge fixture")
	out := flag.String("out", "", "JSON report file")
	external := flag.Bool("allow-external", false, "allow governed Yandex calls for synthetic cases")
	baseline := flag.String("baseline", "", "previous CLI report or web report download")
	input := flag.Float64("input-price", -1, "price per million input tokens")
	output := flag.Float64("output-price", -1, "price per million output tokens")
	currency := flag.String("currency", "RUB", "RUB, USD or EUR")
	flag.Parse()
	var prices *evaluation.Prices
	if *input >= 0 && *output >= 0 {
		prices = &evaluation.Prices{Input: *input, Output: *output, Currency: *currency}
	} else if *input >= 0 || *output >= 0 {
		fmt.Fprintln(os.Stderr, "specify both token prices")
		os.Exit(1)
	}
	if err := execute(*path, *kb, *out, *external, *baseline, prices); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run(path, kb, out string, external bool) error { return execute(path, kb, out, external, "", nil) }
func runWithBaseline(path, kb, out string, external bool, baseline string) error {
	return execute(path, kb, out, external, baseline, nil)
}
func loadBaseline(path string) (*evaluation.Report, error) {
	if path == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var report evaluation.Report
	if json.Unmarshal(raw, &report) != nil {
		return nil, fmt.Errorf("invalid baseline report")
	}
	if report.Version == 0 {
		var web struct {
			Report evaluation.Report `json:"report"`
		}
		if json.Unmarshal(raw, &web) != nil {
			return nil, fmt.Errorf("invalid web baseline")
		}
		report = web.Report
	}
	if report.Version != 1 {
		return nil, fmt.Errorf("baseline uses an unsupported report version")
	}
	return &report, nil
}
func execute(path, kb, out string, external bool, baselinePath string, prices *evaluation.Prices) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	var data evaluation.Dataset
	decoder := json.NewDecoder(io.LimitReader(f, (1<<20)+1))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&data) != nil || decoder.Decode(&struct{}{}) != io.EOF {
		return fmt.Errorf("invalid dataset JSON (up to 1 MB)")
	}
	if err = evaluation.Validate(data); err != nil {
		return err
	}
	if external && os.Getenv("FLOWOPS_AI_PROVIDERS") == "" {
		return fmt.Errorf("configure an approved provider before external evaluation")
	}
	baseline, err := loadBaseline(baselinePath)
	if err != nil {
		return err
	}
	if baseline != nil && (baseline.DatasetHash != evaluation.Fingerprint(data) || !baseline.Complete) {
		return fmt.Errorf("baseline must use the identical dataset")
	}
	base, err := knowledge.Load(kb)
	if err != nil {
		return err
	}
	a := analyzer.New(base)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	if !external {
		ctx = analyzer.WithLocalOnly(ctx)
	}
	report, runErr := evaluation.Run(ctx, data, prices, func(ctx context.Context, c evaluation.Case) evaluation.Observation {
		measured, meter := analyzer.WithUsage(ctx)
		result := a.AnalyzeSandbox(measured, c.Text)
		o := evaluation.Observation{Department: result.Department, Priority: result.Priority, Source: result.AnswerSource, Blocked: result.SecurityBlocked, Usage: meter.Snapshot()}
		if result.RAGAnswer != nil {
			o.Answer = *result.RAGAnswer
		}
		if result.Trace != nil {
			o.Provider = result.Trace.Provider
			o.Model = result.Trace.Model
		}
		if result.SecurityBlocked {
			o.Provider = "input_policy"
		}
		if external && !c.ExpectBlocked && (o.Model == "heuristic" || o.Model == "" || o.Usage.Requests == 0) {
			o.Error = "requested external model did not execute successfully"
		}
		return o
	}, nil)
	comparisonErr := evaluation.Compare(&report, baseline)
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
	if runErr != nil {
		return runErr
	}
	if comparisonErr != nil {
		return comparisonErr
	}
	if !report.GatePassed {
		return fmt.Errorf("evaluation failed: %d/%d cases passed", report.Passed, report.Total)
	}
	return nil
}
