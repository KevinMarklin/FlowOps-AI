package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestBaselineGateRejectsPerCaseRegressionAndDatasetChange(t *testing.T) {
	path := filepath.Join(t.TempDir(), "baseline.json")
	rows := []map[string]any{{"id": "one", "department_correct": true, "priority_correct": true, "source_correct": true, "answer_correct": true}}
	raw, _ := json.Marshal(map[string]any{"dataset_sha256": "same", "results": rows})
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err := compareBaseline(path, "same", rows); err != nil {
		t.Fatal(err)
	}
	rows[0]["source_correct"] = false
	if compareBaseline(path, "same", rows) == nil {
		t.Fatal("regression passed")
	}
	if compareBaseline(path, "different", rows) == nil {
		t.Fatal("different dataset passed")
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
