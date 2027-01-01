<script lang="ts">
	// The VM's screen in the browser (noVNC, loaded only when opened): a
	// dialog over the VM page, or a page of its own (/console?vm=…) for a
	// separate window or tab.
	import Button from '#lib/ui/Button.svelte';

	let { name, windows = false, standalone = false, onclose = () => {} }: { name: string; windows?: boolean; standalone?: boolean; onclose?: () => void } = $props();
	let screen: HTMLDivElement;
	let dialog: HTMLElement;
	let status = $state('연결하는 중…');
	type Client = { disconnect(): void; sendCtrlAltDel(): void; focus(): void };
	let rfb = $state.raw<Client | null>(null);

	$effect(() => {
		let gone = false;
		let c: Client | null = null;
		if (!standalone) (dialog as HTMLDialogElement).showModal();
		import('@novnc/novnc/lib/rfb.js').then(
			(mod) => {
				if (gone) return;
				// CommonJS: the class may be one level down.
				const m = mod.default as unknown as { default?: typeof mod.default };
				const RFB = m.default ?? mod.default;
				const r = new RFB(screen, `${location.protocol === 'https:' ? 'wss' : 'ws'}://${location.host}/api/v1/vms/${encodeURIComponent(name)}/console`);
				r.scaleViewport = true;
				r.addEventListener('connect', () => ((status = ''), r.focus()));
				r.addEventListener('disconnect', () => (status = '연결이 끊겼습니다 — VM 이 꺼졌거나 다시 시작했습니다'));
				rfb = c = r;
			},
			() => (status = '콘솔을 불러오지 못했습니다')
		);
		return () => {
			gone = true;
			c?.disconnect();
		};
	});

	const url = $derived(`/console?vm=${encodeURIComponent(name)}`);
	// Opens the screen in its own window and closes this one: one viewer
	// at a time keeps the keyboard and mouse in one place.
	function popOut() {
		window.open(url, `vm-${name}`, 'popup,width=1280,height=860');
		(dialog as HTMLDialogElement).close();
	}
	function newTab() {
		window.open(url, '_blank');
		(dialog as HTMLDialogElement).close();
	}
	const fullscreen = () => screen.requestFullscreen?.().then(() => rfb?.focus(), () => {});
</script>

<svelte:head>{#if standalone}<title>{name} 화면 · OpenRAID</title>{/if}</svelte:head>

<svelte:element this={standalone ? 'main' : 'dialog'} bind:this={dialog} class="box" class:standalone {onclose} oncancel={(e: Event) => e.preventDefault()} aria-label={`${name} 화면`}>
	<header>
		<strong>{name}</strong>
		<span class="muted" role="status">{status}</span>
		<span class="grow"></span>
		<Button disabled={!rfb || !!status} onclick={() => rfb?.sendCtrlAltDel()}>Ctrl+Alt+Del</Button>
		<Button disabled={!rfb || !!status} onclick={fullscreen}>전체 화면</Button>
		{#if !standalone}
			<Button onclick={popOut}>새 창</Button>
			<Button onclick={newTab}>새 탭</Button>
			<Button onclick={() => (dialog as HTMLDialogElement).close()}>닫기</Button>
		{/if}
	</header>
	{#if windows}
		<details class="hint">
			<summary>Windows 설치 중 "설치할 드라이브"가 비어 있으면</summary>
			<p>VM 설정의 "VirtIO 드라이버 자동으로 넣기"가 켜져 있으면 디스크가 바로 보입니다. 비어 있으면 VM 을 끄고 켜거나, 아래처럼 직접 고르세요.</p>
			<ol>
				<li>"드라이버 로드" → "찾아보기"를 누릅니다.</li>
				<li>virtio-win CD → <code>viostor</code> → <code>w11</code> (Windows 10 은 <code>w10</code>) → <code>amd64</code> 를 고르고 "확인".</li>
				<li>"Red Hat VirtIO SCSI controller"를 고르고 "다음" — 디스크가 나타납니다.</li>
				<li>설치가 끝나면 Windows 안에서 virtio-win CD 의 <code>virtio-win-guest-tools.exe</code> 를 실행해 네트워크·나머지 드라이버를 한 번에 설치하세요.</li>
			</ol>
		</details>
	{/if}
	<div class="screen" bind:this={screen}></div>
</svelte:element>

<style>
	.box {
		width: min(96vw, 80rem);
		height: 92vh;
		padding: 0;
		border: 1px solid var(--border);
		border-radius: var(--r-card);
		background: var(--surface);
		color: var(--text);
	}

	.standalone {
		width: 100vw;
		height: 100vh;
		border: 0;
		border-radius: 0;
		display: flex;
		flex-direction: column;
	}

	.box:global([open]) {
		display: flex;
		flex-direction: column;
	}

	header {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--sp-2);
		padding: var(--sp-2) var(--sp-3);
	}

	.hint {
		padding: 0 var(--sp-3) var(--sp-2);
		font-size: 0.875rem;
	}

	.hint ol {
		margin: var(--sp-1) 0 0;
		padding-left: 1.25rem;
	}

	.grow {
		flex: 1;
	}

	.screen {
		flex: 1;
		min-height: 0;
		background: #000;
	}
</style>
