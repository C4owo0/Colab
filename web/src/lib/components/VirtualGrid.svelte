<script lang="ts">
	import { onMount } from 'svelte';
	import type { MediaSummary } from '$lib/types';
	import MediaCard from './MediaCard.svelte';

	let {
		items,
		onTagClick,
		onFavoriteChange
	}: {
		items: MediaSummary[];
		onTagClick?: (tagName: string) => void;
		onFavoriteChange?: (id: string, fav: boolean) => void;
	} = $props();

	let containerEl = $state<HTMLDivElement | null>(null);
	let containerWidth = $state(1200);
	let scrollY = $state(0);
	let viewportH = $state(900);
	let containerTop = $state(0);

	const GAP = 14;
	const MIN_CARD_W = 265;
	const OVERSCAN_ROWS = 3;

	let cols = $derived(Math.max(1, Math.floor((containerWidth + GAP) / (MIN_CARD_W + GAP))));
	let cardW = $derived((containerWidth - GAP * (cols - 1)) / cols);
	// 16:9 thumb + fixed 98px card-body + 2px border + gap (prevents row overlap on any viewport)
	let rowHeight = $derived(Math.round((cardW * 9) / 16 + 100 + GAP));
	let totalRows = $derived(Math.ceil(items.length / cols));
	let totalHeight = $derived(Math.max(0, totalRows * rowHeight));

	let startRow = $derived.by(() => {
		const relTop = Math.max(0, scrollY - containerTop);
		return Math.max(0, Math.floor(relTop / rowHeight) - OVERSCAN_ROWS);
	});
	let endRow = $derived.by(() => {
		const relBottom = Math.max(0, scrollY + viewportH - containerTop);
		return Math.min(totalRows, Math.ceil(relBottom / rowHeight) + OVERSCAN_ROWS);
	});

	let visibleItems = $derived.by(() => {
		const out: Array<{ item: MediaSummary; row: number; col: number }> = [];
		for (let r = startRow; r < endRow; r++) {
			for (let c = 0; c < cols; c++) {
				const idx = r * cols + c;
				if (idx >= items.length) break;
				out.push({ item: items[idx], row: r, col: c });
			}
		}
		return out;
	});

	function updateMetrics() {
		scrollY = window.scrollY;
		viewportH = window.innerHeight;
		if (containerEl) {
			const rect = containerEl.getBoundingClientRect();
			containerWidth = rect.width || 1200;
			containerTop = rect.top + window.scrollY;
		}
	}

	onMount(() => {
		updateMetrics();
		const ro = new ResizeObserver(() => updateMetrics());
		if (containerEl) ro.observe(containerEl);
		window.addEventListener('scroll', updateMetrics, { passive: true });
		window.addEventListener('resize', updateMetrics, { passive: true });
		return () => {
			ro.disconnect();
			window.removeEventListener('scroll', updateMetrics);
			window.removeEventListener('resize', updateMetrics);
		};
	});
</script>

<div class="vgrid" bind:this={containerEl} style={`height:${totalHeight}px`}>
	{#each visibleItems as cell (cell.item.id)}
		<div
			class="vcell"
			style={`width:${cardW}px;transform:translate3d(${cell.col * (cardW + GAP)}px,${cell.row * rowHeight}px,0)`}
		>
			<MediaCard item={cell.item} {onTagClick} {onFavoriteChange} />
		</div>
	{/each}
</div>

<style>
	.vgrid {
		position: relative;
		width: 100%;
	}
	.vcell {
		position: absolute;
		top: 0;
		left: 0;
		will-change: transform;
	}
</style>
