package handlers

import "testing"

func TestTwinSignalsAreEvidenceBased(t *testing.T) {
	nodes := []TwinNode{{ID: "it", Open: 5, Unassigned: 2, OverdueResolution: 1, Operators: 1}, {ID: "hr", Open: 1, Operators: 0}, {ID: "empty", Open: 0}}
	waits := []TwinWait{{NodeID: "it", Steps: 4, LongWaiting: 1, OldestSeconds: 100000}, {NodeID: "hr", Steps: 2, LongWaiting: 0}}
	signals := twinSignals(nodes, waits)
	if len(signals) != 4 {
		t.Fatal(signals)
	}
	for _, s := range signals {
		if s.NodeID == "empty" {
			t.Fatal("empty node labelled as bottleneck")
		}
		if s.Kind == "workflow_wait_24h" && s.Count != 1 {
			t.Fatal("all waiting steps counted as long waits")
		}
	}
}
