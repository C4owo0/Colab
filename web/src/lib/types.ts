export type MediaKind = 'video' | 'image' | 'gif' | 'other';
export type TagCategory = 'general' | 'character' | 'copyright' | 'artist' | 'series' | 'tech' | 'meta';
export type TagStatus = 'approved' | 'pending' | 'rejected';

export interface Collection {
	id: string;
	name: string;
	slug: string;
	notes: string;
	f95_thread_url: string;
	media_count?: number;
	created_at: string;
	updated_at: string;
}

export interface Tag {
	id: number;
	name: string;
	category: TagCategory;
	alias_of?: number | null;
	alias_name?: string;
	media_count?: number;
	pending_count?: number;
}

export interface MediaTag {
	media_id?: string;
	tag_id: number;
	tag_name: string;
	category: TagCategory;
	source: string;
	confidence: number;
	status: TagStatus;
}

export interface WatchHistory {
	media_id: string;
	position_sec: number;
	duration_sec?: number | null;
	completed: boolean;
	play_count: number;
	last_watched_at: string;
}

export interface MediaSummary {
	id: string;
	collection_id: string;
	collection_name: string;
	kind: MediaKind;
	drive_file_id: string;
	drive_path: string;
	path_in_archive: string;
	original_name: string;
	mime_type: string;
	size_bytes: number;
	archive_mtime?: string | null;
	archive_mtime_raw?: string;
	archive_mtime_tz_known: boolean;
	meta_creation_time?: string | null;
	effective_created_at?: string | null;
	width?: number | null;
	height?: number | null;
	duration_sec?: number | null;
	fps?: number | null;
	video_codec?: string;
	audio_codec?: string;
	has_audio: boolean;
	browser_playable: boolean;
	remuxed: boolean;
	title: string;
	description: string;
	thumb_url?: string;
	preview_url?: string;
	sprite_url?: string;
	sprite_vtt_url?: string;
	ingested_at: string;
	favorite: boolean;
	rating: number;
	watch_history?: WatchHistory | null;
	tags?: MediaTag[];
	scene_count: number;
}

export interface Scene {
	id: string;
	media_id: string;
	scene_index: number;
	start_sec: number;
	end_sec: number;
	caption: string;
	keyframe_url?: string;
	tags?: MediaTag[];
}

export interface MediaDetail extends MediaSummary {
	sha256: string;
	bitrate?: number | null;
	remux_reason?: string;
	exif?: Record<string, unknown>;
	ffprobe?: Record<string, unknown>;
	text_content?: string | null;
	scenes: Scene[];
	playlist_ids: string[];
	archive_name?: string;
	stream_url: string;
}

export interface FacetBucket {
	key: string;
	label: string;
	category?: TagCategory;
	tag_id?: number;
	count: number;
}

export interface LibraryFacets {
	tags: FacetBucket[];
	kinds: FacetBucket[];
	collections: FacetBucket[];
	resolutions: FacetBucket[];
	artists: FacetBucket[];
	characters: FacetBucket[];
	series: FacetBucket[];
}

export interface MediaPage {
	items: MediaSummary[];
	total: number;
	offset: number;
	limit: number;
	facets?: LibraryFacets;
}

export interface MediaFilterParams {
	includeTags: string[];
	excludeTags: string[];
	tagStatus: 'approved' | 'pending' | 'all';
	kind: string;
	collectionId: string;
	playlistId: string;
	artist: string;
	character: string;
	series: string;
	copyright: string;
	resolution: string;
	minDuration: string;
	maxDuration: string;
	createdFrom: string;
	createdTo: string;
	favoritesOnly: boolean;
	minRating: number;
	watchState: string;
	quickQuery: string;
	sort: string;
	seed: number;
	offset: number;
	limit: number;
}

export interface MediaSearchHit {
	media: MediaSummary;
	score: number;
	match_type: 'hybrid' | 'semantic' | 'fulltext';
}

export interface SceneSearchHit {
	scene_id: string;
	media_id: string;
	media_title: string;
	media_kind: MediaKind;
	scene_index: number;
	start_sec: number;
	end_sec: number;
	caption: string;
	keyframe_url?: string;
	score: number;
	match_type: 'hybrid' | 'semantic' | 'fulltext';
}

export interface SearchResponse {
	query: string;
	semantic_used: boolean;
	notice?: string;
	media_hits: MediaSearchHit[];
	scene_hits: SceneSearchHit[];
}

export interface SimilarHit {
	media: MediaSummary;
	similarity: number;
}

export interface PendingTagItem {
	media_id: string;
	media_title: string;
	media_kind: MediaKind;
	thumb_url?: string;
	tag_id: number;
	tag_name: string;
	category: TagCategory;
	source: string;
	confidence: number;
}

export interface Playlist {
	id: string;
	name: string;
	description: string;
	item_count: number;
	cover_url?: string;
	item_ids?: string[];
	created_at: string;
	updated_at: string;
}

export interface GroupCard {
	key: string;
	name: string;
	category: string;
	count: number;
	cover_url?: string;
	latest_date?: string | null;
}

export interface DriveQuota {
	limit_bytes: number;
	usage_bytes: number;
	usage_in_drive_bytes: number;
	used_percent: number;
	warning: boolean;
}

export interface SystemStatus {
	mode: 'production' | 'demo';
	database_connected: boolean;
	r2_configured: boolean;
	drive_configured: boolean;
	embedder_enabled: boolean;
	media_count: number;
	tag_count: number;
	pending_tag_count: number;
	collection_count: number;
	cache_loaded_at: string;
	drive_quota?: DriveQuota | null;
}

export interface SpriteCue {
	startSec: number;
	endSec: number;
	x: number;
	y: number;
	w: number;
	h: number;
}
