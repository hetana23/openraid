<script lang="ts">
	// Install or edit one app. ?app= an app of the store, ?image= any image,
	// ?edit= an installed app, ?compose=1 a pasted compose file.
	import { untrack } from 'svelte';
	import { page } from '$app/state';
	import { goto } from '$app/navigation';
	import { api, type AppReport, type AppSettings, type StoreApp } from '#lib/api.ts';
	import { useApps, useSystem } from '#lib/live.svelte.ts';
	import { appName, emptyApp, fromForms, imageName, joined, notWeb, ownAccount, through, toComposeAll, writesShares } from '#lib/compose.ts';
	import { fromUnraidTemplate } from '#lib/unraid.ts';
	import { about, addons, auto, freePort, fromStore, groupOf, plain, title, withHints, type Addon, type FormApp } from '#lib/store.ts';
	import Button from '#lib/ui/Button.svelte';
	import Switch from '#lib/ui/Switch.svelte';
	import AppIcon from '#lib/components/docker/AppIcon.svelte';
	import FolderField from '#lib/components/docker/FolderField.svelte';
	import ChevronLeft from '@lucide/svelte/icons/chevron-left';
	import Plus from '@lucide/svelte/icons/plus';
	import X from '@lucide/svelte/icons/x';

	const apps = useApps();
	const system = useSystem();
	let can = $derived(!!system.data?.writable && system.data.backend === 'snapraid');
	const query = page.url.searchParams;
	const edit = query.get('edit') ?? '';

	let mode = $state<'loading' | 'form' | 'compose'>('loading');
	let entry = $state.raw<StoreApp | null>(null);
	const blank = (): FormApp => ({ ...emptyApp(), ports: [], folders: [], env: [] });
	let f = $state<FormApp>(blank());
	// Containers added to the app (a VPN, a database), and the one shown.
	let extras = $state<FormApp[]>([]);
	let cur = $state(-1);
	let c = $derived(cur < 0 ? f : extras[cur]);
	// The app's own container sends everything through this one (a VPN).
	let via = $derived(extras.find((x) => x.name === through(f)));
	// Read containers into the form: the app's own one first.
	function put(list: FormApp[] | null, store: boolean): boolean {
		if (!list) return false;
		f = withHints(f, list[0], store);
		extras = list.slice(1).map((a) => withHints(extras.find((x) => x.name === a.name) ?? blank(), a, false));
		cur = Math.min(cur, extras.length - 1);
		return true;
	}
	let name = $state(edit);
	let autostart = $state(true);
	let advanced = $state(false);
	// CPU pinning as Unraid shows it: one box per CPU thread.
	let cores = $derived(system.data?.cpuCores ?? 0);
	function cpuList(set: string): number[] {
		return set.split(',').flatMap((part) => {
			const [a, b = a] = part.trim().split('-').map(Number);
			return Number.isInteger(a) && Number.isInteger(b) && b >= a ? Array.from({ length: b - a + 1 }, (_, i) => a + i) : [];
		});
	}
	function cpuSet(list: number[]): string {
		const out: string[] = [];
		for (const n of [...new Set(list)].sort((x, y) => x - y)) {
			const last = out.at(-1)?.split('-');
			if (last && Number(last.at(-1)) === n - 1) out[out.length - 1] = `${last[0]}-${n}`;
			else out.push(String(n));
		}
		return out.join(',');
	}
	function toggleCPU(n: number) {
		const on = cpuList(c.cpuset);
		c.cpuset = cpuSet(on.includes(n) ? on.filter((x) => x !== n) : [...on, n]);
		if (cpuList(c.cpuset).length === cores) c.cpuset = ''; // all: no pinning
	}
	let text = $state(''); // the compose file
	let env = $state('');
	let error = $state('');
	let used: number[] = []; // ports of the other apps
	// Apps' own addresses on the home network (Docker settings), if on.
	let lan = $state<AppSettings | null>(null);
	const lanOn = $derived(!!lan?.lan);
	// The next free address there, offered for a new LAN app.
	function freeLAN(): string {
		const l = lan?.lan;
		if (!l) return '';
		const [base, bits] = l.range.split('/');
		const n = base.split('.').map(Number);
		const start = ((n[0] << 24) >>> 0) + (n[1] << 16) + (n[2] << 8) + n[3];
		const taken = new Set([...(lan?.lanTaken ?? []), ...extras.map((x) => x.ip), f.ip].filter(Boolean));
		for (let i = 1; i < 2 ** (32 - Number(bits)) - 1; i++) {
			const v = start + i;
			const ip = [v >>> 24, (v >> 16) & 255, (v >> 8) & 255, v & 255].join('.');
			if (!taken.has(ip) && ip !== l.gateway) return ip;
		}
		return '';
	}

	async function load() {
		try {
			const list = await api.apps();
			lan = await api.appSettings().catch(() => null);
			const taken = list.map((a) => a.name);
			used = list.filter((a) => a.name !== edit).flatMap((a) => a.ports ?? []);
			if (edit) {
				const got = await api.app(edit);
				autostart = list.find((a) => a.name === edit)?.autostart ?? true;
				text = got.compose;
				env = got.env;
				const ok = !!got.forms && put(fromForms(got.forms), false);
				mode = ok ? 'form' : 'compose';
				return;
			}
			const wanted = query.get('app');
			const image = imageName(query.get('image') ?? '');
			if (wanted) {
				entry = (await api.appStore()).find((a) => a.name === wanted) ?? null;
				if (!entry) throw new Error('이 앱은 앱 스토어에 없습니다.');
				f = fromStore(entry, used);
				name = appName(entry.name, taken);
			} else if (image) {
				f.image = image;
				name = appName(image, taken);
				await ask();
			} else {
				f.env = rowsForUser();
			}
			mode = query.get('compose') ? 'compose' : 'form';
		} catch (e) {
			error = e instanceof Error ? e.message : String(e);
			mode = query.get('image') ? 'form' : 'loading';
		}
	}
	$effect(() => untrack(() => void load()));
	const rowsForUser = () => Object.entries(auto).map(([k, value]) => ({ name: k, value, known: true }));

	// What the image itself says it needs.
	let asking = $state(false);
	async function ask() {
		const t = c; // the container shown
		asking = true;
		error = '';
		if (t === f) t.env = rowsForUser();
		try {
			const n = await api.imageNeeds(imageName(t.image));
			const taken = [...used, ...[f, ...extras].flatMap((x) => (x !== t ? x.ports.map((p) => Number(p.host)) : []))];
			t.ports = [];
			for (const p of n.ports) {
				const [container, proto] = p.split('/');
				// TCP and UDP on one port stay on one port.
				const host = t.ports.find((x) => x.container === container)?.host ?? freePort(container, taken);
				taken.push(Number(host));
				t.ports.push({ host, container, proto: proto === 'udp' ? 'udp' : 'tcp', main: true, known: true });
			}
			t.folders = n.folders.map((v) => ({ host: './' + v.split('/').filter(Boolean).join('-'), container: v, readOnly: false, main: true, known: true }));
		} catch (e) {
			error = e instanceof Error ? e.message : String(e);
		} finally {
			asking = false;
		}
	}

	let repo = $derived(f.image.replace(/:[^:/]+$/, ''));
	let tag = $derived(f.image.slice(repo.length + 1) || 'latest');
	// The first TCP port is the app's web page (on the VPN when it goes through one).
	let first = $derived((via ?? f).ports.find((p) => p.proto === 'tcp' && (p.main || advanced)));
	let webRow = $derived(first && !notWeb.includes(first.container) ? first : undefined);
	const note: Record<string, string> = {
		'/config': '앱의 설정이 저장됩니다. 앱을 지워도 남길 수 있습니다.',
		'/downloads': '받은 파일이 저장됩니다.'
	};
	// What a folder is for, by its name in the app.
	const kinds: Record<string, string> = {
		config: '설정', downloads: '다운로드', movies: '영화', tv: '드라마', tvshows: '드라마', music: '음악', books: '책', comics: '만화', photos: '사진', pictures: '사진'
	};
	const kind = (container: string) => kinds[container.split('/').at(-1)!] ?? '';
	const own = (container: string) => './' + (container.split(':')[0].split('/').filter(Boolean).join('-') || 'data');

	let report = $state<AppReport | null>(null);
	let understood = $state(false);
	let busy = $state(false);
	$effect(() => {
		// Any change makes the last check worthless.
		void JSON.stringify([f, extras, name, text, env]);
		report = null;
		understood = false;
	});
	// The store's optional variables stay out of the file until they have a value.
	const written = () =>
		toComposeAll([{ ...f, name, env: entry ? f.env.filter((e) => e.value) : f.env }, ...extras.map((x) => ({ ...x, env: x.env.filter((e) => e.value || !e.known) }))]);

	// Other apps' containers this one can go through (Unraid's "Container:"
	// network), VPNs first.
	let others = $derived((apps.data ?? []).filter((a) => a.name !== edit && a.name !== name.trim()));
	let joinable = $derived(
		others
			.flatMap((a) => (a.containers ?? []).map((container) => ({ container, app: a, vpn: /gluetun|vpn|wireguard/i.test(container + ' ' + a.image) })))
			.sort((x, y) => Number(y.vpn) - Number(x.vpn) || x.container.localeCompare(y.container))
	);
	// The app c goes through, and its ports that are not open there yet.
	let host = $derived(joinable.find((x) => x.container === joined(c)));
	let closed = $derived(
		host ? c.ports.filter((p) => p.container.trim() && !(host!.app.links ?? []).some((l) => l.app === Number(p.container) && l.type === p.proto)) : []
	);
	let opening = $state(false);
	async function openPorts() {
		if (!host) return;
		opening = true;
		error = '';
		try {
			await api.openAppPorts(host.container, closed.map((p) => `${p.container.trim()}:${p.container.trim()}${p.proto === 'udp' ? '/udp' : ''}`));
			await useApps.refresh();
		} catch (e) {
			error = e instanceof Error ? e.message : String(e);
		} finally {
			opening = false;
		}
	}
	// The app's ports are not mapped from the NAS: host, LAN or another app's container.
	const ownPorts = (x: { network: string }) => x.network === 'host' || x.network === 'lan' || !!joined(x);

	// Adding a container.
	let adding = $state(false);
	let pick = $state<Addon>(addons[0]);
	let how = $state<'vpn' | 'name' | 'existing'>('vpn');
	let existing = $state(''); // an installed VPN's container
	let other = $state(''); // the image of "직접 입력"
	function choose(a: Addon) {
		pick = a;
		existing = joinable.find((x) => x.vpn && (a.id === 'other' || x.container.includes(a.id) || x.app.image.includes(a.id)))?.container ?? '';
		how = a.how === 'vpn' && f.network !== 'host' && !through(f) ? (existing ? 'existing' : 'vpn') : 'name';
	}
	function attach() {
		if (how === 'existing') {
			// Nothing new: the app goes through the installed one.
			f.network = `container:${existing}`;
			adding = false;
			cur = -1;
			return;
		}
		const x = pick.make();
		if (pick.id === 'other') x.image = imageName(other);
		x.name = appName(x.image || pick.id, [name, ...extras.map((e) => e.name)]);
		if (how === 'vpn') {
			// Its ports go to the VPN: the app has no network of its own any more.
			x.ports = [...f.ports, ...x.ports];
			f.ports = [];
			f.network = `service:${x.name}`;
		}
		f.dependsOn = [...f.dependsOn, x.name];
		extras.push(x);
		cur = extras.length - 1;
		adding = false;
		other = '';
		if (pick.id === 'other' && x.image) ask();
	}
	function detach(i: number) {
		const x = extras[i];
		if (through(f) === x.name) {
			f.ports = [...f.ports, ...x.ports];
			f.network = '';
		}
		f.dependsOn = f.dependsOn.filter((d) => d !== x.name);
		extras.splice(i, 1);
		cur = -1;
	}
	const secret = (n: string) => /PASS|SECRET|TOKEN|KEY/.test(n);
	async function submit() {
		error = '';
		const missing = mode === 'form' ? [f, ...extras].map((x) => [x, x.env.find((e) => e.need && !e.value.trim())] as const).find(([, e]) => e) : undefined;
		if (missing) {
			cur = missing[0] === f ? -1 : extras.indexOf(missing[0]);
			error = `${missing[1]!.name} 칸을 채워 주세요.`;
			return;
		}
		busy = true;
		const compose = mode === 'form' ? written() : text;
		const app = { name: name.trim(), compose, env };
		try {
			if (!report) {
				const r = await api.checkApp(app, !!edit);
				if (r.errors.length) throw new Error(r.errors.join('\n'));
				if (r.warnings.length) {
					report = r;
					return;
				}
			}
			await (edit ? api.updateApp(app, understood) : api.createApp(app, understood));
			if (edit || !autostart) await api.setAppAutostart(app.name, autostart);
			await useApps.refresh();
			await goto('/apps');
		} catch (e) {
			error = e instanceof Error ? e.message : String(e);
		} finally {
			busy = false;
		}
	}
	// The two ways to edit the same app. An unchanged file needs no reading.
	let made = '';
	function toText() {
		if (f.image.trim()) text = made = written();
		error = '';
		mode = 'compose';
	}
	// An Unraid template (XML): opened as a file, or pasted in the compose box.
	let imported = $state<string[]>([]);
	function fromTemplate(xml: string): boolean {
		try {
			const t = fromUnraidTemplate(xml);
			put([{ ...t.app, name: name.trim() || t.app.name }], false);
			if (!edit) name = appName(t.app.name, (apps.data ?? []).map((a) => a.name));
			advanced = advanced || !!(t.app.cpuset || t.app.memLimit || t.app.webui);
			imported = t.notes;
			text = '';
			mode = 'form';
			return true;
		} catch (e) {
			error = e instanceof Error ? e.message : String(e);
			return false;
		}
	}
	async function openTemplate(e: Event & { currentTarget: HTMLInputElement }) {
		const file = e.currentTarget.files?.[0];
		e.currentTarget.value = '';
		if (file) fromTemplate(await file.text());
	}
	async function toForm() {
		error = '';
		if (/^\s*(<\?xml[^>]*>\s*)?<Container[\s>]/.test(text)) {
			fromTemplate(text);
			return;
		}
		if (text.trim() && text !== made) {
			busy = true;
			try {
				if (!put(fromForms(await api.readAppForm(edit, text)), !!entry)) throw new Error('UI 설정으로 보여줄 수 없는 포트, 폴더 또는 변수가 있습니다. compose 로 계속 편집하세요.');
			} catch (e) {
				error = e instanceof Error ? e.message : String(e);
				return;
			} finally {
				busy = false;
			}
		}
		mode = 'form';
	}
	let shown = $derived(entry ? title(entry.name) : name || '새 앱');
</script>

<a class="back" href={edit ? '/apps' : '/apps/store'}><ChevronLeft /> {edit ? '내 앱' : '앱 스토어'}</a>

{#if mode === 'loading'}
	{#if error}<p class="error" role="alert">{error}</p>{:else}<p class="muted">불러오는 중…</p>{/if}
{:else}
	<div class="cols">
		<aside class="box">
			<div class="who">
				<AppIcon image={entry?.name ?? f.image} name={shown} size={72} />
				<div>
					<h1>{shown}</h1>
					{#if entry}<small>{groupOf(entry)}</small>{/if}
				</div>
			</div>
			{#if entry}<p>{about(entry)}</p>{/if}
			{#if entry || f.image}
				<dl>
					{#if entry}<dt>만든 곳</dt><dd>LinuxServer</dd>{/if}
					<dt>이미지</dt><dd>{repo.replace(/^lscr\.io\//, '')}</dd>
					{#if entry}
						<dt>한 달 다운로드</dt><dd>{entry.monthly_pulls >= 1e4 ? `${Math.round(entry.monthly_pulls / 1e4).toLocaleString()}만` : entry.monthly_pulls.toLocaleString()}</dd>
						{#if /^https?:\/\//.test(entry.project_url)}<dt>홈페이지</dt><dd><a class="link" href={entry.project_url} target="_blank" rel="noreferrer">{new URL(entry.project_url).hostname}</a></dd>{/if}
					{/if}
				</dl>
			{/if}
			{#if entry}<details><summary>영어 설명 보기</summary><p lang="en">{plain(entry.description)}</p></details>{/if}
		</aside>

		<form class="box" onsubmit={(e) => { e.preventDefault(); submit(); }}>
			<header>
				<h2>{edit ? '앱 설정' : '설치 설정'}</h2>
				{#if mode === 'form'}
					<label class="adv">고급 보기 <Switch checked={advanced} label="고급 보기" onclick={() => (advanced = !advanced)} /></label>
				{/if}
				{#if !edit}<label class="tpl" title="Unraid 의 Docker 템플릿(.xml)으로 설정을 채웁니다 (flash/config/plugins/dockerMan/templates-user)">Unraid 템플릿…<input type="file" accept=".xml,text/xml" onchange={openTemplate} /></label>{/if}
				<div class="seg">
					<button type="button" class:on={mode === 'form'} aria-pressed={mode === 'form'} disabled={busy} onclick={() => mode === 'compose' && toForm()}>UI 설정</button>
					<button type="button" class:on={mode === 'compose'} aria-pressed={mode === 'compose'} disabled={busy} onclick={() => mode === 'form' && toText()}>Compose</button>
				</div>
			</header>

			<fieldset class="grid" disabled={!can || busy}>
				<div class="f">
					<label for="name">이름</label>
					<input id="name" bind:value={name} disabled={!!edit} required maxlength="63" placeholder="my-app" spellcheck="false" autocomplete="off" />
					<small>내 앱 목록에 보이는 이름입니다. 영문 소문자와 숫자를 씁니다.</small>
				</div>

				{#if mode === 'form'}
					<div class="f">
						<span class="lab">컨테이너</span>
						<div class="chips">
							<button type="button" class="chip" class:on={cur < 0} onclick={() => (cur = -1)}>{name || '앱'}</button>
							{#each extras as x, i (x)}
								<span class="arrow">{through(f) === x.name ? '→ 통신' : '+'}</span>
								<span class="chip" class:on={cur === i}>
									<button type="button" onclick={() => (cur = i)}>{x.name}</button>
									<button type="button" class="x" aria-label="{x.name} 빼기" onclick={() => detach(i)}><X /></button>
								</span>
							{/each}
							<button type="button" class="chip more" onclick={() => (adding = !adding)}><Plus /> 컨테이너 추가</button>
						</div>
						<small>VPN 이나 데이터베이스처럼 앱과 함께 켜고 끄는 컨테이너를 더합니다.</small>
					</div>
					{#if adding}
						<div class="addbox">
						<div class="f">
							<span class="lab">무엇을</span>
							<div class="chips">
								{#each addons as a (a.id)}
									<button type="button" class="chip" class:on={pick.id === a.id} onclick={() => choose(a)}>{a.title}<small>{a.about}</small></button>
								{/each}
							</div>
						</div>
						{#if pick.id === 'other'}
							<div class="f">
								<label for="other">이미지</label>
								<input id="other" bind:value={other} placeholder="ghcr.io/주인/이름:latest" spellcheck="false" autocomplete="off" />
							</div>
						{/if}
						<div class="f">
							<span class="lab">연결</span>
							<div class="opts">
								{#if pick.how === 'vpn' && joinable.some((x) => x.vpn)}
									<label class="opt"><input type="radio" bind:group={how} value="existing" disabled={f.network === 'host' || !!through(f)} /> 이미 설치된 것을 거칩니다
										<select bind:value={existing} aria-label="거칠 컨테이너" onfocus={() => (how = 'existing')}>
											{#each joinable.filter((x) => x.vpn) as x (x.container)}<option value={x.container}>{x.container} (앱 {x.app.name})</option>{/each}
										</select>
									</label>
								{/if}
								<label class="opt"><input type="radio" bind:group={how} value="vpn" disabled={f.network === 'host' || !!through(f)} /> 새로 만들어 앱의 모든 통신이 이 컨테이너를 거칩니다 (VPN)</label>
								<label class="opt"><input type="radio" bind:group={how} value="name" /> 앱이 이름으로 찾아갑니다 (데이터베이스 등)</label>
							</div>
							<small>{how === 'existing' ? `새 컨테이너를 만들지 않고 ${existing} 를 같이 씁니다. 앱의 포트는 ${existing} 쪽에 열립니다.` : how === 'vpn' ? '앱의 포트가 이 컨테이너로 옮겨집니다. VPN 이 꺼지면 앱도 인터넷에 나가지 못합니다.' : '앱 설정에 주소 대신 이 컨테이너 이름을 적습니다.'}</small>
						</div>
						<div class="f">
							<span class="lab"></span>
							<div class="two"><Button disabled={how === 'existing' ? !existing : pick.id === 'other' && !other.trim()} onclick={attach}><Plus /> {how === 'existing' ? '연결' : '추가'}</Button><Button onclick={() => (adding = false)}>닫기</Button></div>
						</div>
						</div>
					{/if}
				{/if}

				{#if mode === 'form'}
					{#if cur >= 0}
						<div class="f">
							<label for="image">이미지</label>
							<div class="two">
								<input id="image" bind:value={c.image} required placeholder="ghcr.io/주인/이름:latest" spellcheck="false" autocomplete="off" />
								{#if through(f) !== c.name}<Button disabled={asking || !c.image.trim()} onclick={ask}>{asking ? '읽는 중…' : '칸 채우기'}</Button>{/if}
							</div>
							<small>함께 켜지는 컨테이너입니다. 앱은 <b>{c.name}</b> 이라는 이름으로 찾아갑니다.</small>
						</div>
					{:else if entry?.tags && entry.tags.length > 1 && !advanced}
						<div class="f">
							<label for="tag">버전</label>
							<select id="tag" value={tag} onchange={(e) => (f.image = `${repo}:${e.currentTarget.value}`)}>
								{#each entry.tags as t (t.tag)}<option value={t.tag}>{t.tag === 'latest' ? 'latest (기본 버전)' : t.tag}</option>{/each}
							</select>
							<small>보통 그대로 둡니다.</small>
						</div>
					{:else if advanced || (!entry && !query.get('image') && !edit)}
						<div class="f">
							<label for="image">이미지</label>
							<div class="two">
								<input id="image" bind:value={c.image} required placeholder="ghcr.io/주인/이름:latest" spellcheck="false" autocomplete="off" />
								{#if !entry && !edit}<Button disabled={asking || !c.image.trim()} onclick={ask}>{asking ? '읽는 중…' : '칸 채우기'}</Button>{/if}
							</div>
							<small>{entry || edit ? '앱을 받는 주소입니다.' : '칸 채우기를 누르면 포트와 폴더를 이미지에서 읽어 옵니다.'}</small>
						</div>
					{/if}

					{#if cur < 0 && via}
						<div class="f">
							<span class="lab">네트워크</span>
							<div class="two"><output>{via.name} 을 거칩니다</output></div>
							<small>앱의 모든 통신이 {via.name} 을 거칩니다. {via.name} 이 꺼지면 앱도 인터넷에 나가지 못합니다. 포트는 {via.name} 에서 엽니다.</small>
						</div>
					{:else}
					<div class="f">
							<label for="net">네트워크</label>
							<select id="net" bind:value={c.network} onchange={() => { if (c.network === 'lan' && !c.ip) c.ip = freeLAN(); }}>
								<option value="">앱 전용 네트워크</option>
								<option value="host">NAS 와 같은 네트워크</option>
								<option value="lan" disabled={!lanOn && c.network !== 'lan'}>공유기에서 자기 주소 받기{lanOn ? '' : ' (Docker 설정에서 켜세요)'}</option>
								{#each joinable as x (x.container)}<option value="container:{x.container}">{x.container} 를 거침 (앱 {x.app.name}{x.vpn ? ', VPN' : ''})</option>{/each}
								{#if joined(c) && !host}<option value={c.network}>{joined(c)} 를 거침 (설치되지 않음)</option>{/if}
							</select>
							<small>{c.network === 'host' ? '집 안의 기기를 찾아야 하는 앱에 씁니다.' : c.network === 'lan' ? '앱이 NAS 와 다른 자기 주소를 받습니다. 집 안의 기기에서 그 주소의 모든 포트로 바로 접속합니다. NAS 자신과 NAS 의 다른 앱에서는 그 주소로 접속할 수 없습니다.' : joined(c) ? `앱의 모든 통신이 ${joined(c)} 를 거칩니다. ${joined(c)} 가 꺼지면 앱도 인터넷에 나가지 못하고, 다시 켜지면 앱도 자동으로 다시 연결됩니다.` : '보통 그대로 둡니다.'}</small>
						</div>
						{#if c.network === 'lan'}
							<div class="f">
								<label for="lanip">주소</label>
								<div class="two">
									<input id="lanip" bind:value={c.ip} placeholder={lan?.lan ? `${lan.lan.range} 안` : ''} inputmode="decimal" />
									{#if lanOn}<Button variant="secondary" onclick={() => (c.ip = freeLAN())}>빈 주소</Button>{/if}
								</div>
								<small>{lan?.lan ? `${lan.lan.range} 안의 주소입니다. 비워 두면 켤 때마다 바뀔 수 있습니다.` : ''}</small>
							</div>
						{/if}
						{#if c.network === '' || c.network === 'lan'}
							<div class="f">
								<span class="lab">다른 앱</span>
								<label class="check"><input type="checkbox" bind:checked={c.shared} /> 다른 앱이 이름({cur < 0 ? name.trim() || '앱 이름' : c.name}-…)으로 이 앱을 찾을 수 있게</label>
								<small>OpenRAID 공용 네트워크에도 연결합니다. 이 설정을 켠 앱끼리는 서로의 컨테이너 이름으로 접속합니다 (예: 역방향 프록시, 데이터베이스).</small>
							</div>
						{/if}
						{#if host}
							<div class="f">
								<span class="lab">포트</span>
								{#if closed.length}
									<div class="two">
										<output class="warn">{host.app.name} 앱에 아직 안 열린 포트: {closed.map((p) => p.container + (p.proto === 'udp' ? '/udp' : '')).join(', ')}</output>
										<Button disabled={opening || !can} onclick={openPorts}>{opening ? '여는 중…' : `${host.app.name} 앱에 열기`}</Button>
									</div>
									<small>앱의 포트는 {host.container} 가 대신 엽니다. 열기를 누르면 {host.app.name} 앱 설정에 포트를 더하고 {host.app.name} 을(를) 잠깐 다시 시작합니다 (거치는 다른 앱도 몇 초 끊깁니다).</small>
								{:else}
									<div class="two"><output>{host.app.name} 앱에 열려 있습니다</output></div>
								{/if}
							</div>
						{/if}
	
					{/if}
					{#each c.ports as p, i (p)}
						{#if advanced || p.main}
							<div class="f">
								<label for="port{i}">{p === webRow ? '접속 포트' : `포트 ${p.container}${p.proto === 'udp' ? ' (UDP)' : ''}`}</label>
								<div class="two">
									{#if ownPorts(c) && p.known}
										<output>{p.container}</output>
									{:else}
										{#if !ownPorts(c)}<input id="port{i}" bind:value={p.host} inputmode="numeric" placeholder="쓰지 않음" aria-label="NAS 포트" />{/if}
										{#if !p.known}
											<input bind:value={p.container} inputmode="numeric" placeholder="앱 안 포트" aria-label="앱 안 포트" />
											<select class="proto" bind:value={p.proto} aria-label="프로토콜"><option value="tcp">TCP</option><option value="udp">UDP</option></select>
										{/if}
									{/if}
									{#if !p.known || advanced}<button type="button" class="x" aria-label="포트 빼기" onclick={() => c.ports.splice(i, 1)}><X /></button>{/if}
								</div>
								<small>{ownPorts(c) && p.known ? '앱이 정한 번호를 그대로 씁니다.' : p === webRow ? '브라우저에서 앱을 열 때 쓰는 번호입니다.' : plain(p.desc ?? '') || '앱이 쓰는 포트입니다.'}</small>
							</div>
						{/if}
					{/each}

					{#each c.folders as v, i (v)}
						{#if advanced || v.main}
							<div class="f">
								<label for="dir{i}">{v.known ? (kind(v.container) ? `${kind(v.container)} 폴더` : `폴더 ${v.container}`) : '폴더'}</label>
								<div class="two">
									{#if v.host.startsWith('/') && !v.host.startsWith('/mnt/')}
										<input id="dir{i}" bind:value={v.host} aria-label="NAS 폴더" spellcheck="false" />
									{:else}
										<div class="grow"><FolderField bind:value={v.host} own={own(v.container)} label={kind(v.container) || v.container} disabled={!can || busy} /></div>
									{/if}
									{#if !v.known}<input bind:value={v.container} placeholder="앱 안 폴더 (/data)" aria-label="앱 안 폴더" spellcheck="false" />{/if}
									{#if !v.known || advanced}<button type="button" class="x" aria-label="폴더 빼기" onclick={() => c.folders.splice(i, 1)}><X /></button>{/if}
								</div>
								<small>{note[v.container] ?? (kind(v.container) ? `${kind(v.container)} 파일이 있는 폴더를 고르세요.` : plain(v.desc ?? '') || '앱이 파일을 두는 곳입니다.')}</small>
								{#if advanced}<label class="check"><input type="checkbox" bind:checked={v.readOnly} /> 읽기만 허용</label>{/if}
							</div>
						{/if}
					{/each}

					{#if c.sharedAccount || (!ownAccount(c) && (advanced || writesShares(c)))}
						<div class="f">
							<span class="lab">실행 계정</span>
							<label class="check"><input type="checkbox" bind:checked={c.sharedAccount} /> 공유 계정으로 실행 (nobody:users)</label>
							<small>{c.sharedAccount ? '앱이 만든 파일을 Windows 에서 바로 지우고 고칠 수 있습니다. 앱이 시작되지 않으면 끄세요.' : '끄면 앱이 root 로 만든 파일을 Windows 에서 지우지 못할 수 있습니다. 변수 PUID 를 지원하는 앱은 켜지 않아도 됩니다.'}{edit ? ' 켜고 저장하면 앱을 잠시 멈추고 앱 폴더의 소유자도 바꿉니다.' : ''}</small>
						</div>
					{/if}

					{#each c.env as e, i (e)}
						{#if advanced || e.main}
							<div class="f">
								<label for="env{i}">{e.known ? e.name : '변수'}</label>
								<div class="two">
									{#if !e.known}<input bind:value={e.name} placeholder="이름" aria-label="변수 이름" spellcheck="false" />{/if}
									<input id="env{i}" type={secret(e.name) ? 'password' : 'text'} bind:value={e.value} placeholder={e.need ? '꼭 채워야 합니다' : '값'} spellcheck="false" autocomplete="off" />
									{#if !e.known || advanced}<button type="button" class="x" aria-label="변수 빼기" onclick={() => c.env.splice(i, 1)}><X /></button>{/if}
								</div>
								<small>{auto[e.name] ? 'OpenRAID 가 채웁니다. 그대로 두세요.' : plain(e.desc ?? '') || '앱에 전하는 값입니다.'}</small>
							</div>
						{/if}
					{/each}

					{#each c.devices as _, i (i)}
						<div class="f">
							<label for="dev{i}">장치</label>
							<div class="two">
								<input id="dev{i}" bind:value={c.devices[i]} placeholder="/dev/dri" spellcheck="false" />
								<button type="button" class="x" aria-label="장치 빼기" onclick={() => c.devices.splice(i, 1)}><X /></button>
							</div>
							<small>그래픽카드(/dev/dri)나 USB 장치를 앱에 연결합니다.</small>
						</div>
					{/each}
					{#if advanced}
						{#if cores > 1}
							<div class="f">
								<span class="lab">CPU</span>
								<div class="cpus" role="group" aria-label="쓸 CPU">
									{#each Array.from({ length: cores }, (_, i) => i) as n (n)}
										<label class="cpu"><input type="checkbox" checked={!c.cpuset || cpuList(c.cpuset).includes(n)} onchange={() => (c.cpuset ? toggleCPU(n) : (c.cpuset = cpuSet(Array.from({ length: cores }, (_, i) => i).filter((x) => x !== n))))} /> {n}</label>
									{/each}
								</div>
								<small>{c.cpuset ? `CPU ${c.cpuset} 만 씁니다.` : '모든 CPU 를 씁니다. 끄면 그 CPU 는 이 앱이 쓰지 않습니다 (VM 과 나눌 때).'}</small>
							</div>
						{/if}
						<div class="f">
							<label for="mem">메모리 제한</label>
							<input id="mem" bind:value={c.memLimit} placeholder="제한 없음 (예: 2g, 512m)" spellcheck="false" />
							<small>넘으면 앱이 다시 시작됩니다.</small>
						</div>
						{#if cur < 0}
							<div class="f">
								<label for="webui">웹 화면 주소</label>
								<input id="webui" bind:value={f.webui} placeholder="자동 (예: http://[IP]:[PORT:8080]/admin)" spellcheck="false" />
								<small>Unraid 템플릿과 같은 형식입니다. [PORT:번호] 는 앱 안의 포트입니다.</small>
							</div>
							{#if others.length}
								<div class="f">
									<span class="lab">먼저 켤 앱</span>
									<div class="cpus">
										{#each others as o (o.name)}
											<label class="cpu"><input type="checkbox" checked={f.after.includes(o.name)} onchange={() => (f.after = f.after.includes(o.name) ? f.after.filter((x) => x !== o.name) : [...f.after, o.name])} /> {o.name}</label>
										{/each}
									</div>
									<small>NAS 를 켤 때 고른 앱이 먼저 켜진 뒤 이 앱을 켭니다.</small>
								</div>
							{/if}
							<div class="f">
								<label for="delay">시작 후 대기</label>
								<input id="delay" type="number" min="0" max="600" bind:value={f.delay} />
								<small>NAS 를 켤 때 이 앱을 켠 뒤 다음 앱까지 기다리는 초입니다.</small>
							</div>
						{/if}
					{/if}
				{/if}

				<div class="f">
					<span class="lab">자동 시작</span>
					<div class="two"><Switch checked={autostart} label="자동 시작" onclick={() => (autostart = !autostart)} /></div>
					<small>NAS 를 켜면 이 앱도 같이 켭니다.</small>
				</div>
			</fieldset>

			{#if mode === 'form'}
				<div class="add">
					<Button disabled={!can} onclick={() => c.ports.push({ host: '', container: '', proto: 'tcp', main: true })}><Plus /> 포트</Button>
					<Button disabled={!can} onclick={() => c.folders.push({ host: '', container: '', readOnly: false, main: true })}><Plus /> 폴더</Button>
					<Button disabled={!can} onclick={() => c.env.push({ name: '', value: '', main: true })}><Plus /> 변수</Button>
					<Button disabled={!can} onclick={() => c.devices.push('')}><Plus /> 장치</Button>
				</div>
			{:else}
				<label class="f">
					<span class="lab">compose 파일</span>
					<textarea rows="16" bind:value={text} disabled={!can || busy} spellcheck="false" placeholder={'services:\n  web:\n    image: traefik/whoami\n    ports:\n      - "8081:80"\n    restart: unless-stopped'}></textarea>
					<small>./ 로 시작하는 폴더는 이 앱의 폴더에, 공유 폴더는 /mnt/user/이름 에 있습니다. Unraid 템플릿(XML)을 붙여 넣고 "UI 설정" 을 누르면 옮겨집니다.</small>
				</label>
				<label class="f">
					<span class="lab">.env (선택)</span>
					<textarea rows="3" bind:value={env} disabled={!can || busy} spellcheck="false"></textarea>
				</label>
			{/if}

			{#if imported.length}<div class="warnbox"><strong>Unraid 템플릿에서 가져오지 못한 것</strong><ul>{#each imported as n (n)}<li>{n}</li>{/each}</ul></div>{/if}
			{#if error}<p class="error" role="alert">{error}</p>{/if}
			{#if report}
				<div class="warnbox" role="alert">
					<strong>{edit ? '저장' : '설치'}하기 전에 확인하세요</strong>
					<ul>{#each report.warnings as w (w)}<li>{w}</li>{/each}</ul>
					<label class="check"><input type="checkbox" bind:checked={understood} /> 확인했고, 이대로 진행합니다</label>
				</div>
			{/if}
			<footer>
				<Button onclick={() => history.back()}>취소</Button>
				<Button type="submit" variant="primary" disabled={!can || busy || asking || (!!report && !understood)}>{busy ? '확인 중…' : edit ? '저장' : '설치'}</Button>
			</footer>
		</form>
	</div>
{/if}

<style>
	.tpl {
		cursor: pointer;
		color: var(--text-muted);
		font-size: var(--fs-caption);
		font-weight: var(--fw-semibold);
	}

	.tpl:hover {
		color: var(--text);
	}

	.tpl input {
		display: none;
	}

	.cpus {
		display: flex;
		flex-wrap: wrap;
		gap: var(--sp-1) var(--sp-3);
	}

	.cpu {
		display: inline-flex;
		align-items: center;
		gap: var(--sp-1);
		font-variant-numeric: tabular-nums;
	}

	.back {
		display: inline-flex;
		align-items: center;
		gap: var(--sp-1);
		margin-bottom: var(--sp-4);
		color: var(--text-muted);
		font-weight: var(--fw-semibold);
	}

	.back:hover {
		color: var(--text);
	}

	.cols {
		display: grid;
		grid-template-columns: minmax(0, 22rem) minmax(0, 1fr);
		align-items: start;
		gap: var(--sp-4);
	}

	.box {
		display: grid;
		gap: var(--sp-4);
		min-width: 0;
		padding: var(--sp-4);
		border: 1px solid var(--border);
		border-radius: var(--r-card);
		background: var(--surface);
		word-break: keep-all;
	}

	.who {
		display: flex;
		align-items: center;
		gap: var(--sp-4);
	}

	h1 {
		font-size: var(--fs-page-title);
		font-weight: var(--fw-semibold);
		overflow-wrap: anywhere;
	}

	h2 {
		font-size: var(--fs-card-title);
		font-weight: var(--fw-semibold);
	}

	dl {
		display: grid;
		grid-template-columns: 6.5rem minmax(0, 1fr);
		gap: var(--sp-2);
		margin: 0;
		padding-top: var(--sp-4);
		border-top: 1px solid var(--border);
	}

	dt,
	small,
	summary {
		color: var(--text-muted);
	}

	dd {
		margin: 0;
		overflow-wrap: anywhere;
	}

	summary {
		cursor: pointer;
	}

	details p {
		margin-top: var(--sp-2);
		color: var(--text-muted);
		font-size: var(--fs-caption);
		overflow-wrap: anywhere;
	}

	header,
	footer,
	.adv,
	.add,
	.two,
	.check {
		display: flex;
		align-items: center;
		gap: var(--sp-2);
	}

	header {
		justify-content: space-between;
	}

	header h2 {
		margin-right: auto;
	}

	footer {
		justify-content: flex-end;
	}

	.seg {
		display: inline-flex;
		justify-self: start;
		border: 1px solid var(--border);
		border-radius: var(--r-control);
		overflow: hidden;
	}

	.seg button {
		background: none;
		border: 0;
		border-right: 1px solid var(--border);
		padding: var(--sp-1) var(--sp-3);
		color: var(--text-muted);
		cursor: pointer;
		font: inherit;
	}

	.seg button:last-child {
		border-right: 0;
	}

	.seg button.on {
		background: var(--surface-2);
		color: var(--text);
		box-shadow: inset 0 -2px 0 var(--accent-start);
	}

	.adv {
		color: var(--text-muted);
	}

	.add {
		flex-wrap: wrap;
	}

	.grid {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(min(100%, 20rem), 1fr));
		align-items: start;
		gap: var(--sp-4) var(--sp-6);
		min-width: 0;
		margin: 0;
		padding: 0;
		border: 0;
	}

	.f {
		display: grid;
		gap: var(--sp-1);
		min-width: 0;
	}

	.f > label:first-child,
	.lab {
		font-weight: var(--fw-semibold);
		overflow-wrap: anywhere;
	}

	.two {
		min-width: 0;
		min-height: var(--control-h);
	}

	.grow {
		flex: 1;
		min-width: 0;
	}

	small {
		font-size: var(--fs-caption);
		overflow-wrap: anywhere;
	}

	input:not([type='checkbox']),
	select,
	output,
	textarea {
		width: 100%;
		height: var(--control-h);
		padding: 0 var(--sp-3);
		border: 1px solid var(--border);
		border-radius: var(--r-control);
		background: var(--bg);
		color: var(--text);
		font: inherit;
		line-height: calc(var(--control-h) - 2px);
	}

	.two > :is(input, select, output) {
		flex: 1;
		min-width: 0;
	}

	.two > .proto {
		flex: none;
		width: 5rem;
	}

	textarea {
		height: auto;
		padding: var(--sp-2) var(--sp-3);
		font-family: Consolas, 'Cascadia Mono', Menlo, ui-monospace, monospace; /* Korean Windows fonts draw \ as ₩ */
		font-size: var(--fs-caption);
		line-height: 1.5;
		resize: vertical;
	}

	.chips {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 6px;
	}
	.chip {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		padding: 4px 10px;
		border: 1px solid var(--border);
		border-radius: 999px;
		background: transparent;
		color: inherit;
		font: inherit;
		cursor: pointer;
	}
	.chip > button {
		background: none;
		border: 0;
		color: inherit;
		font: inherit;
		cursor: pointer;
		padding: 0;
	}
	.chip small {
		opacity: 0.7;
	}
	.chip.on {
		border-color: var(--accent);
		background: color-mix(in srgb, var(--accent) 14%, transparent);
	}
	.chip.more {
		border-style: dashed;
	}
	.arrow {
		opacity: 0.6;
		font-size: 0.85em;
	}
	.opts {
		display: grid;
		gap: 6px;
	}
	.opt {
		display: flex;
		align-items: center;
		gap: 8px;
		cursor: pointer;
	}
	.opt input {
		width: auto;
		margin: 0;
	}
	.addbox {
		grid-column: 1 / -1;
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(260px, 1fr));
		gap: var(--sp-3) var(--sp-4);
		padding: var(--sp-3);
		border: 1px dashed var(--border);
		border-radius: 10px;
	}
	.x {
		display: grid;
		place-items: center;
		flex: none;
		width: var(--icon-btn);
		height: var(--icon-btn);
		padding: 0;
		border: 0;
		border-radius: var(--r-control);
		background: none;
		color: var(--text-muted);
		cursor: pointer;
	}

	.x:hover {
		background: var(--surface-2);
		color: var(--text);
	}

	.warnbox {
		display: grid;
		gap: var(--sp-2);
		padding: var(--sp-3);
		border: 1px solid var(--warn);
		border-radius: var(--r-control);
	}

	ul {
		margin: 0;
		padding-left: var(--sp-4);
	}

	.error {
		color: var(--danger);
		white-space: pre-line;
		overflow-wrap: anywhere;
	}

	.link {
		text-decoration: underline;
	}

	@media (max-width: 900px) {
		.cols {
			grid-template-columns: minmax(0, 1fr);
		}
	}
</style>
