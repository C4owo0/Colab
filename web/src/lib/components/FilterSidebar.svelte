<script lang="ts">
	import type { Collection, LibraryFacets, MediaFilterParams } from '$lib/types';

	let {
		filters = $bindable(),
		facets,
		collections,
		onApply,
		onReset
	}: {
		filters: MediaFilterParams;
		facets?: LibraryFacets;
		collections: Collection[];
		onApply: () => void;
		onReset: () => void;
	} = $props();

	let tagSearch = $state('');

	let filteredFacetTags = $derived.by(() => {
		const list = facets?.tags ?? [];
		const q = tagSearch.trim().toLowerCase();
		if (!q) return list.slice(0, 60);
		return list.filter((b) => b.label.toLowerCase().includes(q)).slice(0, 60);
	});

	function toggleInclude(tagName: string) {
		const idx = filters.includeTags.indexOf(tagName);
		if (idx >= 0) {
			filters.includeTags = filters.includeTags.filter((t) => t !== tagName);
		} else {
			filters.excludeTags = filters.excludeTags.filter((t) => t !== tagName);
			filters.includeTags = [...filters.includeTags, tagName];
		}
		filters.offset = 0;
		onApply();
	}

	function toggleExclude(tagName: string, e?: MouseEvent) {
		e?.preventDefault();
		const idx = filters.excludeTags.indexOf(tagName);
		if (idx >= 0) {
			filters.excludeTags = filters.excludeTags.filter((t) => t !== tagName);
		} else {
			filters.includeTags = filters.includeTags.filter((t) => t !== tagName);
			filters.excludeTags = [...filters.excludeTags, tagName];
		}
		filters.offset = 0;
		onApply();
	}

	function isIncluded(key: string): boolean {
		return filters.includeTags.includes(key);
	}

	function isExcluded(key: string): boolean {
		return filters.excludeTags.includes(key);
	}

	function triggerApply() {
		filters.offset = 0;
		onApply();
	}
</script>

<aside class="sidebar">
	<div class="sb-header">
		<h3>Filters</h3>
		<button type="button" class="btn btn-sm" onclick={onReset}>Reset</button>
	</div>

	<div class="sb-section">
		<label class="sb-label" for="f-sort">Sort by</label>
		<select id="f-sort" class="select" bind:value={filters.sort} onchange={triggerApply}>
			<option value="created_desc">Original Date (Newest)</option>
			<option value="created_asc">Original Date (Oldest)</option>
			<option value="ingested_desc">Recently Ingested</option>
			<option value="duration_desc">Duration (Longest)</option>
			<option value="duration_asc">Duration (Shortest)</option>
			<option value="rating_desc">Highest Rated</option>
			<option value="size_desc">Largest File Size</option>
			<option value="last_watched_desc">Recently Watched</option>
			<option value="random">Random Shuffle</option>
		</select>
	</div>

	<div class="sb-section">
		<span class="sb-label">Media Type</span>
		<div class="pill-row">
			{#each ['', 'video', 'image', 'gif', 'other'] as k}
				<button
					type="button"
					class={['pill-btn', filters.kind === k && 'active']}
					onclick={() => {
						filters.kind = k;
						triggerApply();
					}}
				>
					{k ? k.toUpperCase() : 'ALL'}
				</button>
			{/each}
		</div>
	</div>

	<div class="sb-section">
		<span class="sb-label">Resolution</span>
		<div class="pill-row">
			{#each ['', '4k', '1440p', '1080p', '720p', 'sd'] as r}
				<button
					type="button"
					class={['pill-btn', filters.resolution === r && 'active']}
					onclick={() => {
						filters.resolution = r;
						triggerApply();
					}}
				>
					{r ? r.toUpperCase() : 'ANY'}
				</button>
			{/each}
		</div>
	</div>

	<div class="sb-section">
		<label class="sb-label" for="f-col">Collection</label>
		<select id="f-col" class="select" bind:value={filters.collectionId} onchange={triggerApply}>
			<option value="">All Collections ({collections.length})</option>
			{#each collections as c}
				<option value={c.id}>{c.name} ({c.media_count ?? 0})</option>
			{/each}
		</select>
	</div>

	<div class="sb-section">
		<span class="sb-label">Duration (seconds)</span>
		<div class="two-col">
			<input
				type="number"
				class="input"
				placeholder="Min"
				min="0"
				bind:value={filters.minDuration}
				onchange={triggerApply}
			/>
			<input
				type="number"
				class="input"
				placeholder="Max"
				min="0"
				bind:value={filters.maxDuration}
				onchange={triggerApply}
			/>
		</div>
	</div>

	<div class="sb-section">
		<span class="sb-label">Original Created Date</span>
		<div class="two-col">
			<input type="date" class="input" bind:value={filters.createdFrom} onchange={triggerApply} />
			<input type="date" class="input" bind:value={filters.createdTo} onchange={triggerApply} />
		</div>
	</div>

	<div class="sb-section">
		<span class="sb-label">Personal</span>
		<label class="check-row">
			<input type="checkbox" bind:checked={filters.favoritesOnly} onchange={triggerApply} />
			<span>Favorites only</span>
		</label>
		<div class="two-col" style="margin-top:8px">
			<select class="select" bind:value={filters.minRating} onchange={triggerApply}>
				<option value={0}>Any rating</option>
				<option value={5}>5 stars</option>
				<option value={4}>4+ stars</option>
				<option value={3}>3+ stars</option>
				<option value={2}>2+ stars</option>
				<option value={1}>1+ stars</option>
			</select>
			<select class="select" bind:value={filters.watchState} onchange={triggerApply}>
				<option value="all">Watch: All</option>
				<option value="unwatched">Unwatched</option>
				<option value="in_progress">In Progress</option>
				<option value="completed">Completed</option>
			</select>
		</div>
	</div>

	<div class="sb-section">
		<div class="sb-label-row">
			<span class="sb-label">Tags (+ include / - exclude)</span>
			<select class="mini-select" bind:value={filters.tagStatus} onchange={triggerApply}>
				<option value="approved">Approved</option>
				<option value="all">All</option>
				<option value="pending">Pending</option>
			</select>
		</div>
		<input
			type="search"
			class="input"
			placeholder="Filter facet tags..."
			bind:value={tagSearch}
		/>
		<div class="facet-list">
			{#each filteredFacetTags as bucket (bucket.key)}
				<div class={['facet-row', isIncluded(bucket.key) && 'inc', isExcluded(bucket.key) && 'exc']}>
					<button
						type="button"
						class={`facet-name cat-${bucket.category || 'general'}`}
						onclick={() => toggleInclude(bucket.key)}
						oncontextmenu={(e) => toggleExclude(bucket.key, e)}
						title="Click to include; right-click or click '-' to exclude"
					>
						<span class="fname">{bucket.label}</span>
						<span class="fcount">{bucket.count}</span>
					</button>
					<button
						type="button"
						class={['exc-btn', isExcluded(bucket.key) && 'active']}
						onclick={(e) => toggleExclude(bucket.key, e)}
						title="Exclude tag"
					>
						−
					</button>
				</div>
			{:else}
				<p class="muted" style="font-size:12px;margin:6px 0">No matching tags</p>
			{/each}
		</div>
	</div>
</aside>

<style>
	.sidebar {
		width: 280px;
		flex-shrink: 0;
		background: var(--bg-elev);
		border: 1px solid var(--border);
		border-radius: 12px;
		padding: 14px;
		display: flex;
		flex-direction: column;
		gap: 14px;
		height: fit-content;
		position: sticky;
		top: 70px;
		max-height: calc(100vh - 86px);
		overflow-y: auto;
	}
	.sb-header {
		display: flex;
		justify-content: space-between;
		align-items: center;
	}
	.sb-header h3 {
		margin: 0;
		font-size: 15px;
	}
	.sb-section {
		display: flex;
		flex-direction: column;
		gap: 6px;
	}
	.sb-label {
		font-size: 11px;
		text-transform: uppercase;
		letter-spacing: 0.06em;
		color: var(--text-muted);
		font-weight: 600;
	}
	.sb-label-row {
		display: flex;
		justify-content: space-between;
		align-items: center;
	}
	.mini-select {
		background: var(--bg);
		border: 1px solid var(--border);
		border-radius: 6px;
		font-size: 11px;
		padding: 2px 5px;
	}
	.pill-row {
		display: flex;
		flex-wrap: wrap;
		gap: 5px;
	}
	.pill-btn {
		padding: 4px 8px;
		font-size: 11px;
		font-weight: 600;
		border-radius: 6px;
		border: 1px solid var(--border);
		background: var(--bg);
		color: var(--text-muted);
	}
	.pill-btn.active {
		background: var(--accent);
		border-color: var(--accent);
		color: #fff;
	}
	.two-col {
		display: grid;
		grid-template-columns: 1fr 1fr;
		gap: 6px;
	}
	.check-row {
		display: flex;
		align-items: center;
		gap: 8px;
		cursor: pointer;
	}
	.facet-list {
		display: flex;
		flex-direction: column;
		gap: 3px;
		max-height: 310px;
		overflow-y: auto;
		margin-top: 4px;
	}
	.facet-row {
		display: flex;
		align-items: center;
		gap: 4px;
		border-radius: 6px;
	}
	.facet-row.inc {
		background: rgba(124, 92, 255, 0.22);
	}
	.facet-row.exc {
		background: rgba(239, 68, 68, 0.2);
	}
	.facet-name {
		flex: 1;
		min-width: 0;
		display: flex;
		justify-content: space-between;
		align-items: center;
		gap: 6px;
		background: transparent;
		border: none;
		padding: 4px 7px;
		border-radius: 6px;
		text-align: left;
		font-size: 12px;
	}
	.facet-name:hover {
		background: var(--bg-hover);
	}
	.facet-name.cat-artist {
		color: var(--tag-artist);
	}
	.facet-name.cat-character {
		color: var(--tag-character);
	}
	.facet-name.cat-series {
		color: var(--tag-series);
	}
	.facet-name.cat-copyright {
		color: var(--tag-copyright);
	}
	.facet-name.cat-tech {
		color: var(--tag-tech);
	}
	.fname {
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.fcount {
		font-size: 11px;
		color: var(--text-muted);
		flex-shrink: 0;
	}
	.exc-btn {
		width: 22px;
		height: 22px;
		border-radius: 5px;
		border: 1px solid transparent;
		background: transparent;
		color: var(--text-muted);
		font-weight: 700;
		display: grid;
		place-items: center;
	}
	.exc-btn:hover,
	.exc-btn.active {
		background: rgba(239, 68, 68, 0.28);
		color: #fca5a5;
		border-color: rgba(239, 68, 68, 0.5);
	}
</style>
