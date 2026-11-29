package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	documentation "flowops-ai/docs"
)

func TestHealthHandlerOKAndDegraded(t *testing.T) {
	okHandler := healthHandler(func(context.Context) error { return nil })
	w := httptest.NewRecorder()
	okHandler(w, httptest.NewRequest("GET", "/api/health", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"ok"`) {
		t.Fatalf("expected 200 ok, got %d %s", w.Code, w.Body.String())
	}

	failHandler := healthHandler(func(context.Context) error { return errors.New("db down") })
	w2 := httptest.NewRecorder()
	failHandler(w2, httptest.NewRequest("GET", "/api/health", nil))
	if w2.Code != http.StatusServiceUnavailable || !strings.Contains(w2.Body.String(), `"degraded"`) {
		t.Fatalf("expected 503 degraded, got %d %s", w2.Code, w2.Body.String())
	}
}

func TestSecurityHeadersMiddleware(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	handler := securityHeadersMiddleware(inner)

	// Regular app route gets all security headers.
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest("GET", "/tickets", nil))
	if w.Header().Get("X-Content-Type-Options") != "nosniff" ||
		w.Header().Get("Referrer-Policy") != "no-referrer" ||
		w.Header().Get("X-Frame-Options") != "DENY" ||
		!strings.Contains(w.Header().Get("Content-Security-Policy"), "default-src 'self'") {
		t.Fatalf("missing security headers on /tickets: %+v", w.Header())
	}

	// Widget routes omit X-Frame-Options so embedding works.
	for _, p := range []string{"/widget.js", "/api/v1/widget/config"} {
		ww := httptest.NewRecorder()
		handler.ServeHTTP(ww, httptest.NewRequest("GET", p, nil))
		if ww.Header().Get("X-Frame-Options") != "" {
			t.Fatalf("expected no X-Frame-Options on %s, got %q", p, ww.Header().Get("X-Frame-Options"))
		}
		if ww.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("missing nosniff on %s", p)
		}
	}

	// Documentation and license routes also receive a safe Content-Security-Policy header.
	for _, docPath := range []string{"/documentation/overview", "/license", "/license/"} {
		wd := httptest.NewRecorder()
		handler.ServeHTTP(wd, httptest.NewRequest("GET", docPath, nil))
		if !strings.Contains(wd.Header().Get("Content-Security-Policy"), "default-src 'self'") {
			t.Fatalf("missing safe CSP on %s: %q", docPath, wd.Header().Get("Content-Security-Policy"))
		}
	}
}

func TestResolveEnvChannelTenant(t *testing.T) {
	ctx := context.Background()
	t.Setenv("FLOWOPS_ENV_CHANNEL_TENANT", "")
	t.Setenv("FLOWOPS_DEMO_MODE", "false")
	if got := resolveEnvChannelTenant(ctx, func(context.Context, string) bool { return true }); got != "default" {
		t.Fatalf("expected default when demo mode off, got %q", got)
	}
	t.Setenv("FLOWOPS_DEMO_MODE", "true")
	if got := resolveEnvChannelTenant(ctx, func(_ context.Context, id string) bool { return id == "ws_fa_demo" }); got != "ws_fa_demo" {
		t.Fatalf("expected ws_fa_demo when demo mode on and workspace exists, got %q", got)
	}
	if got := resolveEnvChannelTenant(ctx, func(context.Context, string) bool { return false }); got != "default" {
		t.Fatalf("expected default when ws_fa_demo missing, got %q", got)
	}
	t.Setenv("FLOWOPS_ENV_CHANNEL_TENANT", "ws_custom")
	if got := resolveEnvChannelTenant(ctx, func(context.Context, string) bool { return true }); got != "ws_custom" {
		t.Fatalf("expected explicit env tenant override, got %q", got)
	}
}

func TestSectionRoutesTrailingSlashAndNumericTicketID(t *testing.T) {
	// Ensure web/index.html is resolvable from test working directory.
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	repoRoot := filepath.Dir(filepath.Dir(wd))
	if err := os.Chdir(repoRoot); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(wd) })

	mux := http.NewServeMux()
	registerSectionRoutes(mux)

	for _, okPath := range []string{"/requests", "/requests/", "/tickets", "/tickets/", "/tickets/42", "/tickets/42/"} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", okPath, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("expected 200 for %s, got %d", okPath, w.Code)
		}
	}
	for _, badPath := range []string{"/tickets/abc", "/tickets/abc/", "/tickets/0", "/tickets/-5"} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", badPath, nil))
		if w.Code != http.StatusNotFound {
			t.Fatalf("expected 404 for %s, got %d", badPath, w.Code)
		}
	}

	// Verify /license and /license/ both return 200 with Apache license text.
	documentation.Register(mux, "LICENSE")
	mux.HandleFunc("GET /license/{$}", func(w http.ResponseWriter, r *http.Request) {
		cloned := r.Clone(r.Context())
		u := *r.URL
		u.Path = "/license"
		cloned.URL = &u
		mux.ServeHTTP(w, cloned)
	})
	for _, licPath := range []string{"/license", "/license/"} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", licPath, nil))
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Apache License") {
			t.Fatalf("expected 200 Apache License for %s, got %d", licPath, w.Code)
		}
	}
}
