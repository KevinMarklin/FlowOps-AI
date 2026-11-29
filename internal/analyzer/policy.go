package analyzer

import (
	"context"
	"os"
	"regexp"
	"strings"

	"flowops-ai/internal/security"
	"flowops-ai/internal/settings"
)

type approvedProvider struct {
	name    string
	model   func() string
	analyze func(context.Context, string, settings.BuilderConfig) (Result, error)
}

// API keys are credentials, not authorization to export corporate data.
// Empty/invalid provider policies fail closed into local analysis.
func providerAllowed(name string) bool {
	allowed := false
	for _, value := range strings.Split(os.Getenv("FLOWOPS_AI_PROVIDERS"), ",") {
		value = strings.TrimSpace(value)
		switch value {
		case "yandex", "gigachat", "gemini", "compatible":
		default:
			return false
		}
		if value == name {
			allowed = true
		}
	}
	return allowed
}

func (a *Analyzer) approvedProviders() []approvedProvider {
	if a.providerLoader != nil {
		return a.providerLoader()
	}
	if !providerAllowed("yandex") || strings.TrimSpace(os.Getenv("YANDEX_API_KEY")) == "" {
		return nil
	}
	if _, _, err := yandexConfig(); err != nil {
		return nil
	}
	return []approvedProvider{{"Yandex AI Studio", func() string { _, model, _ := yandexConfig(); return model }, a.analyzeWithYandex}}
}

var piiPlaceholderPattern = regexp.MustCompile(`\[(?:PERSON|PHONE|EMAIL|PASSPORT|ACCOUNT|CARD|SNILS)_\d+\]`)
var sensitiveTopic = regexp.MustCompile(`(?i)(зарплат|оклад|преми[июяей]|расч[её]тн[а-яё]*\s+(?:лист|сч[её]т)|банковск[а-яё]*\s+(?:сч[её]т|карт|реквизит)|реквизит[а-яё]*\s+(?:карт|сч[её]т|банк)|номер[а-яё]*\s+(?:карт|сч[её]т|паспорт|снилс)|паспортн[а-яё]+\s+данн|сери[яию]\s+и\s+номер\s+паспорт|медицинск|диагноз|больничн|\bsalary\b|\bpayroll\b|\bmedical\b|\bbank\s+(?:account|details|card)\b|\baccount\s+number\b)`)
var rawSecretPattern = regexp.MustCompile(`(?i)(?:(?:парол[ьяе]?|password|passwd|pwd|secret|секрет|токен|token|api[_ -]?key|пин[- ]?код|pin[- ]?code|код\s+подтверждения|одноразовый\s+код|\botp\b|cvv2?|cvc2?)\s*[:=]\s*\S+|\b(?:cvv2?|cvc2?)\s+\d{3,4}\b|\b(?:otp|одноразовый\s+код|код\s+подтверждения)\s+\d{4,8}\b|sk-[A-Za-z0-9]{16,}|AIza[0-9A-Za-z_-]{20,}|AKIA[0-9A-Z]{16}|-----BEGIN [A-Z ]*PRIVATE KEY-----)`)

func sensitiveModelInputAllowed(text string, masked security.MaskResult) bool {
	// Raw credentials/secrets (passwords, OTP, CVV, API keys) are never sent to
	// external models even if PII Shield ran.
	if rawSecretPattern.MatchString(text) {
		return false
	}
	if os.Getenv("FLOWOPS_AI_ALLOW_SENSITIVE") == "true" {
		return true
	}
	// Strip our own PII placeholders ([PASSPORT_1], [ACCOUNT_1], ...) before
	// checking sensitive topics so masked values never self-block requests.
	cleaned := piiPlaceholderPattern.ReplaceAllString(masked.MaskedText, " ")
	return !sensitiveTopic.MatchString(cleaned)
}

// ExternalModelInputAllowed checks original input before masking loses the
// evidence that personal data was present. Provider approval remains separate.
func ExternalModelInputAllowed(text string) bool {
	return sensitiveModelInputAllowed(text, security.MaskPII(text))
}
