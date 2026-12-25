<script lang="ts">
	import { goto, replaceState } from '$app/navigation';
	import { page } from '$app/state';
	import { onMount } from 'svelte';
	import { api, formatDuration } from '$lib/api';
	import FilterSidebar from '$lib/components/FilterSidebar.svelte';
	import MediaCard from '$lib/components/MediaCard.svelte';
	import VirtualGrid from '$lib/components/VirtualGrid.svelte';
	import type {
		Collection,
		LibraryFacets,
		MediaFilterParams,
		MediaSummary,
		SearchResponse
	} from '$lib/types';

	function defaultFilters(): MediaFilterParams {
		return {
			includeTags: [],
			excludeTags: [],
			tagStatus: 'approved',
			kind: '',
			collectionId: '',
			playlistId: '',
			artist: '',
			character: '',
			series: '',
			copyright: '',
			resolution: '',
			minDuration: '',
			maxDuration: '',
			createdFrom: '',
			createdTo: '',
			favoritesOnly: false,
			minRating: 0,
			watchState: 'all',
			quickQuery: '',
			sort: 'created_desc',
			seed: Math.floor(Date.now() / 1000),
			offset: 0,
			limit: 120
		};
	}

	let filters = $state<MediaFilterParams>(defaultFilters());
	let items = $state<MediaSummary[]>([]);
	let total = $state(0);
	let facets = $state<LibraryFacets | undefined>(undefined);
	let collections = $state<Collection[]>([]);
	let loading = $state(false);
	let errorMsg = $state('');

	// Semantic / Scene search mode (activated by `?search=...`)
	let activeSearchQuery = $state('');
	let searchResp = $state<SearchResponse | null>(null);
	let searching = $state(false);
	let loadSeq = 0;
	let searchSeq = 0;
	let lastSyncedSearch: string | null = null;

	async function loadLibrary(append = false) {
		const seq = ++loadSeq;
		loading = true;
		errorMsg = '';
		try {
			const res = await api.listMedia(filters);
			if (seq !== loadSeq) return;
			total = res.total;
			facets = res.facets;
			if (append) {
				items = [...items, ...res.items];
			} else {
				items = res.items;
			}
		} catch (e) {
			if (seq !== loadSeq) return;
			errorMsg = e instanceof Error ? e.message : 'Failed to load library';
		} finally {
			if (seq === loadSeq) loading = false;
		}
	}

	async function runSemanticSearch(q: string) {
		const seq = ++searchSeq;
		searching = true;
		errorMsg = '';
		try {
			const res = await api.search(q, 'hybrid', 40);
			if (seq !== searchSeq) return;
			searchResp = res;
		} catch (e) {
			if (seq !== searchSeq) return;
			errorMsg = e instanceof Error ? e.message : 'Search failed';
		} finally {
			if (seq === searchSeq) searching = false;
		}
	}

	function syncFromUrl() {
		const sp = page.url.searchParams;
		const sq = (sp.get('search') || '').trim();
		activeSearchQuery = sq;

		if (sq) {
			void runSemanticSearch(sq);
			return;
		}
		searchResp = null;

		const next = defaultFilters();
		const inc = sp.get('include_tags');
		if (inc) next.includeTags = inc.split(',').filter(Boolean);
		const exc = sp.get('exclude_tags');
		if (exc) next.excludeTags = exc.split(',').filter(Boolean);
		next.collectionId = sp.get('collection_id') || '';
		next.playlistId = sp.get('playlist_id') || '';
		next.artist = sp.get('artist') || '';
		next.character = sp.get('character') || '';
		next.series = sp.get('series') || '';
		next.copyright = sp.get('copyright') || '';
		next.kind = sp.get('kind') || '';
		filters = next;
		void loadLibrary(false);
	}

	onMount(async () => {
		try {
			const c = await api.listCollections();
			collections = c.collections;
		} catch {
			// ignore
		}
	});

	$effect(() => {
		// Re-run whenever URL searchParams change (e.g. from Groups / Top search bar).
		const currentSearch = page.url.search;
		if (currentSearch === lastSyncedSearch) return;
		lastSyncedSearch = currentSearch;
		syncFromUrl();
	});

	function syncUrlParam(mutate: (sp: URLSearchParams) => void) {
		const nextUrl = new URL(page.url);
		const before = nextUrl.search;
		mutate(nextUrl.searchParams);
		if (nextUrl.search === before) return;
		lastSyncedSearch = nextUrl.search;
		replaceState(nextUrl, {});
	}

	function handleQuickTagClick(tagName: string) {
		if (!filters.includeTags.includes(tagName)) {
			filters.includeTags = [...filters.includeTags, tagName];
			filters.offset = 0;
			void loadLibrary(false);
		}
	}

	function removeIncludeTag(t: string) {
		filters.includeTags = filters.includeTags.filter((x) => x !== t);
		filters.offset = 0;
		syncUrlParam((sp) => {
			if (!sp.has('include_tags')) return;
			const remaining = (sp.get('include_tags') || '').split(',').filter((x) => x && x !== t);
			if (remaining.length > 0) sp.set('include_tags', remaining.join(','));
			else sp.delete('include_tags');
		});
		void loadLibrary(false);
	}

	function removeExcludeTag(t: string) {
		filters.excludeTags = filters.excludeTags.filter((x) => x !== t);
		filters.offset = 0;
		syncUrlParam((sp) => {
			if (!sp.has('exclude_tags')) return;
			const remaining = (sp.get('exclude_tags') || '').split(',').filter((x) => x && x !== t);
			if (remaining.length > 0) sp.set('exclude_tags', remaining.join(','));
			else sp.delete('exclude_tags');
		});
		void loadLibrary(false);
	}

	function clearGroupFilter(field: 'artist' | 'character' | 'series' | 'copyright') {
		filters[field] = '';
		filters.offset = 0;
		syncUrlParam((sp) => sp.delete(field));
		void loadLibrary(false);
	}

	function resetAll() {
		if (page.url.search) {
			lastSyncedSearch = null;
			void goto('/');
		} else {
			filters = defaultFilters();
			void loadLibrary(false);
		}
	}

	function loadMore() {
		filters.offset = items.length;
		void loadLibrary(true);
	}
</script>

{#if activeSearchQuery}
	<section class="search-view">
		<div class="search-header">
			<div>
				<h2>Search results for "{activeSearchQuery}"</h2>
				{#if searchResp}
					<p class="muted" style="margin:4px 0 0">
						{searchResp.semantic_used ? 'Hybrid Semantic (bge-m3 EN/VI) + Full-Text' : 'Full-Text Search'}
						{#if searchResp.notice}
							· <span style="color:var(--warning)">{searchResp.notice}</span>
						{/if}
					</p>
				{/if}
			</div>
			<button type="button" class="btn" onclick={() => goto('/')}>Back to Library</button>
		</div>

		{#if searching}
			<p class="muted">Searching descriptions & scenes...</p>
		{:else if errorMsg}
			<p style="color:var(--danger)">{errorMsg}</p>
		{:else if searchResp}
			{#if searchResp.scene_hits.length > 0}
				<h3 class="sub-h">Matching Scenes ({searchResp.scene_hits.length}) — click to jump to timestamp</h3>
				<div class="scene-hits">
					{#each searchResp.scene_hits as hit (hit.scene_id)}
						<a href={`/media/${hit.media_id}?t=${Math.floor(hit.start_sec)}`} class="scene-hit-card">
							<div class="sh-thumb">
								{#if hit.keyframe_url}
									<img src={hit.keyframe_url} alt={hit.caption} loading="lazy" />
								{:else}
									<div class="sh-ph">Scene #{hit.scene_index + 1}</div>
								{/if}
								<span class="sh-time">{formatDuration(hit.start_sec)} – {formatDuration(hit.end_sec)}</span>
							</div>
							<div class="sh-body">
								<div class="sh-title">{hit.media_title}</div>
								<p class="sh-cap">{hit.caption}</p>
								<span class="badge badge-accent">{hit.match_type}</span>
							</div>
						</a>
					{/each}
				</div>
			{/if}

			<h3 class="sub-h" style="margin-top:24px">Matching Media ({searchResp.media_hits.length})</h3>
			{#if searchResp.media_hits.length > 0}
				<div class="std-grid">
					{#each searchResp.media_hits as hit (hit.media.id)}
						<MediaCard
							item={hit.media}
							onTagClick={(t) => void goto(`/?include_tags=${encodeURIComponent(t)}`)}
						/>
					{/each}
				</div>
			{:else}
				<p class="muted">No matching media found.</p>
			{/if}
		{/if}
	</section>
{:else}
	<div class="browse-layout">
		<FilterSidebar
			bind:filters
			{facets}
			{collections}
			onApply={() => loadLibrary(false)}
			onReset={resetAll}
		/>

		<div class="browse-main">
			<div class="toolbar">
				<div class="tb-info">
					<strong>{total.toLocaleString()}</strong>
					<span class="muted">items</span>
					{#if filters.artist}
						<button type="button" class="tag-chip cat-artist" onclick={() => clearGroupFilter('artist')}>
							artist: {filters.artist} ×
						</button>
					{/if}
					{#if filters.character}
						<button type="button" class="tag-chip cat-character" onclick={() => clearGroupFilter('character')}>
							character: {filters.character} ×
						</button>
					{/if}
					{#if filters.series}
						<button type="button" class="tag-chip cat-series" onclick={() => clearGroupFilter('series')}>
							series: {filters.series} ×
						</button>
					{/if}
					{#if filters.copyright}
						<button type="button" class="tag-chip cat-copyright" onclick={() => clearGroupFilter('copyright')}>
							copyright: {filters.copyright} ×
						</button>
					{/if}
					{#each filters.includeTags as t}
						<button type="button" class="tag-chip active-inc" onclick={() => removeIncludeTag(t)}>
							+ {t} ×
						</button>
					{/each}
					{#each filters.excludeTags as t}
						<button type="button" class="tag-chip active-exc" onclick={() => removeExcludeTag(t)}>
							− {t} ×
						</button>
					{/each}
				</div>

				<div class="quick-filter">
					<input
						type="search"
						class="input"
						placeholder="Instant RAM filter (title / path / tag)..."
						bind:value={filters.quickQuery}
						oninput={() => {
							filters.offset = 0;
							void loadLibrary(false);
						}}
					/>
				</div>
			</div>

			{#if errorMsg}
				<div class="panel" style="border-color:var(--danger);color:#fca5a5">{errorMsg}</div>
			{:else if loading && items.length === 0}
				<p class="muted">Loading library...</p>
			{:else if items.length === 0}
				<div class="panel empty-box">
					<p>No media matches the current filters.</p>
					<button type="button" class="btn" onclick={resetAll}>Reset filters</button>
				</div>
			{:else}
				<VirtualGrid {items} onTagClick={handleQuickTagClick} />

				{#if items.length < total}
					<div class="load-more">
						<button type="button" class="btn btn-primary" disabled={loading} onclick={loadMore}>
							{loading ? 'Loading...' : `Load more (${items.length} / ${total})`}
						</button>
					</div>
				{/if}
			{/if}
		</div>
	</div>
{/if}

<style>
	.browse-layout {
		display: flex;
		gap: 18px;
		align-items: flex-start;
	}
	.browse-main {
		flex: 1;
		min-width: 0;
		display: flex;
		flex-direction: column;
		gap: 14px;
	}
	.toolbar {
		display: flex;
		justify-content: space-between;
		align-items: center;
		flex-wrap: wrap;
		gap: 10px;
	}
	.tb-info {
		display: flex;
		align-items: center;
		flex-wrap: wrap;
		gap: 6px;
	}
	.quick-filter {
		width: 280px;
	}
	.active-inc {
		background: rgba(124, 92, 255, 0.22);
		border-color: var(--accent);
		color: #ddd6fe;
	}
	.active-exc {
		background: rgba(239, 68, 68, 0.2);
		border-color: var(--danger);
		color: #fecaca;
	}
	.empty-box {
		text-align: center;
		padding: 40px 20px;
	}
	.load-more {
		display: flex;
		justify-content: center;
		margin-top: 16px;
	}

	.search-header {
		display: flex;
		justify-content: space-between;
		align-items: center;
		margin-bottom: 18px;
	}
	.search-header h2 {
		margin: 0;
	}
	.sub-h {
		margin: 0 0 12px;
		font-size: 15px;
		color: var(--text-muted);
	}
	.scene-hits {
		display: grid;
		grid-template-columns: repeat(auto-fill, minmax(340px, 1fr));
		gap: 12px;
	}
	.scene-hit-card {
		display: flex;
		gap: 12px;
		background: var(--bg-card);
		border: 1px solid var(--border);
		border-radius: 10px;
		overflow: hidden;
		padding: 10px;
	}
	.scene-hit-card:hover {
		border-color: var(--accent);
	}
	.sh-thumb {
		position: relative;
		width: 140px;
		height: 84px;
		border-radius: 6px;
		overflow: hidden;
		background: #0e121c;
		flex-shrink: 0;
	}
	.sh-thumb img {
		width: 100%;
		height: 100%;
		object-fit: cover;
	}
	.sh-ph {
		width: 100%;
		height: 100%;
		display: grid;
		place-items: center;
		font-size: 12px;
		color: var(--text-muted);
	}
	.sh-time {
		position: absolute;
		bottom: 4px;
		right: 4px;
		background: rgba(0, 0, 0, 0.8);
		padding: 1px 5px;
		border-radius: 4px;
		font-size: 11px;
		font-weight: 600;
	}
	.sh-body {
		min-width: 0;
		flex: 1;
	}
	.sh-title {
		font-weight: 600;
		font-size: 13px;
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}
	.sh-cap {
		margin: 4px 0 6px;
		font-size: 12px;
		color: var(--text-muted);
		display: -webkit-box;
		-webkit-line-clamp: 2;
		line-clamp: 2;
		-webkit-box-orient: vertical;
		overflow: hidden;
	}
	.std-grid {
		display: grid;
		grid-template-columns: repeat(auto-fill, minmax(265px, 1fr));
		gap: 14px;
	}

	@media (max-width: 900px) {
		.browse-layout {
			flex-direction: column;
		}
	}
</style>
