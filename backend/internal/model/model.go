package model

import (
	"encoding/json"
	"time"
)

type Collection struct {
	ID           string    `json:"id"`
	Name         string    `json:"name"`
	Slug         string    `json:"slug"`
	Notes        string    `json:"notes"`
	F95ThreadURL string    `json:"f95_thread_url"`
	MediaCount   int       `json:"media_count,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

type Tag struct {
	ID           int64  `json:"id"`
	Name         string `json:"name"`
	Category     string `json:"category"` // general, character, copyright, artist, series, tech, meta
	AliasOf      *int64 `json:"alias_of,omitempty"`
	AliasName    string `json:"alias_name,omitempty"`
	MediaCount   int    `json:"media_count,omitempty"`
	PendingCount int    `json:"pending_count,omitempty"`
}

type MediaTag struct {
	MediaID    string  `json:"media_id,omitempty"`
	TagID      int64   `json:"tag_id"`
	TagName    string  `json:"tag_name"`
	Category   string  `json:"category"`
	Source     string  `json:"source"` // wd_tagger, filename, folder, collection, tech, manual
	Confidence float32 `json:"confidence"`
	Status     string  `json:"status"` // approved, pending, rejected
}

type WatchHistory struct {
	MediaID       string    `json:"media_id"`
	PositionSec   float64   `json:"position_sec"`
	DurationSec   *float64  `json:"duration_sec,omitempty"`
	Completed     bool      `json:"completed"`
	PlayCount     int       `json:"play_count"`
	LastWatchedAt time.Time `json:"last_watched_at"`
}

type Playlist struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	ItemCount   int       `json:"item_count"`
	CoverURL    string    `json:"cover_url,omitempty"`
	ItemIDs     []string  `json:"item_ids,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type PlaylistItem struct {
	PlaylistID string    `json:"playlist_id"`
	MediaID    string    `json:"media_id"`
	Position   int       `json:"position"`
	AddedAt    time.Time `json:"added_at"`
}

// MediaSummary is the compact RAM-cached representation for instant browsing & faceting.
type MediaSummary struct {
	ID                  string     `json:"id"`
	CollectionID        string     `json:"collection_id"`
	CollectionName      string     `json:"collection_name"`
	Kind                string     `json:"kind"` // video, image, gif, other
	DriveFileID         string     `json:"drive_file_id"`
	DrivePath           string     `json:"drive_path"`
	PathInArchive       string     `json:"path_in_archive"`
	OriginalName        string     `json:"original_name"`
	MimeType            string     `json:"mime_type"`
	SizeBytes           int64      `json:"size_bytes"`
	ArchiveMtime        *time.Time `json:"archive_mtime,omitempty"`
	ArchiveMtimeRaw     string     `json:"archive_mtime_raw,omitempty"`
	ArchiveMtimeTzKnown bool       `json:"archive_mtime_tz_known"`
	MetaCreationTime    *time.Time `json:"meta_creation_time,omitempty"`
	EffectiveCreatedAt  *time.Time `json:"effective_created_at,omitempty"`
	Width               *int       `json:"width,omitempty"`
	Height              *int       `json:"height,omitempty"`
	DurationSec         *float64   `json:"duration_sec,omitempty"`
	FPS                 *float64   `json:"fps,omitempty"`
	VideoCodec          string     `json:"video_codec,omitempty"`
	AudioCodec          string     `json:"audio_codec,omitempty"`
	HasAudio            bool       `json:"has_audio"`
	BrowserPlayable     bool       `json:"browser_playable"`
	Remuxed             bool       `json:"remuxed"`
	Title               string     `json:"title"`
	Description         string     `json:"description"`
	R2ThumbKey          string     `json:"-"`
	R2PreviewKey        string     `json:"-"`
	R2SpriteKey         string     `json:"-"`
	R2SpriteVttKey      string     `json:"-"`
	ThumbURL            string     `json:"thumb_url,omitempty"`
	PreviewURL          string     `json:"preview_url,omitempty"`
	SpriteURL           string     `json:"sprite_url,omitempty"`
	SpriteVttURL        string     `json:"sprite_vtt_url,omitempty"`
	IngestedAt          time.Time  `json:"ingested_at"`

	// User state (enriched from RAM cache)
	Favorite     bool          `json:"favorite"`
	Rating       int           `json:"rating"` // 0 if unrated, 1-5 otherwise
	WatchHistory *WatchHistory `json:"watch_history,omitempty"`
	Tags         []MediaTag    `json:"tags,omitempty"`
	SceneCount   int           `json:"scene_count"`
}

type Scene struct {
	ID            string     `json:"id"`
	MediaID       string     `json:"media_id"`
	SceneIndex    int        `json:"scene_index"`
	StartSec      float64    `json:"start_sec"`
	EndSec        float64    `json:"end_sec"`
	Caption       string     `json:"caption"`
	R2KeyframeKey string     `json:"-"`
	KeyframeURL   string     `json:"keyframe_url,omitempty"`
	Tags          []MediaTag `json:"tags,omitempty"`
}

type MediaDetail struct {
	MediaSummary
	SHA256      string          `json:"sha256"`
	Bitrate     *int64          `json:"bitrate,omitempty"`
	RemuxReason string          `json:"remux_reason,omitempty"`
	EXIF        json.RawMessage `json:"exif,omitempty"`
	FFProbe     json.RawMessage `json:"ffprobe,omitempty"`
	TextContent *string         `json:"text_content,omitempty"`
	Scenes      []Scene         `json:"scenes"`
	PlaylistIDs []string        `json:"playlist_ids"`
	ArchiveName string          `json:"archive_name,omitempty"`
	StreamURL   string          `json:"stream_url"`
}

type FacetBucket struct {
	Key      string `json:"key"`
	Label    string `json:"label"`
	Category string `json:"category,omitempty"`
	TagID    int64  `json:"tag_id,omitempty"`
	Count    int    `json:"count"`
}

type LibraryFacets struct {
	Tags        []FacetBucket `json:"tags"`
	Kinds       []FacetBucket `json:"kinds"`
	Collections []FacetBucket `json:"collections"`
	Resolutions []FacetBucket `json:"resolutions"`
	Artists     []FacetBucket `json:"artists"`
	Characters  []FacetBucket `json:"characters"`
	Series      []FacetBucket `json:"series"`
}

type MediaQuery struct {
	IncludeTags   []string
	ExcludeTags   []string
	TagStatus     string // approved (default), pending, all
	Kind          string
	CollectionID  string
	PlaylistID    string
	Artist        string
	Character     string
	Series        string
	Copyright     string
	Resolution    string // 4k, 1440p, 1080p, 720p, sd
	MinHeight     int
	MaxHeight     int
	MinDuration   float64
	MaxDuration   float64
	CreatedFrom   *time.Time
	CreatedTo     *time.Time
	FavoritesOnly bool
	MinRating     int
	WatchState    string // all, unwatched, in_progress, completed
	QuickQuery    string
	Sort          string // created_desc, created_asc, ingested_desc, duration_desc, duration_asc, rating_desc, size_desc, last_watched_desc, random
	Seed          int64
	Offset        int
	Limit         int
	IncludeFacets bool
}

type MediaPage struct {
	Items  []MediaSummary `json:"items"`
	Total  int            `json:"total"`
	Offset int            `json:"offset"`
	Limit  int            `json:"limit"`
	Facets *LibraryFacets `json:"facets,omitempty"`
}

type SceneSearchHit struct {
	SceneID     string  `json:"scene_id"`
	MediaID     string  `json:"media_id"`
	MediaTitle  string  `json:"media_title"`
	MediaKind   string  `json:"media_kind"`
	SceneIndex  int     `json:"scene_index"`
	StartSec    float64 `json:"start_sec"`
	EndSec      float64 `json:"end_sec"`
	Caption     string  `json:"caption"`
	KeyframeURL string  `json:"keyframe_url,omitempty"`
	Score       float64 `json:"score"`
	MatchType   string  `json:"match_type"` // hybrid, semantic, fulltext
}

type MediaSearchHit struct {
	Media     MediaSummary `json:"media"`
	Score     float64      `json:"score"`
	MatchType string       `json:"match_type"`
}

type SearchResponse struct {
	Query        string           `json:"query"`
	SemanticUsed bool             `json:"semantic_used"`
	Notice       string           `json:"notice,omitempty"`
	MediaHits    []MediaSearchHit `json:"media_hits"`
	SceneHits    []SceneSearchHit `json:"scene_hits"`
}

type SimilarHit struct {
	Media      MediaSummary `json:"media"`
	Similarity float64      `json:"similarity"`
}

type PendingTagItem struct {
	MediaID    string  `json:"media_id"`
	MediaTitle string  `json:"media_title"`
	MediaKind  string  `json:"media_kind"`
	ThumbURL   string  `json:"thumb_url,omitempty"`
	TagID      int64   `json:"tag_id"`
	TagName    string  `json:"tag_name"`
	Category   string  `json:"category"`
	Source     string  `json:"source"`
	Confidence float32 `json:"confidence"`
}

type GroupCard struct {
	Key        string     `json:"key"`
	Name       string     `json:"name"`
	Category   string     `json:"category"`
	Count      int        `json:"count"`
	CoverURL   string     `json:"cover_url,omitempty"`
	LatestDate *time.Time `json:"latest_date,omitempty"`
}

type DriveQuota struct {
	LimitBytes        int64   `json:"limit_bytes"`
	UsageBytes        int64   `json:"usage_bytes"`
	UsageInDriveBytes int64   `json:"usage_in_drive_bytes"`
	UsedPercent       float64 `json:"used_percent"`
	Warning           bool    `json:"warning"`
}

type SystemStatus struct {
	Mode              string      `json:"mode"` // production or demo
	DatabaseConnected bool        `json:"database_connected"`
	R2Configured      bool        `json:"r2_configured"`
	DriveConfigured   bool        `json:"drive_configured"`
	EmbedderEnabled   bool        `json:"embedder_enabled"`
	MediaCount        int         `json:"media_count"`
	TagCount          int         `json:"tag_count"`
	PendingTagCount   int         `json:"pending_tag_count"`
	CollectionCount   int         `json:"collection_count"`
	CacheLoadedAt     time.Time   `json:"cache_loaded_at"`
	DriveQuota        *DriveQuota `json:"drive_quota,omitempty"`
}

// LibrarySnapshot is loaded into RAM cache on startup and on NOTIFY refreshes.
type LibrarySnapshot struct {
	Collections   []Collection
	Media         []MediaSummary
	Tags          []Tag
	MediaTags     []MediaTag
	Favorites     map[string]time.Time
	Ratings       map[string]int
	WatchHistory  map[string]WatchHistory
	Playlists     []Playlist
	PlaylistItems []PlaylistItem
	SceneCounts   map[string]int
	LoadedAt      time.Time
}
