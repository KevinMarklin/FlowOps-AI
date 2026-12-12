package security

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flowops-ai/internal/settings"
	"github.com/jackc/pgx/v5"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

type tenantContextKey struct{}
type operatorAuthContextKey struct{}

func TenantID(ctx context.Context) string {
	if tenant, ok := ctx.Value(tenantContextKey{}).(string); ok && tenant != "" {
		return tenant
	}
	return "default"
}

// WithTenantID binds background work to the workspace that owns its source.
func WithTenantID(ctx context.Context, tenant string) context.Context {
	if strings.TrimSpace(tenant) == "" {
		tenant = "default"
	}
	return context.WithValue(ctx, tenantContextKey{}, tenant)
}
func IsOperatorAuthenticated(ctx context.Context) bool {
	value, _ := ctx.Value(operatorAuthContextKey{}).(bool)
	return value
}

// ProtectOperatorTenants authenticates each operator token against the stored
// SHA-256 workspace hash and attaches its tenant identity to the request.
func ProtectOperatorTenants(next http.Handler, db *pgxpool.Pool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		if r.Method == http.MethodGet && (path == "/api/health" || path == "/api/v1/demo/accounts") {
			next.ServeHTTP(w, r)
			return
		}
		if strings.HasPrefix(path, "/api/v1/public/") && (r.Method == http.MethodGet || r.Method == http.MethodPost) {
			next.ServeHTTP(w, r)
			return
		}
		if r.Method == http.MethodPost && (strings.HasPrefix(path, "/api/v1/webhooks/telegram/") || strings.HasPrefix(path, "/api/v1/webhooks/max/")) {
			next.ServeHTTP(w, r)
			return
		}
		if r.Method == http.MethodPost && (path == "/api/v1/auth/login" || path == "/api/v1/auth/activate" || path == "/api/v1/auth/logout" || path == "/api/v1/demo/switch") {
			next.ServeHTTP(w, r)
			return
		}
		if !strings.HasPrefix(path, "/api/") || path == "/api/v1/workspaces" && r.Method == http.MethodPost ||
			path == "/api/v1/widget/config" && r.Method == http.MethodOptions ||
			path == "/api/v1/ingest" && (r.Method == http.MethodPost || r.Method == http.MethodOptions) ||
			isTicketFeedbackPath(path) && r.Method == http.MethodOptions {
			next.ServeHTTP(w, r)
			return
		}
		value, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || value == "" {
			if r.Header.Get("Authorization") == "" {
				p, csrfHash, err := cookiePrincipal(r, db)
				if err == nil {
					// A shared browser cookie may have been replaced by another tab.
					// The member ID is a consistency guard, never an authorization credential.
					if expected := r.Header.Get("X-FlowOps-Member"); expected != "" && expected != p.ID {
						roleJSON(w, http.StatusConflict, map[string]string{"code": "session_changed", "error": "В другой вкладке выполнен вход в другой аккаунт. Войдите заново."})
						return
					}
					if !validSessionWrite(r, csrfHash) {
						ingestError(w, 403, "Проверка безопасности сеанса не пройдена. Обновите страницу.")
						return
					}
					if wsErr := CheckWorkspaceActive(r.Context(), db, p.TenantID); wsErr != nil {
						if errors.Is(wsErr, ErrWorkspaceSuspended) {
							writeSuspendedError(w, "")
							return
						}
						ingestError(w, 503, "Сервис авторизации недоступен")
						return
					}
					if !authorizePrincipal(w, r, db, &p) {
						return
					}
					w.Header().Set("Cache-Control", "no-store")
					next.ServeHTTP(w, r.WithContext(WithPrincipal(r.Context(), p)))
					return
				}
				if !errors.Is(err, pgx.ErrNoRows) {
					ingestError(w, 503, "Сервис авторизации недоступен")
					return
				}
				clearSessionCookies(w, r)
			}
			operatorUnauthorized(w)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		hash := sha256.Sum256([]byte(value))
		p, err := LookupPrincipal(r.Context(), db, value)
		if err == nil {
			if wsErr := CheckWorkspaceActive(r.Context(), db, p.TenantID); wsErr != nil {
				if errors.Is(wsErr, ErrWorkspaceSuspended) {
					writeSuspendedError(w, "")
					return
				}
				ingestError(w, 503, "Сервис авторизации недоступен")
				return
			}
			if !authorizePrincipal(w, r, db, &p) {
				return
			}
			next.ServeHTTP(w, r.WithContext(WithPrincipal(r.Context(), p)))
			return
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			ingestError(w, 503, "Сервис авторизации недоступен")
			return
		}
		// External ingest/widget API keys and FLOWOPS_INGEST_TOKEN on ticket feedback
		// are validated downstream by ProtectIngestWithKeys.
		if r.Method == http.MethodPost && isTicketFeedbackPath(path) {
			next.ServeHTTP(w, r)
			return
		}
		var tenant string
		hashText := hex.EncodeToString(hash[:])
		if path == "/api/v1/widget/config" && r.Method == http.MethodGet {
			origin := strings.TrimSpace(r.Header.Get("Origin"))
			if origin != "" {
				if db.QueryRow(r.Context(), `SELECT tenant_id FROM api_keys WHERE key_hash=$1 AND scope='widget' AND allowed_origin=$2 AND is_active=TRUE`, hashText, origin).Scan(&tenant) == nil {
					next.ServeHTTP(w, r.WithContext(WithTenantID(r.Context(), tenant)))
					return
				}
			} else {
				for _, candidate := range sameOriginWidgetCandidates(r) {
					if db.QueryRow(r.Context(), `SELECT tenant_id FROM api_keys WHERE key_hash=$1 AND scope='widget' AND allowed_origin=$2 AND is_active=TRUE`, hashText, candidate).Scan(&tenant) == nil {
						next.ServeHTTP(w, r.WithContext(WithTenantID(r.Context(), tenant)))
						return
					}
				}
			}
		}
		operatorUnauthorized(w)
	})
}

func isTicketFeedbackPath(path string) bool {
	if !strings.HasPrefix(path, "/api/tickets/") || !strings.HasSuffix(path, "/feedback") {
		return false
	}
	parts := strings.Split(strings.TrimPrefix(path, "/api/tickets/"), "/")
	if len(parts) != 2 || parts[1] != "feedback" {
		return false
	}
	id, err := strconv.Atoi(parts[0])
	return err == nil && id > 0
}

func canonicalHostOrigin(scheme, host string) string {
	scheme = strings.ToLower(strings.TrimSpace(scheme))
	host = strings.TrimSpace(host)
	if (scheme != "http" && scheme != "https") || host == "" {
		return ""
	}
	u, err := url.Parse(scheme + "://" + host)
	if err != nil || u.Hostname() == "" || u.User != nil {
		return ""
	}
	h := strings.ToLower(u.Hostname())
	port := u.Port()
	if port != "" && !((scheme == "https" && port == "443") || (scheme == "http" && port == "80")) {
		h = net.JoinHostPort(h, port)
	} else if strings.Contains(h, ":") {
		h = "[" + h + "]"
	}
	return scheme + "://" + h
}

func sameOriginWidgetCandidates(r *http.Request) []string {
	if ref := strings.TrimSpace(r.Header.Get("Referer")); ref != "" {
		parsed, err := url.Parse(ref)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.User != nil || !strings.EqualFold(parsed.Host, r.Host) {
			return nil
		}
		if origin := canonicalHostOrigin(parsed.Scheme, parsed.Host); origin != "" {
			return []string{origin}
		}
		return nil
	}
	if strings.TrimSpace(r.Host) == "" {
		return nil
	}
	schemes := []string{"http", "https"}
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		schemes = []string{"https", "http"}
	}
	candidates := make([]string, 0, 2)
	for _, scheme := range schemes {
		if origin := canonicalHostOrigin(scheme, r.Host); origin != "" {
			candidates = append(candidates, origin)
		}
	}
	return candidates
}

func operatorUnauthorized(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("WWW-Authenticate", "Bearer")
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = w.Write([]byte(`{"error":"Operator authorization required"}`))
}

type WorkspaceHandler struct {
	db             *pgxpool.Pool
	creationStore  WorkspaceCreationStore
	activeChannels func(context.Context, string) []string
	mu             sync.Mutex
	windows        map[string]workspaceRateWindow
}
type workspaceRateWindow struct {
	started time.Time
	count   int
}

func NewWorkspaceHandler(db *pgxpool.Pool) *WorkspaceHandler {
	return &WorkspaceHandler{db: db, windows: make(map[string]workspaceRateWindow)}
}

// WithCreationStore overrides workspace creation persistence (intended for tests).
func (h *WorkspaceHandler) WithCreationStore(store WorkspaceCreationStore) *WorkspaceHandler {
	h.creationStore = store
	return h
}

func (h *WorkspaceHandler) WithActiveChannels(loader func(context.Context, string) []string) *WorkspaceHandler {
	h.activeChannels = loader
	return h
}

func (h *WorkspaceHandler) tenantActiveChannels(ctx context.Context, tenant string) []string {
	enabled := map[string]bool{"Web": true}
	if h.activeChannels != nil {
		for _, ch := range h.activeChannels(ctx, tenant) {
			switch strings.ToLower(strings.TrimSpace(ch)) {
			case "web":
				enabled["Web"] = true
			case "telegram":
				enabled["Telegram"] = true
			case "max":
				enabled["MAX"] = true
			case "email":
				enabled["Email"] = true
			}
		}
	}
	if h.db != nil {
		var configRaw, metadataRaw []byte
		if h.db.QueryRow(ctx, `SELECT channel_config,channel_metadata FROM app_settings WHERE tenant_id=$1 AND id=TRUE`, tenant).Scan(&configRaw, &metadataRaw) == nil {
			values := map[string]string{}
			if len(configRaw) > 0 {
				_ = json.Unmarshal(configRaw, &values)
				values = OpenChannelConfig(tenant, values)
			}
			if strings.TrimSpace(values["telegram_token"]) != "" {
				enabled["Telegram"] = true
			}
			if strings.TrimSpace(values["max_token"]) != "" {
				enabled["MAX"] = true
			}
			if strings.TrimSpace(values["mail_user"]) != "" && strings.TrimSpace(values["mail_imap_host"]) != "" && strings.TrimSpace(values["mail_smtp_host"]) != "" {
				enabled["Email"] = true
			}
			metadata := map[string]map[string]string{}
			if len(metadataRaw) > 0 && json.Unmarshal(metadataRaw, &metadata) == nil {
				for key, label := range map[string]string{"telegram": "Telegram", "max": "MAX", "email": "Email"} {
					if m, ok := metadata[key]; ok {
						st := strings.ToLower(strings.TrimSpace(m["status"]))
						if st == "connected" || st == "warning" {
							enabled[label] = true
						}
					}
				}
			}
		}
	}
	out := []string{"Web"}
	for _, label := range []string{"Telegram", "MAX", "Email"} {
		if enabled[label] {
			out = append(out, label)
		}
	}
	return out
}

func (h *WorkspaceHandler) Me(w http.ResponseWriter, r *http.Request) {
	tenant := TenantID(r.Context())
	var name, organizationType string
	var snapshot []byte
	if err := h.db.QueryRow(r.Context(), `SELECT name,organization_type,template_snapshot FROM workspaces WHERE tenant_id=$1`, tenant).Scan(&name, &organizationType, &snapshot); err != nil {
		http.Error(w, `{"error":"workspace not found"}`, http.StatusUnauthorized)
		return
	}
	organization, _ := settings.Organization(organizationType)
	if len(snapshot) > 2 {
		if err := json.Unmarshal(snapshot, &organization); err != nil {
			ingestError(w, 500, "Не удалось прочитать шаблон организации")
			return
		}
	}
	config, err := settings.LoadBuilderConfig(r.Context(), func(ctx context.Context) ([]byte, error) {
		var raw []byte
		err := h.db.QueryRow(ctx, `SELECT builder_config FROM app_settings WHERE tenant_id=$1 AND id=TRUE`, tenant).Scan(&raw)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return raw, err
	})
	if err != nil {
		ingestError(w, 500, "Не удалось загрузить настройки организации")
		return
	}
	activeChannels := h.tenantActiveChannels(r.Context(), tenant)
	if p, ok := CurrentPrincipal(r.Context()); ok && p.Role != "admin" {
		roleJSON(w, 200, map[string]any{"tenant_id": tenant, "name": name, "organization": organization, "departments": config.Departments, "active_channels": activeChannels, "user": p})
		return
	}
	var tickets, kb int
	_ = h.db.QueryRow(r.Context(), `SELECT COUNT(*) FROM tickets WHERE tenant_id=$1`, tenant).Scan(&tickets)
	entries, _ := os.ReadDir(filepath.Join("knowledge_base", tenant))
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(strings.ToLower(entry.Name()), ".md") {
			kb++
		}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]any{"tenant_id": tenant, "name": name, "organization": organization, "departments": config.Departments, "active_channels": activeChannels, "is_empty": tickets == 0 && kb == 0, "user": currentUser(r.Context())})
}

// Registration is public: expire old entries and cap distinct IPs so spoofed or
// distributed traffic cannot grow the limiter forever.
func (h *WorkspaceHandler) allowRegistration(ip string, now time.Time) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for key, window := range h.windows {
		if now.Sub(window.started) >= time.Minute {
			delete(h.windows, key)
		}
	}
	window, exists := h.windows[ip]
	if !exists {
		if len(h.windows) >= 10000 {
			return false
		}
		window = workspaceRateWindow{started: now}
	}
	if window.count >= 10 {
		return false
	}
	window.count++
	h.windows[ip] = window
	return true
}

func (h *WorkspaceHandler) Create(w http.ResponseWriter, r *http.Request) {
	ip := RequestClientIP(r)
	if !h.allowRegistration(ip, time.Now()) {
		w.Header().Set("Retry-After", "60")
		http.Error(w, `{"error":"rate limit exceeded"}`, http.StatusTooManyRequests)
		return
	}
	var input struct {
		Name             string `json:"name"`
		OrganizationType string `json:"organization_type"`
		ProvisioningKey  string `json:"provisioning_key"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil || strings.TrimSpace(input.Name) == "" || len([]rune(input.Name)) > 120 {
		http.Error(w, `{"error":"valid workspace name is required"}`, http.StatusBadRequest)
		return
	}
	provKey := strings.TrimSpace(input.ProvisioningKey)
	if provKey == "" && !OpenWorkspaceSignupAllowed() {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		ingestError(w, http.StatusForbidden, ErrProvisioningKeyRequired.Error())
		return
	}
	if len(provKey) > 256 {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		ingestError(w, http.StatusForbidden, ErrProvisioningKeyInvalid.Error())
		return
	}
	if provKey == "" {
		if _, valid := settings.Organization(input.OrganizationType); !valid {
			ingestError(w, 400, "Выберите допустимый тип организации")
			return
		}
	}
	secret := make([]byte, 32)
	if _, err := randRead(secret); err != nil {
		http.Error(w, `{"error":"token generation failed"}`, 500)
		return
	}
	token := "op_" + base64URL(secret)
	hash := sha256.Sum256([]byte(token))
	tenantBytes := make([]byte, 16)
	if _, err := randRead(tenantBytes); err != nil {
		http.Error(w, `{"error":"workspace generation failed"}`, 500)
		return
	}
	tenant := "ws_" + hex.EncodeToString(tenantBytes)

	store := h.creationStore
	if store == nil {
		store = pgWorkspaceCreationStore{db: h.db}
	}
	created, err := store.CreateWorkspace(r.Context(), WorkspaceCreateRequest{
		TenantID:         tenant,
		Name:             strings.TrimSpace(input.Name),
		OrganizationType: input.OrganizationType,
		TokenPrefix:      token[:11],
		TokenHash:        hex.EncodeToString(hash[:]),
		ProvisioningKey:  provKey,
		ClientIP:         ip,
	})
	if err != nil {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		switch {
		case errors.Is(err, ErrProvisioningKeyInvalid), errors.Is(err, ErrProvisioningKeyExpired), errors.Is(err, ErrProvisioningKeyRevoked):
			ingestError(w, http.StatusForbidden, err.Error())
		case errors.Is(err, ErrProvisioningKeyUsed):
			ingestError(w, http.StatusConflict, err.Error())
		case errors.Is(err, errInvalidOrganizationType):
			ingestError(w, http.StatusBadRequest, err.Error())
		default:
			http.Error(w, `{"error":"workspace creation failed"}`, http.StatusInternalServerError)
		}
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"tenant_id":         created.TenantID,
		"name":              created.Name,
		"token":             token,
		"organization":      created.Organization,
		"starter_documents": len(created.Organization.Documents),
		"status":            created.Status,
		"pilot_stage":       created.PilotStage,
		"daily_ai_limit":    created.DailyAILimit,
	})
}

var randRead = func(b []byte) (int, error) { return rand.Read(b) }
var base64URL = func(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// ProtectOperatorWrites closes the unauthenticated KB-poisoning path. An unset
// or short token disables privileged mutations instead of silently bypassing auth.
// This is a scoped service-token boundary, not a replacement for employee RBAC.
func ProtectOperatorWrites(next http.Handler, token string) http.Handler {
	expected := sha256.Sum256([]byte(token))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		privileged := path == "/api/v1/keys" || strings.HasPrefix(path, "/api/v1/keys/") ||
			path == "/api/v1/kb/smart-import" || path == "/api/v1/settings/preview" ||
			strings.HasPrefix(path, "/api/v1/settings/builder") || strings.HasPrefix(path, "/api/v1/settings/channels") ||
			(path == "/api/v1/widget/config" && r.Method == http.MethodPut) ||
			strings.HasPrefix(path, "/api/knowledge") ||
			(strings.HasPrefix(path, "/api/tickets/") && (r.Method == http.MethodPatch || r.Method == http.MethodDelete || strings.HasSuffix(path, "/reply")))
		if !privileged {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		if len(token) < 32 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"Operator access is disabled: configure FLOWOPS_OPERATOR_TOKEN (at least 32 characters)"}`))
			return
		}
		supplied := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		actual := sha256.Sum256([]byte(supplied))
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") || subtle.ConstantTimeCompare(expected[:], actual[:]) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"Operator authorization required"}`))
			return
		}
		next.ServeHTTP(w, r)
	})
}
