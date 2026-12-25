package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/media-vault/backend/internal/model"
)

// MemStore is an in-memory Repository used for DEMO_MODE and fast deterministic integration tests.
type MemStore struct {
	mu           sync.RWMutex
	nextTagID    int64
	collections  map[string]model.Collection
	media        map[string]model.MediaDetail
	mediaImgEmb  map[string][]float32
	mediaTextEmb map[string][]float32
	sceneTextEmb map[string][]float32
	scenesByID   map[string]model.Scene
	tags         map[int64]model.Tag
	mediaTags    map[string]map[int64]model.MediaTag
	favorites    map[string]time.Time
	ratings      map[string]int
	watchHistory map[string]model.WatchHistory
	playlists    map[string]model.Playlist
	plItems      map[string][]model.PlaylistItem
	listeners    []func(string)
}

func NewDemoMemStore() *MemStore {
	s := &MemStore{
		nextTagID:    100,
		collections:  make(map[string]model.Collection),
		media:        make(map[string]model.MediaDetail),
		mediaImgEmb:  make(map[string][]float32),
		mediaTextEmb: make(map[string][]float32),
		sceneTextEmb: make(map[string][]float32),
		scenesByID:   make(map[string]model.Scene),
		tags:         make(map[int64]model.Tag),
		mediaTags:    make(map[string]map[int64]model.MediaTag),
		favorites:    make(map[string]time.Time),
		ratings:      make(map[string]int),
		watchHistory: make(map[string]model.WatchHistory),
		playlists:    make(map[string]model.Playlist),
		plItems:      make(map[string][]model.PlaylistItem),
	}
	s.seedDemoData()
	return s
}

func (s *MemStore) Close()                       {}
func (s *MemStore) Ping(_ context.Context) error { return nil }
func (s *MemStore) Mode() string                 { return "demo" }

func (s *MemStore) ListenChanges(ctx context.Context, onChange func(payload string)) {
	s.mu.Lock()
	s.listeners = append(s.listeners, onChange)
	s.mu.Unlock()
	<-ctx.Done()
}

func (s *MemStore) notify(table string) {
	s.mu.RLock()
	ls := append([]func(string){}, s.listeners...)
	s.mu.RUnlock()
	for _, fn := range ls {
		if fn != nil {
			go fn(table + ":UPDATE")
		}
	}
}

func (s *MemStore) LoadSnapshot(_ context.Context) (model.LibrarySnapshot, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	snap := model.LibrarySnapshot{
		Favorites:    make(map[string]time.Time, len(s.favorites)),
		Ratings:      make(map[string]int, len(s.ratings)),
		WatchHistory: make(map[string]model.WatchHistory, len(s.watchHistory)),
		SceneCounts:  make(map[string]int, len(s.media)),
		LoadedAt:     time.Now().UTC(),
	}
	for _, c := range s.collections {
		snap.Collections = append(snap.Collections, c)
	}
	for _, t := range s.tags {
		snap.Tags = append(snap.Tags, t)
	}
	for _, m := range s.media {
		snap.Media = append(snap.Media, m.MediaSummary)
		snap.SceneCounts[m.ID] = len(m.Scenes)
	}
	for _, tm := range s.mediaTags {
		for _, mt := range tm {
			if mt.Status != "rejected" {
				snap.MediaTags = append(snap.MediaTags, mt)
			}
		}
	}
	for k, v := range s.favorites {
		snap.Favorites[k] = v
	}
	for k, v := range s.ratings {
		snap.Ratings[k] = v
	}
	for k, v := range s.watchHistory {
		snap.WatchHistory[k] = v
	}
	for _, pl := range s.playlists {
		snap.Playlists = append(snap.Playlists, pl)
	}
	for _, items := range s.plItems {
		snap.PlaylistItems = append(snap.PlaylistItems, items...)
	}
	return snap, nil
}

func (s *MemStore) GetMediaDetail(_ context.Context, mediaID string) (*model.MediaDetail, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	m, ok := s.media[mediaID]
	if !ok {
		return nil, ErrNotFound
	}
	cp := m
	cp.StreamURL = "/api/stream/" + m.ID
	_, cp.Favorite = s.favorites[mediaID]
	cp.Rating = s.ratings[mediaID]
	if wh, ok := s.watchHistory[mediaID]; ok {
		whCopy := wh
		cp.WatchHistory = &whCopy
	}
	cp.Tags = nil
	for _, mt := range s.mediaTags[mediaID] {
		if mt.Status == "rejected" {
			continue
		}
		if t, ok := s.tags[mt.TagID]; ok {
			mt.TagName = t.Name
			mt.Category = t.Category
		}
		cp.Tags = append(cp.Tags, mt)
	}
	cp.PlaylistIDs = []string{}
	for pid, items := range s.plItems {
		for _, it := range items {
			if it.MediaID == mediaID {
				cp.PlaylistIDs = append(cp.PlaylistIDs, pid)
			}
		}
	}
	return &cp, nil
}

func (s *MemStore) UpdateMedia(_ context.Context, mediaID string, title, description *string, textEmb []float32, clearTextEmb bool) error {
	s.mu.Lock()
	m, ok := s.media[mediaID]
	if !ok {
		s.mu.Unlock()
		return ErrNotFound
	}
	if title != nil {
		m.Title = *title
	}
	if description != nil {
		m.Description = *description
	}
	shouldClear := clearTextEmb || (description != nil && strings.TrimSpace(*description) == "")
	if shouldClear {
		delete(s.mediaTextEmb, mediaID)
	} else if len(textEmb) > 0 {
		cp := make([]float32, len(textEmb))
		copy(cp, textEmb)
		s.mediaTextEmb[mediaID] = cp
	}
	s.media[mediaID] = m
	s.mu.Unlock()
	s.notify("media")
	return nil
}

func (s *MemStore) UpdateSceneCaption(_ context.Context, sceneID string, caption string, textEmb []float32, clearTextEmb bool) error {
	s.mu.Lock()
	sc, ok := s.scenesByID[sceneID]
	if !ok {
		s.mu.Unlock()
		return ErrNotFound
	}
	sc.Caption = caption
	s.scenesByID[sceneID] = sc
	shouldClear := clearTextEmb || strings.TrimSpace(caption) == ""
	if shouldClear {
		delete(s.sceneTextEmb, sceneID)
	} else if len(textEmb) > 0 {
		cp := make([]float32, len(textEmb))
		copy(cp, textEmb)
		s.sceneTextEmb[sceneID] = cp
	}
	if m, ok := s.media[sc.MediaID]; ok {
		for i := range m.Scenes {
			if m.Scenes[i].ID == sceneID {
				m.Scenes[i].Caption = caption
			}
		}
		s.media[sc.MediaID] = m
	}
	s.mu.Unlock()
	s.notify("scenes")
	return nil
}

func (s *MemStore) HybridSearch(_ context.Context, queryText string, queryVec []float32, limit int) (*model.SearchResponse, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if limit <= 0 {
		limit = 30
	}
	q := strings.ToLower(strings.TrimSpace(queryText))
	terms := strings.Fields(q)
	res := &model.SearchResponse{
		Query:        queryText,
		SemanticUsed: len(queryVec) > 0,
		MediaHits:    []model.MediaSearchHit{},
		SceneHits:    []model.SceneSearchHit{},
	}

	for _, m := range s.media {
		blob := strings.ToLower(m.Title + " " + m.OriginalName + " " + m.Description + " " + m.PathInArchive)
		ftsScore := termMatchScore(blob, terms)
		semScore := 0.0
		if len(queryVec) > 0 {
			if emb, ok := s.mediaTextEmb[m.ID]; ok {
				semScore = cosineSim(queryVec, emb)
			}
		}
		if ftsScore > 0 || semScore > 0.2 {
			mt := "fulltext"
			if semScore > 0.2 && ftsScore > 0 {
				mt = "hybrid"
			} else if semScore > 0.2 {
				mt = "semantic"
			}
			res.MediaHits = append(res.MediaHits, model.MediaSearchHit{
				Media:     m.MediaSummary,
				Score:     ftsScore + semScore,
				MatchType: mt,
			})
		}

		for _, sc := range m.Scenes {
			scFts := termMatchScore(strings.ToLower(sc.Caption), terms)
			scSem := 0.0
			if len(queryVec) > 0 {
				if emb, ok := s.sceneTextEmb[sc.ID]; ok {
					scSem = cosineSim(queryVec, emb)
				}
			}
			if scFts > 0 || scSem > 0.2 {
				title := m.Title
				if title == "" {
					title = m.OriginalName
				}
				mt := "fulltext"
				if scSem > 0.2 && scFts > 0 {
					mt = "hybrid"
				} else if scSem > 0.2 {
					mt = "semantic"
				}
				res.SceneHits = append(res.SceneHits, model.SceneSearchHit{
					SceneID:     sc.ID,
					MediaID:     m.ID,
					MediaTitle:  title,
					MediaKind:   m.Kind,
					SceneIndex:  sc.SceneIndex,
					StartSec:    sc.StartSec,
					EndSec:      sc.EndSec,
					Caption:     sc.Caption,
					KeyframeURL: sc.R2KeyframeKey,
					Score:       scFts + scSem,
					MatchType:   mt,
				})
			}
		}
	}

	sort.Slice(res.MediaHits, func(i, j int) bool { return res.MediaHits[i].Score > res.MediaHits[j].Score })
	sort.Slice(res.SceneHits, func(i, j int) bool { return res.SceneHits[i].Score > res.SceneHits[j].Score })
	if len(res.MediaHits) > limit {
		res.MediaHits = res.MediaHits[:limit]
	}
	if len(res.SceneHits) > limit {
		res.SceneHits = res.SceneHits[:limit]
	}
	return res, nil
}

func (s *MemStore) FindSimilarMedia(_ context.Context, mediaID string, limit int) ([]model.SimilarHit, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	targetEmb, ok := s.mediaImgEmb[mediaID]
	if !ok {
		return []model.SimilarHit{}, nil
	}
	if limit <= 0 {
		limit = 16
	}
	hits := []model.SimilarHit{}
	for id, m := range s.media {
		if id == mediaID {
			continue
		}
		emb, exists := s.mediaImgEmb[id]
		if !exists {
			continue
		}
		hits = append(hits, model.SimilarHit{
			Media:      m.MediaSummary,
			Similarity: cosineSim(targetEmb, emb),
		})
	}
	sort.Slice(hits, func(i, j int) bool { return hits[i].Similarity > hits[j].Similarity })
	if len(hits) > limit {
		hits = hits[:limit]
	}
	return hits, nil
}

func (s *MemStore) AddMediaTag(_ context.Context, mediaID, tagName, category string) (*model.MediaTag, error) {
	norm := strings.ToLower(strings.TrimSpace(tagName))
	if norm == "" {
		return nil, ErrInvalid
	}
	if category == "" {
		category = "general"
	}
	s.mu.Lock()
	if _, ok := s.media[mediaID]; !ok {
		s.mu.Unlock()
		return nil, ErrNotFound
	}
	var found *model.Tag
	for _, t := range s.tags {
		if strings.EqualFold(t.Name, norm) {
			cp := t
			found = &cp
			break
		}
	}
	if found == nil {
		s.nextTagID++
		t := model.Tag{ID: s.nextTagID, Name: norm, Category: category}
		s.tags[t.ID] = t
		found = &t
	} else {
		visited := map[int64]bool{found.ID: true}
		for found.AliasOf != nil {
			nextID := *found.AliasOf
			if visited[nextID] {
				break
			}
			nextTag, exists := s.tags[nextID]
			if !exists {
				break
			}
			visited[nextID] = true
			cp := nextTag
			found = &cp
		}
	}
	if s.mediaTags[mediaID] == nil {
		s.mediaTags[mediaID] = make(map[int64]model.MediaTag)
	}
	mt := model.MediaTag{
		MediaID:    mediaID,
		TagID:      found.ID,
		TagName:    found.Name,
		Category:   found.Category,
		Source:     "manual",
		Confidence: 1.0,
		Status:     "approved",
	}
	s.mediaTags[mediaID][found.ID] = mt
	s.mu.Unlock()
	s.notify("media_tags")
	return &mt, nil
}

func (s *MemStore) RemoveMediaTag(_ context.Context, mediaID string, tagID int64) error {
	s.mu.Lock()
	if tm, ok := s.mediaTags[mediaID]; ok {
		delete(tm, tagID)
	}
	s.mu.Unlock()
	s.notify("media_tags")
	return nil
}

func (s *MemStore) ReviewPendingTags(_ context.Context, actions []PendingReviewAction) (int, error) {
	s.mu.Lock()
	updated := 0
	for _, a := range actions {
		if a.Status != "approved" && a.Status != "rejected" {
			s.mu.Unlock()
			return 0, ErrInvalid
		}
		if tm, ok := s.mediaTags[a.MediaID]; ok {
			if mt, exists := tm[a.TagID]; exists {
				mt.Status = a.Status
				tm[a.TagID] = mt
				updated++
			}
		}
	}
	s.mu.Unlock()
	s.notify("media_tags")
	return updated, nil
}

func (s *MemStore) RenameTag(_ context.Context, tagID int64, newName, newCategory string) error {
	norm := strings.ToLower(strings.TrimSpace(newName))
	if norm == "" {
		return ErrInvalid
	}
	s.mu.Lock()
	t, ok := s.tags[tagID]
	if !ok {
		s.mu.Unlock()
		return ErrNotFound
	}
	for id, other := range s.tags {
		if id != tagID && strings.EqualFold(other.Name, norm) {
			s.mu.Unlock()
			return ErrConflict
		}
	}
	t.Name = norm
	if newCategory != "" {
		t.Category = newCategory
	}
	s.tags[tagID] = t
	s.mu.Unlock()
	s.notify("tags")
	return nil
}

func (s *MemStore) SetTagAlias(_ context.Context, tagID int64, aliasOf *int64) error {
	s.mu.Lock()
	t, ok := s.tags[tagID]
	if !ok {
		s.mu.Unlock()
		return ErrNotFound
	}
	if aliasOf != nil {
		if *aliasOf == tagID {
			s.mu.Unlock()
			return ErrInvalid
		}
		cur := *aliasOf
		for depth := 0; depth < 32; depth++ {
			nextTag, exists := s.tags[cur]
			if !exists {
				s.mu.Unlock()
				return ErrNotFound
			}
			if nextTag.AliasOf == nil {
				break
			}
			if *nextTag.AliasOf == tagID {
				s.mu.Unlock()
				return ErrConflict
			}
			cur = *nextTag.AliasOf
		}
	}
	t.AliasOf = aliasOf
	s.tags[tagID] = t
	s.mu.Unlock()
	s.notify("tags")
	return nil
}

func (s *MemStore) MergeTags(_ context.Context, sourceTagID, targetTagID int64, keepSourceAsAlias bool) error {
	if sourceTagID == targetTagID {
		return ErrInvalid
	}
	s.mu.Lock()
	if _, ok := s.tags[sourceTagID]; !ok {
		s.mu.Unlock()
		return ErrNotFound
	}
	targetTag, ok := s.tags[targetTagID]
	if !ok {
		s.mu.Unlock()
		return ErrNotFound
	}
	// Break any existing alias chain from targetTagID back to sourceTagID to avoid introducing a cycle.
	cur := targetTagID
	for depth := 0; depth < 32; depth++ {
		ct, exists := s.tags[cur]
		if !exists || ct.AliasOf == nil {
			break
		}
		if *ct.AliasOf == sourceTagID {
			ct.AliasOf = nil
			s.tags[cur] = ct
			break
		}
		cur = *ct.AliasOf
	}
	for mid, tm := range s.mediaTags {
		if srcMT, has := tm[sourceTagID]; has {
			if dstMT, dstHas := tm[targetTagID]; !dstHas || srcMT.Status == "approved" {
				srcMT.TagID = targetTagID
				srcMT.TagName = targetTag.Name
				srcMT.Category = targetTag.Category
				if dstHas && dstMT.Status == "approved" {
					srcMT.Status = "approved"
				}
				tm[targetTagID] = srcMT
			}
			delete(tm, sourceTagID)
			s.mediaTags[mid] = tm
		}
	}
	for id, t := range s.tags {
		if t.AliasOf != nil && *t.AliasOf == sourceTagID && id != targetTagID {
			tid := targetTagID
			t.AliasOf = &tid
			s.tags[id] = t
		}
	}
	if keepSourceAsAlias {
		src := s.tags[sourceTagID]
		tid := targetTagID
		src.AliasOf = &tid
		s.tags[sourceTagID] = src
	} else {
		delete(s.tags, sourceTagID)
	}
	s.mu.Unlock()
	s.notify("tags")
	return nil
}

func (s *MemStore) SetFavorite(_ context.Context, mediaID string, fav bool) error {
	s.mu.Lock()
	if _, ok := s.media[mediaID]; !ok {
		s.mu.Unlock()
		return ErrNotFound
	}
	if fav {
		s.favorites[mediaID] = time.Now().UTC()
	} else {
		delete(s.favorites, mediaID)
	}
	s.mu.Unlock()
	s.notify("favorites")
	return nil
}

func (s *MemStore) SetRating(_ context.Context, mediaID string, score *int) error {
	s.mu.Lock()
	if _, ok := s.media[mediaID]; !ok {
		s.mu.Unlock()
		return ErrNotFound
	}
	if score == nil || *score == 0 {
		delete(s.ratings, mediaID)
	} else {
		if *score < 1 || *score > 5 {
			s.mu.Unlock()
			return ErrInvalid
		}
		s.ratings[mediaID] = *score
	}
	s.mu.Unlock()
	s.notify("ratings")
	return nil
}

func (s *MemStore) UpsertWatchHistory(_ context.Context, mediaID string, positionSec float64, durationSec *float64, completed bool) error {
	s.mu.Lock()
	if _, ok := s.media[mediaID]; !ok {
		s.mu.Unlock()
		return ErrNotFound
	}
	prev := s.watchHistory[mediaID]
	prev.MediaID = mediaID
	prev.PositionSec = positionSec
	if durationSec != nil {
		prev.DurationSec = durationSec
	}
	prev.Completed = completed
	if prev.PlayCount == 0 {
		prev.PlayCount = 1
	}
	prev.LastWatchedAt = time.Now().UTC()
	s.watchHistory[mediaID] = prev
	s.mu.Unlock()
	s.notify("watch_history")
	return nil
}

func (s *MemStore) CreatePlaylist(_ context.Context, name, description string) (*model.Playlist, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, ErrInvalid
	}
	s.mu.Lock()
	now := time.Now().UTC()
	pl := model.Playlist{
		ID:          newUUID(),
		Name:        name,
		Description: description,
		ItemIDs:     []string{},
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	s.playlists[pl.ID] = pl
	s.mu.Unlock()
	s.notify("playlists")
	return &pl, nil
}

func (s *MemStore) UpdatePlaylist(_ context.Context, id, name, description string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return ErrInvalid
	}
	s.mu.Lock()
	pl, ok := s.playlists[id]
	if !ok {
		s.mu.Unlock()
		return ErrNotFound
	}
	pl.Name = name
	pl.Description = description
	pl.UpdatedAt = time.Now().UTC()
	s.playlists[id] = pl
	s.mu.Unlock()
	s.notify("playlists")
	return nil
}

func (s *MemStore) DeletePlaylist(_ context.Context, id string) error {
	s.mu.Lock()
	if _, ok := s.playlists[id]; !ok {
		s.mu.Unlock()
		return ErrNotFound
	}
	delete(s.playlists, id)
	delete(s.plItems, id)
	s.mu.Unlock()
	s.notify("playlists")
	return nil
}

func (s *MemStore) AddPlaylistItem(_ context.Context, playlistID, mediaID string) error {
	s.mu.Lock()
	if _, ok := s.playlists[playlistID]; !ok {
		s.mu.Unlock()
		return ErrNotFound
	}
	if _, ok := s.media[mediaID]; !ok {
		s.mu.Unlock()
		return ErrNotFound
	}
	for _, it := range s.plItems[playlistID] {
		if it.MediaID == mediaID {
			s.mu.Unlock()
			return nil
		}
	}
	s.plItems[playlistID] = append(s.plItems[playlistID], model.PlaylistItem{
		PlaylistID: playlistID,
		MediaID:    mediaID,
		Position:   len(s.plItems[playlistID]),
		AddedAt:    time.Now().UTC(),
	})
	s.mu.Unlock()
	s.notify("playlist_items")
	return nil
}

func (s *MemStore) RemovePlaylistItem(_ context.Context, playlistID, mediaID string) error {
	s.mu.Lock()
	items := s.plItems[playlistID]
	kept := make([]model.PlaylistItem, 0, len(items))
	for _, it := range items {
		if it.MediaID != mediaID {
			kept = append(kept, it)
		}
	}
	s.plItems[playlistID] = kept
	s.mu.Unlock()
	s.notify("playlist_items")
	return nil
}

func (s *MemStore) ReorderPlaylist(_ context.Context, playlistID string, mediaIDs []string) error {
	s.mu.Lock()
	items := s.plItems[playlistID]
	byID := make(map[string]model.PlaylistItem, len(items))
	for _, it := range items {
		byID[it.MediaID] = it
	}
	reordered := make([]model.PlaylistItem, 0, len(items))
	seen := make(map[string]bool)
	for i, mid := range mediaIDs {
		if it, ok := byID[mid]; ok {
			it.Position = i
			reordered = append(reordered, it)
			seen[mid] = true
		}
	}
	for _, it := range items {
		if !seen[it.MediaID] {
			it.Position = len(reordered)
			reordered = append(reordered, it)
		}
	}
	s.plItems[playlistID] = reordered
	s.mu.Unlock()
	s.notify("playlist_items")
	return nil
}

func (s *MemStore) seedDemoData() {
	now := time.Now().UTC()
	col1 := model.Collection{
		ID: "11111111-1111-1111-1111-111111111111", Name: "Studio Lumina 4K Pack",
		Slug: "studio-lumina-4k-pack", Notes: "Original 4K archive sample", F95ThreadURL: "https://f95zone.to/threads/demo-1/",
		CreatedAt: now.Add(-48 * time.Hour), UpdatedAt: now,
	}
	col2 := model.Collection{
		ID: "22222222-2222-2222-2222-222222222222", Name: "Sakura CGI Gallery",
		Slug: "sakura-cgi-gallery", Notes: "High-res images & 4K GIF animations",
		CreatedAt: now.Add(-24 * time.Hour), UpdatedAt: now,
	}
	s.collections[col1.ID] = col1
	s.collections[col2.ID] = col2

	tags := []model.Tag{
		{ID: 1, Name: "4k", Category: "tech"},
		{ID: 2, Name: "60fps", Category: "tech"},
		{ID: 3, Name: "has_audio", Category: "tech"},
		{ID: 4, Name: "studio_lumina", Category: "artist"},
		{ID: 5, Name: "sakura_cg", Category: "artist"},
		{ID: 6, Name: "tifa_lockhart", Category: "character"},
		{ID: 7, Name: "final_fantasy", Category: "series"},
		{ID: 8, Name: "3d_animation", Category: "general"},
		{ID: 9, Name: "bedroom", Category: "general"},
		{ID: 10, Name: "outdoor", Category: "general"},
		{ID: 11, Name: "lumina_alias", Category: "artist", AliasOf: ptrInt64(4)},
	}
	for _, t := range tags {
		s.tags[t.ID] = t
	}

	t1 := time.Date(2024, 11, 18, 14, 30, 0, 0, time.UTC)
	t2 := time.Date(2025, 2, 10, 9, 15, 0, 0, time.UTC)
	t3 := time.Date(2024, 6, 4, 21, 0, 0, 0, time.UTC)

	w4k, h4k := 3840, 2160
	w1080, h1080 := 1920, 1080
	dur1, dur2 := 184.5, 42.0
	fps60 := 60.0

	m1 := model.MediaDetail{
		MediaSummary: model.MediaSummary{
			ID: "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaa1", CollectionID: col1.ID, CollectionName: col1.Name,
			Kind: "video", DriveFileID: "demo-drive-1",
			DrivePath:     "/Library/Studio Lumina 4K Pack/[Studio Lumina] Tifa Midnight 4K.mp4",
			PathInArchive: "[Studio Lumina] Tifa Midnight 4K.mp4",
			OriginalName:  "[Studio Lumina] Tifa Midnight 4K.mp4",
			MimeType:      "video/mp4", SizeBytes: 1480000000,
			ArchiveMtime: &t1, ArchiveMtimeRaw: t1.Format(time.RFC3339), ArchiveMtimeTzKnown: true,
			MetaCreationTime: &t1, EffectiveCreatedAt: &t1,
			Width: &w4k, Height: &h4k, DurationSec: &dur1, FPS: &fps60,
			VideoCodec: "h264", AudioCodec: "aac", HasAudio: true, BrowserPlayable: true, Remuxed: true,
			Title:       "Tifa Midnight Suite (4K 60fps)",
			Description: "High-detail 3D animation set inside a dimly lit modern bedroom with warm window light and smooth camera transitions.",
			IngestedAt:  now.Add(-6 * time.Hour),
		},
		SHA256: "e3b0c44298fc1c149afbf4c8996fb924", RemuxReason: "moov atom moved to front for faststart",
		EXIF: json.RawMessage(`{}`), FFProbe: json.RawMessage(`{"format":{"format_name":"mov,mp4"}}`),
		ArchiveName: "Studio_Lumina_Pack.zip.001",
		Scenes: []model.Scene{
			{ID: "sc-1", MediaID: "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaa1", SceneIndex: 0, StartSec: 0, EndSec: 45.2, Caption: "Opening slow pan across the moonlit bedroom window as Tifa sits on the bed."},
			{ID: "sc-2", MediaID: "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaa1", SceneIndex: 1, StartSec: 45.2, EndSec: 120.8, Caption: "Close-up angle under warm bedside lamp lighting with dynamic 60fps motion."},
			{ID: "sc-3", MediaID: "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaa1", SceneIndex: 2, StartSec: 120.8, EndSec: 184.5, Caption: "Final wide shot with soft bokeh reflections and gentle ambient finish."},
		},
	}

	m2 := model.MediaDetail{
		MediaSummary: model.MediaSummary{
			ID: "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaa2", CollectionID: col2.ID, CollectionName: col2.Name,
			Kind: "gif", DriveFileID: "demo-drive-2",
			DrivePath:     "/Library/Sakura CGI Gallery/Loops/Sakura_Balcony_4K.gif",
			PathInArchive: "Loops/Sakura_Balcony_4K.gif",
			OriginalName:  "Sakura_Balcony_4K.gif",
			MimeType:      "image/gif", SizeBytes: 245000000,
			ArchiveMtime: &t2, ArchiveMtimeRaw: "2025-02-10 09:15:00 (DOS local)", ArchiveMtimeTzKnown: false,
			EffectiveCreatedAt: &t2,
			Width:              &w4k, Height: &h4k, DurationSec: &dur2,
			VideoCodec: "gif", HasAudio: false, BrowserPlayable: true,
			Title:       "Sakura Balcony Loop (4K GIF)",
			Description: "Seamless 4K outdoor balcony animation under drifting cherry blossoms at sunset.",
			IngestedAt:  now.Add(-3 * time.Hour),
		},
		SHA256: "9b71d224bd62f3785d96d46ad3ea3d73",
		EXIF:   json.RawMessage(`{}`), FFProbe: json.RawMessage(`{}`),
		ArchiveName: "Sakura_Gallery.7z",
		Scenes:      []model.Scene{},
	}

	m3 := model.MediaDetail{
		MediaSummary: model.MediaSummary{
			ID: "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaa3", CollectionID: col2.ID, CollectionName: col2.Name,
			Kind: "image", DriveFileID: "demo-drive-3",
			DrivePath:     "/Library/Sakura CGI Gallery/Stills/Tifa_Studio_Portrait.png",
			PathInArchive: "Stills/Tifa_Studio_Portrait.png",
			OriginalName:  "Tifa_Studio_Portrait.png",
			MimeType:      "image/png", SizeBytes: 18500000,
			ArchiveMtime: &t3, ArchiveMtimeRaw: t3.Format(time.RFC3339), ArchiveMtimeTzKnown: true,
			MetaCreationTime: &t3, EffectiveCreatedAt: &t3,
			Width: &w1080, Height: &h1080, BrowserPlayable: true,
			Title:       "Tifa Studio Portrait (Original PNG)",
			Description: "Crisp high-resolution character render with studio rim lighting.",
			IngestedAt:  now.Add(-2 * time.Hour),
		},
		SHA256:      "2cf24dba5fb0a30e26e83b2ac5b9e29e",
		EXIF:        json.RawMessage(`{"DateTimeOriginal":"2024:06:04 21:00:00","Software":"Blender 4.2"}`),
		FFProbe:     json.RawMessage(`{}`),
		ArchiveName: "Sakura_Gallery.7z",
		Scenes:      []model.Scene{},
	}

	for _, m := range []model.MediaDetail{m1, m2, m3} {
		s.media[m.ID] = m
		for _, sc := range m.Scenes {
			s.scenesByID[sc.ID] = sc
		}
	}

	s.mediaImgEmb[m1.ID] = []float32{0.9, 0.3, 0.1, 0.2}
	s.mediaImgEmb[m2.ID] = []float32{0.3, 0.9, 0.2, 0.1}
	s.mediaImgEmb[m3.ID] = []float32{0.85, 0.35, 0.15, 0.2}

	s.mediaTags[m1.ID] = map[int64]model.MediaTag{
		1: {MediaID: m1.ID, TagID: 1, Source: "tech", Confidence: 1.0, Status: "approved"},
		2: {MediaID: m1.ID, TagID: 2, Source: "tech", Confidence: 1.0, Status: "approved"},
		3: {MediaID: m1.ID, TagID: 3, Source: "tech", Confidence: 1.0, Status: "approved"},
		4: {MediaID: m1.ID, TagID: 4, Source: "filename", Confidence: 0.85, Status: "approved"},
		6: {MediaID: m1.ID, TagID: 6, Source: "wd_tagger", Confidence: 0.91, Status: "approved"},
		7: {MediaID: m1.ID, TagID: 7, Source: "wd_tagger", Confidence: 0.88, Status: "approved"},
		8: {MediaID: m1.ID, TagID: 8, Source: "wd_tagger", Confidence: 0.78, Status: "approved"},
		9: {MediaID: m1.ID, TagID: 9, Source: "wd_tagger", Confidence: 0.36, Status: "pending"},
	}
	s.mediaTags[m2.ID] = map[int64]model.MediaTag{
		1:  {MediaID: m2.ID, TagID: 1, Source: "tech", Confidence: 1.0, Status: "approved"},
		5:  {MediaID: m2.ID, TagID: 5, Source: "folder", Confidence: 0.8, Status: "pending"},
		10: {MediaID: m2.ID, TagID: 10, Source: "wd_tagger", Confidence: 0.84, Status: "approved"},
	}
	s.mediaTags[m3.ID] = map[int64]model.MediaTag{
		5: {MediaID: m3.ID, TagID: 5, Source: "folder", Confidence: 0.9, Status: "approved"},
		6: {MediaID: m3.ID, TagID: 6, Source: "wd_tagger", Confidence: 0.94, Status: "approved"},
		7: {MediaID: m3.ID, TagID: 7, Source: "wd_tagger", Confidence: 0.82, Status: "approved"},
	}

	s.favorites[m1.ID] = now.Add(-1 * time.Hour)
	s.ratings[m1.ID] = 5
	s.ratings[m3.ID] = 4
	s.watchHistory[m1.ID] = model.WatchHistory{
		MediaID: m1.ID, PositionSec: 63.4, DurationSec: &dur1, Completed: false, PlayCount: 2, LastWatchedAt: now.Add(-20 * time.Minute),
	}

	pl := model.Playlist{
		ID: "pppppppp-pppp-pppp-pppp-ppppppppppp1", Name: "4K Favorites",
		Description: "Best 4K clips & scenes", CreatedAt: now, UpdatedAt: now,
	}
	s.playlists[pl.ID] = pl
	s.plItems[pl.ID] = []model.PlaylistItem{
		{PlaylistID: pl.ID, MediaID: m1.ID, Position: 0, AddedAt: now},
		{PlaylistID: pl.ID, MediaID: m2.ID, Position: 1, AddedAt: now},
	}
}

func ptrInt64(v int64) *int64 { return &v }

func termMatchScore(text string, terms []string) float64 {
	if len(terms) == 0 {
		return 0
	}
	hits := 0
	for _, t := range terms {
		if strings.Contains(text, t) {
			hits++
		}
	}
	if hits == 0 {
		return 0
	}
	return float64(hits) / float64(len(terms))
}

func cosineSim(a, b []float32) float64 {
	n := min(len(a), len(b))
	if n == 0 {
		return 0
	}
	var dot, na, nb float64
	for i := 0; i < n; i++ {
		dot += float64(a[i]) * float64(b[i])
		na += float64(a[i]) * float64(a[i])
		nb += float64(b[i]) * float64(b[i])
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}

func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	hx := hex.EncodeToString(b[:])
	return fmt.Sprintf("%s-%s-%s-%s-%s", hx[0:8], hx[8:12], hx[12:16], hx[16:20], hx[20:32])
}
