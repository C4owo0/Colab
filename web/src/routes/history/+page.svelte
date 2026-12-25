<script lang="ts">
	import { onMount } from 'svelte';
	import { api, formatDuration } from '$lib/api';
	import MediaCard from '$lib/components/MediaCard.svelte';
	import type { MediaSummary } from '$lib/types';

	let inProgress = $state<MediaSummary[]>([]);
	let allHistory = $state<MediaSummary[]>([]);
	let loading = $state(true);

	onMount(async () => {
		try {
			const [ip, all] = await Promise.all([api.getHistory(true, 40), api.getHistory(false, 120)]);
			inProgress = ip.items;
			allHistory = all.items;
		} finally {
			loading = false;
		}
	});
</script>

<section class="history-page">
	<h2>Continue Watching</h2>
	{#if loading}
		<p class="muted">Loading watch history...</p>
	{:else if inProgress.length === 0}
		<div class="panel"><p class="muted">No videos currently in progress.</p></div>
	{:else}
		<div class="grid">
			{#each inProgress as item (item.id)}
				<div class="resume-wrap">
					<MediaCard {item} />
					{#if item.watch_history}
						<a href={`/media/${item.id}`} class="resume-link">
							Resume at {formatDuration(item.watch_history.position_sec)}
						</a>
					{/if}
				</div>
			{/each}
		</div>
	{/if}

	<h2 style="margin-top:28px">Watch History ({allHistory.length})</h2>
	{#if allHistory.length === 0}
		<div class="panel"><p class="muted">No watch history recorded yet.</p></div>
	{:else}
		<div class="grid">
			{#each allHistory as item (item.id)}
				<MediaCard {item} />
			{/each}
		</div>
	{/if}
</section>

<style>
	h2 {
		margin: 0 0 12px;
	}
	.grid {
		display: grid;
		grid-template-columns: repeat(auto-fill, minmax(265px, 1fr));
		gap: 14px;
	}
	.resume-wrap {
		display: flex;
		flex-direction: column;
		gap: 6px;
	}
	.resume-link {
		text-align: center;
		font-size: 12px;
		font-weight: 600;
		padding: 5px;
		border-radius: 6px;
		background: rgba(124, 92, 255, 0.2);
		color: #d8ccff;
	}
	.resume-link:hover {
		background: var(--accent);
		color: #fff;
	}
</style>
