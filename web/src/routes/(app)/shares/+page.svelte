<script lang="ts">
	// SMB shares and share users — docs/ko/design-shares.md.
	import { bytes } from '#lib/format.ts';
	import { api, type NFSMode, type Share, type ShareAccess, type ShareFolderInfo, type ShareInput, type ShareStorage, type ShareUser } from '#lib/api.ts';
	import DrivesCard from '#lib/components/DrivesCard.svelte';
	import ShareFolderField from '#lib/components/ShareFolderField.svelte';
	import { useArray, useDisks, useShares, useSystem } from '#lib/live.svelte.ts';
	import Card from '#lib/ui/Card.svelte';
	import DataTable from '#lib/ui/DataTable.svelte';
	import Button from '#lib/ui/Button.svelte';
	import StatusBadge from '#lib/ui/StatusBadge.svelte';

	const shares = useShares();
	const system = useSystem();
	const array = useArray();
	let hasCache = $derived(!!array.data?.cache);
	const disks = useDisks();
	let dataDisks = $derived((disks.data ?? []).filter((d) => d.role === 'data'));
	let real = $derived(system.data?.backend === 'snapraid');
	let writable = $derived(!!system.data?.writable);
	const disabledTitle = '변경하려면 로그인하세요';

	let users = $state<ShareUser[]>([]);
	async function loadUsers() {
		if (!real) return;
		users = await api.shareUsers().catch(() => []);
	}
	$effect(() => {
		void real;
		loadUsers();
	});

	const accessLabel: Record<ShareAccess, string> = { private: '비공개', 'public-read': '공개 읽기', public: '공개' };
	const accessHelp: Record<ShareAccess, string> = {
		private: '고른 사용자만 이름과 비밀번호로 접속합니다 (권장)',
		'public-read': '누구나 비밀번호 없이 읽을 수 있고, 고른 사용자만 쓸 수 있습니다',
		public: '같은 네트워크의 누구나 비밀번호 없이 읽고 쓸 수 있습니다'
	};
	let host = $derived(typeof location === 'undefined' ? 'openraid' : location.hostname);

	let error = $state('');
	let notice = $state('');
	async function run(fn: () => Promise<unknown>, done: string) {
		error = notice = '';
		try {
			await fn();
			notice = done;
			await Promise.all([useShares.refresh(), loadUsers()]);
			return true;
		} catch (e) {
			error = e instanceof Error ? e.message : String(e);
			return false;
		}
	}

	// Share form (create or edit).
	type Perm = 'none' | 'read' | 'write';
	let editing = $state<string | null>(null); // share name being edited; null = new
	let form = $state({ name: '', comment: '', access: 'private' as ShareAccess, storage: 'array' as ShareStorage, folder: '', recycle: true, recycleDays: 30, timeMachine: false, timeMachineGB: 0, nfsMode: '' as NFSMode, nfsHosts: '', disks: [] as string[] });
	let editingFolder = $state(''); // the folder of the share being edited (stays)
	let perms = $state<Record<string, Perm>>({});
	function resetForm() {
		editing = null;
		form = { name: '', comment: '', access: 'private', storage: 'array', folder: '', recycle: true, recycleDays: 30, timeMachine: false, timeMachineGB: 0, nfsMode: '' as NFSMode, nfsHosts: '', disks: [] as string[] };
		perms = {};
	}
	function edit(s: Share) {
		editing = s.name;
		form = { name: s.name, comment: s.comment, access: s.access ?? 'private', storage: s.storage ?? 'array', folder: '', recycle: !!s.recycle, recycleDays: s.recycleDays || 30, timeMachine: !!s.timeMachine, timeMachineGB: s.timeMachineGB ?? 0, nfsMode: s.nfsMode ?? '', nfsHosts: (s.nfsHosts ?? []).join(' '), disks: [...(s.disks ?? [])] };
		editingFolder = s.path ?? '';
		perms = {};
		for (const u of s.users ?? []) perms[u] = 'write';
		for (const u of s.readUsers ?? []) perms[u] = 'read';
	}
	function input(): ShareInput {
		const all = Object.entries(perms);
		return {
			name: form.name.trim(),
			comment: form.comment.trim(),
			access: form.access,
			storage: form.storage,
			folder: editing ? undefined : form.folder,
			recycle: form.recycle,
			recycleDays: form.recycleDays,
			timeMachine: form.timeMachine,
			timeMachineGB: form.timeMachine ? form.timeMachineGB : 0,
			nfsMode: form.nfsMode,
			disks: form.storage === 'cache' ? [] : form.disks,
			nfsHosts: form.nfsMode ? form.nfsHosts.split(/[\s,]+/).filter(Boolean) : [],
			users: all.filter(([, p]) => p === 'write').map(([u]) => u),
			readUsers: form.access === 'private' ? all.filter(([, p]) => p === 'read').map(([u]) => u) : []
		};
	}
	async function saveShare() {
		const s = input();
		const ok = editing
			? await run(() => api.updateShare(editing!, s), s.name !== editing ? `공유 이름을 ${editing} → ${s.name}(으)로 바꿨습니다. 폴더와 파일은 그대로입니다 — \\\\${host}\\${s.name}` : `공유 ${editing}을(를) 저장했습니다`)
			: await run(() => api.createShare(s), `공유 ${s.name}을(를) 만들었습니다 — \\\\${host}\\${s.name}`);
		if (ok) resetForm();
	}
	async function emptyBin(s: Share) {
		if (!confirm(`공유 "${s.name}" 의 휴지통(#recycle)을 비울까요?\n\n안의 파일이 완전히 지워지고 되돌릴 수 없습니다.`)) return;
		let freed = 0;
		await run(async () => (freed = (await api.emptyRecycle(s.name)).freed), '');
		if (!error) notice = `공유 ${s.name} 의 휴지통을 비웠습니다 (${bytes(freed)})`;
	}
	let fixing = $state('');
	// The apps' own data has owners the apps need (the server refuses too).
	const appData = (s: Share) => /^\/mnt\/[^/]+\/(appdata|system|domains)(\/|$)/.test(s.path ?? '');
	async function fixOwners(s: Share) {
		if (!confirm(`공유 "${s.name}" 의 권한을 고칠까요?\n\n앱이 다른 계정으로 만든 파일과 폴더를 Windows 에서 지우고 고칠 수 있게 소유자를 바꿉니다. 파일 내용은 그대로입니다.`)) return;
		fixing = s.name;
		let n = 0;
		if (await run(async () => (n = (await api.fixOwners(s.name)).fixed), '')) notice = n ? `공유 ${s.name} 에서 ${n.toLocaleString('ko-KR')}개의 권한을 고쳤습니다` : `공유 ${s.name} 에는 고칠 것이 없습니다`;
		fixing = '';
	}
	async function removeShare(s: Share) {
		if (!confirm(`공유 "${s.name}"을(를) 지울까요?\n\n네트워크 공유만 끝나고, 폴더 ${s.path}와 그 안의 파일은 지워지지 않습니다.`)) return;
		await run(() => api.deleteShare(s.name), `공유 ${s.name}을(를) 지웠습니다 (파일은 그대로)`);
		if (editing === s.name) resetForm();
	}

	// Users.
	let newUser = $state({ name: '', password: '', confirm: '' });
	let pwFor = $state<string | null>(null);
	let pw = $state({ password: '', confirm: '' });
	async function addUser() {
		if (newUser.password !== newUser.confirm) {
			error = '비밀번호 확인이 다릅니다';
			return;
		}
		if (await run(() => api.createShareUser(newUser.name.trim(), newUser.password), `사용자 ${newUser.name}을(를) 만들었습니다`)) {
			newUser = { name: '', password: '', confirm: '' };
		}
	}
	async function changePassword(name: string) {
		if (pw.password !== pw.confirm) {
			error = '비밀번호 확인이 다릅니다';
			return;
		}
		if (await run(() => api.setSharePassword(name, pw.password), `${name}의 비밀번호를 바꿨습니다`)) {
			pwFor = null;
			pw = { password: '', confirm: '' };
		}
	}
	async function removeUser(u: ShareUser) {
		if (!confirm(`사용자 "${u.name}"을(를) 지울까요? 모든 공유에서 빠집니다. 파일은 지워지지 않습니다.`)) return;
		await run(() => api.deleteShareUser(u.name), `사용자 ${u.name}을(를) 지웠습니다`);
	}

	let formValid = $derived(form.name.trim().length > 0);

	// Before a share is made: what it would do to the folder (owner change,
	// overlap with another share). Asked again when the folder changes.
	let preview = $state<ShareFolderInfo | null>(null);
	let previewTimer: ReturnType<typeof setTimeout> | undefined;
	$effect(() => {
		const folder = form.folder || form.name.trim();
		const storage = form.storage;
		clearTimeout(previewTimer);
		preview = null;
		if (editing || !real || !folder) return;
		previewTimer = setTimeout(async () => {
			preview = await api.shareFolder(folder, storage).catch(() => null);
		}, 300);
	});
</script>

<h1 class="page-title">공유</h1>

{#if error}<p class="msg error" role="alert">{error}</p>{/if}
{#if notice}<p class="msg ok" role="status">{notice}</p>{/if}

{#if !real}
	<p class="muted">공유 폴더는 어레이를 만든 뒤에 쓸 수 있습니다. {#if system.data?.backend === 'mock'}지금 보이는 목록은 예시 데이터입니다.{:else}먼저 <a href="/storage">디스크 화면</a>에서 어레이를 만드세요.{/if}</p>
{/if}

<div class="grid">
	<Card title="공유 목록">
		<DataTable caption="공유 목록" columns={[{ label: '이름' }, { label: '접근' }, { label: '사용자' }, { label: '상태' }, { label: '작업', hideLabel: true }]} rows={shares.data ?? []} key={(s) => s.name}>
			{#snippet row(s)}
				<td>
					<strong>{s.name}</strong>
					{#if s.comment}<span class="muted">{` · ${s.comment}`}</span>{/if}
					{#if s.path}<div class="mono muted">\\{host}\{s.name}</div>{/if}
					{#if s.folder && s.folder !== s.name}<div class="mono muted">폴더: {s.path}</div>{/if}
					{#if s.usageAt}<div class="caption muted" title={`${new Date(s.usageAt).toLocaleString('ko-KR')} 에 잼 (하루 한 번)`}>사용 {bytes(s.usedBytes)}</div>{/if}
					{#if s.ownersFixed && s.ownersFixedAt}<div class="caption muted" title="앱이 root 로 만들어 Windows 에서 지울 수 없던 파일입니다 (매일 새벽 확인)">권한 자동 고침 {s.ownersFixed.toLocaleString('ko-KR')}개 · {new Date(s.ownersFixedAt).toLocaleDateString('ko-KR')}</div>{/if}
					{#if s.ownersOther}<div class="caption warn" title="앱마다 필요한 소유자가 다를 수 있어 자동으로는 바꾸지 않습니다">다른 계정의 파일 {s.ownersOther.toLocaleString('ko-KR')}개. Windows 에서 안 지워지면 권한 고치기를 누르세요</div>{/if}
				</td>
				<td>{s.access ? accessLabel[s.access] : 'SMB'}{#if s.storage === 'cache'}<span class="muted">{' · SSD 풀'}</span>{/if}{#if s.recycle && !s.timeMachine}<div class="caption muted">휴지통 {s.recycleDays}일</div>{/if}{#if s.disksOn?.length && dataDisks.length > 1}<div class="caption muted" title={s.disks?.length ? `규칙: ${s.disks.join(', ')}` : '자동 배치'}>{s.disksOn.join(', ')}{s.disks?.length ? ' (지정)' : ''}</div>{/if}{#if s.nfsMode}<div class="caption muted">NFS {s.nfsMode === 'rw' ? '읽기·쓰기' : '읽기 전용'}</div>{/if}{#if s.timeMachine}<div class="caption muted">Time Machine{s.timeMachineGB ? ` ${s.timeMachineGB}GB` : ''}</div>{/if}</td>
				<td class="caption">
					{#if (s.users ?? []).length}<div>읽기·쓰기: {(s.users ?? []).join(', ')}</div>{/if}
					{#if (s.readUsers ?? []).length}<div>읽기: {(s.readUsers ?? []).join(', ')}</div>{/if}
					{#if s.access === 'private' && !(s.users ?? []).length && !(s.readUsers ?? []).length}<span class="warn">아무도 접근할 수 없음</span>{/if}
				</td>
				<td>
					{#if s.exists === false}<StatusBadge status="warn" label={s.storage === 'cache' ? 'SSD 풀 없음' : '어레이 정지'} />{:else}<StatusBadge status="ok" label="공유 중" />{/if}
				</td>
				<td class="actions">
					{#if real}
						<Button disabled={!writable} title={!writable ? disabledTitle : undefined} onclick={() => edit(s)}>편집</Button>
						{#if s.recycle}<Button disabled={!writable || s.exists === false} title="휴지통의 파일을 지금 완전히 지웁니다" onclick={() => emptyBin(s)}>휴지통 비우기…</Button>{/if}
						{#if !appData(s)}<Button disabled={!writable || s.exists === false || !!fixing} title="Windows 에서 지우거나 고칠 수 없는 파일이 있을 때 씁니다" onclick={() => fixOwners(s)}>{fixing === s.name ? '고치는 중…' : '권한 고치기…'}</Button>{/if}
						<Button variant="danger" disabled={!writable} title={!writable ? disabledTitle : undefined} onclick={() => removeShare(s)}>지우기…</Button>
					{/if}
				</td>
			{/snippet}
		</DataTable>
		{#if real && (shares.data ?? []).length === 0}<p class="muted empty">아직 공유가 없습니다. 아래 "새 공유"에서 만드세요.</p>{/if}
	</Card>

	{#if real}
		<Card title={editing ? `공유 편집: ${editing}` : '새 공유'}>
			<form class="form" onsubmit={(e) => { e.preventDefault(); saveShare(); }}>
				<label>
					<span class="caption muted">이름 (Windows 에서 \\{host}\이름 으로 보임{editing ? ' — 바꿔도 폴더와 파일은 그대로' : ''})</span>
					<input bind:value={form.name} disabled={!writable} placeholder="photos" maxlength="64" />
				</label>
				{#if hasCache || form.storage === 'cache'}
					<label>
						<span class="caption muted">저장 위치{editing ? ' (만든 뒤에는 바꿀 수 없음)' : ''}</span>
						<select bind:value={() => form.storage, (v) => ((form.storage = v), (form.folder = ''))} disabled={!!editing || !writable}>
							<option value="array">어레이 — 패리티로 보호 (권장)</option>
							<option value="cache">SSD 풀 — 빠름, 패리티 보호 없음</option>
						</select>
					</label>
				{/if}
				<div class="label">
					<span class="caption muted">위치 (공유할 폴더){editing ? ' — 만든 뒤에는 바꿀 수 없음' : ''}</span>
					{#if editing}
						<output class="mono path">{editingFolder}</output>
					{:else}
						<ShareFolderField bind:value={form.folder} name={form.name} storage={form.storage} disabled={!writable} />
					{/if}
				</div>
				{#if preview?.exists && preview.entries > 0}
					<p class="caption warn">이미 있는 폴더입니다. 안의 파일·폴더 {preview.entries.toLocaleString('ko-KR')}{preview.more ? '개 이상' : '개'}의 소유자를 nobody:users 로 바꿔 Windows 에서 쓸 수 있게 합니다 (파일 내용은 그대로).</p>
				{/if}
				{#if preview && preview.overlaps.length}
					<p class="caption warn">공유 {preview.overlaps.join(', ')}와(과) 폴더가 겹칩니다. 같은 파일이 두 공유에 보이고, 접근 권한이 다르면 헷갈릴 수 있습니다.</p>
				{/if}
				<label>
					<span class="caption muted">설명 (선택)</span>
					<input bind:value={form.comment} disabled={!writable} maxlength="200" />
				</label>
				<label class="check">
					<input type="checkbox" bind:checked={form.recycle} disabled={!writable} />
					<span>휴지통 — 네트워크에서 지운 파일을 <span class="mono">#recycle</span> 폴더에
						<select bind:value={form.recycleDays} disabled={!writable || !form.recycle} aria-label="휴지통 보관 기간">
							{#each [...new Set([7, 14, 30, 60, 90, 180, 365, form.recycleDays])].sort((a, b) => a - b) as d (d)}<option value={d}>{d}일</option>{/each}
						</select>
						보관한 뒤 지웁니다</span>
				</label>
				<label class="check">
					<input type="checkbox" bind:checked={form.timeMachine} disabled={!writable} />
					<span>Mac 의 Time Machine 백업 디스크로 쓰기 — 최대
						<select bind:value={form.timeMachineGB} disabled={!writable || !form.timeMachine} aria-label="Time Machine 최대 크기">
							{#each [...new Set([0, 250, 500, 1000, 2000, 4000, form.timeMachineGB])].sort((a, b) => a - b) as g (g)}<option value={g}>{g ? (g >= 1000 ? `${g / 1000}TB` : `${g}GB`) : '제한 없음'}</option>{/each}
						</select></span>
				</label>
				{#if form.storage !== 'cache' && dataDisks.length > 1}
					<fieldset class="disks">
						<legend class="caption muted">새 파일을 둘 디스크 (고르지 않으면 자동)</legend>
						{#each dataDisks as d (d.name)}
							<label class="check"><input type="checkbox" value={d.name} bind:group={form.disks} disabled={!writable} /> {d.name} <span class="muted caption">{bytes(Math.max(0, d.sizeBytes - d.usedBytes))} 남음</span></label>
						{/each}
						{#if form.disks.length}<p class="caption muted">이미 다른 디스크에 있는 파일은 옮기지 않습니다. 그 디스크의 이 공유 폴더가 비어 있지 않으면 그 폴더 안의 하위 폴더에는 계속 쓸 수 있습니다.</p>{/if}
					</fieldset>
				{/if}
				<label>
					<span class="caption muted">NFS (리눅스, 미디어 플레이어용)</span>
					<select bind:value={form.nfsMode} disabled={!writable}>
						<option value="">쓰지 않음</option>
						<option value="ro">읽기 전용</option>
						<option value="rw">읽기·쓰기</option>
					</select>
				</label>
				{#if form.nfsMode}
					<label>
						<span class="caption muted">NFS 로 접속할 수 있는 주소 (비우면 집 안 네트워크 전체)</span>
						<input bind:value={form.nfsHosts} placeholder="예: 192.168.0.30 192.168.0.0/24" disabled={!writable} />
					</label>
					<p class="caption warn">NFS 에는 비밀번호가 없습니다. 위 주소에서는 누구나 이 공유를 {form.nfsMode === 'rw' ? '읽고 고칠' : '읽을'} 수 있고, 위의 사용자 권한은 NFS 에 적용되지 않습니다. 연결 주소: <span class="mono">{host}:{form.storage === 'cache' ? '/mnt/cache' : '/mnt/user'}/{form.folder || form.name || '공유이름'}</span></p>
				{/if}
				{#if form.timeMachine}<p class="caption muted">Mac 의 시스템 설정 › Time Machine › 백업 디스크 추가에 이 공유가 나타납니다. 이 공유에서는 휴지통이 꺼집니다 (Time Machine 이 지우는 오래된 백업이 쌓이지 않도록).</p>{/if}
				<label>
					<span class="caption muted">접근</span>
					<select bind:value={form.access} disabled={!writable}>
						<option value="private">비공개 — 사용자만 (권장)</option>
						<option value="public-read">공개 읽기</option>
						<option value="public">공개 — 누구나 읽기·쓰기</option>
					</select>
				</label>
				<p class="caption muted">{accessHelp[form.access]}</p>
				{#if form.access !== 'private'}
					<p class="caption warn">Windows 10/11 은 비밀번호 없는(게스트) 접속을 기본으로 막습니다. Windows 에서 쓸 공유는 비공개로 만들고 사용자를 지정하세요.</p>
				{/if}
				<fieldset>
					<legend class="caption muted">사용자 권한</legend>
					{#if users.length === 0}
						<p class="caption muted">사용자가 없습니다. 아래에서 먼저 만드세요.</p>
					{/if}
					{#each users as u (u.name)}
						<label class="perm">
							<span>{u.name}</span>
							<select bind:value={() => perms[u.name] ?? 'none', (v) => (perms[u.name] = v)} disabled={!writable} aria-label="{u.name} 권한">
								<option value="none">{form.access === 'private' ? '접근 안 됨' : '기본 (누구나와 같음)'}</option>
								{#if form.access === 'private'}<option value="read">읽기</option>{/if}
								{#if form.access !== 'public'}<option value="write">읽기·쓰기</option>{/if}
							</select>
						</label>
					{/each}
				</fieldset>
				<div class="form-actions">
					{#if editing}<Button onclick={resetForm}>취소</Button>{/if}
					<Button variant="primary" type="submit" disabled={!writable || !formValid} title={!writable ? disabledTitle : undefined}>{editing ? '저장' : '공유 만들기'}</Button>
				</div>
			</form>
		</Card>

		<Card title="공유 사용자">
			<DataTable caption="공유 사용자" columns={[{ label: '이름' }, { label: '비밀번호' }, { label: '열 수 있는 공유' }, { label: '작업', hideLabel: true }]} rows={users} key={(u) => u.name}>
				{#snippet row(u)}
					<td><strong>{u.name}</strong></td>
					<td>{#if u.hasPassword}<StatusBadge status="ok" label="설정됨" />{:else}<StatusBadge status="warn" label="없음" />{/if}</td>
					<td class="caption">{u.shares.join(', ') || '—'}</td>
					<td class="actions">
						{#if pwFor === u.name}
							<input type="password" bind:value={pw.password} placeholder="새 비밀번호" autocomplete="new-password" aria-label="새 비밀번호" />
							<input type="password" bind:value={pw.confirm} placeholder="확인" autocomplete="new-password" aria-label="비밀번호 확인" />
							<Button onclick={() => changePassword(u.name)} disabled={pw.password.length < 8}>바꾸기</Button>
							<Button onclick={() => (pwFor = null)}>취소</Button>
						{:else}
							<Button disabled={!writable} title={!writable ? disabledTitle : undefined} onclick={() => { pwFor = u.name; pw = { password: '', confirm: '' }; }}>비밀번호…</Button>
							<Button variant="danger" disabled={!writable} title={!writable ? disabledTitle : undefined} onclick={() => removeUser(u)}>지우기…</Button>
						{/if}
					</td>
				{/snippet}
			</DataTable>
			<form class="add-user" onsubmit={(e) => { e.preventDefault(); addUser(); }}>
				<input bind:value={newUser.name} placeholder="이름 (영문 소문자)" disabled={!writable} aria-label="새 사용자 이름" maxlength="32" />
				<input type="password" bind:value={newUser.password} placeholder="비밀번호 (8자 이상)" autocomplete="new-password" disabled={!writable} aria-label="새 사용자 비밀번호" />
				<input type="password" bind:value={newUser.confirm} placeholder="비밀번호 확인" autocomplete="new-password" disabled={!writable} aria-label="비밀번호 확인" />
				<Button type="submit" disabled={!writable || !newUser.name.trim() || newUser.password.length < 8} title={!writable ? disabledTitle : undefined}>사용자 추가</Button>
			</form>
			<p class="caption muted">이 이름과 비밀번호로 Windows 탐색기(\\{host})나 macOS Finder(smb://{host})에서 접속합니다. NAS 관리용 계정이 아닙니다.</p>
		</Card>

		<DrivesCard {writable} {users} {host} />
	{/if}
</div>

<style>
	.disks {
		border: 0;
		padding: 0;
		margin: 0;
		display: flex;
		flex-wrap: wrap;
		gap: var(--sp-1) var(--sp-3);
	}

	label.check {
		display: flex;
		align-items: center;
		gap: var(--sp-2);
		flex-direction: row;
	}

	label.check select {
		width: auto;
		display: inline-block;
		margin: 0 var(--sp-1);
	}

	.page-title {
		font-size: var(--fs-page-title);
		font-weight: var(--fw-semibold);
		margin-bottom: var(--sp-4);
	}

	/* Share list on its own row; below it the form and the user table share the
	   width, the table taking more so its buttons fit without a scrollbar.
	   On narrow screens each card gets its own row. */
	.grid {
		display: flex;
		flex-wrap: wrap;
		gap: var(--sp-4);
		align-items: flex-start;
	}
	.grid > :global(*) {
		flex: 1 1 26rem;
		min-width: 0;
	}
	.grid > :global(:first-child) {
		flex-basis: 100%;
	}
	.grid > :global(:last-child:not(:first-child)) {
		flex: 1.6 1 34rem;
	}

	.msg {
		margin-bottom: var(--sp-3);
		padding: var(--sp-2) var(--sp-3);
		border-radius: var(--r-control);
		border: 1px solid var(--border);
	}

	.msg.error {
		border-color: var(--danger);
		color: var(--danger);
	}

	.msg.ok {
		border-color: var(--ok);
	}

	.caption {
		font-size: var(--fs-caption);
	}

	.warn {
		color: var(--warn);
	}

	.mono {
		font-family: Consolas, 'Cascadia Mono', Menlo, ui-monospace, monospace; /* Korean Windows fonts draw \ as ₩ */
		font-size: var(--fs-caption);
	}

	.empty {
		margin-top: var(--sp-3);
	}

	.actions {
		display: flex;
		flex-wrap: wrap;
		justify-content: flex-end;
		gap: var(--sp-2);
	}

	.form {
		display: grid;
		gap: var(--sp-3);
	}

	.form label,
	.form .label {
		display: grid;
		gap: var(--sp-1);
	}

	.path {
		padding: var(--sp-1) var(--sp-3);
		border: 1px solid var(--border);
		border-radius: var(--r-control);
		overflow-wrap: anywhere;
	}

	fieldset {
		border: 1px solid var(--border);
		border-radius: var(--r-control);
		padding: var(--sp-2) var(--sp-3);
		display: grid;
		gap: var(--sp-2);
	}

	/* A checkbox sits on the line with its text (.form label is a grid). */
	.form label.check {
		display: flex;
	}

	.form label.check input[type='checkbox'] {
		height: auto;
		padding: 0;
		flex: none;
	}

	.form label.perm {
		grid-template-columns: 1fr auto;
		align-items: center;
	}

	.form-actions {
		display: flex;
		justify-content: flex-end;
		gap: var(--sp-2);
	}

	.add-user {
		display: flex;
		flex-wrap: wrap;
		gap: var(--sp-2);
		margin: var(--sp-3) 0 var(--sp-2);
	}

	.add-user input {
		flex: 1 1 10rem;
	}

	input,
	select {
		height: var(--control-h);
		padding: 0 var(--sp-2);
		border: 1px solid var(--border);
		border-radius: var(--r-control);
		background: var(--surface-2);
		color: var(--text);
		font: inherit;
		min-width: 0;
	}

	input:disabled,
	select:disabled {
		opacity: var(--disabled-opacity);
	}
</style>
