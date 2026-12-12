package channels

import (
	"context"
	"errors"
	"strings"
	"testing"

	"flowops-ai/internal/models"
	"flowops-ai/internal/security"
	"flowops-ai/internal/settings"
)

type stubSeamlessBotService struct {
	status       BotAccessStatus
	assets       map[string]BotAssetSummary
	otpCode      string
	otpAttempts  int
	otpExpired   bool
	otpSentEmail string
	otpSentCount int
}

func (s *stubSeamlessBotService) BotTickets(context.Context, string, int) ([]models.Ticket, error) {
	return nil, nil
}
func (s *stubSeamlessBotService) BotTicket(context.Context, string, int) (models.Ticket, error) {
	return models.Ticket{}, nil
}
func (s *stubSeamlessBotService) BotFeedback(context.Context, string, int, bool) (models.Ticket, error) {
	return models.Ticket{}, nil
}
func (s *stubSeamlessBotService) BotAccessCheck(context.Context, string) (BotAccessStatus, error) {
	return s.status, nil
}
func (s *stubSeamlessBotService) BotAssetInfo(_ context.Context, assetID string) (BotAssetSummary, error) {
	a, ok := s.assets[assetID]
	if !ok {
		return BotAssetSummary{}, errors.New("not found")
	}
	return a, nil
}
func (s *stubSeamlessBotService) BotRequestOTP(_ context.Context, _ string, email string) error {
	if s.status.Suspended {
		return security.ErrWorkspaceSuspended
	}
	if _, ok := security.EmailMatchesAllowedDomains(email, s.status.AllowedDomains); !ok {
		return security.ErrOTPDomainNotAllowed
	}
	if s.otpSentCount > 0 && s.otpSentEmail == email {
		return security.ErrOTPCooldown
	}
	s.otpSentEmail = email
	s.otpSentCount++
	s.otpAttempts = 0
	return nil
}
func (s *stubSeamlessBotService) BotVerifyOTP(_ context.Context, _ string, email, code string) (string, error) {
	if s.status.Suspended {
		return "", security.ErrWorkspaceSuspended
	}
	if s.otpExpired {
		return "", security.ErrOTPExpired
	}
	if s.otpAttempts >= 5 {
		return "", security.ErrOTPMaxAttempts
	}
	if code != s.otpCode {
		s.otpAttempts++
		if s.otpAttempts >= 5 {
			return "", security.ErrOTPMaxAttempts
		}
		return "", security.ErrOTPInvalid
	}
	s.status.Verified = true
	s.status.VerifiedEmail = email
	return email, nil
}

func TestTelegramOpenChannelsDirectSubmissionAndAssetDeepLink(t *testing.T) {
	svc := &stubSeamlessBotService{
		status: BotAccessStatus{Mode: settings.RequesterAccessOpenChannels},
		assets: map[string]BotAssetSummary{
			"d103pc": {ID: "d103pc", Name: "Компьютер в аудитории Д103", Kind: "computer", UnitName: "Аудитория Д103"},
		},
	}
	drafts := newTelegramDrafts()
	var sentTexts []string
	var ingested []models.IngestRequest

	command := func(_ context.Context, method string, body any) error {
		if method == "sendMessage" {
			if m, ok := body.(map[string]any); ok {
				if txt, ok := m["text"].(string); ok {
					sentTexts = append(sentTexts, txt)
				}
			}
		}
		return nil
	}
	ingest := func(_ context.Context, req models.IngestRequest) (IngestResult, error) {
		ingested = append(ingested, req)
		return IngestResult{TicketID: len(ingested), Department: "IT", Priority: "medium", Status: "assigned_to_operator", ReplyText: "Заявка принята."}, nil
	}

	// 1) Student writes directly without clicking "Новое обращение".
	u1 := decodeTelegramUpdate(t, `{"message":{"message_id":10,"from":{"id":501},"chat":{"id":501,"type":"private"},"text":"Не работает Wi-Fi в корпусе на Ленинградском"}}`)
	if err := handleTelegramEmployee(context.Background(), u1, svc, nil, ingest, command, drafts); err != nil {
		t.Fatalf("direct open_channels message failed: %v", err)
	}
	if len(ingested) != 1 || ingested[0].AssetID != "" {
		t.Fatalf("expected 1 direct ticket without asset, got %+v", ingested)
	}

	// 2) Student scans QR deep link /start asset_d103pc -> bot shows asset prompt and skips redundant intake questions.
	u2 := decodeTelegramUpdate(t, `{"message":{"message_id":11,"from":{"id":501},"chat":{"id":501,"type":"private"},"text":"/start asset_d103pc"}}`)
	if err := handleTelegramEmployee(context.Background(), u2, svc, nil, ingest, command, drafts); err != nil {
		t.Fatalf("/start asset deep link failed: %v", err)
	}
	if len(sentTexts) == 0 || !strings.Contains(sentTexts[len(sentTexts)-1], "Компьютер в аудитории Д103") {
		t.Fatalf("expected asset prompt in bot reply, got %v", sentTexts)
	}

	u3 := decodeTelegramUpdate(t, `{"message":{"message_id":12,"from":{"id":501},"chat":{"id":501,"type":"private"},"text":"Не включается монитор"}}`)
	if err := handleTelegramEmployee(context.Background(), u3, svc, nil, ingest, command, drafts); err != nil {
		t.Fatalf("asset ticket submission failed: %v", err)
	}
	if len(ingested) != 2 || ingested[1].AssetID != "d103pc" {
		t.Fatalf("expected AssetID=d103pc attached automatically, got %+v", ingested)
	}
}

func TestTelegramEmailDomainOTPAndSuspendedAndRateLimit(t *testing.T) {
	svc := &stubSeamlessBotService{
		status: BotAccessStatus{
			Mode:           settings.RequesterAccessEmailDomainOTP,
			AllowedDomains: []string{"fa.ru", "edu.fa.ru"},
			Verified:       false,
		},
		assets: map[string]BotAssetSummary{
			"proj1": {ID: "proj1", Name: "Проектор в ауд. 201", Kind: "projector", UnitName: "Учебный корпус"},
		},
		otpCode: "654321",
	}
	drafts := newTelegramDrafts()
	var lastReply string
	var ingested []models.IngestRequest
	var ingestErr error

	command := func(_ context.Context, method string, body any) error {
		if method == "sendMessage" {
			if m, ok := body.(map[string]any); ok {
				if txt, ok := m["text"].(string); ok {
					lastReply = txt
				}
			}
		}
		return nil
	}
	ingest := func(_ context.Context, req models.IngestRequest) (IngestResult, error) {
		if ingestErr != nil {
			return IngestResult{}, ingestErr
		}
		ingested = append(ingested, req)
		return IngestResult{TicketID: len(ingested), Department: "IT", Priority: "medium", Status: "assigned_to_operator", ReplyText: "Принято"}, nil
	}
	send := func(msgID int, text string) {
		t.Helper()
		u := decodeTelegramUpdate(t, `{"message":{"message_id":`+string(rune('0'+msgID%10))+`,"from":{"id":701},"chat":{"id":701,"type":"private"},"text":"`+text+`"}}`)
		if err := handleTelegramEmployee(context.Background(), u, svc, nil, ingest, command, drafts); err != nil {
			t.Fatalf("send %q failed: %v", text, err)
		}
	}

	// Open via asset deep link while unverified -> asks for corporate email.
	send(1, "/start asset_proj1")
	if !strings.Contains(lastReply, "fa.ru") {
		t.Fatalf("expected email prompt with allowed domains, got %q", lastReply)
	}

	// Disallowed domain rejected.
	send(2, "student@gmail.com")
	if !strings.Contains(lastReply, "не относится к разрешённым доменам") {
		t.Fatalf("expected domain rejection, got %q", lastReply)
	}

	// Valid corporate email sends OTP.
	send(3, "ivan@fa.ru")
	if !strings.Contains(lastReply, "6-значный код") {
		t.Fatalf("expected OTP sent reply, got %q", lastReply)
	}

	// Resend within cooldown rejected.
	send(4, "ivan@fa.ru")
	if !strings.Contains(lastReply, "60 секунд") {
		t.Fatalf("expected cooldown reply, got %q", lastReply)
	}

	// Wrong 6-digit code rejected.
	send(5, "111111")
	if !strings.Contains(lastReply, "Неверный") {
		t.Fatalf("expected invalid code reply, got %q", lastReply)
	}

	// Valid 6-digit code verifies & resumes pending asset prompt.
	send(6, "654321")
	if !strings.Contains(lastReply, "подтверждена") || !strings.Contains(lastReply, "Проектор в ауд. 201") {
		t.Fatalf("expected verified + asset prompt, got %q", lastReply)
	}

	// Submit problem text -> creates ticket with AssetID=proj1.
	send(7, "Не показывает изображение с HDMI")
	if len(ingested) != 1 || ingested[0].AssetID != "proj1" {
		t.Fatalf("expected ticket with asset proj1, got %+v", ingested)
	}

	// Rate-limit error returns polite Russian message.
	ingestErr = security.ErrRequesterRateLimited
	send(8, "Повторное сообщение")
	if lastReply != security.RequesterRateLimitReply {
		t.Fatalf("expected rate-limit reply %q, got %q", security.RequesterRateLimitReply, lastReply)
	}

	// Suspended workspace blocks before ingest.
	ingestErr = nil
	svc.status.Suspended = true
	send(9, "Ещё одна заявка")
	if lastReply != security.WorkspaceSuspendedReply {
		t.Fatalf("expected suspended reply %q, got %q", security.WorkspaceSuspendedReply, lastReply)
	}
	if len(ingested) != 1 {
		t.Fatalf("suspended workspace must not ingest tickets, got %d", len(ingested))
	}
}
