package embedder

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Embedder converts a text query (English or Vietnamese) into an L2-normalized embedding vector.
type Embedder interface {
	EmbedQuery(ctx context.Context, text string) ([]float32, error)
	Enabled() bool
}

// HFEmbedder calls Hugging Face Inference API (BAAI/bge-m3) or an optional local ONNX HTTP endpoint.
type HFEmbedder struct {
	apiToken   string
	endpoint   string
	httpClient *http.Client

	mu    sync.RWMutex
	cache map[string][]float32
}

func NewHFEmbedder(apiToken, modelID, customURL string) *HFEmbedder {
	endpoint := strings.TrimSpace(customURL)
	if endpoint == "" && modelID != "" {
		endpoint = "https://router.huggingface.co/hf-inference/models/" + strings.TrimLeft(modelID, "/") + "/pipeline/feature-extraction"
	}
	return &HFEmbedder{
		apiToken:   strings.TrimSpace(apiToken),
		endpoint:   endpoint,
		httpClient: &http.Client{Timeout: 20 * time.Second},
		cache:      make(map[string][]float32),
	}
}

func (e *HFEmbedder) Enabled() bool {
	if e == nil || e.endpoint == "" {
		return false
	}
	// Custom local endpoint may not require an HF token.
	if !strings.Contains(e.endpoint, "huggingface.co") {
		return true
	}
	return e.apiToken != ""
}

func (e *HFEmbedder) EmbedQuery(ctx context.Context, text string) ([]float32, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, errors.New("empty query text")
	}
	if !e.Enabled() {
		return nil, errors.New("embedder not configured")
	}

	cacheKey := strings.ToLower(text)
	e.mu.RLock()
	if vec, ok := e.cache[cacheKey]; ok {
		e.mu.RUnlock()
		out := make([]float32, len(vec))
		copy(out, vec)
		return out, nil
	}
	e.mu.RUnlock()

	payload, err := json.Marshal(map[string]any{
		"inputs":  text,
		"options": map[string]any{"wait_for_model": true},
	})
	if err != nil {
		return nil, err
	}

	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.endpoint, bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		if e.apiToken != "" {
			req.Header.Set("Authorization", "Bearer "+e.apiToken)
		}

		resp, err := e.httpClient.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		resp.Body.Close()

		if resp.StatusCode == http.StatusServiceUnavailable && attempt == 0 {
			lastErr = fmt.Errorf("HF model loading (503): %s", string(body))
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(1500 * time.Millisecond):
			}
			continue
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("embedder HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
		}

		vec, err := parseEmbeddingResponse(body)
		if err != nil {
			return nil, err
		}
		for _, x := range vec {
			if math.IsNaN(float64(x)) || math.IsInf(float64(x), 0) {
				return nil, errors.New("embedder returned non-finite float value")
			}
		}
		vec = l2Normalize(vec)

		e.mu.Lock()
		if len(e.cache) > 2048 {
			e.cache = make(map[string][]float32)
		}
		e.cache[cacheKey] = vec
		e.mu.Unlock()

		out := make([]float32, len(vec))
		copy(out, vec)
		return out, nil
	}
	return nil, lastErr
}

// parseEmbeddingResponse handles 1D ([f...]), 2D ([[f...]]), 3D (token-level mean pool), or {"embedding": [...]}.
func parseEmbeddingResponse(raw []byte) ([]float32, error) {
	var obj struct {
		Embedding []float32 `json:"embedding"`
	}
	if err := json.Unmarshal(raw, &obj); err == nil && len(obj.Embedding) > 0 {
		return obj.Embedding, nil
	}

	var flat []float32
	if err := json.Unmarshal(raw, &flat); err == nil && len(flat) > 0 {
		return flat, nil
	}

	var mat [][]float32
	if err := json.Unmarshal(raw, &mat); err == nil && len(mat) > 0 && len(mat[0]) > 0 {
		if len(mat) == 1 {
			return mat[0], nil
		}
		return meanPool(mat), nil
	}

	var cube [][][]float32
	if err := json.Unmarshal(raw, &cube); err == nil && len(cube) > 0 && len(cube[0]) > 0 {
		return meanPool(cube[0]), nil
	}

	return nil, fmt.Errorf("unrecognized embedding payload shape: %.120s", string(raw))
}

func meanPool(tokens [][]float32) []float32 {
	dim := len(tokens[0])
	out := make([]float32, dim)
	for _, tok := range tokens {
		for i := 0; i < dim && i < len(tok); i++ {
			out[i] += tok[i]
		}
	}
	scale := float32(1.0 / float64(len(tokens)))
	for i := range out {
		out[i] *= scale
	}
	return out
}

func l2Normalize(v []float32) []float32 {
	var sum float64
	for _, x := range v {
		sum += float64(x) * float64(x)
	}
	norm := math.Sqrt(sum)
	if norm == 0 {
		return v
	}
	out := make([]float32, len(v))
	inv := float32(1.0 / norm)
	for i, x := range v {
		out[i] = x * inv
	}
	return out
}
