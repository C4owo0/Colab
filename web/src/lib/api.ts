import type {
	Collection,
	GroupCard,
	MediaDetail,
	MediaFilterParams,
	MediaPage,
	MediaSummary,
	MediaTag,
	PendingTagItem,
	Playlist,
	SearchResponse,
	SimilarHit,
	SpriteCue,
	SystemStatus,
	Tag
} from './types';

async function apiFetch<T>(url: string, init?: RequestInit): Promise<T> {
	const resp = await fetch(url, {
		...init,
		headers: {
			'Content-Type': 'application/json',
			...(init?.headers ?? {})
		}
	});
	if (!resp.ok) {
		let msg = `HTTP ${resp.status}`;
		try {
			const data = await resp.json();
			if (data?.error) msg = data.error;
		} catch {
			// ignore non-json error body
		}
		throw new Error(msg);
	}
	if (resp.status === 204) {
		return undefined as unknown as T;
	}
	return (await resp.json()) as T;
}

export function buildMediaQueryString(params: Partial<MediaFilterParams>): string {
	const sp = new URLSearchParams();
	if (params.includeTags?.length) sp.set('include_tags', params.includeTags.join(','));
	if (params.excludeTags?.length) sp.set('exclude_tags', params.excludeTags.join(','));
	if (params.tagStatus && params.tagStatus !== 'approved') sp.set('tag_status', params.tagStatus);
	if (params.kind) sp.set('kind', params.kind);
	if (params.collectionId) sp.set('collection_id', params.collectionId);
	if (params.playlistId) sp.set('playlist_id', params.playlistId);
	if (params.artist) sp.set('artist', params.artist);
	if (params.character) sp.set('character', params.character);
	if (params.series) sp.set('series', params.series);
	if (params.copyright) sp.set('copyright', params.copyright);
	if (params.resolution) sp.set('resolution', params.resolution);
	if (params.minDuration) sp.set('min_duration', params.minDuration);
	if (params.maxDuration) sp.set('max_duration', params.maxDuration);
	if (params.createdFrom) sp.set('created_from', params.createdFrom);
	if (params.createdTo) sp.set('created_to', params.createdTo);
	if (params.favoritesOnly) sp.set('favorites', 'true');
	if (params.minRating && params.minRating > 0) sp.set('min_rating', String(params.minRating));
	if (params.watchState && params.watchState !== 'all') sp.set('watch_state', params.watchState);
	if (params.quickQuery?.trim()) sp.set('q', params.quickQuery.trim());
	if (params.sort) sp.set('sort', params.sort);
	if (params.seed) sp.set('seed', String(params.seed));
	if (params.offset && params.offset > 0) sp.set('offset', String(params.offset));
	if (params.limit && params.limit > 0) sp.set('limit', String(params.limit));
	return sp.toString();
}

export const api = {
	getSystemStatus: () => apiFetch<SystemStatus>('/api/system/status'),
	refreshCache: () => apiFetch<{ refreshed: boolean }>('/api/cache/refresh', { method: 'POST' }),

	listMedia: (params: Partial<MediaFilterParams>) => {
		const qs = buildMediaQueryString(params);
		return apiFetch<MediaPage>(`/api/media${qs ? `?${qs}` : ''}`);
	},
	getMedia: (id: string) => apiFetch<MediaDetail>(`/api/media/${encodeURIComponent(id)}`),
	updateMedia: (id: string, body: { title?: string; description?: string }) =>
		apiFetch<MediaDetail>(`/api/media/${encodeURIComponent(id)}`, {
			method: 'PATCH',
			body: JSON.stringify(body)
		}),
	getSimilar: (id: string, limit = 12) =>
		apiFetch<{ items: SimilarHit[] }>(`/api/media/${encodeURIComponent(id)}/similar?limit=${limit}`),
	updateSceneCaption: (sceneId: string, caption: string) =>
		apiFetch<{ id: string; caption: string }>(`/api/scenes/${encodeURIComponent(sceneId)}`, {
			method: 'PATCH',
			body: JSON.stringify({ caption })
		}),

	search: (q: string, mode: 'hybrid' | 'fts' = 'hybrid', limit = 30) =>
		apiFetch<SearchResponse>(`/api/search?q=${encodeURIComponent(q)}&mode=${mode}&limit=${limit}`),

	listTags: (category = '', q = '') =>
		apiFetch<{ tags: Tag[] }>(`/api/tags?category=${encodeURIComponent(category)}&q=${encodeURIComponent(q)}`),
	listPendingTags: (source = '', tag = '', limit = 200) =>
		apiFetch<{ items: PendingTagItem[] }>(
			`/api/tags/pending?source=${encodeURIComponent(source)}&tag=${encodeURIComponent(tag)}&limit=${limit}`
		),
	reviewPendingTags: (actions: Array<{ media_id: string; tag_id: number; status: 'approved' | 'rejected' }>) =>
		apiFetch<{ updated: number }>('/api/tags/pending/review', {
			method: 'POST',
			body: JSON.stringify({ actions })
		}),
	addMediaTag: (mediaId: string, name: string, category = 'general') =>
		apiFetch<MediaTag>(`/api/media/${encodeURIComponent(mediaId)}/tags`, {
			method: 'POST',
			body: JSON.stringify({ name, category })
		}),
	removeMediaTag: (mediaId: string, tagId: number) =>
		apiFetch<void>(`/api/media/${encodeURIComponent(mediaId)}/tags/${tagId}`, { method: 'DELETE' }),
	renameTag: (tagId: number, name: string, category?: string) =>
		apiFetch<{ ok: boolean }>(`/api/tags/${tagId}`, {
			method: 'PATCH',
			body: JSON.stringify({ name, category: category ?? '' })
		}),
	setTagAlias: (tagId: number, aliasOf: number | null) =>
		apiFetch<{ ok: boolean }>(`/api/tags/${tagId}/alias`, {
			method: 'POST',
			body: JSON.stringify({ alias_of: aliasOf })
		}),
	mergeTags: (sourceTagId: number, targetTagId: number, keepSourceAsAlias: boolean) =>
		apiFetch<{ ok: boolean }>('/api/tags/merge', {
			method: 'POST',
			body: JSON.stringify({
				source_tag_id: sourceTagId,
				target_tag_id: targetTagId,
				keep_source_as_alias: keepSourceAsAlias
			})
		}),

	setFavorite: (mediaId: string, fav: boolean) =>
		apiFetch<{ media_id: string; favorite: boolean }>(`/api/media/${encodeURIComponent(mediaId)}/favorite`, {
			method: fav ? 'PUT' : 'DELETE'
		}),
	setRating: (mediaId: string, score: number) =>
		score > 0
			? apiFetch<{ media_id: string; rating: number }>(`/api/media/${encodeURIComponent(mediaId)}/rating`, {
					method: 'PUT',
					body: JSON.stringify({ score })
				})
			: apiFetch<{ media_id: string; rating: number }>(`/api/media/${encodeURIComponent(mediaId)}/rating`, {
					method: 'DELETE'
				}),
	saveProgress: (mediaId: string, positionSec: number, durationSec?: number | null, completed = false) =>
		apiFetch<{ ok: boolean }>(`/api/media/${encodeURIComponent(mediaId)}/progress`, {
			method: 'PUT',
			body: JSON.stringify({ position_sec: positionSec, duration_sec: durationSec, completed })
		}),
	getHistory: (inProgress = false, limit = 100) =>
		apiFetch<{ items: MediaSummary[] }>(`/api/history?in_progress=${inProgress}&limit=${limit}`),

	listPlaylists: () => apiFetch<{ playlists: Playlist[] }>('/api/playlists'),
	createPlaylist: (name: string, description = '') =>
		apiFetch<Playlist>('/api/playlists', {
			method: 'POST',
			body: JSON.stringify({ name, description })
		}),
	updatePlaylist: (id: string, name: string, description = '') =>
		apiFetch<{ ok: boolean }>(`/api/playlists/${encodeURIComponent(id)}`, {
			method: 'PATCH',
			body: JSON.stringify({ name, description })
		}),
	deletePlaylist: (id: string) =>
		apiFetch<void>(`/api/playlists/${encodeURIComponent(id)}`, { method: 'DELETE' }),
	addPlaylistItem: (playlistId: string, mediaId: string) =>
		apiFetch<{ ok: boolean }>(`/api/playlists/${encodeURIComponent(playlistId)}/items`, {
			method: 'POST',
			body: JSON.stringify({ media_id: mediaId })
		}),
	removePlaylistItem: (playlistId: string, mediaId: string) =>
		apiFetch<void>(`/api/playlists/${encodeURIComponent(playlistId)}/items/${encodeURIComponent(mediaId)}`, {
			method: 'DELETE'
		}),
	reorderPlaylist: (playlistId: string, mediaIds: string[]) =>
		apiFetch<{ ok: boolean }>(`/api/playlists/${encodeURIComponent(playlistId)}/reorder`, {
			method: 'PUT',
			body: JSON.stringify({ media_ids: mediaIds })
		}),

	listCollections: () => apiFetch<{ collections: Collection[] }>('/api/collections'),
	listGroups: (category: string) =>
		apiFetch<{ groups: GroupCard[] }>(`/api/groups/${encodeURIComponent(category)}`)
};

// ============================================================================
// Pure utility helpers (tested via Vitest)
// ============================================================================

export function parseVttTime(ts: string): number {
	const parts = ts.trim().split(':');
	if (parts.length === 3) {
		return Number(parts[0]) * 3600 + Number(parts[1]) * 60 + Number(parts[2]);
	}
	if (parts.length === 2) {
		return Number(parts[0]) * 60 + Number(parts[1]);
	}
	return Number(ts) || 0;
}

export function parseSpriteVtt(vttText: string): SpriteCue[] {
	const cues: SpriteCue[] = [];
	const lines = vttText.split(/\r?\n/);
	let currentStart = 0;
	let currentEnd = 0;
	let awaitingPayload = false;

	for (const rawLine of lines) {
		const line = rawLine.trim();
		if (!line || line === 'WEBVTT') continue;
		if (line.includes('-->')) {
			const [s, e] = line.split('-->');
			currentStart = parseVttTime(s);
			currentEnd = parseVttTime(e);
			awaitingPayload = true;
			continue;
		}
		if (awaitingPayload) {
			const m = /#xywh=(\d+),(\d+),(\d+),(\d+)/i.exec(line);
			if (m) {
				cues.push({
					startSec: currentStart,
					endSec: currentEnd,
					x: Number(m[1]),
					y: Number(m[2]),
					w: Number(m[3]),
					h: Number(m[4])
				});
			}
			awaitingPayload = false;
		}
	}
	return cues;
}

export function formatDuration(sec?: number | null): string {
	if (sec == null || !Number.isFinite(sec) || sec < 0) return '';
	const total = Math.floor(sec);
	const h = Math.floor(total / 3600);
	const m = Math.floor((total % 3600) / 60);
	const s = total % 60;
	if (h > 0) {
		return `${h}:${String(m).padStart(2, '0')}:${String(s).padStart(2, '0')}`;
	}
	return `${m}:${String(s).padStart(2, '0')}`;
}

export function formatBytes(bytes?: number | null): string {
	if (!bytes || bytes <= 0) return '0 B';
	const units = ['B', 'KB', 'MB', 'GB', 'TB'];
	let v = bytes;
	let i = 0;
	while (v >= 1024 && i < units.length - 1) {
		v /= 1024;
		i++;
	}
	return `${v >= 100 || i === 0 ? v.toFixed(0) : v.toFixed(1)} ${units[i]}`;
}

export function formatDate(iso?: string | null): string {
	if (!iso) return 'Unknown';
	const d = new Date(iso);
	if (Number.isNaN(d.getTime())) return iso;
	return d.toISOString().slice(0, 10);
}

export function resolutionLabel(w?: number | null, h?: number | null): string {
	if (!h && !w) return '';
	if ((w && w >= 3800) || (h && h >= 2100)) return '4K';
	if (h && h >= 1400) return '1440p';
	if (h && h >= 1000) return '1080p';
	if (h && h >= 700) return '720p';
	return h ? `${h}p` : '';
}
