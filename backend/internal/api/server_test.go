package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"

	"github.com/media-vault/backend/internal/cache"
	"github.com/media-vault/backend/internal/model"
	"github.com/media-vault/backend/internal/store"
)

type mockEmbedder struct {
	vec   []float32
	calls *int
}

func (m mockEmbedder) Enabled() bool { return len(m.vec) > 0 }
func (m mockEmbedder) EmbedQuery(_ context.Context, _ string) ([]float32, error) {
	if m.calls != nil {
		*m.calls++
	}
	return m.vec, nil
}

func newTestServer(t *testing.T) *Server {
	t.Helper()
	repo := store.NewDemoMemStore()
	c := cache.New(nil)
	ui := fstest.MapFS{
		"index.html": {Data: []byte("<html><body>Vault SPA</body></html>")},
	}
	srv := NewServer(repo, c, nil, nil, mockEmbedder{}, ui)
	if err := srv.ReloadCache(context.Background()); err != nil {
		t.Fatal(err)
	}
	return srv
}

func doReq(t *testing.T, h http.Handler, method, url string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, url, &buf)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestEndToEndAPIWorkflows(t *testing.T) {
	srv := newTestServer(t)
	h := srv.Handler()

	// 1. Health & system status
	rec := doReq(t, h, http.MethodGet, "/api/system/status", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status HTTP %d: %s", rec.Code, rec.Body.String())
	}
	var st model.SystemStatus
	_ = json.Unmarshal(rec.Body.Bytes(), &st)
	if st.MediaCount != 3 || st.PendingTagCount != 2 {
		t.Fatalf("unexpected status: %+v", st)
	}

	// 2. Detail + edit title/description + edit scene caption
	m1 := "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaa1"
	rec = doReq(t, h, http.MethodPatch, "/api/media/"+m1, map[string]string{
		"title":       "Updated Midnight 4K",
		"description": "Custom edited description for search",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("patch media HTTP %d: %s", rec.Code, rec.Body.String())
	}
	var det model.MediaDetail
	_ = json.Unmarshal(rec.Body.Bytes(), &det)
	if det.Title != "Updated Midnight 4K" || len(det.Scenes) != 3 {
		t.Fatalf("unexpected updated detail: %+v", det)
	}

	rec = doReq(t, h, http.MethodPatch, "/api/scenes/sc-2", map[string]string{"caption": "Warm lamp scene edited"})
	if rec.Code != http.StatusOK {
		t.Fatalf("patch scene HTTP %d", rec.Code)
	}

	// 3. Hybrid/FTS Search returns BOTH media hits AND scene timestamp hits!
	rec = doReq(t, h, http.MethodGet, "/api/search?q=Warm+lamp", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("search HTTP %d: %s", rec.Code, rec.Body.String())
	}
	var sres model.SearchResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &sres)
	if len(sres.SceneHits) != 1 || sres.SceneHits[0].StartSec != 45.2 {
		t.Fatalf("expected scene timestamp hit at 45.2s, got %+v", sres.SceneHits)
	}

	// 4. Visual similarity ("Similar" / "Tương tự")
	rec = doReq(t, h, http.MethodGet, "/api/media/"+m1+"/similar", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("similar HTTP %d", rec.Code)
	}
	var simResp struct {
		Items []model.SimilarHit `json:"items"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &simResp)
	if len(simResp.Items) != 2 || simResp.Items[0].Media.ID != "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaa3" {
		t.Fatalf("expected m3 as closest visual match to m1, got %+v", simResp.Items)
	}

	// 5. Pending tag approval + manual tag add/remove + tag merge + cycle guard
	rec = doReq(t, h, http.MethodPost, "/api/tags/pending/review", map[string]any{
		"actions": []map[string]any{
			{"media_id": m1, "tag_id": 9, "status": "approved"},
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("review pending HTTP %d: %s", rec.Code, rec.Body.String())
	}
	// Verify pending count dropped from 2 -> 1
	rec = doReq(t, h, http.MethodGet, "/api/tags/pending", nil)
	var pendResp struct {
		Items []model.PendingTagItem `json:"items"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &pendResp)
	if len(pendResp.Items) != 1 {
		t.Fatalf("expected 1 remaining pending tag, got %d", len(pendResp.Items))
	}

	// Self-alias must return 400
	rec = doReq(t, h, http.MethodPost, "/api/tags/4/alias", map[string]any{"alias_of": 4})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on self-alias, got %d", rec.Code)
	}
	// Transitive cycle (tag 11 aliases 4 -> making 4 alias 11) must return 409
	rec = doReq(t, h, http.MethodPost, "/api/tags/4/alias", map[string]any{"alias_of": 11})
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 on alias cycle, got %d (%s)", rec.Code, rec.Body.String())
	}

	// Merge tag 9 into tag 8 keeping alias
	rec = doReq(t, h, http.MethodPost, "/api/tags/merge", map[string]any{
		"source_tag_id":        9,
		"target_tag_id":        8,
		"keep_source_as_alias": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("merge HTTP %d: %s", rec.Code, rec.Body.String())
	}

	// 6. Rating validation + watch progress + playlist CRUD + reorder
	rec = doReq(t, h, http.MethodPut, "/api/media/"+m1+"/rating", map[string]int{"score": 9})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for out-of-range rating, got %d", rec.Code)
	}
	rec = doReq(t, h, http.MethodPut, "/api/media/"+m1+"/progress", map[string]any{
		"position_sec": 112.5,
		"completed":    false,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("progress HTTP %d", rec.Code)
	}

	rec = doReq(t, h, http.MethodPost, "/api/playlists", map[string]string{"name": "Night Queue", "description": "Watch later"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create playlist HTTP %d", rec.Code)
	}
	var pl model.Playlist
	_ = json.Unmarshal(rec.Body.Bytes(), &pl)
	_ = doReq(t, h, http.MethodPost, "/api/playlists/"+pl.ID+"/items", map[string]string{"media_id": m1})
	_ = doReq(t, h, http.MethodPost, "/api/playlists/"+pl.ID+"/items", map[string]string{"media_id": "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaa3"})
	rec = doReq(t, h, http.MethodPut, "/api/playlists/"+pl.ID+"/reorder", map[string]any{
		"media_ids": []string{"aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaa3", m1},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("reorder HTTP %d", rec.Code)
	}

	// 7. SPA fallback returns index.html on client-side routes, 404 on unknown /api/* routes
	rec = doReq(t, h, http.MethodGet, "/media/some-id", nil)
	if rec.Code != http.StatusOK || !bytes.Contains(rec.Body.Bytes(), []byte("Vault SPA")) {
		t.Fatalf("expected SPA fallback HTML, got %d %s", rec.Code, rec.Body.String())
	}
	rec = doReq(t, h, http.MethodGet, "/api/nonexistent", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown API path, got %d", rec.Code)
	}
}

func TestSecurityOriginReEmbedAndEnrichment(t *testing.T) {
	repo := store.NewDemoMemStore()
	c := cache.New(nil)
	emb := mockEmbedder{vec: []float32{0.0, 1.0, 0.0, 0.0}}
	srv := NewServer(repo, c, nil, nil, emb, nil)
	if err := srv.ReloadCache(context.Background()); err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()
	m1 := "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaa1"

	// 1. Cross-origin write requests must be rejected with 403 (CSRF guard for localhost service).
	for _, badOrigin := range []string{"https://evil.example", "http://localhost.evil.com", "http://127.0.0.1.evil.com:8787"} {
		req := httptest.NewRequest(http.MethodPost, "/api/playlists", bytes.NewBufferString(`{"name":"hacked"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", badOrigin)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("origin %q expected 403, got %d", badOrigin, rec.Code)
		}
	}

	// Valid localhost origin preflight succeeds.
	optReq := httptest.NewRequest(http.MethodOptions, "/api/media", nil)
	optReq.Header.Set("Origin", "http://localhost:5173")
	optRec := httptest.NewRecorder()
	h.ServeHTTP(optRec, optReq)
	if optRec.Code != http.StatusNoContent || optRec.Header().Get("Access-Control-Allow-Origin") != "http://localhost:5173" {
		t.Fatalf("expected localhost CORS 204, got %d headers=%v", optRec.Code, optRec.Header())
	}

	// 2. Editing description/scene caption re-embeds text_emb so semantic search finds edited entries.
	rec := doReq(t, h, http.MethodPatch, "/api/media/"+m1, map[string]string{"description": "re-embedded neon rooftop"})
	if rec.Code != http.StatusOK {
		t.Fatalf("patch media failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = doReq(t, h, http.MethodPatch, "/api/scenes/sc-1", map[string]string{"caption": "re-embedded scene caption"})
	if rec.Code != http.StatusOK {
		t.Fatalf("patch scene failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = doReq(t, h, http.MethodGet, "/api/search?q=unrelated+vietnamese+query", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("semantic search failed: %d %s", rec.Code, rec.Body.String())
	}
	var sr model.SearchResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &sr)
	if !sr.SemanticUsed || len(sr.MediaHits) == 0 || len(sr.SceneHits) == 0 {
		t.Fatalf("expected semantic hits from re-embedded description & scene, got %+v", sr)
	}
	// Search & Similar hits must be enriched from RAM cache (with tags, rating, scene_count).
	if len(sr.MediaHits[0].Media.Tags) == 0 || sr.MediaHits[0].Media.SceneCount != 3 {
		t.Fatalf("expected enriched MediaSummary in search results, got %+v", sr.MediaHits[0].Media)
	}

	// 3. Adding an alias tag name ("lumina_alias" -> canonical "studio_lumina" id=4) resolves to canonical tag.
	m3 := "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaa3"
	rec = doReq(t, h, http.MethodPost, "/api/media/"+m3+"/tags", map[string]string{"name": "lumina_alias", "category": "artist"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("add alias tag failed: %d %s", rec.Code, rec.Body.String())
	}
	var added model.MediaTag
	_ = json.Unmarshal(rec.Body.Bytes(), &added)
	if added.TagID != 4 || added.TagName != "studio_lumina" {
		t.Fatalf("expected alias to resolve to canonical tag 4/studio_lumina, got %+v", added)
	}

	// 4. Merging canonical tag 4 into its own alias 11 (keep_source_as_alias=true) must break reverse alias cleanly.
	rec = doReq(t, h, http.MethodPost, "/api/tags/merge", map[string]any{
		"source_tag_id":        4,
		"target_tag_id":        11,
		"keep_source_as_alias": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("reverse alias merge failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = doReq(t, h, http.MethodGet, "/api/tags", nil)
	var tagsResp struct {
		Tags []model.Tag `json:"tags"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &tagsResp)
	for _, tg := range tagsResp.Tags {
		if tg.ID == 11 && tg.AliasOf != nil {
			t.Fatalf("expected target tag 11 alias_of cleared to prevent cycle, got %+v", tg)
		}
	}
}

func TestClearingDescriptionOrCaptionNullsTextEmbedding(t *testing.T) {
	repo := store.NewDemoMemStore()
	c := cache.New(nil)
	embedCalls := 0
	emb := mockEmbedder{vec: []float32{0.0, 0.0, 1.0, 0.0}, calls: &embedCalls}
	srv := NewServer(repo, c, nil, nil, emb, nil)
	if err := srv.ReloadCache(context.Background()); err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()
	m1 := "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaa1"

	// 1. Seed semantic embeddings on m1 and sc-1.
	rec := doReq(t, h, http.MethodPatch, "/api/media/"+m1, map[string]string{"description": "neon rain rooftop"})
	if rec.Code != http.StatusOK {
		t.Fatalf("seed media description failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = doReq(t, h, http.MethodPatch, "/api/scenes/sc-1", map[string]string{"caption": "neon rain scene"})
	if rec.Code != http.StatusOK {
		t.Fatalf("seed scene caption failed: %d %s", rec.Code, rec.Body.String())
	}

	// Verify semantic-only query (zero keyword overlap) hits both m1 and sc-1.
	rec = doReq(t, h, http.MethodGet, "/api/search?q=zzzunmatchedtoken", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("semantic search failed: %d %s", rec.Code, rec.Body.String())
	}
	var sr model.SearchResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &sr)
	if len(sr.MediaHits) != 1 || sr.MediaHits[0].Media.ID != m1 {
		t.Fatalf("expected semantic media hit for %s, got %+v", m1, sr.MediaHits)
	}
	if len(sr.SceneHits) != 1 || sr.SceneHits[0].SceneID != "sc-1" {
		t.Fatalf("expected semantic scene hit for sc-1, got %+v", sr.SceneHits)
	}

	// 2. Updating ONLY title must preserve media text_emb.
	callsBeforeClear := embedCalls
	rec = doReq(t, h, http.MethodPatch, "/api/media/"+m1, map[string]string{"title": "Renamed Without Clearing Desc"})
	if rec.Code != http.StatusOK {
		t.Fatalf("title-only patch failed: %d %s", rec.Code, rec.Body.String())
	}
	if embedCalls != callsBeforeClear {
		t.Fatalf("title-only update must not call embedder, got delta=%d", embedCalls-callsBeforeClear)
	}
	rec = doReq(t, h, http.MethodGet, "/api/search?q=zzzunmatchedtoken", nil)
	sr = model.SearchResponse{}
	_ = json.Unmarshal(rec.Body.Bytes(), &sr)
	if len(sr.MediaHits) != 1 || sr.MediaHits[0].Media.ID != m1 {
		t.Fatalf("expected title-only update to preserve media text_emb, got %+v", sr.MediaHits)
	}

	// 3. Clearing media description (whitespace) and scene caption (empty) must NULL text_emb without calling embedder.
	callsBeforeClear = embedCalls
	rec = doReq(t, h, http.MethodPatch, "/api/media/"+m1, map[string]string{"description": "   "})
	if rec.Code != http.StatusOK {
		t.Fatalf("clear media description failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = doReq(t, h, http.MethodPatch, "/api/scenes/sc-1", map[string]string{"caption": ""})
	if rec.Code != http.StatusOK {
		t.Fatalf("clear scene caption failed: %d %s", rec.Code, rec.Body.String())
	}
	if embedCalls != callsBeforeClear {
		t.Fatalf("clearing description/caption must not invoke embedder, got delta=%d", embedCalls-callsBeforeClear)
	}

	rec = doReq(t, h, http.MethodGet, "/api/search?q=zzzunmatchedtoken", nil)
	sr = model.SearchResponse{}
	_ = json.Unmarshal(rec.Body.Bytes(), &sr)
	if len(sr.MediaHits) != 0 {
		t.Fatalf("expected stale media text_emb to be cleared, still got hits: %+v", sr.MediaHits)
	}
	if len(sr.SceneHits) != 0 {
		t.Fatalf("expected stale scene text_emb to be cleared, still got hits: %+v", sr.SceneHits)
	}
}
