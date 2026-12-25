<script lang="ts">
	// A second disk for a Synology disk used as it is: add one, replace a lost
	// one, or take the old one back (docs/ko/design-migration.md §5.1).
	import type { Disk, MirrorStatus } from '#lib/api.ts';
	import { bytes, duration } from '#lib/format.ts';
	import { useArray, useDisks } from '#lib/live.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Card from '#lib/ui/Card.svelte';
	import PlanDialog from '#lib/ui/PlanDialog.svelte';
	import StatusBadge from '#lib/ui/StatusBadge.svelte';
	import UsageBar from '#lib/ui/UsageBar.svelte';

	let { mirrors, disks, writable }: { mirrors: MirrorStatus[]; disks: Disk[]; writable: boolean } = $props();

	const words: Record<MirrorStatus['state'], { status: 'ok' | 'warn' | 'danger' | 'unknown'; label: string; text: string }> = {
		none: { status: 'warn', label: '보호 안 됨', text: '디스크가 하나뿐입니다. 빈 디스크를 붙이면 같은 내용을 두 디스크에 함께 저장해, 하나가 고장 나도 파일이 남습니다.' },
		ok: { status: 'ok', label: '정상', text: '두 디스크에 같은 내용이 있습니다. 하나가 고장 나도 파일이 남습니다.' },
		checking: { status: 'ok', label: '확인 중', text: '두 디스크의 내용을 맞춰 보고 있습니다. 전원이 갑자기 꺼진 뒤에 자동으로 합니다.' },
		copying: { status: 'warn', label: '복사 중', text: '두 번째 디스크로 복사하고 있습니다. 끝나야 보호됩니다. 그동안에도 파일을 쓸 수 있습니다.' },
		degraded: { status: 'danger', label: '디스크 하나 빠짐', text: '남은 디스크로 계속 쓸 수 있지만 지금은 보호되지 않습니다.' },
		stopped: { status: 'unknown', label: '정지', text: '어레이가 정지되어 있습니다.' }
	};

	let chosen = $state<Record<string, string>>({});
	let planOp = $state<string | null>(null);
	let params = $state({ slot: '', id: '' });

	const names = (slot: string) => disks.filter((d) => (d.name === slot || d.name === `${slot}-mirror`) && d.state !== 'missing');
	const inUse = (d: Disk) => (d.partitions ?? []).some((p) => (p.mountpoints ?? []).length > 0);
	let candidates = $derived(disks.filter((d) => d.role === 'unassigned' && !d.system && !inUse(d)));
	const small = (d: Disk, m: MirrorStatus) => d.sizeBytes < m.sizeBytes;

	function join(slot: string, id: string) {
		params = { slot, id };
		planOp = 'shr-mirror';
	}
	const refresh = () => Promise.all([useArray.refresh(), useDisks.refresh()]);
	const disabledTitle = '변경하려면 로그인하세요';
</script>

<PlanDialog bind:op={planOp} {params} onapplied={refresh} />

<Card title="미러 (시놀로지 디스크)">
	{#each mirrors as m (m.slot)}
		{@const w = words[m.state]}
		<section>
			<div class="head">
				<strong>{m.slot}</strong>
				<StatusBadge status={w.status} label={w.label} />
				<span class="muted">{names(m.slot).map((d) => `${d.device.replace('/dev/', '')} · ${d.model}`).join('  +  ')}</span>
			</div>
			<p class="muted">{w.text}</p>
			{#if m.state === 'copying' || m.state === 'checking'}
				<div class="progress">
					<UsageBar value={m.percent} label={w.label} detail={`${m.percent}%${m.secondsLeft > 0 ? ` · 남은 시간 약 ${duration(m.secondsLeft)}` : ''}`} warnAt={101} dangerAt={101} />
				</div>
			{/if}
			{#if m.rejoin}
				<div class="row">
					<span>빠져 있던 디스크가 다시 연결되어 있습니다.</span>
					<Button variant="primary" disabled={!writable} title={!writable ? disabledTitle : undefined} onclick={() => join(m.slot, m.rejoin!)}>다시 묶기…</Button>
				</div>
			{/if}
			{#if m.state === 'none' || m.state === 'degraded'}
				{#if candidates.length === 0 && m.rejoin}
					<!-- the button above is enough -->
				{:else if candidates.length === 0}
					<p class="caption muted">붙일 수 있는 디스크가 없습니다. {bytes(m.sizeBytes)} 이상인 디스크를 연결하면 여기에 나타납니다.</p>
				{:else}
					<div class="row">
						<select bind:value={() => chosen[m.slot] ?? '', (v) => (chosen[m.slot] = v)} disabled={!writable} aria-label="{m.slot}에 붙일 디스크">
							<option value="">붙일 디스크 선택…</option>
							{#each candidates as c (c.id)}
								<option value={c.id} disabled={small(c, m)}>{c.name} · {bytes(c.sizeBytes)} · {c.model}{small(c, m) ? ' · 용량이 작음' : c.contents ? ` · ${c.contents} 있음` : ''}</option>
							{/each}
						</select>
						<Button variant={m.rejoin ? undefined : 'primary'} disabled={!writable || !chosen[m.slot]} title={!writable ? disabledTitle : undefined} onclick={() => join(m.slot, chosen[m.slot])}>
							{m.state === 'none' ? '미러로 만들기…' : '새 디스크로 교체…'}
						</Button>
					</div>
				{/if}
			{/if}
		</section>
	{/each}
	<p class="caption muted">미러는 디스크 고장만 막아 줍니다. 실수로 지운 파일은 되살리지 못하니 중요한 파일은 따로 백업하세요.</p>
</Card>

<style>
	section {
		display: grid;
		gap: var(--sp-2);
		margin-bottom: var(--sp-3);
	}

	.head,
	.row {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--sp-2) var(--sp-3);
	}

	.caption {
		font-size: var(--fs-caption);
	}

	select {
		max-width: 100%;
		height: var(--control-h);
		padding: 0 var(--sp-2);
		border: 1px solid var(--border);
		border-radius: var(--r-control);
		background: var(--surface-2);
		color: var(--text);
		font: inherit;
	}

	select:disabled {
		opacity: var(--disabled-opacity);
	}
</style>
