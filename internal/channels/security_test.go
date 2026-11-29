package channels

import (
	"bufio"
	"context"
	"encoding/pem"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeServerCAPEM(t *testing.T, s *httptest.Server) string {
	t.Helper()
	caPath := filepath.Join(t.TempDir(), "ca.pem")
	block := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw})
	if err := os.WriteFile(caPath, block, 0600); err != nil {
		t.Fatal(err)
	}
	return caPath
}

func TestMAXRejectsHTTPAndRequiresTrustedTLS(t *testing.T) {
	maxClients.Delete(false)
	maxClients.Delete(true)
	calls := 0
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++; w.WriteHeader(200) }))
	defer s.Close()
	for _, cfg := range []Config{
		{MaxAPIURL: "http://example.test", MaxToken: "synthetic"},
		{MaxAPIURL: s.URL, MaxToken: "synthetic"},
		{MaxAPIURL: s.URL, MaxToken: "synthetic", MaxInsecureTLS: true},
	} {
		if resp, err := maxRequest(context.Background(), cfg, "POST", "/messages", nil, nil); err == nil {
			resp.Body.Close()
			t.Fatal("insecure transport accepted")
		}
	}
	if calls != 0 {
		t.Fatal("token was sent without trusted TLS")
	}
	caFile := writeServerCAPEM(t, s)
	resp, err := maxRequest(context.Background(), Config{MaxAPIURL: s.URL, MaxToken: "synthetic", MaxCAFile: caFile}, "POST", "/messages", nil, nil)
	if err != nil {
		t.Fatalf("trusted custom CA failed: %v", err)
	}
	resp.Body.Close()
	if calls != 1 {
		t.Fatal("trusted custom CA did not reach endpoint")
	}
}

func TestMailParserLimits(t *testing.T) {
	if _, err := readIMAPLine(bufio.NewReader(strings.NewReader(strings.Repeat("x", (64<<10)+1)))); err == nil {
		t.Fatal("unbounded protocol line accepted")
	}
	if _, err := decodeMIMEBodyDepth("text/plain", "", strings.NewReader("text"), 17); err == nil {
		t.Fatal("excessive MIME depth accepted")
	}
	line, err := readIMAPLine(bufio.NewReader(strings.NewReader("* OK ready\r\n")))
	if err != nil || line != "* OK ready\r\n" {
		t.Fatalf("valid greeting rejected: %q %v", line, err)
	}
}

func TestMAXDoesNotRedirectCredentials(t *testing.T) {
	calls := 0
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++; w.WriteHeader(200) }))
	defer target.Close()
	source := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target.URL, 307) }))
	defer source.Close()
	client := source.Client()
	client.CheckRedirect = rejectChannelRedirect
	maxClients.Store(false, client)
	t.Cleanup(func() { maxClients.Delete(false) })
	if resp, err := maxRequest(context.Background(), Config{MaxAPIURL: source.URL, MaxToken: "synthetic"}, "POST", "/messages", nil, nil); err == nil {
		resp.Body.Close()
		t.Fatal("redirect allowed")
	}
	if calls != 0 {
		t.Fatal("redirect received credentials")
	}
}

func TestMailDialCancellationInterruptsStalledHandshake(t *testing.T) {
	prev := allowLoopbackMailForTest
	allowLoopbackMailForTest = true
	t.Cleanup(func() { allowLoopbackMailForTest = prev })
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	done := make(chan struct{})
	defer close(done)
	go func() {
		conn, err := listener.Accept()
		if err == nil {
			defer conn.Close()
			<-done
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	started := time.Now()
	conn, cleanup, err := dialMail(ctx, listener.Addr().String())
	if err == nil {
		cleanup()
		conn.Close()
		t.Fatal("stalled TLS handshake succeeded")
	}
	if time.Since(started) > time.Second {
		t.Fatal("context did not interrupt mail connection")
	}
}

func TestDisabledDispatcherNeverClaimsSuccess(t *testing.T) {
	d := NewDispatcher(Config{})
	for _, tc := range []struct{ channel, sender string }{{"bot", "tg:1"}, {"bot", "max:1"}, {"email", "user@example.test"}, {"bot", "unknown"}} {
		if d.Dispatch(context.Background(), tc.channel, tc.sender, 1, "", "request", "reply") == nil {
			t.Fatalf("disabled destination reported delivered: %+v", tc)
		}
	}
}

func TestForTenantRespectsConfiguredEnvChannelTenant(t *testing.T) {
	envCfg := Config{
		TenantID:      "ws_fa_demo",
		TelegramToken: "tg-demo-token",
		MaxToken:      "max-demo-token",
		MailUser:      "helpdesk@example.test",
		MailIMAPHost:  "imap.example.test",
		MailSMTPHost:  "smtp.example.test",
	}
	fa := ForTenant("ws_fa_demo", envCfg, Config{TenantID: "ws_fa_demo"}, nil)
	if fa.TelegramToken != "tg-demo-token" || fa.MaxToken != "max-demo-token" || fa.MailUser != "helpdesk@example.test" {
		t.Fatalf("expected env credentials on ws_fa_demo, got %+v", fa)
	}
	def := ForTenant("default", envCfg, Config{TenantID: "default"}, nil)
	if def.TelegramToken != "" || def.MaxToken != "" || def.MailUser != "" {
		t.Fatalf("default should not inherit env credentials when env tenant is ws_fa_demo: %+v", def)
	}
	other := ForTenant("ws_other", envCfg, Config{TenantID: "ws_other"}, nil)
	if other.TelegramToken != "" || other.MaxToken != "" || other.MailUser != "" {
		t.Fatalf("other tenant inherited env credentials: %+v", other)
	}
}

func TestFetchMaxAndTelegramBotInfo(t *testing.T) {
	maxSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/me" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"user_id":4242,"username":"se13744873_1_bot","name":"FlowOps MAX"}`))
	}))
	defer maxSrv.Close()
	caFile := writeServerCAPEM(t, maxSrv)
	id, username, name, err := fetchMaxBotInfo(context.Background(), Config{MaxAPIURL: maxSrv.URL, MaxToken: "tok", MaxCAFile: caFile})
	if err != nil || id != 4242 || username != "se13744873_1_bot" || name != "FlowOps MAX" {
		t.Fatalf("unexpected MAX /me result: id=%d user=%q name=%q err=%v", id, username, name, err)
	}

	tgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/getMe") {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"ok":true,"result":{"id":777,"username":"finblabla_bot","first_name":"FinBot"}}`))
	}))
	defer tgSrv.Close()
	prevBase := telegramAPIBase
	telegramAPIBase = tgSrv.URL
	t.Cleanup(func() { telegramAPIBase = prevBase })
	tgID, tgUser, tgName, err := fetchTelegramBotInfo(context.Background(), "123:abc")
	if err != nil || tgID != 777 || tgUser != "finblabla_bot" || tgName != "FinBot" {
		t.Fatalf("unexpected Telegram getMe result: id=%d user=%q name=%q err=%v", tgID, tgUser, tgName, err)
	}
}
