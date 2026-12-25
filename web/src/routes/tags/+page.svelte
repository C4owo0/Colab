<script lang="ts">
	import { onMount } from 'svelte';
	import { api } from '$lib/api';
	import type { PendingTagItem, Tag, TagCategory } from '$lib/types';

	let tab = $state<'pending' | 'manage'>('pending');
	let pending = $state<PendingTagItem[]>([]);
	let tags = $state<Tag[]>([]);
	let sourceFilter = $state('');
	let tagFilter = $state('');
	let categoryFilter = $state('');
	let feedback = $state('');
	let loadError = $state('');

	// Edit / Merge form state
	let editingTag = $state<Tag | null>(null);
	let editName = $state('');
	let editCat = $state<TagCategory>('general');
	let editAliasOf = $state<string>('');

	let mergeSourceId = $state<string>('');
	let mergeTargetId = $state<string>('');
	let mergeKeepAlias = $state(true);
	let loadSeq = 0;

	async function loadAll() {
		const seq = ++loadSeq;
		loadError = '';
		try {
			const [p, t] = await Promise.all([
				api.listPendingTags(sourceFilter, tagFilter, 300),
				api.listTags(categoryFilter, tagFilter)
			]);
			if (seq !== loadSeq) return;
			pending = p.items;
			tags = t.tags;
		} catch (err) {
			if (seq !== loadSeq) return;
			loadError = err instanceof Error ? err.message : 'Failed to load tags';
		}
	}

	function notifyStatusDirty() {
		if (typeof window !== 'undefined') {
			window.dispatchEvent(new CustomEvent('vault:status-dirty'));
		}
	}

	async function reviewOne(item: PendingTagItem, status: 'approved' | 'rejected') {
		try {
			await api.reviewPendingTags([{ media_id: item.media_id, tag_id: item.tag_id, status }]);
			// Invalidate any stale in-flight loadAll() so it cannot resurrect this reviewed item.
			++loadSeq;
			pending = pending.filter((x) => !(x.media_id === item.media_id && x.tag_id === item.tag_id));
			notifyStatusDirty();
		} catch (err) {
			feedback = err instanceof Error ? err.message : 'Review failed';
		}
	}

	async function bulkReviewVisible(status: 'approved' | 'rejected') {
		if (pending.length === 0) return;
		try {
			const actions = pending.map((p) => ({ media_id: p.media_id, tag_id: p.tag_id, status }));
			const res = await api.reviewPendingTags(actions);
			feedback = `${status === 'approved' ? 'Approved' : 'Rejected'} ${res.updated} pending tag(s).`;
			await loadAll();
			notifyStatusDirty();
		} catch (err) {
			feedback = err instanceof Error ? err.message : 'Bulk review failed';
		}
	}

	function startEdit(t: Tag) {
		editingTag = t;
		editName = t.name;
		editCat = t.category;
		editAliasOf = t.alias_of ? String(t.alias_of) : '';
	}

	async function saveTagEdit(e: SubmitEvent) {
		e.preventDefault();
		if (!editingTag) return;
		feedback = '';
		try {
			await api.renameTag(editingTag.id, editName.trim(), editCat);
			const aliasVal = editAliasOf.trim() ? Number(editAliasOf) : null;
			await api.setTagAlias(editingTag.id, aliasVal);
			feedback = `Updated tag "${editName.trim()}".`;
			editingTag = null;
			await loadAll();
		} catch (err) {
			feedback = err instanceof Error ? err.message : 'Update failed';
		}
	}

	async function doMerge(e: SubmitEvent) {
		e.preventDefault();
		const src = Number(mergeSourceId);
		const dst = Number(mergeTargetId);
		if (!src || !dst || src === dst) {
			feedback = 'Choose two different tags to merge.';
			return;
		}
		try {
			await api.mergeTags(src, dst, mergeKeepAlias);
			feedback = 'Merged tags successfully.';
			mergeSourceId = '';
			mergeTargetId = '';
			await loadAll();
			notifyStatusDirty();
		} catch (err) {
			feedback = err instanceof Error ? err.message : 'Merge failed';
		}
	}

	onMount(() => {
		void loadAll();
	});
</script>

<section class="tags-page">
	<div class="top-row">
		<div class="tab-btns">
			<button type="button" class={['btn', tab === 'pending' && 'btn-primary']} onclick={() => (tab = 'pending')}>
				Pending Review ({pending.length})
			</button>
			<button type="button" class={['btn', tab === 'manage' && 'btn-primary']} onclick={() => (tab = 'manage')}>
				Manage / Alias / Merge ({tags.length})
			</button>
		</div>

		<div class="filters">
			<input
				class="input"
				style="width:220px"
				placeholder="Search tag..."
				bind:value={tagFilter}
				oninput={() => loadAll()}
			/>
			{#if tab === 'pending'}
				<select class="select" style="width:160px" bind:value={sourceFilter} onchange={() => loadAll()}>
					<option value="">All Sources</option>
					<option value="wd_tagger">WD Tagger (gray zone)</option>
					<option value="filename">Filename rules</option>
					<option value="folder">Folder rules</option>
					<option value="collection">Collection name</option>
				</select>
			{:else}
				<select class="select" style="width:160px" bind:value={categoryFilter} onchange={() => loadAll()}>
					<option value="">All Categories</option>
					<option value="general">general</option>
					<option value="character">character</option>
					<option value="artist">artist</option>
					<option value="series">series</option>
					<option value="copyright">copyright</option>
					<option value="tech">tech</option>
				</select>
			{/if}
		</div>
	</div>

	{#if loadError}
		<div class="panel" style="margin-bottom:12px;border-color:var(--danger);color:#fca5a5">{loadError}</div>
	{/if}
	{#if feedback}
		<div class="panel" style="margin-bottom:12px;border-color:var(--accent)">{feedback}</div>
	{/if}

	{#if tab === 'pending'}
		<div class="panel">
			<div class="bulk-bar">
				<span class="muted">Review gray-zone AI tags and folder/filename candidates before they enter the main facets.</span>
				<div style="display:flex;gap:8px">
					<button type="button" class="btn btn-primary btn-sm" disabled={pending.length === 0} onclick={() => bulkReviewVisible('approved')}>
						Approve All Visible ({pending.length})
					</button>
					<button type="button" class="btn btn-danger btn-sm" disabled={pending.length === 0} onclick={() => bulkReviewVisible('rejected')}>
						Reject All Visible
					</button>
				</div>
			</div>

			{#if pending.length === 0}
				<p class="muted" style="margin-top:16px">No pending tags waiting for approval.</p>
			{:else}
				<table class="tbl">
					<thead>
						<tr>
							<th>Media</th>
							<th>Candidate Tag</th>
							<th>Source</th>
							<th>Confidence</th>
							<th style="text-align:right">Action</th>
						</tr>
					</thead>
					<tbody>
						{#each pending as item (`${item.media_id}-${item.tag_id}`)}
							<tr>
								<td>
									<a class="media-link" href={`/media/${item.media_id}`}>
										{item.media_title}
									</a>
								</td>
								<td>
									<span class={`tag-chip cat-${item.category}`}>{item.tag_name}</span>
									<span class="muted" style="font-size:11px;margin-left:4px">{item.category}</span>
								</td>
								<td><span class="badge">{item.source}</span></td>
								<td>{(item.confidence * 100).toFixed(0)}%</td>
								<td style="text-align:right">
									<button type="button" class="btn btn-primary btn-sm" onclick={() => reviewOne(item, 'approved')}>
										Approve
									</button>
									<button type="button" class="btn btn-danger btn-sm" onclick={() => reviewOne(item, 'rejected')}>
										Reject
									</button>
								</td>
							</tr>
						{/each}
					</tbody>
				</table>
			{/if}
		</div>
	{:else}
		<div class="manage-grid">
			<div class="panel">
				<h3 style="margin:0 0 10px">All Tags</h3>
				<table class="tbl">
					<thead>
						<tr>
							<th>Name</th>
							<th>Category</th>
							<th>Alias Of</th>
							<th>Media</th>
							<th>Pending</th>
							<th></th>
						</tr>
					</thead>
					<tbody>
						{#each tags as t (t.id)}
							<tr>
								<td><span class={`tag-chip cat-${t.category}`}>{t.name}</span></td>
								<td class="muted">{t.category}</td>
								<td>
									{#if t.alias_name}
										<span class="badge badge-accent">→ {t.alias_name}</span>
									{:else}
										<span class="muted">—</span>
									{/if}
								</td>
								<td>{t.media_count ?? 0}</td>
								<td>{t.pending_count ?? 0}</td>
								<td style="text-align:right">
									<button type="button" class="btn btn-sm" onclick={() => startEdit(t)}>Edit</button>
								</td>
							</tr>
						{/each}
					</tbody>
				</table>
			</div>

			<div class="side-tools">
				{#if editingTag}
					<form class="panel tool-form" onsubmit={saveTagEdit}>
						<h3 style="margin:0">Edit Tag #{editingTag.id}</h3>
						<label>
							<span class="lbl">Canonical Name</span>
							<input class="input" bind:value={editName} required />
						</label>
						<label>
							<span class="lbl">Category</span>
							<select class="select" bind:value={editCat}>
								<option value="general">general</option>
								<option value="character">character</option>
								<option value="artist">artist</option>
								<option value="series">series</option>
								<option value="copyright">copyright</option>
								<option value="tech">tech</option>
								<option value="meta">meta</option>
							</select>
						</label>
						<label>
							<span class="lbl">Alias Of (optional)</span>
							<select class="select" bind:value={editAliasOf}>
								<option value="">None (canonical tag)</option>
								{#each tags.filter((x) => x.id !== editingTag?.id) as opt}
									<option value={String(opt.id)}>{opt.name} ({opt.category})</option>
								{/each}
							</select>
						</label>
						<div style="display:flex;gap:8px">
							<button type="submit" class="btn btn-primary btn-sm">Save Changes</button>
							<button type="button" class="btn btn-sm" onclick={() => (editingTag = null)}>Cancel</button>
						</div>
					</form>
				{/if}

				<form class="panel tool-form" onsubmit={doMerge}>
					<h3 style="margin:0">Merge Tags</h3>
					<p class="muted" style="margin:0;font-size:12px">
						Reassigns all media & scene tags from Source into Target in a single Postgres transaction.
					</p>
					<label>
						<span class="lbl">Source Tag (merged away)</span>
						<select class="select" bind:value={mergeSourceId} required>
							<option value="">Select source...</option>
							{#each tags as t}
								<option value={String(t.id)}>{t.name} ({t.media_count ?? 0})</option>
							{/each}
						</select>
					</label>
					<label>
						<span class="lbl">Target Tag (kept)</span>
						<select class="select" bind:value={mergeTargetId} required>
							<option value="">Select target...</option>
							{#each tags as t}
								<option value={String(t.id)}>{t.name} ({t.media_count ?? 0})</option>
							{/each}
						</select>
					</label>
					<label style="display:flex;align-items:center;gap:8px;cursor:pointer">
						<input type="checkbox" bind:checked={mergeKeepAlias} />
						<span>Keep source tag as alias pointing to target</span>
					</label>
					<button type="submit" class="btn btn-primary btn-sm">Merge Tags</button>
				</form>
			</div>
		</div>
	{/if}
</section>

<style>
	.top-row {
		display: flex;
		justify-content: space-between;
		align-items: center;
		flex-wrap: wrap;
		gap: 12px;
		margin-bottom: 14px;
	}
	.tab-btns,
	.filters {
		display: flex;
		gap: 8px;
		align-items: center;
	}
	.bulk-bar {
		display: flex;
		justify-content: space-between;
		align-items: center;
		flex-wrap: wrap;
		gap: 10px;
		padding-bottom: 12px;
		border-bottom: 1px solid var(--border);
	}
	.tbl {
		width: 100%;
		border-collapse: collapse;
		margin-top: 8px;
	}
	.tbl th,
	.tbl td {
		padding: 9px 8px;
		border-bottom: 1px solid var(--border);
		text-align: left;
	}
	.tbl th {
		font-size: 11px;
		text-transform: uppercase;
		color: var(--text-muted);
	}
	.media-link {
		font-weight: 500;
		color: var(--accent-hover);
	}
	.manage-grid {
		display: grid;
		grid-template-columns: 1fr 340px;
		gap: 16px;
		align-items: start;
	}
	.side-tools {
		display: flex;
		flex-direction: column;
		gap: 14px;
	}
	.tool-form {
		display: flex;
		flex-direction: column;
		gap: 10px;
	}
	.lbl {
		display: block;
		font-size: 11px;
		text-transform: uppercase;
		color: var(--text-muted);
		margin-bottom: 4px;
	}
	@media (max-width: 980px) {
		.manage-grid {
			grid-template-columns: 1fr;
		}
	}
</style>
