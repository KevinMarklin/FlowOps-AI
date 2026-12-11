package cryptobox

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"
)

func TestAESGCMSealOpenAndEnvFallback(t *testing.T) {
	key1 := base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))
	key2 := base64.StdEncoding.EncodeToString([]byte("fedcba9876543210fedcba9876543210"))

	sealed, err := Seal(key1, "platform_admin_totp:adm1", "JBSWY3DPEHPK3PXP")
	if err != nil {
		t.Fatalf("Seal failed: %v", err)
	}
	if strings.Contains(sealed, "JBSWY3DPEHPK3PXP") {
		t.Fatal("plaintext leaked in ciphertext")
	}

	plain, err := Open(key1, "platform_admin_totp:adm1", sealed)
	if err != nil || plain != "JBSWY3DPEHPK3PXP" {
		t.Fatalf("Open failed: plain=%q err=%v", plain, err)
	}

	// Wrong AAD must fail GCM auth.
	if _, err := Open(key1, "platform_admin_totp:adm2", sealed); err == nil {
		t.Fatal("Open succeeded with mismatched AAD")
	}
	// Wrong key must fail.
	if _, err := Open(key2, "platform_admin_totp:adm1", sealed); err == nil {
		t.Fatal("Open succeeded with wrong key")
	}
	// Invalid key length must fail.
	if _, err := Seal("short-key", "aad", "secret"); err == nil {
		t.Fatal("Seal accepted invalid key")
	}

	// Env fallback: FLOWOPS_MASTER_SECRET_KEY takes precedence over FLOWOPS_1C_SECRET_KEY.
	t.Setenv("FLOWOPS_MASTER_SECRET_KEY", "")
	t.Setenv("FLOWOPS_1C_SECRET_KEY", key1)
	if got := MasterKeyFromEnv(); got != key1 {
		t.Fatalf("expected fallback to FLOWOPS_1C_SECRET_KEY, got %q", got)
	}
	sealedFallback, err := SealMaster("aad:1", "hello")
	if err != nil {
		t.Fatalf("SealMaster with 1C fallback failed: %v", err)
	}
	if out, err := OpenMaster("aad:1", sealedFallback); err != nil || out != "hello" {
		t.Fatalf("OpenMaster with 1C fallback failed: %q %v", out, err)
	}

	t.Setenv("FLOWOPS_MASTER_SECRET_KEY", key2)
	if got := MasterKeyFromEnv(); got != key2 {
		t.Fatalf("expected FLOWOPS_MASTER_SECRET_KEY precedence, got %q", got)
	}
	if _, err := OpenMaster("aad:1", sealedFallback); err == nil {
		t.Fatal("expected decryption with different master key to fail")
	}
}

func TestRFC6238TOTPVectorsAndSkew(t *testing.T) {
	// RFC 6238 Appendix B SHA-1 test secret: ASCII "12345678901234567890"
	const rfcSecret = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
	vectors := []struct {
		unix int64
		want string
	}{
		{59, "287082"},
		{1111111109, "081804"},
		{1234567890, "005924"},
		{2000000000, "279037"},
	}
	for _, tc := range vectors {
		ts := time.Unix(tc.unix, 0).UTC()
		got, err := TOTPCodeAt(rfcSecret, ts)
		if err != nil {
			t.Fatalf("TOTPCodeAt(%d) failed: %v", tc.unix, err)
		}
		if got != tc.want {
			t.Fatalf("TOTPCodeAt(%d) = %s, want %s", tc.unix, got, tc.want)
		}
		if !VerifyTOTP(rfcSecret, tc.want, ts) {
			t.Fatalf("VerifyTOTP failed for exact timestamp %d", tc.unix)
		}
		// ±30s skew must be accepted.
		if !VerifyTOTP(rfcSecret, tc.want, ts.Add(30*time.Second)) {
			t.Fatalf("VerifyTOTP rejected +30s skew for %d", tc.unix)
		}
		if !VerifyTOTP(rfcSecret, tc.want, ts.Add(-30*time.Second)) {
			t.Fatalf("VerifyTOTP rejected -30s skew for %d", tc.unix)
		}
		// ±90s skew must be rejected.
		if VerifyTOTP(rfcSecret, tc.want, ts.Add(90*time.Second)) {
			t.Fatalf("VerifyTOTP accepted +90s skew for %d", tc.unix)
		}
		if VerifyTOTP(rfcSecret, tc.want, ts.Add(-90*time.Second)) {
			t.Fatalf("VerifyTOTP accepted -90s skew for %d", tc.unix)
		}
	}

	// Generated secret and otpauth URI.
	secret, err := GenerateTOTPSecret()
	if err != nil || len(secret) != 32 {
		t.Fatalf("GenerateTOTPSecret failed: %q %v", secret, err)
	}
	uri := OTPAuthURI("FlowOps AI", "root@flowops.local", secret)
	if !strings.HasPrefix(uri, "otpauth://totp/") || !strings.Contains(uri, "secret="+secret) {
		t.Fatalf("unexpected otpauth URI: %q", uri)
	}
	now := time.Now().UTC()
	code, err := TOTPCodeAt(secret, now)
	if err != nil || !VerifyTOTP(secret, code, now) {
		t.Fatalf("generated secret TOTP roundtrip failed: %q %v", code, err)
	}
	if VerifyTOTP(secret, "abcdef", now) || VerifyTOTP(secret, "12345", now) || VerifyTOTP("", code, now) {
		t.Fatal("VerifyTOTP accepted malformed input")
	}
}
