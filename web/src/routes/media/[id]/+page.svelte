<script lang="ts">
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import { onDestroy } from 'svelte';
	import { api, formatBytes, formatDate, formatDuration } from '$lib/api';
	import MediaCard from '$lib/components/MediaCard.svelte';
	import type { MediaDetail, Playlist, SimilarHit, TagCategory } from '$lib/types';

	let media = $state<MediaDetail | null>(null);
	let similar = $state<SimilarHit[]>([]);
	let playlists = $state<Playlist[]>([]);
	let loading = $state(true);
	let errorMsg = $state('');
	let actionError = $state('');

	// Video player state
	let videoEl = $state<HTMLVideoElement | null>(null);
	let currentTime = $state(0);
	let lastSavedSec = 0;
	let loadedMediaId = '';
	let loadSeq = 0;

	// Image zoom / GIF mode state
	let showOriginal4k = $state(false);
	let gifUsePreviewMp4 = $state(false);

	// Inline editing state
	let editingMeta = $state(false);
	let editTitle = $state('');
	let editDesc = $state('');
	let newTagName = $state('');
	let newTagCategory = $state<TagCategory>('general');
	let editingSceneId = $state<string | null>(null);
	let editSceneCaption = $state('');

	let activeSceneIndex = $derived.by(() => {
		if (!media || media.scenes.length === 0) return -1;
		return media.scenes.findIndex((s) => currentTime >= s.start_sec && currentTime <= s.end_sec + 0.1);
	});

	function notifyStatusDirty() {
		if (typeof window !== 'undefined') {
			window.dispatchEvent(new CustomEvent('vault:status-dirty'));
		}
	}

	async function loadAll(id: string) {
		const seq = ++loadSeq;
		// Persist previous video's watch progress before switching to another media item.
		if (loadedMediaId && loadedMediaId !== id) {
			void persistProgress(true);
		}
		loadedMediaId = id;
		lastSavedSec = 0;
		currentTime = 0;
		loading = true;
		errorMsg = '';
		actionError = '';
		editingMeta = false;
		editingSceneId = null;
		showOriginal4k = false;
		gifUsePreviewMp4 = false;
		try {
			const [det, sim, pls] = await Promise.all([
				api.getMedia(id),
				api.getSimilar(id, 12).catch(() => ({ items: [] })),
				api.listPlaylists().catch(() => ({ playlists: [] }))
			]);
			if (seq !== loadSeq) return;
			media = det;
			editTitle = det.title || det.original_name;
			editDesc = det.description || '';
			similar = sim.items;
			playlists = pls.playlists;
		} catch (e) {
			if (seq !== loadSeq) return;
			errorMsg = e instanceof Error ? e.message : 'Media not found';
			media = null;
		} finally {
			if (seq === loadSeq) loading = false;
		}
	}

	$effect(() => {
		const id = page.params.id;
		if (id && id !== loadedMediaId) {
			void loadAll(id);
		}
	});

	$effect(() => {
		// Handle in-place `?t=...` query jumps on the currently loaded video.
		const rawT = page.url.searchParams.get('t');
		if (!rawT || !videoEl || !media || media.id !== page.params.id) return;
		const jumpParam = Number(rawT);
		if (!Number.isNaN(jumpParam) && jumpParam >= 0 && videoEl.readyState >= 1) {
			videoEl.currentTime = jumpParam;
		}
	});

	function handleLoadedMetadata() {
		if (!videoEl || !media) return;
		const jumpParam = Number(page.url.searchParams.get('t') || 'NaN');
		if (!Number.isNaN(jumpParam) && jumpParam >= 0) {
			videoEl.currentTime = jumpParam;
			return;
		}
		if (media.watch_history && !media.watch_history.completed && media.watch_history.position_sec > 3) {
			videoEl.currentTime = media.watch_history.position_sec;
		}
	}

	async function persistProgress(force = false) {
		if (!videoEl || !media) return;
		const pos = videoEl.currentTime;
		const dur = Number.isFinite(videoEl.duration) ? videoEl.duration : media.duration_sec;
		if (!force && Math.abs(pos - lastSavedSec) < 5) return;
		lastSavedSec = pos;
		const completed = Boolean(dur && dur > 0 && pos >= dur * 0.95);
		try {
			await api.saveProgress(media.id, pos, dur ?? null, completed);
		} catch {
			// ignore background save failure
		}
	}

	function handleTimeUpdate() {
		if (!videoEl) return;
		currentTime = videoEl.currentTime;
		void persistProgress(false);
	}

	function jumpTo(sec: number) {
		if (!videoEl) return;
		videoEl.currentTime = sec;
		void videoEl.play().catch(() => {});
	}

	function handleKeyDown(e: KeyboardEvent) {
		if (!videoEl) return;
		const tag = (e.target as HTMLElement | null)?.tagName;
		if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT') return;
		if (e.code === 'Space') {
			e.preventDefault();
			if (videoEl.paused) void videoEl.play();
			else videoEl.pause();
		} else if (e.code === 'ArrowRight') {
			videoEl.currentTime += 5;
		} else if (e.code === 'ArrowLeft') {
			videoEl.currentTime = Math.max(0, videoEl.currentTime - 5);
		} else if (e.key === 'l' || e.key === 'L') {
			videoEl.currentTime += 10;
		} else if (e.key === 'j' || e.key === 'J') {
			videoEl.currentTime = Math.max(0, videoEl.currentTime - 10);
		} else if (e.key === 'm' || e.key === 'M') {
			videoEl.muted = !videoEl.muted;
		} else if (e.key === 'f' || e.key === 'F') {
			if (document.fullscreenElement) void document.exitFullscreen();
			else void videoEl.requestFullscreen().catch(() => {});
		}
	}

	onDestroy(() => {
		void persistProgress(true);
	});

	async function saveMeta() {
		if (!media) return;
		actionError = '';
		try {
			const updated = await api.updateMedia(media.id, { title: editTitle, description: editDesc });
			media = updated;
			editingMeta = false;
		} catch (e) {
			actionError = e instanceof Error ? e.message : 'Failed to save metadata';
		}
	}

	async function toggleFav() {
		if (!media) return;
		actionError = '';
		const next = !media.favorite;
		try {
			await api.setFavorite(media.id, next);
			media.favorite = next;
		} catch (e) {
			actionError = e instanceof Error ? e.message : 'Failed to update favorite';
		}
	}

	async function setRating(score: number) {
		if (!media) return;
		actionError = '';
		const next = media.rating === score ? 0 : score;
		try {
			await api.setRating(media.id, next);
			media.rating = next;
		} catch (e) {
			actionError = e instanceof Error ? e.message : 'Failed to update rating';
		}
	}

	async function addTag(e: SubmitEvent) {
		e.preventDefault();
		if (!media || !newTagName.trim()) return;
		actionError = '';
		try {
			const created = await api.addMediaTag(media.id, newTagName.trim(), newTagCategory);
			const existing = (media.tags ?? []).filter((t) => t.tag_id !== created.tag_id);
			media.tags = [...existing, created];
			newTagName = '';
			notifyStatusDirty();
		} catch (e) {
			actionError = e instanceof Error ? e.message : 'Failed to add tag';
		}
	}

	async function removeTag(tagId: number) {
		if (!media) return;
		actionError = '';
		try {
			await api.removeMediaTag(media.id, tagId);
			media.tags = (media.tags ?? []).filter((t) => t.tag_id !== tagId);
			notifyStatusDirty();
		} catch (e) {
			actionError = e instanceof Error ? e.message : 'Failed to remove tag';
		}
	}

	async function reviewPending(tagId: number, status: 'approved' | 'rejected') {
		if (!media) return;
		actionError = '';
		try {
			await api.reviewPendingTags([{ media_id: media.id, tag_id: tagId, status }]);
			if (status === 'rejected') {
				media.tags = (media.tags ?? []).filter((t) => t.tag_id !== tagId);
			} else {
				media.tags = (media.tags ?? []).map((t) => (t.tag_id === tagId ? { ...t, status: 'approved' } : t));
			}
			notifyStatusDirty();
		} catch (e) {
			actionError = e instanceof Error ? e.message : 'Failed to review pending tag';
		}
	}

	async function togglePlaylist(plId: string) {
		if (!media) return;
		actionError = '';
		const has = media.playlist_ids.includes(plId);
		try {
			if (has) {
				await api.removePlaylistItem(plId, media.id);
				media.playlist_ids = media.playlist_ids.filter((id) => id !== plId);
			} else {
				await api.addPlaylistItem(plId, media.id);
				media.playlist_ids = [...media.playlist_ids, plId];
			}
		} catch (e) {
			actionError = e instanceof Error ? e.message : 'Failed to update playlist';
		}
	}

	async function saveSceneCaption(sceneId: string) {
		if (!media) return;
		actionError = '';
		try {
			await api.updateSceneCaption(sceneId, editSceneCaption);
			media.scenes = media.scenes.map((s) => (s.id === sceneId ? { ...s, caption: editSceneCaption } : s));
			editingSceneId = null;
		} catch (e) {
			actionError = e instanceof Error ? e.message : 'Failed to update scene caption';
		}
	}

	function inPlaylist(plId: string): boolean {
		return Boolean(media?.playlist_ids.includes(plId));
	}
</script>

<svelte:window onkeydown={handleKeyDown} />

{#if loading}
	<p class="muted">Loading media...</p>
{:else if errorMsg || !media}
	<div class="panel">
		<p style="color:var(--danger)">{errorMsg || 'Not found'}</p>
		<button type="button" class="btn" onclick={() => goto('/')}>Back to Library</button>
	</div>
{:else}
	<div class="detail-grid">
		<div class="stage-col">
			{#if !media.browser_playable}
				<div class="codec-warn">
					Codec <strong>{media.video_codec || 'unknown'}</strong> may require Windows hardware decode (Edge/Chrome HEVC extension).
				</div>
			{/if}

			{#if actionError}
				<div class="panel" style="border-color:var(--danger);color:#fca5a5">{actionError}</div>
			{/if}

			<div class="player-box">
				{#if media.kind === 'video'}
					<video
						bind:this={videoEl}
						class="video-player"
						src={media.stream_url}
						poster={media.thumb_url}
						controls
						preload="metadata"
						onloadedmetadata={handleLoadedMetadata}
						ontimeupdate={handleTimeUpdate}
						onpause={() => persistProgress(true)}
						onended={() => persistProgress(true)}
					>
						<track kind="captions" />
					</video>
				{:else if media.kind === 'image'}
					<div class="img-viewer">
						<button
							type="button"
							class="img-zoom-btn"
							onclick={() => (showOriginal4k = !showOriginal4k)}
							title={showOriginal4k ? 'Click to return to 1600px quick view' : 'Click to load original 4K'}
						>
							<img
								class={['full-img', showOriginal4k && 'zoomed']}
								src={showOriginal4k || !media.preview_url ? media.stream_url : media.preview_url}
								alt={media.title || media.original_name}
							/>
						</button>
						<div class="viewer-bar">
							<span class="muted">
								{showOriginal4k ? 'Original 4K (streamed from Drive)' : 'Quick View (1600px R2 WebP)'}
							</span>
							<button type="button" class="btn btn-primary btn-sm" onclick={() => (showOriginal4k = !showOriginal4k)}>
								{showOriginal4k ? 'Switch to 1600px Quick View' : 'Load Original 4K'}
							</button>
						</div>
					</div>
				{:else if media.kind === 'gif'}
					<div class="img-viewer">
						{#if gifUsePreviewMp4 && media.preview_url}
							<video class="video-player" src={media.preview_url} autoplay loop muted controls playsinline></video>
						{:else}
							<img class="full-img" src={media.stream_url} alt={media.title || media.original_name} />
						{/if}
						{#if media.preview_url}
							<div class="viewer-bar">
								<span class="muted">
									{gifUsePreviewMp4 ? '480p MP4 Preview (R2)' : 'Original 4K GIF (Google Drive)'}
								</span>
								<button type="button" class="btn btn-sm" onclick={() => (gifUsePreviewMp4 = !gifUsePreviewMp4)}>
									{gifUsePreviewMp4 ? 'Load Original 4K GIF' : 'Switch to Smooth 480p MP4'}
								</button>
							</div>
						{/if}
					</div>
				{:else}
					<div class="other-viewer">
						<h3>{media.original_name}</h3>
						{#if media.text_content}
							<pre class="text-preview">{media.text_content}</pre>
						{:else}
							<p class="muted">Non-media file preserved on Google Drive ({formatBytes(media.size_bytes)}).</p>
						{/if}
						<a class="btn btn-primary" href={media.stream_url} download={media.original_name}>Download Original</a>
					</div>
				{/if}
			</div>

			<!-- Title, Rating, Favorite, Description -->
			<div class="panel info-panel">
				<div class="title-row">
					{#if editingMeta}
						<input class="input" bind:value={editTitle} />
					{:else}
						<h1 class="m-title">{media.title || media.original_name}</h1>
					{/if}

					<div class="action-row">
						<button type="button" class={['btn', 'btn-sm', media.favorite && 'btn-primary']} onclick={toggleFav}>
							{media.favorite ? '★ Favorited' : '☆ Favorite'}
						</button>
						<div class="stars" aria-label="Star rating">
							{#each [1, 2, 3, 4, 5] as star}
								<button
									type="button"
									class={['star-btn', media.rating >= star && 'lit']}
									onclick={() => setRating(star)}
									title={`Rate ${star}/5`}
								>
									★
								</button>
							{/each}
						</div>
						{#if editingMeta}
							<button type="button" class="btn btn-primary btn-sm" onclick={saveMeta}>Save</button>
							<button type="button" class="btn btn-sm" onclick={() => (editingMeta = false)}>Cancel</button>
						{:else}
							<button type="button" class="btn btn-sm" onclick={() => (editingMeta = true)}>Edit</button>
						{/if}
					</div>
				</div>

				{#if editingMeta}
					<textarea class="textarea" rows="4" bind:value={editDesc} placeholder="English description..."></textarea>
				{:else if media.description}
					<p class="desc-text">{media.description}</p>
				{:else}
					<p class="muted">No description yet. Click Edit to add one.</p>
				{/if}

				<!-- Tags & Pending approval inline -->
				<div class="tags-section">
					<div class="tags-wrap">
						{#each media.tags ?? [] as t (t.tag_id)}
							<span class={[`tag-chip cat-${t.category}`, t.status === 'pending' && 'pending']}>
								<a href={`/?include_tags=${encodeURIComponent(t.tag_name)}`}>{t.tag_name}</a>
								{#if t.status === 'pending'}
									<span class="muted" style="font-size:10px">({t.source})</span>
									<button type="button" class="mini-act ok" title="Approve" onclick={() => reviewPending(t.tag_id, 'approved')}>✓</button>
									<button type="button" class="mini-act no" title="Reject" onclick={() => reviewPending(t.tag_id, 'rejected')}>✕</button>
								{:else}
									<button type="button" class="mini-act" title="Remove tag" onclick={() => removeTag(t.tag_id)}>×</button>
								{/if}
							</span>
						{/each}
					</div>

					<form class="add-tag-form" onsubmit={addTag}>
						<input class="input" placeholder="Add tag..." bind:value={newTagName} />
						<select class="select" style="width:130px" bind:value={newTagCategory}>
							<option value="general">general</option>
							<option value="character">character</option>
							<option value="artist">artist</option>
							<option value="series">series</option>
							<option value="copyright">copyright</option>
							<option value="tech">tech</option>
						</select>
						<button type="submit" class="btn btn-sm">Add Tag</button>
					</form>
				</div>

				<!-- Playlists quick toggle -->
				<div class="pl-row">
					<span class="muted" style="font-size:12px">Playlists:</span>
					{#if playlists.length > 0}
						{#each playlists as pl (pl.id)}
							<button
								type="button"
								class={['btn', 'btn-sm', inPlaylist(pl.id) && 'btn-primary']}
								onclick={() => togglePlaylist(pl.id)}
							>
								{inPlaylist(pl.id) ? '✓ ' : '+ '}{pl.name}
							</button>
						{/each}
					{:else}
						<span class="muted" style="font-size:12px">No playlists yet.</span>
						<a class="btn btn-sm" href="/playlists">+ Create Playlist</a>
					{/if}
				</div>
			</div>

			<!-- Preserved Original Date & Forensic Metadata -->
			<div class="panel meta-grid">
				<div>
					<span class="mk">Collection</span>
					<a class="mv link" href={`/?collection_id=${encodeURIComponent(media.collection_id)}`}>
						{media.collection_name}
					</a>
				</div>
				<div>
					<span class="mk">Media Creation Time (EXIF / ffprobe)</span>
					<span class="mv">{media.meta_creation_time ? formatDate(media.meta_creation_time) + ' (' + media.meta_creation_time + ')' : 'Not present in file'}</span>
				</div>
				<div>
					<span class="mk">Archive Entry mtime</span>
					<span class="mv">
						{media.archive_mtime ? formatDate(media.archive_mtime) : 'Unknown'}
						{#if !media.archive_mtime_tz_known}
							<span class="badge badge-warn">DOS local / unknown TZ</span>
						{/if}
					</span>
				</div>
				<div>
					<span class="mk">Original Drive Path</span>
					<span class="mv mono">{media.drive_path}</span>
				</div>
				<div>
					<span class="mk">Specs</span>
					<span class="mv">
						{media.width && media.height ? `${media.width}×${media.height}` : '—'}
						{#if media.fps} · {media.fps} fps{/if}
						{#if media.video_codec} · {media.video_codec}{/if}
						{#if media.audio_codec} / {media.audio_codec}{/if}
						· {formatBytes(media.size_bytes)}
						{#if media.remuxed}
							<span class="badge badge-accent" title={media.remux_reason}>Faststart Remuxed</span>
						{/if}
					</span>
				</div>
				<div>
					<span class="mk">Source Archive / SHA-256</span>
					<span class="mv mono">{media.archive_name || 'Direct'} · {media.sha256.slice(0, 16)}…</span>
				</div>
			</div>

			<!-- Similar ("Tương tự") powered by SigLIP -->
			{#if similar.length > 0}
				<section class="similar-sec">
					<h3>Similar ("Tương tự")</h3>
					<div class="sim-grid">
						{#each similar as hit (hit.media.id)}
							<MediaCard
								item={hit.media}
								onTagClick={(t) => void goto(`/?include_tags=${encodeURIComponent(t)}`)}
							/>
						{/each}
					</div>
				</section>
			{/if}
		</div>

		<!-- Scene List Sidebar -->
		{#if media.scenes.length > 0}
			<aside class="panel scenes-col">
				<h3>Scenes ({media.scenes.length})</h3>
				<div class="scene-list">
					{#each media.scenes as sc, idx (sc.id)}
						<div class={['scene-card', idx === activeSceneIndex && 'active']}>
							<button type="button" class="scene-jump" onclick={() => jumpTo(sc.start_sec)}>
								{#if sc.keyframe_url}
									<img class="sc-kf" src={sc.keyframe_url} alt={`Scene ${idx + 1}`} loading="lazy" />
								{/if}
								<div class="sc-head">
									<span class="badge badge-accent">
										{formatDuration(sc.start_sec)} – {formatDuration(sc.end_sec)}
									</span>
									<span class="muted" style="font-size:11px">#{idx + 1}</span>
								</div>
							</button>

							{#if editingSceneId === sc.id}
								<textarea class="textarea" rows="3" bind:value={editSceneCaption}></textarea>
								<div style="display:flex;gap:6px;margin-top:6px">
									<button type="button" class="btn btn-primary btn-sm" onclick={() => saveSceneCaption(sc.id)}>Save</button>
									<button type="button" class="btn btn-sm" onclick={() => (editingSceneId = null)}>Cancel</button>
								</div>
							{:else}
								<p class="sc-cap">{sc.caption || 'No caption'}</p>
								<button
									type="button"
									class="btn btn-sm"
									onclick={() => {
										editingSceneId = sc.id;
										editSceneCaption = sc.caption;
									}}
								>
									Edit caption
								</button>
							{/if}
						</div>
					{/each}
				</div>
			</aside>
		{/if}
	</div>
{/if}

<style>
	.detail-grid {
		display: flex;
		gap: 18px;
		align-items: flex-start;
	}
	.stage-col {
		flex: 1;
		min-width: 0;
		display: flex;
		flex-direction: column;
		gap: 16px;
	}
	.scenes-col {
		width: 340px;
		flex-shrink: 0;
		position: sticky;
		top: 70px;
		max-height: calc(100vh - 86px);
		overflow-y: auto;
	}
	.scenes-col h3 {
		margin: 0 0 12px;
	}
	.codec-warn {
		padding: 10px 14px;
		border-radius: 8px;
		background: rgba(245, 158, 11, 0.16);
		border: 1px solid rgba(245, 158, 11, 0.45);
		color: #fde68a;
	}
	.player-box {
		background: #000;
		border-radius: 12px;
		overflow: hidden;
		border: 1px solid var(--border);
	}
	.video-player {
		width: 100%;
		max-height: 76vh;
		display: block;
		background: #000;
	}
	.img-viewer {
		display: flex;
		flex-direction: column;
		align-items: center;
		background: #07090e;
	}
	.img-zoom-btn {
		background: transparent;
		border: none;
		padding: 0;
		width: 100%;
		display: flex;
		justify-content: center;
		cursor: zoom-in;
	}
	.full-img {
		max-width: 100%;
		max-height: 78vh;
		object-fit: contain;
	}
	.full-img.zoomed {
		max-height: none;
		cursor: zoom-out;
	}
	.viewer-bar {
		width: 100%;
		display: flex;
		justify-content: space-between;
		align-items: center;
		padding: 10px 14px;
		background: var(--bg-elev);
		border-top: 1px solid var(--border);
	}
	.other-viewer {
		padding: 24px;
		background: var(--bg-elev);
	}
	.text-preview {
		background: var(--bg);
		padding: 14px;
		border-radius: 8px;
		border: 1px solid var(--border);
		overflow: auto;
		max-height: 55vh;
		white-space: pre-wrap;
	}

	.info-panel {
		display: flex;
		flex-direction: column;
		gap: 12px;
	}
	.title-row {
		display: flex;
		justify-content: space-between;
		align-items: center;
		gap: 12px;
		flex-wrap: wrap;
	}
	.m-title {
		margin: 0;
		font-size: 20px;
	}
	.action-row {
		display: flex;
		align-items: center;
		gap: 8px;
	}
	.stars {
		display: inline-flex;
		gap: 2px;
	}
	.star-btn {
		background: transparent;
		border: none;
		font-size: 18px;
		color: #475569;
		padding: 2px;
	}
	.star-btn.lit {
		color: #fbbf24;
	}
	.desc-text {
		margin: 0;
		color: #d6deed;
		line-height: 1.6;
	}
	.tags-wrap {
		display: flex;
		flex-wrap: wrap;
		gap: 6px;
		margin-bottom: 10px;
	}
	.mini-act {
		background: transparent;
		border: none;
		color: var(--text-muted);
		padding: 0 2px;
		font-weight: 700;
	}
	.mini-act.ok {
		color: var(--success);
	}
	.mini-act.no {
		color: var(--danger);
	}
	.add-tag-form {
		display: flex;
		gap: 6px;
		max-width: 460px;
	}
	.pl-row {
		display: flex;
		align-items: center;
		flex-wrap: wrap;
		gap: 6px;
		padding-top: 6px;
		border-top: 1px solid var(--border);
	}

	.meta-grid {
		display: grid;
		grid-template-columns: repeat(auto-fill, minmax(290px, 1fr));
		gap: 12px;
	}
	.mk {
		display: block;
		font-size: 11px;
		text-transform: uppercase;
		color: var(--text-muted);
		margin-bottom: 2px;
	}
	.mv {
		font-size: 13px;
		word-break: break-all;
	}
	.mv.link {
		color: var(--accent-hover);
	}
	.mono {
		font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
		font-size: 12px;
	}

	.scene-list {
		display: flex;
		flex-direction: column;
		gap: 10px;
	}
	.scene-card {
		background: var(--bg-card);
		border: 1px solid var(--border);
		border-radius: 8px;
		padding: 9px;
	}
	.scene-card.active {
		border-color: var(--accent);
		box-shadow: 0 0 0 1px var(--accent);
	}
	.scene-jump {
		width: 100%;
		background: transparent;
		border: none;
		padding: 0;
		text-align: left;
		display: flex;
		flex-direction: column;
		gap: 6px;
	}
	.sc-kf {
		width: 100%;
		aspect-ratio: 16 / 9;
		object-fit: cover;
		border-radius: 6px;
	}
	.sc-head {
		display: flex;
		justify-content: space-between;
		align-items: center;
	}
	.sc-cap {
		margin: 6px 0 8px;
		font-size: 12px;
		color: var(--text-muted);
	}

	.similar-sec h3 {
		margin: 6px 0 12px;
	}
	.sim-grid {
		display: grid;
		grid-template-columns: repeat(auto-fill, minmax(230px, 1fr));
		gap: 12px;
	}

	@media (max-width: 1050px) {
		.detail-grid {
			flex-direction: column;
		}
		.scenes-col {
			width: 100%;
			position: static;
			max-height: none;
		}
	}
</style>
