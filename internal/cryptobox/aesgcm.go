// Package cryptobox provides unified AES-256-GCM encryption and RFC 6238 TOTP helpers
// using only the Go standard library.
package cryptobox

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"os"
	"strings"
)

const ErrInvalidSecretKeyMsg = "Настройте FLOWOPS_MASTER_SECRET_KEY (или FLOWOPS_1C_SECRET_KEY): 32 случайных байта в Base64"

var (
	ErrInvalidKey        = errors.New(ErrInvalidSecretKeyMsg)
	ErrInvalidCiphertext = errors.New("не удалось прочитать зашифрованный секрет")
	ErrDecryptFailed     = errors.New("не удалось расшифровать секрет")
)

// MasterKeyFromEnv returns FLOWOPS_MASTER_SECRET_KEY if set, falling back to
// FLOWOPS_1C_SECRET_KEY for backward compatibility.
func MasterKeyFromEnv() string {
	if key := strings.TrimSpace(os.Getenv("FLOWOPS_MASTER_SECRET_KEY")); key != "" {
		return key
	}
	return strings.TrimSpace(os.Getenv("FLOWOPS_1C_SECRET_KEY"))
}

func newGCM(base64Key string) (cipher.AEAD, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(base64Key))
	if err != nil || len(raw) != 32 {
		return nil, ErrInvalidKey
	}
	block, err := aes.NewCipher(raw)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// Seal encrypts plaintext with AES-256-GCM using a 32-byte Base64 key and AAD.
// The random 12-byte nonce is prepended to the ciphertext and Base64-encoded.
func Seal(base64Key, aad, plaintext string) (string, error) {
	aead, err := newGCM(base64Key)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := aead.Seal(nonce, nonce, []byte(plaintext), []byte(aad))
	return base64.StdEncoding.EncodeToString(sealed), nil
}

// Open decrypts a Base64-encoded AES-256-GCM ciphertext bound to aad.
func Open(base64Key, aad, sealed string) (string, error) {
	aead, err := newGCM(base64Key)
	if err != nil {
		return "", err
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(sealed))
	if err != nil || len(raw) < aead.NonceSize() {
		return "", ErrInvalidCiphertext
	}
	plain, err := aead.Open(nil, raw[:aead.NonceSize()], raw[aead.NonceSize():], []byte(aad))
	if err != nil {
		return "", ErrDecryptFailed
	}
	return string(plain), nil
}

// SealMaster encrypts plaintext using MasterKeyFromEnv().
func SealMaster(aad, plaintext string) (string, error) {
	return Seal(MasterKeyFromEnv(), aad, plaintext)
}

// OpenMaster decrypts ciphertext using MasterKeyFromEnv().
func OpenMaster(aad, sealed string) (string, error) {
	return Open(MasterKeyFromEnv(), aad, sealed)
}
