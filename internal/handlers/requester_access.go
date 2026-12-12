package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"flowops-ai/internal/channels"
	"flowops-ai/internal/models"
	"flowops-ai/internal/security"
	"flowops-ai/internal/settings"
	"github.com/jackc/pgx/v5"
)

func (h *TicketsHandler) nowUTC() time.Time {
	if h != nil && h.nowFn != nil {
		return h.nowFn().UTC()
	}
	return time.Now().UTC()
}

// WithOTPSender overrides outbound OTP email delivery (used by tests or custom transports).
func (h *TicketsHandler) WithOTPSender(fn func(ctx context.Context, tenant, to, orgName, code string) error) *TicketsHandler {
	h.otpSender = fn
	return h
}

// WithClock overrides the handler's clock (used by deterministic OTP/rate-limit tests).
func (h *TicketsHandler) WithClock(fn func() time.Time) *TicketsHandler {
	h.nowFn = fn
	return h
}

func (h *TicketsHandler) sendOTPEmail(ctx context.Context, tenant, to, orgName, code string) error {
	if h.otpSender != nil {
		return h.otpSender(ctx, tenant, to, orgName, code)
	}
	if h.tenantDispatcher != nil {
		return h.tenantDispatcher.SendOTPEmail(ctx, tenant, to, orgName, code)
	}
	if h.dispatcher != nil {
		return h.dispatcher.SendOTPEmail(ctx, to, orgName, code)
	}
	return security.ErrOTPSenderNotConfigured
}

func (h *TicketsHandler) checkRequesterRateLimit(tenantID, senderIdentity string, cfg settings.RequesterAccessSettings) error {
	if h.requesterLimiter == nil {
		return nil
	}
	cfg.Normalize()
	allowed, _, _ := h.requesterLimiter.Allow(tenantID, senderIdentity, cfg.RateLimit5m, cfg.RateLimit24h, h.nowUTC())
	if !allowed {
		return security.ErrRequesterRateLimited
	}
	return nil
}

func (h *TicketsHandler) lookupRequesterProfile(ctx context.Context, tenant, channel, externalUserID string) (id string, verifiedEmail string, ok bool) {
	if h.db == nil || tenant == "" || channel == "" || externalUserID == "" {
		return "", "", false
	}
	err := h.db.QueryRow(ctx,
		`SELECT id, verified_email FROM requester_profiles WHERE tenant_id=$1 AND channel=$2 AND external_user_id=$3`,
		tenant, strings.ToLower(strings.TrimSpace(channel)), strings.TrimSpace(externalUserID),
	).Scan(&id, &verifiedEmail)
	if err != nil {
		return "", "", false
	}
	return id, verifiedEmail, true
}

func (h *TicketsHandler) upsertRequesterProfile(ctx context.Context, q rowQuerier, tenant, channel, externalUserID, verifiedEmail, displayLabel string) (string, error) {
	if q == nil {
		q = h.db
	}
	var id string
	err := q.QueryRow(ctx, `INSERT INTO requester_profiles(id,tenant_id,channel,external_user_id,verified_email,display_label,created_at,last_seen_at)
VALUES($1,$2,$3,$4,$5,$6,NOW(),NOW())
ON CONFLICT(tenant_id,channel,external_user_id) DO UPDATE SET
 verified_email=CASE WHEN EXCLUDED.verified_email<>'' THEN EXCLUDED.verified_email ELSE requester_profiles.verified_email END,
 display_label=CASE WHEN EXCLUDED.display_label<>'' THEN EXCLUDED.display_label ELSE requester_profiles.display_label END,
 last_seen_at=NOW()
RETURNING id`,
		"req_"+operationID(),
		tenant,
		strings.ToLower(strings.TrimSpace(channel)),
		strings.TrimSpace(externalUserID),
		strings.ToLower(strings.TrimSpace(verifiedEmail)),
		strings.TrimSpace(displayLabel),
	).Scan(&id)
	return id, err
}

func (h *TicketsHandler) requestRequesterOTP(ctx context.Context, tenant, channel, externalUserID, rawEmail string) error {
	if err := security.CheckWorkspaceActive(ctx, h.db, tenant); err != nil {
		return err
	}
	cfg, err := settings.LoadPlatform(ctx, h.db, tenant)
	if err != nil {
		return err
	}
	cfg.RequesterAccess.Normalize()
	if cfg.RequesterAccess.Mode != settings.RequesterAccessEmailDomainOTP {
		return security.ErrOTPDomainNotAllowed
	}
	email, ok := security.EmailMatchesAllowedDomains(rawEmail, cfg.RequesterAccess.AllowedDomains)
	if !ok {
		return security.ErrOTPDomainNotAllowed
	}
	now := h.nowUTC()
	channel = strings.ToLower(strings.TrimSpace(channel))
	externalUserID = strings.TrimSpace(externalUserID)
	if channel == "" || externalUserID == "" {
		return security.ErrOTPInvalid
	}

	var recentExists bool
	cooldownCutoff := now.Add(-security.RequesterOTPCooldown)
	err = h.db.QueryRow(ctx, `SELECT EXISTS(
 SELECT 1 FROM requester_otp_challenges
 WHERE tenant_id=$1 AND (
  (channel=$2 AND external_user_id=$3) OR LOWER(email)=LOWER($4)
 ) AND created_at > $5
)`, tenant, channel, externalUserID, email, cooldownCutoff).Scan(&recentExists)
	if err != nil {
		return err
	}
	if recentExists {
		return security.ErrOTPCooldown
	}

	code, err := security.GenerateOTPCode()
	if err != nil {
		return err
	}
	codeHash := security.HashOTPCode(tenant, channel, externalUserID, email, code)
	challengeID := "otp_" + operationID()
	expiresAt := now.Add(security.RequesterOTPTTL)

	_, err = h.db.Exec(ctx, `INSERT INTO requester_otp_challenges(id,tenant_id,channel,external_user_id,email,code_hash,attempts,max_attempts,expires_at,created_at)
VALUES($1,$2,$3,$4,$5,$6,0,$7,$8,$9)`,
		challengeID, tenant, channel, externalUserID, email, codeHash, security.RequesterOTPMaxAttempts, expiresAt, now)
	if err != nil {
		return err
	}
	if err := h.sendOTPEmail(ctx, tenant, email, cfg.Name, code); err != nil {
		_, _ = h.db.Exec(ctx, `DELETE FROM requester_otp_challenges WHERE id=$1`, challengeID)
		return err
	}
	return nil
}

func (h *TicketsHandler) verifyRequesterOTP(ctx context.Context, tenant, channel, externalUserID, rawEmail, code string) (string, string, error) {
	if err := security.CheckWorkspaceActive(ctx, h.db, tenant); err != nil {
		return "", "", err
	}
	email, _, ok := security.NormalizeEmail(rawEmail)
	if !ok {
		return "", "", security.ErrOTPInvalid
	}
	code = strings.TrimSpace(code)
	if len(code) != 6 {
		return "", "", security.ErrOTPInvalid
	}
	channel = strings.ToLower(strings.TrimSpace(channel))
	externalUserID = strings.TrimSpace(externalUserID)
	now := h.nowUTC()

	tx, err := h.db.Begin(ctx)
	if err != nil {
		return "", "", err
	}
	defer tx.Rollback(ctx)

	var challengeID, codeHash string
	var attempts, maxAttempts int
	var expiresAt time.Time
	err = tx.QueryRow(ctx, `SELECT id, code_hash, attempts, max_attempts, expires_at
FROM requester_otp_challenges
WHERE tenant_id=$1 AND channel=$2 AND external_user_id=$3 AND LOWER(email)=LOWER($4) AND consumed_at IS NULL
ORDER BY created_at DESC LIMIT 1
FOR UPDATE`, tenant, channel, externalUserID, email).Scan(&challengeID, &codeHash, &attempts, &maxAttempts, &expiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", security.ErrOTPInvalid
	}
	if err != nil {
		return "", "", err
	}
	if !now.Before(expiresAt) {
		return "", "", security.ErrOTPExpired
	}
	if attempts >= maxAttempts {
		return "", "", security.ErrOTPMaxAttempts
	}

	if !security.VerifyOTPCodeHash(codeHash, tenant, channel, externalUserID, email, code) {
		nextAttempts := attempts + 1
		if _, err := tx.Exec(ctx, `UPDATE requester_otp_challenges SET attempts=$2 WHERE id=$1`, challengeID, nextAttempts); err != nil {
			return "", "", err
		}
		if err := tx.Commit(ctx); err != nil {
			return "", "", err
		}
		if nextAttempts >= maxAttempts {
			return "", "", security.ErrOTPMaxAttempts
		}
		return "", "", security.ErrOTPInvalid
	}

	if _, err := tx.Exec(ctx, `UPDATE requester_otp_challenges SET consumed_at=$2 WHERE id=$1`, challengeID, now); err != nil {
		return "", "", err
	}
	profileID, err := h.upsertRequesterProfile(ctx, tx, tenant, channel, externalUserID, email, email)
	if err != nil {
		return "", "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", "", err
	}
	return profileID, email, nil
}

// BotAccessCheck implements channels.BotRequesterAccess for Telegram and MAX bots.
func (h *TicketsHandler) BotAccessCheck(ctx context.Context, sender string) (channels.BotAccessStatus, error) {
	ch := security.BotSenderChannel(sender)
	if ch == "" || h.db == nil {
		return channels.BotAccessStatus{Mode: settings.RequesterAccessInviteOnly}, nil
	}
	tenant := security.TenantID(ctx)
	if err := security.CheckWorkspaceActive(ctx, h.db, tenant); err != nil {
		if errors.Is(err, security.ErrWorkspaceSuspended) {
			return channels.BotAccessStatus{Suspended: true}, nil
		}
		return channels.BotAccessStatus{}, err
	}
	cfg, err := settings.LoadPlatform(ctx, h.db, tenant)
	if err != nil {
		return channels.BotAccessStatus{}, err
	}
	cfg.RequesterAccess.Normalize()
	status := channels.BotAccessStatus{
		Mode:           cfg.RequesterAccess.Mode,
		AllowedDomains: append([]string{}, cfg.RequesterAccess.AllowedDomains...),
	}
	// Linked workspace_members accounts are always considered verified.
	if linkedCtx, err := security.BotContext(ctx, h.db, sender); err == nil && security.RequesterID(linkedCtx) != "" {
		status.Verified = true
		return status, nil
	}
	if _, verifiedEmail, ok := h.lookupRequesterProfile(ctx, tenant, ch, sender); ok && verifiedEmail != "" {
		status.Verified = true
		status.VerifiedEmail = verifiedEmail
	}
	return status, nil
}

// BotAssetInfo resolves an active organization asset inside the bot's tenant.
func (h *TicketsHandler) BotAssetInfo(ctx context.Context, assetID string) (channels.BotAssetSummary, error) {
	tenant := security.TenantID(ctx)
	assetID = strings.TrimSpace(assetID)
	if h.db == nil || tenant == "" || assetID == "" {
		return channels.BotAssetSummary{}, pgx.ErrNoRows
	}
	var out channels.BotAssetSummary
	err := h.db.QueryRow(ctx, `SELECT a.id, a.name, a.kind, COALESCE(u.name,''), a.description
FROM organization_assets a
LEFT JOIN organization_units u ON u.tenant_id=a.tenant_id AND u.id=a.unit_id AND u.active
WHERE a.tenant_id=$1 AND a.id=$2 AND a.active`, tenant, assetID).Scan(&out.ID, &out.Name, &out.Kind, &out.UnitName, &out.Description)
	return out, err
}

func (h *TicketsHandler) BotRequestOTP(ctx context.Context, sender, email string) error {
	ch := security.BotSenderChannel(sender)
	if ch == "" {
		return security.ErrOTPInvalid
	}
	return h.requestRequesterOTP(ctx, security.TenantID(ctx), ch, sender, email)
}

func (h *TicketsHandler) BotVerifyOTP(ctx context.Context, sender, email, code string) (string, error) {
	ch := security.BotSenderChannel(sender)
	if ch == "" {
		return "", security.ErrOTPInvalid
	}
	_, verifiedEmail, err := h.verifyRequesterOTP(ctx, security.TenantID(ctx), ch, sender, email, code)
	return verifiedEmail, err
}

type resolvedAssetContext struct {
	Asset       models.TicketAsset
	Snapshot    []byte
	UnitName    string
	RoutingCode string
}

func (h *TicketsHandler) resolveActiveAssetForTenant(ctx context.Context, q rowQuerier, tenant, assetID string) (*resolvedAssetContext, error) {
	assetID = strings.TrimSpace(assetID)
	if assetID == "" || q == nil {
		return nil, nil
	}
	var a models.TicketAsset
	var unitName, routingCode string
	err := q.QueryRow(ctx, `SELECT a.id, a.name, a.kind, a.unit_id, a.description, COALESCE(u.name,''), COALESCE(u.routing_code,'')
FROM organization_assets a
LEFT JOIN organization_units u ON u.tenant_id=a.tenant_id AND u.id=a.unit_id AND u.active
WHERE a.tenant_id=$1 AND a.id=$2 AND a.active`, tenant, assetID).Scan(&a.ID, &a.Name, &a.Kind, &a.UnitID, &a.Description, &unitName, &routingCode)
	if err != nil {
		return nil, err
	}
	snap, err := json.Marshal(a)
	if err != nil {
		return nil, err
	}
	return &resolvedAssetContext{
		Asset:       a,
		Snapshot:    snap,
		UnitName:    strings.TrimSpace(unitName),
		RoutingCode: strings.TrimSpace(routingCode),
	}, nil
}

func appendAssetContextToText(rawText string, assetCtx *resolvedAssetContext) string {
	if assetCtx == nil || strings.TrimSpace(assetCtx.Asset.Name) == "" {
		return rawText
	}
	if strings.Contains(rawText, "\n\nОбъект:") {
		return rawText
	}
	line := "Объект: " + assetCtx.Asset.Name
	if assetCtx.UnitName != "" {
		line += " (" + assetCtx.UnitName + ")"
	}
	return strings.TrimSpace(rawText) + "\n\n" + line
}
