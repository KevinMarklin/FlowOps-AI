package security

import (
	"errors"
	"net/http"
	"os"
	"strings"

	"github.com/jackc/pgx/v5"
)

type DemoAccount struct {
	Email string `json:"email"`
	Name  string `json:"name"`
	Role  string `json:"role"`
	Label string `json:"label"`
}

func demoRoleLabel(role string) string {
	switch role {
	case "employee":
		return "Студент"
	case "operator":
		return "Оператор"
	case "analyst":
		return "Аналитик"
	case "admin":
		return "Админ"
	default:
		return role
	}
}

func demoModeEnabled() bool {
	return strings.TrimSpace(os.Getenv("FLOWOPS_DEMO_MODE")) == "true"
}

func (h *PasswordHandler) DemoAccounts(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	openSignup := OpenWorkspaceSignupAllowed()
	if !demoModeEnabled() {
		roleJSON(w, http.StatusOK, map[string]any{
			"enabled":               false,
			"accounts":              []DemoAccount{},
			"open_workspace_signup": openSignup,
		})
		return
	}
	rows, err := h.db.Query(r.Context(), `
SELECT m.email, m.display_name, m.role, w.name
FROM workspace_members m
JOIN workspaces w ON w.tenant_id = m.tenant_id
WHERE m.is_active = TRUE AND LOWER(m.email) LIKE '%.demo'
ORDER BY CASE m.role
  WHEN 'employee' THEN 1
  WHEN 'operator' THEN 2
  WHEN 'analyst' THEN 3
  WHEN 'admin' THEN 4
  ELSE 5
END, m.email ASC
LIMIT 20`)
	if err != nil {
		ingestError(w, http.StatusServiceUnavailable, "Не удалось загрузить демо-аккаунты")
		return
	}
	defer rows.Close()
	accounts := make([]DemoAccount, 0, 4)
	workspaceName := ""
	for rows.Next() {
		var email, name, role, wsName string
		if err := rows.Scan(&email, &name, &role, &wsName); err != nil {
			ingestError(w, http.StatusServiceUnavailable, "Не удалось прочитать демо-аккаунты")
			return
		}
		if workspaceName == "" {
			workspaceName = wsName
		}
		accounts = append(accounts, DemoAccount{
			Email: email,
			Name:  name,
			Role:  role,
			Label: demoRoleLabel(role),
		})
	}
	if err := rows.Err(); err != nil {
		ingestError(w, http.StatusServiceUnavailable, "Не удалось прочитать демо-аккаунты")
		return
	}
	roleJSON(w, http.StatusOK, map[string]any{
		"enabled":               true,
		"workspace_name":        workspaceName,
		"accounts":              accounts,
		"open_workspace_signup": openSignup,
	})
}

func (h *PasswordHandler) DemoSwitch(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !demoModeEnabled() {
		roleJSON(w, http.StatusForbidden, map[string]string{"error": "Demo mode disabled"})
		return
	}
	var input struct {
		Email string `json:"email"`
	}
	if !publicAuthJSON(w, r, &input) {
		return
	}
	email, valid := normalizedEmail(input.Email)
	if !valid || !strings.HasSuffix(email, ".demo") {
		ingestError(w, http.StatusBadRequest, "Доступен вход только для демо-аккаунтов (*.demo)")
		return
	}
	if !h.permit(w, r, email) {
		return
	}
	var p Principal
	var passwordHash string
	err := h.db.QueryRow(r.Context(), `
SELECT m.id, m.tenant_id, m.display_name, m.email, m.role, m.password_hash
FROM workspace_members m
WHERE LOWER(m.email) = $1 AND m.is_active = TRUE AND LOWER(m.email) LIKE '%.demo'
ORDER BY m.tenant_id ASC
LIMIT 1`, email).Scan(&p.ID, &p.TenantID, &p.Name, &p.Email, &p.Role, &passwordHash)
	if errors.Is(err, pgx.ErrNoRows) {
		ingestError(w, http.StatusNotFound, "Демо-аккаунт не найден")
		return
	}
	if err != nil {
		ingestError(w, http.StatusServiceUnavailable, "Сервис входа недоступен")
		return
	}
	if wsErr := CheckWorkspaceActive(r.Context(), h.db, p.TenantID); wsErr != nil {
		if errors.Is(wsErr, ErrWorkspaceSuspended) {
			writeSuspendedError(w, "")
			return
		}
		ingestError(w, http.StatusServiceUnavailable, "Сервис входа недоступен")
		return
	}
	secrets, err := newSessionSecrets()
	if err != nil {
		ingestError(w, http.StatusInternalServerError, "Не удалось открыть сеанс")
		return
	}
	tx, err := h.db.Begin(r.Context())
	if err != nil {
		ingestError(w, http.StatusServiceUnavailable, "Сервис входа недоступен")
		return
	}
	defer tx.Rollback(r.Context())
	// cookiePrincipal requires non-empty password_hash; ensure seeded .demo accounts always have one.
	if passwordHash == "" {
		passwordHash = string(dummyPasswordHash)
		if _, err = tx.Exec(r.Context(), `UPDATE workspace_members SET password_hash=$1 WHERE id=$2 AND password_hash='' AND LOWER(email) LIKE '%.demo'`, passwordHash, p.ID); err != nil {
			ingestError(w, http.StatusInternalServerError, "Не удалось подготовить демо-сеанс")
			return
		}
	}
	if err = insertSession(r.Context(), tx, p.ID, passwordHash, secrets); err != nil {
		ingestError(w, http.StatusUnauthorized, "Доступ изменился. Повторите вход.")
		return
	}
	if old, cookieErr := r.Cookie(sessionCookie); cookieErr == nil {
		if _, err = tx.Exec(r.Context(), `DELETE FROM auth_sessions WHERE token_hash=$1`, digest(old.Value)); err != nil {
			ingestError(w, http.StatusInternalServerError, "Не удалось обновить сеанс")
			return
		}
	}
	if tx.Commit(r.Context()) != nil {
		ingestError(w, http.StatusInternalServerError, "Не удалось открыть сеанс")
		return
	}
	setSessionCookies(w, r, secrets)
	roleJSON(w, http.StatusOK, map[string]any{"user": p})
}
