package store

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/media-vault/backend/internal/model"
)

type PGStore struct {
	pool    *pgxpool.Pool
	connStr string
}

func NewPGStore(ctx context.Context, connStr string) (*PGStore, error) {
	cfg, err := pgxpool.ParseConfig(connStr)
	if err != nil {
		return nil, fmt.Errorf("parse DATABASE_URL: %w", err)
	}
	cfg.MaxConns = 12
	cfg.MinConns = 0
	cfg.MaxConnLifetime = 30 * time.Minute
	cfg.MaxConnIdleTime = 2 * time.Minute

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("connect postgres: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping postgres: %w", err)
	}
	return &PGStore{pool: pool, connStr: connStr}, nil
}

func (s *PGStore) Close() {
	if s.pool != nil {
		s.pool.Close()
	}
}

func (s *PGStore) Ping(ctx context.Context) error {
	return s.pool.Ping(ctx)
}

func (s *PGStore) Mode() string { return "production" }

// RunMigrations executes *.sql files in migrationsDir in lexical order, tracking applied versions.
func (s *PGStore) RunMigrations(ctx context.Context, migrationsDir string) error {
	if _, err := s.pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			filename   TEXT PRIMARY KEY,
			applied_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
		)
	`); err != nil {
		return fmt.Errorf("ensure schema_migrations table: %w", err)
	}

	entries, err := os.ReadDir(migrationsDir)
	if err != nil {
		return fmt.Errorf("read migrations dir %q: %w", migrationsDir, err)
	}
	var sqlFiles []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(strings.ToLower(e.Name()), ".sql") {
			sqlFiles = append(sqlFiles, filepath.Join(migrationsDir, e.Name()))
		}
	}
	sort.Strings(sqlFiles)
	for _, f := range sqlFiles {
		name := filepath.Base(f)
		var already bool
		if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE filename = $1)`, name).Scan(&already); err != nil {
			return fmt.Errorf("check migration %s: %w", name, err)
		}
		if already {
			continue
		}
		raw, err := os.ReadFile(f)
		if err != nil {
			return fmt.Errorf("read migration %s: %w", f, err)
		}
		if _, err := s.pool.Exec(ctx, string(raw)); err != nil {
			return fmt.Errorf("apply migration %s: %w", f, err)
		}
		if _, err := s.pool.Exec(ctx, `INSERT INTO schema_migrations (filename) VALUES ($1) ON CONFLICT DO NOTHING`, name); err != nil {
			return fmt.Errorf("record migration %s: %w", name, err)
		}
	}
	return nil
}

func (s *PGStore) LoadSnapshot(ctx context.Context) (model.LibrarySnapshot, error) {
	snap := model.LibrarySnapshot{
		Favorites:    make(map[string]time.Time),
		Ratings:      make(map[string]int),
		WatchHistory: make(map[string]model.WatchHistory),
		SceneCounts:  make(map[string]int),
		LoadedAt:     time.Now().UTC(),
	}

	// 1. Collections
	rows, err := s.pool.Query(ctx, `SELECT id::text, name, slug, notes, f95_thread_url, created_at, updated_at FROM collections ORDER BY name`)
	if err != nil {
		return snap, fmt.Errorf("load collections: %w", err)
	}
	for rows.Next() {
		var c model.Collection
		if err := rows.Scan(&c.ID, &c.Name, &c.Slug, &c.Notes, &c.F95ThreadURL, &c.CreatedAt, &c.UpdatedAt); err != nil {
			rows.Close()
			return snap, err
		}
		snap.Collections = append(snap.Collections, c)
	}
	rows.Close()

	// 2. Tags
	rows, err = s.pool.Query(ctx, `SELECT id, name, category, alias_of FROM tags ORDER BY id`)
	if err != nil {
		return snap, fmt.Errorf("load tags: %w", err)
	}
	for rows.Next() {
		var t model.Tag
		if err := rows.Scan(&t.ID, &t.Name, &t.Category, &t.AliasOf); err != nil {
			rows.Close()
			return snap, err
		}
		snap.Tags = append(snap.Tags, t)
	}
	rows.Close()

	// 3. Media summaries (explicitly omitting heavy vectors, exif, ffprobe JSONB!)
	rows, err = s.pool.Query(ctx, `
		SELECT
			id::text, collection_id::text, kind, drive_file_id, drive_path, path_in_archive,
			original_name, mime_type, size_bytes, archive_mtime, archive_mtime_raw,
			archive_mtime_tz_known, meta_creation_time, effective_created_at,
			width, height, duration_sec, fps, video_codec, audio_codec, has_audio,
			browser_playable, remuxed, title, description,
			r2_thumb_key, r2_preview_key, r2_sprite_key, r2_sprite_vtt_key, ingested_at
		FROM media
	`)
	if err != nil {
		return snap, fmt.Errorf("load media: %w", err)
	}
	for rows.Next() {
		var m model.MediaSummary
		if err := rows.Scan(
			&m.ID, &m.CollectionID, &m.Kind, &m.DriveFileID, &m.DrivePath, &m.PathInArchive,
			&m.OriginalName, &m.MimeType, &m.SizeBytes, &m.ArchiveMtime, &m.ArchiveMtimeRaw,
			&m.ArchiveMtimeTzKnown, &m.MetaCreationTime, &m.EffectiveCreatedAt,
			&m.Width, &m.Height, &m.DurationSec, &m.FPS, &m.VideoCodec, &m.AudioCodec, &m.HasAudio,
			&m.BrowserPlayable, &m.Remuxed, &m.Title, &m.Description,
			&m.R2ThumbKey, &m.R2PreviewKey, &m.R2SpriteKey, &m.R2SpriteVttKey, &m.IngestedAt,
		); err != nil {
			rows.Close()
			return snap, err
		}
		snap.Media = append(snap.Media, m)
	}
	rows.Close()

	// 4. Media tags
	rows, err = s.pool.Query(ctx, `SELECT media_id::text, tag_id, source, confidence, status FROM media_tags WHERE status <> 'rejected'`)
	if err != nil {
		return snap, fmt.Errorf("load media_tags: %w", err)
	}
	for rows.Next() {
		var mt model.MediaTag
		if err := rows.Scan(&mt.MediaID, &mt.TagID, &mt.Source, &mt.Confidence, &mt.Status); err != nil {
			rows.Close()
			return snap, err
		}
		snap.MediaTags = append(snap.MediaTags, mt)
	}
	rows.Close()

	// 5. Scene counts
	rows, err = s.pool.Query(ctx, `SELECT media_id::text, COUNT(*) FROM scenes GROUP BY media_id`)
	if err != nil {
		return snap, fmt.Errorf("load scene counts: %w", err)
	}
	for rows.Next() {
		var mid string
		var cnt int
		if err := rows.Scan(&mid, &cnt); err != nil {
			rows.Close()
			return snap, err
		}
		snap.SceneCounts[mid] = cnt
	}
	rows.Close()

	// 6. Favorites
	rows, err = s.pool.Query(ctx, `SELECT media_id::text, created_at FROM favorites`)
	if err != nil {
		return snap, fmt.Errorf("load favorites: %w", err)
	}
	for rows.Next() {
		var mid string
		var ts time.Time
		if err := rows.Scan(&mid, &ts); err != nil {
			rows.Close()
			return snap, err
		}
		snap.Favorites[mid] = ts
	}
	rows.Close()

	// 7. Ratings
	rows, err = s.pool.Query(ctx, `SELECT media_id::text, score FROM ratings`)
	if err != nil {
		return snap, fmt.Errorf("load ratings: %w", err)
	}
	for rows.Next() {
		var mid string
		var score int
		if err := rows.Scan(&mid, &score); err != nil {
			rows.Close()
			return snap, err
		}
		snap.Ratings[mid] = score
	}
	rows.Close()

	// 8. Watch history
	rows, err = s.pool.Query(ctx, `SELECT media_id::text, position_sec, duration_sec, completed, play_count, last_watched_at FROM watch_history`)
	if err != nil {
		return snap, fmt.Errorf("load watch_history: %w", err)
	}
	for rows.Next() {
		var wh model.WatchHistory
		if err := rows.Scan(&wh.MediaID, &wh.PositionSec, &wh.DurationSec, &wh.Completed, &wh.PlayCount, &wh.LastWatchedAt); err != nil {
			rows.Close()
			return snap, err
		}
		snap.WatchHistory[wh.MediaID] = wh
	}
	rows.Close()

	// 9. Playlists + items
	rows, err = s.pool.Query(ctx, `SELECT id::text, name, description, created_at, updated_at FROM playlists ORDER BY name`)
	if err != nil {
		return snap, fmt.Errorf("load playlists: %w", err)
	}
	for rows.Next() {
		var pl model.Playlist
		if err := rows.Scan(&pl.ID, &pl.Name, &pl.Description, &pl.CreatedAt, &pl.UpdatedAt); err != nil {
			rows.Close()
			return snap, err
		}
		snap.Playlists = append(snap.Playlists, pl)
	}
	rows.Close()

	rows, err = s.pool.Query(ctx, `SELECT playlist_id::text, media_id::text, position, added_at FROM playlist_items ORDER BY playlist_id, position`)
	if err != nil {
		return snap, fmt.Errorf("load playlist_items: %w", err)
	}
	for rows.Next() {
		var item model.PlaylistItem
		if err := rows.Scan(&item.PlaylistID, &item.MediaID, &item.Position, &item.AddedAt); err != nil {
			rows.Close()
			return snap, err
		}
		snap.PlaylistItems = append(snap.PlaylistItems, item)
	}
	rows.Close()

	return snap, nil
}

// ListenChanges listens on PostgreSQL `media_vault_changed` channel with automatic reconnection.
func (s *PGStore) ListenChanges(ctx context.Context, onChange func(payload string)) {
	for {
		if ctx.Err() != nil {
			return
		}
		conn, err := pgx.Connect(ctx, s.connStr)
		if err != nil {
			log.Printf("[pg-listen] connect failed: %v (retry in 5s)", err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Second):
				continue
			}
		}
		if _, err := conn.Exec(ctx, "LISTEN media_vault_changed"); err != nil {
			_ = conn.Close(ctx)
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Second):
				continue
			}
		}
		log.Printf("[pg-listen] listening on media_vault_changed")
		for {
			notif, err := conn.WaitForNotification(ctx)
			if err != nil {
				_ = conn.Close(ctx)
				if ctx.Err() != nil {
					return
				}
				log.Printf("[pg-listen] disconnected: %v (reconnecting)", err)
				break
			}
			if onChange != nil {
				onChange(notif.Payload)
			}
		}
	}
}

func (s *PGStore) GetMediaDetail(ctx context.Context, mediaID string) (*model.MediaDetail, error) {
	var d model.MediaDetail
	var archiveName *string
	err := s.pool.QueryRow(ctx, `
		SELECT
			m.id::text, m.collection_id::text, COALESCE(c.name, ''), m.kind,
			m.drive_file_id, m.drive_path, m.path_in_archive, m.original_name, m.mime_type,
			m.size_bytes, m.sha256,
			m.archive_mtime, m.archive_mtime_raw, m.archive_mtime_tz_known,
			m.meta_creation_time, m.effective_created_at,
			m.exif, m.ffprobe, m.text_content,
			m.width, m.height, m.duration_sec, m.fps, m.video_codec, m.audio_codec,
			m.has_audio, m.bitrate, m.browser_playable, m.remuxed, m.remux_reason,
			m.title, m.description,
			m.r2_thumb_key, m.r2_preview_key, m.r2_sprite_key, m.r2_sprite_vtt_key,
			m.ingested_at, a.filename
		FROM media m
		LEFT JOIN collections c ON c.id = m.collection_id
		LEFT JOIN archives a ON a.id = m.archive_id
		WHERE m.id = $1::uuid
	`, mediaID).Scan(
		&d.ID, &d.CollectionID, &d.CollectionName, &d.Kind,
		&d.DriveFileID, &d.DrivePath, &d.PathInArchive, &d.OriginalName, &d.MimeType,
		&d.SizeBytes, &d.SHA256,
		&d.ArchiveMtime, &d.ArchiveMtimeRaw, &d.ArchiveMtimeTzKnown,
		&d.MetaCreationTime, &d.EffectiveCreatedAt,
		&d.EXIF, &d.FFProbe, &d.TextContent,
		&d.Width, &d.Height, &d.DurationSec, &d.FPS, &d.VideoCodec, &d.AudioCodec,
		&d.HasAudio, &d.Bitrate, &d.BrowserPlayable, &d.Remuxed, &d.RemuxReason,
		&d.Title, &d.Description,
		&d.R2ThumbKey, &d.R2PreviewKey, &d.R2SpriteKey, &d.R2SpriteVttKey,
		&d.IngestedAt, &archiveName,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, mapPGError(err)
	}
	if archiveName != nil {
		d.ArchiveName = *archiveName
	}
	d.StreamURL = "/api/stream/" + d.ID

	// Favorite, rating, watch history
	var favExists bool
	_ = s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM favorites WHERE media_id = $1::uuid)`, mediaID).Scan(&favExists)
	d.Favorite = favExists

	var score int
	if err := s.pool.QueryRow(ctx, `SELECT score FROM ratings WHERE media_id = $1::uuid`, mediaID).Scan(&score); err == nil {
		d.Rating = score
	}

	var wh model.WatchHistory
	if err := s.pool.QueryRow(ctx, `
		SELECT media_id::text, position_sec, duration_sec, completed, play_count, last_watched_at
		FROM watch_history WHERE media_id = $1::uuid
	`, mediaID).Scan(&wh.MediaID, &wh.PositionSec, &wh.DurationSec, &wh.Completed, &wh.PlayCount, &wh.LastWatchedAt); err == nil {
		d.WatchHistory = &wh
	}

	// Media tags
	rows, err := s.pool.Query(ctx, `
		SELECT mt.tag_id, t.name, t.category, mt.source, mt.confidence, mt.status
		FROM media_tags mt
		JOIN tags t ON t.id = mt.tag_id
		WHERE mt.media_id = $1::uuid AND mt.status <> 'rejected'
		ORDER BY t.category, t.name
	`, mediaID)
	if err == nil {
		for rows.Next() {
			var mt model.MediaTag
			mt.MediaID = mediaID
			if rows.Scan(&mt.TagID, &mt.TagName, &mt.Category, &mt.Source, &mt.Confidence, &mt.Status) == nil {
				d.Tags = append(d.Tags, mt)
			}
		}
		rows.Close()
	}

	// Playlists containing media
	rows, err = s.pool.Query(ctx, `SELECT playlist_id::text FROM playlist_items WHERE media_id = $1::uuid`, mediaID)
	if err == nil {
		for rows.Next() {
			var pid string
			if rows.Scan(&pid) == nil {
				d.PlaylistIDs = append(d.PlaylistIDs, pid)
			}
		}
		rows.Close()
	}
	if d.PlaylistIDs == nil {
		d.PlaylistIDs = []string{}
	}

	// Scenes & scene tags
	d.Scenes = []model.Scene{}
	sceneIdxByID := make(map[string]int)
	rows, err = s.pool.Query(ctx, `
		SELECT id::text, media_id::text, scene_index, start_sec, end_sec, caption, r2_keyframe_key
		FROM scenes WHERE media_id = $1::uuid ORDER BY scene_index ASC
	`, mediaID)
	if err == nil {
		for rows.Next() {
			var sc model.Scene
			if rows.Scan(&sc.ID, &sc.MediaID, &sc.SceneIndex, &sc.StartSec, &sc.EndSec, &sc.Caption, &sc.R2KeyframeKey) == nil {
				sceneIdxByID[sc.ID] = len(d.Scenes)
				d.Scenes = append(d.Scenes, sc)
			}
		}
		rows.Close()
	}
	d.SceneCount = len(d.Scenes)

	if len(d.Scenes) > 0 {
		rows, err = s.pool.Query(ctx, `
			SELECT st.scene_id::text, st.tag_id, t.name, t.category, st.source, st.confidence, st.status
			FROM scene_tags st
			JOIN scenes s ON s.id = st.scene_id
			JOIN tags t ON t.id = st.tag_id
			WHERE s.media_id = $1::uuid AND st.status <> 'rejected'
			ORDER BY st.confidence DESC
		`, mediaID)
		if err == nil {
			for rows.Next() {
				var sid string
				var mt model.MediaTag
				if rows.Scan(&sid, &mt.TagID, &mt.TagName, &mt.Category, &mt.Source, &mt.Confidence, &mt.Status) == nil {
					if idx, ok := sceneIdxByID[sid]; ok {
						d.Scenes[idx].Tags = append(d.Scenes[idx].Tags, mt)
					}
				}
			}
			rows.Close()
		}
	}

	return &d, nil
}

const (
	updateMediaSQL = `
		UPDATE media
		SET title = COALESCE($2, title),
		    description = COALESCE($3, description),
		    text_emb = CASE
		        WHEN $5::boolean THEN NULL
		        WHEN $4::halfvec(1024) IS NOT NULL THEN $4::halfvec(1024)
		        ELSE text_emb
		    END,
		    updated_at = NOW()
		WHERE id = $1::uuid
	`

	updateSceneCaptionSQL = `
		UPDATE scenes
		SET caption = $2,
		    text_emb = CASE
		        WHEN $4::boolean THEN NULL
		        WHEN $3::halfvec(1024) IS NOT NULL THEN $3::halfvec(1024)
		        ELSE text_emb
		    END,
		    updated_at = NOW()
		WHERE id = $1::uuid
	`

	hybridMediaSearchSQL = `
		WITH sem_raw AS MATERIALIZED (
			SELECT id
			FROM media
			WHERE text_emb IS NOT NULL
			ORDER BY text_emb <=> $2::halfvec(1024)
			LIMIT GREATEST($3::int * 2, 40)
		),
		sem AS (
			SELECT id, ROW_NUMBER() OVER () AS r FROM sem_raw
		),
		fts_raw AS MATERIALIZED (
			SELECT id
			FROM media
			WHERE search_tsv @@ websearch_to_tsquery('simple', $1)
			ORDER BY ts_rank_cd(search_tsv, websearch_to_tsquery('simple', $1)) DESC
			LIMIT GREATEST($3::int * 2, 40)
		),
		fts AS (
			SELECT id, ROW_NUMBER() OVER () AS r FROM fts_raw
		),
		fused AS (
			SELECT
				COALESCE(sem.id, fts.id) AS id,
				COALESCE(1.0 / (60.0 + sem.r), 0.0) + COALESCE(1.0 / (60.0 + fts.r), 0.0) AS score,
				CASE
					WHEN sem.id IS NOT NULL AND fts.id IS NOT NULL THEN 'hybrid'
					WHEN sem.id IS NOT NULL THEN 'semantic'
					ELSE 'fulltext'
				END AS match_type
			FROM sem FULL OUTER JOIN fts ON sem.id = fts.id
		)
		SELECT
			m.id::text, m.collection_id::text, COALESCE(c.name, ''), m.kind,
			m.original_name, m.title, m.description, m.width, m.height, m.duration_sec,
			m.effective_created_at, m.r2_thumb_key, m.r2_preview_key, m.r2_sprite_key, m.r2_sprite_vtt_key,
			fused.score, fused.match_type
		FROM fused
		JOIN media m ON m.id = fused.id
		LEFT JOIN collections c ON c.id = m.collection_id
		ORDER BY fused.score DESC
		LIMIT $3
	`

	hybridSceneSearchSQL = `
		WITH sem_raw AS MATERIALIZED (
			SELECT id
			FROM scenes
			WHERE text_emb IS NOT NULL
			ORDER BY text_emb <=> $2::halfvec(1024)
			LIMIT GREATEST($3::int * 2, 40)
		),
		sem AS (
			SELECT id, ROW_NUMBER() OVER () AS r FROM sem_raw
		),
		fts_raw AS MATERIALIZED (
			SELECT id
			FROM scenes
			WHERE search_tsv @@ websearch_to_tsquery('simple', $1)
			ORDER BY ts_rank_cd(search_tsv, websearch_to_tsquery('simple', $1)) DESC
			LIMIT GREATEST($3::int * 2, 40)
		),
		fts AS (
			SELECT id, ROW_NUMBER() OVER () AS r FROM fts_raw
		),
		fused AS (
			SELECT
				COALESCE(sem.id, fts.id) AS id,
				COALESCE(1.0 / (60.0 + sem.r), 0.0) + COALESCE(1.0 / (60.0 + fts.r), 0.0) AS score,
				CASE
					WHEN sem.id IS NOT NULL AND fts.id IS NOT NULL THEN 'hybrid'
					WHEN sem.id IS NOT NULL THEN 'semantic'
					ELSE 'fulltext'
				END AS match_type
			FROM sem FULL OUTER JOIN fts ON sem.id = fts.id
		)
		SELECT
			sc.id::text, sc.media_id::text,
			CASE WHEN m.title <> '' THEN m.title ELSE m.original_name END,
			m.kind, sc.scene_index, sc.start_sec, sc.end_sec, sc.caption,
			sc.r2_keyframe_key, fused.score, fused.match_type
		FROM fused
		JOIN scenes sc ON sc.id = fused.id
		JOIN media m ON m.id = sc.media_id
		ORDER BY fused.score DESC
		LIMIT $3
	`
)

func (s *PGStore) UpdateMedia(ctx context.Context, mediaID string, title, description *string, textEmb []float32, clearTextEmb bool) error {
	shouldClear := clearTextEmb || (description != nil && strings.TrimSpace(*description) == "")
	var vecLit *string
	if !shouldClear && len(textEmb) == 1024 {
		lit := formatHalfvecLiteral(textEmb)
		vecLit = &lit
	}
	ct, err := s.pool.Exec(ctx, updateMediaSQL, mediaID, title, description, vecLit, shouldClear)
	if err != nil {
		return mapPGError(err)
	}
	if ct.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PGStore) UpdateSceneCaption(ctx context.Context, sceneID string, caption string, textEmb []float32, clearTextEmb bool) error {
	shouldClear := clearTextEmb || strings.TrimSpace(caption) == ""
	var vecLit *string
	if !shouldClear && len(textEmb) == 1024 {
		lit := formatHalfvecLiteral(textEmb)
		vecLit = &lit
	}
	ct, err := s.pool.Exec(ctx, updateSceneCaptionSQL, sceneID, caption, vecLit, shouldClear)
	if err != nil {
		return mapPGError(err)
	}
	if ct.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// HybridSearch executes Reciprocal Rank Fusion over pgvector cosine distance (halfvec) + tsvector FTS
// on BOTH media descriptions AND individual scenes (for timestamp jump results).
func (s *PGStore) HybridSearch(ctx context.Context, queryText string, queryVec []float32, limit int) (*model.SearchResponse, error) {
	if limit <= 0 {
		limit = 30
	}
	if limit > 100 {
		limit = 100
	}
	vecLit := ""
	if len(queryVec) == 1024 {
		vecLit = formatHalfvecLiteral(queryVec)
	}
	res := &model.SearchResponse{
		Query:        queryText,
		SemanticUsed: vecLit != "",
		MediaHits:    []model.MediaSearchHit{},
		SceneHits:    []model.SceneSearchHit{},
	}
	likePattern := "%" + escapeILIKE(queryText) + "%"

	// --- Media Hybrid Search ---
	if vecLit != "" {
		rows, err := s.pool.Query(ctx, hybridMediaSearchSQL, queryText, vecLit, limit)
		if err != nil {
			return nil, fmt.Errorf("hybrid media search: %w", err)
		}
		for rows.Next() {
			var hit model.MediaSearchHit
			if err := rows.Scan(
				&hit.Media.ID, &hit.Media.CollectionID, &hit.Media.CollectionName, &hit.Media.Kind,
				&hit.Media.OriginalName, &hit.Media.Title, &hit.Media.Description,
				&hit.Media.Width, &hit.Media.Height, &hit.Media.DurationSec,
				&hit.Media.EffectiveCreatedAt, &hit.Media.R2ThumbKey, &hit.Media.R2PreviewKey,
				&hit.Media.R2SpriteKey, &hit.Media.R2SpriteVttKey,
				&hit.Score, &hit.MatchType,
			); err != nil {
				rows.Close()
				return nil, err
			}
			res.MediaHits = append(res.MediaHits, hit)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, fmt.Errorf("hybrid media search rows: %w", err)
		}
		rows.Close()
	} else {
		rows, err := s.pool.Query(ctx, `
			SELECT
				m.id::text, m.collection_id::text, COALESCE(c.name, ''), m.kind,
				m.original_name, m.title, m.description, m.width, m.height, m.duration_sec,
				m.effective_created_at, m.r2_thumb_key, m.r2_preview_key, m.r2_sprite_key, m.r2_sprite_vtt_key,
				COALESCE(ts_rank_cd(m.search_tsv, websearch_to_tsquery('simple', $1)), 0.01) AS score
			FROM media m
			LEFT JOIN collections c ON c.id = m.collection_id
			WHERE m.search_tsv @@ websearch_to_tsquery('simple', $1)
			   OR m.title ILIKE $2 ESCAPE '\'
			   OR m.description ILIKE $2 ESCAPE '\'
			ORDER BY score DESC
			LIMIT $3
		`, queryText, likePattern, limit)
		if err != nil {
			return nil, fmt.Errorf("fts media search: %w", err)
		}
		for rows.Next() {
			var hit model.MediaSearchHit
			hit.MatchType = "fulltext"
			if err := rows.Scan(
				&hit.Media.ID, &hit.Media.CollectionID, &hit.Media.CollectionName, &hit.Media.Kind,
				&hit.Media.OriginalName, &hit.Media.Title, &hit.Media.Description,
				&hit.Media.Width, &hit.Media.Height, &hit.Media.DurationSec,
				&hit.Media.EffectiveCreatedAt, &hit.Media.R2ThumbKey, &hit.Media.R2PreviewKey,
				&hit.Media.R2SpriteKey, &hit.Media.R2SpriteVttKey,
				&hit.Score,
			); err != nil {
				rows.Close()
				return nil, err
			}
			res.MediaHits = append(res.MediaHits, hit)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, fmt.Errorf("fts media search rows: %w", err)
		}
		rows.Close()
	}

	// --- Scene-level Hybrid Search (returns timestamp jumps!) ---
	if vecLit != "" {
		rows, err := s.pool.Query(ctx, hybridSceneSearchSQL, queryText, vecLit, limit)
		if err != nil {
			return nil, fmt.Errorf("hybrid scene search: %w", err)
		}
		for rows.Next() {
			var hit model.SceneSearchHit
			if err := rows.Scan(
				&hit.SceneID, &hit.MediaID, &hit.MediaTitle, &hit.MediaKind,
				&hit.SceneIndex, &hit.StartSec, &hit.EndSec, &hit.Caption,
				&hit.KeyframeURL, &hit.Score, &hit.MatchType,
			); err != nil {
				rows.Close()
				return nil, err
			}
			res.SceneHits = append(res.SceneHits, hit)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, fmt.Errorf("hybrid scene search rows: %w", err)
		}
		rows.Close()
	} else {
		rows, err := s.pool.Query(ctx, `
			SELECT
				sc.id::text, sc.media_id::text,
				CASE WHEN m.title <> '' THEN m.title ELSE m.original_name END,
				m.kind, sc.scene_index, sc.start_sec, sc.end_sec, sc.caption,
				sc.r2_keyframe_key,
				COALESCE(ts_rank_cd(sc.search_tsv, websearch_to_tsquery('simple', $1)), 0.01) AS score
			FROM scenes sc
			JOIN media m ON m.id = sc.media_id
			WHERE sc.search_tsv @@ websearch_to_tsquery('simple', $1)
			   OR sc.caption ILIKE $2 ESCAPE '\'
			ORDER BY score DESC
			LIMIT $3
		`, queryText, likePattern, limit)
		if err != nil {
			return nil, fmt.Errorf("fts scene search: %w", err)
		}
		for rows.Next() {
			var hit model.SceneSearchHit
			hit.MatchType = "fulltext"
			if err := rows.Scan(
				&hit.SceneID, &hit.MediaID, &hit.MediaTitle, &hit.MediaKind,
				&hit.SceneIndex, &hit.StartSec, &hit.EndSec, &hit.Caption,
				&hit.KeyframeURL, &hit.Score,
			); err != nil {
				rows.Close()
				return nil, err
			}
			res.SceneHits = append(res.SceneHits, hit)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, fmt.Errorf("fts scene search rows: %w", err)
		}
		rows.Close()
	}

	return res, nil
}

// FindSimilarMedia queries SigLIP visual embeddings (img_emb <=> $2::halfvec(1152)) using the HNSW index.
func (s *PGStore) FindSimilarMedia(ctx context.Context, mediaID string, limit int) ([]model.SimilarHit, error) {
	if limit <= 0 {
		limit = 16
	}
	if limit > 60 {
		limit = 60
	}

	// Fetch target vector first so PostgreSQL can use the HNSW index with a constant query parameter
	// (a CROSS JOIN column expression forces a full sequential scan in pgvector).
	var targetVec *string
	err := s.pool.QueryRow(ctx, `SELECT img_emb::text FROM media WHERE id = $1::uuid`, mediaID).Scan(&targetVec)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, mapPGError(err)
	}
	if targetVec == nil || *targetVec == "" {
		return []model.SimilarHit{}, nil
	}

	rows, err := s.pool.Query(ctx, `
		SELECT
			m.id::text, m.collection_id::text, COALESCE(c.name, ''), m.kind,
			m.original_name, m.title, m.width, m.height, m.duration_sec,
			m.effective_created_at, m.r2_thumb_key, m.r2_preview_key, m.r2_sprite_key, m.r2_sprite_vtt_key,
			1.0 - (m.img_emb <=> $2::halfvec(1152)) AS similarity
		FROM media m
		LEFT JOIN collections c ON c.id = m.collection_id
		WHERE m.id <> $1::uuid AND m.img_emb IS NOT NULL
		ORDER BY m.img_emb <=> $2::halfvec(1152) ASC
		LIMIT $3
	`, mediaID, *targetVec, limit)
	if err != nil {
		return nil, mapPGError(err)
	}
	defer rows.Close()

	hits := []model.SimilarHit{}
	for rows.Next() {
		var h model.SimilarHit
		if err := rows.Scan(
			&h.Media.ID, &h.Media.CollectionID, &h.Media.CollectionName, &h.Media.Kind,
			&h.Media.OriginalName, &h.Media.Title, &h.Media.Width, &h.Media.Height, &h.Media.DurationSec,
			&h.Media.EffectiveCreatedAt, &h.Media.R2ThumbKey, &h.Media.R2PreviewKey,
			&h.Media.R2SpriteKey, &h.Media.R2SpriteVttKey, &h.Similarity,
		); err != nil {
			return nil, err
		}
		hits = append(hits, h)
	}
	return hits, nil
}

func (s *PGStore) AddMediaTag(ctx context.Context, mediaID, tagName, category string) (*model.MediaTag, error) {
	normName := strings.ToLower(strings.TrimSpace(tagName))
	if normName == "" {
		return nil, fmt.Errorf("%w: empty tag name", ErrInvalid)
	}
	if category == "" {
		category = "general"
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	var tagID int64
	var actualName, actualCat string
	var aliasOf *int64
	err = tx.QueryRow(ctx, `
		INSERT INTO tags (name, category)
		VALUES ($1, $2)
		ON CONFLICT (name) DO UPDATE SET updated_at = NOW()
		RETURNING id, name, category, alias_of
	`, normName, category).Scan(&tagID, &actualName, &actualCat, &aliasOf)
	if err != nil {
		return nil, mapPGError(err)
	}

	// Follow alias chain to canonical tag so manual tagging always attaches canonical IDs.
	visited := map[int64]bool{tagID: true}
	for aliasOf != nil {
		nextID := *aliasOf
		if visited[nextID] {
			break
		}
		visited[nextID] = true
		var nName, nCat string
		var nAlias *int64
		if qErr := tx.QueryRow(ctx, `SELECT name, category, alias_of FROM tags WHERE id = $1`, nextID).Scan(&nName, &nCat, &nAlias); qErr != nil {
			break
		}
		tagID = nextID
		actualName = nName
		actualCat = nCat
		aliasOf = nAlias
	}

	_, err = tx.Exec(ctx, `
		INSERT INTO media_tags (media_id, tag_id, source, confidence, status)
		VALUES ($1::uuid, $2, 'manual', 1.0, 'approved')
		ON CONFLICT (media_id, tag_id)
		DO UPDATE SET status = 'approved', source = 'manual', confidence = 1.0, updated_at = NOW()
	`, mediaID, tagID)
	if err != nil {
		return nil, mapPGError(err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &model.MediaTag{
		MediaID:    mediaID,
		TagID:      tagID,
		TagName:    actualName,
		Category:   actualCat,
		Source:     "manual",
		Confidence: 1.0,
		Status:     "approved",
	}, nil
}

func (s *PGStore) RemoveMediaTag(ctx context.Context, mediaID string, tagID int64) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM media_tags WHERE media_id = $1::uuid AND tag_id = $2`, mediaID, tagID)
	return mapPGError(err)
}

func (s *PGStore) ReviewPendingTags(ctx context.Context, actions []PendingReviewAction) (int, error) {
	if len(actions) == 0 {
		return 0, nil
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)

	updated := 0
	for _, a := range actions {
		if a.Status != "approved" && a.Status != "rejected" {
			return 0, fmt.Errorf("%w: invalid status %q", ErrInvalid, a.Status)
		}
		ct, err := tx.Exec(ctx, `
			UPDATE media_tags SET status = $3, updated_at = NOW()
			WHERE media_id = $1::uuid AND tag_id = $2
		`, a.MediaID, a.TagID, a.Status)
		if err != nil {
			return 0, mapPGError(err)
		}
		updated += int(ct.RowsAffected())
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return updated, nil
}

func (s *PGStore) RenameTag(ctx context.Context, tagID int64, newName, newCategory string) error {
	normName := strings.ToLower(strings.TrimSpace(newName))
	if normName == "" {
		return fmt.Errorf("%w: empty tag name", ErrInvalid)
	}
	var ct pgconn.CommandTag
	var err error
	if newCategory != "" {
		ct, err = s.pool.Exec(ctx, `UPDATE tags SET name = $2, category = $3, updated_at = NOW() WHERE id = $1`, tagID, normName, newCategory)
	} else {
		ct, err = s.pool.Exec(ctx, `UPDATE tags SET name = $2, updated_at = NOW() WHERE id = $1`, tagID, normName)
	}
	if err != nil {
		return mapPGError(err)
	}
	if ct.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PGStore) SetTagAlias(ctx context.Context, tagID int64, aliasOf *int64) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	if aliasOf != nil {
		if *aliasOf == tagID {
			return fmt.Errorf("%w: tag cannot alias itself", ErrInvalid)
		}
		// Prevent transitive cycles by walking target's alias chain inside the transaction.
		cur := *aliasOf
		for depth := 0; depth < 32; depth++ {
			var next *int64
			err := tx.QueryRow(ctx, `SELECT alias_of FROM tags WHERE id = $1`, cur).Scan(&next)
			if err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return ErrNotFound
				}
				return mapPGError(err)
			}
			if next == nil {
				break
			}
			if *next == tagID {
				return fmt.Errorf("%w: alias would create a cycle", ErrConflict)
			}
			cur = *next
		}
	}
	ct, err := tx.Exec(ctx, `UPDATE tags SET alias_of = $2, updated_at = NOW() WHERE id = $1`, tagID, aliasOf)
	if err != nil {
		return mapPGError(err)
	}
	if ct.RowsAffected() == 0 {
		return ErrNotFound
	}
	return tx.Commit(ctx)
}

func (s *PGStore) MergeTags(ctx context.Context, sourceTagID, targetTagID int64, keepSourceAsAlias bool) error {
	if sourceTagID == targetTagID {
		return fmt.Errorf("%w: cannot merge tag into itself", ErrInvalid)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	// Verify both source and target tags exist before mutating anything.
	var srcExists, dstExists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM tags WHERE id = $1)`, sourceTagID).Scan(&srcExists); err != nil {
		return mapPGError(err)
	}
	if !srcExists {
		return fmt.Errorf("%w: source tag %d", ErrNotFound, sourceTagID)
	}
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM tags WHERE id = $1)`, targetTagID).Scan(&dstExists); err != nil {
		return mapPGError(err)
	}
	if !dstExists {
		return fmt.Errorf("%w: target tag %d", ErrNotFound, targetTagID)
	}

	// If targetTagID currently aliases sourceTagID (directly or transitively), clear target's alias
	// so keepSourceAsAlias cannot introduce a cycle.
	cur := targetTagID
	for depth := 0; depth < 32; depth++ {
		var next *int64
		if err := tx.QueryRow(ctx, `SELECT alias_of FROM tags WHERE id = $1`, cur).Scan(&next); err != nil || next == nil {
			break
		}
		if *next == sourceTagID {
			if _, err := tx.Exec(ctx, `UPDATE tags SET alias_of = NULL, updated_at = NOW() WHERE id = $1`, cur); err != nil {
				return mapPGError(err)
			}
			break
		}
		cur = *next
	}

	// Move media_tags (preferring approved / higher confidence on conflicts).
	_, err = tx.Exec(ctx, `
		INSERT INTO media_tags (media_id, tag_id, source, confidence, status)
		SELECT media_id, $2, source, confidence, status
		FROM media_tags WHERE tag_id = $1
		ON CONFLICT (media_id, tag_id) DO UPDATE
		SET status = CASE
				WHEN media_tags.status = 'approved' OR EXCLUDED.status = 'approved' THEN 'approved'
				WHEN media_tags.status = 'pending' OR EXCLUDED.status = 'pending' THEN 'pending'
				ELSE 'rejected'
			END,
			confidence = GREATEST(media_tags.confidence, EXCLUDED.confidence),
			updated_at = NOW()
	`, sourceTagID, targetTagID)
	if err != nil {
		return mapPGError(err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM media_tags WHERE tag_id = $1`, sourceTagID); err != nil {
		return mapPGError(err)
	}

	// Move scene_tags (also preserving strongest status).
	_, err = tx.Exec(ctx, `
		INSERT INTO scene_tags (scene_id, tag_id, source, confidence, status)
		SELECT scene_id, $2, source, confidence, status
		FROM scene_tags WHERE tag_id = $1
		ON CONFLICT (scene_id, tag_id) DO UPDATE
		SET status = CASE
				WHEN scene_tags.status = 'approved' OR EXCLUDED.status = 'approved' THEN 'approved'
				WHEN scene_tags.status = 'pending' OR EXCLUDED.status = 'pending' THEN 'pending'
				ELSE 'rejected'
			END,
			confidence = GREATEST(scene_tags.confidence, EXCLUDED.confidence)
	`, sourceTagID, targetTagID)
	if err != nil {
		return mapPGError(err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM scene_tags WHERE tag_id = $1`, sourceTagID); err != nil {
		return mapPGError(err)
	}

	// Repoint existing aliases targeting sourceTagID to targetTagID.
	if _, err := tx.Exec(ctx, `UPDATE tags SET alias_of = $2, updated_at = NOW() WHERE alias_of = $1 AND id <> $2`, sourceTagID, targetTagID); err != nil {
		return mapPGError(err)
	}

	if keepSourceAsAlias {
		if _, err := tx.Exec(ctx, `UPDATE tags SET alias_of = $2, updated_at = NOW() WHERE id = $1`, sourceTagID, targetTagID); err != nil {
			return mapPGError(err)
		}
	} else {
		if _, err := tx.Exec(ctx, `DELETE FROM tags WHERE id = $1`, sourceTagID); err != nil {
			return mapPGError(err)
		}
	}

	return tx.Commit(ctx)
}

func (s *PGStore) SetFavorite(ctx context.Context, mediaID string, fav bool) error {
	if fav {
		_, err := s.pool.Exec(ctx, `INSERT INTO favorites (media_id) VALUES ($1::uuid) ON CONFLICT DO NOTHING`, mediaID)
		return mapPGError(err)
	}
	_, err := s.pool.Exec(ctx, `DELETE FROM favorites WHERE media_id = $1::uuid`, mediaID)
	return mapPGError(err)
}

func (s *PGStore) SetRating(ctx context.Context, mediaID string, score *int) error {
	if score == nil || *score == 0 {
		_, err := s.pool.Exec(ctx, `DELETE FROM ratings WHERE media_id = $1::uuid`, mediaID)
		return mapPGError(err)
	}
	if *score < 1 || *score > 5 {
		return fmt.Errorf("%w: rating must be 1..5", ErrInvalid)
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO ratings (media_id, score, updated_at)
		VALUES ($1::uuid, $2, NOW())
		ON CONFLICT (media_id) DO UPDATE SET score = EXCLUDED.score, updated_at = NOW()
	`, mediaID, *score)
	return mapPGError(err)
}

func (s *PGStore) UpsertWatchHistory(ctx context.Context, mediaID string, positionSec float64, durationSec *float64, completed bool) error {
	if positionSec < 0 {
		positionSec = 0
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO watch_history (media_id, position_sec, duration_sec, completed, play_count, last_watched_at)
		VALUES ($1::uuid, $2, $3, $4, 1, NOW())
		ON CONFLICT (media_id) DO UPDATE SET
			position_sec = EXCLUDED.position_sec,
			duration_sec = COALESCE(EXCLUDED.duration_sec, watch_history.duration_sec),
			completed = EXCLUDED.completed,
			play_count = CASE
				WHEN NOW() - watch_history.last_watched_at > INTERVAL '10 minutes' THEN watch_history.play_count + 1
				ELSE watch_history.play_count
			END,
			last_watched_at = NOW()
	`, mediaID, positionSec, durationSec, completed)
	return mapPGError(err)
}

func (s *PGStore) CreatePlaylist(ctx context.Context, name, description string) (*model.Playlist, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, fmt.Errorf("%w: playlist name required", ErrInvalid)
	}
	var pl model.Playlist
	err := s.pool.QueryRow(ctx, `
		INSERT INTO playlists (name, description)
		VALUES ($1, $2)
		RETURNING id::text, name, description, created_at, updated_at
	`, name, description).Scan(&pl.ID, &pl.Name, &pl.Description, &pl.CreatedAt, &pl.UpdatedAt)
	if err != nil {
		return nil, err
	}
	pl.ItemIDs = []string{}
	return &pl, nil
}

func (s *PGStore) UpdatePlaylist(ctx context.Context, id, name, description string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("%w: playlist name required", ErrInvalid)
	}
	ct, err := s.pool.Exec(ctx, `
		UPDATE playlists SET name = $2, description = $3, updated_at = NOW() WHERE id = $1::uuid
	`, id, name, description)
	if err != nil {
		return mapPGError(err)
	}
	if ct.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PGStore) DeletePlaylist(ctx context.Context, id string) error {
	ct, err := s.pool.Exec(ctx, `DELETE FROM playlists WHERE id = $1::uuid`, id)
	if err != nil {
		return mapPGError(err)
	}
	if ct.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PGStore) AddPlaylistItem(ctx context.Context, playlistID, mediaID string) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO playlist_items (playlist_id, media_id, position)
		VALUES ($1::uuid, $2::uuid, COALESCE((SELECT MAX(position) + 1 FROM playlist_items WHERE playlist_id = $1::uuid), 0))
		ON CONFLICT (playlist_id, media_id) DO NOTHING
	`, playlistID, mediaID)
	return mapPGError(err)
}

func (s *PGStore) RemovePlaylistItem(ctx context.Context, playlistID, mediaID string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM playlist_items WHERE playlist_id = $1::uuid AND media_id = $2::uuid`, playlistID, mediaID)
	return mapPGError(err)
}

func (s *PGStore) ReorderPlaylist(ctx context.Context, playlistID string, mediaIDs []string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	for i, mid := range mediaIDs {
		if _, err := tx.Exec(ctx, `
			UPDATE playlist_items SET position = $3 WHERE playlist_id = $1::uuid AND media_id = $2::uuid
		`, playlistID, mid, i); err != nil {
			return mapPGError(err)
		}
	}
	return tx.Commit(ctx)
}

func escapeILIKE(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `%`, `\%`)
	s = strings.ReplaceAll(s, `_`, `\_`)
	return s
}

func formatHalfvecLiteral(v []float32) string {
	var b strings.Builder
	b.Grow(len(v) * 10)
	b.WriteByte('[')
	for i, f := range v {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatFloat(float64(f), 'f', 6, 32))
	}
	b.WriteByte(']')
	return b.String()
}

func mapPGError(err error) error {
	if err == nil {
		return nil
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "23505":
			return fmt.Errorf("%w: %s", ErrConflict, pgErr.Detail)
		case "23503":
			return fmt.Errorf("%w: referenced record missing", ErrNotFound)
		case "22P02", "23514":
			return fmt.Errorf("%w: %s", ErrInvalid, pgErr.Message)
		}
	}
	return err
}
