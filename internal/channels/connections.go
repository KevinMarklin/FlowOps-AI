package channels

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/mail"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"flowops-ai/internal/cryptobox"
	"flowops-ai/internal/security"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	ChannelTypeTelegram = "telegram"
	ChannelTypeMax      = "max"
	ChannelTypeEmail    = "email"

	DeliveryModeWebhook  = "webhook"
	DeliveryModePolling  = "polling"
	DeliveryModeIMAPSMTP = "imap_smtp"

	ChannelStatusUnconfigured = "unconfigured"
	ChannelStatusConnected    = "connected"
	ChannelStatusError        = "error"
	ChannelStatusPaused       = "paused"
)

var (
	ErrChannelNotFound    = errors.New("channel connection not found")
	ErrInvalidChannelType = errors.New("unsupported channel type")
	ErrInvalidMode        = errors.New("unsupported delivery mode")
	ErrInvalidMailHost    = errors.New("invalid or forbidden mail server address")
)

// PublicConfig holds non-secret per-tenant channel configuration stored in JSONB.
type PublicConfig struct {
	BotUsername    string `json:"bot_username,omitempty"`
	BotName        string `json:"bot_name,omitempty"`
	WebhookBaseURL string `json:"webhook_base_url,omitempty"`
	SMTPHost       string `json:"smtp_host,omitempty"`
	SMTPPort       int    `json:"smtp_port,omitempty"`
	SMTPFrom       string `json:"smtp_from,omitempty"`
	SMTPTLS        bool   `json:"smtp_tls,omitempty"`
	IMAPHost       string `json:"imap_host,omitempty"`
	IMAPPort       int    `json:"imap_port,omitempty"`
	IMAPFolder     string `json:"imap_folder,omitempty"`
}

// ChannelSecrets holds sensitive credentials encrypted via AES-256-GCM
// (internal/cryptobox) before storage. Never return this struct from API GETs.
type ChannelSecrets struct {
	BotToken      string `json:"bot_token,omitempty"`
	WebhookSecret string `json:"webhook_secret,omitempty"`
	SMTPUsername  string `json:"smtp_username,omitempty"`
	SMTPPassword  string `json:"smtp_password,omitempty"`
	IMAPUsername  string `json:"imap_username,omitempty"`
	IMAPPassword  string `json:"imap_password,omitempty"`
}

// ChannelConnection represents a row in workspace_channel_connections.
type ChannelConnection struct {
	ID               string
	TenantID         string
	ChannelType      string
	Enabled          bool
	DeliveryMode     string
	PublicConfig     PublicConfig
	SecretCiphertext string
	Status           string
	LastCheckedAt    *time.Time
	LastError        string
	UpdatedAt        time.Time
}

// ChannelConnectionView is the safe, secret-redacted API response representation.
type ChannelConnectionView struct {
	ID               string       `json:"id"`
	ChannelType      string       `json:"channel_type"`
	Enabled          bool         `json:"enabled"`
	DeliveryMode     string       `json:"delivery_mode"`
	PublicConfig     PublicConfig `json:"public_config"`
	WebhookURL       string       `json:"webhook_url,omitempty"`
	HasBotToken      bool         `json:"has_bot_token"`
	BotTokenHint     string       `json:"bot_token_hint,omitempty"`
	HasWebhookSecret bool         `json:"has_webhook_secret"`
	HasSMTPPassword  bool         `json:"has_smtp_password"`
	HasIMAPPassword  bool         `json:"has_imap_password"`
	SMTPUsername     string       `json:"smtp_username,omitempty"`
	IMAPUsername     string       `json:"imap_username,omitempty"`
	Status           string       `json:"status"`
	LastCheckedAt    *time.Time   `json:"last_checked_at,omitempty"`
	LastError        string       `json:"last_error,omitempty"`
	UpdatedAt        *time.Time   `json:"updated_at,omitempty"`
	UsingEnvFallback bool         `json:"using_env_fallback,omitempty"`
}

func ValidChannelType(t string) bool {
	return t == ChannelTypeTelegram || t == ChannelTypeMax || t == ChannelTypeEmail
}

func DefaultDeliveryMode(channelType string) string {
	if channelType == ChannelTypeEmail {
		return DeliveryModeIMAPSMTP
	}
	return DeliveryModeWebhook
}

func ValidDeliveryMode(channelType, mode string) bool {
	switch channelType {
	case ChannelTypeTelegram, ChannelTypeMax:
		return mode == DeliveryModeWebhook || mode == DeliveryModePolling
	case ChannelTypeEmail:
		return mode == DeliveryModeIMAPSMTP
	default:
		return false
	}
}

func GenerateChannelID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("ch_%d", time.Now().UnixNano())
	}
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func GenerateWebhookSecret() string {
	var b [24]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("whs_%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

func channelAAD(tenantID, channelType string) string {
	return "flowops-channel-v1:" + strings.TrimSpace(tenantID) + ":" + strings.TrimSpace(channelType)
}

func SealChannelSecrets(base64Key, tenantID, channelType string, secrets ChannelSecrets) (string, error) {
	if secrets.BotToken == "" && secrets.WebhookSecret == "" &&
		secrets.SMTPUsername == "" && secrets.SMTPPassword == "" &&
		secrets.IMAPUsername == "" && secrets.IMAPPassword == "" {
		return "", nil
	}
	raw, err := json.Marshal(secrets)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(base64Key) == "" {
		base64Key = cryptobox.MasterKeyFromEnv()
	}
	return cryptobox.Seal(base64Key, channelAAD(tenantID, channelType), string(raw))
}

func OpenChannelSecrets(base64Key, tenantID, channelType, ciphertext string) (ChannelSecrets, error) {
	var out ChannelSecrets
	if strings.TrimSpace(ciphertext) == "" {
		return out, nil
	}
	if strings.TrimSpace(base64Key) == "" {
		base64Key = cryptobox.MasterKeyFromEnv()
	}
	plain, err := cryptobox.Open(base64Key, channelAAD(tenantID, channelType), ciphertext)
	if err != nil {
		return out, err
	}
	if err := json.Unmarshal([]byte(plain), &out); err != nil {
		return out, fmt.Errorf("decode channel secrets: %w", err)
	}
	return out, nil
}

func SecretHint(value string) string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return ""
	}
	runes := []rune(trimmed)
	if len(runes) < 8 {
		return "configured"
	}
	return "…" + string(runes[len(runes)-4:])
}

func BuildWebhookURL(baseURL, channelType, channelID string) string {
	if channelID == "" || (channelType != ChannelTypeTelegram && channelType != ChannelTypeMax) {
		return ""
	}
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		base = strings.TrimRight(strings.TrimSpace(os.Getenv("FLOWOPS_PUBLIC_URL")), "/")
	}
	if base == "" {
		base = "http://localhost:8080"
	}
	u, err := url.Parse(base)
	if err != nil || u.Host == "" {
		return "/api/v1/webhooks/" + channelType + "/" + url.PathEscape(channelID)
	}
	u.Path = "/api/v1/webhooks/" + channelType + "/" + url.PathEscape(channelID)
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}

// ToView converts an internal ChannelConnection and decrypted secrets into a
// secret-redacted API view.
func (c ChannelConnection) ToView(secrets ChannelSecrets) ChannelConnectionView {
	updated := c.UpdatedAt
	var updatedPtr *time.Time
	if !updated.IsZero() {
		updatedPtr = &updated
	}
	return ChannelConnectionView{
		ID:               c.ID,
		ChannelType:      c.ChannelType,
		Enabled:          c.Enabled,
		DeliveryMode:     c.DeliveryMode,
		PublicConfig:     c.PublicConfig,
		WebhookURL:       BuildWebhookURL(c.PublicConfig.WebhookBaseURL, c.ChannelType, c.ID),
		HasBotToken:      strings.TrimSpace(secrets.BotToken) != "",
		BotTokenHint:     SecretHint(secrets.BotToken),
		HasWebhookSecret: strings.TrimSpace(secrets.WebhookSecret) != "",
		HasSMTPPassword:  strings.TrimSpace(secrets.SMTPPassword) != "",
		HasIMAPPassword:  strings.TrimSpace(secrets.IMAPPassword) != "",
		SMTPUsername:     strings.TrimSpace(secrets.SMTPUsername),
		IMAPUsername:     strings.TrimSpace(secrets.IMAPUsername),
		Status:           c.Status,
		LastCheckedAt:    c.LastCheckedAt,
		LastError:        security.SafeChannelError(c.LastError),
		UpdatedAt:        updatedPtr,
	}
}

// ValidateMailEndpoint checks host/port format and rejects loopback, private,
// link-local, and cloud-metadata addresses (unless explicitly allowed in tests).
func ValidateMailEndpoint(ctx context.Context, host string, port int) (string, error) {
	host = strings.TrimSpace(host)
	if host == "" {
		return "", nil
	}
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		h, pStr, err := net.SplitHostPort(host)
		if err != nil {
			return "", fmt.Errorf("%w: укажите корректный хост и порт", ErrInvalidMailHost)
		}
		host = h
		if port == 0 {
			if parsed, pErr := strconv.Atoi(pStr); pErr == nil {
				port = parsed
			}
		}
	}
	if port <= 0 || port > 65535 {
		return "", fmt.Errorf("%w: порт должен быть от 1 до 65535", ErrInvalidMailHost)
	}
	if _, err := resolvePublicMailIPs(ctx, host); err != nil {
		return "", fmt.Errorf("%w: %s", ErrInvalidMailHost, err.Error())
	}
	return net.JoinHostPort(host, strconv.Itoa(port)), nil
}

// FormatHostPort joins host and port, handling hosts that already include ":port".
func FormatHostPort(host string, defaultPort int) string {
	host = strings.TrimSpace(host)
	if host == "" {
		return ""
	}
	if h, p, err := net.SplitHostPort(host); err == nil && h != "" && p != "" {
		return net.JoinHostPort(h, p)
	}
	if defaultPort <= 0 {
		return host
	}
	return net.JoinHostPort(host, strconv.Itoa(defaultPort))
}

// ToRuntimeConfig builds a channels.Config for a single channel connection.
func (c ChannelConnection) ApplyToRuntimeConfig(base Config, secrets ChannelSecrets) Config {
	base.TenantID = c.TenantID
	switch c.ChannelType {
	case ChannelTypeTelegram:
		base.TelegramEnabled = c.Enabled
		base.TelegramMode = c.DeliveryMode
		base.TelegramChannelID = c.ID
		base.TelegramWebhookSecret = secrets.WebhookSecret
		if c.Enabled {
			base.TelegramToken = secrets.BotToken
		} else {
			base.TelegramToken = ""
		}
	case ChannelTypeMax:
		base.MaxEnabled = c.Enabled
		base.MaxMode = c.DeliveryMode
		base.MaxChannelID = c.ID
		base.MaxWebhookSecret = secrets.WebhookSecret
		if c.Enabled {
			base.MaxToken = secrets.BotToken
		} else {
			base.MaxToken = ""
		}
	case ChannelTypeEmail:
		base.EmailEnabledFlag = c.Enabled
		if c.Enabled {
			imapPort := c.PublicConfig.IMAPPort
			if imapPort == 0 {
				imapPort = 993
			}
			smtpPort := c.PublicConfig.SMTPPort
			if smtpPort == 0 {
				smtpPort = 465
			}
			base.MailIMAPHost = FormatHostPort(c.PublicConfig.IMAPHost, imapPort)
			base.MailSMTPHost = FormatHostPort(c.PublicConfig.SMTPHost, smtpPort)
			user := strings.TrimSpace(secrets.SMTPUsername)
			if user == "" {
				user = strings.TrimSpace(secrets.IMAPUsername)
			}
			if user == "" {
				user = strings.TrimSpace(c.PublicConfig.SMTPFrom)
			}
			pass := secrets.SMTPPassword
			if pass == "" {
				pass = secrets.IMAPPassword
			}
			base.MailUser = user
			base.MailPassword = pass
			base.MailFrom = strings.TrimSpace(c.PublicConfig.SMTPFrom)
			base.MailIMAPUser = strings.TrimSpace(secrets.IMAPUsername)
			base.MailIMAPPassword = secrets.IMAPPassword
			base.MailIMAPFolder = strings.TrimSpace(c.PublicConfig.IMAPFolder)
		} else {
			base.MailIMAPHost = ""
			base.MailSMTPHost = ""
			base.MailUser = ""
			base.MailPassword = ""
		}
	}
	return base
}

func NormalizeEmailFrom(from string) (string, error) {
	from = strings.TrimSpace(from)
	if from == "" {
		return "", nil
	}
	if strings.ContainsAny(from, "\r\n\x00") {
		return "", errors.New("некорректный адрес отправителя")
	}
	parsed, err := mail.ParseAddress(from)
	if err != nil {
		return "", errors.New("некорректный адрес отправителя SMTP")
	}
	return parsed.Address, nil
}

// ConnectionStore abstracts encrypted per-tenant channel persistence.
type ConnectionStore interface {
	ListByTenant(ctx context.Context, tenantID string) ([]ChannelConnection, error)
	GetByTenantAndType(ctx context.Context, tenantID, channelType string) (ChannelConnection, error)
	GetByID(ctx context.Context, channelID string) (ChannelConnection, error)
	Upsert(ctx context.Context, conn ChannelConnection) (ChannelConnection, error)
	UpdateHealth(ctx context.Context, tenantID, channelType, status, lastError string, checkedAt time.Time, botUsername, botName string) error
	Disable(ctx context.Context, tenantID, channelType string) error
}

// PGConnectionStore persists workspace_channel_connections in PostgreSQL.
type PGConnectionStore struct {
	db *pgxpool.Pool
}

func NewPGConnectionStore(db *pgxpool.Pool) *PGConnectionStore {
	return &PGConnectionStore{db: db}
}

func scanConnection(row pgx.Row) (ChannelConnection, error) {
	var c ChannelConnection
	var pubRaw []byte
	err := row.Scan(
		&c.ID, &c.TenantID, &c.ChannelType, &c.Enabled, &c.DeliveryMode,
		&pubRaw, &c.SecretCiphertext, &c.Status, &c.LastCheckedAt, &c.LastError, &c.UpdatedAt,
	)
	if err != nil {
		return c, err
	}
	if len(pubRaw) > 0 {
		_ = json.Unmarshal(pubRaw, &c.PublicConfig)
	}
	return c, nil
}

func (s *PGConnectionStore) ListByTenant(ctx context.Context, tenantID string) ([]ChannelConnection, error) {
	if s.db == nil {
		return nil, nil
	}
	rows, err := s.db.Query(ctx, `SELECT id,tenant_id,channel_type,enabled,delivery_mode,public_config,secret_ciphertext,status,last_checked_at,last_error,updated_at
FROM workspace_channel_connections WHERE tenant_id=$1 ORDER BY channel_type`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ChannelConnection, 0, 3)
	for rows.Next() {
		c, err := scanConnection(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *PGConnectionStore) GetByTenantAndType(ctx context.Context, tenantID, channelType string) (ChannelConnection, error) {
	if s.db == nil {
		return ChannelConnection{}, ErrChannelNotFound
	}
	c, err := scanConnection(s.db.QueryRow(ctx, `SELECT id,tenant_id,channel_type,enabled,delivery_mode,public_config,secret_ciphertext,status,last_checked_at,last_error,updated_at
FROM workspace_channel_connections WHERE tenant_id=$1 AND channel_type=$2`, tenantID, channelType))
	if errors.Is(err, pgx.ErrNoRows) {
		return ChannelConnection{}, ErrChannelNotFound
	}
	return c, err
}

func (s *PGConnectionStore) GetByID(ctx context.Context, channelID string) (ChannelConnection, error) {
	if s.db == nil {
		return ChannelConnection{}, ErrChannelNotFound
	}
	c, err := scanConnection(s.db.QueryRow(ctx, `SELECT id,tenant_id,channel_type,enabled,delivery_mode,public_config,secret_ciphertext,status,last_checked_at,last_error,updated_at
FROM workspace_channel_connections WHERE id=$1`, channelID))
	if errors.Is(err, pgx.ErrNoRows) {
		return ChannelConnection{}, ErrChannelNotFound
	}
	return c, err
}

func (s *PGConnectionStore) Upsert(ctx context.Context, conn ChannelConnection) (ChannelConnection, error) {
	if s.db == nil {
		return ChannelConnection{}, errors.New("database unavailable")
	}
	if strings.TrimSpace(conn.ID) == "" {
		conn.ID = GenerateChannelID()
	}
	pubRaw, err := json.Marshal(conn.PublicConfig)
	if err != nil {
		return ChannelConnection{}, err
	}
	saved, err := scanConnection(s.db.QueryRow(ctx, `INSERT INTO workspace_channel_connections(
 id,tenant_id,channel_type,enabled,delivery_mode,public_config,secret_ciphertext,status,last_checked_at,last_error,updated_at
) VALUES($1,$2,$3,$4,$5,$6::jsonb,$7,$8,$9,$10,NOW())
ON CONFLICT(tenant_id,channel_type) DO UPDATE SET
 enabled=EXCLUDED.enabled,
 delivery_mode=EXCLUDED.delivery_mode,
 public_config=EXCLUDED.public_config,
 secret_ciphertext=EXCLUDED.secret_ciphertext,
 status=EXCLUDED.status,
 last_checked_at=COALESCE(EXCLUDED.last_checked_at, workspace_channel_connections.last_checked_at),
 last_error=EXCLUDED.last_error,
 updated_at=NOW()
RETURNING id,tenant_id,channel_type,enabled,delivery_mode,public_config,secret_ciphertext,status,last_checked_at,last_error,updated_at`,
		conn.ID, conn.TenantID, conn.ChannelType, conn.Enabled, conn.DeliveryMode,
		string(pubRaw), conn.SecretCiphertext, conn.Status, conn.LastCheckedAt, security.SafeChannelError(conn.LastError),
	))
	return saved, err
}

func (s *PGConnectionStore) UpdateHealth(ctx context.Context, tenantID, channelType, status, lastError string, checkedAt time.Time, botUsername, botName string) error {
	if s.db == nil {
		return nil
	}
	safeErr := security.SafeChannelError(lastError)
	if strings.TrimSpace(botUsername) != "" || strings.TrimSpace(botName) != "" {
		patch := map[string]string{}
		if strings.TrimSpace(botUsername) != "" {
			patch["bot_username"] = strings.TrimPrefix(strings.TrimSpace(botUsername), "@")
		}
		if strings.TrimSpace(botName) != "" {
			patch["bot_name"] = strings.TrimSpace(botName)
		}
		patchRaw, _ := json.Marshal(patch)
		_, err := s.db.Exec(ctx, `UPDATE workspace_channel_connections
SET status=$3, last_error=$4, last_checked_at=$5, public_config=COALESCE(public_config,'{}'::jsonb)||$6::jsonb, updated_at=NOW()
WHERE tenant_id=$1 AND channel_type=$2`, tenantID, channelType, status, safeErr, checkedAt.UTC(), string(patchRaw))
		return err
	}
	_, err := s.db.Exec(ctx, `UPDATE workspace_channel_connections
SET status=$3, last_error=$4, last_checked_at=$5, updated_at=NOW()
WHERE tenant_id=$1 AND channel_type=$2`, tenantID, channelType, status, safeErr, checkedAt.UTC())
	return err
}

func (s *PGConnectionStore) Disable(ctx context.Context, tenantID, channelType string) error {
	if s.db == nil {
		return nil
	}
	_, err := s.db.Exec(ctx, `UPDATE workspace_channel_connections
SET enabled=FALSE, status='paused', last_error='', updated_at=NOW()
WHERE tenant_id=$1 AND channel_type=$2`, tenantID, channelType)
	return err
}

// MemConnectionStore is an in-memory ConnectionStore for unit and race tests.
type MemConnectionStore struct {
	mu    sync.RWMutex
	byKey map[string]ChannelConnection
	byID  map[string]string
}

func NewMemConnectionStore() *MemConnectionStore {
	return &MemConnectionStore{
		byKey: make(map[string]ChannelConnection),
		byID:  make(map[string]string),
	}
}

func (m *MemConnectionStore) key(tenantID, channelType string) string {
	return tenantID + "\x00" + channelType
}

func (m *MemConnectionStore) ListByTenant(_ context.Context, tenantID string) ([]ChannelConnection, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]ChannelConnection, 0, 3)
	for _, ct := range []string{ChannelTypeEmail, ChannelTypeMax, ChannelTypeTelegram} {
		if c, ok := m.byKey[m.key(tenantID, ct)]; ok {
			out = append(out, c)
		}
	}
	return out, nil
}

func (m *MemConnectionStore) GetByTenantAndType(_ context.Context, tenantID, channelType string) (ChannelConnection, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	c, ok := m.byKey[m.key(tenantID, channelType)]
	if !ok {
		return ChannelConnection{}, ErrChannelNotFound
	}
	return c, nil
}

func (m *MemConnectionStore) GetByID(_ context.Context, channelID string) (ChannelConnection, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	k, ok := m.byID[channelID]
	if !ok {
		return ChannelConnection{}, ErrChannelNotFound
	}
	return m.byKey[k], nil
}

func (m *MemConnectionStore) Upsert(_ context.Context, conn ChannelConnection) (ChannelConnection, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := m.key(conn.TenantID, conn.ChannelType)
	if existing, ok := m.byKey[k]; ok {
		conn.ID = existing.ID
		if conn.LastCheckedAt == nil {
			conn.LastCheckedAt = existing.LastCheckedAt
		}
	}
	if strings.TrimSpace(conn.ID) == "" {
		conn.ID = GenerateChannelID()
	}
	conn.UpdatedAt = time.Now().UTC()
	conn.LastError = security.SafeChannelError(conn.LastError)
	m.byKey[k] = conn
	m.byID[conn.ID] = k
	return conn, nil
}

func (m *MemConnectionStore) UpdateHealth(_ context.Context, tenantID, channelType, status, lastError string, checkedAt time.Time, botUsername, botName string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := m.key(tenantID, channelType)
	c, ok := m.byKey[k]
	if !ok {
		return ErrChannelNotFound
	}
	t := checkedAt.UTC()
	c.Status = status
	c.LastError = security.SafeChannelError(lastError)
	c.LastCheckedAt = &t
	c.UpdatedAt = time.Now().UTC()
	if strings.TrimSpace(botUsername) != "" {
		c.PublicConfig.BotUsername = strings.TrimPrefix(strings.TrimSpace(botUsername), "@")
	}
	if strings.TrimSpace(botName) != "" {
		c.PublicConfig.BotName = strings.TrimSpace(botName)
	}
	m.byKey[k] = c
	return nil
}

func (m *MemConnectionStore) Disable(_ context.Context, tenantID, channelType string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := m.key(tenantID, channelType)
	c, ok := m.byKey[k]
	if !ok {
		return nil
	}
	c.Enabled = false
	c.Status = ChannelStatusPaused
	c.LastError = ""
	c.UpdatedAt = time.Now().UTC()
	m.byKey[k] = c
	return nil
}
