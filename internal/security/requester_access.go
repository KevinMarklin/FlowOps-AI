package security

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"net/mail"
	"strings"
	"sync"
	"time"
)

const (
	RequesterOTPTTL         = 10 * time.Minute
	RequesterOTPCooldown    = 60 * time.Second
	RequesterOTPMaxAttempts = 5
	PublicTicketTokenTTL    = 90 * 24 * time.Hour
	PublicQRVerifyTokenTTL  = 2 * time.Hour
)

var (
	ErrRequesterRateLimited         = errors.New("requester_rate_limited")
	ErrRequesterVerificationNeeded  = errors.New("requester_verification_required")
	ErrRequesterInviteOnly          = errors.New("requester_invite_only")
	ErrOTPDomainNotAllowed          = errors.New("otp_domain_not_allowed")
	ErrOTPCooldown                  = errors.New("otp_cooldown")
	ErrOTPExpired                   = errors.New("otp_expired")
	ErrOTPMaxAttempts               = errors.New("otp_max_attempts")
	ErrOTPInvalid                   = errors.New("otp_invalid")
	ErrOTPSenderNotConfigured       = errors.New("otp_sender_not_configured")
)

const (
	RequesterRateLimitReply = "Слишком много обращений за короткое время. Пожалуйста, подождите немного и попробуйте снова."
	WorkspaceSuspendedReply = "Приём обращений для этой организации временно приостановлен. Обратитесь к администратору организации."
)

// NormalizeEmail validates an email address and returns lowercase address + domain.
func NormalizeEmail(raw string) (email string, domain string, ok bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 254 || strings.ContainsAny(trimmed, "\r\n") {
		return "", "", false
	}
	parsed, err := mail.ParseAddress(trimmed)
	if err != nil || parsed.Address != trimmed {
		return "", "", false
	}
	email = strings.ToLower(parsed.Address)
	parts := strings.Split(email, "@")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" || !strings.Contains(parts[1], ".") {
		return "", "", false
	}
	return email, parts[1], true
}

// EmailMatchesAllowedDomains checks whether email belongs to one of the
// configured corporate domains (exact domain match, e.g. fa.ru or edu.fa.ru).
func EmailMatchesAllowedDomains(rawEmail string, allowedDomains []string) (string, bool) {
	email, domain, ok := NormalizeEmail(rawEmail)
	if !ok {
		return "", false
	}
	for _, allowed := range allowedDomains {
		d := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(allowed), "@"))
		if d == "" {
			continue
		}
		if domain == d {
			return email, true
		}
	}
	return email, false
}

// GenerateOTPCode returns a cryptographically random 6-digit numeric code.
func GenerateOTPCode() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(1000000))
	if err != nil {
		return "", fmt.Errorf("generate otp code: %w", err)
	}
	return fmt.Sprintf("%06d", n.Int64()), nil
}

// HashOTPCode computes a domain-separated SHA-256 hash of a 6-digit OTP code.
func HashOTPCode(tenantID, channel, externalUserID, email, code string) string {
	payload := strings.Join([]string{
		"flowops-otp-v1",
		strings.TrimSpace(tenantID),
		strings.ToLower(strings.TrimSpace(channel)),
		strings.TrimSpace(externalUserID),
		strings.ToLower(strings.TrimSpace(email)),
		strings.TrimSpace(code),
	}, "\x00")
	sum := sha256.Sum256([]byte(payload))
	return hex.EncodeToString(sum[:])
}

// VerifyOTPCodeHash performs constant-time comparison against a stored OTP hash.
func VerifyOTPCodeHash(storedHash, tenantID, channel, externalUserID, email, code string) bool {
	expected := HashOTPCode(tenantID, channel, externalUserID, email, code)
	return subtle.ConstantTimeCompare([]byte(storedHash), []byte(expected)) == 1
}

// HashOpaqueToken computes SHA-256 hex digest of an opaque bearer/tracking token.
func HashOpaqueToken(token string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(token)))
	return hex.EncodeToString(sum[:])
}

// GenerateOpaqueToken generates a URL-safe hex token with 256 bits of entropy.
func GenerateOpaqueToken(prefix string) (string, string, error) {
	var buf [32]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", "", fmt.Errorf("generate token: %w", err)
	}
	raw := prefix + hex.EncodeToString(buf[:])
	return raw, HashOpaqueToken(raw), nil
}

// RequesterRateLimiter enforces per-(tenant_id, sender_identity) sliding-window
// limits for 5-minute and 24-hour intervals before any AI pipeline invocation.
type RequesterRateLimiter struct {
	mu         sync.Mutex
	buckets    map[string]*requesterBucket
	maxBuckets int
}

type requesterBucket struct {
	events   []time.Time
	lastSeen time.Time
}

func NewRequesterRateLimiter() *RequesterRateLimiter {
	return &RequesterRateLimiter{
		buckets:    make(map[string]*requesterBucket),
		maxBuckets: 20000,
	}
}

// Allow checks and records an event for (tenantID, senderIdentity) against
// max5m (per 5 minutes) and max24h (per 24 hours). Returns allowed, retryAfter, windowReason.
func (l *RequesterRateLimiter) Allow(tenantID, senderIdentity string, max5m, max24h int, now time.Time) (bool, time.Duration, string) {
	if l == nil {
		return true, 0, ""
	}
	if max5m <= 0 {
		max5m = 10
	}
	if max24h <= 0 {
		max24h = 40
	}
	if max24h < max5m {
		max24h = max5m
	}
	tenantID = strings.TrimSpace(tenantID)
	senderIdentity = strings.TrimSpace(senderIdentity)
	if tenantID == "" || senderIdentity == "" {
		return true, 0, ""
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	key := tenantID + "\x00" + senderIdentity
	cutoff24h := now.Add(-24 * time.Hour)
	cutoff5m := now.Add(-5 * time.Minute)

	l.mu.Lock()
	defer l.mu.Unlock()

	if len(l.buckets) >= l.maxBuckets {
		l.evictStaleLocked(cutoff24h)
	}

	b, ok := l.buckets[key]
	if !ok {
		b = &requesterBucket{}
		l.buckets[key] = b
	}

	// Prune events older than 24h in-place.
	kept := b.events[:0]
	count5m := 0
	var oldest5m time.Time
	for _, ts := range b.events {
		if ts.After(cutoff24h) {
			kept = append(kept, ts)
			if ts.After(cutoff5m) {
				if count5m == 0 {
					oldest5m = ts
				}
				count5m++
			}
		}
	}
	b.events = kept
	b.lastSeen = now

	if count5m >= max5m {
		retryAfter := oldest5m.Add(5 * time.Minute).Sub(now)
		if retryAfter < time.Second {
			retryAfter = time.Second
		}
		return false, retryAfter, "5m_window"
	}
	if len(b.events) >= max24h {
		retryAfter := b.events[0].Add(24 * time.Hour).Sub(now)
		if retryAfter < time.Second {
			retryAfter = time.Second
		}
		return false, retryAfter, "24h_window"
	}

	b.events = append(b.events, now)
	return true, 0, ""
}

func (l *RequesterRateLimiter) evictStaleLocked(cutoff time.Time) {
	for k, b := range l.buckets {
		if b.lastSeen.Before(cutoff) {
			delete(l.buckets, k)
		}
	}
	if len(l.buckets) < l.maxBuckets {
		return
	}
	// If still at capacity, remove oldest seen entries.
	toRemove := len(l.buckets) / 4
	if toRemove < 1 {
		toRemove = 1
	}
	for k := range l.buckets {
		delete(l.buckets, k)
		toRemove--
		if toRemove == 0 {
			break
		}
	}
}
