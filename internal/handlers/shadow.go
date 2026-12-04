package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"flowops-ai/internal/security"
	"flowops-ai/internal/settings"
	"flowops-ai/internal/shadow"
	"github.com/jackc/pgx/v5"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

type shadowSettings struct {
	Departments   []settings.Department `json:"departments"`
	Pending       int                   `json:"pending"`
	Config        shadow.Config         `json:"config"`
	Revision      int64                 `json:"revision"`
	CaptureSince  *time.Time            `json:"capture_since"`
	LastTicketID  int                   `json:"-"`
	AnalysesToday int                   `json:"analyses_today"`
}

func (h *TicketsHandler) loadShadow(ctx context.Context, tenant string) (shadowSettings, error) {
	s := shadowSettings{Config: shadow.DefaultConfig(), Departments: settings.LoadOrDefault(ctx, h.builderConfig).Departments}
	var raw []byte
	err := h.db.QueryRow(ctx, `SELECT config,revision,capture_since,last_ticket_id FROM ai_shadow_settings WHERE tenant_id=$1`, tenant).Scan(&raw, &s.Revision, &s.CaptureSince, &s.LastTicketID)
	if errors.Is(err, pgx.ErrNoRows) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	if err = json.Unmarshal(raw, &s.Config); err != nil {
		return s, err
	}
	if err = s.Config.Validate(); err != nil {
		return s, err
	}
	err = h.db.QueryRow(ctx, `SELECT COALESCE((SELECT analyses FROM ai_shadow_daily WHERE tenant_id=$1 AND day=(NOW() AT TIME ZONE 'UTC')::date),0),(SELECT COUNT(*) FROM ai_shadow_items WHERE tenant_id=$1 AND state='queued')`, tenant).Scan(&s.AnalysesToday, &s.Pending)
	return s, err
}
func (h *TicketsHandler) ShadowSettings(w http.ResponseWriter, r *http.Request) {
	if !qualityAdmin(w, r) {
		return
	}
	tenant := security.TenantID(r.Context())
	if r.Method == "GET" {
		s, err := h.loadShadow(r.Context(), tenant)
		if err != nil {
			writeError(w, 503, "Не удалось загрузить Shadow Mode")
			return
		}
		writeJSON(w, 200, s)
		return
	}
	var input struct {
		Config   shadow.Config `json:"config"`
		Revision int64         `json:"revision"`
	}
	if !decodeDialogue(w, r, &input) {
		return
	}
	if err := input.Config.Validate(); err != nil {
		writeError(w, 400, err.Error())
		return
	}
	if input.Revision < 0 {
		writeError(w, 400, "Некорректная версия")
		return
	}
	raw, _ := json.Marshal(input.Config)
	tx, err := h.db.Begin(r.Context())
	if err != nil {
		writeError(w, 503, "Не удалось сохранить режим")
		return
	}
	defer tx.Rollback(r.Context())
	var oldRaw []byte
	var revision int64
	err = tx.QueryRow(r.Context(), `SELECT config,revision FROM ai_shadow_settings WHERE tenant_id=$1 FOR UPDATE`, tenant).Scan(&oldRaw, &revision)
	if errors.Is(err, pgx.ErrNoRows) {
		if input.Revision != 0 {
			writeError(w, 409, "Настройки изменились. Обновите страницу")
			return
		}
		tag, e := tx.Exec(r.Context(), `INSERT INTO ai_shadow_settings(tenant_id,config,capture_since) VALUES($1,$2::jsonb,CASE WHEN $3 THEN NOW() ELSE NULL END) ON CONFLICT DO NOTHING`, tenant, string(raw), input.Config.Enabled && input.Config.CaptureTickets)
		if e != nil {
			writeError(w, 503, "Не удалось сохранить режим")
			return
		}
		if tag.RowsAffected() == 0 {
			writeError(w, 409, "Настройки изменились. Обновите страницу")
			return
		}
	} else if err != nil {
		writeError(w, 503, "Не удалось прочитать режим")
		return
	} else {
		if revision != input.Revision {
			writeError(w, 409, "Настройки изменились. Обновите страницу")
			return
		}
		var old shadow.Config
		if json.Unmarshal(oldRaw, &old) != nil {
			writeError(w, 503, "Некорректная конфигурация режима")
			return
		}
		reset := input.Config.Enabled && input.Config.CaptureTickets && (!old.Enabled || !old.CaptureTickets)
		if _, err = tx.Exec(r.Context(), `UPDATE ai_shadow_settings SET config=$2::jsonb,revision=revision+1,updated_at=NOW(),capture_since=CASE WHEN $3 THEN NOW() ELSE capture_since END,last_ticket_id=CASE WHEN $3 THEN 0 ELSE last_ticket_id END WHERE tenant_id=$1`, tenant, string(raw), reset); err != nil {
			writeError(w, 503, "Не удалось сохранить режим")
			return
		}
	}
	if tx.Commit(r.Context()) != nil {
		writeError(w, 503, "Не удалось сохранить режим")
		return
	}
	saved, err := h.loadShadow(r.Context(), tenant)
	if err != nil {
		writeError(w, 503, "Не удалось прочитать сохранённый режим")
		return
	}
	writeJSON(w, 200, saved)
}

var shadowKey = regexp.MustCompile(`^[a-zA-Z0-9._:-]{1,120}$`)

func (h *TicketsHandler) ImportShadow(w http.ResponseWriter, r *http.Request) {
	if !qualityAdmin(w, r) {
		return
	}
	var input struct {
		Source string `json:"source"`
		Items  []struct {
			ID   string `json:"id"`
			Text string `json:"text"`
		} `json:"items"`
	}
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	d.DisallowUnknownFields()
	if d.Decode(&input) != nil || d.Decode(&struct{}{}) != io.EOF || !shadowKey.MatchString(input.Source) || input.Source == "flowops" || len(input.Items) < 1 || len(input.Items) > 100 {
		writeError(w, 400, "Нужны источник и 1–100 обращений (до 1 МБ)")
		return
	}
	seen := map[string]bool{}
	for _, item := range input.Items {
		if !shadowKey.MatchString(item.ID) || seen[item.ID] || !utf8.ValidString(item.Text) || strings.TrimSpace(item.Text) == "" || len(item.Text) > security.MaxTicketBytes || strings.ContainsRune(item.Text, 0) {
			writeError(w, 400, "Проверьте уникальные ID и тексты обращений")
			return
		}
		seen[item.ID] = true
	}
	tenant := security.TenantID(r.Context())
	tx, err := h.db.Begin(r.Context())
	if err != nil {
		writeError(w, 503, "Не удалось начать импорт")
		return
	}
	defer tx.Rollback(r.Context())
	var configRaw []byte
	if tx.QueryRow(r.Context(), `SELECT config FROM ai_shadow_settings WHERE tenant_id=$1 FOR UPDATE`, tenant).Scan(&configRaw) != nil {
		writeError(w, 409, "Сначала включите Shadow Mode")
		return
	}
	var cfg shadow.Config
	if json.Unmarshal(configRaw, &cfg) != nil || cfg.Validate() != nil || !cfg.Enabled {
		writeError(w, 409, "Shadow Mode выключен")
		return
	}
	var pending int
	if tx.QueryRow(r.Context(), `SELECT COUNT(*) FROM ai_shadow_items WHERE tenant_id=$1 AND state='queued'`, tenant).Scan(&pending) != nil {
		writeError(w, 503, "Не удалось проверить очередь")
		return
	}
	accepted, duplicate, sampledOut := 0, 0, 0
	for _, item := range input.Items {
		if !shadow.Sampled(tenant, input.Source, item.ID, cfg.SamplePercent) {
			sampledOut++
			continue
		}
		text := strings.TrimSpace(item.Text)
		tag, e := tx.Exec(r.Context(), `INSERT INTO ai_shadow_items(tenant_id,source,source_key,cohort,raw_text,state) VALUES($1,$2,$3,'imported',$4,'queued') ON CONFLICT(tenant_id,source,source_key) DO NOTHING`, tenant, input.Source, item.ID, text)
		if e != nil {
			writeError(w, 503, "Не удалось сохранить импорт")
			return
		}
		if tag.RowsAffected() == 0 {
			var existing string
			if tx.QueryRow(r.Context(), `SELECT raw_text FROM ai_shadow_items WHERE tenant_id=$1 AND source=$2 AND source_key=$3`, tenant, input.Source, item.ID).Scan(&existing) != nil {
				writeError(w, 503, "Не удалось проверить повтор")
				return
			}
			if existing != text {
				writeError(w, 409, "Один из ID уже сохранён с другим текстом. Используйте новый ID")
				return
			}
			duplicate++
			continue
		}
		pending++
		if pending > 1000 {
			writeError(w, 429, "В очереди уже 1000 обращений. Дождитесь обработки")
			return
		}
		accepted++
	}
	if tx.Commit(r.Context()) != nil {
		writeError(w, 503, "Не удалось завершить импорт")
		return
	}
	writeJSON(w, 202, map[string]any{"accepted": accepted, "duplicates": duplicate, "sampled_out": sampledOut})
}

type shadowItem struct {
	ID         int64              `json:"id"`
	Source     string             `json:"source"`
	Key        string             `json:"source_key"`
	Cohort     string             `json:"cohort"`
	TicketID   *int               `json:"ticket_id,omitempty"`
	Text       string             `json:"text"`
	State      string             `json:"state"`
	Prediction *shadow.Prediction `json:"prediction"`
	Review     *shadow.Review     `json:"review"`
	Revision   int64              `json:"revision"`
	Error      string             `json:"error"`
	Created    time.Time          `json:"created_at"`
	Finished   *time.Time         `json:"finished_at"`
}
type shadowFilters struct {
	Days                int
	State, Cohort, Mode string
}

func parseShadowFilters(r *http.Request) (shadowFilters, error) {
	f := shadowFilters{Days: 30, State: r.URL.Query().Get("state"), Cohort: r.URL.Query().Get("cohort"), Mode: r.URL.Query().Get("mode")}
	if raw := r.URL.Query().Get("days"); raw != "" {
		n, e := strconv.Atoi(raw)
		if e != nil || n < 1 || n > 90 {
			return f, errors.New("Период: 1–90 дней")
		}
		f.Days = n
	}
	if f.State != "" && !hasValue(f.State, "queued", "running", "completed", "failed", "cancelled") {
		return f, errors.New("Некорректное состояние")
	}
	if f.Cohort != "" && !hasValue(f.Cohort, "captured", "imported") {
		return f, errors.New("Некорректный источник выборки")
	}
	if f.Mode != "" && !hasValue(f.Mode, "local", "external", "local_fallback", "local_privacy", "blocked") {
		return f, errors.New("Некорректный режим анализа")
	}
	return f, nil
}

const shadowFilterSQL = `tenant_id=$1 AND created_at>=NOW()-$2::int*INTERVAL '1 day' AND ($3='' OR state=$3) AND ($4='' OR cohort=$4) AND ($5='' OR prediction->>'mode'=$5)`

func (h *TicketsHandler) ShadowItems(w http.ResponseWriter, r *http.Request) {
	if !qualityAdmin(w, r) {
		return
	}
	f, err := parseShadowFilters(r)
	if err != nil {
		writeError(w, 400, err.Error())
		return
	}
	before := int64(0)
	if raw := r.URL.Query().Get("before"); raw != "" {
		before, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || before < 1 {
			writeError(w, 400, "Некорректная страница")
			return
		}
	}
	rows, err := h.db.Query(r.Context(), `SELECT id,source,source_key,cohort,ticket_id,raw_text,state,prediction,review,review_revision,error,created_at,finished_at FROM ai_shadow_items WHERE `+shadowFilterSQL+` AND ($6::bigint=0 OR id<$6) ORDER BY id DESC LIMIT 101`, security.TenantID(r.Context()), f.Days, f.State, f.Cohort, f.Mode, before)
	if err != nil {
		writeError(w, 503, "Не удалось загрузить наблюдения")
		return
	}
	defer rows.Close()
	items := []shadowItem{}
	for rows.Next() {
		var item shadowItem
		var prediction, review []byte
		if rows.Scan(&item.ID, &item.Source, &item.Key, &item.Cohort, &item.TicketID, &item.Text, &item.State, &prediction, &review, &item.Revision, &item.Error, &item.Created, &item.Finished) != nil {
			writeError(w, 503, "Не удалось прочитать наблюдения")
			return
		}
		if prediction != nil && json.Unmarshal(prediction, &item.Prediction) != nil || review != nil && json.Unmarshal(review, &item.Review) != nil {
			writeError(w, 503, "Не удалось прочитать анализ")
			return
		}
		item.Text = security.MaskPII(item.Text).MaskedText
		if item.Prediction != nil {
			item.Prediction.Answer = security.MaskPII(item.Prediction.Answer).MaskedText
		}
		if item.Review != nil {
			item.Review.Comment = security.MaskPII(item.Review.Comment).MaskedText
		}
		items = append(items, item)
	}
	if rows.Err() != nil {
		writeError(w, 503, "Не удалось прочитать наблюдения")
		return
	}
	more := len(items) > 100
	if more {
		items = items[:100]
	}
	writeJSON(w, 200, map[string]any{"items": items, "has_more": more})
}
func (h *TicketsHandler) ReviewShadow(w http.ResponseWriter, r *http.Request) {
	if !qualityAdmin(w, r) {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("item"), 10, 64)
	if err != nil || id < 1 {
		writeError(w, 400, "Некорректное наблюдение")
		return
	}
	var input struct {
		Review   shadow.Review `json:"review"`
		Revision int64         `json:"revision"`
	}
	if !decodeDialogue(w, r, &input) {
		return
	}
	if input.Revision < 0 || input.Review.Validate() != nil {
		writeError(w, 400, "Проверьте решение специалиста")
		return
	}
	if input.Review.Department != "" {
		cfg := settings.LoadOrDefault(r.Context(), h.builderConfig)
		found := hasValue(input.Review.Department, "General", "Unassigned")
		for _, dept := range cfg.Departments {
			if dept.Name == input.Review.Department {
				found = true
			}
		}
		if !found {
			writeError(w, 400, "Выберите код отдела организации")
			return
		}
	}
	raw, _ := json.Marshal(input.Review)
	tag, err := h.db.Exec(r.Context(), `UPDATE ai_shadow_items SET review=$3::jsonb,reviewer=$4,review_revision=review_revision+1 WHERE tenant_id=$1 AND id=$2 AND state='completed' AND review_revision=$5 AND ($6::boolean IS NULL OR prediction->>'answer'<>'')`, security.TenantID(r.Context()), id, string(raw), principalID(r.Context()), input.Revision, input.Review.AnswerAcceptable)
	if err != nil {
		writeError(w, 503, "Не удалось сохранить решение")
		return
	}
	if tag.RowsAffected() == 0 {
		writeError(w, 409, "Анализ не завершён, ответ отсутствует или решение уже изменено. Обновите список")
		return
	}
	writeJSON(w, 200, map[string]any{"saved": true, "revision": input.Revision + 1})
}
func (h *TicketsHandler) ShadowReport(w http.ResponseWriter, r *http.Request) {
	if !qualityAdmin(w, r) {
		return
	}
	f, err := parseShadowFilters(r)
	if err != nil {
		writeError(w, 400, err.Error())
		return
	}
	s, err := h.loadShadow(r.Context(), security.TenantID(r.Context()))
	if err != nil {
		writeError(w, 503, "Не удалось загрузить настройки")
		return
	}
	rows, err := h.db.Query(r.Context(), `SELECT state,cohort,prediction,review,config_snapshot FROM ai_shadow_items WHERE `+shadowFilterSQL+` ORDER BY id DESC LIMIT 5001`, security.TenantID(r.Context()), f.Days, f.State, f.Cohort, f.Mode)
	if err != nil {
		writeError(w, 503, "Не удалось сформировать отчёт")
		return
	}
	defer rows.Close()
	records := []shadow.Record{}
	for rows.Next() {
		var record shadow.Record
		var p, v, c []byte
		if rows.Scan(&record.State, &record.Cohort, &p, &v, &c) != nil {
			writeError(w, 503, "Не удалось прочитать выборку")
			return
		}
		if p != nil && json.Unmarshal(p, &record.Prediction) != nil || v != nil && json.Unmarshal(v, &record.Review) != nil {
			writeError(w, 503, "Некорректное наблюдение")
			return
		}
		var cfg shadow.Config
		if c != nil && json.Unmarshal(c, &cfg) != nil {
			writeError(w, 503, "Некорректный снимок настроек")
			return
		}
		record.Prices = cfg.Prices
		records = append(records, record)
	}
	if rows.Err() != nil {
		writeError(w, 503, "Не удалось прочитать выборку")
		return
	}
	truncated := len(records) > 5000
	if truncated {
		records = records[:5000]
	}
	if r.URL.Query().Get("download") == "1" {
		w.Header().Set("Content-Disposition", `attachment; filename="shadow-report.json"`)
	}
	writeJSON(w, 200, map[string]any{"report": shadow.Summarize(records, s.Config), "days": f.Days, "truncated": truncated, "cohort": f.Cohort, "mode": f.Mode, "note": "Прогноз относится к проверенным ответам этой выборки, не является достигнутой экономией и не распространяется автоматически на всю организацию."})
}
