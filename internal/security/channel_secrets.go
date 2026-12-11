package security

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
)

const channelSecretPrefix = "enc:v1:"

var channelSecretKeys = map[string]bool{
	"telegram_token": true,
	"max_token":      true,
	"mail_password":  true,
}

func channelCipher() (cipher.AEAD, error) {
	rawKey := strings.TrimSpace(os.Getenv("FLOWOPS_MASTER_SECRET_KEY"))
	if rawKey == "" {
		rawKey = strings.TrimSpace(os.Getenv("FLOWOPS_SECRET_KEY"))
	}
	if rawKey == "" {
		rawKey = strings.TrimSpace(os.Getenv("FLOWOPS_1C_SECRET_KEY"))
	}
	var keyBytes []byte
	if rawKey != "" {
		if decoded, err := base64.StdEncoding.DecodeString(rawKey); err == nil && len(decoded) == 32 {
			keyBytes = decoded
		} else {
			sum := sha256.Sum256([]byte("flowops-channel-secret-v1:" + rawKey))
			keyBytes = sum[:]
		}
	} else {
		fallback := strings.TrimSpace(os.Getenv("FLOWOPS_OPERATOR_TOKEN"))
		if fallback == "" {
			fallback = "flowops-local-default-channel-key"
		}
		sum := sha256.Sum256([]byte("flowops-channel-secret-v1:" + fallback))
		keyBytes = sum[:]
	}
	block, err := aes.NewCipher(keyBytes)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func sealChannelSecret(tenant, field, plaintext string) (string, error) {
	if plaintext == "" || strings.HasPrefix(plaintext, channelSecretPrefix) {
		return plaintext, nil
	}
	aead, err := channelCipher()
	if err != nil {
		return "", err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	aad := []byte("channel:" + tenant + ":" + field)
	sealed := aead.Seal(nonce, nonce, []byte(plaintext), aad)
	return channelSecretPrefix + base64.StdEncoding.EncodeToString(sealed), nil
}

func openChannelSecret(tenant, field, value string) (string, error) {
	if value == "" || !strings.HasPrefix(value, channelSecretPrefix) {
		// Graceful read fallback for legacy plaintext rows.
		return value, nil
	}
	aead, err := channelCipher()
	if err != nil {
		return "", err
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(value, channelSecretPrefix))
	if err != nil || len(raw) < aead.NonceSize() {
		return "", errors.New("corrupted channel secret")
	}
	aad := []byte("channel:" + tenant + ":" + field)
	plain, err := aead.Open(nil, raw[:aead.NonceSize()], raw[aead.NonceSize():], aad)
	if err != nil {
		return "", errors.New("failed to decrypt channel secret")
	}
	return string(plain), nil
}

// SealChannelConfig returns a copy of values with secret channel credentials
// encrypted with AES-256-GCM. Empty values stay empty to preserve disable markers.
func SealChannelConfig(tenant string, values map[string]string) (map[string]string, error) {
	out := make(map[string]string, len(values))
	for k, v := range values {
		if channelSecretKeys[k] && v != "" {
			sealed, err := sealChannelSecret(tenant, k, v)
			if err != nil {
				return nil, err
			}
			out[k] = sealed
		} else {
			out[k] = v
		}
	}
	return out, nil
}

// OpenChannelConfig decrypts AES-256-GCM secret channel credentials while
// gracefully passing through legacy plaintext rows.
func OpenChannelConfig(tenant string, values map[string]string) map[string]string {
	out := make(map[string]string, len(values))
	for k, v := range values {
		if channelSecretKeys[k] && strings.HasPrefix(v, channelSecretPrefix) {
			if plain, err := openChannelSecret(tenant, k, v); err == nil {
				out[k] = plain
				continue
			}
			out[k] = ""
			continue
		}
		out[k] = v
	}
	return out
}

func isTrustedProxy(addr netip.Addr, configured string) bool {
	if strings.TrimSpace(configured) == "" {
		return false
	}
	addr = addr.Unmap()
	for _, entry := range strings.Split(configured, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if prefix, err := netip.ParsePrefix(entry); err == nil {
			if prefix.Contains(addr) {
				return true
			}
			continue
		}
		if ip, err := netip.ParseAddr(entry); err == nil {
			if ip.Unmap() == addr {
				return true
			}
		}
	}
	return false
}

// RequestClientIP extracts the client IP from RemoteAddr, honoring
// X-Forwarded-For only when the immediate peer is listed in FLOWOPS_TRUSTED_PROXIES.
func RequestClientIP(r *http.Request) string {
	remoteHost := r.RemoteAddr
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		remoteHost = host
	}
	trusted := strings.TrimSpace(os.Getenv("FLOWOPS_TRUSTED_PROXIES"))
	if trusted == "" {
		return remoteHost
	}
	remoteAddr, err := netip.ParseAddr(remoteHost)
	if err != nil || !isTrustedProxy(remoteAddr, trusted) {
		return remoteHost
	}
	xff := r.Header.Get("X-Forwarded-For")
	if strings.TrimSpace(xff) == "" {
		return remoteHost
	}
	parts := strings.Split(xff, ",")
	for i := len(parts) - 1; i >= 0; i-- {
		candidate := strings.TrimSpace(parts[i])
		addr, parseErr := netip.ParseAddr(candidate)
		if parseErr != nil {
			return remoteHost
		}
		if !isTrustedProxy(addr, trusted) {
			return addr.Unmap().String()
		}
	}
	return remoteHost
}
