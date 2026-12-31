<script lang="ts">
	// Docker apps — docs/ko/design-docker.md. One table row per app; the
	// app's icon opens its menu.
	import { api, type App, type DockerSpace } from '#lib/api.ts';
	import { useApps, useArray, useSystem } from '#lib/live.svelte.ts';
	import { ago, bytes } from '#lib/format.ts';
	import { otherPorts } from '#lib/ports.ts';
	import { firstDesc, loadSort, saveSort, sortApps, sortLabels, type SortKey } from '#lib/appsort.ts';
	import Button from '#lib/ui/Button.svelte';
	import Dialog from '#lib/ui/Dialog.svelte';
	import Switch from '#lib/ui/Switch.svelte';
	import UsageBar from '#lib/ui/UsageBar.svelte';
	import AppIcon from '#lib/components/docker/AppIcon.svelte';
	import AppTerminal from '#lib/components/docker/AppTerminal.svelte';
	import DockerNav from '#lib/components/docker/DockerNav.svelte';
	import { goto } from '$app/navigation';
	import ArrowDown from '@lucide/svelte/icons/arrow-down';
	import ArrowUp from '@lucide/svelte/icons/arrow-up';
	import Plus from '@lucide/svelte/icons/plus';
	import ExternalLink from '@lucide/svelte/icons/external-link';
	import Terminal from '@lucide/svelte/icons/terminal';
	import FileText from '@lucide/svelte/icons/file-text';
	import Play from '@lucide/svelte/icons/play';
	import Square from '@lucide/svelte/icons/square';
	import Pause from '@lucide/svelte/icons/pause';
	import RotateCw from '@lucide/svelte/icons/rotate-cw';
	import Pencil from '@lucide/svelte/icons/pencil';
	import Trash from '@lucide/svelte/icons/trash-2';
	import History from '@lucide/svelte/icons/history';
	import Download from '@lucide/svelte/icons/download';
	import CloudDownload from '@lucide/svelte/icons/cloud-download';

	const apps = useApps();
	const system = useSystem();
	const array = useArray();
	let list = $derived(apps.data ?? []);
	let real = $derived(system.data?.backend === 'snapraid');
	let can = $derived(real && !!system.data?.writable);
	let off = $state(false); // Docker is switched off
	let space = $state<DockerSpace | null>(null);
	$effect(() => {
		if (!real) return;
		api.dockerSpace().then((s) => (space = s), () => {});
		api.appSettings().then((s) => (off = !s.enabled), () => {});
	});

	let error = $state('');
	let notice = $state('');
	// Work that goes on after the request: when none of the apps is busy any
	// more, the notice says it is done instead of "…하는 중".
	let pending = $state<{ names: string[]; done: string } | null>(null);
	async function run(fn: () => Promise<unknown>, done = '', after: typeof pending = null) {
		error = notice = '';
		pending = null;
		try {
			await fn();
			notice = done;
			await useApps.refresh();
			pending = after;
		} catch (e) {
			error = e instanceof Error ? e.message : String(e);
		}
	}
	$effect(() => {
		if (!pending) return;
		const mine = list.filter((a) => pending!.names.includes(a.name));
		if (mine.some((a) => a.op)) return;
		const failed = mine.filter((a) => a.error).map((a) => a.name);
		notice = failed.length ? '' : pending.done;
		if (failed.length && mine.length > 1) error = `${mine.length}개 중 ${failed.length}개는 하지 못했습니다: ${failed.join(', ')}. 이유는 그 앱 아래에 있습니다`; // one app: shown there
		pending = null;
	});
	const each = (l: App[], fn: (name: string) => Promise<unknown>, doing: string, done: string) =>
		run(() => Promise.all(l.map((a) => fn(a.name))), doing, { names: l.map((a) => a.name), done });

	const isOn = (a: App) => a.state === 'running' || a.state === 'partial';
	const stateLabel: Record<App['state'], string> = { running: '실행 중', paused: '일시 정지', stopped: '정지', partial: '일부만 실행 중', starting: '작업 중', error: '오류' };
	const opLabel: Record<string, string> = {
		restore: '되돌리는 중', install: '설치 중', update: '업데이트 중', start: '시작 중', stop: '정지 중', pause: '일시 정지 중', unpause: '계속하는 중', restart: '다시 시작 중', remove: '지우는 중', backup: '백업 중'
	};
	const stageLabel = { pull: '받는 중', wait: '연결된 앱 기다리는 중', start: '다시 시작 중', check: '확인 중', undo: '되돌리는 중' };
	// The updates of this run, also when it was started elsewhere or before
	// the page was opened.
	let updating = $derived(list.some((a) => a.op === 'update'));
	let batch = $derived(updating ? list.filter((a) => a.update) : []);
	let batchDone = $derived(batch.filter((a) => a.update!.state === 'done').length);
	let batchFailed = $derived(batch.filter((a) => a.update!.state === 'failed').map((a) => a.name));
	$effect(() => {
		if (!updating) return;
		const t = setInterval(() => document.hidden || useApps.refresh(), 1500);
		return () => clearInterval(t);
	});
	const web = (a: App) => `${a.webTls ? 'https' : 'http'}://${a.address || location.hostname}:${a.webPort}${a.webPath ?? ''}`;
	const healthLabel = { healthy: '정상', unhealthy: '이상 있음', starting: '확인 중' };

	let on = $derived(list.filter(isOn));
	let stopped = $derived(list.filter((a) => !isOn(a) && !a.op && a.state !== 'paused'));
	let outdated = $derived(list.filter((a) => a.updateAvailable));
	let sum = (f: (a: App) => number) => on.reduce((n, a) => n + f(a), 0);
	let memTotal = $derived(system.data?.memTotalBytes ?? 0);

	let checking = $state(false);
	async function check() {
		checking = true;
		await run(async () => {
			const r = await api.checkAppUpdates();
			if (r.error) throw new Error(`일부 앱은 확인하지 못했습니다: ${r.error}`);
		});
		checking = false;
		if (!error) notice = outdated.length ? `업데이트가 있는 앱 ${outdated.length}개` : '모든 앱이 최신입니다';
	}

	let menu = $state('');
	// The order. CPU and memory change every few seconds: while the pointer is
	// on the table or a menu is open the rows stay put, so that a click does not
	// land on another app.
	let sort = $state(loadSort());
	let over = $state(false);
	let held: string[] = [];
	let rows = $derived.by(() => {
		const sorted = sortApps(list, sort);
		if ((over || menu) && held.length === sorted.length && sorted.every((a) => held.includes(a.name))) {
			return held.map((n) => sorted.find((a) => a.name === n)!);
		}
		held = sorted.map((a) => a.name);
		return sorted;
	});
	function setSort(key: SortKey, desc = firstDesc(key)) {
		held = []; // a new choice applies at once
		sort = { key, desc };
		saveSort(sort);
	}
	const sortBy = (key: SortKey) => setSort(key, sort.key === key ? !sort.desc : firstDesc(key));
	const ariaSort = (...keys: SortKey[]) => (keys.includes(sort.key) ? (sort.desc ? 'descending' : 'ascending') : undefined);

	let terminal = $state('');
	let logs = $state<{ name: string; text: string } | null>(null);
	async function showLogs(name: string) {
		logs = { name, text: '불러오는 중…' };
		const text = await api.appLogs(name, 300).then((r) => r.log || '아직 로그가 없습니다.', (e) => (e instanceof Error ? e.message : String(e)));
		if (logs?.name === name) logs = { name, text };
	}
	// Restoring an app's folder from a backup.
	let restoring = $state<{ name: string; list: string[] | null; at: string; sure: boolean } | null>(null);
	async function openRestore(name: string) {
		restoring = { name, list: null, at: '', sure: false };
		try {
			const list = await api.appBackups(name);
			if (restoring?.name === name) restoring = { ...restoring, list, at: list[0] ?? '' };
		} catch (e) {
			restoring = null;
			error = e instanceof Error ? e.message : String(e);
		}
	}
	async function restore() {
		const r = restoring!;
		restoring = null;
		await run(() => api.restoreApp(r.name, r.at), `${r.name} 앱 폴더를 되돌리는 중입니다`, { names: [r.name], done: `${r.name} 앱 폴더를 되돌렸습니다` });
	}
	const when = (at: string) => new Date(at).toLocaleString('ko-KR', { dateStyle: 'medium', timeStyle: 'short' });
	let deleting = $state('');
	let removeData = $state(false);
	function remove() {
		const name = deleting;
		deleting = '';
		run(() => api.deleteApp(name, removeData), `${name} 앱을 지우는 중입니다`, { names: [name], done: `${name} 앱을 지웠습니다` });
	}
</script>

<svelte:window
	onclick={(e) => {
		if (!(e.target as Element).closest?.('[data-appmenu]')) menu = '';
	}}
	onkeydown={(e) => {
		if (e.key === 'Escape') menu = '';
	}}
/>

<h1 class="visually-hidden">Docker</h1>
<DockerNav>
	{#if real}
		<Button disabled={!can || checking || !on.length} onclick={check}>{checking ? '확인 중…' : '업데이트 확인'}</Button>
		<Button variant="primary" onclick={() => goto('/apps/store')}><Plus /> 앱 추가</Button>
	{/if}
</DockerNav>

{#if error}<p class="msg error" role="alert">{error}</p>{/if}
{#if notice}<p class="msg ok" role="status">{notice}</p>{/if}
{#if !real}
	<p class="msg muted">앱은 어레이를 만든 뒤에 쓸 수 있습니다. {#if system.data?.backend === 'mock'}지금 보이는 목록은 예시입니다.{:else}먼저 <a class="link" href="/storage">디스크 화면</a>에서 어레이를 만드세요.{/if}</p>
{:else if off}
	<p class="msg warn">Docker 가 꺼져 있어 앱이 모두 멈춰 있습니다. <a class="link" href="/apps/settings">Docker 설정</a>에서 켤 수 있습니다.</p>
{:else if array.data && !array.data.cache}
	<p class="msg warn">SSD 풀이 없어 앱이 하드디스크를 계속 깨웁니다. <a class="link" href="/storage">디스크 화면</a>에서 SSD 풀을 만드는 것이 좋습니다.</p>
{/if}

<div class="stats">
	<div><span>실행 중</span><strong>{on.length} <small>/ {list.length}</small></strong></div>
	<div><span>CPU</span><strong>{sum((a) => a.cpuPercent).toFixed(1)}%</strong></div>
	<div><span>메모리</span><strong>{bytes(sum((a) => a.memBytes))} {#if memTotal}<small>/ {bytes(memTotal)}</small>{/if}</strong></div>
	<div><span>앱 저장 공간</span><strong>{space ? bytes(space.images + space.appData + space.logs) : '—'}</strong></div>
	<div><span>업데이트</span><strong>{list.some((a) => a.updateChecked || a.updateAvailable) ? `${outdated.length}개` : '—'}</strong></div>
</div>

{#if batch.length > 1}
	<div class="box batch">
		<UsageBar label="앱 업데이트" value={batch.reduce((n, a) => n + a.update!.percent, 0) / batch.length} detail={`${batch.length}개 중 ${batchDone}개 완료`} warnAt={101} dangerAt={101} />
		{#if batchFailed.length}<p class="danger">실패: {batchFailed.join(', ')}</p>{/if}
	</div>
{/if}
{#snippet head(key: SortKey, label: string)}
	<button type="button" class="sort" title={`${sortLabels[key]} 순으로 정렬`} onclick={() => sortBy(key)}>{label}{#if sort.key === key}{#if sort.desc}<ArrowDown />{:else}<ArrowUp />{/if}{/if}</button>
{/snippet}
{#if list.length}
	<div class="order">
		<label><span>정렬</span>
			<select value={sort.key} onchange={(e) => setSort(e.currentTarget.value as SortKey)}>
				{#each Object.entries(sortLabels) as [key, label] (key)}<option value={key}>{label}</option>{/each}
			</select>
		</label>
		<Button title="정렬 방향 바꾸기" onclick={() => sortBy(sort.key)}>{#if sort.desc}<ArrowDown /> 내림차순{:else}<ArrowUp /> 오름차순{/if}</Button>
	</div>
	<div class="box">
		<table onpointerenter={(e) => (over = e.pointerType === 'mouse')} onpointerleave={() => (over = false)}>
			<caption class="visually-hidden">앱 목록</caption>
			<thead>
				<tr>
					<th scope="col" aria-sort={ariaSort('name', 'state')}>{@render head('name', '앱')}</th><th scope="col" class="c-ver" aria-sort={ariaSort('update')}>{@render head('update', '버전')}</th><th scope="col" class="c-port" aria-sort={ariaSort('port')}>{@render head('port', '접속 포트')}</th><th scope="col" class="c-dir">폴더 (앱 → NAS)</th>
					<th scope="col" class="c-use" aria-sort={ariaSort('cpu', 'mem')}>{@render head('cpu', 'CPU')} · {@render head('mem', '메모리')}</th><th scope="col" class="c-auto" aria-sort={ariaSort('auto')}>{@render head('auto', '자동 시작')}</th><th scope="col" class="c-up" aria-sort={ariaSort('up')}>{@render head('up', '켜진 시간')}</th>
				</tr>
			</thead>
			<tbody>
				{#each rows as a, i (a.name)}
					<tr>
						<td>
							<div class="app" data-appmenu={menu === a.name || undefined}>
								<button type="button" class="id" aria-haspopup="menu" aria-expanded={menu === a.name} disabled={!real} onclick={(e) => { e.stopPropagation(); menu = menu === a.name ? '' : a.name; }}>
									<AppIcon image={a.image} name={a.name} />
									<span>
										<strong>{a.name}</strong>
										<small class={a.op ? 'warn' : isOn(a) ? 'ok' : a.error ? 'danger' : 'muted'}>{a.op ? opLabel[a.op] : stateLabel[a.state]}{(a.services ?? 0) > 1 ? ` (${a.running}/${a.services})` : ''}{#if a.health && isOn(a)}<span class={a.health === 'healthy' ? 'ok' : a.health === 'unhealthy' ? 'danger' : 'warn'} title="앱이 스스로 하는 상태 검사(healthcheck)"> · {healthLabel[a.health]}</span>{/if}</small>
										{#if a.trouble && !a.op}<small class="danger" title={a.trouble}>⚠ {a.trouble.replace(/^앱 [^:]+: /, '').split('.')[0]}</small>{/if}
									</span>
								</button>
								{#if menu === a.name}
									<div class="menu" class:up={i > 3 && i >= rows.length - 3} role="menu" tabindex="-1" onclick={() => (menu = '')} onkeydown={() => {}}>
										{#if isOn(a)}
											{#if a.webPort}<a role="menuitem" href={web(a)} target="_blank" rel="noopener"><ExternalLink /> 열기</a>{/if}
											<button type="button" role="menuitem" disabled={!can} onclick={() => (terminal = a.name)}><Terminal /> 터미널</button>
										{/if}
										<button type="button" role="menuitem" onclick={() => showLogs(a.name)}><FileText /> 로그</button>
										<hr />
										{#if isOn(a)}
											<button type="button" role="menuitem" disabled={!can || !!a.op} onclick={() => run(() => api.stopApp(a.name))}><Square /> 정지</button>
											<button type="button" role="menuitem" disabled={!can || !!a.op} onclick={() => run(() => api.restartApp(a.name))}><RotateCw /> 다시 시작</button>
											<button type="button" role="menuitem" disabled={!can || !!a.op} title="메모리에 둔 채 멈춥니다. 계속하면 하던 데서 이어 갑니다" onclick={() => run(() => api.pauseApp(a.name))}><Pause /> 일시 정지</button>
										{:else if a.state === 'paused'}
											<button type="button" role="menuitem" disabled={!can || !!a.op} onclick={() => run(() => api.resumeApp(a.name))}><Play /> 계속</button>
											<button type="button" role="menuitem" disabled={!can || !!a.op} onclick={() => run(() => api.stopApp(a.name))}><Square /> 정지</button>
										{:else}
											<button type="button" role="menuitem" disabled={!can || !!a.op || off} onclick={() => run(() => api.startApp(a.name))}><Play /> 시작</button>
										{/if}
										<hr />
										<button type="button" role="menuitem" disabled={!can || !!a.op} onclick={() => goto(`/apps/new?edit=${a.name}`)}><Pencil /> 편집</button>
										<button type="button" role="menuitem" disabled={!can || !!a.op || off} title="새 이미지가 있으면 받아서 앱을 다시 만듭니다. 설정과 데이터는 그대로입니다. 멈춰 둔 앱은 켜집니다" onclick={() => run(() => api.updateAppImages(a.name), `${a.name}: 새 이미지를 받는 중입니다. 새 것이 있으면 앱이 잠깐 다시 시작됩니다`, { names: [a.name], done: `${a.name}: 최신 이미지로 실행 중입니다` })}><CloudDownload /> 새 이미지 받기</button>
										<button type="button" role="menuitem" disabled={!can} title="새 버전을 찾으면 바로 적용합니다 (Docker 설정의 새 버전 확인 일정)" onclick={() => run(() => api.setAppAutoUpdate(a.name, !a.autoUpdate), a.autoUpdate ? `${a.name}: 자동 업데이트 끔` : `${a.name}: 자동 업데이트 켬`)}><Download /> 자동 업데이트 {a.autoUpdate ? '끄기' : '켜기'}</button>
										<button type="button" role="menuitem" disabled={!can || !!a.op} onclick={() => openRestore(a.name)}><History /> 백업에서 되돌리기…</button>
										<button type="button" role="menuitem" class="danger" disabled={!can || !!a.op} onclick={() => ((deleting = a.name), (removeData = false))}><Trash /> 지우기</button>
									</div>
								{/if}
							</div>
							{#if a.error}<p class="danger why">{a.error.split('\n').at(-1)}</p>{/if}
						</td>
						<td class="c-ver">
							{#if a.op === 'update' && a.update}
								<div class="progress"><UsageBar label={stageLabel[a.update.stage ?? 'pull']} value={a.update.percent} warnAt={101} dangerAt={101} /></div>
								{#if a.update.stage === 'pull' && a.update.bytes}<small class="muted">{bytes(a.update.bytes)} 받음</small>{/if}
							{:else if a.updateAvailable}
								<button type="button" class="update" disabled={!can || !!a.op} title="새 버전을 받습니다. 시작되지 않으면 이전 버전으로 되돌립니다" onclick={() => run(() => api.updateAppImages(a.name), `${a.name} 앱을 업데이트하는 중입니다`, { names: [a.name], done: `${a.name} 앱을 업데이트했습니다` })}>업데이트 적용</button>
							{:else if a.updateChecked}<span class="ok">최신</span>
							{:else}<span class="muted" title="위의 업데이트 확인을 누르면 새 버전이 있는지 알아봅니다">확인 안 함</span>{/if}
							<small class="muted">{a.image.replace(/^(lscr\.io|docker\.io)\//, '').replace(/:latest$/, '')}</small>
						</td>
						<td class="c-port">
							{#if a.webPort || a.ports?.length}
								{#if a.webPort && isOn(a)}<a class="link" href={web(a)} target="_blank" rel="noopener">{a.webPort}</a>{:else}{a.webPort || a.ports![0]}{/if}
								{#each otherPorts(a, list) as p (p.from)}
									<small class="muted">{#if p.app?.webPort === p.from && isOn(p.app)}<a class="link" href={web(p.app)} target="_blank" rel="noopener">{p.from}</a>{:else}{p.from}{p.to > p.from ? `–${p.to}` : ''}{/if}{p.app ? ` ${p.app.name}` : ''}</small>
								{/each}
								{@const where = a.host ? 'NAS 네트워크' : a.address ? a.address : a.via?.length ? `${a.via.join(', ')} 를 거침` : ''}
								{#if where}<small class="muted">{where}</small>{/if}
							{:else}<span class="muted">—</span>{/if}
						</td>
						<td class="c-dir">
							{#each (a.folders ?? []).slice(0, 3) as f (f.app + "\u0000" + f.nas)}
								<div class="dir" title={`${f.app} → ${f.nas || '앱 폴더'}`}><span class="muted">{f.app}</span> → {f.nas || '앱 폴더'}</div>
							{:else}<span class="muted">—</span>{/each}
							{#if (a.folders?.length ?? 0) > 3}<small class="muted">외 {a.folders!.length - 3}개</small>{/if}
						</td>
						<td class="c-use">
							{#if isOn(a)}
								<div class="use"><span>CPU {a.cpuPercent.toFixed(1)}%</span><i><b style:width="{Math.min(a.cpuPercent, 100)}%"></b></i></div>
								<div class="use"><span>메모리 {bytes(a.memBytes)}</span><i><b style:width="{memTotal ? Math.min((a.memBytes / memTotal) * 100, 100) : 0}%"></b></i></div>
							{:else}<span class="muted">—</span>{/if}
						</td>
						<td class="c-auto">
							<Switch checked={!!a.autostart} label={`${a.name} 자동 시작`} title="NAS 를 켤 때 이 앱도 켭니다" disabled={!can} onclick={() => run(() => api.setAppAutostart(a.name, !a.autostart))} />
						</td>
						<td class="c-up">{isOn(a) && a.startedAt ? ago(a.startedAt).replace(' 전', '') : '—'}</td>
					</tr>
				{/each}
			</tbody>
		</table>
	</div>
	{#if real}
		<div class="foot">
			<Button disabled={!can || off || !stopped.length} onclick={() => each(stopped, api.startApp, '앱을 모두 시작하는 중입니다', '앱을 모두 시작했습니다')}>모두 시작</Button>
			<Button disabled={!can || !on.length} onclick={() => each(on, api.stopApp, '앱을 모두 정지하는 중입니다', '앱을 모두 정지했습니다')}>모두 정지</Button>
			<Button disabled={!can || !outdated.length} onclick={() => each(outdated, api.updateAppImages, '앱을 모두 업데이트하는 중입니다', '앱을 모두 업데이트했습니다')}>모두 업데이트</Button>
			<Button disabled={!can} title="앱을 잠깐 멈추고 앱 설정을 디스크로 복사합니다" onclick={() => run(api.backupApps, '백업을 시작했습니다. 진행 상황은 화면 아래에 나옵니다')}>지금 백업</Button>
		</div>
	{/if}
{:else if real && apps.data}
	<div class="box empty">
		<p>아직 앱이 없습니다. 앱 스토어에서 골라 설치해 보세요.</p>
		<Button onclick={() => goto('/apps/store')}>앱 스토어 열기</Button>
	</div>
{/if}

{#if terminal}<AppTerminal name={terminal} onclose={() => (terminal = '')} />{/if}
{#if logs}
	<Dialog title={`${logs.name} 로그`} wide onclose={() => (logs = null)}>
		<pre>{logs.text}</pre>
		{#snippet actions()}
			<Button onclick={() => showLogs(logs!.name)}>새로 고침</Button>
			<Button onclick={() => (logs = null)}>닫기</Button>
		{/snippet}
	</Dialog>
{/if}
{#if restoring}
	<Dialog title={`${restoring.name} 앱 폴더 되돌리기`} onclose={() => (restoring = null)}>
		{#if !restoring.list}<p class="muted">백업을 찾는 중…</p>
		{:else if !restoring.list.length}<p>이 앱의 백업이 없습니다. Docker 설정의 자동 백업이나 "지금 백업" 으로 만들 수 있습니다.</p>
		{:else}
			<p>앱을 멈추고 앱 폴더(설정과 데이터)를 고른 백업 때로 되돌립니다. 지금 폴더는 지우지 않고 <code>{restoring.name}{'.before-restore'}</code> 로 옮겨 두며, 다음에 되돌릴 때 바뀝니다.</p>
			<label class="f"><span>백업</span>
				<select bind:value={restoring.at}>{#each restoring.list as at (at)}<option value={at}>{when(at)}</option>{/each}</select>
			</label>
			<label class="check"><input type="checkbox" bind:checked={restoring.sure} /> 그 뒤에 바뀐 앱 설정과 데이터는 이 앱에서 빠집니다</label>
		{/if}
		{#snippet actions()}
			<Button onclick={() => (restoring = null)}>취소</Button>
			<Button variant="primary" disabled={!restoring?.sure || !restoring?.at} onclick={restore}>되돌리기</Button>
		{/snippet}
	</Dialog>
{/if}
{#if deleting}
	<Dialog title={`${deleting} 앱 지우기`} onclose={() => (deleting = '')}>
		<p>앱을 지웁니다. 앱 폴더(설정과 그 안의 파일)는 남겨 두므로, 같은 이름으로 다시 설치하면 이어서 쓸 수 있습니다.</p>
		<label class="check"><input type="checkbox" bind:checked={removeData} /> 앱 폴더도 지우기. 설정과 그 안의 파일이 사라지고 되돌릴 수 없습니다</label>
		{#snippet actions()}
			<Button onclick={() => (deleting = '')}>취소</Button>
			<Button variant="danger" onclick={remove}>지우기</Button>
		{/snippet}
	</Dialog>
{/if}

<style>
	small {
		display: block;
		font-size: var(--fs-caption);
	}

	.ok {
		color: var(--ok);
	}

	.warn {
		color: var(--warn);
	}

	.danger,
	.error {
		color: var(--danger);
	}

	.msg {
		margin-bottom: var(--sp-3);
		white-space: pre-line;
	}

	.link {
		text-decoration: underline;
		text-underline-offset: 3px;
	}

	.stats {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(9.5rem, 1fr));
		gap: var(--sp-3);
		margin-bottom: var(--sp-4);
	}

	.stats > div,
	.box {
		border: 1px solid var(--border);
		border-radius: var(--r-card);
		background: var(--surface);
	}

	.stats > div {
		display: grid;
		padding: var(--sp-3) var(--sp-4);
	}

	.stats span {
		color: var(--text-muted);
		font-size: var(--fs-caption);
	}

	.stats strong {
		font-size: var(--fs-page-title);
		font-weight: var(--fw-semibold);
	}

	.stats small {
		display: inline;
		color: var(--text-muted);
		font-size: var(--fs-body);
		font-weight: var(--fw-regular);
	}

	.box {
		container-type: inline-size;
	}

	.batch {
		margin-bottom: var(--sp-4);
		padding: var(--sp-3) var(--sp-4);
	}

	.progress + small,
	.batch p {
		margin-top: var(--sp-1);
	}

	.progress {
		min-width: 8rem;
		max-width: 16rem;
		font-size: var(--fs-caption);
	}

	.empty {
		display: grid;
		justify-items: center;
		gap: var(--sp-3);
		padding: var(--sp-8);
	}

	table {
		width: 100%;
		border-collapse: collapse;
	}

	th {
		padding: var(--sp-2) var(--sp-4);
		background: var(--surface-2);
		color: var(--text-muted);
		font-size: var(--fs-caption);
		font-weight: var(--fw-semibold);
		text-align: left;
		white-space: nowrap;
	}

	.sort {
		display: inline-flex;
		align-items: center;
		gap: var(--sp-1);
		padding: 0;
		border: 0;
		background: none;
		color: inherit;
		font: inherit;
		cursor: pointer;
	}

	.sort:hover {
		color: var(--text);
	}

	th[aria-sort] .sort:has(:global(svg)) {
		color: var(--text);
	}

	.sort :global(svg) {
		width: 0.875rem;
		height: 0.875rem;
	}

	.order {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: flex-end;
		gap: var(--sp-2);
		margin-bottom: var(--sp-2);
	}

	.order label {
		display: flex;
		align-items: center;
		gap: var(--sp-2);
	}

	.order select {
		height: var(--control-h);
		padding: 0 var(--sp-2);
		border: 1px solid var(--border);
		border-radius: var(--r-control);
		background: var(--surface);
		color: var(--text);
	}

	.order span {
		color: var(--text-muted);
		font-size: var(--fs-caption);
	}

	th:first-child {
		border-top-left-radius: var(--r-card);
	}

	th:last-child {
		border-top-right-radius: var(--r-card);
	}

	td {
		padding: var(--sp-3) var(--sp-4);
		border-top: 1px solid var(--border);
	}

	.app {
		position: relative;
	}

	.id {
		display: flex;
		align-items: center;
		gap: var(--sp-3);
		padding: 0;
		border: 0;
		border-radius: var(--r-control);
		background: none;
		text-align: left;
		cursor: pointer;
	}

	.id:hover:not(:disabled) strong {
		text-decoration: underline;
		text-underline-offset: 3px;
	}

	.id strong {
		display: block;
		font-size: var(--fs-card-title);
		font-weight: var(--fw-semibold);
		overflow-wrap: anywhere;
	}

	.why {
		margin-top: var(--sp-1);
		font-size: var(--fs-caption);
		overflow-wrap: anywhere;
	}

	.menu {
		position: absolute;
		z-index: 5;
		top: calc(100% + var(--sp-1));
		left: var(--sp-8);
		min-width: 9.5rem;
		padding: var(--sp-1);
		border: 1px solid var(--border);
		border-radius: var(--r-card);
		background: var(--surface-2);
		box-shadow: 0 8px 24px rgb(0 0 0 / 0.5);
	}

	.menu.up {
		top: auto;
		bottom: calc(100% + var(--sp-1));
	}

	.menu a,
	.menu button {
		display: flex;
		align-items: center;
		gap: var(--sp-2);
		width: 100%;
		padding: var(--sp-2) var(--sp-3);
		border: 0;
		border-radius: var(--r-control);
		background: none;
		cursor: pointer;
	}

	.menu a:hover,
	.menu button:hover:not(:disabled) {
		background: var(--border);
	}

	button:disabled {
		cursor: not-allowed;
	}

	.menu button:disabled {
		opacity: var(--disabled-opacity);
	}

	hr {
		margin: var(--sp-1) 0;
		border: 0;
		border-top: 1px solid var(--border);
	}

	.update {
		padding: 0;
		border: 0;
		background: none;
		color: var(--warn);
		font-weight: var(--fw-semibold);
		cursor: pointer;
	}

	.update:hover:not(:disabled) {
		text-decoration: underline;
	}

	.c-ver {
		overflow-wrap: anywhere;
	}

	.c-port,
	.c-use,
	.c-auto,
	.c-up {
		white-space: nowrap;
	}

	.dir {
		max-width: 17rem;
		overflow: hidden;
		font-size: var(--fs-caption);
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.use {
		display: grid;
		grid-template-columns: 8rem 5rem;
		align-items: center;
		font-size: var(--fs-caption);
	}

	.use i {
		height: var(--bar-h-thin);
		border-radius: var(--r-pill);
		background: var(--surface-2);
		overflow: hidden;
	}

	.use b {
		display: block;
		height: 100%;
		background: var(--ok);
	}

	.foot {
		display: flex;
		flex-wrap: wrap;
		gap: var(--sp-2);
		margin-top: var(--sp-4);
	}

	.check {
		display: flex;
		align-items: center;
		gap: var(--sp-2);
	}

	pre {
		min-height: 10rem;
		max-height: 60vh;
		margin: 0;
		padding: var(--sp-3);
		border-radius: var(--r-control);
		background: var(--bg);
		font-size: var(--fs-caption);
		white-space: pre-wrap;
		overflow: auto;
		overflow-wrap: anywhere;
	}

	/* Narrow: what matters least goes first. */
	@container (max-width: 72rem) {
		.c-up {
			display: none;
		}
	}

	@container (max-width: 62rem) {
		.c-dir {
			display: none;
		}
	}

	@container (max-width: 46rem) {
		.c-use {
			display: none;
		}
	}

	@container (max-width: 34rem) {
		th,
		td {
			padding-inline: var(--sp-3);
		}

		.c-ver small,
		.c-auto {
			display: none;
		}
	}
</style>
