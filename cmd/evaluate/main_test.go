package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestBaselineLoaderAcceptsWebReport(t *testing.T) {
	path := filepath.Join(t.TempDir(), "baseline.json")
	raw, _ := json.Marshal(map[string]any{"report": map[string]any{"version": 1, "dataset_sha256": "same", "complete": true}})
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	report, err := loadBaseline(path)
	if err != nil || report.DatasetHash != "same" {
		t.Fatal(report, err)
	}
}
func TestFailedAcceptanceWritesReportAndReturnsError(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "cases.json")
	out := filepath.Join(root, "report.json")
	raw := `{"kind":"synthetic","cases":[{"id":"one","text":"Нужна помощь","department":"HR","priority":"medium","source":""}]}`
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	if err := run(path, root, out, false); err == nil {
		t.Fatal("wrong department passed")
	}
	report, err := loadBaseline(out)
	if err != nil || report.GatePassed {
		t.Fatal("failed report missing", report, err)
	}
}

func TestEvaluationRejectsUnlabelledOrRealData(t *testing.T) {
	for _, value := range []string{`{"kind":"real","cases":[{"id":"a","text":"x"}]}`, `{"kind":"synthetic","cases":[]}`} {
		file := filepath.Join(t.TempDir(), "cases.json")
		if err := os.WriteFile(file, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
		if err := run(file, t.TempDir(), "", true); err == nil {
			t.Fatal("unsafe or empty evaluation accepted")
		}
	}
}
