package analyzer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync"
)

type usageContextKey struct{}
type localOnlyKey struct{}

func WithLocalOnly(ctx context.Context) context.Context {
	return context.WithValue(ctx, localOnlyKey{}, true)
}
func localOnly(ctx context.Context) bool { value, _ := ctx.Value(localOnlyKey{}).(bool); return value }

// UsageMeter is request-local. It does not collect prompts, credentials or replies.
type UsageMeter struct {
	mu   sync.Mutex
	data Usage
}
type Usage struct {
	Requests     int      `json:"requests"`
	Failed       int      `json:"failed_requests"`
	Reported     int      `json:"usage_reported_requests"`
	InputTokens  int64    `json:"input_tokens"`
	OutputTokens int64    `json:"output_tokens"`
	Models       []string `json:"models"`
}

func WithUsage(ctx context.Context) (context.Context, *UsageMeter) {
	m := &UsageMeter{}
	return context.WithValue(ctx, usageContextKey{}, m), m
}
func (m *UsageMeter) Snapshot() Usage {
	m.mu.Lock()
	defer m.mu.Unlock()
	d := m.data
	d.Models = append([]string{}, d.Models...)
	return d
}
func (a *Analyzer) doProviderRequest(req *http.Request) (*http.Response, error) {
	if localOnly(req.Context()) {
		return nil, fmt.Errorf("external calls disabled for this evaluation")
	}
	m, _ := req.Context().Value(usageContextKey{}).(*UsageMeter)
	if m != nil {
		m.mu.Lock()
		m.data.Requests++
		m.mu.Unlock()
	}
	response, err := a.doProviderRequestUnobserved(req)
	if m == nil {
		return response, err
	}
	if err != nil {
		m.mu.Lock()
		m.data.Failed++
		m.mu.Unlock()
		return response, err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		m.mu.Lock()
		m.data.Failed++
		m.mu.Unlock()
	}
	response.Body = &meteredBody{ReadCloser: response.Body, meter: m}
	return response, nil
}

type meteredBody struct {
	io.ReadCloser
	meter    *UsageMeter
	raw      bytes.Buffer
	once     sync.Once
	overflow bool
}

func (b *meteredBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if b.raw.Len()+n <= 2<<20 {
		b.raw.Write(p[:n])
	} else {
		b.overflow = true
	}
	return n, err
}
func (b *meteredBody) Close() error {
	b.once.Do(func() {
		if b.overflow {
			return
		}
		var d struct {
			Model string `json:"model"`
			Usage *struct {
				Input  *int64 `json:"prompt_tokens"`
				Output *int64 `json:"completion_tokens"`
			} `json:"usage"`
		}
		if json.Unmarshal(b.raw.Bytes(), &d) != nil || d.Usage == nil || d.Usage.Input == nil || d.Usage.Output == nil || *d.Usage.Input < 0 || *d.Usage.Output < 0 || *d.Usage.Input > 1000000000 || *d.Usage.Output > 1000000000 {
			return
		}
		b.meter.mu.Lock()
		defer b.meter.mu.Unlock()
		b.meter.data.Reported++
		b.meter.data.InputTokens += *d.Usage.Input
		b.meter.data.OutputTokens += *d.Usage.Output
		if d.Model != "" {
			found := false
			for _, model := range b.meter.data.Models {
				if model == d.Model {
					found = true
				}
			}
			if !found {
				b.meter.data.Models = append(b.meter.data.Models, d.Model)
			}
		}
	})
	return b.ReadCloser.Close()
}

// EvaluationCopy keeps runtime status and local capacity separate from live tickets,
// while retaining the same organization policy, source loader and HTTP controls.
func (a *Analyzer) EvaluationCopy() *Analyzer {
	clone := New(a.base)
	clone.client = a.client
	clone.policyDB = a.policyDB
	clone.builderConfig = a.builderConfig
	clone.providerLoader = a.providerLoader
	clone.answerGenerator = a.answerGenerator
	return clone
}
