package channels

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"flowops-ai/internal/models"
	"flowops-ai/internal/security"
)

var ErrBotFeedbackClosed = errors.New("bot ticket no longer accepts feedback")
var ErrNoActiveDialogue = errors.New("no active conversation")

type EmployeeDialogue interface {
	BotActivate(context.Context, string, int) error
	BotContinue(context.Context, string, string, string) (models.Ticket, error)
	BotRate(context.Context, string, int, int64, int) error
	BotDecide(context.Context, string, int, bool) (models.Ticket, error)
}

// EmployeeTickets exposes only requester operations. Implementations must scope
// every read and write to both the tenant context and the verified sender.
type EmployeeTickets interface {
	BotTickets(context.Context, string, int) ([]models.Ticket, error)
	BotTicket(context.Context, string, int) (models.Ticket, error)
	BotFeedback(context.Context, string, int, bool) (models.Ticket, error)
}

type BotAccountLinker interface {
	LinkBot(context.Context, string, string) error
}

type BotAccountUnlinker interface {
	UnlinkBot(context.Context, string) error
}

// BotAccessStatus describes the tenant's requester access policy and whether
// the given external sender has completed required verification.
type BotAccessStatus struct {
	Mode           string
	AllowedDomains []string
	Verified       bool
	VerifiedEmail  string
	Suspended      bool
}

// BotAssetSummary describes an active organization asset resolved from a bot
// deep link (/start asset_<id>).
type BotAssetSummary struct {
	ID          string
	Name        string
	Kind        string
	UnitName    string
	Description string
}

// BotRequesterAccess is optionally implemented by the ticket service to enable
// seamless campus intake (open_channels, email_domain_otp) and QR asset deep links.
type BotRequesterAccess interface {
	BotAccessCheck(ctx context.Context, sender string) (BotAccessStatus, error)
	BotAssetInfo(ctx context.Context, assetID string) (BotAssetSummary, error)
	BotRequestOTP(ctx context.Context, sender, email string) error
	BotVerifyOTP(ctx context.Context, sender, email, code string) (string, error)
}

func parseAssetDeepLink(text string) (string, bool) {
	fields := strings.Fields(strings.TrimSpace(text))
	if len(fields) == 0 {
		return "", false
	}
	if len(fields) == 2 {
		cmd, _, _ := strings.Cut(fields[0], "@")
		if cmd == "/start" && strings.HasPrefix(fields[1], "asset_") {
			id := strings.TrimSpace(strings.TrimPrefix(fields[1], "asset_"))
			if id != "" && len(id) <= 64 {
				return id, true
			}
		}
	}
	if len(fields) == 1 && strings.HasPrefix(fields[0], "asset_") {
		id := strings.TrimSpace(strings.TrimPrefix(fields[0], "asset_"))
		if id != "" && len(id) <= 64 {
			return id, true
		}
	}
	return "", false
}

func isSixDigitCode(text string) bool {
	s := strings.TrimSpace(text)
	if len(s) != 6 {
		return false
	}
	for i := 0; i < 6; i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func botOTPRequestErrorMessage(err error, domains []string) string {
	switch {
	case errors.Is(err, security.ErrWorkspaceSuspended):
		return security.WorkspaceSuspendedReply
	case errors.Is(err, security.ErrOTPDomainNotAllowed):
		if len(domains) > 0 {
			return fmt.Sprintf("Этот адрес не относится к разрешённым доменам организации (%s). Отправьте корпоративную почту.", strings.Join(domains, ", "))
		}
		return "Этот адрес не относится к разрешённым доменам организации. Отправьте корпоративную почту."
	case errors.Is(err, security.ErrOTPCooldown):
		return "Код уже был отправлен. Повторная отправка доступна через 60 секунд."
	case errors.Is(err, security.ErrOTPSenderNotConfigured):
		return "Почтовый сервер организации не настроен для отправки кодов. Обратитесь к администратору."
	default:
		return "Не удалось отправить код подтверждения. Проверьте email и попробуйте позже."
	}
}

func botOTPVerifyErrorMessage(err error) string {
	switch {
	case errors.Is(err, security.ErrWorkspaceSuspended):
		return security.WorkspaceSuspendedReply
	case errors.Is(err, security.ErrOTPExpired):
		return "Срок действия кода истёк (10 минут). Отправьте ваш корпоративный email ещё раз, чтобы получить новый код."
	case errors.Is(err, security.ErrOTPMaxAttempts):
		return "Превышено максимальное число попыток (5). Отправьте ваш корпоративный email ещё раз, чтобы запросить новый код."
	case errors.Is(err, security.ErrOTPInvalid):
		return "Неверный 6-значный код. Проверьте письмо и введите код ещё раз."
	default:
		return "Не удалось проверить код подтверждения. Попробуйте ещё раз."
	}
}

func botIngestErrorMessage(err error) string {
	switch {
	case errors.Is(err, security.ErrWorkspaceSuspended):
		return security.WorkspaceSuspendedReply
	case errors.Is(err, security.ErrRequesterRateLimited):
		return security.RequesterRateLimitReply
	case errors.Is(err, security.ErrRequesterVerificationNeeded):
		return "Для отправки обращения сначала подтвердите корпоративную почту."
	default:
		return "Не удалось отправить обращение. Отправьте текст ещё раз или нажмите «Отмена»."
	}
}

func formatAssetPrompt(asset BotAssetSummary) string {
	var b strings.Builder
	b.WriteString("Объект: **")
	b.WriteString(shortTelegramText(asset.Name, 160))
	b.WriteString("**")
	if strings.TrimSpace(asset.UnitName) != "" {
		b.WriteString("\nПодразделение: ")
		b.WriteString(shortTelegramText(asset.UnitName, 120))
	}
	if strings.TrimSpace(asset.Description) != "" {
		b.WriteString("\nОписание: ")
		b.WriteString(shortTelegramText(asset.Description, 220))
	}
	b.WriteString("\n\nОпишите проблему одним сообщением — объект и подразделение прикрепятся к заявке автоматически.")
	return b.String()
}

func botLinkCommand(ctx context.Context, sender, text string, service EmployeeTickets) (string, bool) {
	reply, _, handled := botLinkCommandResult(ctx, sender, text, service)
	return reply, handled
}

func botLinkCommandResult(ctx context.Context, sender, text string, service EmployeeTickets) (string, bool, bool) {
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return "", false, false
	}
	command := strings.Split(fields[0], "@")[0]
	if command != "/link" && !strings.Contains(text, "link_") {
		return "", false, false
	}
	code := ""
	if (command == "/link" || command == "/start") && len(fields) == 2 && strings.HasPrefix(fields[1], "link_") {
		code = fields[1]
	} else if strings.HasPrefix(fields[0], "link_") && len(fields) == 1 {
		code = fields[0]
	}
	if code == "" {
		return "Откройте на сайте «Настройки пользователя → Подключённые аккаунты», получите одноразовый код и отправьте сюда команду /link КОД.", false, true
	}
	linker, ok := service.(BotAccountLinker)
	if !ok || strings.HasPrefix(sender, "max_chat:") {
		return "Привязка доступна только в личном чате с ботом.", false, true
	}
	channelLabel := "Telegram"
	if strings.HasPrefix(sender, "max:") {
		channelLabel = "MAX"
	}
	if err := linker.LinkBot(ctx, sender, code); err != nil {
		switch {
		case errors.Is(err, security.ErrBotLinkInvalidCode):
			return "Код истёк или уже использован. Получите новый код в настройках сайта и отправьте команду целиком.", false, true
		case errors.Is(err, security.ErrBotLinkWorkspace):
			return "Этот бот относится к другой компании. Откройте бота вашей компании или обратитесь к администратору.", false, true
		case errors.Is(err, security.ErrBotLinkConflict):
			return fmt.Sprintf("%s или аккаунт сайта уже связан с другим аккаунтом. Откройте в боте «Подключить аккаунт сайта» → «Отключить этот %s» либо отключите прежнюю связь в настройках сайта. Затем получите новый код. Чужая привязка автоматически не заменяется.", channelLabel, channelLabel), false, true
		}
		return "Не удалось привязать аккаунт. Код мог истечь, быть использован или аккаунт уже привязан. Проверьте подключение в настройках сайта; при необходимости отключите старую привязку и получите новый код.", false, true
	}
	return fmt.Sprintf("Аккаунт привязан к сайту. Новые обращения из бота появятся в вашей истории на сайте. В %s через «Мои обращения» также доступны обращения аккаунта с сайта.", channelLabel), true, true
}
