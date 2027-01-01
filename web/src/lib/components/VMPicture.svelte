<script lang="ts">
	// A virtual PC as a picture: a monitor with the OS (or what the VM shows
	// now) and its parts. With `slim`, a narrow pane gets one
	// strip instead; with `wide`, a wide one puts the parts beside the monitor.
	import Cpu from '@lucide/svelte/icons/cpu';
	import Disc from '@lucide/svelte/icons/disc-3';
	import Grid from '@lucide/svelte/icons/grid-2x2';
	import HardDrive from '@lucide/svelte/icons/hard-drive';
	import Memory from '@lucide/svelte/icons/memory-stick';
	import Network from '@lucide/svelte/icons/network';
	import Terminal from '@lucide/svelte/icons/terminal';

	type Spec = { kind: keyof typeof icons; label: string; value: string };
	const icons = { cpu: Cpu, memory: Memory, disk: HardDrive, cd: Disc, network: Network };
	let {
		os,
		title,
		name = '',
		src = '',
		note = '',
		specs = [],
		slim = false,
		wide = false,
		onopen
	}: { os: string; title: string; name?: string; src?: string; note?: string; specs?: Spec[]; slim?: boolean; wide?: boolean; onopen?: () => void } = $props();
	const OS = $derived(os === 'windows' ? Grid : Terminal);
</script>

{#snippet face()}
	{#if src}<img {src} alt={`${title} 의 지금 화면`} />
	{:else}
		<span class="os"><OS /></span>
		<strong>{title}</strong>
		{#if name}<span class="sub">{name}</span>{/if}
		{#if note}<span class="sub">{note}</span>{/if}
	{/if}
{/snippet}

<div class="pc" class:slim class:wide>
	<div class="monitor">
		{#if onopen}<button type="button" class="screen" title="화면 열기" onclick={onopen}>{@render face()}</button>
		{:else}<div class="screen">{@render face()}</div>{/if}
		<div class="stand"></div>
	</div>
	{#if slim}<div class="strip"><strong>{name || title}</strong><span class="sub">{[title, ...specs.slice(0, 3).map((s) => s.value)].join(' · ')}</span></div>{/if}
	{#if specs.length}
		<dl>
			{#each specs as s (s.kind)}
				{@const Icon = icons[s.kind]}
				<div><dt><Icon /> {s.label}</dt><dd title={s.value}>{s.value}</dd></div>
			{/each}
		</dl>
	{/if}
</div>

<style>
	.pc {
		display: grid;
		gap: var(--sp-3);
		min-width: 0;
	}

	.screen {
		display: grid;
		place-content: center;
		justify-items: center;
		width: 100%;
		aspect-ratio: 16 / 10;
		padding: 0;
		overflow: hidden;
		border: 1px solid var(--border);
		border-radius: var(--r-card);
		background: var(--bg);
		color: var(--text);
		text-align: center;
	}

	button.screen {
		cursor: pointer;
	}

	button.screen:hover {
		border-color: var(--accent);
	}

	img {
		display: block;
		width: 100%;
		height: 100%;
		object-fit: contain;
	}

	.os :global(svg.lucide-icon) {
		width: var(--sp-8);
		height: var(--sp-8);
		color: var(--accent);
	}

	.stand {
		width: 18%;
		height: var(--sp-3);
		margin: 0 auto;
		border: 1px solid var(--border);
		border-top: 0;
		background: var(--surface-2);
	}

	.sub {
		font-size: var(--fs-caption);
		color: var(--text-muted);
	}

	dl {
		margin: 0;
	}

	dl > div {
		display: flex;
		justify-content: space-between;
		gap: var(--sp-3);
		padding: var(--sp-2) 0;
		border-top: 1px solid var(--border);
	}

	dt {
		display: flex;
		flex: none;
		align-items: center;
		gap: var(--sp-2);
		color: var(--text-muted);
	}

	dd {
		margin: 0;
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		font-weight: var(--fw-semibold);
	}

	.strip {
		display: none;
	}

	@container pane (min-width: 640px) {
		.wide {
			grid-template-columns: minmax(0, 3fr) minmax(0, 2fr);
			gap: var(--sp-6);
		}
	}

	@container pane (max-width: 639.9px) {
		.slim {
			grid-template-columns: calc(var(--sp-8) * 2) minmax(0, 1fr);
			align-items: center;
		}

		.slim .screen > :not(.os, img),
		.slim .stand,
		.slim dl {
			display: none;
		}

		.slim .os :global(svg.lucide-icon) {
			width: var(--sp-4);
			height: var(--sp-4);
		}

		.slim .strip {
			display: grid;
			min-width: 0;
		}

		.slim .strip > * {
			overflow: hidden;
			text-overflow: ellipsis;
			white-space: nowrap;
		}
	}
</style>
