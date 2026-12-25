<script lang="ts">
	// Add an unused disk to the array as data or parity (formats it).
	// This is how an array started with one disk gets its parity later.
	import type { Disk, Job } from '#lib/api.ts';
	import { bytes } from '#lib/format.ts';
	import Card from '#lib/ui/Card.svelte';
	import DataTable from '#lib/ui/DataTable.svelte';
	import Button from '#lib/ui/Button.svelte';
	import PlanDialog from '#lib/ui/PlanDialog.svelte';

	// synology: a Synology disk used as it is, which parity cannot protect.
	let { disks, writable, protected: isProtected, synology = false }: { disks: Disk[]; writable: boolean; protected: boolean; synology?: boolean } = $props();

	const inUse = (d: Disk) => (d.partitions ?? []).some((p) => (p.mountpoints ?? []).length > 0);
	let candidates = $derived(disks.filter((d) => d.role === 'unassigned' && !d.system && !inUse(d)));

	// The smallest parity disk limits data disks; a bigger new disk can take
	// over that parity slot instead (parity swap), freeing the old one.
	let smallestParity = $derived(
		disks.filter((d) => d.role === 'parity' && d.state !== 'missing').sort((a, b) => a.sizeBytes - b.sizeBytes)[0] ?? null
	);
	const tooBigForData = (d: Disk) => !!smallestParity && d.sizeBytes > smallestParity.sizeBytes;

	let planOp = $state<string | null>(null);
	let params = $state<unknown>(undefined);
	let applied = $state<'add' | 'swap' | null>(null);
	let reuseOld = $state(true);
	let lastOp: 'add' | 'swap' = 'add';

	function add(d: Disk, role: 'data' | 'parity') {
		params = { id: d.id, role };
		lastOp = 'add';
		planOp = 'add-disk';
	}

	function swap(d: Disk) {
		params = { slot: smallestParity!.name, id: d.id, reuseOld };
		lastOp = 'swap';
		planOp = 'parity-swap';
	}

	const disabledTitle = '변경하려면 로그인하세요';
</script>

<PlanDialog bind:op={planOp} {params} onapplied={(_j: Job) => (applied = lastOp)} />

<Card title="디스크 추가">
	{#if synology}
		<p class="caption muted intro">여기서 추가한 디스크는 공간만 늘리고 보호되지 않습니다. 지금 디스크를 보호하려면 위의 '미러'에서 붙이세요.</p>
	{:else if !isProtected}
		<p class="caption warn intro">이 어레이에는 패리티 디스크가 없습니다. 가장 큰 데이터 디스크 이상인 디스크를 패리티로 추가하면 보호가 시작됩니다.</p>
	{/if}
	{#if applied === 'add'}
		<p class="notice" role="status">디스크를 포맷하고 새 구성을 저장했습니다. openraidd가 재시작합니다 — 패리티를 추가했다면 이어서 동기화를 실행하세요.</p>
	{:else if applied === 'swap'}
		<p class="notice" role="status">패리티를 새 디스크로 옮기는 중입니다 (하단 상태 바). 복사가 끝나면 openraidd가 재시작합니다. 옮기는 동안에도 어레이는 보호됩니다.</p>
	{/if}
	{#if candidates.length === 0}
		<p class="muted">추가할 수 있는 디스크가 없습니다. 새 디스크를 연결하면 여기에 나타납니다.</p>
	{:else}
		<DataTable caption="추가할 수 있는 디스크" columns={[{ label: '이름' }, { label: '용량', numeric: true }, { label: '모델' }, { label: '들어 있는 것' }, { label: '추가', hideLabel: true }]} rows={candidates} key={(d) => d.id}>
			{#snippet row(d)}
				<td><strong>{d.name}</strong></td>
				<td class="num">{bytes(d.sizeBytes)}</td>
				<td>{d.model}</td>
				<td>{d.contents || '비어 있음'}</td>
				<td class="actions">
					{#if tooBigForData(d)}
						<Button disabled={!writable} title={!writable ? disabledTitle : `${smallestParity?.name}(${bytes(smallestParity?.sizeBytes ?? 0)})보다 커서 데이터로는 쓸 수 없습니다. 이 디스크를 패리티로 쓰고 지금 패리티 디스크를 데이터로 돌립니다.`} onclick={() => swap(d)}>패리티를 이 디스크로 옮기기…</Button>
					{:else}
						<Button disabled={!writable} title={!writable ? disabledTitle : undefined} onclick={() => add(d, 'data')}>데이터로 추가…</Button>
					{/if}
					{#if !synology}
						<Button disabled={!writable} title={!writable ? disabledTitle : undefined} onclick={() => add(d, 'parity')}>패리티로 추가…</Button>
					{/if}
				</td>
			{/snippet}
		</DataTable>
		{#if candidates.some(tooBigForData)}
			<div class="swap-note">
				<p class="caption muted">
					패리티 디스크({smallestParity?.name}, {bytes(smallestParity?.sizeBytes ?? 0)})보다 큰 디스크는 바로 데이터로 넣을 수 없습니다. "패리티를 이 디스크로 옮기기"는 패리티 파일을 새 디스크로 복사하므로 그동안에도 보호가 유지됩니다.
				</p>
				<label class="caption"><input type="checkbox" bind:checked={reuseOld} disabled={!writable} /> 옮긴 뒤 지금 패리티 디스크를 포맷해 데이터 디스크로 쓰기 (공간이 늘어남)</label>
			</div>
		{/if}
	{/if}
</Card>

<style>
	.intro {
		margin-bottom: var(--sp-3);
	}

	.notice {
		margin-bottom: var(--sp-3);
		padding: var(--sp-3);
		border: 1px solid var(--ok);
		border-radius: var(--r-control);
	}

	.caption {
		font-size: var(--fs-caption);
	}

	.warn {
		color: var(--warn);
	}

	.swap-note {
		display: grid;
		gap: var(--sp-2);
		margin-top: var(--sp-3);
	}

	.actions {
		display: flex;
		justify-content: flex-end;
		gap: var(--sp-2);
	}
</style>
