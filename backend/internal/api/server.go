package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/media-vault/backend/internal/cache"
	"github.com/media-vault/backend/internal/drive"
	"github.com/media-vault/backend/internal/embedder"
	"github.com/media-vault/backend/internal/model"
	"github.com/media-vault/backend/internal/store"
)

type Server struct {
	repo     store.Repository
	cache    *cache.LibraryCache
	drive    *drive.Client
	signer   cache.URLSigner
	embedder embedder.Embedder
	uiFS     fs.FS
	mux      *http.ServeMux

	reloadMu sync.Mutex
	quotaMu  sync.Mutex
	quota    *model.DriveQuota
	quotaAt  time.Time
}

func NewServer(
	repo store.Repository,
	libCache *cache.LibraryCache,
	driveClient *drive.Client,
	signer cache.URLSigner,
	emb embedder.Embedder,
	uiFS fs.FS,
) *Server {
	s := &Server{
		repo:     repo,
		cache:    libCache,
		drive:    driveClient,
		signer:   signer,
		embedder: emb,
		uiFS:     uiFS,
		mux:      http.NewServeMux(),
	}
	s.registerRoutes()
	return s
}

func (s *Server) Handler() http.Handler {
	return s.withMiddleware(s.mux)
}

func (s *Server) ReloadCache(ctx context.Context) error {
	s.reloadMu.Lock()
	defer s.reloadMu.Unlock()

	snap, err := s.repo.LoadSnapshot(ctx)
	if err != nil {
		return err
	}
	s.cache.Replace(snap)
	return nil
}

func (s *Server) registerRoutes() {
	// Health & system
	s.mux.HandleFunc("GET /api/health", s.handleHealth)
	s.mux.HandleFunc("GET /api/system/status", s.handleSystemStatus)
	s.mux.HandleFunc("POST /api/cache/refresh", s.handleCacheRefresh)

	// Media browse, detail, edit, similar, stream
	s.mux.HandleFunc("GET /api/media", s.handleListMedia)
	s.mux.HandleFunc("GET /api/media/{id}", s.handleGetMedia)
	s.mux.HandleFunc("PATCH /api/media/{id}", s.handleUpdateMedia)
	s.mux.HandleFunc("GET /api/media/{id}/similar", s.handleSimilarMedia)
	s.mux.HandleFunc("PATCH /api/scenes/{id}", s.handleUpdateScene)

	// Zero-disk Google Drive Range proxy
	s.mux.HandleFunc("GET /api/stream/{id}", s.handleStreamMedia)
	s.mux.HandleFunc("HEAD /api/stream/{id}", s.handleStreamMedia)

	// Hybrid Semantic + Full-text search (EN + VI, media & scenes)
	s.mux.HandleFunc("GET /api/search", s.handleSearch)

	// Tags, pending queue, rename, alias, merge
	s.mux.HandleFunc("GET /api/tags", s.handleListTags)
	s.mux.HandleFunc("GET /api/tags/pending", s.handleListPendingTags)
	s.mux.HandleFunc("POST /api/tags/pending/review", s.handleReviewPendingTags)
	s.mux.HandleFunc("POST /api/tags/merge", s.handleMergeTags)
	s.mux.HandleFunc("PATCH /api/tags/{id}", s.handleRenameTag)
	s.mux.HandleFunc("POST /api/tags/{id}/alias", s.handleSetTagAlias)
	s.mux.HandleFunc("POST /api/media/{id}/tags", s.handleAddMediaTag)
	s.mux.HandleFunc("DELETE /api/media/{id}/tags/{tagId}", s.handleRemoveMediaTag)

	// Favorites, ratings, watch history
	s.mux.HandleFunc("PUT /api/media/{id}/favorite", s.handleSetFavorite(true))
	s.mux.HandleFunc("DELETE /api/media/{id}/favorite", s.handleSetFavorite(false))
	s.mux.HandleFunc("PUT /api/media/{id}/rating", s.handleSetRating)
	s.mux.HandleFunc("DELETE /api/media/{id}/rating", s.handleClearRating)
	s.mux.HandleFunc("PUT /api/media/{id}/progress", s.handleUpdateProgress)
	s.mux.HandleFunc("GET /api/history", s.handleWatchHistory)

	// Playlists
	s.mux.HandleFunc("GET /api/playlists", s.handleListPlaylists)
	s.mux.HandleFunc("POST /api/playlists", s.handleCreatePlaylist)
	s.mux.HandleFunc("PATCH /api/playlists/{id}", s.handleUpdatePlaylist)
	s.mux.HandleFunc("DELETE /api/playlists/{id}", s.handleDeletePlaylist)
	s.mux.HandleFunc("POST /api/playlists/{id}/items", s.handleAddPlaylistItem)
	s.mux.HandleFunc("DELETE /api/playlists/{id}/items/{mediaId}", s.handleRemovePlaylistItem)
	s.mux.HandleFunc("PUT /api/playlists/{id}/reorder", s.handleReorderPlaylist)

	// Collections & Group browsing (character, artist, series, copyright, collection)
	s.mux.HandleFunc("GET /api/collections", s.handleListCollections)
	s.mux.HandleFunc("GET /api/groups/{category}", s.handleListGroups)

	// Embedded SvelteKit static SPA fallback
	s.mux.HandleFunc("/", s.handleSPA)
}

func (s *Server) withMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				log.Printf("[panic] %s %s: %v", r.Method, r.URL.Path, rec)
				writeError(w, http.StatusInternalServerError, "internal server error")
			}
		}()

		// Strict localhost-only CORS + cross-site write protection (CSRF guard for private localhost server).
		origin := r.Header.Get("Origin")
		if origin != "" {
			if isLocalOrigin(origin) {
				w.Header().Set("Access-Control-Allow-Origin", origin)
				w.Header().Set("Vary", "Origin")
				w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS, HEAD")
				w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Range")
				if r.Method == http.MethodOptions {
					w.WriteHeader(http.StatusNoContent)
					return
				}
			} else if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions {
				writeError(w, http.StatusForbidden, "cross-origin write requests are forbidden")
				return
			}
		}

		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	err := s.repo.Ping(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":   err == nil,
		"mode": s.repo.Mode(),
	})
}

func (s *Server) handleSystemStatus(w http.ResponseWriter, r *http.Request) {
	mediaCnt, tagCnt, pendingCnt, colCnt, loadedAt := s.cache.Stats()
	status := model.SystemStatus{
		Mode:              s.repo.Mode(),
		DatabaseConnected: s.repo.Ping(r.Context()) == nil,
		R2Configured:      s.signer != nil,
		DriveConfigured:   s.drive != nil && s.drive.HasCredentials(),
		EmbedderEnabled:   s.embedder != nil && s.embedder.Enabled(),
		MediaCount:        mediaCnt,
		TagCount:          tagCnt,
		PendingTagCount:   pendingCnt,
		CollectionCount:   colCnt,
		CacheLoadedAt:     loadedAt,
	}

	if status.DriveConfigured {
		status.DriveQuota = s.cachedDriveQuota(r.Context())
	}
	writeJSON(w, http.StatusOK, status)
}

func (s *Server) cachedDriveQuota(ctx context.Context) *model.DriveQuota {
	s.quotaMu.Lock()
	defer s.quotaMu.Unlock()
	if s.quota != nil && time.Since(s.quotaAt) < 10*time.Minute {
		return s.quota
	}
	qCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	q, err := s.drive.GetStorageQuota(qCtx)
	if err != nil {
		return s.quota
	}
	s.quota = q
	s.quotaAt = time.Now()
	return q
}

func (s *Server) handleCacheRefresh(w http.ResponseWriter, r *http.Request) {
	if err := s.ReloadCache(r.Context()); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	mediaCnt, tagCnt, pendingCnt, colCnt, loadedAt := s.cache.Stats()
	writeJSON(w, http.StatusOK, map[string]any{
		"refreshed":   true,
		"media":       mediaCnt,
		"tags":        tagCnt,
		"pending":     pendingCnt,
		"collections": colCnt,
		"loaded_at":   loadedAt,
	})
}

func (s *Server) handleListMedia(w http.ResponseWriter, r *http.Request) {
	qv := r.URL.Query()
	mq := model.MediaQuery{
		IncludeTags:   splitCommaAndRepeated(qv["include_tag"], qv.Get("include_tags")),
		ExcludeTags:   splitCommaAndRepeated(qv["exclude_tag"], qv.Get("exclude_tags")),
		TagStatus:     qv.Get("tag_status"),
		Kind:          qv.Get("kind"),
		CollectionID:  qv.Get("collection_id"),
		PlaylistID:    qv.Get("playlist_id"),
		Artist:        qv.Get("artist"),
		Character:     qv.Get("character"),
		Series:        qv.Get("series"),
		Copyright:     qv.Get("copyright"),
		Resolution:    qv.Get("resolution"),
		MinHeight:     parseIntParam(qv.Get("min_height"), 0),
		MaxHeight:     parseIntParam(qv.Get("max_height"), 0),
		MinDuration:   parseFloatParam(qv.Get("min_duration"), 0),
		MaxDuration:   parseFloatParam(qv.Get("max_duration"), 0),
		FavoritesOnly: parseBoolParam(qv.Get("favorites")),
		MinRating:     parseIntParam(qv.Get("min_rating"), 0),
		WatchState:    qv.Get("watch_state"),
		QuickQuery:    qv.Get("q"),
		Sort:          qv.Get("sort"),
		Seed:          parseInt64Param(qv.Get("seed"), 0),
		Offset:        parseIntParam(qv.Get("offset"), 0),
		Limit:         parseIntParam(qv.Get("limit"), 60),
		IncludeFacets: qv.Get("facets") != "false",
	}
	if fromStr := strings.TrimSpace(qv.Get("created_from")); fromStr != "" {
		if t, err := parseFlexibleDate(fromStr, false); err == nil {
			mq.CreatedFrom = &t
		}
	}
	if toStr := strings.TrimSpace(qv.Get("created_to")); toStr != "" {
		if t, err := parseFlexibleDate(toStr, true); err == nil {
			mq.CreatedTo = &t
		}
	}

	page := s.cache.Query(mq)
	writeJSON(w, http.StatusOK, page)
}

func (s *Server) handleGetMedia(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	detail, err := s.repo.GetMediaDetail(r.Context(), id)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	s.hydrateDetailURLs(detail)
	writeJSON(w, http.StatusOK, detail)
}

func (s *Server) handleUpdateMedia(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		Title       *string `json:"title"`
		Description *string `json:"description"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	var textEmb []float32
	clearTextEmb := false
	if req.Description != nil {
		if strings.TrimSpace(*req.Description) == "" {
			clearTextEmb = true
		} else if s.embedder != nil && s.embedder.Enabled() {
			embCtx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
			if vec, err := s.embedder.EmbedQuery(embCtx, *req.Description); err == nil {
				textEmb = vec
			} else {
				log.Printf("[edit] re-embed media description failed (keeping old embedding): %v", err)
			}
			cancel()
		}
	}
	if err := s.repo.UpdateMedia(r.Context(), id, req.Title, req.Description, textEmb, clearTextEmb); err != nil {
		writeStoreError(w, err)
		return
	}
	_ = s.ReloadCache(r.Context())
	detail, err := s.repo.GetMediaDetail(r.Context(), id)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	s.hydrateDetailURLs(detail)
	writeJSON(w, http.StatusOK, detail)
}

func (s *Server) handleUpdateScene(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		Caption string `json:"caption"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	var textEmb []float32
	clearTextEmb := strings.TrimSpace(req.Caption) == ""
	if !clearTextEmb && s.embedder != nil && s.embedder.Enabled() {
		embCtx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		if vec, err := s.embedder.EmbedQuery(embCtx, req.Caption); err == nil {
			textEmb = vec
		} else {
			log.Printf("[edit] re-embed scene caption failed (keeping old embedding): %v", err)
		}
		cancel()
	}
	if err := s.repo.UpdateSceneCaption(r.Context(), id, req.Caption, textEmb, clearTextEmb); err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "caption": req.Caption})
}

func (s *Server) handleSimilarMedia(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	limit := parseIntParam(r.URL.Query().Get("limit"), 16)
	hits, err := s.repo.FindSimilarMedia(r.Context(), id, limit)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	for i := range hits {
		if cached, ok := s.cache.GetMediaByID(hits[i].Media.ID); ok {
			hits[i].Media = cached
		} else {
			hits[i].Media = s.hydrateSummaryURLs(hits[i].Media)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": hits})
}

func (s *Server) handleStreamMedia(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	media, ok := s.cache.GetMediaByID(id)
	if !ok {
		detail, err := s.repo.GetMediaDetail(r.Context(), id)
		if err != nil {
			writeStoreError(w, err)
			return
		}
		media = detail.MediaSummary
	}
	if strings.TrimSpace(media.DriveFileID) == "" {
		writeError(w, http.StatusNotFound, "media item has no Google Drive file id")
		return
	}

	if s.drive == nil || !s.drive.HasCredentials() {
		writeError(w, http.StatusServiceUnavailable, "Google Drive OAuth not configured; run `vault-server auth` first")
		return
	}
	if err := s.drive.StreamProxy(r.Context(), media.DriveFileID, media.MimeType, r, w); err != nil {
		// Suppress noisy errors when browser cancels mid-stream during video scrubbing.
		if !errors.Is(err, context.Canceled) {
			log.Printf("[stream] id=%s drive=%s err=%v", id, media.DriveFileID, err)
		}
	}
}

func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		writeJSON(w, http.StatusOK, model.SearchResponse{
			Query:     "",
			MediaHits: []model.MediaSearchHit{},
			SceneHits: []model.SceneSearchHit{},
		})
		return
	}
	limit := parseIntParam(r.URL.Query().Get("limit"), 30)
	mode := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("mode"))) // hybrid (default), fts

	var queryVec []float32
	var notice string
	if mode != "fts" && s.embedder != nil && s.embedder.Enabled() {
		embCtx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
		vec, err := s.embedder.EmbedQuery(embCtx, q)
		cancel()
		if err != nil {
			log.Printf("[search] embedder failed, falling back to full-text: %v", err)
			notice = "Semantic embedder unavailable; showing full-text matches"
		} else {
			queryVec = vec
		}
	} else if mode != "fts" {
		notice = "HF_API_TOKEN / HF_EMBED_URL not configured; showing full-text matches"
	}

	resp, err := s.repo.HybridSearch(r.Context(), q, queryVec, limit)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	if notice != "" && !resp.SemanticUsed {
		resp.Notice = notice
	}
	for i := range resp.MediaHits {
		if cached, ok := s.cache.GetMediaByID(resp.MediaHits[i].Media.ID); ok {
			resp.MediaHits[i].Media = cached
		} else {
			resp.MediaHits[i].Media = s.hydrateSummaryURLs(resp.MediaHits[i].Media)
		}
	}
	for i := range resp.SceneHits {
		if resp.SceneHits[i].KeyframeURL != "" {
			resp.SceneHits[i].KeyframeURL = s.presign(resp.SceneHits[i].KeyframeURL)
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleListTags(w http.ResponseWriter, r *http.Request) {
	cat := r.URL.Query().Get("category")
	q := r.URL.Query().Get("q")
	writeJSON(w, http.StatusOK, map[string]any{"tags": s.cache.ListTags(cat, q)})
}

func (s *Server) handleListPendingTags(w http.ResponseWriter, r *http.Request) {
	source := r.URL.Query().Get("source")
	tag := r.URL.Query().Get("tag")
	limit := parseIntParam(r.URL.Query().Get("limit"), 200)
	writeJSON(w, http.StatusOK, map[string]any{"items": s.cache.ListPendingTags(source, tag, limit)})
}

func (s *Server) handleReviewPendingTags(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Actions []store.PendingReviewAction `json:"actions"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	updated, err := s.repo.ReviewPendingTags(r.Context(), req.Actions)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	_ = s.ReloadCache(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{"updated": updated})
}

func (s *Server) handleAddMediaTag(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		Name     string `json:"name"`
		Category string `json:"category"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	mt, err := s.repo.AddMediaTag(r.Context(), id, req.Name, req.Category)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	_ = s.ReloadCache(r.Context())
	writeJSON(w, http.StatusCreated, mt)
}

func (s *Server) handleRemoveMediaTag(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	tagID, err := strconv.ParseInt(r.PathValue("tagId"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid tagId")
		return
	}
	if err := s.repo.RemoveMediaTag(r.Context(), id, tagID); err != nil {
		writeStoreError(w, err)
		return
	}
	_ = s.ReloadCache(r.Context())
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleRenameTag(w http.ResponseWriter, r *http.Request) {
	tagID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid tag id")
		return
	}
	var req struct {
		Name     string `json:"name"`
		Category string `json:"category"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.repo.RenameTag(r.Context(), tagID, req.Name, req.Category); err != nil {
		writeStoreError(w, err)
		return
	}
	_ = s.ReloadCache(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleSetTagAlias(w http.ResponseWriter, r *http.Request) {
	tagID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid tag id")
		return
	}
	var req struct {
		AliasOf *int64 `json:"alias_of"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.repo.SetTagAlias(r.Context(), tagID, req.AliasOf); err != nil {
		writeStoreError(w, err)
		return
	}
	_ = s.ReloadCache(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleMergeTags(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SourceTagID       int64 `json:"source_tag_id"`
		TargetTagID       int64 `json:"target_tag_id"`
		KeepSourceAsAlias bool  `json:"keep_source_as_alias"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.repo.MergeTags(r.Context(), req.SourceTagID, req.TargetTagID, req.KeepSourceAsAlias); err != nil {
		writeStoreError(w, err)
		return
	}
	_ = s.ReloadCache(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleSetFavorite(fav bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if err := s.repo.SetFavorite(r.Context(), id, fav); err != nil {
			writeStoreError(w, err)
			return
		}
		_ = s.ReloadCache(r.Context())
		writeJSON(w, http.StatusOK, map[string]any{"media_id": id, "favorite": fav})
	}
}

func (s *Server) handleSetRating(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		Score int `json:"score"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.repo.SetRating(r.Context(), id, &req.Score); err != nil {
		writeStoreError(w, err)
		return
	}
	_ = s.ReloadCache(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{"media_id": id, "rating": req.Score})
}

func (s *Server) handleClearRating(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.repo.SetRating(r.Context(), id, nil); err != nil {
		writeStoreError(w, err)
		return
	}
	_ = s.ReloadCache(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{"media_id": id, "rating": 0})
}

func (s *Server) handleUpdateProgress(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		PositionSec float64  `json:"position_sec"`
		DurationSec *float64 `json:"duration_sec"`
		Completed   bool     `json:"completed"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.repo.UpsertWatchHistory(r.Context(), id, req.PositionSec, req.DurationSec, req.Completed); err != nil {
		writeStoreError(w, err)
		return
	}
	_ = s.ReloadCache(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleWatchHistory(w http.ResponseWriter, r *http.Request) {
	inProgress := parseBoolParam(r.URL.Query().Get("in_progress"))
	limit := parseIntParam(r.URL.Query().Get("limit"), 100)
	writeJSON(w, http.StatusOK, map[string]any{"items": s.cache.WatchHistory(inProgress, limit)})
}

func (s *Server) handleListPlaylists(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"playlists": s.cache.ListPlaylists()})
}

func (s *Server) handleCreatePlaylist(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	pl, err := s.repo.CreatePlaylist(r.Context(), req.Name, req.Description)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	_ = s.ReloadCache(r.Context())
	writeJSON(w, http.StatusCreated, pl)
}

func (s *Server) handleUpdatePlaylist(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.repo.UpdatePlaylist(r.Context(), id, req.Name, req.Description); err != nil {
		writeStoreError(w, err)
		return
	}
	_ = s.ReloadCache(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleDeletePlaylist(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.repo.DeletePlaylist(r.Context(), id); err != nil {
		writeStoreError(w, err)
		return
	}
	_ = s.ReloadCache(r.Context())
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleAddPlaylistItem(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		MediaID string `json:"media_id"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.repo.AddPlaylistItem(r.Context(), id, req.MediaID); err != nil {
		writeStoreError(w, err)
		return
	}
	_ = s.ReloadCache(r.Context())
	writeJSON(w, http.StatusCreated, map[string]any{"ok": true})
}

func (s *Server) handleRemovePlaylistItem(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	mediaID := r.PathValue("mediaId")
	if err := s.repo.RemovePlaylistItem(r.Context(), id, mediaID); err != nil {
		writeStoreError(w, err)
		return
	}
	_ = s.ReloadCache(r.Context())
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleReorderPlaylist(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		MediaIDs []string `json:"media_ids"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.repo.ReorderPlaylist(r.Context(), id, req.MediaIDs); err != nil {
		writeStoreError(w, err)
		return
	}
	_ = s.ReloadCache(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleListCollections(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"collections": s.cache.ListCollections()})
}

func (s *Server) handleListGroups(w http.ResponseWriter, r *http.Request) {
	cat := r.PathValue("category")
	writeJSON(w, http.StatusOK, map[string]any{"groups": s.cache.ListGroups(cat)})
}

func (s *Server) handleSPA(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/api/") {
		writeError(w, http.StatusNotFound, "api route not found")
		return
	}
	if s.uiFS == nil {
		http.Error(w, "UI assets not embedded", http.StatusNotFound)
		return
	}
	clean := strings.TrimLeft(path.Clean(r.URL.Path), "/")
	if clean != "" && clean != "." {
		if f, err := s.uiFS.Open(clean); err == nil {
			st, statErr := f.Stat()
			f.Close()
			if statErr == nil && !st.IsDir() {
				if strings.HasPrefix(clean, "_app/immutable/") {
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				}
				http.FileServer(http.FS(s.uiFS)).ServeHTTP(w, r)
				return
			}
		}
	}
	// SPA client-side route fallback to index.html
	idx, err := s.uiFS.Open("index.html")
	if err != nil {
		http.Error(w, "index.html missing", http.StatusNotFound)
		return
	}
	defer idx.Close()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = io.Copy(w, idx)
}

func (s *Server) hydrateSummaryURLs(m model.MediaSummary) model.MediaSummary {
	if m.ThumbURL == "" && m.R2ThumbKey != "" {
		m.ThumbURL = s.presign(m.R2ThumbKey)
	}
	if m.PreviewURL == "" && m.R2PreviewKey != "" {
		m.PreviewURL = s.presign(m.R2PreviewKey)
	}
	if m.SpriteURL == "" && m.R2SpriteKey != "" {
		m.SpriteURL = s.presign(m.R2SpriteKey)
	}
	if m.SpriteVttURL == "" && m.R2SpriteVttKey != "" {
		m.SpriteVttURL = s.presign(m.R2SpriteVttKey)
	}
	return m
}

func (s *Server) hydrateDetailURLs(d *model.MediaDetail) {
	d.MediaSummary = s.hydrateSummaryURLs(d.MediaSummary)
	for i := range d.Scenes {
		if d.Scenes[i].KeyframeURL == "" && d.Scenes[i].R2KeyframeKey != "" {
			d.Scenes[i].KeyframeURL = s.presign(d.Scenes[i].R2KeyframeKey)
		}
	}
}

func (s *Server) presign(key string) string {
	if key == "" {
		return ""
	}
	if strings.HasPrefix(key, "http://") || strings.HasPrefix(key, "https://") || strings.HasPrefix(key, "/") || strings.HasPrefix(key, "data:") {
		return key
	}
	if s.signer == nil {
		return ""
	}
	return s.signer.PresignGet(key)
}

func isLocalOrigin(origin string) bool {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "http" {
		return false
	}
	h := strings.ToLower(u.Hostname())
	return h == "localhost" || h == "127.0.0.1"
}

func decodeJSON(r *http.Request, dst any) error {
	defer r.Body.Close()
	dec := json.NewDecoder(io.LimitReader(r.Body, 2<<20))
	if err := dec.Decode(dst); err != nil {
		return err
	}
	return nil
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func writeStoreError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, store.ErrConflict):
		writeError(w, http.StatusConflict, err.Error())
	case errors.Is(err, store.ErrInvalid):
		writeError(w, http.StatusBadRequest, err.Error())
	default:
		writeError(w, http.StatusInternalServerError, err.Error())
	}
}

func splitCommaAndRepeated(repeated []string, csv string) []string {
	var out []string
	for _, s := range repeated {
		for _, part := range strings.Split(s, ",") {
			part = strings.TrimSpace(part)
			if part != "" {
				out = append(out, part)
			}
		}
	}
	if csv != "" {
		for _, part := range strings.Split(csv, ",") {
			part = strings.TrimSpace(part)
			if part != "" {
				out = append(out, part)
			}
		}
	}
	return out
}

func parseIntParam(s string, def int) int {
	if s == "" {
		return def
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return def
	}
	return n
}

func parseInt64Param(s string, def int64) int64 {
	if s == "" {
		return def
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return def
	}
	return n
}

func parseFloatParam(s string, def float64) float64 {
	if s == "" {
		return def
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return def
	}
	return f
}

func parseBoolParam(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "1", "true", "yes":
		return true
	default:
		return false
	}
}

func parseFlexibleDate(s string, endOfDay bool) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		return time.Time{}, err
	}
	if endOfDay {
		return t.Add(24*time.Hour - time.Nanosecond), nil
	}
	return t, nil
}
