package store

import (
	"context"
	"errors"

	"github.com/media-vault/backend/internal/model"
)

var (
	ErrNotFound = errors.New("not found")
	ErrConflict = errors.New("conflict")
	ErrInvalid  = errors.New("invalid argument")
)

type PendingReviewAction struct {
	MediaID string `json:"media_id"`
	TagID   int64  `json:"tag_id"`
	Status  string `json:"status"` // approved or rejected
}

// Repository defines all persistence & vector search operations.
type Repository interface {
	Close()
	Ping(ctx context.Context) error
	Mode() string

	LoadSnapshot(ctx context.Context) (model.LibrarySnapshot, error)
	ListenChanges(ctx context.Context, onChange func(payload string))

	GetMediaDetail(ctx context.Context, mediaID string) (*model.MediaDetail, error)
	UpdateMedia(ctx context.Context, mediaID string, title, description *string, textEmb []float32, clearTextEmb bool) error
	UpdateSceneCaption(ctx context.Context, sceneID string, caption string, textEmb []float32, clearTextEmb bool) error

	HybridSearch(ctx context.Context, queryText string, queryVec []float32, limit int) (*model.SearchResponse, error)
	FindSimilarMedia(ctx context.Context, mediaID string, limit int) ([]model.SimilarHit, error)

	// Tag management
	AddMediaTag(ctx context.Context, mediaID, tagName, category string) (*model.MediaTag, error)
	RemoveMediaTag(ctx context.Context, mediaID string, tagID int64) error
	ReviewPendingTags(ctx context.Context, actions []PendingReviewAction) (int, error)
	RenameTag(ctx context.Context, tagID int64, newName, newCategory string) error
	SetTagAlias(ctx context.Context, tagID int64, aliasOf *int64) error
	MergeTags(ctx context.Context, sourceTagID, targetTagID int64, keepSourceAsAlias bool) error

	// User interactions
	SetFavorite(ctx context.Context, mediaID string, fav bool) error
	SetRating(ctx context.Context, mediaID string, score *int) error
	UpsertWatchHistory(ctx context.Context, mediaID string, positionSec float64, durationSec *float64, completed bool) error

	// Playlists
	CreatePlaylist(ctx context.Context, name, description string) (*model.Playlist, error)
	UpdatePlaylist(ctx context.Context, id, name, description string) error
	DeletePlaylist(ctx context.Context, id string) error
	AddPlaylistItem(ctx context.Context, playlistID, mediaID string) error
	RemovePlaylistItem(ctx context.Context, playlistID, mediaID string) error
	ReorderPlaylist(ctx context.Context, playlistID string, mediaIDs []string) error
}
