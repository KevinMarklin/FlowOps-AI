package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"unicode/utf8"

	"flowops-ai/internal/analyzer"
	"flowops-ai/internal/channels"
	"flowops-ai/internal/knowledge"
	"flowops-ai/internal/security"
	"flowops-ai/internal/settings"
)

type SmartHandler struct {
	draftStore    func(context.Context, importedArticle, string) (knowledgeDocument, error)
	base          *knowledge.Base
	analyzer      *analyzer.Analyzer
	generator     func(context.Context, string, string) (string, bool, error)
	builderConfig settings.Loader
	logger        *slog.Logger
}

func (h *SmartHandler) WithDraftStore(store func(context.Context, importedArticle, string) (knowledgeDocument, error)) *SmartHandler {
	h.draftStore = store
	return h
}

func (h *SmartHandler) WithBuilderConfig(loader settings.Loader) *SmartHandler {
	h.builderConfig = loader
	return h
}

func (h *SmartHandler) WithLogger(logger *slog.Logger) *SmartHandler {
	h.logger = logger
	return h
}

func NewSmartHandler(base *knowledge.Base, ticketAnalyzer *analyzer.Analyzer) *SmartHandler {
	h := &SmartHandler{base: base, analyzer: ticketAnalyzer, logger: slog.Default()}
	h.generator = func(ctx context.Context, prompt, input string) (string, bool, error) {
		return ticketAnalyzer.GenerateStructured(ctx, prompt, input)
	}
	return h
}

func (h *SmartHandler) logWarn(msg string, args ...any) {
	if h.logger != nil {
		h.logger.Warn(msg, args...)
	}
}

type importedArticle struct {
	Title      string   `json:"title"`
	Department string   `json:"department"`
	Keywords   []string `json:"keywords"`
	Content    string   `json:"content_markdown"`
}

const smartImportPrompt = `Ты аккуратный редактор корпоративной базы знаний. Разбей входной текст на 1–10 атомарных, самодостаточных статей: вопрос-ответ или пошаговая инструкция. Пиши строго на русском языке. Не добавляй фактов, которых нет в исходнике. Верни только JSON-объект {"articles":[...]}: массив articles содержит объекты со строковыми полями title, department, content_markdown и массивом keywords. Не включай персональные данные или плейсхолдеры маскирования как реальные данные.`

func (h *SmartHandler) SmartImport(w http.ResponseWriter, r *http.Request) {
	base, err := h.base.TenantBase(security.TenantID(r.Context()))
	if err != nil {
		writeError(w, 500, "failed to load tenant knowledge base")
		return
	}
	var input struct {
		RawText           string `json:"raw_text"`
		DefaultDepartment string `json:"default_department"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, security.MaxDocumentBytes+4096))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		writeError(w, 400, "invalid JSON body")
		return
	}
	input.RawText = strings.TrimSpace(input.RawText)
	if input.RawText == "" || len(input.RawText) > security.MaxDocumentBytes {
		writeError(w, 400, "raw_text is required and must fit within the document limit")
		return
	}
	if reason := security.CheckPromptInput(input.RawText, security.MaxDocumentBytes); reason != "" {
		writeError(w, 400, "source text requires manual security review")
		return
	}
	masked := security.MaskPII(input.RawText)
	var allowedDepts []settings.Department
	if h.builderConfig != nil {
		allowedDepts = settings.LoadOrDefault(r.Context(), h.builderConfig).Departments
	}
	defaultDept := resolveDepartmentCode(input.DefaultDepartment, allowedDepts, strings.TrimSpace(input.DefaultDepartment))
	if defaultDept == "" || !validDepartment(defaultDept) {
		defaultDept = "General"
	}
	articles := fallbackArticles(masked.MaskedText, defaultDept)
	usedLLM := false
	var rawAnswer string
	if analyzer.ExternalModelInputAllowed(input.RawText) {
		articles, usedLLM, rawAnswer, err = h.generateArticlesWithRaw(r.Context(), masked.MaskedText, defaultDept)
		if errors.Is(err, security.ErrWorkspaceSuspended) {
			writeWorkspaceSuspended(w, "Организация временно приостановлена: вызовы Yandex AI заблокированы.")
			return
		}
	}
	source := "yandex"
	if err != nil && usedLLM {
		h.logWarn("smart import LLM response failed, falling back to local split",
			"error", security.SafeLogError(err),
			"preview_len", len(rawAnswer),
			"preview", safeLogPreview(rawAnswer, 240),
		)
		articles = fallbackArticles(masked.MaskedText, defaultDept)
		source = "fallback"
	}
	if !usedLLM {
		if err != nil {
			h.logWarn("smart import LLM unavailable, falling back to local split", "error", security.SafeLogError(err))
		}
		source = "fallback"
	}
	if len(articles) < 1 || len(articles) > 10 {
		h.logWarn("smart import returned unexpected article count, falling back to local split", "count", len(articles))
		articles = fallbackArticles(masked.MaskedText, defaultDept)
		source = "fallback"
	}
	if len(articles) == 0 {
		writeError(w, 400, "the input did not contain importable knowledge")
		return
	}
	created := make([]knowledgeDocument, 0, len(articles))
	for _, article := range articles {
		article.Title = sanitizeKnowledgeTitle(article.Title)
		article.Content = formatDraftMarkdownNewlines(strings.TrimSpace(article.Content))
		if article.Title == "" && article.Content != "" {
			article.Title = sanitizeKnowledgeTitle(firstSentence(article.Content, 96))
		}
		article.Department = resolveDepartmentCode(article.Department, allowedDepts, defaultDept)
		if article.Department == "" || !validDepartment(article.Department) {
			article.Department = defaultDept
		}
		article.Keywords = sanitizeKnowledgeKeywords(article.Keywords, article.Title+" "+article.Content)
		if h.draftStore != nil {
			doc, err := h.draftStore(r.Context(), article, masked.MaskedText)
			if err == nil {
				created = append(created, doc)
			} else {
				h.logWarn("smart import draft store rejected article", "error", security.SafeLogError(err), "department", article.Department)
			}
			continue
		}
		doc, addErr := base.Add(article.Department, article.Title, article.Keywords, article.Content)
		if addErr != nil {
			h.logWarn("smart import base add rejected article", "error", security.SafeLogError(addErr), "department", article.Department)
			continue
		}
		created = append(created, knowledgeDocument{Filename: doc.Filename, Department: doc.Department, Title: doc.Title, Keywords: doc.Keywords, Content: doc.Content, Kind: doc.Kind, IncidentState: doc.IncidentState, ExpiresAt: doc.ExpiresAt})
	}
	if len(created) == 0 {
		writeError(w, 400, "generated articles failed knowledge validation")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"articles": created, "count": len(created), "source": source, "pii_masked_count": masked.MaskedCount, "pii_masked_types": masked.MaskedTypes})
}

func parseArticleObject(raw json.RawMessage) (importedArticle, bool) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil || len(obj) == 0 {
		return importedArticle{}, false
	}
	fields := lowercaseJSONMap(obj)
	var title, dept, content string
	if v, ok := firstJSONField(fields, "title", "heading", "name", "question", "topic", "заголовок", "название"); ok {
		title = decodeFlexibleString(v)
	}
	if v, ok := firstJSONField(fields, "department", "department_code", "dept", "отдел", "подразделение"); ok {
		dept = decodeFlexibleString(v)
	}
	if v, ok := firstJSONField(fields, "content_markdown", "content", "body", "text", "markdown", "answer", "instructions", "description", "содержание", "текст"); ok {
		content = decodeFlexibleString(v)
	}
	if content == "" {
		if v, ok := firstJSONField(fields, "steps", "шаги"); ok {
			steps := decodeFlexibleStringList(v)
			if len(steps) > 0 {
				var b strings.Builder
				for i, st := range steps {
					if i > 0 {
						b.WriteByte('\n')
					}
					b.WriteString(fmt.Sprintf("%d. %s", i+1, st))
				}
				content = b.String()
			}
		}
	}
	var keywords []string
	if v, ok := firstJSONField(fields, "keywords", "tags", "key_words", "ключевые_слова", "теги"); ok {
		keywords = decodeFlexibleKeywords(v)
	}
	content = strings.TrimSpace(content)
	title = strings.TrimSpace(title)
	if title == "" && content != "" {
		lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
		if m := markdownHeadingLine.FindStringSubmatch(strings.TrimSpace(lines[0])); len(m) > 1 {
			title = strings.TrimSpace(m[1])
		} else {
			title = firstSentence(content, 96)
		}
	}
	if title == "" || content == "" {
		return importedArticle{}, false
	}
	return importedArticle{
		Title:      title,
		Department: strings.TrimSpace(dept),
		Keywords:   keywords,
		Content:    content,
	}, true
}

func parseArticleListOrSingle(raw json.RawMessage) []importedArticle {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	var list []json.RawMessage
	if err := json.Unmarshal(raw, &list); err == nil {
		out := make([]importedArticle, 0, len(list))
		for _, item := range list {
			if art, ok := parseArticleObject(item); ok {
				out = append(out, art)
			}
		}
		return out
	}
	if art, ok := parseArticleObject(raw); ok {
		return []importedArticle{art}
	}
	return nil
}

func parseImportedArticles(rawAnswer string) ([]importedArticle, error) {
	cleaned := extractJSONObjectOrArray(rawAnswer)
	if cleaned == "" {
		return nil, fmt.Errorf("empty structured article response")
	}
	rawBytes := []byte(cleaned)
	// 1. Direct JSON array of article objects.
	if strings.HasPrefix(cleaned, "[") {
		var list []json.RawMessage
		if err := json.Unmarshal(rawBytes, &list); err != nil {
			return nil, fmt.Errorf("invalid structured article response: array decode: %w", err)
		}
		out := make([]importedArticle, 0, len(list))
		for _, item := range list {
			if art, ok := parseArticleObject(item); ok {
				out = append(out, art)
			}
		}
		if len(out) > 0 {
			return out, nil
		}
		return nil, fmt.Errorf("invalid structured article response: array had no valid articles")
	}
	// 2. JSON object: direct single article OR wrapper object (articles/items/data/article/...).
	var top map[string]json.RawMessage
	if err := json.Unmarshal(rawBytes, &top); err != nil {
		return nil, fmt.Errorf("invalid structured article response: object decode: %w", err)
	}
	fields := lowercaseJSONMap(top)
	for _, wrapperKey := range []string{"articles", "items", "data", "documents", "knowledge", "results", "result", "article", "document", "статьи", "инструкции"} {
		if v, ok := fields[wrapperKey]; ok {
			if out := parseArticleListOrSingle(v); len(out) > 0 {
				return out, nil
			}
		}
	}
	if art, ok := parseArticleObject(rawBytes); ok {
		return []importedArticle{art}, nil
	}
	// Fallback: inspect any remaining nested array/object key the model may have used.
	for _, v := range fields {
		if out := parseArticleListOrSingle(v); len(out) > 0 {
			return out, nil
		}
	}
	return nil, fmt.Errorf("invalid structured article response: no article fields found")
}

func (h *SmartHandler) generateArticles(ctx context.Context, text, department string) ([]importedArticle, bool, error) {
	articles, attempted, _, err := h.generateArticlesWithRaw(ctx, text, department)
	return articles, attempted, err
}

func (h *SmartHandler) generateArticlesWithRaw(ctx context.Context, text, department string) ([]importedArticle, bool, string, error) {
	systemPrompt := smartImportPrompt
	if h.builderConfig != nil {
		cfg := settings.LoadOrDefault(ctx, h.builderConfig)
		if len(cfg.Departments) > 0 {
			var depts strings.Builder
			depts.WriteString(" Допустимые коды отделов организации (используй именно латинский код в поле department): ")
			for i, d := range cfg.Departments {
				if i > 0 {
					depts.WriteString("; ")
				}
				depts.WriteString(strings.TrimSpace(d.Name))
				if desc := strings.TrimSpace(d.Description); desc != "" {
					depts.WriteString(" (" + desc + ")")
				}
			}
			depts.WriteString(".")
			systemPrompt += depts.String()
		}
	}
	prompt := fmt.Sprintf("Отдел по умолчанию: %s\n\nМатериал:\n%s", department, text)
	answer, attempted, err := h.generator(ctx, systemPrompt, prompt)
	if err != nil || !attempted {
		return nil, attempted, answer, err
	}
	articles, parseErr := parseImportedArticles(answer)
	if parseErr != nil || len(articles) < 1 || len(articles) > 10 {
		if parseErr == nil {
			parseErr = fmt.Errorf("unexpected article count: %d", len(articles))
		}
		return nil, true, answer, parseErr
	}
	return articles, true, answer, nil
}

var markdownHeadingLine = regexp.MustCompile(`^#{1,6}\s+(.+?)\s*#*$`)

func fallbackArticles(text, department string) []importedArticle {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	blocks := regexp.MustCompile(`\n\s*\n+`).Split(text, -1)
	articles := make([]importedArticle, 0, 10)
	for _, block := range blocks {
		block = strings.TrimSpace(block)
		if block == "" {
			continue
		}
		lines := strings.Split(block, "\n")
		title := ""
		if match := markdownHeadingLine.FindStringSubmatch(strings.TrimSpace(lines[0])); len(match) > 1 {
			title = strings.TrimSpace(match[1])
			lines = lines[1:]
		}
		content := strings.TrimSpace(strings.Join(lines, "\n"))
		if title == "" {
			title = firstSentence(block, 96)
		}
		if content == "" {
			content = block
		}
		if len(title) > 240 {
			end := 240
			for end > 0 && !utf8.ValidString(title[:end]) {
				end--
			}
			title = title[:end]
		}
		articles = append(articles, importedArticle{Title: title, Department: department, Keywords: extractKeywords(title + " " + content), Content: content})
		if len(articles) == 10 {
			break
		}
	}
	return articles
}

func firstSentence(text string, max int) string {
	text = strings.Join(strings.Fields(text), " ")
	if i := strings.IndexAny(text, ".!?\n"); i > 0 {
		text = text[:i]
	}
	runes := []rune(text)
	if len(runes) > max {
		text = string(runes[:max])
	}
	return strings.TrimSpace(text)
}

func (h *SmartHandler) Preview(w http.ResponseWriter, r *http.Request) {
	base, err := h.base.TenantBase(security.TenantID(r.Context()))
	if err != nil {
		writeError(w, 500, "failed to load tenant knowledge base")
		return
	}
	var input struct {
		Message string `json:"message"`
		Channel string `json:"channel"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, security.MaxTicketBytes+1024))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		writeError(w, 400, "invalid JSON body")
		return
	}
	input.Message = strings.TrimSpace(input.Message)
	if input.Message == "" || len(input.Message) > security.MaxTicketBytes {
		writeError(w, 400, "message is required and must fit within the ticket limit")
		return
	}
	if input.Channel != "telegram" && input.Channel != "max" && input.Channel != "email" {
		writeError(w, 400, "channel must be telegram, max or email")
		return
	}
	analysis := h.analyzer.AnalyzeSandbox(r.Context(), input.Message)
	config := settings.LoadOrDefault(r.Context(), h.builderConfig)
	answer := "Ваш вопрос передан специалисту поддержки."
	if analysis.RAGAnswer != nil {
		answer = channels.AppendSignature(*analysis.RAGAnswer, config.Signature)
	} else {
		answer = channels.BuilderEscalationReplyText(0, analysis.Department, config.HandoffTemplate)
	}
	autoReplied := analysis.RAGAnswer != nil
	var rendered string
	switch input.Channel {
	case "telegram":
		rendered = channels.FormatTelegramHTML(answer)
	case "max":
		rendered = channels.FormatMAX(answer)
	case "email":
		rendered = channels.FormatEmailPreview(input.Message, answer, autoReplied)
	}
	matched := ""
	if analysis.RAGAnswer != nil {
		if doc := base.FindRelevant(input.Message, analysis.Department); doc != nil {
			matched = doc.Title
		}
	}
	writeJSON(w, 200, map[string]any{"matched_kb_title": matched, "department": analysis.Department, "priority": analysis.Priority, "auto_replied": autoReplied, "rendered_preview": rendered, "pii_masked_count": security.MaskPII(input.Message).MaskedCount})
}
