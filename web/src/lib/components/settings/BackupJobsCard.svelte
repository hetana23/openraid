<script lang="ts">
	// Backup jobs: copy a pool folder to another NAS's shared folder on a
	// schedule — the second copy parity does not give (internal/replica).
	import { api, type BackupJob, type Share } from '#lib/api.ts';
	import { ago, bytes } from '#lib/format.ts';
	import { describe, parseCron } from '#lib/schedule.ts';
	import Card from '#lib/ui/Card.svelte';
	import Button from '#lib/ui/Button.svelte';
	import Dialog from '#lib/ui/Dialog.svelte';
	import ScheduleInput from '#lib/components/settings/ScheduleInput.svelte';
	import Play from '@lucide/svelte/icons/play';
	import Square from '@lucide/svelte/icons/square';
	import FileText from '@lucide/svelte/icons/file-text';
	import Pencil from '@lucide/svelte/icons/pencil';
	import Trash from '@lucide/svelte/icons/trash-2';
	import Plus from '@lucide/svelte/icons/plus';

	let { writable }: { writable: boolean } = $props();
	let list = $state<BackupJob[] | null>(null);
	let shares = $state<Share[]>([]);
	let error = $state('');
	let notice = $state('');
	const msg = (e: unknown) => (e instanceof Error ? e.message : String(e));
	const load = () => api.backupJobs().then((l) => (list = l), (e) => (error = msg(e)));
	$effect(() => {
		load();
		api.shares().then((s) => (shares = s), () => {});
		const t = setInterval(() => list?.some((j) => j.running) && load(), 2000);
		return () => clearInterval(t);
	});
	async function act(fn: () => Promise<unknown>, done = '') {
		error = notice = '';
		try {
			await fn();
			notice = done;
			await load();
			return true;
		} catch (e) {
			error = msg(e);
			return false;
		}
	}

	// The form: the source is a share plus an optional folder inside it.
	type Form = { old: string; direction: 'push' | 'pull'; name: string; description: string; share: string; sub: string; host: string; tshare: string; path: string; user: string; password: string; hasPassword: boolean; mode: 'mirror' | 'versions'; keepDays: number; schedule: string };
	let editing = $state<Form | null>(null);
	let testing = $state<'' | 'busy' | 'ok' | string>('');
	function add() {
		testing = '';
		editing = { old: '', direction: 'push', name: '', description: '', share: shares[0]?.name ?? '', sub: '', host: '', tshare: '', path: 'openraid', user: '', password: '', hasPassword: false, mode: 'versions', keepDays: 30, schedule: '0 3 * * *' };
	}
	function edit(j: BackupJob) {
		testing = '';
		const [share, ...rest] = j.source.split('/');
		editing = { old: j.name, direction: j.direction || 'push', name: j.name, description: j.description, share, sub: rest.join('/'), host: j.host, tshare: j.share, path: j.path, user: j.user, password: '', hasPassword: j.hasPassword, mode: j.mode, keepDays: j.keepDays || 30, schedule: j.schedule };
	}
	const body = (f: Form): Partial<BackupJob> => ({
		name: f.name.trim(), direction: f.direction, description: f.description, source: [f.share, f.sub.trim()].filter(Boolean).join('/'),
		host: f.host.trim().replace(/^\\\\/, ''), share: f.tshare.trim(), path: f.path.trim(), user: f.user.trim(), password: f.password,
		mode: f.mode, keepDays: f.mode === 'versions' ? Number(f.keepDays) : 0, schedule: f.schedule
	});
	async function test() {
		testing = 'busy';
		try {
			await api.testBackupJob(editing!.old, body(editing!));
			testing = 'ok';
		} catch (e) {
			testing = msg(e);
		}
	}
	async function save() {
		const f = editing!;
		if (await act(() => api.saveBackupJob(f.old, body(f)), `백업 작업 ${f.name.trim()} 을(를) 저장했습니다`)) editing = null;
	}
	async function remove(j: BackupJob) {
		if (!confirm(`백업 작업 "${j.name}" 을(를) 지울까요?\n이미 대상 NAS 에 복사된 파일은 그대로 남습니다.`)) return;
		await act(() => api.deleteBackupJob(j.name), `백업 작업 ${j.name} 을(를) 지웠습니다`);
	}

	let log = $state<{ name: string; text: string } | null>(null);
	async function showLog(name: string) {
		log = { name, text: (await api.backupJobLog(name)).log || '(이번 부팅 뒤 실행 기록 없음)' };
	}
	$effect(() => {
		if (!log) return;
		const name = log.name;
		const t = setInterval(() => {
			if (list?.find((j) => j.name === name)?.running) showLog(name);
		}, 2000);
		return () => clearInterval(t);
	});
	const when = (s: string) => (s === 'off' ? '직접 실행만' : describe(parseCron(s)));
	const target = (j: { host: string; share: string; path: string }) => `\\\\${j.host}\\${j.share}${j.path ? '\\' + j.path.replaceAll('/', '\\') : ''}`;
	// A pull into the root of a share would meet the share's own files: the
	// server refuses a folder with other files, so suggest a folder of its own.
	function setDirection(d: 'push' | 'pull') {
		const f = editing!;
		f.direction = d;
		testing = '';
		if (d === 'pull' && !f.sub.trim()) f.sub = f.host.trim() ? `${f.host.trim()}-${f.tshare.trim() || 'backup'}` : '다른NAS백업';
		if (d === 'pull' && f.path === 'openraid') f.path = '';
	}
</script>

<Card title="다른 NAS 로 백업">
	<div class="body">
		<p class="caption muted">
			공유 폴더를 다른 NAS(시놀로지, 윈도우 공유 폴더 등)에 정해진 시각마다 복사하거나, 반대로 다른 NAS 의 폴더를 이 NAS 로 받아 옵니다. 패리티는 디스크 고장만 막아 주고, 실수로 지운 파일이나 랜섬웨어는 막지 못합니다 — 그럴 때 이 복사본에서 되찾습니다.
		</p>
		{#if list && list.length}
			<table>
				<thead><tr><th>작업</th><th>다른 NAS</th><th>언제</th><th>마지막 실행</th><th></th></tr></thead>
				<tbody>
					{#each list as j (j.name)}
						<tr>
							<td>
								<strong>{j.name}</strong>
								<div class="caption muted mono">{j.direction === 'pull' ? '← 받아 옴: ' : '→ 보냄: '}{j.source}</div>
								{#if j.description}<div class="caption muted">{j.description}</div>{/if}
							</td>
							<td class="caption">
								<span class="mono">{target(j)}</span>
								<div class="muted">{j.mode === 'versions' ? `지운·바뀐 파일 ${j.keepDays}일 보관` : '똑같이 맞추기 (미러)'}</div>
							</td>
							<td class="caption">{when(j.schedule)}</td>
							<td class="caption">
								{#if j.running}
									<span class="warn">실행 중</span> <span class="muted">{j.progress ?? ''}</span>
								{:else if j.last}
									<span class={j.last.ok ? 'ok' : 'err'}>{j.last.ok ? '성공' : '실패'}</span>
									<span class="muted">{ago(j.last.end || j.last.start)} · {j.last.by}</span>
									{#if j.last.ok}<div class="muted">파일 {j.last.files.toLocaleString()}개 · {bytes(j.last.bytes)}{#if j.last.pruned} · 오래된 버전 {j.last.pruned}개 삭제{/if}</div>{/if}
									{#if j.last.error}<div class="err">{j.last.error}</div>{/if}
								{:else}
									<span class="muted">아직 안 함</span>
								{/if}
							</td>
							<td class="acts">
								{#if j.running}
									<Button disabled={!writable} onclick={() => act(() => api.stopBackupJob(j.name), `${j.name} 을(를) 멈췄습니다 — 다음 실행 때 이어서 복사합니다`)}><Square size={14} /> 중지</Button>
								{:else}
									<Button disabled={!writable} onclick={() => act(() => api.runBackupJob(j.name), `${j.name} 을(를) 시작했습니다`)}><Play size={14} /> 지금 실행</Button>
								{/if}
								<Button onclick={() => showLog(j.name)} title="마지막 실행 기록"><FileText size={14} /></Button>
								<Button disabled={!writable || j.running} onclick={() => edit(j)} title="편집"><Pencil size={14} /></Button>
								<Button variant="danger" disabled={!writable || j.running} onclick={() => remove(j)} title="지우기"><Trash size={14} /></Button>
							</td>
						</tr>
						{#if j.paused}<tr><td colspan="5" class="caption warn">멈춤: 설정 복원으로 돌아온 작업입니다. 공유 폴더의 파일을 확인한 뒤 편집에서 {j.user && !j.hasPassword ? '비밀번호를 넣고 ' : ''}저장하면 다시 시작합니다.</td></tr>{/if}
					{/each}
				</tbody>
			</table>
		{:else if list}
			<p class="muted">아직 백업 작업이 없습니다.</p>
		{/if}
		<div><Button disabled={!writable || !shares.length} onclick={add}><Plus size={14} /> 새 백업 작업</Button></div>
		{#if error}<p class="err" role="alert">{error}</p>{:else if notice}<p class="ok" role="status">{notice}</p>{/if}
	</div>
</Card>

{#if editing}
	<Dialog title={editing.old ? `백업 작업 ${editing.old} 편집` : '새 백업 작업'} wide onclose={() => (editing = null)}>
		<div class="form">
			<fieldset>
				<legend>방향</legend>
				<label class="radio"><input type="radio" name="dir" checked={editing.direction === 'push'} onchange={() => setDirection('push')} />
					<span><strong>이 NAS → 다른 NAS (보내기)</strong><br /><span class="caption muted">이 NAS 의 폴더를 다른 NAS 에 복사해 둡니다.</span></span>
				</label>
				<label class="radio"><input type="radio" name="dir" checked={editing.direction === 'pull'} onchange={() => setDirection('pull')} />
					<span><strong>다른 NAS → 이 NAS (받아 오기)</strong><br /><span class="caption muted">다른 NAS 의 폴더를 이 NAS 로 받아 옵니다. 다른 NAS 에는 읽기만 하고 아무것도 쓰지 않습니다.</span></span>
				</label>
			</fieldset>
			<fieldset>
				<legend>{editing.direction === 'pull' ? '이 NAS 에 둘 곳' : '무엇을'}</legend>
				<div class="row">
					<label><span class="caption muted">공유 폴더</span>
						<select bind:value={editing.share}>
							{#each shares as s (s.name)}<option value={s.name}>{s.name}</option>{/each}
						</select>
					</label>
					<label class="grow"><span class="caption muted">{editing.direction === 'pull' ? '그 안의 폴더 (없으면 만듦, 비어 있는 폴더만)' : '그 안의 폴더 (비우면 전체)'}</span><input bind:value={editing.sub} placeholder={editing.direction === 'pull' ? '예: 시놀로지백업' : '예: 사진'} spellcheck="false" /></label>
				</div>
				{#if editing.direction === 'pull'}<p class="caption muted">이 폴더는 받아 온 내용으로 채워집니다. 다른 파일이 들어 있는 폴더는 지우지 않도록 거절합니다.</p>{/if}
			</fieldset>
			<fieldset>
				<legend>{editing.direction === 'pull' ? '가져올 곳 (다른 NAS)' : '어디로 (다른 NAS)'}</legend>
				<div class="row">
					<label class="grow"><span class="caption muted">대상 NAS 주소</span><input bind:value={editing.host} placeholder="192.168.0.10" spellcheck="false" /></label>
					<label class="grow"><span class="caption muted">공유 폴더</span><input bind:value={editing.tshare} placeholder="backup" spellcheck="false" /></label>
					<label class="grow"><span class="caption muted">{editing.direction === 'pull' ? '그 안의 폴더 (비우면 공유 전체)' : '그 안의 폴더 (없으면 만듦)'}</span><input bind:value={editing.path} placeholder={editing.direction === 'pull' ? 'photo' : 'openraid'} spellcheck="false" /></label>
				</div>
				<div class="row">
					<label class="grow"><span class="caption muted">아이디</span><input bind:value={editing.user} autocomplete="off" spellcheck="false" /></label>
					<label class="grow"><span class="caption muted">비밀번호{editing.hasPassword ? ' (비우면 저장된 것 그대로)' : ''}</span><input type="password" bind:value={editing.password} autocomplete="new-password" /></label>
				</div>
				<div class="row center">
					<Button disabled={!editing.host.trim() || !editing.tshare.trim() || testing === 'busy'} onclick={test}>{testing === 'busy' ? '확인하는 중…' : '연결 확인'}</Button>
					{#if testing === 'ok'}<span class="ok caption">{editing.direction === 'pull' ? '연결되고 그 폴더를 읽을 수 있습니다' : '연결되고 쓸 수 있습니다'}</span>{:else if testing && testing !== 'busy'}<span class="err caption">{testing}</span>{/if}
				</div>
			</fieldset>
			<fieldset>
				<legend>방식</legend>
				<label class="radio"><input type="radio" bind:group={editing.mode} value="versions" />
					<span><strong>지운·바뀐 파일 보관 (권장)</strong><br /><span class="caption muted">복사본을 원본과 똑같이 맞추되, 지워지거나 덮어써진 파일은 복사본 쪽 <span class="mono">#versions/날짜</span> 폴더로 옮겨 정한 기간 동안 남깁니다.</span></span>
				</label>
				{#if editing.mode === 'versions'}
					<label class="keep"><span class="caption muted">보관 기간</span><input type="number" min="1" max="3650" bind:value={editing.keepDays} /> <span class="caption">일</span></label>
				{/if}
				<label class="radio"><input type="radio" bind:group={editing.mode} value="mirror" />
					<span><strong>똑같이 맞추기 (미러)</strong><br /><span class="caption muted">원본에서 지운 파일은 복사본에서도 바로 지워집니다. 공간은 덜 쓰지만, 실수로 지운 것은 되찾을 수 없습니다.</span></span>
				</label>
			</fieldset>
			<fieldset>
				<legend>언제</legend>
				<ScheduleInput label="백업 일정" bind:value={editing.schedule} />
			</fieldset>
			<div class="row">
				<label class="grow"><span class="caption muted">작업 이름 (영문 소문자·숫자·-·_)</span><input bind:value={editing.name} maxlength="63" placeholder="photos" spellcheck="false" /></label>
				<label class="grow"><span class="caption muted">설명 (선택)</span><input bind:value={editing.description} maxlength="200" /></label>
			</div>
			{#if error}<p class="err" role="alert">{error}</p>{/if}
		</div>
		{#snippet actions()}
			<Button onclick={() => (editing = null)}>취소</Button>
			<Button variant="primary" disabled={!editing?.name.trim() || !editing?.host.trim() || !editing?.tshare.trim() || !editing?.share} onclick={save}>저장</Button>
		{/snippet}
	</Dialog>
{/if}

{#if log}
	<Dialog title={`${log.name} 실행 기록`} wide onclose={() => (log = null)}>
		<pre>{log.text}</pre>
		{#snippet actions()}
			<Button onclick={() => showLog(log!.name)}>새로 고침</Button>
			<Button onclick={() => (log = null)}>닫기</Button>
		{/snippet}
	</Dialog>
{/if}

<style>
	.body {
		display: grid;
		gap: var(--sp-3);
	}

	table {
		width: 100%;
		border-collapse: collapse;
	}

	th {
		text-align: left;
		font-size: var(--fs-caption);
		color: var(--text-muted);
		font-weight: var(--fw-semibold);
		padding: var(--sp-1) var(--sp-2);
	}

	td {
		padding: var(--sp-2);
		border-top: 1px solid var(--border);
		vertical-align: top;
	}

	.mono {
		word-break: break-all;
	}

	.acts {
		display: flex;
		gap: var(--sp-1);
		justify-content: flex-end;
		flex-wrap: wrap;
	}

	.form {
		display: grid;
		gap: var(--sp-3);
	}

	fieldset {
		border: 1px solid var(--border);
		border-radius: var(--radius-md, 8px);
		padding: var(--sp-2) var(--sp-3) var(--sp-3);
		display: grid;
		gap: var(--sp-2);
	}

	legend {
		font-weight: var(--fw-semibold);
		padding: 0 var(--sp-1);
	}

	.row {
		display: flex;
		gap: var(--sp-2);
		flex-wrap: wrap;
	}

	.row.center {
		align-items: center;
	}

	.row label,
	.keep {
		display: grid;
		gap: var(--sp-1);
	}

	.keep {
		grid-template-columns: auto 6rem auto;
		align-items: center;
		margin-left: 1.6rem;
	}

	.grow {
		flex: 1 1 10rem;
	}

	.radio {
		display: flex;
		gap: var(--sp-2);
		align-items: flex-start;
	}

	pre {
		max-height: 60vh;
		overflow: auto;
		white-space: pre-wrap;
		word-break: break-all;
		font-size: var(--fs-caption);
	}

	.ok {
		color: var(--ok);
	}

	.warn {
		color: var(--warn);
	}

	.err {
		color: var(--danger);
	}
</style>
