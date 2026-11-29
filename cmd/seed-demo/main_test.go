package main

import (
	"strings"
	"testing"

	"flowops-ai/internal/aiquality"
)

func TestDemoSpecsAndConfigsValid(t *testing.T) {
	cfg := buildDemoPlatformConfig()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("demo platform config invalid: %v", err)
	}

	wf := demoWorkflowDefinition()
	if err := wf.Validate(nil); err != nil {
		t.Fatalf("demo workflow definition invalid: %v", err)
	}

	specs := buildDemoTickets()
	if len(specs) != 32 {
		t.Fatalf("expected 32 demo tickets, got %d", len(specs))
	}

	seenKeys := map[string]bool{}
	autoResolved := 0
	sync42Count := 0
	cyclicCount := 0
	slaNotifTickets := 0
	aiReviews := 0
	workflowLinked := 0

	for _, s := range specs {
		if seenKeys[s.Key] {
			t.Fatalf("duplicate demo ticket key: %s", s.Key)
		}
		seenKeys[s.Key] = true

		if s.Status == "auto_resolved" {
			autoResolved++
			if strings.TrimSpace(s.RAGAnswer) == "" || strings.TrimSpace(s.OperatorReply) != "" || s.WorkSeconds > 0 {
				t.Fatalf("auto_resolved ticket %s violates deflection invariants", s.Key)
			}
		}
		if strings.Contains(s.RawText, "SYNC-42") && s.Status == "closed" && s.RAGAnswer == "" && s.OperatorReply != "" {
			sync42Count++
		}
		if s.CyclicHandoff {
			cyclicCount++
		}
		if len(s.SLANotifications) > 0 {
			slaNotifTickets++
		}
		if s.AIReview != nil {
			aiReviews++
			sample := s.AIReview.Sample
			sample.ID = "feedback-test"
			if err := aiquality.ValidateSynthetic(sample); err != nil {
				t.Fatalf("invalid AI review sample on %s: %v", s.Key, err)
			}
		}
		if s.LinkDemoWorkflowRun {
			workflowLinked++
		}
	}

	if autoResolved != 15 {
		t.Fatalf("expected 15 auto_resolved tickets, got %d", autoResolved)
	}
	if sync42Count != 4 {
		t.Fatalf("expected 4 SYNC-42 knowledge_gap tickets, got %d", sync42Count)
	}
	if cyclicCount != 3 {
		t.Fatalf("expected 3 cyclic handoff tickets, got %d", cyclicCount)
	}
	if slaNotifTickets != 2 {
		t.Fatalf("expected 2 SLA notification tickets, got %d", slaNotifTickets)
	}
	if aiReviews != 2 {
		t.Fatalf("expected 2 AI feedback reviews, got %d", aiReviews)
	}
	if workflowLinked != 1 {
		t.Fatalf("expected 1 workflow-linked ticket, got %d", workflowLinked)
	}

	// Verify QA-09 seeded form categories include business_trip and canonical channels.
	form := demoTicketFormDefinition()
	hasBusinessTrip := false
	for _, cat := range form.Categories {
		if cat.ID == "business_trip" {
			hasBusinessTrip = true
		}
	}
	if !hasBusinessTrip || len(form.Categories) < 6 {
		t.Fatalf("demo ticket form missing business_trip or expected categories: %+v", form.Categories)
	}
	for _, s := range specs {
		if s.Channel == "telegram" {
			t.Fatalf("expected canonical bot channel instead of telegram on %s", s.Key)
		}
	}
	if rpts := demoReportTemplates(); len(rpts) == 0 || rpts[0].Active {
		t.Fatalf("expected inactive seeded report template(s), got %+v", rpts)
	}
	// Verify QA-03 enriched Wi-Fi & Military cert keywords.
	var wifiKW, milKW string
	for _, art := range demoKBArticles() {
		if art.ID == "fa_kb_wifi" {
			wifiKW = strings.Join(art.Keywords, ",")
		}
		if art.ID == "fa_kb_military_cert" {
			milKW = strings.Join(art.Keywords, ",")
		}
	}
	if !strings.Contains(wifiKW, "беспроводной интернет") || !strings.Contains(milKW, "военный комиссариат") {
		t.Fatalf("enriched KB keywords missing: wifi=%q military=%q", wifiKW, milKW)
	}
}
