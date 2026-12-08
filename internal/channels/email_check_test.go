package channels

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"fmt"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"
)

func testMailTLSCert(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:     []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert := tls.Certificate{
		Certificate: [][]byte{der},
		PrivateKey:  key,
	}
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(parsed)
	return cert, pool
}

func startMockTLSIMAP(t *testing.T, cert tls.Certificate, acceptUser, acceptPass string) string {
	t.Helper()
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_, _ = fmt.Fprint(c, "* OK Mock IMAP ready\r\n")
				reader := bufio.NewReader(c)
				for {
					line, err := reader.ReadString('\n')
					if err != nil {
						return
					}
					trimmed := strings.TrimRight(line, "\r\n")
					parts := strings.SplitN(trimmed, " ", 3)
					if len(parts) < 2 {
						return
					}
					tag, cmd := parts[0], strings.ToUpper(parts[1])
					if cmd == "LOGIN" && len(parts) == 3 {
						expected := fmt.Sprintf("%q %q", acceptUser, acceptPass)
						if parts[2] == expected {
							_, _ = fmt.Fprintf(c, "%s OK LOGIN completed\r\n", tag)
						} else {
							_, _ = fmt.Fprintf(c, "%s NO [AUTHENTICATIONFAILED] Invalid credentials\r\n", tag)
						}
						continue
					}
					if cmd == "LOGOUT" {
						_, _ = fmt.Fprintf(c, "* BYE\r\n%s OK LOGOUT\r\n", tag)
						return
					}
					_, _ = fmt.Fprintf(c, "%s OK\r\n", tag)
				}
			}(conn)
		}
	}()
	return ln.Addr().String()
}

func startMockTLSSMTP(t *testing.T, cert tls.Certificate, acceptUser, acceptPass string) string {
	t.Helper()
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	expectedAuth := base64.StdEncoding.EncodeToString([]byte("\x00" + acceptUser + "\x00" + acceptPass))
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_, _ = fmt.Fprint(c, "220 127.0.0.1 ESMTP Mock\r\n")
				reader := bufio.NewReader(c)
				for {
					line, err := reader.ReadString('\n')
					if err != nil {
						return
					}
					trimmed := strings.TrimRight(line, "\r\n")
					upper := strings.ToUpper(trimmed)
					switch {
					case strings.HasPrefix(upper, "EHLO "), strings.HasPrefix(upper, "HELO "):
						_, _ = fmt.Fprint(c, "250-127.0.0.1\r\n250 AUTH PLAIN\r\n")
					case strings.HasPrefix(upper, "AUTH PLAIN "):
						token := strings.TrimSpace(trimmed[len("AUTH PLAIN "):])
						if token == expectedAuth {
							_, _ = fmt.Fprint(c, "235 2.7.0 Authentication successful\r\n")
						} else {
							_, _ = fmt.Fprint(c, "535 5.7.8 Authentication credentials invalid\r\n")
						}
					case strings.HasPrefix(upper, "QUIT"):
						_, _ = fmt.Fprint(c, "221 Bye\r\n")
						return
					default:
						_, _ = fmt.Fprint(c, "250 OK\r\n")
					}
				}
			}(conn)
		}
	}()
	return ln.Addr().String()
}

func TestCheckEmailCredentialsScenariosAndRussianErrors(t *testing.T) {
	prevLoopback := allowLoopbackMailForTest
	prevPool := mailTLSRootCAs
	allowLoopbackMailForTest = true
	cert, pool := testMailTLSCert(t)
	mailTLSRootCAs = pool
	t.Cleanup(func() {
		allowLoopbackMailForTest = prevLoopback
		mailTLSRootCAs = prevPool
	})

	user := "support@example.ru"
	secret := "super-secret-app-password"
	imapAddr := startMockTLSIMAP(t, cert, user, secret)
	smtpAddr := startMockTLSSMTP(t, cert, user, secret)

	if err := CheckEmailCredentials(context.Background(), imapAddr, smtpAddr, user, secret); err != nil {
		t.Fatalf("expected valid IMAP/SMTP credentials to pass, got: %v", err)
	}

	// Wrong password fails on IMAP auth with Russian error and without leaking password.
	wrongSecret := "wrong-secret-password-999"
	err := CheckEmailCredentials(context.Background(), imapAddr, smtpAddr, user, wrongSecret)
	if err == nil || !strings.Contains(err.Error(), "авторизоваться на сервере IMAP") {
		t.Fatalf("expected Russian IMAP auth error, got: %v", err)
	}
	if strings.Contains(err.Error(), wrongSecret) {
		t.Fatal("error leaked password")
	}

	// IMAP accepts, SMTP rejects.
	smtpStrict := startMockTLSSMTP(t, cert, user, "different-smtp-secret")
	err = CheckEmailCredentials(context.Background(), imapAddr, smtpStrict, user, secret)
	if err == nil || !strings.Contains(err.Error(), "авторизоваться на сервере SMTP") {
		t.Fatalf("expected Russian SMTP auth error, got: %v", err)
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatal("error leaked password")
	}

	// Untrusted TLS certificate produces Russian TLS error.
	mailTLSRootCAs = nil
	err = CheckEmailCredentials(context.Background(), imapAddr, smtpAddr, user, secret)
	if err == nil || !strings.Contains(err.Error(), "TLS-соединения") {
		t.Fatalf("expected Russian TLS error, got: %v", err)
	}
	mailTLSRootCAs = pool

	// Unreachable port produces Russian unreachable error.
	closedLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedAddr := closedLn.Addr().String()
	closedLn.Close()
	err = CheckEmailCredentials(context.Background(), closedAddr, smtpAddr, user, secret)
	if err == nil || !strings.Contains(err.Error(), "недоступен") {
		t.Fatalf("expected Russian unreachable error, got: %v", err)
	}

	// Timeout produces Russian timeout error.
	stalledLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer stalledLn.Close()
	done := make(chan struct{})
	defer close(done)
	go func() {
		if c, e := stalledLn.Accept(); e == nil {
			defer c.Close()
			<-done
		}
	}()
	timeoutCtx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()
	err = CheckEmailCredentials(timeoutCtx, stalledLn.Addr().String(), smtpAddr, user, secret)
	if err == nil || !strings.Contains(err.Error(), "время ожидания") {
		t.Fatalf("expected Russian timeout error, got: %v", err)
	}

	// Missing port produces Russian format error.
	err = CheckEmailCredentials(context.Background(), "imap.mail.ru", smtpAddr, user, secret)
	if err == nil || !strings.Contains(err.Error(), "хост и порт") {
		t.Fatalf("expected Russian format error, got: %v", err)
	}

	// Private IP blocked by SSRF check when loopback override is off.
	allowLoopbackMailForTest = false
	err = CheckEmailCredentials(context.Background(), "127.0.0.1:993", smtpAddr, user, secret)
	if err == nil || !strings.Contains(err.Error(), "политикой безопасности") {
		t.Fatalf("expected Russian security error, got: %v", err)
	}
}
