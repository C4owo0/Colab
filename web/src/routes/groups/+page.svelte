<script lang="ts">
	import { onMount } from 'svelte';
	import { api, formatDate } from '$lib/api';
	import type { GroupCard } from '$lib/types';

	const TABS = [
		{ id: 'character', label: 'Characters' },
		{ id: 'artist', label: 'Artists' },
		{ id: 'series', label: 'Series' },
		{ id: 'copyright', label: 'Copyright' },
		{ id: 'collection', label: 'Collections' }
	];

	let activeTab = $state('character');
	let groups = $state<GroupCard[]>([]);
	let loading = $state(false);
	let filterText = $state('');
	let loadSeq = 0;

	let visibleGroups = $derived.by(() => {
		const q = filterText.trim().toLowerCase();
		if (!q) return groups;
		return groups.filter((g) => g.name.toLowerCase().includes(q));
	});

	async function load(cat: string) {
		const seq = ++loadSeq;
		activeTab = cat;
		loading = true;
		try {
			const res = await api.listGroups(cat);
			if (seq !== loadSeq) return;
			groups = res.groups;
		} finally {
			if (seq === loadSeq) loading = false;
		}
	}

	function groupHref(g: GroupCard): string {
		if (g.category === 'collection') {
			return `/?collection_id=${encodeURIComponent(g.key)}`;
		}
		return `/?${encodeURIComponent(g.category)}=${encodeURIComponent(g.key)}`;
	}

	onMount(() => {
		void load(activeTab);
	});
</script>

<section class="groups-page">
	<div class="head-row">
		<h2>Browse by Group</h2>
		<input class="input search-box" type="search" placeholder="Filter groups..." bind:value={filterText} />
	</div>

	<div class="tabs">
		{#each TABS as t}
			<button
				type="button"
				class={['btn', activeTab === t.id && 'btn-primary']}
				onclick={() => load(t.id)}
			>
				{t.label}
			</button>
		{/each}
	</div>

	{#if loading}
		<p class="muted">Loading...</p>
	{:else if visibleGroups.length === 0}
		<div class="panel">
			<p class="muted">No groups found in this category yet.</p>
		</div>
	{:else}
		<div class="group-grid">
			{#each visibleGroups as g (g.key)}
				<a href={groupHref(g)} class="g-card">
					<div class="g-cover">
						{#if g.cover_url}
							<img src={g.cover_url} alt={g.name} loading="lazy" />
						{:else}
							<div class="g-ph">{g.name.slice(0, 2).toUpperCase()}</div>
						{/if}
						<span class="g-count">{g.count} items</span>
					</div>
					<div class="g-body">
						<div class="g-name">{g.name}</div>
						{#if g.latest_date}
							<div class="muted" style="font-size:11px">Latest: {formatDate(g.latest_date)}</div>
						{/if}
					</div>
				</a>
			{/each}
		</div>
	{/if}
</section>

<style>
	.head-row {
		display: flex;
		justify-content: space-between;
		align-items: center;
		gap: 12px;
		margin-bottom: 12px;
	}
	.head-row h2 {
		margin: 0;
	}
	.search-box {
		max-width: 280px;
	}
	.tabs {
		display: flex;
		flex-wrap: wrap;
		gap: 8px;
		margin-bottom: 18px;
	}
	.group-grid {
		display: grid;
		grid-template-columns: repeat(auto-fill, minmax(230px, 1fr));
		gap: 14px;
	}
	.g-card {
		background: var(--bg-card);
		border: 1px solid var(--border);
		border-radius: 10px;
		overflow: hidden;
		transition: border-color 0.14s, transform 0.14s;
	}
	.g-card:hover {
		border-color: var(--accent);
		transform: translateY(-2px);
	}
	.g-cover {
		position: relative;
		aspect-ratio: 16 / 9;
		background: #101522;
	}
	.g-cover img {
		width: 100%;
		height: 100%;
		object-fit: cover;
	}
	.g-ph {
		width: 100%;
		height: 100%;
		display: grid;
		place-items: center;
		font-size: 26px;
		font-weight: 700;
		color: var(--accent-hover);
		background: linear-gradient(135deg, #1b243b, #111624);
	}
	.g-count {
		position: absolute;
		right: 8px;
		bottom: 8px;
		background: rgba(0, 0, 0, 0.78);
		padding: 2px 7px;
		border-radius: 6px;
		font-size: 11px;
		font-weight: 600;
	}
	.g-body {
		padding: 10px 12px;
	}
	.g-name {
		font-weight: 600;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
</style>
