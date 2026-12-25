<script lang="ts">
	import '../app.css';
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import { onMount } from 'svelte';
	import { api, formatBytes } from '$lib/api';
	import type { SystemStatus } from '$lib/types';

	let { children } = $props();
	let status = $state<SystemStatus | null>(null);
	let globalSearch = $state('');
	let syncing = $state(false);

	async function loadStatus() {
		try {
			status = await api.getSystemStatus();
		} catch {
			// backend may be restarting
		}
	}

	async function syncCache() {
		if (syncing) return;
		syncing = true;
		try {
			await api.refreshCache();
			await loadStatus();
			window.location.reload();
		} catch {
			syncing = false;
		}
	}

	onMount(() => {
		void loadStatus();
		const onDirty = () => {
			void loadStatus();
		};
		window.addEventListener('vault:status-dirty', onDirty);
		return () => {
			window.removeEventListener('vault:status-dirty', onDirty);
		};
	});

	$effect(() => {
		globalSearch = page.url.searchParams.get('search') || '';
	});

	function submitSearch(e: SubmitEvent) {
		e.preventDefault();
		const q = globalSearch.trim();
		if (!q) {
			goto('/');
			return;
		}
		goto(`/?search=${encodeURIComponent(q)}`);
	}
</script>

<div class="shell">
	<header class="topbar">
		<div class="tb-left">
			<a href="/" class="brand">
				<span class="brand-dot"></span>
				<span>Media Vault</span>
			</a>
			<nav class="nav">
				<a href="/" class={[page.url.pathname === '/' && 'active']}>Library</a>
				<a href="/groups" class={[page.url.pathname.startsWith('/groups') && 'active']}>Groups</a>
				<a href="/playlists" class={[page.url.pathname.startsWith('/playlists') && 'active']}>Playlists</a>
				<a href="/history" class={[page.url.pathname.startsWith('/history') && 'active']}>History</a>
				<a href="/tags" class={[page.url.pathname.startsWith('/tags') && 'active']}>
					Tags
					{#if status && status.pending_tag_count > 0}
						<span class="pending-pill">{status.pending_tag_count}</span>
					{/if}
				</a>
			</nav>
		</div>

		<form class="search-form" onsubmit={submitSearch}>
			<input
				type="search"
				class="input search-input"
				placeholder="Semantic & scene search (English / Tiếng Việt)..."
				bind:value={globalSearch}
			/>
			<button type="submit" class="btn btn-primary btn-sm">Search</button>
		</form>

		<div class="tb-right">
			{#if status}
				{#if status.mode === 'demo'}
					<span class="badge badge-warn" title="Set DATABASE_URL in .env for production Postgres">DEMO</span>
				{/if}
				{#if status.drive_quota}
					<span
						class={['badge', status.drive_quota.warning && 'badge-warn']}
						title={`Google Drive: ${formatBytes(status.drive_quota.usage_bytes)} / ${formatBytes(status.drive_quota.limit_bytes)}`}
					>
						Drive {status.drive_quota.used_percent.toFixed(0)}%
					</span>
				{/if}
				<span class="stat-text">{status.media_count.toLocaleString()} items</span>
				<button
					type="button"
					class="btn btn-sm"
					onclick={syncCache}
					disabled={syncing}
					title="Reload metadata cache from Postgres (use after Colab ingestion)"
				>
					{syncing ? 'Syncing...' : 'Sync'}
				</button>
			{/if}
		</div>
	</header>

	<main class="main-wrap">
		{@render children()}
	</main>
</div>

<style>
	.shell {
		min-height: 100vh;
		display: flex;
		flex-direction: column;
	}
	.topbar {
		position: sticky;
		top: 0;
		z-index: 40;
		height: 58px;
		padding: 0 18px;
		background: rgba(11, 13, 18, 0.92);
		backdrop-filter: blur(10px);
		border-bottom: 1px solid var(--border);
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 16px;
	}
	.tb-left {
		display: flex;
		align-items: center;
		gap: 18px;
	}
	.brand {
		display: flex;
		align-items: center;
		gap: 8px;
		font-weight: 700;
		font-size: 15px;
		letter-spacing: -0.01em;
	}
	.brand-dot {
		width: 10px;
		height: 10px;
		border-radius: 50%;
		background: var(--accent);
		box-shadow: 0 0 10px var(--accent);
	}
	.nav {
		display: flex;
		align-items: center;
		gap: 4px;
	}
	.nav a {
		padding: 6px 10px;
		border-radius: 7px;
		color: var(--text-muted);
		font-weight: 500;
		display: inline-flex;
		align-items: center;
		gap: 6px;
	}
	.nav a:hover,
	.nav a.active {
		color: var(--text);
		background: var(--bg-card);
	}
	.pending-pill {
		background: var(--warning);
		color: #0b0d12;
		border-radius: 999px;
		padding: 0 6px;
		font-size: 11px;
		font-weight: 700;
	}
	.search-form {
		flex: 1;
		max-width: 480px;
		display: flex;
		gap: 6px;
	}
	.search-input {
		height: 34px;
		padding: 5px 11px;
	}
	.tb-right {
		display: flex;
		align-items: center;
		gap: 8px;
		flex-shrink: 0;
	}
	.stat-text {
		font-size: 12px;
		color: var(--text-muted);
	}
	.main-wrap {
		flex: 1;
		padding: 16px 18px 40px;
		width: 100%;
		max-width: 1880px;
		margin: 0 auto;
	}
</style>
