package security

import (
	"testing"
	"time"
)

func TestEmailMatchesAllowedDomains(t *testing.T) {
	domains := []string{"fa.ru", "@EDU.FA.RU"}

	if email, ok := EmailMatchesAllowedDomains("Student@FA.RU", domains); !ok || email != "student@fa.ru" {
		t.Fatalf("expected student@fa.ru to match, got ok=%v email=%q", ok, email)
	}
	if email, ok := EmailMatchesAllowedDomains("prof@edu.fa.ru", domains); !ok || email != "prof@edu.fa.ru" {
		t.Fatalf("expected prof@edu.fa.ru to match, got ok=%v email=%q", ok, email)
	}
	for _, bad := range []string{
		"outsider@gmail.com",
		"spoof@evil-fa.ru",
		"spoof@sub.fa.ru",
		"not-an-email",
		"Name <student@fa.ru>",
		"",
	} {
		if _, ok := EmailMatchesAllowedDomains(bad, domains); ok {
			t.Fatalf("expected %q to be rejected", bad)
		}
	}
}

func TestOTPCodeGenerationAndScopedHash(t *testing.T) {
	code, err := GenerateOTPCode()
	if err != nil {
		t.Fatalf("GenerateOTPCode failed: %v", err)
	}
	if len(code) != 6 {
		t.Fatalf("expected 6-digit code, got %q", code)
	}
	for _, ch := range code {
		if ch < '0' || ch > '9' {
			t.Fatalf("expected numeric OTP code, got %q", code)
		}
	}

	hash := HashOTPCode("tenant-a", "telegram", "tg:1001", "student@fa.ru", code)
	if hash == code || len(hash) != 64 {
		t.Fatalf("expected SHA-256 hex digest, got %q", hash)
	}
	if !VerifyOTPCodeHash(hash, "tenant-a", "telegram", "tg:1001", "STUDENT@FA.RU", code) {
		t.Fatal("expected valid OTP hash to verify")
	}
	// Cross-tenant, cross-sender, cross-email, and wrong-code checks must fail.
	if VerifyOTPCodeHash(hash, "tenant-b", "telegram", "tg:1001", "student@fa.ru", code) {
		t.Fatal("OTP hash verified across different tenant")
	}
	if VerifyOTPCodeHash(hash, "tenant-a", "telegram", "tg:2002", "student@fa.ru", code) {
		t.Fatal("OTP hash verified across different sender")
	}
	if VerifyOTPCodeHash(hash, "tenant-a", "telegram", "tg:1001", "other@fa.ru", code) {
		t.Fatal("OTP hash verified across different email")
	}
	if VerifyOTPCodeHash(hash, "tenant-a", "telegram", "tg:1001", "student@fa.ru", "000000") && code != "000000" {
		t.Fatal("wrong OTP code unexpectedly verified")
	}
}

func TestRequesterRateLimiterSlidingWindowsAndTenantIsolation(t *testing.T) {
	limiter := NewRequesterRateLimiter()
	base := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)

	// 5-minute window: 3 allowed, 4th blocked.
	for i := 0; i < 3; i++ {
		allowed, _, _ := limiter.Allow("tenant-a", "telegram:tg:777", 3, 5, base.Add(time.Duration(i)*10*time.Second))
		if !allowed {
			t.Fatalf("request %d within 5m limit unexpectedly blocked", i+1)
		}
	}
	allowed, retryAfter, reason := limiter.Allow("tenant-a", "telegram:tg:777", 3, 5, base.Add(30*time.Second))
	if allowed || reason != "5m_window" || retryAfter <= 0 {
		t.Fatalf("expected 5m_window block, got allowed=%v reason=%q retry=%v", allowed, reason, retryAfter)
	}

	// Same sender in a different tenant must NOT be affected.
	if ok, _, _ := limiter.Allow("tenant-b", "telegram:tg:777", 3, 5, base.Add(30*time.Second)); !ok {
		t.Fatal("different tenant unexpectedly blocked by tenant-a limiter")
	}

	// After 5m30s (past all three initial events at +0s/+10s/+20s), 2 more requests succeed (total 5 in 24h), 6th hits 24h_window.
	after5m := base.Add(5*time.Minute + 30*time.Second)
	for i := 0; i < 2; i++ {
		if ok, _, r := limiter.Allow("tenant-a", "telegram:tg:777", 3, 5, after5m.Add(time.Duration(i)*time.Second)); !ok {
			t.Fatalf("expected request after 5m expiry to pass, got reason=%q", r)
		}
	}
	allowed, _, reason = limiter.Allow("tenant-a", "telegram:tg:777", 3, 5, after5m.Add(10*time.Second))
	if allowed || reason != "24h_window" {
		t.Fatalf("expected 24h_window block, got allowed=%v reason=%q", allowed, reason)
	}

	// After 24h01s from base, window clears again.
	if ok, _, r := limiter.Allow("tenant-a", "telegram:tg:777", 3, 5, base.Add(24*time.Hour+time.Second)); !ok {
		t.Fatalf("expected request after 24h expiry to pass, got reason=%q", r)
	}
}
