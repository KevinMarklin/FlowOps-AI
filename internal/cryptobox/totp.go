package cryptobox

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

const (
	totpDigits = 6
	totpPeriod = 30
)

var (
	ErrInvalidTOTPSecret = errors.New("некорректный секрет TOTP")
	ErrInvalidTOTPTime   = errors.New("некорректное время для расчёта TOTP")
)

var base32NoPad = base32.StdEncoding.WithPadding(base32.NoPadding)

// GenerateTOTPSecret generates a 160-bit (20-byte) random Base32 TOTP secret (RFC 4226 / RFC 6238).
func GenerateTOTPSecret() (string, error) {
	buf := make([]byte, 20)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base32NoPad.EncodeToString(buf), nil
}

// OTPAuthURI constructs a standard otpauth://totp/ URI for authenticator apps.
func OTPAuthURI(issuer, email, secret string) string {
	issuer = strings.TrimSpace(issuer)
	if issuer == "" {
		issuer = "FlowOps AI"
	}
	email = strings.TrimSpace(email)
	label := url.PathEscape(issuer) + ":" + url.PathEscape(email)
	params := url.Values{}
	params.Set("secret", normalizeTOTPSecret(secret))
	params.Set("issuer", issuer)
	params.Set("algorithm", "SHA1")
	params.Set("digits", fmt.Sprintf("%d", totpDigits))
	params.Set("period", fmt.Sprintf("%d", totpPeriod))
	return "otpauth://totp/" + label + "?" + params.Encode()
}

func normalizeTOTPSecret(secret string) string {
	s := strings.ToUpper(strings.TrimSpace(secret))
	s = strings.ReplaceAll(s, " ", "")
	s = strings.ReplaceAll(s, "-", "")
	s = strings.TrimRight(s, "=")
	return s
}

func decodeTOTPSecret(secret string) ([]byte, error) {
	norm := normalizeTOTPSecret(secret)
	if norm == "" {
		return nil, ErrInvalidTOTPSecret
	}
	key, err := base32NoPad.DecodeString(norm)
	if err != nil || len(key) < 10 {
		return nil, ErrInvalidTOTPSecret
	}
	return key, nil
}

func hotpCode(key []byte, counter uint64) string {
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], counter)
	mac := hmac.New(sha1.New, key)
	_, _ = mac.Write(msg[:])
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 0x0f
	binCode := (uint32(sum[offset]&0x7f) << 24) |
		(uint32(sum[offset+1]) << 16) |
		(uint32(sum[offset+2]) << 8) |
		uint32(sum[offset+3])
	return fmt.Sprintf("%06d", binCode%1000000)
}

// TOTPCodeAt computes the 6-digit RFC 6238 SHA-1 TOTP code for the given timestamp.
func TOTPCodeAt(secret string, at time.Time) (string, error) {
	unix := at.UTC().Unix()
	if unix < 0 {
		return "", ErrInvalidTOTPTime
	}
	key, err := decodeTOTPSecret(secret)
	if err != nil {
		return "", err
	}
	return hotpCode(key, uint64(unix/totpPeriod)), nil
}

// VerifyTOTP validates a 6-digit RFC 6238 TOTP code within a ±1 step (±30s) clock-skew window.
func VerifyTOTP(secret, code string, at time.Time) bool {
	code = strings.TrimSpace(code)
	if len(code) != totpDigits {
		return false
	}
	for i := 0; i < len(code); i++ {
		if code[i] < '0' || code[i] > '9' {
			return false
		}
	}
	unix := at.UTC().Unix()
	if unix < 0 {
		return false
	}
	key, err := decodeTOTPSecret(secret)
	if err != nil {
		return false
	}
	step := unix / totpPeriod
	matched := 0
	for _, offset := range []int64{-1, 0, 1} {
		candidateStep := step + offset
		if candidateStep < 0 {
			continue
		}
		expected := hotpCode(key, uint64(candidateStep))
		if subtle.ConstantTimeCompare([]byte(expected), []byte(code)) == 1 {
			matched = 1
		}
	}
	return matched == 1
}
