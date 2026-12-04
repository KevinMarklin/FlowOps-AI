package analyzer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"flowops-ai/internal/knowledge"
	"flowops-ai/internal/security"
)

const yandexEmbeddingURL = "https://llm.api.cloud.yandex.net/foundationModels/v1/textEmbedding"

type embeddingCacheKey struct {
	articleID string
	updatedAt int64
}

type embeddingCache struct {
	mu      sync.Mutex
	maxSize int
	items   map[embeddingCacheKey][]float64
}

func newEmbeddingCache(maxSize int) *embeddingCache {
	if maxSize <= 0 {
		maxSize = 500
	}
	return &embeddingCache{maxSize: maxSize, items: make(map[embeddingCacheKey][]float64)}
}

func (c *embeddingCache) get(key embeddingCacheKey) ([]float64, bool) {
	if c == nil {
		return nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	vec, ok := c.items[key]
	return vec, ok
}

func (c *embeddingCache) put(key embeddingCacheKey, vec []float64) {
	if c == nil || len(vec) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.items) >= c.maxSize {
		for existing := range c.items {
			delete(c.items, existing)
			break
		}
	}
	c.items[key] = vec
}

func (a *Analyzer) embeddingsEnabled(ctx context.Context, rawText string) (string, string, bool) {
	if localOnly(ctx) {
		return "", "", false
	}
	if strings.EqualFold(strings.TrimSpace(os.Getenv("FLOWOPS_HYBRID_SEARCH")), "false") ||
		strings.EqualFold(strings.TrimSpace(os.Getenv("FLOWOPS_AI_EMBEDDINGS")), "false") {
		return "", "", false
	}
	if !providerAllowed("yandex") {
		return "", "", false
	}
	apiKey := strings.TrimSpace(os.Getenv("YANDEX_API_KEY"))
	folder := strings.TrimSpace(os.Getenv("YANDEX_FOLDER_ID"))
	if apiKey == "" || folder == "" || strings.ContainsAny(folder, "/\r\n\t ") {
		return "", "", false
	}
	masked := security.MaskPII(rawText)
	if !sensitiveModelInputAllowed(rawText, masked) {
		return "", "", false
	}
	policy, err := a.aiPolicy(ctx)
	if err != nil || policy.Mode == "manual" || (policy.DenyPersonalData && masked.MaskedCount > 0) {
		return "", "", false
	}
	return apiKey, folder, true
}

func (a *Analyzer) fetchYandexEmbedding(ctx context.Context, apiKey, folder, modelSuffix, text string) ([]float64, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, fmt.Errorf("empty embedding text")
	}
	runes := []rune(text)
	if len(runes) > 2000 {
		text = string(runes[:2000])
	}
	payload := map[string]string{
		"modelUri": "emb://" + folder + "/" + modelSuffix,
		"text":     text,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := newProviderRequest(ctx, http.MethodPost, yandexEmbeddingURL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Api-Key "+apiKey)
	req.Header.Set("x-folder-id", folder)
	req.Header.Set("x-data-logging-enabled", "false")
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.doProviderRequest(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := readProviderBody(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("Yandex embedding status %d", resp.StatusCode)
	}
	var parsed struct {
		Embedding []float64 `json:"embedding"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil || len(parsed.Embedding) == 0 {
		return nil, fmt.Errorf("invalid Yandex embedding response")
	}
	return parsed.Embedding, nil
}

func cosineSimilarity(a, b []float64) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	var dot, normA, normB float64
	for i := range a {
		dot += a[i] * b[i]
		normA += a[i] * a[i]
		normB += b[i] * b[i]
	}
	if normA == 0 || normB == 0 {
		return 0
	}
	return dot / (math.Sqrt(normA) * math.Sqrt(normB))
}

// findRelevantHybrid combines deterministic lexical KB matching with optional
// Yandex Cloud Foundation Models embeddings reranking. When keys are absent,
// disabled, or unavailable, it seamlessly returns the lexical match.
func (a *Analyzer) findRelevantHybrid(ctx context.Context, base *knowledge.Base, rawText, department string) *knowledge.Document {
	if base == nil {
		return nil
	}
	candidates := base.FindCandidates(rawText, department)
	if len(candidates) == 0 {
		return nil
	}
	lexicalBestIdx, lexicalMaxScore := -1, 0
	for i, c := range candidates {
		if c.Score > lexicalMaxScore {
			lexicalBestIdx, lexicalMaxScore = i, c.Score
		}
	}
	var lexicalBest *knowledge.Document
	if lexicalBestIdx >= 0 {
		doc := candidates[lexicalBestIdx].Document
		lexicalBest = &doc
	}
	apiKey, folder, enabled := a.embeddingsEnabled(ctx, rawText)
	if !enabled || a.client == nil {
		return lexicalBest
	}
	if a.embCache == nil {
		a.embCache = newEmbeddingCache(500)
	}
	embCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	maxCandidates := len(candidates)
	if maxCandidates > 20 {
		maxCandidates = 20
	}
	maskedQuery := security.MaskPII(rawText).MaskedText
	docVecs := make([][]float64, maxCandidates)
	var (
		queryVec []float64
		queryErr error
		wg       sync.WaitGroup
	)
	sem := make(chan struct{}, 6)

	wg.Add(1)
	go func() {
		defer wg.Done()
		sem <- struct{}{}
		defer func() { <-sem }()
		queryVec, queryErr = a.fetchYandexEmbedding(embCtx, apiKey, folder, "text-search-query/latest", maskedQuery)
	}()

	for i := 0; i < maxCandidates; i++ {
		doc := candidates[i].Document
		cacheKey := embeddingCacheKey{articleID: doc.Filename, updatedAt: doc.UpdatedAt.UnixNano()}
		if cached, ok := a.embCache.get(cacheKey); ok {
			docVecs[i] = cached
			continue
		}
		wg.Add(1)
		go func(idx int, d knowledge.Document, key embeddingCacheKey) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-embCtx.Done():
				return
			}
			docText := strings.TrimSpace(d.Title + "\n" + strings.Join(d.Keywords, ", ") + "\n" + d.Content)
			vec, err := a.fetchYandexEmbedding(embCtx, apiKey, folder, "text-search-doc/latest", docText)
			if err != nil {
				return
			}
			a.embCache.put(key, vec)
			docVecs[idx] = vec
		}(i, doc, cacheKey)
	}
	wg.Wait()
	if queryErr != nil || len(queryVec) == 0 {
		return lexicalBest
	}

	bestIdx := -1
	bestCombined := 0.0
	for i := 0; i < maxCandidates; i++ {
		docVec := docVecs[i]
		if len(docVec) == 0 {
			continue
		}
		sim := cosineSimilarity(queryVec, docVec)
		lexScore := candidates[i].Score
		if lexScore == 0 && sim < 0.48 {
			continue
		}
		normLex := 0.0
		if lexicalMaxScore > 0 {
			normLex = float64(lexScore) / float64(lexicalMaxScore)
		}
		combined := 0.82*sim + 0.18*normLex
		if lexScore == 0 {
			combined = sim
		}
		if combined > bestCombined {
			bestCombined = combined
			bestIdx = i
		}
	}
	if bestIdx < 0 {
		return lexicalBest
	}
	chosen := candidates[bestIdx].Document
	chosen.Keywords = append([]string(nil), chosen.Keywords...)
	return &chosen
}
