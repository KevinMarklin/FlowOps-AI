// Package aitest provides opt-in, synthetic live-model test accounting.
// It is imported by tests only and never initializes production services.
package aitest

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type groupKey struct{}
type Case struct {
	Group    string    `json:"group"`
	Name     string    `json:"name"`
	Passed   bool      `json:"passed"`
	Error    string    `json:"error,omitempty"`
	Seconds  float64   `json:"seconds"`
	Requests int       `json:"requests"`
	At       time.Time `json:"at"`
}
type Report struct {
	Requests map[string]int `json:"requests"`
	Denied   map[string]int `json:"denied"`
	Cases    []Case         `json:"cases"`
}
type Campaign struct {
	mu        sync.Mutex
	path      string
	report    Report
	transport http.RoundTripper
}

func New(t *testing.T, name string) *Campaign {
	t.Helper()
	if os.Getenv("FLOWOPS_AI_CAMPAIGN") != "true" {
		t.Skip("explicit bounded synthetic live campaign only")
	}
	f, err := os.Open("../../.env")
	if err != nil {
		t.Fatal("live configuration unavailable")
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	for s.Scan() {
		k, v, ok := strings.Cut(s.Text(), "=")
		k = strings.TrimSpace(k)
		if ok && (k == "YANDEX_API_KEY" || k == "YANDEX_FOLDER_ID" || k == "YANDEX_MODEL") {
			t.Setenv(k, strings.Trim(strings.TrimSpace(v), "\"'"))
		}
	}
	if s.Err() != nil || os.Getenv("YANDEX_API_KEY") == "" {
		t.Fatal("incomplete live configuration")
	}
	t.Setenv("FLOWOPS_AI_PROVIDERS", "yandex")
	t.Setenv("FLOWOPS_AI_EMBEDDINGS", "false")
	t.Setenv("FLOWOPS_AI_ALLOW_SENSITIVE", "false")
	dir := os.Getenv("FLOWOPS_AI_CAMPAIGN_DIR")
	if dir == "" {
		dir = "../../tmp/ai-campaign-2026-12-05"
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	c := &Campaign{path: filepath.Join(dir, name+".json"), transport: http.DefaultTransport, report: Report{Requests: map[string]int{}, Denied: map[string]int{}, Cases: []Case{}}}
	if b, e := os.ReadFile(c.path); e == nil {
		if json.Unmarshal(b, &c.report) != nil {
			t.Fatal("invalid campaign ledger; refusing to reset budgets")
		}
	}
	http.DefaultTransport = c
	t.Cleanup(func() { http.DefaultTransport = c.transport; c.mu.Lock(); defer c.mu.Unlock(); c.save() })
	return c
}
func (c *Campaign) save() {
	b, _ := json.MarshalIndent(c.report, "", "  ")
	if err := os.WriteFile(c.path, b, 0600); err != nil {
		panic("cannot persist AI request ledger")
	}
}
func (c *Campaign) RoundTrip(r *http.Request) (*http.Response, error) {
	if !strings.HasSuffix(r.URL.Hostname(), "cloud.yandex.net") {
		return c.transport.RoundTrip(r)
	}
	group, _ := r.Context().Value(groupKey{}).(string)
	if strings.Contains(r.URL.Path, "textEmbedding") {
		group = "embeddings"
	} else if r.GetBody != nil {
		body, e := r.GetBody()
		if e == nil {
			raw, _ := io.ReadAll(io.LimitReader(body, 256000))
			body.Close()
			var v struct {
				Messages []struct {
					Content string `json:"content"`
				} `json:"messages"`
			}
			if json.Unmarshal(raw, &v) == nil && len(v.Messages) > 0 {
				system := v.Messages[0].Content
				switch {
				case strings.Contains(system, "extracted_summary"):
					group = "classification"
				case strings.Contains(system, "step_ids"):
					group = "regulation_answer"
				case strings.Contains(system, "Ты ведёшь уточняющий диалог") || strings.Contains(system, "Исправь ответ модели для уточняющего"):
					group = "intake_questions"
				}
			}
		}
	}
	c.mu.Lock()
	if group == "" || c.report.Requests[group] >= 20 {
		c.report.Denied[group]++
		c.save()
		c.mu.Unlock()
		return nil, fmt.Errorf("live campaign request cap reached for %s", group)
	}
	c.report.Requests[group]++
	sequence := c.report.Requests[group]
	c.save()
	c.mu.Unlock()
	response, err := c.transport.RoundTrip(r)
	if err == nil && !strings.Contains(r.URL.Path, "textEmbedding") {
		raw, readErr := io.ReadAll(io.LimitReader(response.Body, 2<<20))
		response.Body.Close()
		if readErr != nil {
			return nil, readErr
		}
		response.Body = io.NopCloser(bytes.NewReader(raw))
		dir := filepath.Join(filepath.Dir(c.path), "responses")
		if e := os.MkdirAll(dir, 0700); e == nil {
			_ = os.WriteFile(filepath.Join(dir, fmt.Sprintf("%s-%02d.json", group, sequence)), raw, 0600)
		}
	}
	return response, err
}
func (c *Campaign) Run(t *testing.T, group, name string, fn func(context.Context) error) {
	t.Helper()
	t.Run(group+"/"+name, func(t *testing.T) {
		c.mu.Lock()
		for _, previous := range c.report.Cases {
			if previous.Group == group && previous.Name == name && previous.Passed {
				c.mu.Unlock()
				t.Skip("already passed; preserving request budget")
				return
			}
		}
		before := c.report.Requests[group]
		c.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.WithValue(context.Background(), groupKey{}, group), 45*time.Second)
		defer cancel()
		started := time.Now()
		err := fn(ctx)
		item := Case{Group: group, Name: name, Passed: err == nil, Seconds: time.Since(started).Seconds(), At: time.Now().UTC()}
		if err != nil {
			item.Error = err.Error()
			if len(item.Error) > 1800 {
				item.Error = item.Error[:1800]
			}
		}
		c.mu.Lock()
		item.Requests = c.report.Requests[group] - before
		c.report.Cases = append(c.report.Cases, item)
		c.save()
		c.mu.Unlock()
		if err != nil {
			t.Error(err)
		}
	})
}
