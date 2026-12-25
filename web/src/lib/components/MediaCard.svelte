<script lang="ts">
	import { api, formatDate, formatDuration, parseSpriteVtt, resolutionLabel } from '$lib/api';
	import type { MediaSummary, SpriteCue } from '$lib/types';

	let {
		item,
		onTagClick,
		onFavoriteChange
	}: {
		item: MediaSummary;
		onTagClick?: (tagName: string) => void;
		onFavoriteChange?: (id: string, fav: boolean) => void;
	} = $props();

	let hovering = $state(false);
	let scrubbing = $state(false);
	let scrubRatio = $state(0);
	let activeCue = $state<SpriteCue | null>(null);
	let cues = $state<SpriteCue[] | null>(null);
	let spriteNaturalW = $state(0);
	let spriteNaturalH = $state(0);
	let thumbElW = $state(320);
	let localFav = $state(false);
	let vttLoading = false;

	let lastItemId = '';

	$effect(() => {
		localFav = item.favorite;
		if (item.id !== lastItemId) {
			lastItemId = item.id;
			cues = null;
			spriteNaturalW = 0;
			spriteNaturalH = 0;
			scrubbing = false;
			activeCue = null;
			vttLoading = false;
		}
	});

	let cardHref = $derived(
		scrubbing && activeCue ? `/media/${item.id}?t=${Math.floor(activeCue.startSec)}` : `/media/${item.id}`
	);

	let title = $derived(item.title || item.original_name);
	let res = $derived(resolutionLabel(item.width, item.height));
	let dur = $derived(formatDuration(item.duration_sec));
	let progressPct = $derived.by(() => {
		if (!item.watch_history || !item.duration_sec || item.duration_sec <= 0) return 0;
		if (item.watch_history.completed) return 100;
		return Math.min(100, Math.max(0, (item.watch_history.position_sec / item.duration_sec) * 100));
	});

	let approvedTags = $derived((item.tags ?? []).filter((t) => t.status === 'approved').slice(0, 4));

	async function ensureSpriteLoaded() {
		if (cues !== null || vttLoading || !item.sprite_vtt_url || !item.sprite_url) return;
		vttLoading = true;
		try {
			const resp = await fetch(item.sprite_vtt_url);
			if (resp.ok) {
				const text = await resp.text();
				cues = parseSpriteVtt(text);
			} else {
				cues = [];
			}
			const img = new Image();
			img.onload = () => {
				spriteNaturalW = img.naturalWidth;
				spriteNaturalH = img.naturalHeight;
			};
			img.src = item.sprite_url;
		} catch {
			cues = [];
		} finally {
			vttLoading = false;
		}
	}

	function handleMouseEnter() {
		hovering = true;
		if (item.kind === 'video' && item.sprite_vtt_url && item.sprite_url) {
			void ensureSpriteLoaded();
		}
	}

	function handleMouseLeave() {
		hovering = false;
		scrubbing = false;
		activeCue = null;
	}

	function handleMouseMove(e: MouseEvent) {
		if (item.kind !== 'video' || !cues || cues.length === 0 || !item.sprite_url) return;
		const rect = (e.currentTarget as HTMLElement).getBoundingClientRect();
		const relX = Math.min(1, Math.max(0, (e.clientX - rect.left) / rect.width));
		const relY = (e.clientY - rect.top) / rect.height;
		// Scrub with sprite sheet when hovering across the lower/middle preview strip or moving horizontally.
		if (relY > 0.18) {
			scrubbing = true;
			scrubRatio = relX;
			const idx = Math.min(cues.length - 1, Math.floor(relX * cues.length));
			activeCue = cues[idx];
		} else {
			scrubbing = false;
		}
	}

	async function toggleFav(e: MouseEvent) {
		e.preventDefault();
		e.stopPropagation();
		const next = !localFav;
		localFav = next;
		try {
			await api.setFavorite(item.id, next);
			onFavoriteChange?.(item.id, next);
		} catch {
			localFav = !next;
		}
	}

	function spriteStyle(cue: SpriteCue): string {
		if (!item.sprite_url || !cue.w || !cue.h) return '';
		const w = thumbElW > 0 ? thumbElW : 320;
		const scale = w / cue.w;
		// Infer exact sheet bounds from cues before naturalWidth/Height finishes loading (handles non-5x5 grids).
		let sheetW = spriteNaturalW;
		let sheetH = spriteNaturalH;
		if ((sheetW <= 0 || sheetH <= 0) && cues && cues.length > 0) {
			let maxX = cue.x + cue.w;
			let maxY = cue.y + cue.h;
			for (const c of cues) {
				if (c.x + c.w > maxX) maxX = c.x + c.w;
				if (c.y + c.h > maxY) maxY = c.y + c.h;
			}
			sheetW = maxX;
			sheetH = maxY;
		}
		const bgW = (sheetW > 0 ? sheetW : cue.w * 5) * scale;
		const bgH = (sheetH > 0 ? sheetH : cue.h * 5) * scale;
		const safeUrl = item.sprite_url.replaceAll('"', '%22');
		return `background-image:url("${safeUrl}");background-position:-${cue.x * scale}px -${cue.y * scale}px;background-size:${bgW}px ${bgH}px;`;
	}
</script>

<article class="card">
	<a
		href={cardHref}
		class="thumb-wrap"
		bind:clientWidth={thumbElW}
		onmouseenter={handleMouseEnter}
		onmouseleave={handleMouseLeave}
		onmousemove={handleMouseMove}
	>
		{#if item.thumb_url}
			<img class="thumb-img" src={item.thumb_url} alt={title} loading="lazy" decoding="async" />
		{:else}
			<div class="thumb-placeholder">
				<span class="ph-kind">{item.kind.toUpperCase()}</span>
				<span class="ph-name">{title}</span>
			</div>
		{/if}

		{#if hovering && (item.kind === 'video' || item.kind === 'gif') && item.preview_url && !scrubbing}
			<video
				class="hover-video"
				src={item.preview_url}
				autoplay
				muted
				loop
				playsinline
			></video>
		{/if}

		{#if scrubbing && activeCue && item.sprite_url}
			<div class="sprite-layer" style={spriteStyle(activeCue)}>
				<span class="scrub-ts">{formatDuration(activeCue.startSec)}</span>
			</div>
			<div class="scrub-track">
				<div class="scrub-fill" style={`width:${(scrubRatio * 100).toFixed(1)}%`}></div>
			</div>
		{/if}

		<div class="top-badges">
			{#if res}
				<span class="pill pill-res">{res}</span>
			{/if}
			{#if item.kind !== 'video'}
				<span class="pill pill-kind">{item.kind.toUpperCase()}</span>
			{/if}
			{#if !item.browser_playable}
				<span class="pill pill-warn" title="Codec may require hardware decode">HW</span>
			{/if}
		</div>

		<button
			type="button"
			class={['fav-btn', localFav && 'active']}
			onclick={toggleFav}
			aria-label={localFav ? 'Remove favorite' : 'Add favorite'}
			title={localFav ? 'Unfavorite' : 'Favorite'}
		>
			{localFav ? '★' : '☆'}
		</button>

		<div class="bottom-badges">
			{#if item.rating > 0}
				<span class="pill pill-rating">{item.rating}/5</span>
			{/if}
			{#if dur}
				<span class="pill pill-dur">{dur}</span>
			{/if}
		</div>

		{#if progressPct > 0}
			<div class="watch-bar">
				<div class="watch-fill" style={`width:${progressPct.toFixed(1)}%`}></div>
			</div>
		{/if}
	</a>

	<div class="card-body">
		<a href={`/media/${item.id}`} class="card-title" title={title}>{title}</a>
		<div class="card-meta">
			<span class="col-name" title={item.collection_name}>{item.collection_name}</span>
			<span
				class="orig-date"
				title={item.archive_mtime_tz_known
					? 'Preserved original date'
					: `Archive DOS local time (${item.archive_mtime_raw || 'unknown timezone'})`}
			>
				{formatDate(item.effective_created_at || item.ingested_at)}
				{#if !item.archive_mtime_tz_known && !item.meta_creation_time}
					<span class="tz-flag">~</span>
				{/if}
			</span>
		</div>

		{#if approvedTags.length > 0}
			<div class="card-tags">
				{#each approvedTags as t}
					<button
						type="button"
						class={`mini-tag cat-${t.category}`}
						onclick={() => onTagClick?.(t.tag_name)}
					>
						{t.tag_name}
					</button>
				{/each}
			</div>
		{/if}
	</div>
</article>

<style>
	.card {
		background: var(--bg-card);
		border: 1px solid var(--border);
		border-radius: 10px;
		overflow: hidden;
		display: flex;
		flex-direction: column;
		transition: transform 0.14s ease, border-color 0.14s ease;
	}
	.card:hover {
		border-color: #3f4f73;
		transform: translateY(-2px);
	}

	.thumb-wrap {
		position: relative;
		display: block;
		width: 100%;
		aspect-ratio: 16 / 9;
		background: #0d1018;
		overflow: hidden;
	}
	.thumb-img,
	.hover-video {
		width: 100%;
		height: 100%;
		object-fit: cover;
		display: block;
	}
	.hover-video {
		position: absolute;
		inset: 0;
		z-index: 2;
	}
	.thumb-placeholder {
		width: 100%;
		height: 100%;
		background: linear-gradient(135deg, #192136 0%, #101420 100%);
		display: flex;
		flex-direction: column;
		align-items: center;
		justify-content: center;
		padding: 12px;
		text-align: center;
		gap: 6px;
	}
	.ph-kind {
		font-size: 11px;
		font-weight: 700;
		letter-spacing: 0.08em;
		color: var(--accent-hover);
	}
	.ph-name {
		font-size: 12px;
		color: var(--text-muted);
		overflow: hidden;
		display: -webkit-box;
		-webkit-line-clamp: 2;
		line-clamp: 2;
		-webkit-box-orient: vertical;
	}

	.sprite-layer {
		position: absolute;
		inset: 0;
		z-index: 3;
		background-repeat: no-repeat;
	}
	.scrub-ts {
		position: absolute;
		bottom: 10px;
		left: 50%;
		transform: translateX(-50%);
		background: rgba(0, 0, 0, 0.8);
		padding: 2px 7px;
		border-radius: 5px;
		font-size: 11px;
		font-weight: 600;
	}
	.scrub-track {
		position: absolute;
		left: 0;
		right: 0;
		bottom: 0;
		height: 4px;
		background: rgba(255, 255, 255, 0.2);
		z-index: 4;
	}
	.scrub-fill {
		height: 100%;
		background: var(--accent);
	}

	.top-badges {
		position: absolute;
		top: 7px;
		left: 7px;
		z-index: 5;
		display: flex;
		gap: 4px;
	}
	.bottom-badges {
		position: absolute;
		bottom: 7px;
		right: 7px;
		z-index: 5;
		display: flex;
		gap: 4px;
	}
	.pill {
		background: rgba(8, 10, 16, 0.78);
		backdrop-filter: blur(4px);
		color: #fff;
		padding: 2px 6px;
		border-radius: 5px;
		font-size: 11px;
		font-weight: 600;
	}
	.pill-res {
		background: rgba(124, 92, 255, 0.85);
	}
	.pill-warn {
		background: rgba(245, 158, 11, 0.85);
		color: #0b0d12;
	}
	.pill-rating {
		background: rgba(251, 191, 36, 0.25);
		color: #fde68a;
	}

	.fav-btn {
		position: absolute;
		top: 6px;
		right: 6px;
		z-index: 6;
		width: 28px;
		height: 28px;
		border-radius: 50%;
		border: none;
		background: rgba(8, 10, 16, 0.68);
		color: #cbd5e1;
		font-size: 15px;
		display: grid;
		place-items: center;
		opacity: 0.75;
		transition: opacity 0.12s, color 0.12s;
	}
	.card:hover .fav-btn,
	.fav-btn.active {
		opacity: 1;
	}
	.fav-btn.active {
		color: #fbbf24;
	}

	.watch-bar {
		position: absolute;
		left: 0;
		right: 0;
		bottom: 0;
		height: 3px;
		background: rgba(255, 255, 255, 0.18);
		z-index: 5;
	}
	.watch-fill {
		height: 100%;
		background: var(--accent);
	}

	.card-body {
		padding: 10px 11px 11px;
		height: 98px;
		display: flex;
		flex-direction: column;
		gap: 6px;
		overflow: hidden;
	}
	.card-title {
		font-weight: 600;
		font-size: 13px;
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}
	.card-meta {
		display: flex;
		justify-content: space-between;
		align-items: center;
		font-size: 11px;
		color: var(--text-muted);
		gap: 8px;
	}
	.col-name {
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}
	.orig-date {
		flex-shrink: 0;
	}
	.tz-flag {
		color: var(--warning);
		font-weight: 700;
	}
	.card-tags {
		display: flex;
		flex-wrap: nowrap;
		overflow: hidden;
		gap: 4px;
	}
	.mini-tag {
		font-size: 11px;
		padding: 1px 6px;
		border-radius: 999px;
		border: 1px solid var(--border);
		background: rgba(255, 255, 255, 0.03);
		color: var(--text-muted);
		white-space: nowrap;
		flex-shrink: 0;
	}
	.mini-tag:hover {
		background: var(--bg-hover);
		color: var(--text);
	}
	.mini-tag.cat-artist {
		color: var(--tag-artist);
	}
	.mini-tag.cat-character {
		color: var(--tag-character);
	}
	.mini-tag.cat-series {
		color: var(--tag-series);
	}
</style>
