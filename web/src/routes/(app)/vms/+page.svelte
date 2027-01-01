<script lang="ts">
	// Virtual machines — docs/ko/design-vms.md. Left: the list. Right: the
	// chosen VM, the form, or the ISO files. On a phone one of the two at a
	// time. The address says which (?vm= ?edit= ?new ?iso), so the phone's
	// back button works.
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import { api, type ISO, type VM, type VMInput, type VMSnapshot } from '#lib/api.ts';
	import { useArray, useSystem, useVMs } from '#lib/live.svelte.ts';
	import { bytes } from '#lib/format.ts';
	import Button from '#lib/ui/Button.svelte';
	import StatusBadge from '#lib/ui/StatusBadge.svelte';
	import UsageBar from '#lib/ui/UsageBar.svelte';
	import VMConsole from '#lib/components/VMConsole.svelte';
	import ISOPicker from '#lib/components/ISOPicker.svelte';
	import VMPicture from '#lib/components/VMPicture.svelte';
	import VMForm from '#lib/components/VMForm.svelte';

	import ArrowLeft from '@lucide/svelte/icons/arrow-left';
	import Disc from '@lucide/svelte/icons/disc-3';
	import Plus from '@lucide/svelte/icons/plus';

	const vms = useVMs();
	const system = useSystem();
	const array = useArray();
	let real = $derived(system.data?.backend === 'snapraid');
	let writable = $derived(!!system.data?.writable);
	const disabledTitle = '변경하려면 로그인하세요';

	let error = $state('');
	let notice = $state('');
	let busy = $state('');
	async function run(what: string, fn: () => Promise<unknown>, done: string) {
		error = notice = '';
		busy = what;
		try {
			await fn();
			notice = done;
			return true;
		} catch (e) {
			error = e instanceof Error ? e.message : String(e);
			return false;
		} finally {
			busy = '';
			await useVMs.refresh();
		}
	}
	const message = (e: unknown) => (e instanceof Error ? e.message : String(e));

	let isos = $state<ISO[]>([]);
	let picking = $state(false);
	// Ports VMs may attach to (설정 › 네트워크).
	let lans = $state<{ id: string; label: string }[]>([]);
	$effect(() => {
		if (real) api.networkStatus().then((s) => (lans = s.links.flatMap((l, i) => (l.bridge ? [{ id: l.bridge, label: `공유기에 직접 연결 (유선 랜 ${i + 1})` }] : []))), () => {});
	});
	const loadISOs = () => api.isos().then((l) => (isos = l), () => {});
	$effect(() => {
		if (real) loadISOs();
	});

	const stateLabel: Record<string, string> = { running: '실행 중', paused: '일시 정지', stopped: '꺼짐', stopping: '끄는 중' };
	const stateStatus = (s: string) => (s === 'running' ? 'ok' : s === 'stopped' ? 'unknown' : 'warn');

	// What the right side shows.
	const q = $derived(page.url.searchParams);
	const show = (to: string, replace = false) => goto(`/vms${to}`, { replaceState: replace });
	const link = (k: string, name: string) => `?${k}=${encodeURIComponent(name)}`;
	const list = $derived(vms.data ?? []);
	const view = $derived(q.has('iso') ? 'iso' : q.has('new') ? 'new' : q.has('edit') ? 'edit' : 'vm');
	// Nothing chosen: a wide screen shows the first VM, a phone the list.
	const chosen = $derived([...q.keys()].length > 0);
	const current = $derived(view === 'vm' ? (q.has('vm') ? list.find((v) => v.name === q.get('vm')) : list[0]) : undefined);

	// A new VM being filled in stays while the user looks elsewhere.
	let drafting = $state(false);
	$effect(() => {
		if (q.has('new')) drafting = true;
	});
	// The VM as it was when editing began: refreshes must not undo typing.
	let editing = $state.raw<VM | null>(null);
	$effect(() => {
		const name = q.get('edit');
		if (!name) editing = null;
		else if (editing?.name !== name) editing = list.find((v) => v.name === name && v.state === 'stopped') ?? null;
	});

	// The chosen VM's screen now, every few seconds while someone looks.
	let shot = $state('');
	const live = $derived(real && current?.state === 'running' && current.video !== 'none' ? current.name : '');
	$effect(() => {
		const name = live;
		if (!name) return;
		let gone = false;
		let timer = 0;
		async function look() {
			if (!document.hidden) {
				const r = await fetch(api.vmScreenURL(name)).catch(() => null);
				const b = r?.ok ? await r.blob().catch(() => null) : null;
				if (gone) return;
				URL.revokeObjectURL(shot);
				shot = b ? URL.createObjectURL(b) : '';
			}
			if (!gone) timer = window.setTimeout(look, 4000);
		}
		look();
		return () => {
			gone = true;
			clearTimeout(timer);
			URL.revokeObjectURL(shot);
			shot = '';
		};
	});
	const osName = (v: VM) => (v.os === 'windows' ? 'Windows' : v.os === 'linux' ? 'Linux' : v.os);
	const specs = (v: VM) => [
		{ kind: 'cpu' as const, label: 'CPU', value: `${v.vcpus}개` },
		{ kind: 'memory' as const, label: '메모리', value: v.memoryMB ? mem(v.memoryMB) : bytes(v.memBytes) },
		...(v.diskGB ? [{ kind: 'disk' as const, label: '디스크', value: `${v.diskGB}GB${v.disks?.length ? ` + ${v.disks.length}개` : ''}` }] : []),
		...(real ? [{ kind: 'cd' as const, label: '설치 CD', value: v.iso || '없음' }, { kind: 'network' as const, label: '네트워크', value: lans.find((l) => l.id === v.network)?.label ?? (v.network ? '꺼진 랜 연결' : 'NAS 뒤') }] : [])
	];
	const mem = (mb: number) => (mb < 1024 ? `${mb}MB` : `${mb / 1024}GB`);
	let totalGB = $derived(Math.round((system.data?.memTotalBytes ?? 0) / 2 ** 30));
	async function save(v: VMInput, start: boolean) {
		const isNew = !editing;
		const ok = isNew
			? await run('save', () => api.createVM(v), start ? `${v.name} 을(를) 만들었습니다` : `${v.name} 을(를) 만들었습니다 — "시작"을 누르고 "화면 열기"에서 설치하세요`)
			: await run('save', () => api.updateVM(v), `${v.name} 을(를) 저장했습니다`);
		if (ok) {
			if (start) await run(v.name, () => api.startVM(v.name), `${v.name} 을(를) 만들고 시작했습니다 — "화면 열기"에서 설치하세요`);
			await show(link('vm', v.name), true);
			if (isNew) drafting = false;
		}
		return ok;
	}
	function cancelForm() {
		const name = editing?.name;
		drafting = drafting && !!name;
		show(name ? link('vm', name) : '', true);
	}

	// Upload with progress (fetch cannot report it).
	let upload = $state<{ name: string; pct: number; xhr: XMLHttpRequest } | null>(null);
	function uploadISO(e: Event) {
		const input = e.currentTarget as HTMLInputElement;
		const f = input.files?.[0];
		input.value = '';
		if (!f) return;
		error = notice = '';
		const xhr = new XMLHttpRequest();
		upload = { name: f.name, pct: 0, xhr };
		xhr.open('PUT', `/api/v1/isos/${encodeURIComponent(f.name)}`);
		xhr.upload.onprogress = (p) => upload && (upload.pct = Math.floor((p.loaded / p.total) * 100));
		xhr.onloadend = () => {
			upload = null;
			if (xhr.status >= 200 && xhr.status < 300) {
				notice = `${f.name} 을(를) 올렸습니다`;
			} else if (xhr.status) {
				let msg = '';
				try {
					msg = JSON.parse(xhr.responseText).error;
				} catch {
					/* not JSON */
				}
				error = msg || `올리지 못했습니다 (${xhr.status})`;
			} else error = '올리기를 멈췄습니다';
			loadISOs();
		};
		xhr.send(f);
	}

	function picked(name: string) {
		picking = false;
		error = '';
		notice = `${name} 을(를) 목록에 추가했습니다 (복사하지 않음)`;
		loadISOs();
	}

	let console_ = $state('');
	const consoleWin = $derived((vms.data ?? []).find((v) => v.name === console_)?.os === 'windows');
	let deleting = $state('');
	let withDisk = $state(false);

	// Snapshots and copies of a stopped VM.
	// (shown only under their own VM)
	let snaps = $state<{ name: string; list: VMSnapshot[] | null; label: string } | null>(null);
	async function openSnaps(name: string) {
		snaps = { name, list: null, label: '' };
		try {
			const list = await api.vmSnapshots(name);
			if (snaps?.name === name) snaps.list = list;
		} catch (e) {
			error = e instanceof Error ? e.message : String(e);
			snaps = null;
		}
	}
	async function snapAct(fn: () => Promise<unknown>, done: string) {
		const name = snaps!.name;
		if (await run('snap', fn, done)) await openSnaps(name);
	}
	const when = (t: string) => new Date(t).toLocaleString('ko-KR', { dateStyle: 'medium', timeStyle: 'short' });
	async function clone(name: string) {
		const to = prompt(`${name} 을(를) 복사할 새 VM 이름 (영문 소문자·숫자·-)`, `${name}-2`);
		if (!to) return;
		await run('clone', () => api.cloneVM(name, to.trim()), `${name} 을(를) ${to.trim()} (으)로 복사했습니다. 장치 연결과 자동 시작은 빼고 복사합니다`);
	}
</script>

<h1 class="page-title" class:chosen>가상 머신</h1>

{#if error}<p class="msg error" role="alert">{error}</p>{/if}
{#if notice}<p class="msg ok" role="status">{notice}</p>{/if}
{#if !real}
	<p class="muted intro">가상 머신은 어레이를 만든 뒤에 쓸 수 있습니다. {#if system.data?.backend === 'mock'}지금 보이는 목록은 예시 데이터입니다.{:else}먼저 <a href="/storage">디스크 화면</a>에서 어레이를 만드세요.{/if}</p>
{:else if !array.data?.cache}
	<p class="caption warn intro">SSD 풀이 없어 VM 디스크가 disk1(HDD)에 놓입니다 — 느리고, 디스크가 쉬지 못합니다. 디스크 화면에서 SSD 풀을 만드는 것을 권장합니다.</p>
{/if}

{#if console_}<VMConsole name={console_} windows={consoleWin} onclose={() => (console_ = '')} />{/if}

<div class="split" class:chosen>
	<nav class="list" aria-label="가상 머신 목록">
		{#each list as v (v.name)}
			<a href="/vms{link('vm', v.name)}" class="item" class:on={current?.name === v.name || q.get('edit') === v.name} aria-current={current?.name === v.name ? 'true' : undefined}>
				<span class="name"><strong>{v.name}</strong><span class="caption muted">{osName(v)} · {v.vcpus}개 · {v.memoryMB ? mem(v.memoryMB) : bytes(v.memBytes)}</span></span>
				<StatusBadge status={stateStatus(v.state)} label={stateLabel[v.state] ?? v.state} />
			</a>
		{:else}
			{#if vms.data}<p class="muted empty">아직 가상 머신이 없습니다.</p>{/if}
		{/each}
		{#if real}
			<div class="tools">
				<a href="/vms?new=1" class="item" class:on={view === 'new'}><Plus /> 새 가상 머신{#if drafting && view !== 'new'}<span class="caption muted">쓰던 내용 있음</span>{/if}</a>
				<a href="/vms?iso=1" class="item" class:on={view === 'iso'}><Disc /> 설치 ISO <span class="caption muted">{isos.length}개</span></a>
			</div>
		{/if}
	</nav>

	<section class="pane">
		<button type="button" class="back" onclick={() => (q.has('iso') && q.has('new') ? show('?new=1', true) : q.has('iso') && q.has('edit') ? show(link('edit', q.get('edit')!), true) : q.has('edit') ? show(link('vm', q.get('edit')!), true) : show('', true))}><ArrowLeft /> {q.has('iso') && (q.has('new') || q.has('edit')) ? 'VM 설정으로 돌아가기' : q.has('edit') ? q.get('edit') : '목록'}</button>

		{#if view === 'vm'}
			{#if current}
				{@const v = current}
				<header class="title">
					<h2>{v.name}</h2>
					<StatusBadge status={stateStatus(v.state)} label={stateLabel[v.state] ?? v.state} />
					{#if v.description}<span class="muted">{v.description}</span>{/if}
				</header>
				{#if v.error}<p class="error">{v.error}</p>{/if}
				{#if real}
					<div class="actions start">
						{#if v.state === 'stopped'}
							<Button variant="primary" disabled={!writable || !!busy} title={!writable ? disabledTitle : undefined} onclick={() => run(v.name, () => api.startVM(v.name), `${v.name} 을(를) 시작했습니다`)}>{busy === v.name ? '시작하는 중…' : '시작'}</Button>
							<Button disabled={!writable || !!busy} onclick={() => show(link('edit', v.name))}>편집</Button>
							<Button disabled={!writable || !!busy} title="지금 상태를 저장해 두고 나중에 되돌립니다" onclick={() => openSnaps(v.name)}>스냅샷</Button>
							<Button disabled={!writable || !!busy} title="같은 디스크와 설정으로 새 VM 을 만듭니다" onclick={() => clone(v.name)}>{busy === 'clone' ? '복사 중…' : '복사'}</Button>
							<Button variant="danger" disabled={!writable || !!busy} onclick={() => ((deleting = v.name), (withDisk = false))}>지우기…</Button>
						{:else}
							{#if v.state === 'paused'}<Button variant="primary" disabled={!writable || !!busy} title="멈춘 데서 이어 갑니다" onclick={() => run(v.name, () => api.startVM(v.name), `${v.name} 을(를) 이어서 실행합니다`)}>계속</Button>{/if}
							<Button variant={v.state === 'paused' ? 'secondary' : 'primary'} onclick={() => (console_ = v.name)}>화면 열기</Button>
							<Button disabled={!writable || !!busy} title="VM 의 전원 버튼을 누른 것과 같습니다" onclick={() => run(v.name, () => api.stopVM(v.name, false), `${v.name} 에 종료 신호를 보냈습니다`)}>종료</Button>
							<Button variant="danger" disabled={!writable || !!busy} title="전원 코드를 뽑은 것과 같습니다" onclick={() => confirm(`${v.name} 을(를) 강제로 끌까요? 저장하지 않은 내용을 잃습니다.`) && run(v.name, () => api.stopVM(v.name, true), `${v.name} 을(를) 강제로 껐습니다`)}>강제 종료</Button>
						{/if}
					</div>
				{/if}
				{#if deleting === v.name}
					<div class="panel" role="dialog" aria-label="VM 지우기">
						<p>가상 머신 <strong>{deleting}</strong> 을(를) 지울까요?</p>
						<label class="check caption"><input type="checkbox" bind:checked={withDisk} /> VM 디스크도 지우기 — 안에 있는 파일을 모두 잃고 되돌릴 수 없습니다</label>
						<div class="actions">
							<Button onclick={() => (deleting = '')}>취소</Button>
							<Button variant="danger" onclick={async () => (await run('delete', () => api.deleteVM(deleting, withDisk), `${deleting} 을(를) 지웠습니다${withDisk ? '' : ' (디스크는 남김)'}`)) && ((deleting = ''), show('', true))}>지우기</Button>
						</div>
					</div>
				{/if}
				{#if snaps?.name === v.name}
					<div class="panel" role="dialog" aria-label="스냅샷">
						<p><strong>{snaps.name}</strong> 스냅샷 — 꺼진 VM 의 디스크와 UEFI·TPM 상태를 저장합니다. SSD 풀(XFS)에서는 바로 만들어지고, 바뀐 부분만 자리를 차지합니다.</p>
						{#if !snaps.list}<p class="muted caption">불러오는 중…</p>
						{:else if !snaps.list.length}<p class="muted caption">아직 스냅샷이 없습니다.</p>
						{:else}
							{#each snaps.list as s (s.id)}
								<div class="snap">
									<span>{when(s.time)}{#if s.label} · {s.label}{/if} <span class="muted caption">({s.diskGB}GB)</span></span>
									<span class="actions">
										<Button disabled={!writable || !!busy} onclick={() => confirm(`${snaps!.name} 을(를) ${when(s.time)} 상태로 되돌릴까요?\n\n그 뒤에 VM 안에서 바뀐 내용은 모두 사라집니다. 필요하면 먼저 지금 상태를 스냅샷으로 남기세요.`) && snapAct(() => api.restoreVMSnapshot(snaps!.name, s.id), `${when(s.time)} 상태로 되돌렸습니다`)}>되돌리기</Button>
										<Button variant="danger" disabled={!writable || !!busy} onclick={() => confirm('이 스냅샷을 지울까요? 되돌릴 수 없습니다.') && snapAct(() => api.deleteVMSnapshot(snaps!.name, s.id), '스냅샷을 지웠습니다')}>지우기</Button>
									</span>
								</div>
							{/each}
						{/if}
						<div class="actions">
							<input bind:value={snaps.label} placeholder="메모 (선택, 예: 업데이트 전)" maxlength="100" aria-label="스냅샷 메모" />
							<Button variant="primary" disabled={!writable || !!busy} onclick={() => snapAct(() => api.takeVMSnapshot(snaps!.name, snaps!.label), '스냅샷을 만들었습니다')}>{busy === 'snap' ? '만드는 중…' : '지금 상태 저장'}</Button>
							<Button onclick={() => (snaps = null)}>닫기</Button>
						</div>
					</div>
				{/if}
				<VMPicture os={v.os.toLowerCase().includes('windows') ? 'windows' : 'linux'} title={osName(v)} src={live === v.name ? shot : ''} note={v.state === 'running' ? '' : (stateLabel[v.state] ?? v.state)} specs={specs(v)} wide onopen={real && v.state !== 'stopped' ? () => (console_ = v.name) : undefined} />
			{:else if vms.data}
				<div class="none">
					<p class="muted">{q.has('vm') ? `${q.get('vm')} 은(는) 목록에 없습니다.` : 'NAS 안에서 Windows 나 Linux 를 PC 처럼 쓸 수 있습니다.'}</p>
					{#if real && !list.length}<Button variant="primary" onclick={() => show('?new=1')}><Plus /> 새 가상 머신</Button>{/if}
				</div>
			{/if}
		{/if}

		{#if real}
			{#if drafting}
				<div hidden={view !== 'new'}>
					<header class="title"><h2>새 가상 머신</h2></header>
					<VMForm {isos} {lans} {writable} {totalGB} busy={!!busy} onsave={save} oncancel={cancelForm} onaddiso={() => show('?new=1&iso=1')} onerror={(m) => (error = m)} />
				</div>
			{/if}
			{#if editing}
				{#key editing.name}
					<div hidden={view !== 'edit'}>
						<header class="title"><h2>{editing.name} 편집</h2></header>
						<VMForm {editing} {isos} {lans} {writable} {totalGB} busy={!!busy} onsave={save} oncancel={cancelForm} onaddiso={() => show(`${link('edit', editing!.name)}&iso=1`)} onerror={(m) => (error = m)} />
					</div>
				{/key}
			{:else if view === 'edit' && vms.data}
				<p class="muted">{list.some((v) => v.name === q.get('edit')) ? 'VM 을 끈 뒤에 편집할 수 있습니다.' : '목록에 없는 VM 입니다.'}</p>
			{/if}
			{#if view === 'iso'}
				<header class="title"><h2>설치 ISO</h2></header>
				<div class="form">
					{#if isos.length}
						<ul class="isos">
							{#each isos as i (i)}
								<li>
									<span class="iso">
										<span>{i.name}</span>
										{#if i.link}<span class="caption muted mono" title={i.link}>{i.missing ? '⚠ 파일이 없습니다: ' : ''}{i.link}</span>
										{:else}<span class="caption muted">{bytes(i.size)}</span>{/if}
									</span>
									{#if i.link}
										<Button disabled={!writable} onclick={() => confirm(`${i.name} 을(를) 목록에서 뺄까요? 원래 파일(${i.link})은 그대로 남습니다.`) && api.deleteISO(i.name).then(loadISOs, (e) => (error = message(e)))}>목록에서 빼기</Button>
									{:else}
										<Button disabled={!writable} onclick={() => confirm(`${i.name} 을(를) 지울까요?`) && api.deleteISO(i.name).then(loadISOs, (e) => (error = message(e)))}>지우기</Button>
									{/if}
								</li>
							{/each}
						</ul>
					{:else}
						<p class="muted">운영체제를 설치할 ISO 파일을 올리거나, NAS 에 이미 있는 파일을 고르세요.</p>
					{/if}
					<p class="caption muted">Windows 를 빠르게 쓰려면 VM 을 만들기 전에 virtio-win ISO 도 넣으세요. 설치에 필요한 드라이버는 거기서 자동으로 꺼내 씁니다.</p>
					{#if upload}
						<div><span class="caption">{upload.name} 올리는 중 {upload.pct}%</span><UsageBar value={upload.pct} /></div>
						<div class="actions"><Button onclick={() => upload?.xhr.abort()}>멈추기</Button></div>
					{:else}
						<div class="actions"><label class="file" class:off={!writable}><input type="file" accept=".iso" disabled={!writable} onchange={uploadISO} />ISO 올리기…</label><Button disabled={!writable} title={!writable ? disabledTitle : undefined} onclick={() => (picking = true)}>NAS 에 있는 파일 사용…</Button></div>
					{/if}
				</div>
			{/if}
		{/if}
	</section>
</div>

{#if picking}<ISOPicker onpicked={picked} onclose={() => (picking = false)} />{/if}

<style>
	.snap {
		display: flex;
		justify-content: space-between;
		align-items: center;
		gap: var(--sp-2);
		padding: var(--sp-1) 0;
		border-top: 1px solid var(--border);
	}

	.page-title {
		font-size: var(--fs-page-title);
		font-weight: var(--fw-semibold);
		margin-bottom: var(--sp-4);
	}

	.intro,
	.msg {
		margin-bottom: var(--sp-3);
	}

	.split {
		display: grid;
		grid-template-columns: minmax(14rem, 18rem) minmax(0, 1fr);
		background: var(--surface);
		border: 1px solid var(--border);
		border-radius: var(--r-card);
	}

	.list {
		display: grid;
		align-content: start;
		gap: var(--sp-1);
		padding: var(--sp-3);
		border-right: 1px solid var(--border);
	}

	.item {
		display: flex;
		align-items: center;
		gap: var(--sp-2);
		min-height: 44px;
		padding: var(--sp-1) var(--sp-3);
		border-radius: var(--r-control);
	}

	.item:hover,
	.item.on {
		background: var(--surface-2);
	}

	.item .name {
		display: grid;
		flex: 1;
		min-width: 0;
		overflow-wrap: anywhere;
	}

	.item > .caption {
		margin-left: auto;
	}

	.empty {
		padding: var(--sp-2) var(--sp-3);
	}

	.tools {
		display: grid;
		margin-top: var(--sp-2);
		padding-top: var(--sp-2);
		border-top: 1px solid var(--border);
	}

	/* The form and the picture lay themselves out by this width. */
	.pane {
		container: pane / inline-size;
		display: grid;
		align-content: start;
		gap: var(--sp-4);
		min-width: 0;
		padding: var(--sp-4);
	}

	.title {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--sp-1) var(--sp-3);
	}

	.title h2 {
		font-size: var(--fs-page-title);
		font-weight: var(--fw-semibold);
	}

	.pane > div > .title {
		margin-bottom: var(--sp-4);
	}

	.none {
		display: grid;
		justify-items: center;
		gap: var(--sp-3);
		padding: var(--sp-8) 0;
		text-align: center;
	}

	.back {
		display: none;
		align-items: center;
		gap: var(--sp-2);
		min-height: 44px;
		padding: 0;
		border: 0;
		background: none;
		color: var(--text-muted);
		cursor: pointer;
	}

	@media (max-width: 760px) {
		.split {
			grid-template-columns: minmax(0, 1fr);
		}

		/* The space is for what was chosen. */
		.page-title.chosen,
		.split.chosen > .list,
		.split:not(.chosen) > .pane {
			display: none;
		}

		.list {
			border-right: 0;
		}

		.split:not(.chosen) .item.on {
			background: none;
		}

		.back {
			display: flex;
		}

		.pane {
			gap: var(--sp-3);
			padding: var(--sp-2) var(--sp-3) var(--sp-3);
		}

		.pane .actions > :global(.btn) {
			flex: 1 1 auto;
			height: 44px;
		}
	}

	.msg {
		margin-bottom: var(--sp-3);
	}

	.msg {
		padding: var(--sp-2) var(--sp-3);
		border: 1px solid currentColor;
		border-radius: var(--r-control);
	}

	.form,
	.form label:not(.check, .file) {
		display: grid;
		grid-template-columns: minmax(0, 1fr);
		gap: var(--sp-1);
	}

	.form {
		gap: var(--sp-3);
	}







	.check {
		display: flex;
		gap: var(--sp-2);
		align-items: flex-start;
	}

	.actions {
		display: flex;
		flex-wrap: wrap;
		justify-content: flex-end;
		gap: var(--sp-2);
	}

	.actions.start {
		justify-content: flex-start;
	}

	.panel {
		display: grid;
		gap: var(--sp-2);
		padding: var(--sp-3);
		border: 1px solid var(--border);
		border-radius: var(--r-control);
	}

	.isos {
		list-style: none;
		margin: 0;
		padding: 0;
		display: grid;
		gap: var(--sp-2);
	}

	.iso {
		display: grid;
		min-width: 0;
	}

	.mono {
		font-family: Consolas, 'Cascadia Mono', Menlo, ui-monospace, monospace;
		overflow-wrap: anywhere;
	}

	.isos li {
		display: flex;
		justify-content: space-between;
		align-items: center;
		gap: var(--sp-2);
		overflow-wrap: anywhere;
	}

	.file {
		position: relative;
		padding: var(--sp-1) var(--sp-3);
		border: 1px solid var(--border);
		border-radius: var(--r-control);
		background: var(--surface-2);
		font-weight: var(--fw-semibold);
		cursor: pointer;
	}

	.file input {
		position: absolute;
		inset: 0;
		opacity: 0;
		cursor: pointer;
	}

	.off {
		opacity: 0.5;
	}

	.caption {
		font-size: var(--fs-caption);
	}

	.warn {
		color: var(--warn);
	}

	.error {
		color: var(--danger);
	}

	.ok {
		color: var(--ok);
	}
</style>
