<script lang="ts">
	// Cloud drives (PikPak and others over WebDAV) as read-only folders —
	// docs/ko/design-drives.md.
	import { api, type CloudDrive, type ShareUser } from '#lib/api.ts';
	import Button from '#lib/ui/Button.svelte';
	import Card from '#lib/ui/Card.svelte';
	import Dialog from '#lib/ui/Dialog.svelte';
	import StatusBadge from '#lib/ui/StatusBadge.svelte';
	import Cloud from '@lucide/svelte/icons/cloud';
	import Plus from '@lucide/svelte/icons/plus';

	let { writable, users, host }: { writable: boolean; users: ShareUser[]; host: string } = $props();
	let list = $state<CloudDrive[] | null>(null);
	let error = $state('');
	let notice = $state('');
	let busy = $state(false);
	const msg = (e: unknown) => (e instanceof Error ? e.message : String(e));
	const load = () => api.drives().then((l) => (list = l), (e) => (error = msg(e)));
	$effect(() => {
		load();
		// A new drive answers within seconds; afterwards look now and then.
		let n = 0;
		const t = setInterval(() => (list?.some((d) => d.state === 'waiting') || ++n % 15 === 0) && !document.hidden && load(), 2000);
		return () => clearInterval(t);
	});
	async function act(fn: () => Promise<unknown>, done: string) {
		error = notice = '';
		busy = true;
		try {
			await fn();
			notice = done;
			return true;
		} catch (e) {
			error = msg(e);
			return false;
		} finally {
			busy = false;
			await load();
		}
	}

	const badge = { off: ['unknown', '꺼짐'], waiting: ['warn', '연결하는 중'], connected: ['ok', '연결됨'], down: ['danger', '연결 안 됨'] } as const;
	const volume = '/mnt/drives:/drives:ro,rslave';

	type Form = { old: string; kind: 'pikpak' | 'webdav'; name: string; url: string; path: string; user: string; password: string; hasPassword: boolean; access: CloudDrive['access']; users: string[]; off: boolean };
	let form = $state<Form | null>(null);
	let found = $state<{ names: string[]; count: number } | null>(null);
	let trouble = $state('');
	let testing = $state(false);
	function open(d?: CloudDrive) {
		error = notice = trouble = '';
		found = null;
		form = d
			? { old: d.name, kind: 'webdav', name: d.name, url: d.url, path: d.path, user: d.user, password: '', hasPassword: d.hasPassword, access: d.access, users: [...d.users], off: d.off }
			: { old: '', kind: 'pikpak', name: 'pikpak', url: '', path: '', user: '', password: '', hasPassword: false, access: 'private', users: users.length === 1 ? [users[0].name] : [], off: false };
	}
	function pick(kind: Form['kind']) {
		const f = form!;
		if (f.name === '' || f.name === 'pikpak') f.name = kind === 'pikpak' ? 'pikpak' : '';
		f.kind = kind;
	}
	const body = (f: Form): Partial<CloudDrive> => ({ name: f.name.trim(), url: f.url.trim(), path: f.path.trim(), user: f.user.trim(), password: f.password, access: f.access, users: f.access === 'private' ? f.users : [], off: f.off });
	async function test() {
		found = null;
		trouble = '';
		testing = true;
		try {
			found = await api.testDrive(form!.old, body(form!));
		} catch (e) {
			trouble = msg(e);
		} finally {
			testing = false;
		}
	}
	async function save() {
		const f = form!;
		trouble = '';
		if (await act(() => api.saveDrive(f.old, body(f)), `외부 드라이브 ${f.name.trim()} 을(를) 저장했습니다`)) form = null;
		else trouble = error;
	}
	async function remove(d: CloudDrive) {
		if (!confirm(`외부 드라이브 "${d.name}" 의 연결을 지울까요?\n\n이 NAS 에서만 안 보이게 됩니다. ${d.name} 안의 파일은 그대로입니다.`)) return;
		await act(() => api.deleteDrive(d.name), `외부 드라이브 ${d.name} 의 연결을 지웠습니다`);
	}
	async function copy(text: string) {
		try {
			await navigator.clipboard.writeText(text);
			notice = '복사했습니다';
		} catch {
			error = '복사하지 못했습니다. 글자를 직접 골라 복사하세요';
		}
	}
</script>

<Card title="외부 드라이브">
	<div class="body">
		<p class="caption muted">PikPak 같은 클라우드의 파일을 이 NAS 의 폴더처럼 봅니다. <strong>읽기 전용</strong>이라 여기서는 클라우드의 파일을 지우거나 바꿀 수 없습니다.</p>
		{#each list ?? [] as d (d.name)}
			{@const [status, label] = badge[d.state]}
			<div class="drive">
				<div class="head">
					<Cloud />
					<strong>{d.name}</strong>
					<StatusBadge {status} {label} />
				</div>
				<div class="caption muted wrap">{d.url}{d.path ? ` › ${d.path}` : ''}</div>
				{#if d.error}<div class="caption error">{d.error}</div>{/if}
				{#if !d.off}
					<div class="caption">Windows 에서 <span class="mono">\\{host}\{d.name}</span> <span class="muted">({d.access === 'public-read' ? '누구나 볼 수 있음' : d.users.length ? d.users.join(', ') : '볼 수 있는 사용자 없음'})</span></div>
				{/if}
				<div class="actions">
					<Button disabled={!writable || busy} onclick={() => act(() => api.switchDrive(d.name, d.off), d.off ? `${d.name} 에 연결합니다` : `${d.name} 의 연결을 껐습니다`)}>{d.off ? '연결' : '연결 끄기'}</Button>
					<Button disabled={!writable || busy} onclick={() => open(d)}>편집</Button>
					<Button variant="danger" disabled={!writable || busy} onclick={() => remove(d)}>지우기…</Button>
				</div>
			</div>
		{:else}
			{#if list}<p class="muted">아직 연결한 드라이브가 없습니다.</p>{/if}
		{/each}
		{#if list?.length}
			<details>
				<summary class="caption">Jellyfin 같은 앱에서 보려면</summary>
				<p class="caption muted">앱 편집의 볼륨에 아래 줄을 그대로 넣으세요. 앱 안에서는 <span class="mono">/drives/{list[0].name}</span> 로 보입니다.</p>
				<div class="copy"><code>{volume}</code><Button onclick={() => copy(volume)}>복사</Button></div>
				<p class="caption muted">앱이 영상을 훑을 때도 클라우드의 전송량을 씁니다. 미리보기 그림 만들기는 꺼 두는 것이 좋습니다.</p>
			</details>
		{/if}
		<div><Button disabled={!writable} onclick={() => open()}><Plus /> 드라이브 추가</Button></div>
		{#if error && !form}<p class="error" role="alert">{error}</p>{:else if notice}<p class="ok" role="status">{notice}</p>{/if}
	</div>
</Card>

{#if form}
	<Dialog title={form.old ? `외부 드라이브 ${form.old} 편집` : '외부 드라이브 추가'} wide onclose={() => (form = null)}>
		<div class="form">
			{#if !form.old}
				<div class="seg" role="group" aria-label="종류">
					<button type="button" class:on={form.kind === 'pikpak'} aria-pressed={form.kind === 'pikpak'} onclick={() => pick('pikpak')}>PikPak</button>
					<button type="button" class:on={form.kind === 'webdav'} aria-pressed={form.kind === 'webdav'} onclick={() => pick('webdav')}>다른 WebDAV</button>
				</div>
			{/if}
			{#if form.kind === 'pikpak'}
				<p class="caption muted">PikPak 유료 회원만 됩니다. PikPak 의 설정 › Access & Integrations › WebDAV 를 켜고, 거기에 나오는 주소와 계정을 아래에 옮겨 적으세요.</p>
			{/if}
			<label><span>WebDAV 주소</span><input type="url" bind:value={form.url} placeholder="https://" spellcheck="false" autocomplete="off" /></label>
			{#if /^http:\/\//i.test(form.url.trim())}<p class="caption warn">http:// 주소는 비밀번호와 파일이 암호화되지 않고 오갑니다. https:// 주소가 있으면 그것을 쓰세요.</p>{/if}
			<div class="two">
				<label><span>아이디</span><input bind:value={form.user} autocomplete="off" spellcheck="false" /></label>
				<label><span>비밀번호{form.hasPassword ? ' (비우면 저장된 것 그대로)' : ''}</span><input type="password" bind:value={form.password} autocomplete="new-password" /></label>
			</div>
			<div class="test">
				<Button disabled={!form.url.trim() || testing} onclick={test}>{testing ? '확인하는 중…' : '연결 확인'}</Button>
				{#if found}<span class="caption ok" role="status">{found.count ? `연결됨. 맨 위에 ${found.count}개: ${found.names.join(', ')}${found.count > found.names.length ? ' …' : ''}` : '연결됨. 비어 있는 폴더입니다'}</span>
				{:else if trouble}<span class="caption error" role="alert">{trouble}</span>{/if}
			</div>
			<div class="two">
				{#if !form.old}<label><span>이름 (영문 소문자·숫자·-)</span><input bind:value={form.name} maxlength="31" placeholder="cloud" spellcheck="false" /></label>{/if}
				<label><span>이 폴더만 보기 (비우면 전체)</span><input bind:value={form.path} placeholder="예: 영화" spellcheck="false" /></label>
			</div>
			<fieldset>
				<legend>집 안에서 누가 볼 수 있나</legend>
				<label class="check"><input type="radio" name="access" value="private" bind:group={form.access} /> 고른 공유 사용자만 (권장)</label>
				{#if form.access === 'private'}
					<div class="users">
						{#each users as u (u.name)}
							<label class="check"><input type="checkbox" value={u.name} bind:group={form.users} /> {u.name}</label>
						{:else}
							<span class="caption muted">공유 사용자가 없습니다. "공유 사용자" 카드에서 먼저 만드세요.</span>
						{/each}
						{#if !form.users.length}<span class="caption warn">고른 사용자가 없어 Windows 나 휴대폰에서는 열 수 없습니다. 앱에서는 보입니다.</span>{/if}
					</div>
				{/if}
				<label class="check"><input type="radio" name="access" value="public-read" bind:group={form.access} /> 같은 네트워크의 누구나 (비밀번호 없이)</label>
			</fieldset>
		</div>
		{#snippet actions()}
			<Button onclick={() => (form = null)}>취소</Button>
			<Button variant="primary" disabled={busy || !form?.url.trim() || !form?.name.trim()} onclick={save}>{form?.old ? '저장' : '저장하고 연결'}</Button>
		{/snippet}
	</Dialog>
{/if}

<style>
	.body,
	.form {
		display: grid;
		gap: var(--sp-3);
	}

	.drive {
		display: grid;
		gap: var(--sp-1);
		padding-top: var(--sp-3);
		border-top: 1px solid var(--border);
	}

	.head,
	.test,
	.copy {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--sp-2);
	}

	.actions,
	.users,
	.seg {
		display: flex;
		flex-wrap: wrap;
		gap: var(--sp-2);
	}

	.actions {
		margin-top: var(--sp-1);
	}

	.wrap,
	.mono,
	code {
		overflow-wrap: anywhere;
	}

	.mono,
	code {
		font-family: Consolas, 'Cascadia Mono', Menlo, ui-monospace, monospace;
	}

	details > * + * {
		margin-top: var(--sp-2);
	}

	summary {
		cursor: pointer;
	}

	label:not(.check) {
		display: grid;
		gap: var(--sp-1);
		min-width: 0;
	}

	label > span {
		font-size: var(--fs-caption);
		color: var(--text-muted);
	}

	input:not([type='checkbox'], [type='radio']) {
		width: 100%;
		min-width: 0;
		height: var(--control-h);
		padding: 0 var(--sp-2);
		border: 1px solid var(--border);
		border-radius: var(--r-control);
		background: var(--surface-2);
		color: var(--text);
		font: inherit;
	}

	.two {
		display: grid;
		align-items: end;
		grid-template-columns: repeat(auto-fit, minmax(min(100%, 12rem), 1fr));
		gap: var(--sp-3);
	}

	fieldset {
		display: grid;
		gap: var(--sp-2);
		margin: 0;
		padding: var(--sp-2) var(--sp-3) var(--sp-3);
		border: 1px solid var(--border);
		border-radius: var(--r-control);
	}

	.users {
		padding-left: var(--sp-6);
	}

	.check {
		display: flex;
		align-items: center;
		gap: var(--sp-2);
	}

	.seg button {
		height: var(--control-h);
		padding: 0 var(--sp-3);
		border: 1px solid var(--border);
		border-radius: var(--r-control);
		background: var(--surface-2);
		color: var(--text-muted);
		cursor: pointer;
	}

	.seg button.on {
		border-color: var(--accent);
		color: var(--text);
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

	@media (max-width: 640px) {
		/* iOS zooms in on fields below 16px. */
		input:not([type='checkbox'], [type='radio']) {
			height: 44px;
			font-size: 16px;
		}
	}
</style>
