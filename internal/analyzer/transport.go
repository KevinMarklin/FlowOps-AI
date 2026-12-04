package analyzer

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

type yandexCertCacheEntry struct {
	modTime time.Time
	size    int64
	roots   *x509.CertPool
}

var (
	yandexCertCacheMu sync.Mutex
	yandexCertCache   = map[string]yandexCertCacheEntry{}
)

type cachedYandexTransport struct {
	caFile    string
	modTime   time.Time
	size      int64
	base      *http.Transport
	baseTLS   *tls.Config
	transport *http.Transport
}

func loadYandexCertPool(caFile string) (*x509.CertPool, time.Time, int64, error) {
	info, err := os.Stat(caFile)
	if err != nil || info.IsDir() {
		return nil, time.Time{}, 0, fmt.Errorf("Yandex CA file unavailable")
	}
	modTime, size := info.ModTime(), info.Size()
	yandexCertCacheMu.Lock()
	if entry, ok := yandexCertCache[caFile]; ok && entry.modTime.Equal(modTime) && entry.size == size {
		yandexCertCacheMu.Unlock()
		return entry.roots, modTime, size, nil
	}
	yandexCertCacheMu.Unlock()

	pem, err := os.ReadFile(caFile)
	if err != nil {
		return nil, time.Time{}, 0, fmt.Errorf("Yandex CA file unavailable")
	}
	roots, err := x509.SystemCertPool()
	if err != nil {
		return nil, time.Time{}, 0, fmt.Errorf("system certificate pool unavailable")
	}
	if !roots.AppendCertsFromPEM(pem) {
		return nil, time.Time{}, 0, fmt.Errorf("Yandex CA file contains no PEM certificates")
	}
	yandexCertCacheMu.Lock()
	yandexCertCache[caFile] = yandexCertCacheEntry{modTime: modTime, size: size, roots: roots}
	yandexCertCacheMu.Unlock()
	return roots, modTime, size, nil
}

func isYandexHost(host string) bool {
	return host == "ai.api.cloud.yandex.net" || host == "llm.api.cloud.yandex.net"
}

func newProviderRequest(ctx context.Context, method, endpoint string, body io.Reader) (*http.Request, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return nil, errors.New("AI endpoint must use HTTPS without URL credentials")
	}
	return http.NewRequestWithContext(ctx, method, endpoint, body)
}

// Optional enterprise TLS inspection CA is scoped to Yandex requests only.
// Hostname verification and standard system roots remain enabled.
func (a *Analyzer) doProviderRequestUnobserved(req *http.Request) (*http.Response, error) {
	caFile := strings.TrimSpace(os.Getenv("YANDEX_CA_FILE"))
	if caFile == "" || req.URL.Scheme != "https" || !isYandexHost(req.URL.Hostname()) {
		return a.client.Do(req)
	}
	roots, modTime, size, err := loadYandexCertPool(caFile)
	if err != nil {
		return nil, err
	}
	original := a.client.Transport
	if original == nil {
		original = http.DefaultTransport
	}
	base, ok := original.(*http.Transport)
	if !ok {
		return nil, fmt.Errorf("Yandex CA requires standard HTTP transport")
	}
	a.caMu.Lock()
	cached := a.caTransport
	var transport *http.Transport
	if cached != nil && cached.caFile == caFile && cached.modTime.Equal(modTime) && cached.size == size && cached.base == base && cached.baseTLS == base.TLSClientConfig {
		transport = cached.transport
	} else {
		transport = base.Clone()
		if transport.TLSClientConfig == nil {
			transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
		} else {
			transport.TLSClientConfig = transport.TLSClientConfig.Clone()
		}
		transport.TLSClientConfig.RootCAs = roots
		transport.TLSClientConfig.InsecureSkipVerify = false
		if cached != nil && cached.transport != nil {
			cached.transport.CloseIdleConnections()
		}
		a.caTransport = &cachedYandexTransport{caFile: caFile, modTime: modTime, size: size, base: base, baseTLS: base.TLSClientConfig, transport: transport}
	}
	a.caMu.Unlock()
	client := *a.client
	client.Transport = transport
	return client.Do(req)
}
