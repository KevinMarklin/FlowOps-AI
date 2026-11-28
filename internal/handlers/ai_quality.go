package handlers

import (
	"encoding/json"
	"flowops-ai/internal/aiquality"
	"flowops-ai/internal/security"
	"net/http"
	"strconv"
	"strings"
)

func qualityAdmin(w http.ResponseWriter, r *http.Request) bool {
	p, ok := security.CurrentPrincipal(r.Context())
	if !ok || p.Role != "admin" {
		writeError(w, 403, "Разбор ответов доступен администратору")
		return false
	}
	w.Header().Set("Cache-Control", "no-store")
	return true
}

// AIQuality lists ratings as signals, never as automatically trusted labels.
func (h *TicketsHandler) AIQuality(w http.ResponseWriter, r *http.Request) {
	if !qualityAdmin(w, r) {
		return
	}
	rows, err := h.db.Query(r.Context(), `SELECT m.id,m.ticket_id,t.raw_text,m.body,
 COALESCE((SELECT jsonb_agg(jsonb_build_object('score',r.score,'comment',r.comment)) FROM ticket_answer_ratings r WHERE r.message_id=m.id),'[]'::jsonb),
 COALESCE(q.category,''),COALESCE(q.note,''),q.sample,COALESCE(q.approved,FALSE),COALESCE(q.revision,0)
 FROM ticket_messages m JOIN tickets t ON t.id=m.ticket_id AND t.tenant_id=m.tenant_id
 LEFT JOIN ai_feedback_reviews q ON q.tenant_id=m.tenant_id AND q.message_id=m.id
 WHERE m.tenant_id=$1 AND m.role='assistant' AND EXISTS(SELECT 1 FROM ticket_answer_ratings r WHERE r.message_id=m.id)
 ORDER BY (q.message_id IS NULL) DESC,m.id DESC LIMIT 100`, security.TenantID(r.Context()))
	if err != nil {
		writeError(w, 503, "Не удалось загрузить оценки")
		return
	}
	defer rows.Close()
	items := []map[string]any{}
	for rows.Next() {
		var id int64
		var ticket, revision int
		var text, answer, category, note string
		var ratings, sample json.RawMessage
		var approved bool
		if err = rows.Scan(&id, &ticket, &text, &answer, &ratings, &category, &note, &sample, &approved, &revision); err != nil {
			writeError(w, 503, "Не удалось прочитать оценки")
			return
		}
		// Do not expose unmasked ticket or feedback text in this review surface.
		var rs []struct {
			Score   int    `json:"score"`
			Comment string `json:"comment"`
		}
		if json.Unmarshal(ratings, &rs) != nil {
			writeError(w, 503, "Не удалось прочитать оценки")
			return
		}
		for i := range rs {
			rs[i].Comment = security.MaskPII(rs[i].Comment).MaskedText
		}
		items = append(items, map[string]any{"message_id": id, "ticket_id": ticket, "request": security.MaskPII(text).MaskedText, "answer": security.MaskPII(answer).MaskedText, "ratings": rs, "category": category, "note": security.MaskPII(note).MaskedText, "sample": sample, "approved": approved, "revision": revision})
	}
	if rows.Err() != nil {
		writeError(w, 503, "Не удалось прочитать оценки")
		return
	}
	writeJSON(w, 200, map[string]any{"items": items, "automatic_learning": false, "limit": 100})
}

func (h *TicketsHandler) ReviewAIQuality(w http.ResponseWriter, r *http.Request) {
	if !qualityAdmin(w, r) {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("message"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, 400, "Некорректный ответ")
		return
	}
	var input struct {
		Category string           `json:"category"`
		Note     string           `json:"note"`
		Sample   aiquality.Sample `json:"sample"`
		Approved bool             `json:"approved"`
		Revision int              `json:"revision"`
	}
	if !decodeDialogue(w, r, &input) {
		return
	}
	if !hasValue(input.Category, "correct", "wrong_source", "unnecessary_question", "unsupported_fact", "wrong_department", "service_issue", "other") || len([]rune(input.Note)) > 2000 || input.Revision < 0 {
		writeError(w, 400, "Проверьте категорию и комментарий")
		return
	}
	if err = aiquality.ValidateSynthetic(input.Sample); (input.Approved || strings.TrimSpace(input.Sample.Text) != "") && err != nil {
		writeError(w, 400, err.Error())
		return
	}
	input.Sample.ID = "feedback-" + strconv.FormatInt(id, 10)
	sample, _ := json.Marshal(input.Sample)
	// Only an existing, rated assistant message in this tenant can be reviewed.
	tag, err := h.db.Exec(r.Context(), `INSERT INTO ai_feedback_reviews(tenant_id,message_id,category,note,sample,approved,reviewer)
 SELECT m.tenant_id,m.id,$3,$4,$5::jsonb,$6,$7 FROM ticket_messages m
 WHERE m.tenant_id=$1 AND m.id=$2 AND m.role='assistant' AND $8=0 AND EXISTS(SELECT 1 FROM ticket_answer_ratings r WHERE r.message_id=m.id)
 ON CONFLICT(tenant_id,message_id) DO NOTHING`, security.TenantID(r.Context()), id, input.Category, security.MaskPII(strings.TrimSpace(input.Note)).MaskedText, string(sample), input.Approved, principalID(r.Context()), input.Revision)
	if err == nil && tag.RowsAffected() == 0 && input.Revision > 0 {
		tag, err = h.db.Exec(r.Context(), `UPDATE ai_feedback_reviews SET category=$3,note=$4,sample=$5::jsonb,approved=$6,reviewer=$7,revision=revision+1,updated_at=NOW() WHERE tenant_id=$1 AND message_id=$2 AND revision=$8`, security.TenantID(r.Context()), id, input.Category, security.MaskPII(strings.TrimSpace(input.Note)).MaskedText, string(sample), input.Approved, principalID(r.Context()), input.Revision)
	}
	if err != nil {
		writeError(w, 503, "Не удалось сохранить разбор")
		return
	}
	if tag.RowsAffected() == 0 {
		writeError(w, 409, "Ответ недоступен или разбор уже изменён. Обновите список")
		return
	}
	writeJSON(w, 200, map[string]any{"saved": true, "automatic_learning": false})
}

func (h *TicketsHandler) ExportAIQuality(w http.ResponseWriter, r *http.Request) {
	if !qualityAdmin(w, r) {
		return
	}
	rows, err := h.db.Query(r.Context(), `SELECT sample FROM ai_feedback_reviews WHERE tenant_id=$1 AND approved=TRUE ORDER BY message_id LIMIT 500`, security.TenantID(r.Context()))
	if err != nil {
		writeError(w, 503, "Не удалось выгрузить примеры")
		return
	}
	defer rows.Close()
	cases := []aiquality.Sample{}
	for rows.Next() {
		var sample aiquality.Sample
		var raw []byte
		if rows.Scan(&raw) != nil || json.Unmarshal(raw, &sample) != nil || aiquality.ValidateSynthetic(sample) != nil {
			writeError(w, 503, "Проверьте сохранённые примеры")
			return
		}
		cases = append(cases, sample)
	}
	if rows.Err() != nil {
		writeError(w, 503, "Не удалось прочитать примеры")
		return
	}
	w.Header().Set("Content-Disposition", `attachment; filename="ai-quality-cases.json"`)
	// Synthetic means authored by a reviewer, not automatically anonymized originals.
	writeJSON(w, 200, map[string]any{"kind": "synthetic", "cases": cases})
}
