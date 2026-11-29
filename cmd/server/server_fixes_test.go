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

	// Documentation preserves its own sandbox/page behavior without forced CSP overwrite.
	wd := httptest.NewRecorder()
	handler.ServeHTTP(wd, httptest.NewRequest("GET", "/documentation/overview", nil))
	if wd.Header().Get("Content-Security-Policy") != "" {
		t.Fatalf("unexpected CSP overwrite on /documentation: %q", wd.Header().Get("Content-Security-Policy"))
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
}
