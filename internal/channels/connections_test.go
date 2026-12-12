package channels

import (
	"context"
	"encoding/base64"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func testMasterKeyBase64() string {
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	return base64.StdEncoding.EncodeToString(key)
}

func TestSealAndOpenChannelSecretsWithTenantAAD(t *testing.T) {
	key := testMasterKeyBase64()
	secret := ChannelSecrets{
		BotToken:      "123456:SECRET_TELEGRAM_TOKEN_XYZ9",
		WebhookSecret: "whs_super_secret_token",
		SMTPUsername:  "help@fa.ru",
		SMTPPassword:  "smtp-app-password",
	}

	cipher, err := SealChannelSecrets(key, "uni-a", ChannelTypeTelegram, secret)
	if err != nil {
		t.Fatalf("SealChannelSecrets failed: %v", err)
	}
	if strings.Contains(cipher, "SECRET_TELEGRAM_TOKEN") || strings.Contains(cipher, "smtp-app-password") {
		t.Fatalf("ciphertext must never contain plaintext secret: %s", cipher)
	}

	opened, err := OpenChannelSecrets(key, "uni-a", ChannelTypeTelegram, cipher)
	if err != nil {
		t.Fatalf("OpenChannelSecrets failed: %v", err)
	}
	if opened != secret {
		t.Fatalf("roundtrip mismatch: got %+v want %+v", opened, secret)
	}

	// Cross-tenant or cross-channel decryption must fail due to AAD mismatch.
	if _, err := OpenChannelSecrets(key, "uni-b", ChannelTypeTelegram, cipher); err == nil {
		t.Fatal("expected AAD mismatch when decrypting under another tenant_id")
	}
	if _, err := OpenChannelSecrets(key, "uni-a", ChannelTypeMax, cipher); err == nil {
		t.Fatal("expected AAD mismatch when decrypting under another channel_type")
	}

	// Secret redaction in ChannelConnectionView.
	conn := ChannelConnection{
		ID:           "ch-uni-a-tg",
		TenantID:     "uni-a",
		ChannelType:  ChannelTypeTelegram,
		Enabled:      true,
		DeliveryMode: DeliveryModeWebhook,
		Status:       ChannelStatusConnected,
	}
	view := conn.ToView(opened)
	if !view.HasBotToken || !view.HasWebhookSecret || !view.HasSMTPPassword || view.HasIMAPPassword {
		t.Fatalf("unexpected secret flags in view: %+v", view)
	}
	if view.BotTokenHint != "…XYZ9" {
		t.Fatalf("expected last-4 hint …XYZ9, got %q", view.BotTokenHint)
	}
}

func TestValidateMailEndpointBlocksLoopbackAndMetadata(t *testing.T) {
	restore := SetAllowLoopbackMailForTest(false)
	defer restore()

	ctx := context.Background()
	for _, forbidden := range []string{"127.0.0.1", "169.254.169.254", "10.0.0.1"} {
		if _, err := ValidateMailEndpoint(ctx, forbidden, 465); err == nil {
			t.Fatalf("expected forbidden mail host %s to be rejected", forbidden)
		}
	}
}

func TestChannelManagerHotReloadModeSwitchAndGracefulShutdownRaceFree(t *testing.T) {
	var started atomic.Int64
	var stopped atomic.Int64

	mgr := NewManager(context.Background(), nil, nil).WithWorkerStarter(func(ctx context.Context, tenant, channel string, cfg Config) {
		started.Add(1)
		<-ctx.Done()
		stopped.Add(1)
	})

	// Concurrent hot reloads across multiple tenants + mode switches (polling <-> webhook).
	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			tenant := "uni-a"
			if idx%2 == 1 {
				tenant = "uni-b"
			}
			for step := 0; step < 5; step++ {
				// Start polling worker.
				mgr.ConfigureChannel(tenant, ChannelTypeTelegram, Config{
					TelegramToken: "tok-" + tenant,
					TelegramMode:  DeliveryModePolling,
				})
				// Switch to webhook mode -> stops polling worker immediately.
				mgr.ConfigureChannel(tenant, ChannelTypeTelegram, Config{
					TelegramToken: "tok-" + tenant,
					TelegramMode:  DeliveryModeWebhook,
				})
				// Switch back to polling.
				mgr.ConfigureChannel(tenant, ChannelTypeTelegram, Config{
					TelegramToken: "tok-" + tenant,
					TelegramMode:  DeliveryModePolling,
				})
			}
		}(g)
	}
	wg.Wait()

	if mgr.ActiveWorkerCount() != 2 {
		t.Fatalf("expected 2 active polling workers (uni-a, uni-b), got %d", mgr.ActiveWorkerCount())
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := mgr.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("Shutdown failed: %v", err)
	}
	if mgr.ActiveWorkerCount() != 0 {
		t.Fatalf("expected 0 active workers after Shutdown, got %d", mgr.ActiveWorkerCount())
	}
	if started.Load() == 0 || started.Load() != stopped.Load() {
		t.Fatalf("goroutine leak detected: started=%d stopped=%d", started.Load(), stopped.Load())
	}
}
