package security

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestMaskPIIAdjacentEntitiesAndCaseInsensitivePassport(t *testing.T) {
	cases := []struct {
		name     string
		input    string
		leaked   []string
		expected []string
	}{
		{
			name:     "adjacent phones",
			input:    "тел 89991112233 89994445566",
			leaked:   []string{"89991112233", "89994445566"},
			expected: []string{"[PHONE_1]", "[PHONE_2]"},
		},
		{
			name:     "adjacent cards",
			input:    "карты 4276123456789012 5469123456789013",
			leaked:   []string{"4276123456789012", "5469123456789013"},
			expected: []string{"[CARD_1]", "[CARD_2]"},
		},
		{
			name:     "adjacent accounts",
			input:    "счета 40817810099910004312 40817810099910004313",
			leaked:   []string{"40817810099910004312", "40817810099910004313"},
			expected: []string{"[ACCOUNT_1]", "[ACCOUNT_2]"},
		},
		{
			name:     "case insensitive labeled passport",
			input:    "Паспорт 4512345678 и паспорт 4512 987654",
			leaked:   []string{"4512345678", "4512 987654"},
			expected: []string{"[PASSPORT_1]", "[PASSPORT_2]"},
		},
		{
			name:     "adjacent snils",
			input:    "СНИЛС 123-456-789 01 234-567-890 12",
			leaked:   []string{"123-456-789 01", "234-567-890 12"},
			expected: []string{"[SNILS_1]", "[SNILS_2]"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := MaskPII(tc.input)
			for _, bad := range tc.leaked {
				if strings.Contains(res.MaskedText, bad) {
					t.Fatalf("PII leaked (%s): %q", bad, res.MaskedText)
				}
			}
			for _, want := range tc.expected {
				if !strings.Contains(res.MaskedText, want) {
					t.Fatalf("expected token %s in %q", want, res.MaskedText)
				}
			}
			if len(res.TokenTypes) == 0 {
				t.Fatalf("expected canonical TokenTypes to be populated")
			}
		})
	}
}

func TestChannelSecretsSealAndOpen(t *testing.T) {
	t.Setenv("FLOWOPS_SECRET_KEY", "test-secret-key-for-channel-encryption-32bytes!")
	input := map[string]string{
		"telegram_token": "123456:ABC-DEF1234ghIkl-zyx57W2v1u123ew11",
		"max_token":      "max-secret-token-value",
		"mail_user":      "support@example.org",
		"mail_password":  "super-secret-mail-pass",
		"mail_imap_host": "imap.example.org:993",
	}
	sealed, err := SealChannelConfig("tenant-a", input)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"telegram_token", "max_token", "mail_password"} {
		if !strings.HasPrefix(sealed[k], "enc:v1:") {
			t.Fatalf("expected %s to be encrypted, got %q", k, sealed[k])
		}
		if strings.Contains(sealed[k], input[k]) {
			t.Fatalf("plaintext secret leaked in ciphertext for %s", k)
		}
	}
	if sealed["mail_user"] != input["mail_user"] || sealed["mail_imap_host"] != input["mail_imap_host"] {
		t.Fatalf("non-secret field altered: %+v", sealed)
	}
	opened := OpenChannelConfig("tenant-a", sealed)
	for k, want := range input {
		if opened[k] != want {
			t.Fatalf("decrypted mismatch for %s: got %q want %q", k, opened[k], want)
		}
	}
	// Wrong tenant AAD must not decrypt another tenant's secret.
	wrongTenant := OpenChannelConfig("tenant-b", sealed)
	if wrongTenant["telegram_token"] == input["telegram_token"] {
		t.Fatal("cross-tenant AAD check failed")
	}
	// Legacy plaintext config remains readable.
	legacy := OpenChannelConfig("tenant-a", map[string]string{"telegram_token": "legacy-plain-token"})
	if legacy["telegram_token"] != "legacy-plain-token" {
		t.Fatalf("legacy plaintext fallback broken: %q", legacy["telegram_token"])
	}
}

func TestRequestClientIPTrustedProxies(t *testing.T) {
	t.Setenv("FLOWOPS_TRUSTED_PROXIES", "10.0.0.0/8,127.0.0.1")
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "10.1.2.3:54321"
	req.Header.Set("X-Forwarded-For", "198.51.100.77, 10.0.0.5")
	if got := RequestClientIP(req); got != "198.51.100.77" {
		t.Fatalf("expected forwarded client IP, got %q", got)
	}
	// Untrusted peer cannot spoof X-Forwarded-For.
	untrusted := httptest.NewRequest("GET", "/", nil)
	untrusted.RemoteAddr = "203.0.113.10:1234"
	untrusted.Header.Set("X-Forwarded-For", "198.51.100.77")
	if got := RequestClientIP(untrusted); got != "203.0.113.10" {
		t.Fatalf("untrusted proxy spoofed IP: %q", got)
	}
}

func TestRateLimitersEvictOldestInsteadOfGlobalLockout(t *testing.T) {
	h := &PasswordHandler{windows: map[string]workspaceRateWindow{}}
	now := time.Now()
	for i := 0; i < 10005; i++ {
		h.windows[fmt.Sprintf("ip-%d", i)] = workspaceRateWindow{started: now.Add(-time.Duration(10005-i) * time.Millisecond), count: 1}
	}
	req := httptest.NewRequest("POST", "/api/v1/auth/login", nil)
	req.RemoteAddr = "198.51.100.42:1234"
	if !h.permit(httptest.NewRecorder(), req, "fresh@example.org") {
		t.Fatal("PasswordHandler suffered global 429 lockout at >10000 windows")
	}

	limiter := &ingestLimiter{windows: map[string]rateWindow{}}
	for i := 0; i < 10005; i++ {
		limiter.windows[fmt.Sprintf("ingest-%d", i)] = rateWindow{started: now.Add(-time.Duration(10005-i) * time.Millisecond), count: 1}
	}
	if !limiter.allow("fresh-ingest-client") {
		t.Fatal("ingestLimiter suffered global 429 lockout at >10000 windows")
	}
	if len(limiter.windows) > 10005 {
		t.Fatalf("ingestLimiter windows grew unbounded: %d", len(limiter.windows))
	}
}
