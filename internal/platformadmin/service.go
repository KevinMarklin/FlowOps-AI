package platformadmin

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/mail"
	"strings"
	"time"
	"unicode/utf8"

	"flowops-ai/internal/cryptobox"
	"flowops-ai/internal/settings"
	"golang.org/x/crypto/bcrypt"
)

const (
	DefaultTOTPIssuer = "FlowOps Platform Admin"
	passwordCost      = 12
)

// NormalizeEmail lowercases and validates an email address.
func NormalizeEmail(raw string) (string, bool) {
	value := strings.ToLower(strings.TrimSpace(raw))
	addr, err := mail.ParseAddress(value)
	return value, err == nil && addr.Address == value && len(value) <= 254
}

// ValidPassword enforces the same length and UTF-8 constraints as workspace auth.
func ValidPassword(value string) bool {
	return utf8.ValidString(value) && utf8.RuneCountInString(value) >= 12 && len(value) <= 72 && strings.TrimSpace(value) != ""
}

// ValidWorkspaceStatus checks allowed workspaces.status values.
func ValidWorkspaceStatus(s string) bool {
	switch s {
	case "active", "pilot", "suspended":
		return true
	default:
		return false
	}
}

// ValidPilotStage checks allowed workspaces.pilot_stage and
// workspace_provisioning_keys.pilot_stage values.
func ValidPilotStage(s string) bool {
	switch s {
	case "audit", "shadow", "active", "paused":
		return true
	default:
		return false
	}
}

// ValidOrganizationType checks whether organizationType is a known template.
func ValidOrganizationType(organizationType string) bool {
	_, ok := settings.Organization(strings.TrimSpace(organizationType))
	return ok
}

func totpAAD(adminID string) string {
	return "platform_admin_totp:" + adminID
}

// CreateAdminWithTOTP creates a new platform_admins account with bcrypt password
// hash and encrypted RFC 6238 TOTP secret. Intended exclusively for server-side
// CLI invocation (cmd/platform-admin) and tests.
func CreateAdminWithTOTP(ctx context.Context, store Store, email, password, issuer string) (Admin, string, string, error) {
	normEmail, ok := NormalizeEmail(email)
	if !ok {
		return Admin{}, "", "", errors.New("invalid email address")
	}
	if !ValidPassword(password) {
		return Admin{}, "", "", errors.New("password must be 12-72 bytes and valid UTF-8")
	}
	if strings.TrimSpace(issuer) == "" {
		issuer = DefaultTOTPIssuer
	}
	idBytes := make([]byte, 12)
	if _, err := rand.Read(idBytes); err != nil {
		return Admin{}, "", "", fmt.Errorf("generate admin id: %w", err)
	}
	adminID := "pa_" + hex.EncodeToString(idBytes)

	hashBytes, err := bcrypt.GenerateFromPassword([]byte(password), passwordCost)
	if err != nil {
		return Admin{}, "", "", fmt.Errorf("hash password: %w", err)
	}
	secret, err := cryptobox.GenerateTOTPSecret()
	if err != nil {
		return Admin{}, "", "", fmt.Errorf("generate TOTP secret: %w", err)
	}
	ciphertext, err := cryptobox.SealMaster(totpAAD(adminID), secret)
	if err != nil {
		return Admin{}, "", "", fmt.Errorf("encrypt TOTP secret: %w", err)
	}

	now := time.Now().UTC()
	rec := AdminRecord{
		Admin: Admin{
			ID:          adminID,
			Email:       normEmail,
			TOTPEnabled: true,
			IsActive:    true,
			AuthVersion: 1,
			CreatedAt:   now,
		},
		PasswordHash:         string(hashBytes),
		TOTPSecretCiphertext: ciphertext,
	}
	if err := store.CreateAdmin(ctx, rec); err != nil {
		return Admin{}, "", "", err
	}
	_ = store.RecordAudit(ctx, AuditEntry{
		EventType:  "ADMIN_CREATED",
		AdminID:    rec.ID,
		AdminEmail: rec.Email,
		TargetType: "platform_admin",
		TargetID:   rec.ID,
		Details:    map[string]any{"source": "cli"},
	})
	uri := cryptobox.OTPAuthURI(issuer, normEmail, secret)
	return rec.Admin, secret, uri, nil
}

// DisableAdminAccount deactivates a platform admin, increments auth_version,
// and purges all active sessions.
func DisableAdminAccount(ctx context.Context, store Store, email string) (Admin, error) {
	normEmail, ok := NormalizeEmail(email)
	if !ok {
		return Admin{}, errors.New("invalid email address")
	}
	admin, err := store.DisableAdmin(ctx, normEmail)
	if err != nil {
		return Admin{}, err
	}
	_ = store.RecordAudit(ctx, AuditEntry{
		EventType:  "ADMIN_DISABLED",
		AdminID:    admin.ID,
		AdminEmail: admin.Email,
		TargetType: "platform_admin",
		TargetID:   admin.ID,
		Details:    map[string]any{"source": "cli"},
	})
	return admin, nil
}

// ResetAdminTOTPAccount rotates a platform admin's TOTP secret, bumps auth_version,
// and revokes all existing sessions.
func ResetAdminTOTPAccount(ctx context.Context, store Store, email, issuer string) (Admin, string, string, error) {
	normEmail, ok := NormalizeEmail(email)
	if !ok {
		return Admin{}, "", "", errors.New("invalid email address")
	}
	if strings.TrimSpace(issuer) == "" {
		issuer = DefaultTOTPIssuer
	}
	existing, err := store.GetAdminByEmail(ctx, normEmail)
	if err != nil {
		return Admin{}, "", "", err
	}
	secret, err := cryptobox.GenerateTOTPSecret()
	if err != nil {
		return Admin{}, "", "", fmt.Errorf("generate TOTP secret: %w", err)
	}
	ciphertext, err := cryptobox.SealMaster(totpAAD(existing.ID), secret)
	if err != nil {
		return Admin{}, "", "", fmt.Errorf("encrypt TOTP secret: %w", err)
	}
	updated, err := store.ResetAdminTOTP(ctx, normEmail, ciphertext)
	if err != nil {
		return Admin{}, "", "", err
	}
	_ = store.RecordAudit(ctx, AuditEntry{
		EventType:  "ADMIN_TOTP_RESET",
		AdminID:    updated.ID,
		AdminEmail: updated.Email,
		TargetType: "platform_admin",
		TargetID:   updated.ID,
		Details:    map[string]any{"source": "cli"},
	})
	uri := cryptobox.OTPAuthURI(issuer, normEmail, secret)
	return updated, secret, uri, nil
}
