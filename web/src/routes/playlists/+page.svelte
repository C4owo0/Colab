<script lang="ts">
	import { onMount } from 'svelte';
	import { api } from '$lib/api';
	import MediaCard from '$lib/components/MediaCard.svelte';
	import type { MediaSummary, Playlist } from '$lib/types';

	let playlists = $state<Playlist[]>([]);
	let selectedId = $state<string>('');
	let items = $state<MediaSummary[]>([]);
	let newName = $state('');
	let newDesc = $state('');
	let loading = $state(false);
	let errorMsg = $state('');
	let editingPl = $state(false);
	let editPlName = $state('');
	let editPlDesc = $state('');

	let selectedPlaylist = $derived(playlists.find((p) => p.id === selectedId) ?? null);

	async function loadPlaylists() {
		const res = await api.listPlaylists();
		playlists = res.playlists;
		if (!selectedId && playlists.length > 0) {
			await selectPlaylist(playlists[0].id);
		} else if (selectedId) {
			await selectPlaylist(selectedId);
		}
	}

	async function selectPlaylist(id: string) {
		selectedId = id;
		editingPl = false;
		if (!id) {
			items = [];
			return;
		}
		loading = true;
		errorMsg = '';
		try {
			const page = await api.listMedia({ playlistId: id, sort: 'playlist', limit: 200 });
			items = page.items;
		} catch (e) {
			errorMsg = e instanceof Error ? e.message : 'Failed to load playlist items';
		} finally {
			loading = false;
		}
	}

	async function createPlaylist(e: SubmitEvent) {
		e.preventDefault();
		if (!newName.trim()) return;
		errorMsg = '';
		try {
			const pl = await api.createPlaylist(newName.trim(), newDesc.trim());
			newName = '';
			newDesc = '';
			selectedId = pl.id;
			await loadPlaylists();
		} catch (e) {
			errorMsg = e instanceof Error ? e.message : 'Failed to create playlist';
		}
	}

	function startEditPlaylist() {
		if (!selectedPlaylist) return;
		editPlName = selectedPlaylist.name;
		editPlDesc = selectedPlaylist.description || '';
		editingPl = true;
	}

	async function saveEditPlaylist(e: SubmitEvent) {
		e.preventDefault();
		if (!selectedPlaylist || !editPlName.trim()) return;
		errorMsg = '';
		try {
			await api.updatePlaylist(selectedPlaylist.id, editPlName.trim(), editPlDesc.trim());
			editingPl = false;
			await loadPlaylists();
		} catch (err) {
			errorMsg = err instanceof Error ? err.message : 'Failed to update playlist';
		}
	}

	async function removePlaylist(id: string) {
		errorMsg = '';
		try {
			await api.deletePlaylist(id);
			if (selectedId === id) selectedId = '';
			items = [];
			await loadPlaylists();
		} catch (e) {
			errorMsg = e instanceof Error ? e.message : 'Failed to delete playlist';
		}
	}

	async function removeItem(mediaId: string) {
		if (!selectedId) return;
		errorMsg = '';
		try {
			await api.removePlaylistItem(selectedId, mediaId);
			await loadPlaylists();
		} catch (e) {
			errorMsg = e instanceof Error ? e.message : 'Failed to remove item';
		}
	}

	async function moveItem(index: number, delta: number) {
		if (!selectedId) return;
		const target = index + delta;
		if (target < 0 || target >= items.length) return;
		const prev = items;
		const next = [...items];
		const [moved] = next.splice(index, 1);
		next.splice(target, 0, moved);
		items = next;
		try {
			await api.reorderPlaylist(
				selectedId,
				next.map((i) => i.id)
			);
		} catch (e) {
			items = prev;
			errorMsg = e instanceof Error ? e.message : 'Failed to reorder playlist';
		}
	}

	onMount(() => {
		void loadPlaylists();
	});
</script>

<div class="pl-layout">
	<aside class="panel pl-side">
		<h3>Playlists</h3>
		<form class="create-form" onsubmit={createPlaylist}>
			<input class="input" placeholder="New playlist name..." bind:value={newName} required />
			<input class="input" placeholder="Description (optional)" bind:value={newDesc} />
			<button type="submit" class="btn btn-primary btn-sm">Create Playlist</button>
		</form>

		<div class="pl-list">
			{#each playlists as pl (pl.id)}
				<div class={['pl-row', pl.id === selectedId && 'active']}>
					<button type="button" class="pl-pick" onclick={() => selectPlaylist(pl.id)}>
						<span>{pl.name}</span>
						<span class="muted">{pl.item_count}</span>
					</button>
					<button type="button" class="btn btn-danger btn-sm" onclick={() => removePlaylist(pl.id)} title="Delete">
						×
					</button>
				</div>
			{:else}
				<p class="muted">No playlists created yet.</p>
			{/each}
		</div>
	</aside>

	<section class="pl-main">
		{#if errorMsg}
			<div class="panel" style="margin-bottom:12px;border-color:var(--danger);color:#fca5a5">{errorMsg}</div>
		{/if}
		{#if selectedPlaylist}
			<div class="pl-head">
				{#if editingPl}
					<form class="edit-pl-form" onsubmit={saveEditPlaylist}>
						<input class="input" bind:value={editPlName} placeholder="Playlist name" required />
						<input class="input" bind:value={editPlDesc} placeholder="Description" />
						<button type="submit" class="btn btn-primary btn-sm">Save</button>
						<button type="button" class="btn btn-sm" onclick={() => (editingPl = false)}>Cancel</button>
					</form>
				{:else}
					<div>
						<h2 style="margin:0">{selectedPlaylist.name}</h2>
						{#if selectedPlaylist.description}
							<p class="muted" style="margin:4px 0 0">{selectedPlaylist.description}</p>
						{/if}
					</div>
					<div style="display:flex;gap:8px">
						<button type="button" class="btn btn-sm" onclick={startEditPlaylist}>Edit</button>
						<a class="btn btn-sm" href={`/?playlist_id=${encodeURIComponent(selectedPlaylist.id)}`}>
							Open in Library View
						</a>
					</div>
				{/if}
			</div>

			{#if loading}
				<p class="muted">Loading playlist items...</p>
			{:else if items.length === 0}
				<div class="panel">
					<p class="muted">Playlist is empty. Open any media item and click "+ {selectedPlaylist.name}" to add it.</p>
				</div>
			{:else}
				<div class="pl-grid">
					{#each items as item, idx (item.id)}
						<div class="pl-item-wrap">
							<MediaCard {item} />
							<div class="pl-controls">
								<button type="button" class="btn btn-sm" disabled={idx === 0} onclick={() => moveItem(idx, -1)}>
									← Earlier
								</button>
								<button type="button" class="btn btn-sm" disabled={idx === items.length - 1} onclick={() => moveItem(idx, 1)}>
									Later →
								</button>
								<button type="button" class="btn btn-danger btn-sm" onclick={() => removeItem(item.id)}>
									Remove
								</button>
							</div>
						</div>
					{/each}
				</div>
			{/if}
		{:else}
			<div class="panel">
				<p class="muted">Create or select a playlist on the left.</p>
			</div>
		{/if}
	</section>
</div>

<style>
	.pl-layout {
		display: flex;
		gap: 18px;
		align-items: flex-start;
	}
	.pl-side {
		width: 300px;
		flex-shrink: 0;
		display: flex;
		flex-direction: column;
		gap: 12px;
	}
	.pl-side h3 {
		margin: 0;
	}
	.create-form {
		display: flex;
		flex-direction: column;
		gap: 6px;
	}
	.pl-list {
		display: flex;
		flex-direction: column;
		gap: 6px;
	}
	.pl-row {
		display: flex;
		gap: 6px;
		align-items: center;
		border: 1px solid var(--border);
		border-radius: 8px;
		padding: 4px;
	}
	.pl-row.active {
		border-color: var(--accent);
		background: rgba(124, 92, 255, 0.14);
	}
	.pl-pick {
		flex: 1;
		background: transparent;
		border: none;
		display: flex;
		justify-content: space-between;
		padding: 6px 8px;
		text-align: left;
	}
	.pl-main {
		flex: 1;
		min-width: 0;
	}
	.pl-head {
		display: flex;
		justify-content: space-between;
		align-items: center;
		gap: 12px;
		margin-bottom: 14px;
	}
	.edit-pl-form {
		display: flex;
		gap: 8px;
		flex-wrap: wrap;
		width: 100%;
		align-items: center;
	}
	.edit-pl-form .input {
		max-width: 240px;
	}
	.pl-grid {
		display: grid;
		grid-template-columns: repeat(auto-fill, minmax(265px, 1fr));
		gap: 14px;
	}
	.pl-item-wrap {
		display: flex;
		flex-direction: column;
		gap: 6px;
	}
	.pl-controls {
		display: flex;
		gap: 5px;
		justify-content: space-between;
	}
</style>
