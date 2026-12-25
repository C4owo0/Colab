package cache

import (
	"encoding/binary"
	"hash/fnv"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/media-vault/backend/internal/model"
)

// URLSigner signs private R2 preview keys on demand.
type URLSigner interface {
	PresignGet(objectKey string) string
}

type indexedMedia struct {
	summary           model.MediaSummary
	approvedCanonTags map[int64]struct{}
	pendingCanonTags  map[int64]struct{}
	allCanonTags      map[int64]struct{}
	searchBlob        string
	resBucket         string
	playlistIDs       map[string]struct{}
}

// LibraryCache holds the full metadata & tag graph in RAM for sub-millisecond filtering and faceting.
type LibraryCache struct {
	mu              sync.RWMutex
	signer          URLSigner
	loadedAt        time.Time
	collections     []model.Collection
	collectionsByID map[string]model.Collection
	tags            []model.Tag
	tagsByID        map[int64]model.Tag
	tagsByName      map[string]int64
	canonicalMap    map[int64]int64 // tagID -> canonical tagID (cycle-safe)
	media           []indexedMedia
	mediaByID       map[string]int
	playlists       []model.Playlist
	playlistsByID   map[string]model.Playlist
	pendingTags     []model.PendingTagItem
}

func New(signer URLSigner) *LibraryCache {
	return &LibraryCache{
		signer:          signer,
		collectionsByID: make(map[string]model.Collection),
		tagsByID:        make(map[int64]model.Tag),
		tagsByName:      make(map[string]int64),
		canonicalMap:    make(map[int64]int64),
		mediaByID:       make(map[string]int),
		playlistsByID:   make(map[string]model.Playlist),
	}
}

// Replace atomically swaps the in-memory index from a fresh DB snapshot.
func (c *LibraryCache) Replace(snap model.LibrarySnapshot) {
	colByID := make(map[string]model.Collection, len(snap.Collections))
	colCounts := make(map[string]int, len(snap.Collections))
	for _, col := range snap.Collections {
		colByID[col.ID] = col
	}

	tagsByID := make(map[int64]model.Tag, len(snap.Tags))
	tagsByName := make(map[string]int64, len(snap.Tags))
	for _, t := range snap.Tags {
		tagsByID[t.ID] = t
		tagsByName[strings.ToLower(strings.TrimSpace(t.Name))] = t.ID
	}

	// Build cycle-safe canonical alias map.
	canonicalMap := make(map[int64]int64, len(snap.Tags))
	for _, t := range snap.Tags {
		cur := t.ID
		visited := map[int64]bool{cur: true}
		for {
			tt, ok := tagsByID[cur]
			if !ok || tt.AliasOf == nil {
				break
			}
			next := *tt.AliasOf
			if visited[next] {
				break // Guard against broken alias cycles in DB
			}
			if _, exists := tagsByID[next]; !exists {
				break
			}
			visited[next] = true
			cur = next
		}
		canonicalMap[t.ID] = cur
	}

	// Group media_tags by media_id.
	mtByMedia := make(map[string][]model.MediaTag, len(snap.Media))
	tagApprovedCount := make(map[int64]int)
	tagPendingCount := make(map[int64]int)

	for _, mt := range snap.MediaTags {
		if t, ok := tagsByID[mt.TagID]; ok {
			mt.TagName = t.Name
			mt.Category = t.Category
		}
		mtByMedia[mt.MediaID] = append(mtByMedia[mt.MediaID], mt)
	}

	// Group playlist items.
	plByMedia := make(map[string]map[string]struct{})
	plItemsByPlaylist := make(map[string][]model.PlaylistItem)
	for _, item := range snap.PlaylistItems {
		plItemsByPlaylist[item.PlaylistID] = append(plItemsByPlaylist[item.PlaylistID], item)
		if plByMedia[item.MediaID] == nil {
			plByMedia[item.MediaID] = make(map[string]struct{})
		}
		plByMedia[item.MediaID][item.PlaylistID] = struct{}{}
	}
	for pid := range plItemsByPlaylist {
		sort.Slice(plItemsByPlaylist[pid], func(i, j int) bool {
			return plItemsByPlaylist[pid][i].Position < plItemsByPlaylist[pid][j].Position
		})
	}

	// Index media items.
	indexed := make([]indexedMedia, 0, len(snap.Media))
	mediaByID := make(map[string]int, len(snap.Media))
	pendingList := make([]model.PendingTagItem, 0)

	for _, m := range snap.Media {
		if col, ok := colByID[m.CollectionID]; ok {
			m.CollectionName = col.Name
			colCounts[m.CollectionID]++
		}
		if _, fav := snap.Favorites[m.ID]; fav {
			m.Favorite = true
		}
		if score, ok := snap.Ratings[m.ID]; ok {
			m.Rating = score
		}
		if wh, ok := snap.WatchHistory[m.ID]; ok {
			whCopy := wh
			m.WatchHistory = &whCopy
		}
		m.SceneCount = snap.SceneCounts[m.ID]

		approvedSet := make(map[int64]struct{})
		pendingSet := make(map[int64]struct{})
		allSet := make(map[int64]struct{})
		var tagNames []string

		mts := mtByMedia[m.ID]
		sort.Slice(mts, func(i, j int) bool {
			if mts[i].Category != mts[j].Category {
				return mts[i].Category < mts[j].Category
			}
			return mts[i].TagName < mts[j].TagName
		})
		m.Tags = mts

		for _, mt := range mts {
			if mt.Status == "rejected" {
				continue
			}
			canonID := canonicalMap[mt.TagID]
			if canonID == 0 {
				canonID = mt.TagID
			}
			if mt.Status == "approved" {
				if _, seen := approvedSet[canonID]; !seen {
					approvedSet[canonID] = struct{}{}
					tagApprovedCount[canonID]++
				}
				allSet[canonID] = struct{}{}
			} else if mt.Status == "pending" {
				if _, seen := pendingSet[canonID]; !seen {
					pendingSet[canonID] = struct{}{}
					tagPendingCount[canonID]++
				}
				allSet[canonID] = struct{}{}
				pendingList = append(pendingList, model.PendingTagItem{
					MediaID:    m.ID,
					MediaTitle: displayTitle(m),
					MediaKind:  m.Kind,
					TagID:      mt.TagID,
					TagName:    mt.TagName,
					Category:   mt.Category,
					Source:     mt.Source,
					Confidence: mt.Confidence,
				})
			}
			tagNames = append(tagNames, mt.TagName)
			if ct, ok := tagsByID[canonID]; ok && ct.Name != mt.TagName {
				tagNames = append(tagNames, ct.Name)
			}
		}

		blob := strings.ToLower(strings.Join([]string{
			m.Title,
			m.OriginalName,
			m.PathInArchive,
			m.CollectionName,
			m.Description,
			strings.Join(tagNames, " "),
		}, "\n"))

		idx := len(indexed)
		mediaByID[m.ID] = idx
		indexed = append(indexed, indexedMedia{
			summary:           m,
			approvedCanonTags: approvedSet,
			pendingCanonTags:  pendingSet,
			allCanonTags:      allSet,
			searchBlob:        blob,
			resBucket:         resolutionBucket(m.Width, m.Height),
			playlistIDs:       plByMedia[m.ID],
		})
	}

	// Enrich collections with media counts.
	cols := make([]model.Collection, 0, len(snap.Collections))
	for _, col := range snap.Collections {
		col.MediaCount = colCounts[col.ID]
		colByID[col.ID] = col
		cols = append(cols, col)
	}
	sort.Slice(cols, func(i, j int) bool { return strings.ToLower(cols[i].Name) < strings.ToLower(cols[j].Name) })

	// Enrich tags with counts and alias names.
	tags := make([]model.Tag, 0, len(snap.Tags))
	for _, t := range snap.Tags {
		t.MediaCount = tagApprovedCount[t.ID]
		t.PendingCount = tagPendingCount[t.ID]
		if t.AliasOf != nil {
			if target, ok := tagsByID[*t.AliasOf]; ok {
				t.AliasName = target.Name
			}
		}
		tagsByID[t.ID] = t
		tags = append(tags, t)
	}
	sort.Slice(tags, func(i, j int) bool {
		if tags[i].MediaCount != tags[j].MediaCount {
			return tags[i].MediaCount > tags[j].MediaCount
		}
		return tags[i].Name < tags[j].Name
	})

	// Enrich playlists with ordered item IDs.
	pls := make([]model.Playlist, 0, len(snap.Playlists))
	plByID := make(map[string]model.Playlist, len(snap.Playlists))
	for _, pl := range snap.Playlists {
		items := plItemsByPlaylist[pl.ID]
		pl.ItemCount = len(items)
		pl.ItemIDs = make([]string, 0, len(items))
		for _, it := range items {
			pl.ItemIDs = append(pl.ItemIDs, it.MediaID)
		}
		plByID[pl.ID] = pl
		pls = append(pls, pl)
	}
	sort.Slice(pls, func(i, j int) bool { return strings.ToLower(pls[i].Name) < strings.ToLower(pls[j].Name) })

	loadedAt := snap.LoadedAt
	if loadedAt.IsZero() {
		loadedAt = time.Now().UTC()
	}

	c.mu.Lock()
	c.loadedAt = loadedAt
	c.collections = cols
	c.collectionsByID = colByID
	c.tags = tags
	c.tagsByID = tagsByID
	c.tagsByName = tagsByName
	c.canonicalMap = canonicalMap
	c.media = indexed
	c.mediaByID = mediaByID
	c.playlists = pls
	c.playlistsByID = plByID
	c.pendingTags = pendingList
	c.mu.Unlock()
}

func (c *LibraryCache) Stats() (mediaCount, tagCount, pendingCount, collectionCount int, loadedAt time.Time) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.media), len(c.tags), len(c.pendingTags), len(c.collections), c.loadedAt
}

func (c *LibraryCache) GetMediaByID(id string) (model.MediaSummary, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	idx, ok := c.mediaByID[id]
	if !ok {
		return model.MediaSummary{}, false
	}
	return c.hydrateURLs(c.media[idx].summary), true
}

func (c *LibraryCache) ListCollections() []model.Collection {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]model.Collection, len(c.collections))
	copy(out, c.collections)
	return out
}

func (c *LibraryCache) ListTags(category, query string) []model.Tag {
	c.mu.RLock()
	defer c.mu.RUnlock()
	q := strings.ToLower(strings.TrimSpace(query))
	cat := strings.ToLower(strings.TrimSpace(category))
	out := make([]model.Tag, 0, len(c.tags))
	for _, t := range c.tags {
		if cat != "" && t.Category != cat {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(t.Name), q) {
			continue
		}
		out = append(out, t)
	}
	return out
}

func (c *LibraryCache) ListPendingTags(sourceFilter, tagFilter string, limit int) []model.PendingTagItem {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if limit <= 0 {
		limit = 200
	}
	sf := strings.ToLower(strings.TrimSpace(sourceFilter))
	tf := strings.ToLower(strings.TrimSpace(tagFilter))
	out := make([]model.PendingTagItem, 0, min(limit, len(c.pendingTags)))
	for _, item := range c.pendingTags {
		if sf != "" && strings.ToLower(item.Source) != sf {
			continue
		}
		if tf != "" && !strings.Contains(strings.ToLower(item.TagName), tf) {
			continue
		}
		if idx, ok := c.mediaByID[item.MediaID]; ok {
			item.ThumbURL = c.presign(c.media[idx].summary.R2ThumbKey)
		}
		out = append(out, item)
		if len(out) >= limit {
			break
		}
	}
	return out
}

func (c *LibraryCache) ListPlaylists() []model.Playlist {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]model.Playlist, len(c.playlists))
	for i, pl := range c.playlists {
		if len(pl.ItemIDs) > 0 {
			if idx, ok := c.mediaByID[pl.ItemIDs[0]]; ok {
				pl.CoverURL = c.presign(c.media[idx].summary.R2ThumbKey)
			}
		}
		out[i] = pl
	}
	return out
}

func (c *LibraryCache) WatchHistory(onlyInProgress bool, limit int) []model.MediaSummary {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if limit <= 0 {
		limit = 100
	}
	var list []model.MediaSummary
	for _, im := range c.media {
		wh := im.summary.WatchHistory
		if wh == nil {
			continue
		}
		if onlyInProgress && (wh.Completed || wh.PositionSec <= 0) {
			continue
		}
		list = append(list, im.summary)
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i].WatchHistory.LastWatchedAt.After(list[j].WatchHistory.LastWatchedAt)
	})
	if len(list) > limit {
		list = list[:limit]
	}
	for i := range list {
		list[i] = c.hydrateURLs(list[i])
	}
	return list
}

// ListGroups powers browsing by character / artist / series / copyright / collection.
func (c *LibraryCache) ListGroups(category string) []model.GroupCard {
	c.mu.RLock()
	defer c.mu.RUnlock()

	cat := strings.ToLower(strings.TrimSpace(category))
	if cat == "collection" || cat == "collections" {
		type colAgg struct {
			card model.GroupCard
		}
		aggs := make(map[string]*colAgg, len(c.collections))
		for _, col := range c.collections {
			aggs[col.ID] = &colAgg{
				card: model.GroupCard{
					Key:      col.ID,
					Name:     col.Name,
					Category: "collection",
					Count:    col.MediaCount,
				},
			}
		}
		for _, im := range c.media {
			a, ok := aggs[im.summary.CollectionID]
			if !ok {
				continue
			}
			if a.card.CoverURL == "" && im.summary.R2ThumbKey != "" {
				a.card.CoverURL = c.presign(im.summary.R2ThumbKey)
			}
			if im.summary.EffectiveCreatedAt != nil {
				if a.card.LatestDate == nil || im.summary.EffectiveCreatedAt.After(*a.card.LatestDate) {
					t := *im.summary.EffectiveCreatedAt
					a.card.LatestDate = &t
				}
			}
		}
		out := make([]model.GroupCard, 0, len(aggs))
		for _, a := range aggs {
			out = append(out, a.card)
		}
		sort.Slice(out, func(i, j int) bool {
			if out[i].Count != out[j].Count {
				return out[i].Count > out[j].Count
			}
			return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
		})
		return out
	}

	// Tag-based grouping (character, artist, series, copyright) using canonical tags.
	aggs := make(map[int64]*model.GroupCard)
	for _, im := range c.media {
		for canonID := range im.approvedCanonTags {
			t, ok := c.tagsByID[canonID]
			if !ok || t.Category != cat {
				continue
			}
			card, exists := aggs[canonID]
			if !exists {
				card = &model.GroupCard{
					Key:      t.Name,
					Name:     t.Name,
					Category: cat,
				}
				aggs[canonID] = card
			}
			card.Count++
			if card.CoverURL == "" && im.summary.R2ThumbKey != "" {
				card.CoverURL = c.presign(im.summary.R2ThumbKey)
			}
			if im.summary.EffectiveCreatedAt != nil {
				if card.LatestDate == nil || im.summary.EffectiveCreatedAt.After(*card.LatestDate) {
					ts := *im.summary.EffectiveCreatedAt
					card.LatestDate = &ts
				}
			}
		}
	}

	out := make([]model.GroupCard, 0, len(aggs))
	for _, card := range aggs {
		out = append(out, *card)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// Query filters, sorts, facets, and paginates the library entirely in RAM.
func (c *LibraryCache) Query(q model.MediaQuery) model.MediaPage {
	c.mu.RLock()
	defer c.mu.RUnlock()

	if q.Limit <= 0 {
		q.Limit = 60
	}
	if q.Limit > 500 {
		q.Limit = 500
	}
	if q.Offset < 0 {
		q.Offset = 0
	}
	if q.TagStatus == "" {
		q.TagStatus = "approved"
	}

	// Resolve include/exclude tag filters to canonical IDs.
	includeIDs := make([]int64, 0, len(q.IncludeTags)+4)
	unresolvedInclude := false
	addRequiredTag := func(raw string) {
		raw = strings.ToLower(strings.TrimSpace(raw))
		if raw == "" {
			return
		}
		id, ok := c.tagsByName[raw]
		if !ok {
			unresolvedInclude = true
			return
		}
		if canon := c.canonicalMap[id]; canon != 0 {
			id = canon
		}
		includeIDs = append(includeIDs, id)
	}
	for _, name := range q.IncludeTags {
		addRequiredTag(name)
	}
	addRequiredTag(q.Artist)
	addRequiredTag(q.Character)
	addRequiredTag(q.Series)
	addRequiredTag(q.Copyright)

	if unresolvedInclude {
		return model.MediaPage{
			Items:  []model.MediaSummary{},
			Total:  0,
			Offset: q.Offset,
			Limit:  q.Limit,
			Facets: emptyFacets(q.IncludeFacets),
		}
	}

	excludeIDs := make([]int64, 0, len(q.ExcludeTags))
	for _, name := range q.ExcludeTags {
		name = strings.ToLower(strings.TrimSpace(name))
		if name == "" {
			continue
		}
		if id, ok := c.tagsByName[name]; ok {
			if canon := c.canonicalMap[id]; canon != 0 {
				id = canon
			}
			excludeIDs = append(excludeIDs, id)
		}
	}

	quickTerms := strings.Fields(strings.ToLower(strings.TrimSpace(q.QuickQuery)))
	kindFilter := strings.ToLower(strings.TrimSpace(q.Kind))
	resFilter := strings.ToLower(strings.TrimSpace(q.Resolution))
	watchFilter := strings.ToLower(strings.TrimSpace(q.WatchState))

	// Match pass
	matchedIndices := make([]int, 0, len(c.media))
	for i := range c.media {
		im := &c.media[i]
		m := &im.summary

		if kindFilter != "" && m.Kind != kindFilter {
			continue
		}
		if q.CollectionID != "" && m.CollectionID != q.CollectionID {
			continue
		}
		if q.PlaylistID != "" {
			if _, inPL := im.playlistIDs[q.PlaylistID]; !inPL {
				continue
			}
		}
		if resFilter != "" && im.resBucket != resFilter {
			continue
		}
		if q.MinHeight > 0 && (m.Height == nil || *m.Height < q.MinHeight) {
			continue
		}
		if q.MaxHeight > 0 && (m.Height == nil || *m.Height > q.MaxHeight) {
			continue
		}
		if q.MinDuration > 0 && (m.DurationSec == nil || *m.DurationSec < q.MinDuration) {
			continue
		}
		if q.MaxDuration > 0 && (m.DurationSec == nil || *m.DurationSec > q.MaxDuration) {
			continue
		}
		if q.CreatedFrom != nil {
			if m.EffectiveCreatedAt == nil || m.EffectiveCreatedAt.Before(*q.CreatedFrom) {
				continue
			}
		}
		if q.CreatedTo != nil {
			if m.EffectiveCreatedAt == nil || m.EffectiveCreatedAt.After(*q.CreatedTo) {
				continue
			}
		}
		if q.FavoritesOnly && !m.Favorite {
			continue
		}
		if q.MinRating > 0 && m.Rating < q.MinRating {
			continue
		}
		switch watchFilter {
		case "unwatched":
			if m.WatchHistory != nil {
				continue
			}
		case "in_progress":
			if m.WatchHistory == nil || m.WatchHistory.Completed || m.WatchHistory.PositionSec <= 0 {
				continue
			}
		case "completed":
			if m.WatchHistory == nil || !m.WatchHistory.Completed {
				continue
			}
		}

		tagSet := im.approvedCanonTags
		if q.TagStatus == "pending" {
			tagSet = im.pendingCanonTags
		} else if q.TagStatus == "all" {
			tagSet = im.allCanonTags
		}

		okTags := true
		for _, reqID := range includeIDs {
			if _, has := tagSet[reqID]; !has {
				okTags = false
				break
			}
		}
		if !okTags {
			continue
		}
		for _, excID := range excludeIDs {
			if _, has := tagSet[excID]; has {
				okTags = false
				break
			}
		}
		if !okTags {
			continue
		}

		if len(quickTerms) > 0 {
			okSearch := true
			for _, term := range quickTerms {
				if !strings.Contains(im.searchBlob, term) {
					okSearch = false
					break
				}
			}
			if !okSearch {
				continue
			}
		}

		matchedIndices = append(matchedIndices, i)
	}

	// Facets computed over all matched results (before pagination).
	var facets *model.LibraryFacets
	if q.IncludeFacets {
		facets = c.computeFacets(matchedIndices, q.TagStatus)
	}

	// Sort matched results.
	c.sortIndices(matchedIndices, q.Sort, q.Seed, q.PlaylistID)

	total := len(matchedIndices)
	start := q.Offset
	if start > total {
		start = total
	}
	end := start + q.Limit
	if end > total {
		end = total
	}

	items := make([]model.MediaSummary, 0, end-start)
	for _, idx := range matchedIndices[start:end] {
		items = append(items, c.hydrateURLs(c.media[idx].summary))
	}

	return model.MediaPage{
		Items:  items,
		Total:  total,
		Offset: q.Offset,
		Limit:  q.Limit,
		Facets: facets,
	}
}

func (c *LibraryCache) computeFacets(indices []int, tagStatus string) *model.LibraryFacets {
	tagCounts := make(map[int64]int)
	kindCounts := make(map[string]int)
	colCounts := make(map[string]int)
	resCounts := make(map[string]int)

	for _, idx := range indices {
		im := &c.media[idx]
		kindCounts[im.summary.Kind]++
		if im.summary.CollectionID != "" {
			colCounts[im.summary.CollectionID]++
		}
		if im.resBucket != "" {
			resCounts[im.resBucket]++
		}
		tagSet := im.approvedCanonTags
		if tagStatus == "pending" {
			tagSet = im.pendingCanonTags
		} else if tagStatus == "all" {
			tagSet = im.allCanonTags
		}
		for tid := range tagSet {
			tagCounts[tid]++
		}
	}

	f := &model.LibraryFacets{
		Tags:        make([]model.FacetBucket, 0, min(len(tagCounts), 150)),
		Kinds:       make([]model.FacetBucket, 0, len(kindCounts)),
		Collections: make([]model.FacetBucket, 0, len(colCounts)),
		Resolutions: make([]model.FacetBucket, 0, len(resCounts)),
		Artists:     make([]model.FacetBucket, 0),
		Characters:  make([]model.FacetBucket, 0),
		Series:      make([]model.FacetBucket, 0),
	}

	for tid, cnt := range tagCounts {
		t, ok := c.tagsByID[tid]
		if !ok {
			continue
		}
		b := model.FacetBucket{
			Key:      t.Name,
			Label:    t.Name,
			Category: t.Category,
			TagID:    t.ID,
			Count:    cnt,
		}
		f.Tags = append(f.Tags, b)
		switch t.Category {
		case "artist":
			f.Artists = append(f.Artists, b)
		case "character":
			f.Characters = append(f.Characters, b)
		case "series":
			f.Series = append(f.Series, b)
		}
	}
	sortFacets(f.Tags)
	if len(f.Tags) > 150 {
		f.Tags = f.Tags[:150]
	}
	sortFacets(f.Artists)
	sortFacets(f.Characters)
	sortFacets(f.Series)

	for k, cnt := range kindCounts {
		f.Kinds = append(f.Kinds, model.FacetBucket{Key: k, Label: k, Count: cnt})
	}
	sortFacets(f.Kinds)

	for cid, cnt := range colCounts {
		label := cid
		if col, ok := c.collectionsByID[cid]; ok {
			label = col.Name
		}
		f.Collections = append(f.Collections, model.FacetBucket{Key: cid, Label: label, Count: cnt})
	}
	sortFacets(f.Collections)

	resOrder := []string{"4k", "1440p", "1080p", "720p", "sd"}
	for _, r := range resOrder {
		if cnt := resCounts[r]; cnt > 0 {
			f.Resolutions = append(f.Resolutions, model.FacetBucket{Key: r, Label: strings.ToUpper(r), Count: cnt})
		}
	}

	return f
}

func (c *LibraryCache) sortIndices(indices []int, sortBy string, seed int64, playlistID string) {
	if playlistID != "" && (sortBy == "" || sortBy == "playlist") {
		if pl, ok := c.playlistsByID[playlistID]; ok {
			pos := make(map[string]int, len(pl.ItemIDs))
			for i, mid := range pl.ItemIDs {
				pos[mid] = i
			}
			sort.SliceStable(indices, func(i, j int) bool {
				return pos[c.media[indices[i]].summary.ID] < pos[c.media[indices[j]].summary.ID]
			})
			return
		}
	}

	switch strings.ToLower(strings.TrimSpace(sortBy)) {
	case "created_asc":
		sort.SliceStable(indices, func(i, j int) bool {
			return compareTimePtrAsc(c.media[indices[i]].summary.EffectiveCreatedAt, c.media[indices[j]].summary.EffectiveCreatedAt)
		})
	case "ingested_desc":
		sort.SliceStable(indices, func(i, j int) bool {
			return c.media[indices[i]].summary.IngestedAt.After(c.media[indices[j]].summary.IngestedAt)
		})
	case "duration_desc":
		sort.SliceStable(indices, func(i, j int) bool {
			di, dj := c.media[indices[i]].summary.DurationSec, c.media[indices[j]].summary.DurationSec
			if di == nil && dj == nil {
				return false
			}
			if di == nil {
				return false
			}
			if dj == nil {
				return true
			}
			return *di > *dj
		})
	case "duration_asc":
		sort.SliceStable(indices, func(i, j int) bool {
			di, dj := c.media[indices[i]].summary.DurationSec, c.media[indices[j]].summary.DurationSec
			if di == nil && dj == nil {
				return false
			}
			if di == nil {
				return false
			}
			if dj == nil {
				return true
			}
			return *di < *dj
		})
	case "rating_desc":
		sort.SliceStable(indices, func(i, j int) bool {
			ri, rj := c.media[indices[i]].summary.Rating, c.media[indices[j]].summary.Rating
			if ri != rj {
				return ri > rj
			}
			return compareTimePtrDesc(c.media[indices[i]].summary.EffectiveCreatedAt, c.media[indices[j]].summary.EffectiveCreatedAt)
		})
	case "size_desc":
		sort.SliceStable(indices, func(i, j int) bool {
			return c.media[indices[i]].summary.SizeBytes > c.media[indices[j]].summary.SizeBytes
		})
	case "last_watched_desc":
		sort.SliceStable(indices, func(i, j int) bool {
			wi, wj := c.media[indices[i]].summary.WatchHistory, c.media[indices[j]].summary.WatchHistory
			if wi == nil && wj == nil {
				return false
			}
			if wi == nil {
				return false
			}
			if wj == nil {
				return true
			}
			return wi.LastWatchedAt.After(wj.LastWatchedAt)
		})
	case "random":
		if seed == 0 {
			seed = time.Now().UnixNano()
		}
		// Deterministic hash shuffle per seed so pagination stays stable across pages!
		sort.Slice(indices, func(i, j int) bool {
			hi := seededHash(c.media[indices[i]].summary.ID, seed)
			hj := seededHash(c.media[indices[j]].summary.ID, seed)
			return hi < hj
		})
	default: // created_desc (original date preserved!)
		sort.SliceStable(indices, func(i, j int) bool {
			ti, tj := c.media[indices[i]].summary.EffectiveCreatedAt, c.media[indices[j]].summary.EffectiveCreatedAt
			if ti != nil && tj != nil && !ti.Equal(*tj) {
				return ti.After(*tj)
			}
			if ti != nil && tj == nil {
				return true
			}
			if ti == nil && tj != nil {
				return false
			}
			return c.media[indices[i]].summary.IngestedAt.After(c.media[indices[j]].summary.IngestedAt)
		})
	}
}

func (c *LibraryCache) hydrateURLs(m model.MediaSummary) model.MediaSummary {
	if m.ThumbURL == "" && m.R2ThumbKey != "" {
		m.ThumbURL = c.presign(m.R2ThumbKey)
	}
	if m.PreviewURL == "" && m.R2PreviewKey != "" {
		m.PreviewURL = c.presign(m.R2PreviewKey)
	}
	if m.SpriteURL == "" && m.R2SpriteKey != "" {
		m.SpriteURL = c.presign(m.R2SpriteKey)
	}
	if m.SpriteVttURL == "" && m.R2SpriteVttKey != "" {
		m.SpriteVttURL = c.presign(m.R2SpriteVttKey)
	}
	return m
}

func (c *LibraryCache) presign(key string) string {
	if key == "" {
		return ""
	}
	if strings.HasPrefix(key, "http://") || strings.HasPrefix(key, "https://") || strings.HasPrefix(key, "/") || strings.HasPrefix(key, "data:") {
		return key
	}
	if c.signer == nil {
		return ""
	}
	return c.signer.PresignGet(key)
}

func emptyFacets(include bool) *model.LibraryFacets {
	if !include {
		return nil
	}
	return &model.LibraryFacets{
		Tags:        []model.FacetBucket{},
		Kinds:       []model.FacetBucket{},
		Collections: []model.FacetBucket{},
		Resolutions: []model.FacetBucket{},
		Artists:     []model.FacetBucket{},
		Characters:  []model.FacetBucket{},
		Series:      []model.FacetBucket{},
	}
}

func sortFacets(s []model.FacetBucket) {
	sort.Slice(s, func(i, j int) bool {
		if s[i].Count != s[j].Count {
			return s[i].Count > s[j].Count
		}
		return s[i].Label < s[j].Label
	})
}

func resolutionBucket(w, h *int) string {
	if h == nil && w == nil {
		return ""
	}
	maxDim := 0
	if h != nil && *h > maxDim {
		maxDim = *h
	}
	if w != nil {
		// Use standard vertical height if available; handle vertical/ultrawide 4K gracefully.
		if *w >= 3800 || (h != nil && *h >= 2100) {
			return "4k"
		}
	}
	if h == nil {
		return ""
	}
	switch {
	case *h >= 2100:
		return "4k"
	case *h >= 1400:
		return "1440p"
	case *h >= 1000:
		return "1080p"
	case *h >= 700:
		return "720p"
	case *h > 0:
		return "sd"
	default:
		return ""
	}
}

func compareTimePtrAsc(a, b *time.Time) bool {
	if a == nil && b == nil {
		return false
	}
	if a == nil {
		return false
	}
	if b == nil {
		return true
	}
	return a.Before(*b)
}

func compareTimePtrDesc(a, b *time.Time) bool {
	if a == nil && b == nil {
		return false
	}
	if a == nil {
		return false
	}
	if b == nil {
		return true
	}
	return a.After(*b)
}

func displayTitle(m model.MediaSummary) string {
	if m.Title != "" {
		return m.Title
	}
	return m.OriginalName
}

func seededHash(id string, seed int64) uint64 {
	var b [8]byte
	// SplitMix64 avalanche on seed to decorrelate adjacent timestamps with zero heap allocation.
	z := uint64(seed) + 0x9e3779b97f4a7c15
	z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
	z = (z ^ (z >> 27)) * 0x94d049bb133111eb
	z = z ^ (z >> 31)
	binary.LittleEndian.PutUint64(b[:], z)

	h := fnv.New64a()
	_, _ = h.Write(b[:])
	_, _ = h.Write([]byte(id))
	return h.Sum64()
}
