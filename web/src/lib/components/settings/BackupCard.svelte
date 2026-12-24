<script lang="ts">
	// Download the settings as one file, or bring them back: choose a file,
	// see what it changes, confirm.
	import { api, type RestorePreview } from '#lib/api.ts';
	import Card from '#lib/ui/Card.svelte';
	import Button from '#lib/ui/Button.svelte';

	let { writable }: { writable: boolean } = $props();
	let tls = $state(false);
	let file = $state<File | null>(null);
	let preview = $state<RestorePreview | null>(null);
	let understood = $state(false);
	let busy = $state(false);
	let error = $state('');
	let notice = $state('');

	async function choose(e: Event) {
		const input = e.currentTarget as HTMLInputElement;
		file = input.files?.[0] ?? null;
		input.value = ''; // choosing the same file again must work
		preview = null;
		understood = false;
		error = notice = '';
		if (!file) return;
		try {
			preview = await api.restoreConfig(file, false);
		} catch (err) {
			error = err instanceof Error ? err.message : String(err);
		}
	}
	async function restore() {
		if (!file) return;
		busy = true;
		error = '';
		try {
			await api.restoreConfig(file, true);
			preview = null;
			notice = '복원했습니다. 몇 초 동안 관리 프로그램이 다시 시작합니다. 잠시 뒤 이 페이지를 새로 고치세요.';
		} catch (err) {
			error = err instanceof Error ? err.message : String(err);
		} finally {
			busy = false;
		}
	}
</script>

<Card title="설정 내려받기">
	<div class="form">
		<p class="muted">공유, 공유 사용자, 앱, 알림, 어레이 구성, 다른 NAS 로 백업하는 작업을 파일 하나로 저장합니다. 부팅 USB 가 고장 나면 새 USB 에서 이 파일로 되돌릴 수 있습니다. 공유 폴더의 파일과 앱 데이터는 들어 있지 않습니다.</p>
		<p class="muted">같은 USB 에 새 버전을 다시 쓸 때는 이 파일이 없어도 됩니다. 관리자 계정과 모든 설정이 자동으로 돌아옵니다. USB 를 남에게 줄 때는 USB 전체를 지우세요. 빠른 포맷으로는 설정이 남습니다.</p>
		<p class="caption warn">공유 사용자 비밀번호 정보와 앱 비밀번호가 들어 있습니다. 안전한 곳에 보관하세요. 백업 작업의 비밀번호는 들어 있지 않습니다.</p>
		<label class="check caption"><input type="checkbox" bind:checked={tls} /> HTTPS 인증서와 개인 키, 도메인 토큰도 넣기</label>
		<div class="actions"><a class="btn" href={`/api/v1/system/config-backup${tls ? '?tls=1' : ''}`} download>내려받기</a></div>
	</div>
</Card>

<Card title="설정 복원">
	<div class="form">
		{#if preview}
			<p><strong>{preview.hostname}</strong> 에서 {new Date(preview.created).toLocaleString('ko-KR')} 에 만든 백업</p>
			<div>
				<span class="caption muted">복원하는 것</span>
				<ul>{#each preview.restores as x}<li>{x}</li>{/each}</ul>
			</div>
			<div>
				<span class="caption muted">지금 그대로 두는 것</span>
				<ul>{#each preview.keeps as x}<li>{x}</li>{/each}</ul>
			</div>
			{#each preview.warnings as x}<p class="caption warn">{x}</p>{/each}
			<label class="check caption"><input type="checkbox" bind:checked={understood} /> 지금 설정을 백업의 설정으로 바꿉니다</label>
			<div class="actions">
				<Button onclick={() => (preview = null)}>취소</Button>
				<Button variant="primary" disabled={!understood || busy} onclick={restore}>복원</Button>
			</div>
		{:else}
			<p class="muted">백업 파일을 고르면 무엇이 바뀌는지 먼저 보여 줍니다. 디스크를 포맷하거나 파일을 지우지 않습니다.</p>
			<div class="actions"><label class="btn file" class:off={!writable}><input type="file" accept=".gz,application/gzip" disabled={!writable} onchange={choose} />백업 파일 고르기…</label></div>
		{/if}
		{#if error}<p class="caption error" role="alert">{error}</p>{/if}
		{#if notice}<p class="caption ok" role="status">{notice}</p>{/if}
	</div>
</Card>

<style>
	.form {
		display: grid;
		grid-template-columns: minmax(0, 1fr);
		gap: var(--sp-3);
	}

	p,
	ul {
		margin: 0;
	}

	ul {
		padding-left: var(--sp-4);
	}

	.check {
		display: flex;
		gap: var(--sp-2);
		align-items: flex-start;
	}

	.actions {
		display: flex;
		justify-content: flex-end;
		gap: var(--sp-2);
	}

	.btn {
		padding: var(--sp-1) var(--sp-3);
		border: 1px solid var(--border);
		border-radius: var(--r-control);
		background: var(--surface-2);
		color: var(--text);
		font-weight: var(--fw-semibold);
		text-decoration: none;
		cursor: pointer;
	}

	.file {
		position: relative;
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
