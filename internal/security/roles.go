package security

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Principal struct {
	CustomRoleID string    `json:"custom_role_id,omitempty"`
	Permissions  *[]string `json:"permissions,omitempty"`
	ID           string    `json:"id"`
	TenantID     string    `json:"tenant_id"`
	Name         string    `json:"display_name"`
	Email        string    `json:"email"`
	Role         string    `json:"role"`
	Owner        bool      `json:"owner"`
}
type principalKey struct{}

func CurrentPrincipal(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalKey{}).(Principal)
	return p, ok
}
func WithPrincipal(ctx context.Context, p Principal) context.Context {
	ctx = WithTenantID(ctx, p.TenantID)
	ctx = context.WithValue(ctx, principalKey{}, p)
	return context.WithValue(ctx, operatorAuthContextKey{}, p.Role == "admin" || p.Role == "operator")
}
func IsEmployee(ctx context.Context) bool {
	p, ok := CurrentPrincipal(ctx)
	return ok && p.Role == "employee"
}
func RequesterID(ctx context.Context) string { p, _ := CurrentPrincipal(ctx); return p.ID }
func ValidRole(role string) bool {
	return role == "admin" || role == "operator" || role == "analyst" || role == "employee"
}

// Every request resolves the stored role again: revocation and role changes
// take effect without waiting for a client token or cache to expire.
func LookupPrincipal(ctx context.Context, db *pgxpool.Pool, token string) (Principal, error) {
	sum := sha256.Sum256([]byte(token))
	hash := hex.EncodeToString(sum[:])
	p := Principal{}
	err := db.QueryRow(ctx, `SELECT tenant_id,name FROM workspaces WHERE token_hash=$1`, hash).Scan(&p.TenantID, &p.Name)
	if err == nil {
		p.ID = "owner"
		p.Role = "admin"
		p.Owner = true
		return p, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return p, err
	}
	err = db.QueryRow(ctx, `SELECT id,tenant_id,display_name,email,role FROM workspace_members WHERE token_hash=$1 AND is_active=TRUE`, hash).Scan(&p.ID, &p.TenantID, &p.Name, &p.Email, &p.Role)
	return p, err
}

// AllowRequest is deny-by-default. UI navigation never grants access.
func AllowRequest(role, method, path string) bool {
	if path == "/platform-admin" || strings.HasPrefix(path, "/platform-admin/") {
		return false
	}
	if path == "/api/tickets/reset" {
		return false
	}
	if !ValidRole(role) {
		return false
	}
	if path == "/api/v1/notifications/sla" {
		return method == "GET" && (role == "admin" || role == "operator")
	}
	if path == "/api/v1/auth/me" && method == http.MethodGet {
		return true
	}
	if path == "/api/v1/organization/directory" {
		return method == "GET"
	}
	if path == "/api/v1/organization/ticket-form" {
		return method == "GET" || role == "admin" && method == "PUT"
	}
	if path == "/api/v1/organization/units" {
		return method == "GET" || role == "admin" && method == "POST"
	}
	if path == "/api/v1/organization" {
		return method == http.MethodGet
	}
	if path == "/api/v1/settings/organization" {
		return method == http.MethodGet && (role == "analyst" || role == "admin") || method == http.MethodPut && role == "admin"
	}
	if path == "/api/v1/profile/bots" {
		return method == http.MethodGet
	}
	if path == "/api/v1/profile/bots/telegram" || path == "/api/v1/profile/bots/max" {
		return method == http.MethodPost || method == http.MethodDelete
	}
	if role == "admin" {
		return true
	}
	if strings.HasPrefix(path, "/api/v1/assets/") && strings.HasSuffix(path, "/context") {
		return method == "GET"
	}
	if path == "/api/v1/workflow-tasks" {
		return method == "GET"
	}
	if strings.HasPrefix(path, "/api/v1/workflow-tasks/") {
		return method == "POST"
	}
	if path == "/api/v1/workflows" {
		return role == "operator" && method == "GET"
	}
	if strings.HasPrefix(path, "/api/v1/workflow-runs/") {
		return role == "operator" && method == "POST"
	}
	if strings.HasPrefix(path, "/api/analytics/reports") {
		return role == "analyst" && (method == "GET" || method == "POST" || method == "PUT")
	}
	if path == "/api/analytics/dashboards" || strings.HasPrefix(path, "/api/analytics/dashboards/") {
		return role == "analyst" && (method == "GET" || method == "POST" || method == "PUT" || method == "DELETE")
	}
	if path == "/api/v1/kb/checks" {
		return role == "operator" && (method == "GET" || method == "POST")
	}
	if path == "/api/v1/kb/articles" {
		return role == "operator" && (method == "GET" || method == "POST")
	}
	if path == "/api/v1/kb/from-tickets" {
		return role == "operator" && method == "POST"
	}
	if strings.HasPrefix(path, "/api/v1/kb/articles/") {
		return role == "operator" && (method == "PUT" || method == "GET" && strings.HasSuffix(path, "/versions"))
	}

	if path == "/api/optimization" {
		return role == "analyst" && method == "GET"
	}
	if path == "/api/analytics/assistant" {
		return role == "analyst" && method == http.MethodPost
	}
	if path == "/api/analytics/explore" || path == "/api/analytics/processes" || path == "/api/analytics/digital-twin" {
		return role == "analyst" && method == http.MethodGet
	}
	if path == "/api/stats" {
		return role == "analyst" && method == http.MethodGet
	}
	if role == "analyst" {
		return false
	}
	if path == "/api/v1/intake/preview" {
		return method == http.MethodPost
	}
	if path == "/api/tickets" {
		return method == http.MethodGet || method == http.MethodPost
	}
	if path == "/api/tickets/queue/clear" {
		return role == "operator" && method == http.MethodPost
	}
	if strings.HasPrefix(path, "/api/tickets/") {
		parts := strings.Split(strings.TrimPrefix(path, "/api/tickets/"), "/")
		id, err := strconv.Atoi(parts[0])
		if err != nil || id <= 0 {
			return false
		}
		if len(parts) == 1 {
			return method == http.MethodGet || (role == "operator" && method == http.MethodPatch)
		}
		if len(parts) == 2 && parts[1] == "workflows" {
			return method == "GET" || role == "operator" && method == "POST"
		}
		if len(parts) == 2 && parts[1] == "fields" {
			return method == "GET" || method == "PUT"
		}
		if len(parts) == 2 && parts[1] == "attachments" {
			return method == "GET" || method == "POST"
		}
		if len(parts) == 3 && parts[1] == "attachments" {
			return method == "GET"
		}
		if len(parts) == 2 && parts[1] == "copilot" {
			return role == "operator" && (method == "GET" || method == "POST")
		}
		if len(parts) == 2 && parts[1] == "onec-context" {
			return role == "operator" && method == http.MethodGet
		}
		if len(parts) == 2 && method == http.MethodPost {
			if parts[1] == "read" {
				return role == "operator"
			}
			if parts[1] == "messages" || (parts[1] == "decision" && role == "employee") {
				return true
			}
			return parts[1] == "feedback" || (role == "operator" && (parts[1] == "reply" || parts[1] == "work"))
		}
		if len(parts) == 2 && (parts[1] == "messages" || parts[1] == "events") && method == http.MethodGet {
			return true
		}
		if len(parts) == 4 && parts[1] == "messages" && parts[3] == "rating" {
			return role == "employee" && method == http.MethodPost
		}
	}
	if role == "operator" && (path == "/api/knowledge" || strings.HasPrefix(path, "/api/knowledge/")) {
		return method == http.MethodGet || method == http.MethodPost || method == http.MethodPatch
	}
	return false
}

func authorizePrincipal(w http.ResponseWriter, r *http.Request, db *pgxpool.Pool, p *Principal) bool {
	var permissionRaw []byte
	policyErr := db.QueryRow(r.Context(), `SELECT a.id,a.permissions FROM organization_member_roles m JOIN organization_access_roles a ON a.tenant_id=m.tenant_id AND a.id=m.role_id WHERE m.tenant_id=$1 AND m.member_id=$2`, p.TenantID, p.ID).Scan(&p.CustomRoleID, &permissionRaw)
	if policyErr != nil && policyErr != pgx.ErrNoRows {
		ingestError(w, 503, "Не удалось проверить разрешения")
		return false
	}
	if len(permissionRaw) > 0 && string(permissionRaw) != "null" {
		var permissions []string
		if json.Unmarshal(permissionRaw, &permissions) != nil {
			ingestError(w, 503, "Некорректные разрешения роли")
			return false
		}
		p.Permissions = &permissions
		required, ok := requiredPermissions(w, r)
		if !ok {
			return false
		}
		for _, permission := range required {
			found := false
			for _, allowed := range permissions {
				if allowed == permission {
					found = true
					break
				}
			}
			if !found {
				ingestError(w, 403, "Роль не разрешает это действие")
				return false
			}
		}
	}
	if !AllowRequest(p.Role, r.Method, r.URL.Path) {
		ingestError(w, http.StatusForbidden, "Недостаточно прав для этого действия")
		return false
	}
	{
		var restricted bool
		if err := db.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM organization_member_roles m JOIN organization_access_roles a ON a.tenant_id=m.tenant_id AND a.id=m.role_id WHERE m.tenant_id=$1 AND m.member_id=$2 AND a.scope<>'organization')`, p.TenantID, p.ID).Scan(&restricted); err != nil {
			ingestError(w, 503, "Не удалось проверить область доступа")
			return false
		}
		if restricted {
			path := r.URL.Path
			if strings.HasPrefix(path, "/api/analytics") || path == "/api/stats" || path == "/api/audit" || strings.HasPrefix(path, "/api/audit/") || strings.HasPrefix(path, "/api/optimization") || strings.HasPrefix(path, "/api/knowledge") || strings.HasPrefix(path, "/api/v1/kb/") || strings.HasSuffix(path, "/copilot") {
				ingestError(w, 403, "Для этого раздела требуется доступ ко всей организации")
				return false
			}
			if strings.HasPrefix(path, "/api/tickets/") {
				id, err := strconv.Atoi(strings.Split(strings.TrimPrefix(path, "/api/tickets/"), "/")[0])
				if err == nil {
					var visible bool
					if err = db.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM tickets WHERE tenant_id=$1 AND id=$3 AND flowops_ticket_visible(tenant_id,$2,department,requester_id,id))`, p.TenantID, p.ID, id).Scan(&visible); err != nil {
						ingestError(w, 503, "Не удалось проверить обращение")
						return false
					}
					if !visible {
						ingestError(w, 404, "Обращение не найдено")
						return false
					}
				}
			}
		}
	}
	if p.Role == "employee" && strings.HasPrefix(r.URL.Path, "/api/tickets/") {
		id := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/tickets/"), "/")[0]
		var exists bool
		if err := db.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM tickets WHERE id=$1 AND tenant_id=$2 AND requester_id=$3)`, id, p.TenantID, p.ID).Scan(&exists); err != nil {
			ingestError(w, 503, "Не удалось проверить доступ к обращению")
			return false
		}
		if !exists {
			ingestError(w, 404, "Обращение не найдено")
			return false
		}
	}
	return true
}

func currentUser(ctx context.Context) Principal { p, _ := CurrentPrincipal(ctx); return p }
