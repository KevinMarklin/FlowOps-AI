package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"flowops-ai/internal/knowledge"
	"flowops-ai/internal/security"

	"github.com/jackc/pgx/v5/pgxpool"
)

type KnowledgeHandler struct {
	base            *knowledge.Base
	db              *pgxpool.Pool
	governed        bool
	catalogMu       sync.Mutex
	catalogImported map[string]bool
}

func NewKnowledgeHandler(base *knowledge.Base, db ...*pgxpool.Pool) *KnowledgeHandler {
	handler := &KnowledgeHandler{base: base}
	if len(db) > 0 {
		handler.db = db[0]
		base.SetAuditTTLCallback(func(_ string) {
			handler.audit(context.Background(), "TTL_PURGED", "system", nil, "Автоматически удалён временный регламент")
		})
	}
	if handler.db != nil {
		handler.configureManagedKnowledge()
	}
	return handler
}

type knowledgeDocument struct {
	Filename      string     `json:"filename"`
	Department    string     `json:"department"`
	Title         string     `json:"title"`
	Keywords      []string   `json:"keywords"`
	Content       string     `json:"content"`
	Kind          string     `json:"kind"`
	IncidentState string     `json:"incident_state"`
	ExpiresAt     *time.Time `json:"expires_at,omitempty"`
}

type createKnowledgeRequest struct {
	Department     string   `json:"department"`
	Title          string   `json:"title"`
	Keywords       []string `json:"keywords"`
	Content        string   `json:"content"`
	TTLSeconds     int      `json:"ttl_seconds"`
	TTLMinutes     int      `json:"ttl_minutes"`
	Kind           string   `json:"kind"`
	IncidentState  string   `json:"incident_state"`
	Action         string   `json:"action"`
	ResolutionNote string   `json:"resolution_note"`
}

func (h *KnowledgeHandler) List(w http.ResponseWriter, r *http.Request) {
	base, err := h.tenantBase(r)
	if err != nil {
		writeError(w, 500, "failed to load tenant knowledge base")
		return
	}
	_ = base.PurgeExpired()
	documents := base.Documents()
	result := make([]knowledgeDocument, 0, len(documents))
	department := r.URL.Query().Get("department")
	if department != "" {
		department = knowledge.NormalizeDepartment(department)
	}
	for _, document := range documents {
		if department != "" && document.Department != department {
			continue
		}
		result = append(result, knowledgeDocument{Filename: document.Filename, Department: document.Department, Title: document.Title, Keywords: document.Keywords, Content: document.Content, Kind: document.Kind, IncidentState: document.IncidentState, ExpiresAt: document.ExpiresAt})
	}
	slog.Info("knowledge documents listed", "count", len(result))
	writeJSON(w, http.StatusOK, result)
}

func (h *KnowledgeHandler) Create(w http.ResponseWriter, r *http.Request) {
	base, err := h.tenantBase(r)
	if err != nil {
		writeError(w, 500, "failed to load tenant knowledge base")
		return
	}
	var request createKnowledgeRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if len(request.Keywords) == 0 && h.db != nil && r.URL.Query().Get("ticket_id") != "" {
		var summary string
		_ = h.db.QueryRow(r.Context(), `SELECT COALESCE(extracted_summary, '') FROM tickets WHERE id = $1 AND tenant_id=$2`, r.URL.Query().Get("ticket_id"), security.TenantID(r.Context())).Scan(&summary)
		request.Keywords = extractKeywords(summary)
	}
	if len(request.Keywords) == 0 {
		request.Keywords = strings.Fields(request.Title)
	}
	var expiresAt *time.Time
	ttl := request.TTLSeconds
	if ttl == 0 {
		ttl = request.TTLMinutes * 60
	}
	if ttl > 0 {
		value := time.Now().Add(time.Duration(ttl) * time.Second)
		expiresAt = &value
	}
	if h.governed {
		sources := []KnowledgeSource{{Type: "manual", ID: "legacy-form"}}
		if ticketID := auditTicketID(r.URL.Query().Get("ticket_id")); ticketID != nil {
			sources = []KnowledgeSource{{Type: "ticket", ID: strconv.Itoa(*ticketID)}}
		}
		article, err := h.createManagedArticle(r.Context(), ArticleDocument{
			Kind:       request.Kind,
			Title:      request.Title,
			Department: request.Department,
			Keywords:   request.Keywords,
			Content:    request.Content,
			ExpiresAt:  expiresAt,
			Sources:    sources,
		})
		if err != nil {
			writeError(w, 400, err.Error())
			return
		}
		writeJSON(w, 201, map[string]any{"filename": "kb-managed-" + article.ID + ".md", "article_id": article.ID, "state": "draft", "title": article.Document.Title})
		return
	}
	document, err := base.AddWithOptions(request.Department, request.Title, request.Keywords, request.Content, request.Kind, request.IncidentState, expiresAt)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	slog.Info("knowledge document accepted through API", "filename", document.Filename, "department", document.Department)
	h.audit(r.Context(), "KB_CREATED", knowledgeActor(r.Context()), auditTicketID(r.URL.Query().Get("ticket_id")), "Добавлен регламент базы знаний")
	writeJSON(w, http.StatusCreated, knowledgeDocument{Filename: document.Filename, Department: document.Department, Title: document.Title, Keywords: document.Keywords, Content: document.Content, Kind: document.Kind, IncidentState: document.IncidentState, ExpiresAt: document.ExpiresAt})
}

func (h *KnowledgeHandler) Update(w http.ResponseWriter, r *http.Request) {
	if h.governed {
		writeError(w, 409, "Редактируйте регламент через единый каталог и согласование")
		return
	}
	if strings.HasPrefix(filepath.Base(r.PathValue("filename")), "kb-managed-") {
		writeError(w, 409, "Измените статью через согласование базы знаний")
		return
	}
	base, err := h.tenantBase(r)
	if err != nil {
		writeError(w, 500, "failed to load tenant knowledge base")
		return
	}
	filename := filepath.Base(r.PathValue("filename"))
	var request createKnowledgeRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	for _, doc := range base.Documents() {
		if doc.Filename != filename {
			continue
		}
		if request.Title == "" {
			request.Title = doc.Title
		}
		if request.Department == "" {
			request.Department = doc.Department
		}
		if request.Content == "" {
			request.Content = doc.Content
		}
		if len(request.Keywords) == 0 {
			request.Keywords = doc.Keywords
		}
		resolvedIncident := request.Action == "resolve_incident"
		if resolvedIncident {
			request.Content = fmt.Sprintf("Сбой по теме «%s» устранён, все системы работают в штатном режиме. %s Если проблема у вас сохраняется — передайте обращение специалисту.", request.Title, request.ResolutionNote)
			request.IncidentState = "resolved"
		}
		if err := security.ValidateKnowledge(request.Title, request.Keywords, request.Content); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		kind := request.Kind
		if kind == "" {
			kind = doc.Kind
		}
		state := request.IncidentState
		if state == "" {
			state = doc.IncidentState
		}
		expiresAt := doc.ExpiresAt
		if request.TTLSeconds > 0 || request.TTLMinutes > 0 {
			expiresAt = ttlTime(request.TTLSeconds, request.TTLMinutes)
		}
		created, err := base.ReplaceWithOptions(filename, request.Department, request.Title, request.Keywords, request.Content, kind, state, expiresAt)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		actor := knowledgeActor(r.Context())
		h.audit(r.Context(), "KB_CREATED", actor, nil, "Обновлён регламент базы знаний")
		if resolvedIncident {
			h.audit(r.Context(), "INCIDENT_RESOLVED", actor, nil, "Оператор подтвердил устранение сбоя")
		}
		writeJSON(w, http.StatusOK, knowledgeDocument{Filename: created.Filename, Department: created.Department, Title: created.Title, Keywords: created.Keywords, Content: created.Content, Kind: created.Kind, IncidentState: created.IncidentState, ExpiresAt: created.ExpiresAt})
		return
	}
	writeError(w, http.StatusNotFound, "knowledge document not found")
}

func (h *KnowledgeHandler) Delete(w http.ResponseWriter, r *http.Request) {
	if h.governed {
		writeError(w, 409, "Архивируйте регламент через единый каталог и согласование")
		return
	}
	if strings.HasPrefix(filepath.Base(r.PathValue("filename")), "kb-managed-") {
		writeError(w, 409, "Архивируйте статью через согласование базы знаний")
		return
	}
	base, err := h.tenantBase(r)
	if err != nil {
		writeError(w, 500, "failed to load tenant knowledge base")
		return
	}
	if err := base.Delete(filepath.Base(r.PathValue("filename"))); err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

func knowledgeActor(ctx context.Context) string {
	if actor := security.RequesterID(ctx); actor != "" {
		return actor
	}
	return "operator"
}

func (h *KnowledgeHandler) audit(ctx context.Context, eventType, actor string, ticketID *int, details string) {
	if h.db == nil {
		return
	}
	_, _ = h.db.Exec(ctx, `INSERT INTO audit_logs (tenant_id,event_type, actor, ticket_id, details) VALUES ($1,$2, $3, $4, $5)`, security.TenantID(ctx), eventType, actor, ticketID, details)
}

func (h *KnowledgeHandler) tenantBase(r *http.Request) (*knowledge.Base, error) {
	return h.base.TenantBase(security.TenantID(r.Context()))
}

func auditTicketID(value string) *int {
	id, err := strconv.Atoi(value)
	if err != nil || id < 1 {
		return nil
	}
	return &id
}

func ttlTime(seconds, minutes int) *time.Time {
	ttl := seconds
	if ttl == 0 {
		ttl = minutes * 60
	}
	if ttl <= 0 {
		return nil
	}
	value := time.Now().Add(time.Duration(ttl) * time.Second)
	return &value
}

func extractKeywords(text string) []string {
	stop := map[string]bool{"и": true, "в": true, "на": true, "не": true, "что": true, "как": true, "для": true, "это": true, "при": true, "ошибка": true, "срочно": true}
	result := make([]string, 0, 6)
	seen := make(map[string]bool)
	for _, word := range strings.Fields(strings.ToLower(text)) {
		word = strings.Trim(word, ".,!?():;\"'()")
		if len([]rune(word)) < 4 || stop[word] || seen[word] {
			continue
		}
		seen[word] = true
		result = append(result, word)
		if len(result) == 6 {
			break
		}
	}
	return result
}
