<script lang="ts">
	// Dashboard — DESIGN_GUIDE.md §2 card grid with the §4 cards.
	import {
		netHistory,
		useApps,
		useArray,
		useDisks,
		useJobs,
		useNetwork,
		useNotifications,
		useSystem,
		useVMs
	} from '#lib/live.svelte.ts';
	import { api } from '#lib/api.ts';
	import { ago, bytes, duration, jobKindLabel, jobStateLabel, percent, rate } from '#lib/format.ts';
	import Button from '#lib/ui/Button.svelte';
	import PlanDialog from '#lib/ui/PlanDialog.svelte';
	import { CPU_TEMP_DANGER, CPU_TEMP_WARN, diskWord, statusOf, tempStatus } from '#lib/status.ts';
	import Card from '#lib/ui/Card.svelte';
	import UsageBar from '#lib/ui/UsageBar.svelte';
	import StatusBadge from '#lib/ui/StatusBadge.svelte';
	import DataTable from '#lib/ui/DataTable.svelte';
	import Sparkline from '#lib/ui/Sparkline.svelte';
	import Play from '@lucide/svelte/icons/play';
	import Square from '@lucide/svelte/icons/square';
	import ArrowDown from '@lucide/svelte/icons/arrow-down';
	import ArrowUp from '@lucide/svelte/icons/arrow-up';

	const system = useSystem();
	const array = useArray();
	const disks = useDisks();
	const apps = useApps();
	const vms = useVMs();
	const network = useNetwork();
	const notifications = useNotifications();

	let memPct = $derived(
		system.data ? percent(system.data.memUsedBytes, system.data.memTotalBytes) : 0
	);
	let cpuTemp = $derived(system.data?.cpuTempC ?? null);
	let arrayPct = $derived(array.data ? percent(array.data.usedBytes, array.data.sizeBytes) : 0);
	let parityHealthy = $derived(!!array.data?.protected && !array.data.snapshot?.errors);

	// Parity maintenance (sync / scrub) runs as background jobs.
	const jobs = useJobs();
	let running = $derived((jobs.data ?? []).find((j) => j.state === 'running') ?? null);
	let lastJob = $derived((jobs.data ?? []).find((j) => j.state !== 'running') ?? null);
	let canWrite = $derived(!!system.data?.writable);
	let configuredArray = $derived((array.data?.dataDisks ?? 0) > 0);
	let rebuildPending = $derived(array.data?.rebuildPending ?? []);
	let maintainable = $derived(array.data?.parityMode === 'snapshot' && configuredArray && rebuildPending.length === 0);
	let noParity = $derived(array.data?.parityMode === 'none' && configuredArray);
	let jobError = $state('');
	async function startJob(kind: 'sync' | 'scrub') {
		jobError = '';
		try {
			await (kind === 'sync' ? api.startSync() : api.startScrub());
			await useJobs.refresh();
		} catch (e) {
			jobError = e instanceof Error ? e.message : String(e);
		}
	}

	// Operations that need a preview first (stop/start, forced sync).
	let planOp = $state<string | null>(null);
	async function afterPlan() {
		await Promise.all([useJobs.refresh(), useArray.refresh()]);
	}
	let snap = $derived(array.data?.snapshot ?? null);
	// Badge for snapshot parity: never synced and stale/unprotected are different stories.
	let parityBadge = $derived.by((): { status: 'ok' | 'warn' | 'danger'; label: string } => {
		if (parityHealthy) return { status: 'ok', label: '정상' };
		if (array.data?.parityMode === 'none') return { status: 'warn', label: '보호 안 됨' };
		if (array.data?.parityMode === 'mirror' && array.data.state === 'started') return { status: 'warn', label: '미러 복사 중' };
		if (array.data?.stoppedByUser) return { status: 'warn', label: '정지' };
		if (snap && (snap.errors > 0 || array.data?.state === 'stopped')) return { status: 'danger', label: '오류' };
		if (snap && !snap.lastSync) return { status: 'warn', label: '동기화 전' };
		return array.data?.parityMode === 'snapshot' ? { status: 'warn', label: '경고' } : { status: 'danger', label: '오류' };
	});

	let configured = $derived((array.data?.dataDisks ?? 0) > 0);

	let busy = $state<Record<string, boolean>>({});
	let actionError = $state('');

	async function setApp(name: string, running: boolean) {
		busy[name] = true;
		actionError = '';
		try {
			await (running ? api.startApp(name) : api.stopApp(name));
			await useApps.refresh();
		} catch (e) {
			actionError = `${name}: ${e instanceof Error ? e.message : e}`;
		} finally {
			busy[name] = false;
		}
	}

	const vmLabel = { running: '실행 중', paused: '일시 정지', stopped: '꺼짐', stopping: '끄는 중' } as const;
</script>

{#if array.error}
	<p class="banner" role="alert">
		<StatusBadge status="danger" label="오류" /> openraidd에 연결할 수 없습니다 ({array.error})
	</p>
{/if}

<PlanDialog bind:op={planOp} onapplied={afterPlan} />

<div class="grid">
	<Card title="시스템" storageKey="system">
		{#if system.data}
			<div class="stack">
				<UsageBar label="CPU" value={system.data.cpuPercent} />
				<UsageBar label="RAM" value={memPct} detail="{bytes(system.data.memUsedBytes)} / {bytes(system.data.memTotalBytes)}" />
			</div>
			<dl class="metrics">
				<div>
					<dt>CPU 온도</dt>
					<dd class="metric temp {tempStatus(cpuTemp, CPU_TEMP_WARN, CPU_TEMP_DANGER)}">{cpuTemp == null ? '—' : `${cpuTemp}°C`}</dd>
				</div>
				<div>
					<dt>가동 시간</dt>
					<dd class="metric">{duration(system.data.uptimeSeconds)}</dd>
				</div>
			</dl>
		{:else}
			<p class="muted">불러오는 중…</p>
		{/if}
	</Card>

	<Card title="어레이" storageKey="array">
		{#snippet actions()}
			{#if array.data && configured}
				<span class="caption muted">{array.data.mirrors?.length ? '보호' : '패리티'}</span>
				<StatusBadge status={parityBadge.status} label={parityBadge.label} />
			{:else if array.data}
				<StatusBadge status="unknown" label="구성 안 됨" />
			{/if}
		{/snippet}
		{#if array.data && !configured}
			<p class="muted">
				어레이가 아직 구성되지 않았습니다. 감지된 디스크 {disks.data?.length ?? 0}개 —
				<a class="link" href="/storage">디스크 화면에서 기존 디스크를 가져올 수 있습니다</a>
			</p>
		{:else if array.data}
			<div class="capacity">
				<span class="metric">{bytes(array.data.usedBytes)}</span>
				<span class="muted">/ {bytes(array.data.sizeBytes)} · {arrayPct}%</span>
			</div>
			<UsageBar value={arrayPct} />
			{#if snap}
				<dl class="snapshot">
					<div>
						<dt>마지막 동기화</dt>
						<dd>{snap.lastSync ? ago(snap.lastSync) : '없음'}</dd>
					</div>
					<div>
						<dt>동기화 후 변경</dt>
						<dd class:warn-text={snap.pendingChanges > 0 || !!snap.changesUnavailable} title={snap.changesUnavailable}>
							{#if !snap.checkedAt}확인 전{:else if snap.changesUnavailable}확인 불가{:else}{snap.pendingChanges}개{/if}
						</dd>
					</div>
					<div>
						<dt>검사 안 된 영역</dt>
						<dd>{snap.checkedAt ? `${snap.neverScrubbedPct}%` : '—'}</dd>
					</div>
				</dl>
				{#if snap.changesUnavailable}
					<p class="caption muted">{snap.changesUnavailable}</p>
				{:else if snap.pendingChanges > 0}
					<p class="caption muted" title="패리티는 디스크 사이에 공유되므로, 바뀐 파일과 같은 패리티 블록을 쓰는 다른 디스크의 파일도 복구에 실패할 수 있습니다.">
						바뀐 파일은 다음 동기화 전까지 보호되지 않습니다. 그 사이 디스크가 고장 나면 다른 디스크의 파일 일부도 복구하지 못할 수 있으니, 많이 바꿨다면 바로 동기화하세요.
					</p>
				{/if}
				{#each array.data.problems ?? [] as p (p)}
					<p class="caption problem" role="status">{p}</p>
				{/each}
			{/if}
			{#if array.data.parityMode === 'mirror'}
				{#each array.data.problems ?? [] as p (p)}
					<p class="caption problem" role="status">{p}</p>
				{:else}
					<p class="caption muted">미러: 두 디스크에 같은 내용을 저장합니다</p>
				{/each}
			{:else if noParity && array.data.mirrors?.length}
				<p class="caption warn-text">디스크가 고장 나면 파일을 잃습니다 — <a class="link" href="/storage">디스크 화면에서 미러 만들기</a></p>
			{:else if noParity}
				<p class="caption warn-text">패리티 디스크가 없어 보호되지 않습니다 — <a class="link" href="/storage">디스크 화면에서 패리티 디스크 추가하기</a></p>
			{/if}
			{#if configuredArray}
				<div class="maint">
					<div class="maint__buttons">
						{#if maintainable}
						<Button disabled={!canWrite || !!running || array.data?.state === 'stopped'} title={!canWrite ? '변경하려면 로그인하세요' : undefined} onclick={() => startJob('sync')}>동기화</Button>
						<Button disabled={!canWrite || !!running || array.data?.state === 'stopped'} title={!canWrite ? '변경하려면 로그인하세요' : undefined} onclick={() => startJob('scrub')}>검사</Button>
						{/if}
						{#if maintainable && (snap?.errors ?? 0) > 0}
						<Button variant="primary" disabled={!canWrite || !!running || array.data?.state === 'stopped'} title={!canWrite ? '변경하려면 로그인하세요' : '검사에서 찾은 손상된 파일을 패리티로 고칩니다'} onclick={() => (planOp = 'repair')}>손상된 파일 되살리기…</Button>
						{/if}
						{#if rebuildPending.length > 0 && !running}
						<Button disabled={!canWrite} title={!canWrite ? '변경하려면 로그인하세요' : undefined} onclick={() => (planOp = 'rebuild')}>복구 다시 시작…</Button>
						{/if}
						<Button disabled={!canWrite || !!running} onclick={() => (planOp = array.data?.state === 'stopped' ? 'start' : 'stop')}>
							{array.data?.state === 'stopped' ? '어레이 시작…' : '어레이 정지…'}
						</Button>
					</div>
					{#if running}
						<span class="caption muted">{jobKindLabel[running.kind] ?? running.kind} 진행 중 — 하단 상태 바 참고</span>
					{:else if lastJob}
						<span class="caption muted">
							마지막 작업: {jobKindLabel[lastJob.kind] ?? lastJob.kind}
							<StatusBadge status={statusOf(lastJob.state === 'succeeded' ? 'healthy' : lastJob.state === 'refused' ? 'warning' : lastJob.state === 'cancelled' ? 'paused' : 'error')} label={jobStateLabel[lastJob.state] ?? lastJob.state} />
							{lastJob.endedAt ? ago(lastJob.endedAt) : ''}{lastJob.trigger === 'schedule' ? ' · 예약' : ''}
						</span>
					{/if}
				</div>
				{#if lastJob && !running && lastJob.state === 'refused'}
					<div class="refused" role="alert">
						<p class="caption">안전장치가 {jobKindLabel[lastJob.kind] ?? lastJob.kind}을 막았습니다:</p>
						<ul>
							{#each lastJob.reasons ?? [] as r (r)}<li class="caption">{r}</li>{/each}
						</ul>
						{#if canWrite && lastJob.kind === 'sync'}
							<Button variant="danger" onclick={() => (planOp = 'force-sync')}>그래도 동기화…</Button>
						{/if}
					</div>
				{/if}
				{#if lastJob && !running && lastJob.state === 'failed' && lastJob.error}
					<p class="caption problem" role="alert">{lastJob.error}</p>
				{/if}
				{#if jobError}<p class="caption problem" role="alert">{jobError}</p>{/if}
			{/if}
		{/if}
		<div class="table">
			<DataTable
				caption="어레이 디스크"
				columns={[
					{ label: '상태' },
					{ label: '이름' },
					{ label: '온도', numeric: true },
					{ label: '용량', numeric: true },
					{ label: '사용량' }
				]}
				rows={(disks.data ?? []).filter((d) => d.role !== 'unassigned')}
				key={(d) => d.id}
			>
				{#snippet row(d)}
					{@const used = percent(d.usedBytes, d.sizeBytes)}
					{@const word = diskWord(d)}
					<td><span title={(d.warnings ?? []).join('\n')}><StatusBadge status={statusOf(word)} label={word} /></span></td>
					<td>{d.name}</td>
					<td class="num temp {tempStatus(d.tempC)}">{d.tempC == null ? '—' : `${d.tempC}°C`}</td>
					<td class="num">{bytes(d.sizeBytes)}</td>
					<td class="usage-cell">
						{#if d.role === 'parity'}
							<span class="muted">패리티</span>
						{:else if d.role === 'mirror'}
							<span class="muted">미러</span>
						{:else if d.role === 'unassigned'}
							<span class="muted">{d.system ? '시스템' : '미할당'}</span>
						{:else}
							<div class="usage-inline"><UsageBar value={used} /><span class="num">{used}%</span></div>
						{/if}
					</td>
				{/snippet}
			</DataTable>
		</div>
	</Card>

	<Card title="Docker" storageKey="docker">
		{#snippet actions()}
			{#if apps.data}
				<span class="caption muted">{apps.data.filter((a) => a.state === 'running').length}/{apps.data.length} 실행</span>
			{/if}
		{/snippet}
		{#if actionError}<p class="caption error" role="alert">{actionError}</p>{/if}
		<ul class="list">
			{#each apps.data ?? [] as app (app.name)}
				{@const running = app.state === 'running'}
				<li>
					<span class="grow">
						<span class="name">{app.name}</span>
						<span class="caption muted">{running ? bytes(app.memBytes) : app.image}</span>
					</span>
					<StatusBadge status={statusOf(app.state)} label={running ? '실행 중' : '정지'} />
					<button
						type="button"
						class="icon-btn"
						aria-label={running ? `${app.name} 정지` : `${app.name} 시작`}
						disabled={busy[app.name]}
						onclick={() => setApp(app.name, !running)}
					>
						{#if running}<Square />{:else}<Play />{/if}
					</button>
				</li>
			{/each}
		</ul>
	</Card>

	<Card title="가상 머신" storageKey="vms">
		<ul class="list">
			{#each vms.data ?? [] as vm (vm.name)}
				<li>
					<span class="grow">
						<span class="name">{vm.name}</span>
						<span class="caption muted">{vm.os} · {vm.vcpus} vCPU · {bytes(vm.memBytes)} RAM</span>
					</span>
					<StatusBadge status={statusOf(vm.state)} label={vmLabel[vm.state]} />
				</li>
			{:else}
				<li class="muted">VM이 없습니다</li>
			{/each}
		</ul>
	</Card>

	<Card title="네트워크" storageKey="network">
		{#each network.data ?? [] as nic (nic.name)}
			<div class="nic">
				<div class="nic__head">
					<span class="name">{nic.name}</span>
					<span class="caption muted">{nic.up ? (nic.speedMbps ? `${nic.speedMbps >= 1000 ? `${nic.speedMbps / 1000} Gbps` : `${nic.speedMbps} Mbps`}` : '연결됨') : '연결 끊김'}{#if nic.addrs?.length} · {nic.addrs[0].split('/')[0]}{/if}</span>
				</div>
				<div class="nic__rates">
					<div>
						<span class="caption muted rate-label"><ArrowDown /> 수신</span>
						<span class="metric">{rate(nic.rxBytesPerSec)}</span>
					</div>
					<div>
						<span class="caption muted rate-label"><ArrowUp /> 송신</span>
						<span class="metric">{rate(nic.txBytesPerSec)}</span>
					</div>
				</div>
				<Sparkline values={netHistory.rx} label="최근 3분 수신 추이" />
			</div>
		{/each}
	</Card>

	<Card title="알림" storageKey="notifications">
		<ul class="list">
			{#each notifications.data ?? [] as n (n.id)}
				<li class="notice">
					<!-- §4: status dot + message + relative time. The level is also spelled out for screen readers (R4). -->
					<span class="dot {n.level}" aria-hidden="true"></span>
					<span class="visually-hidden">{{ ok: '정상', warn: '주의', danger: '위험' }[n.level]}:</span>
					<span class="grow message">{#if n.title}<strong>{n.title}</strong> {/if}{n.message}</span>
					<time class="caption muted" datetime={n.time}>{ago(n.time)}</time>
				</li>
			{/each}
		</ul>
		{#if (notifications.data ?? []).length === 0}<p class="caption muted">알림이 없습니다. 시스템 화면에서 메일·텔레그램 등으로 받도록 설정할 수 있습니다.</p>{/if}
	</Card>
</div>

<style>
	/* §2 card grid: 3 / 2 / 1 columns. */
	.grid {
		display: grid;
		grid-template-columns: repeat(3, minmax(0, 1fr));
		gap: var(--sp-4);
		align-items: start;
	}

	@media (max-width: 1024px) {
		.grid {
			grid-template-columns: repeat(2, minmax(0, 1fr));
		}
	}

	@media (max-width: 640px) {
		.grid {
			grid-template-columns: minmax(0, 1fr);
		}
	}

	.banner {
		display: flex;
		align-items: center;
		gap: var(--sp-2);
		margin-bottom: var(--sp-4);
	}

	.stack {
		display: flex;
		flex-direction: column;
		gap: var(--sp-3);
	}

	/* Label small and dim, value large and bright (§1 hierarchy). */
	.metrics {
		display: grid;
		grid-template-columns: 1fr 1fr;
		gap: var(--sp-3);
		margin: var(--sp-4) 0 0;
	}

	dt {
		font-size: var(--fs-caption);
		color: var(--text-muted);
	}

	dd {
		margin: 0;
	}

	.metric {
		font-size: var(--fs-metric);
		font-weight: var(--fw-semibold);
		font-variant-numeric: tabular-nums;
		line-height: 1.2;
		color: var(--text);
	}

	.temp.warn {
		color: var(--warn);
	}

	.temp.danger {
		color: var(--danger);
	}

	.capacity {
		display: flex;
		align-items: baseline;
		gap: var(--sp-2);
		margin-bottom: var(--sp-2);
	}

	.table {
		margin-top: var(--sp-3);
	}

	.snapshot {
		display: grid;
		grid-template-columns: repeat(3, minmax(0, 1fr));
		gap: var(--sp-2);
		margin: var(--sp-3) 0 0;
	}

	.snapshot dd {
		font-weight: var(--fw-semibold);
	}

	.link {
		text-decoration: underline;
	}

	.warn-text {
		color: var(--warn);
	}

	.problem {
		color: var(--warn);
		margin-top: var(--sp-1);
	}

	.maint {
		display: flex;
		align-items: center;
		flex-wrap: wrap;
		gap: var(--sp-2) var(--sp-3);
		margin-top: var(--sp-3);
	}

	.maint__buttons {
		display: flex;
		gap: var(--sp-2);
	}

	.maint .caption {
		display: inline-flex;
		align-items: center;
		gap: var(--sp-1);
	}

	.refused {
		margin-top: var(--sp-3);
		padding: var(--sp-3);
		border: 1px solid var(--warn);
		border-radius: var(--r-control);
	}

	.refused ul {
		margin: var(--sp-1) 0 var(--sp-2);
		padding-left: var(--sp-4);
	}

	.usage-cell {
		min-width: 4.5rem;
	}

	/* The dashboard card is narrow: tighter cells so no column scrolls away. */
	.table :global(th),
	.table :global(td) {
		padding-left: var(--sp-2);
		padding-right: var(--sp-2);
	}

	.usage-inline {
		display: grid;
		grid-template-columns: 1fr auto;
		align-items: center;
		gap: var(--sp-2);
	}

	.list {
		margin: 0;
		padding: 0;
		list-style: none;
	}

	.list li {
		display: flex;
		align-items: center;
		gap: var(--sp-2);
		min-height: var(--row-h);
		padding: var(--sp-1) 0;
		border-top: 1px solid var(--border);
	}

	.list li:first-child {
		border-top: 0;
	}

	.grow {
		display: flex;
		flex-direction: column;
		flex: 1;
		min-width: 0;
	}

	.name {
		font-weight: var(--fw-semibold);
	}

	.caption {
		font-size: var(--fs-caption);
	}

	.grow .caption,
	.message {
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.error {
		color: var(--danger);
		margin-bottom: var(--sp-2);
	}

	.icon-btn {
		display: grid;
		place-items: center;
		width: var(--icon-btn);
		height: var(--icon-btn);
		padding: 0;
		border: 0;
		border-radius: var(--r-control);
		background-color: transparent;
		color: var(--text-muted);
		cursor: pointer;
		flex: none;
		transition:
			background-color var(--duration) ease-out,
			color var(--duration) ease-out;
	}

	.icon-btn:hover:not(:disabled) {
		background-color: var(--surface-2);
		color: var(--text);
	}

	.icon-btn:disabled {
		cursor: progress;
		opacity: var(--disabled-opacity);
	}

	.nic {
		display: flex;
		flex-direction: column;
		gap: var(--sp-2);
	}

	.nic__head {
		display: flex;
		justify-content: space-between;
		align-items: baseline;
	}

	.nic__rates {
		display: grid;
		grid-template-columns: 1fr 1fr;
		gap: var(--sp-3);
	}

	.nic__rates > div {
		display: flex;
		flex-direction: column;
	}

	.rate-label {
		display: inline-flex;
		align-items: center;
		gap: var(--sp-1);
	}

	.notice .message {
		white-space: normal;
	}

	.dot {
		width: var(--dot);
		height: var(--dot);
		border-radius: var(--r-pill);
		background: var(--text-muted);
		flex: none;
	}

	.dot.ok {
		background: var(--ok);
	}

	.dot.warn {
		background: var(--warn);
	}

	.dot.danger {
		background: var(--danger);
	}
</style>
