package platformadmin

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"flowops-ai/internal/cryptobox"
	"flowops-ai/internal/security"
	"golang.org/x/crypto/bcrypt"
)

const (
	SessionCookieName = "flowops_platform_session"
	CSRFCookieName    = "flowops_platform_csrf"
	CSRFHeaderName    = "X-Platform-CSRF-Token"
	SessionLifetime   = 4 * time.Hour
	MaxProvisioningDays = 365
)

var dummyPasswordHash = func() []byte {
	hash, err := bcrypt.GenerateFromPassword([]byte("platform-admin-timing-placeholder"), passwordCost)
	if err != nil {
		panic(err)
	}
	return hash
}()

// ProviderStatusFunc returns (mode, provider, model) for the AI subsystem
// without exposing credentials.
type ProviderStatusFunc func() (mode, provider, model string)

type rateWindow struct {
	started time.Time
	count   int
}

// Handler serves the isolated /platform-admin/api/... HTTP contour.
type Handler struct {
	store          Store
	cfg            Config
	providerStatus ProviderStatusFunc
	brandAssets    fs.FS
	nowFunc        func() time.Time
	mux            *http.ServeMux

	mu      sync.Mutex
	windows map[string]rateWindow
}

// NewHandler creates a Platform SuperAdmin HTTP handler.
func NewHandler(store Store, cfg Config, providerStatus ProviderStatusFunc) *Handler {
	h := &Handler{
		store:          store,
		cfg:            cfg,
		providerStatus: providerStatus,
		nowFunc:        time.Now,
		mux:            http.NewServeMux(),
		windows:        map[string]rateWindow{},
	}
	h.mux.HandleFunc("POST /platform-admin/api/login", h.handleLogin)
	h.mux.HandleFunc("POST /platform-admin/api/logout", h.requireAuth(true, h.handleLogout))
	h.mux.HandleFunc("GET /platform-admin/api/me", h.requireAuth(false, h.handleMe))
	h.mux.HandleFunc("GET /platform-admin/api/workspaces", h.requireAuth(false, h.handleListWorkspaces))
	h.mux.HandleFunc("PATCH /platform-admin/api/workspaces/{tenant_id}", h.requireAuth(true, h.handlePatchWorkspace))
	h.mux.HandleFunc("GET /platform-admin/api/provisioning-keys", h.requireAuth(false, h.handleListProvisioningKeys))
	h.mux.HandleFunc("POST /platform-admin/api/provisioning-keys", h.requireAuth(true, h.handleCreateProvisioningKey))
	h.mux.HandleFunc("DELETE /platform-admin/api/provisioning-keys/{id}", h.requireAuth(true, h.handleDeleteProvisioningKey))
	h.mux.HandleFunc("GET /platform-admin/api/audit", h.requireAuth(false, h.handleListAudit))
	h.mux.HandleFunc("GET /platform-admin/api/health", h.requireAuth(false, h.handleHealth))
	return h
}

// ServeHTTP enforces FLOWOPS_SUPERADMIN_ENABLED and CIDR network isolation
// BEFORE routing. Disallowed or disabled requests receive an opaque 404 Not Found.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !h.cfg.Enabled {
		http.NotFound(w, r)
		return
	}
	ip := security.RequestClientIP(r)
	if !h.cfg.IPAllowed(ip) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")

	// Serve embedded SuperAdmin UI & CIDR-gated assets under /platform-admin
	// and /platform-admin/assets/...; API routes live under /platform-admin/api/.
	if strings.HasPrefix(r.URL.Path, "/platform-admin/api/") {
		h.mux.ServeHTTP(w, r)
		return
	}
	h.serveUI(w, r)
}

func (h *Handler) now() time.Time {
	if h.nowFunc != nil {
		return h.nowFunc()
	}
	return time.Now()
}

type authedHandler func(w http.ResponseWriter, r *http.Request, admin Admin, sess Session)

func (h *Handler) requireAuth(mutating bool, next authedHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Completely isolated from tenant auth: never inspect flowops_session,
		// flowops_csrf, or Authorization: Bearer.
		cookie, err := r.Cookie(SessionCookieName)
		if err != nil || strings.TrimSpace(cookie.Value) == "" {
			writeJSONError(w, http.StatusUnauthorized, "Требуется авторизация суперадминистратора")
			return
		}
		admin, sess, err := h.store.LookupSession(r.Context(), digest(cookie.Value))
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				clearPlatformCookies(w, r)
				writeJSONError(w, http.StatusUnauthorized, "Сессия суперадминистратора недействительна или истекла")
				return
			}
			writeJSONError(w, http.StatusServiceUnavailable, "Сервис авторизации суперадминистратора недоступен")
			return
		}
		if mutating && !validPlatformCSRF(r, sess.CSRFHash) {
			writeJSONError(w, http.StatusForbidden, "Проверка CSRF-токена суперадминистратора не пройдена")
			return
		}
		next(w, r, admin, sess)
	}
}

func (h *Handler) handleLogin(w http.ResponseWriter, r *http.Request) {
	ip := security.RequestClientIP(r)
	ua := truncateString(strings.TrimSpace(r.UserAgent()), 256)
	if !h.allowLoginKey("ip:" + ip) {
		h.recordAudit(r, AuditEntry{
			EventType: "LOGIN_RATE_LIMITED",
			IP:        ip,
			Details:   map[string]any{"scope": "ip", "user_agent": ua},
		})
		writeJSONError(w, http.StatusTooManyRequests, "Слишком много попыток входа. Повторите через минуту")
		return
	}
	var input struct {
		Email    string `json:"email"`
		Password string `json:"password"`
		TOTPCode string `json:"totp_code"`
	}
	if !decodeStrictJSON(w, r, 4096, &input) {
		return
	}

	email, ok := NormalizeEmail(input.Email)
	if email != "" && !h.allowLoginKey("email:"+email) {
		h.recordAudit(r, AuditEntry{
			EventType:  "LOGIN_RATE_LIMITED",
			AdminEmail: email,
			IP:         ip,
			Details:    map[string]any{"scope": "email", "user_agent": ua},
		})
		writeJSONError(w, http.StatusTooManyRequests, "Слишком много попыток входа. Повторите через минуту")
		return
	}
	if !ok || strings.TrimSpace(input.Password) == "" || len(input.Password) > 72 {
		_ = bcrypt.CompareHashAndPassword(dummyPasswordHash, []byte(input.Password))
		h.recordAudit(r, AuditEntry{
			EventType:  "LOGIN_FAILED",
			AdminEmail: email,
			IP:         ip,
			Details:    map[string]any{"reason": "invalid_input"},
		})
		writeJSONError(w, http.StatusUnauthorized, "Неверные учётные данные или код 2FA")
		return
	}

	rec, err := h.store.GetAdminByEmail(r.Context(), email)
	if err != nil {
		_ = bcrypt.CompareHashAndPassword(dummyPasswordHash, []byte(input.Password))
		if errors.Is(err, ErrNotFound) {
			h.recordAudit(r, AuditEntry{
				EventType:  "LOGIN_FAILED",
				AdminEmail: email,
				IP:         ip,
				Details:    map[string]any{"reason": "unknown_admin"},
			})
			writeJSONError(w, http.StatusUnauthorized, "Неверные учётные данные или код 2FA")
			return
		}
		writeJSONError(w, http.StatusServiceUnavailable, "Сервис авторизации недоступен")
		return
	}

	passwordOK := bcrypt.CompareHashAndPassword([]byte(rec.PasswordHash), []byte(input.Password)) == nil
	if !passwordOK || !rec.IsActive || !rec.TOTPEnabled || strings.TrimSpace(rec.TOTPSecretCiphertext) == "" {
		reason := "bad_password"
		if passwordOK && !rec.IsActive {
			reason = "admin_disabled"
		} else if passwordOK && !rec.TOTPEnabled {
			reason = "totp_not_enabled"
		}
		h.recordAudit(r, AuditEntry{
			EventType:  "LOGIN_FAILED",
			AdminID:    rec.ID,
			AdminEmail: rec.Email,
			IP:         ip,
			Details:    map[string]any{"reason": reason},
		})
		writeJSONError(w, http.StatusUnauthorized, "Неверные учётные данные или код 2FA")
		return
	}

	totpSecret, err := cryptobox.OpenMaster(totpAAD(rec.ID), rec.TOTPSecretCiphertext)
	if err != nil {
		h.recordAudit(r, AuditEntry{
			EventType:  "LOGIN_FAILED",
			AdminID:    rec.ID,
			AdminEmail: rec.Email,
			IP:         ip,
			Details:    map[string]any{"reason": "totp_decrypt_error"},
		})
		writeJSONError(w, http.StatusServiceUnavailable, "Не удалось проверить 2FA (проверьте FLOWOPS_MASTER_SECRET_KEY)")
		return
	}
	if !cryptobox.VerifyTOTP(totpSecret, input.TOTPCode, h.now()) {
		h.recordAudit(r, AuditEntry{
			EventType:  "LOGIN_FAILED",
			AdminID:    rec.ID,
			AdminEmail: rec.Email,
			IP:         ip,
			Details:    map[string]any{"reason": "invalid_totp"},
		})
		writeJSONError(w, http.StatusUnauthorized, "Неверные учётные данные или код 2FA")
		return
	}

	sessionToken, err := randomSecret(32)
	if err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, "Не удалось создать сессию")
		return
	}
	csrfToken, err := randomSecret(32)
	if err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, "Не удалось создать CSRF-токен")
		return
	}
	expiresAt := h.now().UTC().Add(SessionLifetime)
	sess := Session{
		TokenHash:   digest(sessionToken),
		CSRFHash:    digest(csrfToken),
		AdminID:     rec.ID,
		AuthVersion: rec.AuthVersion,
		ExpiresAt:   expiresAt,
		IP:          ip,
		UserAgent:   ua,
	}
	if err := h.store.CreateSession(r.Context(), sess); err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, "Не удалось сохранить сессию")
		return
	}

	setPlatformCookies(w, r, sessionToken, csrfToken)
	h.recordAudit(r, AuditEntry{
		EventType:  "LOGIN_SUCCESS",
		AdminID:    rec.ID,
		AdminEmail: rec.Email,
		IP:         ip,
		Details:    map[string]any{"user_agent": ua},
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"admin":      rec.Admin,
		"csrf_token": csrfToken,
		"expires_at": expiresAt,
	})
}

func (h *Handler) handleLogout(w http.ResponseWriter, r *http.Request, admin Admin, sess Session) {
	_ = h.store.DeleteSession(r.Context(), sess.TokenHash)
	clearPlatformCookies(w, r)
	h.recordAudit(r, AuditEntry{
		EventType:  "LOGOUT",
		AdminID:    admin.ID,
		AdminEmail: admin.Email,
		IP:         security.RequestClientIP(r),
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (h *Handler) handleMe(w http.ResponseWriter, _ *http.Request, admin Admin, sess Session) {
	writeJSON(w, http.StatusOK, map[string]any{
		"admin":      admin,
		"expires_at": sess.ExpiresAt,
	})
}

func (h *Handler) handleListWorkspaces(w http.ResponseWriter, r *http.Request, _ Admin, _ Session) {
	items, err := h.store.ListWorkspaces(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, "Не удалось загрузить список организаций")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"workspaces": items,
		"count":      len(items),
	})
}

func (h *Handler) handlePatchWorkspace(w http.ResponseWriter, r *http.Request, admin Admin, _ Session) {
	tenantID := strings.TrimSpace(r.PathValue("tenant_id"))
	if tenantID == "" || len(tenantID) > 128 {
		writeJSONError(w, http.StatusBadRequest, "Некорректный идентификатор организации")
		return
	}
	var rawBody map[string]json.RawMessage
	if !decodeStrictJSON(w, r, 8192, &rawBody) {
		return
	}
	allowedFields := map[string]bool{
		"status":             true,
		"pilot_stage":        true,
		"daily_ai_limit":     true,
		"monthly_budget_rub": true,
		"pilot_started_at":   true,
		"pilot_ends_at":      true,
	}
	for k := range rawBody {
		if !allowedFields[k] {
			writeJSONError(w, http.StatusBadRequest, "Недопустимое поле обновления: "+k)
			return
		}
	}
	if len(rawBody) == 0 {
		writeJSONError(w, http.StatusBadRequest, "Укажите хотя бы одно поле для обновления")
		return
	}

	var patch WorkspacePatch
	changed := map[string]any{}
	if v, ok := rawBody["status"]; ok {
		var s string
		if err := json.Unmarshal(v, &s); err != nil || !ValidWorkspaceStatus(s) {
			writeJSONError(w, http.StatusBadRequest, "status должен быть active, pilot или suspended")
			return
		}
		patch.Status = &s
		changed["status"] = s
	}
	if v, ok := rawBody["pilot_stage"]; ok {
		var s string
		if err := json.Unmarshal(v, &s); err != nil || !ValidPilotStage(s) {
			writeJSONError(w, http.StatusBadRequest, "pilot_stage должен быть audit, shadow, active или paused")
			return
		}
		patch.PilotStage = &s
		changed["pilot_stage"] = s
	}
	if v, ok := rawBody["daily_ai_limit"]; ok {
		var n int
		if err := json.Unmarshal(v, &n); err != nil || n < 0 || n > 100000 {
			writeJSONError(w, http.StatusBadRequest, "daily_ai_limit должен быть в диапазоне 0..100000")
			return
		}
		patch.DailyAILimit = &n
		changed["daily_ai_limit"] = n
	}
	if v, ok := rawBody["monthly_budget_rub"]; ok {
		var n int64
		if err := json.Unmarshal(v, &n); err != nil || n < 0 || n > 1_000_000_000 {
			writeJSONError(w, http.StatusBadRequest, "monthly_budget_rub должен быть неотрицательным")
			return
		}
		patch.MonthlyBudgetRub = &n
		changed["monthly_budget_rub"] = n
	}
	if v, ok := rawBody["pilot_started_at"]; ok {
		if strings.TrimSpace(string(v)) == "null" {
			patch.ClearPilotStartedAt = true
			changed["pilot_started_at"] = nil
		} else {
			var s string
			if err := json.Unmarshal(v, &s); err != nil {
				writeJSONError(w, http.StatusBadRequest, "pilot_started_at должен быть датой RFC3339 или null")
				return
			}
			parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(s))
			if err != nil {
				writeJSONError(w, http.StatusBadRequest, "pilot_started_at должен быть датой RFC3339")
				return
			}
			t := parsed.UTC()
			patch.PilotStartedAt = &t
			changed["pilot_started_at"] = t.Format(time.RFC3339)
		}
	}
	if v, ok := rawBody["pilot_ends_at"]; ok {
		if strings.TrimSpace(string(v)) == "null" {
			patch.ClearPilotEndsAt = true
			changed["pilot_ends_at"] = nil
		} else {
			var s string
			if err := json.Unmarshal(v, &s); err != nil {
				writeJSONError(w, http.StatusBadRequest, "pilot_ends_at должен быть датой RFC3339 или null")
				return
			}
			parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(s))
			if err != nil {
				writeJSONError(w, http.StatusBadRequest, "pilot_ends_at должен быть датой RFC3339")
				return
			}
			t := parsed.UTC()
			patch.PilotEndsAt = &t
			changed["pilot_ends_at"] = t.Format(time.RFC3339)
		}
	}

	updated, err := h.store.UpdateWorkspace(r.Context(), tenantID, patch)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			writeJSONError(w, http.StatusNotFound, "Организация не найдена")
			return
		}
		writeJSONError(w, http.StatusServiceUnavailable, "Не удалось обновить параметры организации")
		return
	}

	h.recordAudit(r, AuditEntry{
		EventType:  "WORKSPACE_UPDATED",
		AdminID:    admin.ID,
		AdminEmail: admin.Email,
		TargetType: "workspace",
		TargetID:   tenantID,
		IP:         security.RequestClientIP(r),
		Details:    changed,
	})
	writeJSON(w, http.StatusOK, map[string]any{"workspace": updated})
}

func (h *Handler) handleListProvisioningKeys(w http.ResponseWriter, r *http.Request, _ Admin, _ Session) {
	items, err := h.store.ListProvisioningKeys(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, "Не удалось загрузить ключи активации")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"keys":  items,
		"count": len(items),
	})
}

func (h *Handler) handleCreateProvisioningKey(w http.ResponseWriter, r *http.Request, admin Admin, _ Session) {
	var input struct {
		OrgNameHint      string `json:"org_name_hint"`
		OrganizationType string `json:"organization_type"`
		PilotStage       string `json:"pilot_stage"`
		DailyAILimit     *int   `json:"daily_ai_limit"`
		MonthlyBudgetRub *int64 `json:"monthly_budget_rub"`
		ExpiresInHours   *int   `json:"expires_in_hours"`
		ExpiresAt        string `json:"expires_at"`
	}
	if !decodeStrictJSON(w, r, 8192, &input) {
		return
	}

	orgHint := strings.TrimSpace(input.OrgNameHint)
	if len([]rune(orgHint)) > 160 {
		writeJSONError(w, http.StatusBadRequest, "org_name_hint не должен превышать 160 символов")
		return
	}
	orgType := strings.TrimSpace(input.OrganizationType)
	if orgType == "" {
		orgType = "education"
	}
	if !ValidOrganizationType(orgType) {
		writeJSONError(w, http.StatusBadRequest, "Неизвестный organization_type")
		return
	}
	pilotStage := strings.TrimSpace(input.PilotStage)
	if pilotStage == "" {
		pilotStage = "active"
	}
	if !ValidPilotStage(pilotStage) {
		writeJSONError(w, http.StatusBadRequest, "pilot_stage должен быть audit, shadow, active или paused")
		return
	}
	dailyLimit := 200
	if input.DailyAILimit != nil {
		if *input.DailyAILimit < 0 || *input.DailyAILimit > 100000 {
			writeJSONError(w, http.StatusBadRequest, "daily_ai_limit должен быть в диапазоне 0..100000")
			return
		}
		dailyLimit = *input.DailyAILimit
	}
	budget := int64(0)
	if input.MonthlyBudgetRub != nil {
		if *input.MonthlyBudgetRub < 0 || *input.MonthlyBudgetRub > 1_000_000_000 {
			writeJSONError(w, http.StatusBadRequest, "monthly_budget_rub должен быть неотрицательным")
			return
		}
		budget = *input.MonthlyBudgetRub
	}

	now := h.now().UTC()
	var expiresAt time.Time
	switch {
	case strings.TrimSpace(input.ExpiresAt) != "":
		parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(input.ExpiresAt))
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "expires_at должен быть в формате RFC3339")
			return
		}
		expiresAt = parsed.UTC()
	case input.ExpiresInHours != nil:
		if *input.ExpiresInHours < 1 || *input.ExpiresInHours > MaxProvisioningDays*24 {
			writeJSONError(w, http.StatusBadRequest, "expires_in_hours должен быть от 1 до 8760")
			return
		}
		expiresAt = now.Add(time.Duration(*input.ExpiresInHours) * time.Hour)
	default:
		expiresAt = now.Add(7 * 24 * time.Hour)
	}
	if !expiresAt.After(now) || expiresAt.After(now.Add(MaxProvisioningDays*24*time.Hour)) {
		writeJSONError(w, http.StatusBadRequest, "Срок действия ключа должен быть в будущем и не превышать 365 дней")
		return
	}

	idBytes := make([]byte, 12)
	if _, err := rand.Read(idBytes); err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, "Не удалось сгенерировать идентификатор ключа")
		return
	}
	keySecret, err := randomSecret(32)
	if err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, "Не удалось сгенерировать ключ активации")
		return
	}
	rawKey := "flwp_" + keySecret
	keyID := "pk_" + hex.EncodeToString(idBytes)

	created, err := h.store.CreateProvisioningKey(r.Context(), CreateProvisioningKeyInput{
		ID:               keyID,
		KeyPrefix:        rawKey[:12],
		KeyHash:          digest(rawKey),
		OrgNameHint:      orgHint,
		OrganizationType: orgType,
		PilotStage:       pilotStage,
		DailyAILimit:     dailyLimit,
		MonthlyBudgetRub: budget,
		ExpiresAt:        expiresAt,
		CreatedBy:        admin.Email,
	})
	if err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, "Не удалось сохранить ключ активации")
		return
	}

	h.recordAudit(r, AuditEntry{
		EventType:  "PROVISIONING_KEY_CREATED",
		AdminID:    admin.ID,
		AdminEmail: admin.Email,
		TargetType: "provisioning_key",
		TargetID:   created.ID,
		IP:         security.RequestClientIP(r),
		Details: map[string]any{
			"key_prefix":         created.KeyPrefix,
			"organization_type":  created.OrganizationType,
			"pilot_stage":        created.PilotStage,
			"daily_ai_limit":     created.DailyAILimit,
			"monthly_budget_rub": created.MonthlyBudgetRub,
			"expires_at":         created.ExpiresAt.Format(time.RFC3339),
		},
	})
	// Raw key is returned ONCE on creation and is never retrievable again.
	writeJSON(w, http.StatusCreated, map[string]any{
		"key":     created,
		"raw_key": rawKey,
	})
}

func (h *Handler) handleDeleteProvisioningKey(w http.ResponseWriter, r *http.Request, admin Admin, _ Session) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" || len(id) > 128 {
		writeJSONError(w, http.StatusBadRequest, "Некорректный идентификатор ключа")
		return
	}
	revoked, err := h.store.RevokeProvisioningKey(r.Context(), id)
	if err != nil {
		switch {
		case errors.Is(err, ErrNotFound):
			writeJSONError(w, http.StatusNotFound, "Ключ активации не найден")
		case errors.Is(err, ErrAlreadyUsed):
			writeJSONError(w, http.StatusConflict, "Нельзя отозвать уже использованный ключ активации")
		case errors.Is(err, ErrAlreadyRevoked):
			writeJSONError(w, http.StatusConflict, "Ключ активации уже отозван")
		default:
			writeJSONError(w, http.StatusServiceUnavailable, "Не удалось отозвать ключ активации")
		}
		return
	}

	h.recordAudit(r, AuditEntry{
		EventType:  "PROVISIONING_KEY_REVOKED",
		AdminID:    admin.ID,
		AdminEmail: admin.Email,
		TargetType: "provisioning_key",
		TargetID:   revoked.ID,
		IP:         security.RequestClientIP(r),
		Details:    map[string]any{"key_prefix": revoked.KeyPrefix},
	})
	writeJSON(w, http.StatusOK, map[string]any{"key": revoked})
}

func (h *Handler) handleListAudit(w http.ResponseWriter, r *http.Request, _ Admin, _ Session) {
	limit := 50
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 200 {
			writeJSONError(w, http.StatusBadRequest, "limit должен быть в диапазоне 1..200")
			return
		}
		limit = parsed
	}
	entries, err := h.store.ListAudit(r.Context(), limit)
	if err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, "Не удалось загрузить журнал аудита")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"entries": entries,
		"count":   len(entries),
	})
}

func (h *Handler) handleHealth(w http.ResponseWriter, r *http.Request, _ Admin, _ Session) {
	healthData, dbErr := h.store.Health(r.Context())
	aiMode, aiProvider, aiModel := "heuristic", "Local Heuristic", "heuristic"
	if h.providerStatus != nil {
		aiMode, aiProvider, aiModel = h.providerStatus()
	}
	status := http.StatusOK
	overall := "ok"
	if dbErr != nil || healthData.DBStatus != "ok" {
		status = http.StatusServiceUnavailable
		overall = "degraded"
	}
	if healthData.Channels.RecentErrors == nil {
		healthData.Channels.RecentErrors = []ChannelErrorSummary{}
	}
	writeJSON(w, status, map[string]any{
		"status": overall,
		"database": map[string]any{
			"status":     healthData.DBStatus,
			"latency_ms": healthData.DBLatencyMS,
		},
		"ai_provider": map[string]any{
			"mode":       aiMode,
			"provider":   aiProvider,
			"model":      aiModel,
			"configured": aiMode == "llm",
		},
		"ticket_deliveries": healthData.Deliveries,
		"channels":          healthData.Channels,
		"checked_at":        h.now().UTC(),
	})
}

func (h *Handler) allowLoginKey(key string) bool {
	now := h.now()
	h.mu.Lock()
	defer h.mu.Unlock()
	for k, w := range h.windows {
		if now.Sub(w.started) > time.Minute {
			delete(h.windows, k)
		}
	}
	w, ok := h.windows[key]
	if !ok {
		if len(h.windows) >= 10000 {
			oldestKey := ""
			var oldestTime time.Time
			for k, candidate := range h.windows {
				if oldestKey == "" || candidate.started.Before(oldestTime) {
					oldestKey = k
					oldestTime = candidate.started
				}
			}
			if oldestKey != "" {
				delete(h.windows, oldestKey)
			}
		}
		w = rateWindow{started: now}
	}
	if w.count >= 10 {
		return false
	}
	w.count++
	h.windows[key] = w
	return true
}

func (h *Handler) recordAudit(r *http.Request, entry AuditEntry) {
	if h.store == nil {
		return
	}
	_ = h.store.RecordAudit(r.Context(), entry)
}

func sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	parsed, err := url.Parse(origin)
	return err == nil && (parsed.Scheme == "https" || parsed.Scheme == "http") && strings.EqualFold(parsed.Host, r.Host) && parsed.User == nil
}

func validPlatformCSRF(r *http.Request, expectedHash string) bool {
	if !sameOrigin(r) {
		return false
	}
	cookie, err := r.Cookie(CSRFCookieName)
	if err != nil || strings.TrimSpace(cookie.Value) == "" {
		return false
	}
	header := strings.TrimSpace(r.Header.Get(CSRFHeaderName))
	if header == "" {
		header = strings.TrimSpace(r.Header.Get("X-CSRF-Token"))
	}
	if header == "" {
		return false
	}
	if subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(header)) != 1 {
		return false
	}
	actualHash := digest(header)
	return subtle.ConstantTimeCompare([]byte(actualHash), []byte(expectedHash)) == 1
}

func decodeStrictJSON(w http.ResponseWriter, r *http.Request, maxBytes int64, target any) bool {
	if !sameOrigin(r) {
		writeJSONError(w, http.StatusForbidden, "Недопустимый источник запроса")
		return false
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		writeJSONError(w, http.StatusUnsupportedMediaType, "Ожидается Content-Type: application/json")
		return false
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(target); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Некорректное тело JSON")
		return false
	}
	if dec.Decode(new(any)) != io.EOF {
		writeJSONError(w, http.StatusBadRequest, "Ожидается один JSON-объект")
		return false
	}
	return true
}

func cookieSecure(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	if parseEnvBool(os.Getenv("FLOWOPS_COOKIE_SECURE")) {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https") &&
		strings.TrimSpace(os.Getenv("FLOWOPS_TRUSTED_PROXIES")) != ""
}

func setPlatformCookies(w http.ResponseWriter, r *http.Request, sessionToken, csrfToken string) {
	secure := cookieSecure(r)
	maxAge := int(SessionLifetime.Seconds())
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    sessionToken,
		Path:     "/platform-admin",
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   maxAge,
	})
	http.SetCookie(w, &http.Cookie{
		Name:     CSRFCookieName,
		Value:    csrfToken,
		Path:     "/platform-admin",
		HttpOnly: false,
		Secure:   secure,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   maxAge,
	})
}

func clearPlatformCookies(w http.ResponseWriter, r *http.Request) {
	secure := cookieSecure(r)
	for _, name := range []string{SessionCookieName, CSRFCookieName} {
		http.SetCookie(w, &http.Cookie{
			Name:     name,
			Value:    "",
			Path:     "/platform-admin",
			HttpOnly: name == SessionCookieName,
			Secure:   secure,
			SameSite: http.SameSiteStrictMode,
			MaxAge:   -1,
		})
	}
}

func digest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func randomSecret(numBytes int) (string, error) {
	buf := make([]byte, numBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func truncateString(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen]
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeJSONError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}
