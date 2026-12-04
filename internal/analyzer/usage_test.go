package analyzer

import (
	"context"
	"flowops-ai/internal/knowledge"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestUsageIsMeasuredAndIsolated(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"model":"test-model","usage":{"prompt_tokens":12,"completion_tokens":7}}`)
	}))
	defer server.Close()
	a := &Analyzer{client: server.Client()}
	ctx, meter := WithUsage(context.Background())
	_, other := WithUsage(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "GET", server.URL, nil)
	response, err := a.doProviderRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	io.ReadAll(response.Body)
	response.Body.Close()
	response.Body.Close()
	usage := meter.Snapshot()
	if usage.Requests != 1 || usage.Reported != 1 || usage.InputTokens != 12 || usage.OutputTokens != 7 || other.Snapshot().Requests != 0 {
		t.Fatal("usage leaked or double counted", usage)
	}
}

func TestLocalEvaluationDoesNotCallProviderOrChangeLiveStatus(t *testing.T) {
	base, err := knowledge.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a := New(base)
	a.setActiveProvider("llm", "live-provider", "live-model")
	clone := a.EvaluationCopy()
	ctx, meter := WithUsage(WithLocalOnly(context.Background()))
	clone.AnalyzeSandbox(ctx, "Нужна помощь")
	req, _ := http.NewRequestWithContext(ctx, "GET", "https://example.invalid", nil)
	if _, err = clone.doProviderRequest(req); err == nil {
		t.Fatal("local-only transport allowed a request")
	}
	if meter.Snapshot().Requests != 0 {
		t.Fatal("local run used provider")
	}
	mode, provider, model := a.ActiveProvider()
	if mode != "llm" || provider != "live-provider" || model != "live-model" {
		t.Fatal("evaluation changed live provider status")
	}
}
func TestMissingUsageIsNotReportedAsZero(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"choices":[]}`) }))
	defer server.Close()
	a := &Analyzer{client: server.Client()}
	ctx, meter := WithUsage(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "GET", server.URL, nil)
	response, err := a.doProviderRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	io.ReadAll(response.Body)
	response.Body.Close()
	usage := meter.Snapshot()
	if usage.Requests != 1 || usage.Reported != 0 {
		t.Fatal("missing usage counted", usage)
	}
}
