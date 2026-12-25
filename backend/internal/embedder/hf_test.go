package embedder

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestHFEmbedderRetryNormalizeAndCache(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		if n == 1 {
			http.Error(w, `{"error":"Model loading"}`, http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[[3.0, 4.0]]`))
	}))
	defer srv.Close()

	emb := NewHFEmbedder("hf_test_token", "BAAI/bge-m3", srv.URL)
	if !emb.Enabled() {
		t.Fatal("expected embedder enabled")
	}

	v1, err := emb.EmbedQuery(context.Background(), "cảnh phòng ngủ ánh đèn ấm")
	if err != nil {
		t.Fatalf("EmbedQuery: %v", err)
	}
	if len(v1) != 2 || math.Abs(float64(v1[0]-0.6)) > 1e-5 || math.Abs(float64(v1[1]-0.8)) > 1e-5 {
		t.Fatalf("expected L2-normalized [0.6, 0.8], got %v", v1)
	}
	if hits.Load() != 2 {
		t.Fatalf("expected 2 HTTP calls (initial 503 + retry), got %d", hits.Load())
	}

	// Second identical query (case-insensitive) should hit cache without HTTP call.
	v2, err := emb.EmbedQuery(context.Background(), "  Cảnh phòng ngủ ánh đèn ấm ")
	if err != nil {
		t.Fatalf("cached EmbedQuery: %v", err)
	}
	if hits.Load() != 2 || v2[0] != v1[0] {
		t.Fatalf("expected cache hit with no extra HTTP calls; hits=%d", hits.Load())
	}
}

func TestParseEmbeddingShapes(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want []float32
	}{
		{"flat", `[1, 2, 3]`, []float32{1, 2, 3}},
		{"2d-single", `[[4, 5]]`, []float32{4, 5}},
		{"2d-tokens-mean", `[[2, 4], [4, 8]]`, []float32{3, 6}},
		{"object", `{"embedding":[7, 8]}`, []float32{7, 8}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseEmbeddingResponse([]byte(tc.raw))
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("len mismatch: got %v want %v", got, tc.want)
			}
			for i := range got {
				if math.Abs(float64(got[i]-tc.want[i])) > 1e-5 {
					t.Fatalf("got %v want %v", got, tc.want)
				}
			}
		})
	}
}
