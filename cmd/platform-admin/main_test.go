package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"strings"
	"testing"

	"flowops-ai/internal/platformadmin"
)

var testMasterKey = base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))

func TestPlatformAdminCLILifecycle(t *testing.T) {
	t.Setenv("FLOWOPS_MASTER_SECRET_KEY", testMasterKey)
	store := platformadmin.NewMemoryStore()

	// 1. Create admin reading password from stdin.
	var stdout, stderr bytes.Buffer
	err := run(
		context.Background(),
		[]string{"create", "--email", "root@platform.example", "--password-stdin"},
		strings.NewReader("StrongPlatformPass!2026\n"),
		&stdout,
		&stderr,
		store,
	)
	if err != nil {
		t.Fatalf("create failed: %v (stderr=%s)", err, stderr.String())
	}
	out := stdout.String()
	if !strings.Contains(out, "TOTP Secret:") || !strings.Contains(out, "otpauth://totp/") {
		t.Fatalf("expected TOTP secret and URI in stdout, got:\n%s", out)
	}

	// Duplicate email must fail.
	stdout.Reset()
	stderr.Reset()
	err = run(
		context.Background(),
		[]string{"create", "--email", "root@platform.example", "--password", "AnotherStrongPass!2026"},
		strings.NewReader(""),
		&stdout,
		&stderr,
		store,
	)
	if err == nil {
		t.Fatal("expected duplicate email error")
	}

	// 2. Reset TOTP must rotate ciphertext and bump auth_version.
	before, err := store.GetAdminByEmail(context.Background(), "root@platform.example")
	if err != nil {
		t.Fatalf("GetAdminByEmail: %v", err)
	}
	stdout.Reset()
	stderr.Reset()
	if err := run(
		context.Background(),
		[]string{"reset-totp", "--email", "root@platform.example"},
		strings.NewReader(""),
		&stdout,
		&stderr,
		store,
	); err != nil {
		t.Fatalf("reset-totp failed: %v", err)
	}
	afterReset, err := store.GetAdminByEmail(context.Background(), "root@platform.example")
	if err != nil {
		t.Fatalf("GetAdminByEmail after reset: %v", err)
	}
	if afterReset.AuthVersion != before.AuthVersion+1 {
		t.Fatalf("expected auth_version %d, got %d", before.AuthVersion+1, afterReset.AuthVersion)
	}
	if afterReset.TOTPSecretCiphertext == before.TOTPSecretCiphertext {
		t.Fatal("expected TOTP ciphertext to change on reset-totp")
	}

	// 3. Disable admin must mark is_active=false and bump auth_version again.
	stdout.Reset()
	stderr.Reset()
	if err := run(
		context.Background(),
		[]string{"disable", "--email", "root@platform.example"},
		strings.NewReader(""),
		&stdout,
		&stderr,
		store,
	); err != nil {
		t.Fatalf("disable failed: %v", err)
	}
	afterDisable, err := store.GetAdminByEmail(context.Background(), "root@platform.example")
	if err != nil {
		t.Fatalf("GetAdminByEmail after disable: %v", err)
	}
	if afterDisable.IsActive {
		t.Fatal("expected admin is_active=false")
	}
	if afterDisable.AuthVersion != afterReset.AuthVersion+1 {
		t.Fatalf("expected auth_version %d, got %d", afterReset.AuthVersion+1, afterDisable.AuthVersion)
	}

	// 4. Audit trail must record all three CLI actions.
	entries, err := store.ListAudit(context.Background(), 10)
	if err != nil {
		t.Fatalf("ListAudit: %v", err)
	}
	if len(entries) != 3 {
		t.Fatalf("expected 3 audit entries, got %d", len(entries))
	}
}

func TestPlatformAdminCLIRejectsWeakPasswordAndUnknownCommand(t *testing.T) {
	t.Setenv("FLOWOPS_MASTER_SECRET_KEY", testMasterKey)
	store := platformadmin.NewMemoryStore()

	var stdout, stderr bytes.Buffer
	if err := run(context.Background(), []string{"create", "--email", "a@b.ru", "--password", "short"}, strings.NewReader(""), &stdout, &stderr, store); err == nil {
		t.Fatal("expected weak password rejection")
	}
	if err := run(context.Background(), []string{"unknown"}, strings.NewReader(""), &stdout, &stderr, store); err == nil {
		t.Fatal("expected unknown subcommand error")
	}
}
