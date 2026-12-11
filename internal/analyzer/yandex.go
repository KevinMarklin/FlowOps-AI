package analyzer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flowops-ai/internal/security"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"flowops-ai/internal/settings"
)

const yandexBaseURL = "https://ai.api.cloud.yandex.net/v1"

func yandexConfig() (folder, model string, err error) {
	folder = strings.TrimSpace(os.Getenv("YANDEX_FOLDER_ID"))
	model = strings.TrimSpace(os.Getenv("YANDEX_MODEL"))
	if folder == "" || strings.ContainsAny(folder, "/\r\n\t ") {
		return "", "", fmt.Errorf("YANDEX_FOLDER_ID must contain a folder ID")
	}
	if model == "" {
		model = "aliceai-llm"
	}
	if !strings.HasPrefix(model, "gpt://") {
		model = "gpt://" + folder + "/" + model
	}
	if !strings.HasPrefix(model, "gpt://"+folder+"/") || strings.ContainsAny(model, "\r\n\t ") || strings.TrimPrefix(model, "gpt://"+folder+"/") == "" {
		return "", "", fmt.Errorf("YANDEX_MODEL must belong to YANDEX_FOLDER_ID")
	}
	return folder, model, nil
}

func (a *Analyzer) analyzeWithYandex(ctx context.Context, text string, config settings.BuilderConfig) (Result, error) {
	folder, model, err := yandexConfig()
	if err != nil {
		return Result{}, err
	}
	return a.analyzeWithCompatible(ctx, text, config, yandexBaseURL, model, strings.TrimSpace(os.Getenv("YANDEX_API_KEY")), folder)
}

// GenerateStructured is the shared Yandex-only generation path for Copilot,
// knowledge drafts and optimization. Callers validate their domain schema.
func (a *Analyzer) GenerateStructured(ctx context.Context, systemPrompt, userText string) (string, bool, error) {
	if err := security.CheckWorkspaceActive(ctx, a.policyDB, security.TenantID(ctx)); err != nil {
		if errors.Is(err, security.ErrWorkspaceSuspended) {
			return "", false, err
		}
		return "", false, nil
	}
	masked := security.MaskPII(userText)
	if !sensitiveModelInputAllowed(userText, masked) || !providerAllowed("yandex") || strings.TrimSpace(os.Getenv("YANDEX_API_KEY")) == "" {
		return "", false, nil
	}
	policy, policyErr := a.aiPolicy(ctx)
	if errors.Is(policyErr, security.ErrWorkspaceSuspended) {
		return "", false, policyErr
	}
	if policyErr != nil || policy.DenyPersonalData && masked.MaskedCount > 0 {
		return "", false, nil
	}
	return a.callYandexStructured(ctx, systemPrompt, masked.MaskedText)
}

// GenerateStructuredPrechecked executes Yandex structured generation for inputs
// whose untrusted user portions were already policy-checked and PII-masked by
// the caller (e.g. JSON envelopes or prompts including trusted KB articles).
func (a *Analyzer) GenerateStructuredPrechecked(ctx context.Context, systemPrompt, safeUserText string) (string, bool, error) {
	if err := security.CheckWorkspaceActive(ctx, a.policyDB, security.TenantID(ctx)); err != nil {
		if errors.Is(err, security.ErrWorkspaceSuspended) {
			return "", false, err
		}
		return "", false, nil
	}
	if !providerAllowed("yandex") || strings.TrimSpace(os.Getenv("YANDEX_API_KEY")) == "" {
		return "", false, nil
	}
	if _, policyErr := a.aiPolicy(ctx); policyErr != nil {
		if errors.Is(policyErr, security.ErrWorkspaceSuspended) {
			return "", false, policyErr
		}
		return "", false, nil
	}
	return a.callYandexStructured(ctx, systemPrompt, safeUserText)
}

// callYandexStructured executes a governed structured Yandex completion for
// inputs whose untrusted user portions were already policy-checked and masked.
func (a *Analyzer) callYandexStructured(ctx context.Context, systemPrompt, safeUserText string) (string, bool, error) {
	if err := security.CheckWorkspaceActive(ctx, a.policyDB, security.TenantID(ctx)); err != nil {
		if errors.Is(err, security.ErrWorkspaceSuspended) {
			return "", false, err
		}
		return "", false, nil
	}
	if localOnly(ctx) {
		return "", false, nil
	}
	if !providerAllowed("yandex") || strings.TrimSpace(os.Getenv("YANDEX_API_KEY")) == "" {
		return "", false, nil
	}
	folder, model, err := yandexConfig()
	if err != nil {
		return "", false, err
	}
	if !a.acquireGovernedSlot(ctx) {
		return "", false, nil
	}
	defer func() { <-a.llmSlots }()
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	payload := map[string]any{"model": model, "temperature": 0.1, "max_tokens": 4096, "response_format": map[string]string{"type": "json_object"}, "messages": []map[string]string{{"role": "system", "content": systemPrompt + "\nReturn exactly one JSON object."}, {"role": "user", "content": safeUserText}}}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", false, err
	}
	req, err := newProviderRequest(ctx, http.MethodPost, yandexBaseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return "", false, err
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(os.Getenv("YANDEX_API_KEY")))
	req.Header.Set("OpenAI-Project", folder)
	req.Header.Set("x-data-logging-enabled", "false")
	req.Header.Set("Content-Type", "application/json")
	response, err := a.doProviderRequest(req)
	if err != nil {
		return "", true, fmt.Errorf("Yandex generation request failed: %w", err)
	}
	defer response.Body.Close()
	raw, err := readProviderBody(response.Body)
	if err != nil {
		return "", true, err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return "", true, fmt.Errorf("Yandex generation status %d", response.StatusCode)
	}
	var envelope struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
	}
	if err = json.Unmarshal(raw, &envelope); err != nil || len(envelope.Choices) != 1 {
		return "", true, fmt.Errorf("invalid Yandex response envelope")
	}
	choice := envelope.Choices[0]
	content := stripJSONCodeFence(choice.Message.Content)
	if choice.FinishReason == "length" || !json.Valid([]byte(content)) || !strings.HasPrefix(content, "{") {
		return "", true, fmt.Errorf("invalid or truncated Yandex JSON response")
	}
	return content, true, nil
}

func stripJSONCodeFence(content string) string {
	content = strings.TrimSpace(content)
	if start := strings.Index(content, "```"); start >= 0 {
		rest := content[start+3:]
		if nl := strings.IndexByte(rest, '\n'); nl >= 0 {
			lang := strings.TrimSpace(rest[:nl])
			if lang == "" || strings.EqualFold(lang, "json") {
				rest = rest[nl+1:]
				if end := strings.Index(rest, "```"); end >= 0 {
					content = strings.TrimSpace(rest[:end])
				}
			}
		} else if end := strings.LastIndex(rest, "```"); end > 0 {
			inner := strings.TrimSpace(rest[:end])
			inner = strings.TrimSpace(strings.TrimPrefix(inner, "json"))
			content = inner
		}
	}
	sanitized := sanitizeJSONStringControls(content)
	if json.Valid([]byte(sanitized)) && strings.HasPrefix(sanitized, "{") {
		return sanitized
	}
	if start := strings.IndexByte(content, '{'); start >= 0 {
		if end := strings.LastIndexByte(content, '}'); end > start {
			candidate := sanitizeJSONStringControls(strings.TrimSpace(content[start : end+1]))
			if json.Valid([]byte(candidate)) {
				return candidate
			}
		}
	}
	return sanitized
}

// sanitizeJSONStringControls escapes raw control bytes (\n, \r, \t, <0x20)
// emitted inside double-quoted JSON strings and strips trailing commas before
// '}' or ']' so valid model payloads with multiline markdown still parse.
func sanitizeJSONStringControls(raw string) string {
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
