package channels

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"flowops-ai/internal/models"
	"flowops-ai/internal/settings"
)

type Config struct {
	TenantID              string
	StatusUpdate          func(string, string, string)
	MetadataUpdate        func(string, map[string]string)
	TelegramToken         string
	TelegramEnabled       bool
	TelegramMode          string // "webhook" or "polling" (empty defaults to polling for legacy callers)
	TelegramChannelID     string
	TelegramWebhookSecret string
	MaxToken              string
	MaxEnabled            bool
	MaxMode               string // "webhook" or "polling" (empty defaults to polling for legacy callers)
	MaxChannelID          string
	MaxWebhookSecret      string
	MaxAPIURL             string
	MaxCAFile             string
	MaxInsecureTLS        bool // Deprecated: ignored; TLS verification is always enforced. Use MaxCAFile for private CAs.
	EmailEnabledFlag      bool
	MailIMAPHost          string
	MailSMTPHost          string
	MailUser              string
	MailPassword          string
	MailFrom              string
	MailIMAPUser          string
	MailIMAPPassword      string
	MailIMAPFolder        string
	BuilderConfig         settings.Loader
}

// ForTenant applies saved workspace settings on top of defaults, allowing
// process environment credentials only for the designated env channel tenant
// (envConfig.TenantID, defaulting to "default").
func ForTenant(tenant string, envConfig, emptyConfig Config, saved map[string]string) Config {
	envTenant := strings.TrimSpace(envConfig.TenantID)
	if envTenant == "" {
		envTenant = "default"
	}
	config := emptyConfig
	if tenant == envTenant {
		config = envConfig
	}
	config.TenantID = tenant
	if value, ok := saved["telegram_token"]; ok {
		config.TelegramToken = value
	}
	if value, ok := saved["max_token"]; ok {
		config.MaxToken = value
	}
	if value, ok := saved["mail_imap_host"]; ok {
		config.MailIMAPHost = value
	}
	if value, ok := saved["mail_smtp_host"]; ok {
		config.MailSMTPHost = value
	}
	if value, ok := saved["mail_user"]; ok {
		config.MailUser = value
	}
	if value, ok := saved["mail_password"]; ok {
		config.MailPassword = value
	}
	return config
}

func (c Config) updateStatus(channel, status, lastError string) {
	if c.StatusUpdate != nil {
		c.StatusUpdate(channel, status, lastError)
	}
}

func (c Config) updateMetadata(channel string, fields map[string]string) {
	if c.MetadataUpdate != nil && len(fields) > 0 {
		c.MetadataUpdate(channel, fields)
	}
}

func (c Config) builderConfig(ctx context.Context) settings.BuilderConfig {
	return settings.LoadOrDefault(ctx, c.BuilderConfig)
}

func StartReplyText(ctx context.Context, loader settings.Loader) string {
	config := settings.LoadOrDefault(ctx, loader)
	if strings.TrimSpace(config.StartTemplate) == "" {
		return settings.DefaultBuilderConfig().StartTemplate
	}
	return config.StartTemplate
}

type IngestResult struct {
	TicketID         int      `json:"ticket_id"`
	AutoReplied      bool     `json:"auto_replied"`
	ReplyText        string   `json:"reply_text"`
	Channel          string   `json:"channel"`
	Department       string   `json:"department"`
	Priority         string   `json:"priority"`
	Status           string   `json:"status"`
	ExtractedSummary *string  `json:"extracted_summary"`
	PIIMaskedCount   int      `json:"pii_masked_count"`
	PIIMaskedTypes   []string `json:"pii_masked_types"`
}

type IngestFunc func(context.Context, models.IngestRequest) (IngestResult, error)

func (c Config) telegramPollingEnabled() bool {
	if strings.TrimSpace(c.TelegramToken) == "" {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(c.TelegramMode), DeliveryModeWebhook) {
		return false
	}
	return true
}

func (c Config) maxPollingEnabled() bool {
	if strings.TrimSpace(c.MaxToken) == "" {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(c.MaxMode), DeliveryModeWebhook) {
		return false
	}
	return true
}

func (c Config) emailEnabled() bool {
	user := strings.TrimSpace(c.MailUser)
	if user == "" {
		user = strings.TrimSpace(c.MailIMAPUser)
	}
	return strings.TrimSpace(c.MailIMAPHost) != "" && strings.TrimSpace(c.MailSMTPHost) != "" && user != ""
}

func (c Config) maxURL() string {
	if strings.TrimSpace(c.MaxAPIURL) == "" {
		return "https://platform-api2.max.ru"
	}
	return strings.TrimRight(c.MaxAPIURL, "/")
}

var maxClients sync.Map

func (c Config) maxHTTPClient() *http.Client {
	caFile := strings.TrimSpace(c.MaxCAFile)
	cacheKey := any(false)
	if caFile != "" {
		cacheKey = "ca:" + caFile
	}
	if client, ok := maxClients.Load(cacheKey); ok {
		return client.(*http.Client)
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: false}
	if caFile != "" {
		roots, err := x509.SystemCertPool()
		if err != nil || roots == nil {
			roots = x509.NewCertPool()
		}
		if pemData, err := os.ReadFile(caFile); err == nil && roots.AppendCertsFromPEM(pemData) {
			tlsCfg.RootCAs = roots
		}
	}
	transport.TLSClientConfig = tlsCfg
	transport.DisableKeepAlives = true
	client := &http.Client{Transport: transport, Timeout: 40 * time.Second, CheckRedirect: rejectChannelRedirect}
	actual, _ := maxClients.LoadOrStore(cacheKey, client)
	return actual.(*http.Client)
}

func Start(ctx context.Context, cfg Config, ingest IngestFunc, logger interface {
	Info(string, ...any)
	Error(string, ...any)
}) {
	if cfg.TenantID == "" {
		cfg.TenantID = "default"
	}
	if cfg.BuilderConfig == nil {
		cfg.BuilderConfig = func(context.Context) (settings.BuilderConfig, error) { return settings.DefaultBuilderConfig(), nil }
	}
	if strings.TrimSpace(cfg.TelegramToken) == "" {
		logger.Info("channel status", "channel", "Telegram", "status", "disabled")
	} else {
		logger.Info("channel status", "channel", "Telegram", "status", "starting")
		go runTelegramWithMetadata(ctx, cfg.TenantID, cfg.TelegramToken, cfg.BuilderConfig, cfg.StatusUpdate, cfg.MetadataUpdate, ingest, logger)
	}
	if strings.TrimSpace(cfg.MaxToken) == "" {
		logger.Info("channel status", "channel", "MAX", "status", "disabled")
	} else {
		logger.Info("channel status", "channel", "MAX", "status", "starting")
		go runMax(ctx, cfg, ingest, logger)
	}
	if !cfg.emailEnabled() {
		logger.Info("channel status", "channel", "Email", "status", "disabled")
	} else {
		logger.Info("channel status", "channel", "Email", "status", "starting")
		go runEmail(ctx, cfg, ingest, logger)
	}
}
