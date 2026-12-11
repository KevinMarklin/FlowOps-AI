package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"time"

	"flowops-ai/internal/cryptobox"
	"flowops-ai/internal/onec"
	"flowops-ai/internal/security"
	"github.com/jackc/pgx/v5"
)

type oneCEmployeeContext struct {
	FullName   string `json:"full_name"`
	Email      string `json:"email"`
	Department string `json:"department"`
	Position   string `json:"position"`
	TabNumber  string `json:"tab_number"`
	Building   string `json:"building"`
}

// TicketOneCContext returns read-only 1C employee context for a ticket visible
// to an operator or administrator. Unconfigured workspaces or upstream lookup
// failures degrade gracefully with 200 OK instead of breaking the ticket view.
func (h *TicketsHandler) TicketOneCContext(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	p, ok := security.CurrentPrincipal(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "Необходим вход")
		return
	}
	if p.Role != "operator" && p.Role != "admin" {
		writeError(w, http.StatusForbidden, "Недостаточно прав")
		return
	}
	id, ok := ticketID(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid ticket id")
		return
	}

	var ticketEmail, memberEmail, memberName string
	err := h.db.QueryRow(r.Context(), `SELECT COALESCE(t.user_email,''), COALESCE(m.email,''), COALESCE(m.display_name,'')
FROM tickets t
LEFT JOIN workspace_members m ON m.tenant_id=t.tenant_id AND m.id=t.requester_id
WHERE t.tenant_id=$1 AND t.id=$2 AND flowops_ticket_visible(t.tenant_id,$3,t.department,t.requester_id,t.id)`,
		p.TenantID, id, p.ID).Scan(&ticketEmail, &memberEmail, &memberName)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "ticket not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load ticket")
		return
	}

	var cfg onec.Config
	var raw []byte
	var encrypted string
	err = h.db.QueryRow(r.Context(), `SELECT config,secret_ciphertext FROM onec_connections WHERE tenant_id=$1`, p.TenantID).Scan(&raw, &encrypted)
	if errors.Is(err, pgx.ErrNoRows) {
		writeJSON(w, http.StatusOK, map[string]any{"configured": false, "found": false})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"configured": false, "found": false})
		return
	}
	if len(raw) == 0 || json.Unmarshal(raw, &cfg) != nil || strings.TrimSpace(cfg.BaseURL) == "" {
		writeJSON(w, http.StatusOK, map[string]any{"configured": false, "found": false})
		return
	}

	allowed := os.Getenv("FLOWOPS_1C_ALLOWED_URLS")
	secret := ""
	if encrypted != "" {
		var openErr error
		secret, openErr = onec.Open(cryptobox.MasterKeyFromEnv(), p.TenantID, encrypted)
		if openErr != nil {
			writeJSON(w, http.StatusOK, map[string]any{"configured": true, "found": false})
			return
		}
	}

	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	data, fetchErr := cfg.Get(ctx, allowed, secret, "Catalog_Сотрудники", 0, 100)
	if fetchErr != nil {
		writeJSON(w, http.StatusOK, map[string]any{"configured": true, "found": false})
		return
	}

	records := extractOneCRecords(data)
	emails := uniqueLowerNonEmpty(memberEmail, ticketEmail)
	names := uniqueLowerNonEmpty(memberName)
	for _, rec := range records {
		emp := mapOneCEmployee(rec)
		if emp.FullName == "" && emp.Email == "" && emp.TabNumber == "" {
			continue
		}
		if matchesOneCEmployee(emp, emails, names) {
			writeJSON(w, http.StatusOK, map[string]any{
				"configured": true,
				"found":      true,
				"employee":   emp,
			})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"configured": true, "found": false})
}

func extractOneCRecords(data []byte) []map[string]any {
	var list []map[string]any
	if json.Unmarshal(data, &list) == nil {
		return list
	}
	var envelope map[string]json.RawMessage
	if json.Unmarshal(data, &envelope) != nil {
		return nil
	}
	for _, key := range []string{"value", "items", "data", "employees", "results"} {
		if raw, ok := envelope[key]; ok {
			if json.Unmarshal(raw, &list) == nil {
				return list
			}
		}
	}
	return nil
}

func mapOneCEmployee(rec map[string]any) oneCEmployeeContext {
	return oneCEmployeeContext{
		FullName:   firstOneCString(rec, "full_name", "Description", "Наименование", "ФИО", "name", "FullName"),
		Email:      firstOneCString(rec, "email", "Email", "ЭлектроннаяПочта", "Почта", "mail"),
		Department: firstOneCString(rec, "department", "Department", "Подразделение", "ПодразделениеНаименование", "Отдел"),
		Position:   firstOneCString(rec, "position", "Position", "Должность", "ДолжностьНаименование"),
		TabNumber:  firstOneCString(rec, "tab_number", "Code", "Код", "ТабельныйНомер", "TabNumber"),
		Building:   firstOneCString(rec, "building", "Building", "Корпус", "Кабинет", "Офис", "Местоположение", "Office"),
	}
}

func firstOneCString(rec map[string]any, keys ...string) string {
	for _, key := range keys {
		for rk, rv := range rec {
			if !strings.EqualFold(rk, key) {
				continue
			}
			switch v := rv.(type) {
			case string:
				if trimmed := strings.TrimSpace(v); trimmed != "" {
					return trimmed
				}
			case map[string]any:
				for _, nested := range []string{"Description", "Наименование", "name", "label"} {
					if nv, ok := v[nested].(string); ok && strings.TrimSpace(nv) != "" {
						return strings.TrimSpace(nv)
					}
				}
			}
		}
	}
	return ""
}

func uniqueLowerNonEmpty(values ...string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(values))
	for _, v := range values {
		lower := strings.ToLower(strings.TrimSpace(v))
		if lower == "" || seen[lower] {
			continue
		}
		seen[lower] = true
		out = append(out, lower)
	}
	return out
}

func matchesOneCEmployee(emp oneCEmployeeContext, emails, names []string) bool {
	empEmail := strings.ToLower(strings.TrimSpace(emp.Email))
	for _, candidate := range emails {
		if empEmail != "" && empEmail == candidate {
			return true
		}
	}
	empName := strings.ToLower(strings.TrimSpace(emp.FullName))
	for _, candidate := range names {
		if empName != "" && (empName == candidate || strings.Contains(empName, candidate) || strings.Contains(candidate, empName)) {
			return true
		}
	}
	return false
}
