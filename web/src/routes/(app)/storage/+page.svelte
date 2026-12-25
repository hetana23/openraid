<script lang="ts">
	import { useArray, useDisks, useSystem } from '#lib/live.svelte.ts';
	import ArraySetupCard from '#lib/components/ArraySetupCard.svelte';
	import AddDiskCard from '#lib/components/AddDiskCard.svelte';
	import ReplaceDiskCard from '#lib/components/ReplaceDiskCard.svelte';
	import CopyInCard from '#lib/components/CopyInCard.svelte';
	import CacheCard from '#lib/components/CacheCard.svelte';
	import MirrorCard from '#lib/components/MirrorCard.svelte';
	import ShrTryCard from '#lib/components/ShrTryCard.svelte';
	import { bytes, percent, roleLabel, wearLevel } from '#lib/format.ts';
	import { diskWord, statusOf, tempStatus } from '#lib/status.ts';
	import Card from '#lib/ui/Card.svelte';
	import DataTable from '#lib/ui/DataTable.svelte';
	import StatusBadge from '#lib/ui/StatusBadge.svelte';
	import UsageBar from '#lib/ui/UsageBar.svelte';

	const disks = useDisks();
	const array = useArray();
	const system = useSystem();
	// No array yet (read-only "host" backend): offer the import.
	let canImport = $derived(!!array.data && array.data.dataDisks === 0 && system.data?.backend === 'host');
	let canAdd = $derived(!!array.data && array.data.dataDisks > 0 && system.data?.backend === 'snapraid' && !(array.data.rebuildPending ?? []).length);
	// Copy files in from a non-array disk: needs the pool, offered while any
	// unassigned disk has a filesystem.
	let canCopyIn = $derived(
		system.data?.backend === 'snapraid' &&
			array.data?.state !== 'stopped' &&
			(disks.data ?? []).some((d) => d.role === 'unassigned' && !d.system && (d.partitions ?? []).some((p) => p.fstype))
	);
	let synology = $derived((disks.data ?? []).filter((d) => d.role === 'unassigned' && !d.system && d.contents?.includes('시놀로지')));
	// The cache pool: offered once the array exists (snapraid backend).
	let canCache = $derived(!!array.data && array.data.dataDisks > 0 && system.data?.backend === 'snapraid');
	let needsReplace = $derived(system.data?.backend === 'snapraid' && (disks.data ?? []).some((d) => d.state === 'missing' && (d.role === 'data' || d.role === 'parity')));

	const kind = (d: { transport: string; rotational: boolean }) =>
		d.transport === 'nvme' ? 'NVMe' : d.transport === 'usb' ? 'USB' : d.rotational ? 'HDD' : 'SSD'; // USB bridges report "rotational" for sticks too
</script>

<h1 class="page-title">디스크</h1>

{#if disks.error}
	<p class="error" role="alert">디스크 목록을 불러올 수 없습니다: {disks.error}</p>
{/if}

{#if synology.length > 0}
	<div class="import"><ShrTryCard disks={synology} canKeep={canImport} writable={!!system.data?.writable} /></div>
{/if}
{#if canImport && disks.data}
	<div class="import"><ArraySetupCard disks={disks.data} writable={!!system.data?.writable} /></div>
{/if}
{#if (array.data?.mirrors ?? []).length > 0 && disks.data}
	<div class="import"><MirrorCard mirrors={array.data?.mirrors ?? []} disks={disks.data} writable={!!system.data?.writable} /></div>
{/if}
{#if needsReplace && disks.data}
	<div class="import"><ReplaceDiskCard disks={disks.data} writable={!!system.data?.writable} protected={(array.data?.parityDisks ?? 0) > 0} /></div>
{/if}
{#if canCopyIn && disks.data}
	<div class="import"><CopyInCard disks={disks.data} writable={!!system.data?.writable} /></div>
{/if}
{#if canAdd && disks.data}
	<div class="import" id="add-disk"><AddDiskCard synology={(array.data?.mirrors ?? []).length > 0} disks={disks.data} writable={!!system.data?.writable} protected={(array.data?.parityDisks ?? 0) > 0} /></div>
{/if}

{#if canCache && disks.data}
	<div class="import"><CacheCard disks={disks.data} cache={array.data?.cache ?? null} writable={!!system.data?.writable} /></div>
{/if}

<Card title="전체 디스크">
	<DataTable
		caption="전체 디스크"
		columns={[
			{ label: '상태' },
			{ label: '이름' },
			{ label: '온도', numeric: true },
			{ label: '용량', numeric: true },
			{ label: '사용량' },
			{ label: '역할' },
			{ label: '종류' },
			{ label: '장치' },
			{ label: '모델' },
			{ label: '시리얼' },
			{ label: 'SMART' },
			{ label: 'SSD 남은 수명', numeric: true }
		]}
		rows={disks.data ?? []}
		key={(d) => d.id}
	>
		{#snippet row(d)}
			{@const used = percent(d.usedBytes, d.sizeBytes)}
			{@const word = diskWord(d)}
			<td><StatusBadge status={statusOf(word)} label={word} /></td>
			<td><strong>{d.name}</strong></td>
			<td class="num temp {tempStatus(d.tempC)}">{d.tempC == null ? '—' : `${d.tempC}°C`}</td>
			<td class="num">{bytes(d.sizeBytes)}</td>
			<td class="usage-cell">
				{#if d.role === 'parity' || d.role === 'mirror' || d.role === 'unassigned'}
					<span class="muted">—</span>
				{:else}
					<div class="usage-inline"><UsageBar value={used} /><span class="num">{used}%</span></div>
				{/if}
			</td>
			<td>{roleLabel[d.role]}{#if d.system}<span class="muted">{' · 시스템'}</span>{/if}</td>
			<td>{kind(d)}{#if d.transport && d.transport !== 'nvme' && d.transport !== 'usb'}<span class="muted">{` · ${d.transport.toUpperCase()}`}</span>{/if}</td>
			<td class="mono nowrap">{d.device}</td>
			<td>{d.model}</td>
			<td class="mono serial" title={d.serial}>{d.serial}</td>
			<td>
				{#if !d.smartKnown}
					<StatusBadge status="unknown" label="알 수 없음" />
				{:else if d.smartOk}
					<StatusBadge status="ok" label="정상" />
				{:else}
					<span title={(d.warnings ?? []).join('\n')}><StatusBadge status="warn" label="경고" /></span>
				{/if}
			</td>
			<td class="num">
				{#if d.wear && d.wear.usedPercent >= 0}
					<span class="wear {wearLevel(d.wear.usedPercent)}" title="제조사 기준. 100%면 새것">{Math.max(0, 100 - d.wear.usedPercent)}%</span>
				{:else}
					<span class="muted">—</span>
				{/if}
			</td>
		{/snippet}
	</DataTable>
</Card>

<style>
	.page-title {
		font-size: var(--fs-page-title);
		font-weight: var(--fw-semibold);
		margin-bottom: var(--sp-4);
	}

	.import {
		margin-bottom: var(--sp-4);
	}

	.error {
		color: var(--danger);
		margin-bottom: var(--sp-4);
	}

	.wear.warn {
		color: var(--warn);
	}

	.wear.danger {
		color: var(--danger);
	}

	.temp.warn {
		color: var(--warn);
	}

	.temp.danger {
		color: var(--danger);
	}

	.usage-cell {
		min-width: calc(var(--sidebar-min) / 2);
	}

	.usage-inline {
		display: grid;
		grid-template-columns: 1fr auto;
		align-items: center;
		gap: var(--sp-2);
	}

	/* Long serials (USB sticks) are cut, the full one is in the tooltip. */
	.serial {
		max-width: 16ch;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.nowrap {
		white-space: nowrap;
	}

	.mono {
		font-family: Consolas, 'Cascadia Mono', Menlo, ui-monospace, monospace; /* Korean Windows fonts draw \ as ₩ */
		font-size: var(--fs-caption);
	}
</style>
