package handlers

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"flowops-ai/internal/knowledge"
	"flowops-ai/internal/security"
	"flowops-ai/internal/settings"
)

// sanitizeJSONForDecode escapes literal control bytes (\n, \r, \t, <0x20)
// inside JSON double-quoted string literals and removes trailing commas before
// '}' or ']' — both common artifacts in real-world YandexGPT / aliceai-llm output.
func sanitizeJSONForDecode(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return raw
	}
	var out strings.Builder
	out.Grow(len(raw) + 16)
	inString := false
	escaped := false
	for i := 0; i < len(raw); i++ {
		b := raw[i]
		if inString {
			if escaped {
				out.WriteByte(b)
				escaped = false
				continue
			}
			switch b {
			case '\\':
				out.WriteByte(b)
				escaped = true
			case '"':
				out.WriteByte(b)
				inString = false
			case '\r':
				if i+1 < len(raw) && raw[i+1] == '\n' {
					continue
				}
				out.WriteString(`\r`)
			case '\n':
				out.WriteString(`\n`)
			case '\t':
				out.WriteString(`\t`)
			default:
				if b < 0x20 {
					out.WriteString(fmt.Sprintf(`\u%04x`, b))
				} else {
					out.WriteByte(b)
				}
			}
			continue
		}
		if b == '"' {
			inString = true
			out.WriteByte(b)
			continue
		}
		if b == ',' {
			j := i + 1
			for j < len(raw) && (raw[j] == ' ' || raw[j] == '\t' || raw[j] == '\r' || raw[j] == '\n') {
				j++
			}
			if j < len(raw) && (raw[j] == '}' || raw[j] == ']') {
				continue
			}
		}
		out.WriteByte(b)
	}
	return out.String()
}

func stripMarkdownFence(raw string) string {
	s := strings.TrimSpace(raw)
	if idx := strings.Index(s, "```"); idx >= 0 {
		rest := s[idx+3:]
		if nl := strings.IndexByte(rest, '\n'); nl >= 0 {
			lang := strings.TrimSpace(rest[:nl])
			if lang == "" || strings.EqualFold(lang, "json") || strings.EqualFold(lang, "markdown") || strings.EqualFold(lang, "md") {
				body := rest[nl+1:]
				if end := strings.Index(body, "```"); end >= 0 {
					return strings.TrimSpace(body[:end])
				}
			}
		} else if end := strings.LastIndex(rest, "```"); end > 0 {
			inner := strings.TrimSpace(rest[:end])
			inner = strings.TrimSpace(strings.TrimPrefix(inner, "json"))
			return inner
		}
	}
	return s
}

func extractJSONObject(raw string) string {
	s := stripMarkdownFence(raw)
	sanitized := sanitizeJSONForDecode(s)
	if json.Valid([]byte(sanitized)) && strings.HasPrefix(sanitized, "{") {
		return sanitized
	}
	for _, candidateBase := range []string{s, strings.TrimSpace(raw)} {
		if start := strings.IndexByte(candidateBase, '{'); start >= 0 {
			if end := strings.LastIndexByte(candidateBase, '}'); end > start {
				candidate := sanitizeJSONForDecode(candidateBase[start : end+1])
				if json.Valid([]byte(candidate)) {
					return candidate
				}
			}
		}
	}
	return sanitized
}

func extractJSONObjectOrArray(raw string) string {
	s := stripMarkdownFence(raw)
	sanitized := sanitizeJSONForDecode(s)
	if json.Valid([]byte(sanitized)) && (strings.HasPrefix(sanitized, "{") || strings.HasPrefix(sanitized, "[")) {
		return sanitized
	}
	for _, candidateBase := range []string{s, strings.TrimSpace(raw)} {
		objStart, arrStart := strings.IndexByte(candidateBase, '{'), strings.IndexByte(candidateBase, '[')
		if arrStart >= 0 && (objStart < 0 || arrStart < objStart) {
			if end := strings.LastIndexByte(candidateBase, ']'); end > arrStart {
				if candidate := sanitizeJSONForDecode(candidateBase[arrStart : end+1]); json.Valid([]byte(candidate)) {
					return candidate
				}
			}
		}
		if objStart >= 0 {
			if end := strings.LastIndexByte(candidateBase, '}'); end > objStart {
				if candidate := sanitizeJSONForDecode(candidateBase[objStart : end+1]); json.Valid([]byte(candidate)) {
					return candidate
				}
			}
		}
		if arrStart >= 0 {
			if end := strings.LastIndexByte(candidateBase, ']'); end > arrStart {
				if candidate := sanitizeJSONForDecode(candidateBase[arrStart : end+1]); json.Valid([]byte(candidate)) {
					return candidate
				}
			}
		}
	}
	return sanitized
}

func lowercaseJSONMap(raw map[string]json.RawMessage) map[string]json.RawMessage {
	out := make(map[string]json.RawMessage, len(raw))
	for k, v := range raw {
		lower := strings.ToLower(strings.TrimSpace(k))
		if _, exists := out[lower]; !exists {
			out[lower] = v
		}
	}
	return out
}

func firstJSONField(m map[string]json.RawMessage, keys ...string) (json.RawMessage, bool) {
	for _, k := range keys {
		if v, ok := m[strings.ToLower(k)]; ok {
			trimmed := strings.TrimSpace(string(v))
			if trimmed != "" && trimmed != "null" {
				return v, true
			}
		}
	}
	return nil, false
}

func decodeFlexibleString(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return strings.TrimSpace(s)
	}
	var b bool
	if err := json.Unmarshal(raw, &b); err == nil {
		return ""
	}
	var num json.Number
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.UseNumber()
	if err := dec.Decode(&num); err == nil && num.String() != "" {
		return num.String()
	}
	var list []json.RawMessage
	if err := json.Unmarshal(raw, &list); err == nil {
		parts := make([]string, 0, len(list))
		for _, item := range list {
			if part := decodeFlexibleString(item); part != "" {
				parts = append(parts, part)
			}
		}
		return strings.Join(parts, "\n")
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err == nil {
		lower := lowercaseJSONMap(obj)
		for _, key := range []string{"id", "code", "text", "value", "content", "content_markdown", "markdown", "reason", "summary", "reply", "name", "title", "question"} {
			if v, ok := lower[key]; ok {
				if val := decodeFlexibleString(v); val != "" {
					return val
				}
			}
		}
	}
	return ""
}

func decodeFlexibleStringList(raw json.RawMessage) []string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return []string{}
	}
	var list []json.RawMessage
	if err := json.Unmarshal(raw, &list); err == nil {
		out := make([]string, 0, len(list))
		for _, item := range list {
			if val := decodeFlexibleString(item); val != "" {
				out = append(out, val)
			}
		}
		return out
	}
	if single := decodeFlexibleString(raw); single != "" {
		return []string{single}
	}
	return []string{}
}

func decodeFlexibleKeywords(raw json.RawMessage) []string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return []string{}
	}
	var list []json.RawMessage
	if err := json.Unmarshal(raw, &list); err == nil {
		out := make([]string, 0, len(list))
		for _, item := range list {
			val := decodeFlexibleString(item)
			for _, part := range splitKeywordPieces(val) {
				out = append(out, part)
			}
		}
		return out
	}
	if single := decodeFlexibleString(raw); single != "" {
		return splitKeywordPieces(single)
	}
	return []string{}
}

func splitKeywordPieces(s string) []string {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	parts := strings.FieldsFunc(s, func(r rune) bool {
		return r == ',' || r == ';' || r == '\n' || r == '\r'
	})
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(strings.Trim(p, `"'•-* `))
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

var ticketIDDigitsPattern = regexp.MustCompile(`^(?:ticket:|#|№)?\s*(\d+)$`)

// decodeFlexibleTicketIDs extracts integer ticket IDs from JSON arrays of ints
// or strings (e.g. [31, 32], ["31", "#32"], "31, 32"). Returns (ids, hadInvalid).
func decodeFlexibleTicketIDs(raw json.RawMessage) ([]int, bool) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil, false
	}
	parseOne := func(s string) (int, bool) {
		s = strings.TrimSpace(s)
		if s == "" {
			return 0, false
		}
		if n, err := strconv.Atoi(s); err == nil && n > 0 {
			return n, true
		}
		if m := ticketIDDigitsPattern.FindStringSubmatch(strings.ToLower(s)); len(m) == 2 {
			if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
				return n, true
			}
		}
		return 0, false
	}
	var list []json.RawMessage
	if err := json.Unmarshal(raw, &list); err == nil {
		ids := make([]int, 0, len(list))
		hadInvalid := false
		for _, item := range list {
			val := decodeFlexibleString(item)
			if val == "" {
				continue
			}
			if n, ok := parseOne(val); ok {
				ids = append(ids, n)
			} else {
				hadInvalid = true
			}
		}
		return ids, hadInvalid
	}
	if single := decodeFlexibleString(raw); single != "" {
		ids := []int{}
		hadInvalid := false
		for _, piece := range splitKeywordPieces(single) {
			if n, ok := parseOne(piece); ok {
				ids = append(ids, n)
			} else {
				hadInvalid = true
			}
		}
		return ids, hadInvalid
	}
	return nil, true
}

var parenDeptCodePattern = regexp.MustCompile(`\(([A-Za-z][A-Za-z0-9_-]{1,30})\)`)

var departmentAliasMap = map[string]string{
	"it":           "IT",
	"ит":           "IT",
	"ит-поддержка": "IT",
	"ит поддержка": "IT",
	"it-поддержка": "IT",
	"it поддержка": "IT",
	"дцт":          "IT",
	"дирекция цифровых технологий": "IT",
	"информационные технологии":    "IT",
	"техническая поддержка":        "IT",
	"техподдержка":                 "IT",
	"hr":                           "HR",
	"уко":                          "HR",
	"управление кадрового обеспечения": "HR",
	"кадры":            "HR",
	"кадровые вопросы": "HR",
	"отдел кадров":     "HR",
	"hr и кадры":       "HR",
	"accounting":       "Accounting",
	"убуио":            "Accounting",
	"бухгалтерия":      "Accounting",
	"бухгалтерию":      "Accounting",
	"управление бухгалтерского учета и отчетности": "Accounting",
	"управление бухгалтерского учёта и отчётности": "Accounting",
	"facilities": "Facilities",
	"ахо":        "Facilities",
	"ахо и офис": "Facilities",
	"офис и ахо": "Facilities",
	"административно-хозяйственный отдел": "Facilities",
	"хозяйственный отдел":                 "Facilities",
	"academic":                            "Academic",
	"учебный отдел":                       "Academic",
	"учебный офис":                        "Academic",
	"студенческий офис":                   "Academic",
	"студенческий офис и деканаты":        "Academic",
	"деканат":                             "Academic",
	"деканаты":                            "Academic",
	"обучающиеся":                         "Academic",
	"records":                             "Records",
	"документооборот":                     "Records",
	"канцелярия":                          "Records",
	"approvals":                           "Approvals",
	"согласования":                        "Approvals",
	"межподразделенческие согласования": "Approvals",
	"billing":            "Billing",
	"биллинг":            "Billing",
	"финансы и биллинг":  "Billing",
	"оплата":             "Billing",
	"general":            "General",
	"общее":              "General",
	"общий отдел":        "General",
	"общее / без отдела": "General",
}

// resolveDepartmentCode maps an LLM-emitted department label (canonical code,
// localized Russian department name, abbreviation, or description) to a valid
// canonical code from allowed departments, or falls back to fallback.
func resolveDepartmentCode(raw string, allowed []settings.Department, fallback string) string {
	cleaned := strings.TrimSpace(strings.Trim(raw, `"' «»`))
	lower := strings.ToLower(cleaned)
	switch lower {
	case "", "null", "none", "нет", "n/a", "-", "пусто", "unassigned", "не назначен":
		return fallback
	}
	allowedByLower := make(map[string]string, len(allowed))
	for _, d := range allowed {
		name := strings.TrimSpace(d.Name)
		if name != "" {
			allowedByLower[strings.ToLower(name)] = name
		}
	}
	matchAllowed := func(code string) (string, bool) {
		if code == "" {
			return "", false
		}
		if len(allowedByLower) == 0 {
			if validDepartment(code) {
				return code, true
			}
			return "", false
		}
		if canonical, ok := allowedByLower[strings.ToLower(code)]; ok {
			return canonical, true
		}
		if strings.EqualFold(code, "General") {
			return "General", true
		}
		return "", false
	}

	if canonical, ok := matchAllowed(cleaned); ok {
		return canonical
	}
	// Check parenthetical code like "ДЦТ (IT)" or "УКО (HR)".
	if m := parenDeptCodePattern.FindStringSubmatch(cleaned); len(m) == 2 {
		if canonical, ok := matchAllowed(m[1]); ok {
			return canonical
		}
	}
	// Check exact / substring match against configured department descriptions.
	for _, d := range allowed {
		desc := strings.ToLower(strings.TrimSpace(d.Description))
		if desc == "" {
			continue
		}
		if desc == lower || (len([]rune(lower)) >= 3 && (strings.Contains(desc, lower) || strings.Contains(lower, desc))) {
			return strings.TrimSpace(d.Name)
		}
		if head, _, hasSemi := strings.Cut(desc, ";"); hasSemi {
			head = strings.TrimSpace(head)
			if head != "" && (head == lower || (len([]rune(lower)) >= 3 && (strings.Contains(head, lower) || strings.Contains(lower, head)))) {
				return strings.TrimSpace(d.Name)
			}
		}
	}
	// Check built-in Russian alias table (exact, then phrase match).
	if code, ok := departmentAliasMap[lower]; ok {
		if canonical, ok := matchAllowed(code); ok {
			return canonical
		}
	}
	for alias, code := range departmentAliasMap {
		if len([]rune(alias)) >= 4 && strings.Contains(lower, alias) {
			if canonical, ok := matchAllowed(code); ok {
				return canonical
			}
		}
	}
	// Try knowledge.NormalizeDepartment as a last check.
	if norm := knowledge.NormalizeDepartment(cleaned); norm != "" {
		if canonical, ok := matchAllowed(norm); ok {
			return canonical
		}
	}
	return fallback
}

func sanitizeKnowledgeTitle(title string) string {
	title = strings.Join(strings.Fields(strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ", "\t", " ").Replace(title)), " ")
	title = strings.TrimSpace(strings.TrimPrefix(title, "#"))
	title = strings.TrimSpace(title)
	if len(title) <= 220 {
		return title
	}
	end := 220
	for end > 0 && !utf8.ValidString(title[:end]) {
		end--
	}
	cut := title[:end]
	if sp := strings.LastIndexByte(cut, ' '); sp > 120 {
		cut = cut[:sp]
	}
	return strings.TrimSpace(cut)
}

func sanitizeKnowledgeKeywords(keywords []string, fallbackText string) []string {
	seen := make(map[string]bool, len(keywords))
	clean := make([]string, 0, min(len(keywords), 32))
	for _, kw := range keywords {
		kw = strings.Join(strings.Fields(strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ", "\t", " ").Replace(kw)), " ")
		kw = strings.TrimSpace(strings.Trim(kw, `"'`))
		if kw == "" || len(kw) > 100 || strings.Contains(kw, "http://") || strings.Contains(kw, "https://") {
			continue
		}
		lower := strings.ToLower(kw)
		if seen[lower] {
			continue
		}
		seen[lower] = true
		clean = append(clean, kw)
		if len(clean) >= 32 {
			break
		}
	}
	if len(clean) == 0 && strings.TrimSpace(fallbackText) != "" {
		return extractKeywords(fallbackText)
	}
	return clean
}

func safeLogPreview(raw string, maxRunes int) string {
	if maxRunes <= 0 {
		maxRunes = 200
	}
	masked := security.MaskPII(raw).MaskedText
	masked = strings.Join(strings.Fields(strings.NewReplacer("\r", " ", "\n", " ").Replace(masked)), " ")
	runes := []rune(masked)
	if len(runes) > maxRunes {
		return string(runes[:maxRunes]) + "…"
	}
	return masked
}
