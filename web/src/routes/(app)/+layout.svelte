<script lang="ts">
	// App shell — DESIGN_GUIDE.md §2: accent line, header, tabs, content, footer.
	import { page } from '$app/state';
	import { useArray, useDisks, useJobs, useSystem } from '#lib/live.svelte.ts';
	import { health } from '#lib/health.ts';
	import { ago, eta, jobKindLabel, rate } from '#lib/format.ts';
	import { api, type AuthStatus } from '#lib/api.ts';
	import X from '@lucide/svelte/icons/x';
	import StatusBadge from '#lib/ui/StatusBadge.svelte';
	import PowerDialog from '#lib/components/PowerDialog.svelte';
	import UsageBar from '#lib/ui/UsageBar.svelte';
	import Search from '@lucide/svelte/icons/search';
	import Bell from '@lucide/svelte/icons/bell';
	import Power from '@lucide/svelte/icons/power';
	import ChevronRight from '@lucide/svelte/icons/chevron-right';
	import RotateCw from '@lucide/svelte/icons/rotate-cw';
	import LogOut from '@lucide/svelte/icons/log-out';
	import Menu from '@lucide/svelte/icons/menu';
	import Sun from '@lucide/svelte/icons/sun';
	import Moon from '@lucide/svelte/icons/moon';
	import { theme, toggleTheme } from '#lib/theme.svelte.ts';
	import type { LayoutProps } from './$types';

	let { children }: LayoutProps = $props();

	// Not logged in (and not this machine): the login page. Requests would
	// also redirect on 401; checking first avoids a flash of empty panels.
	let auth = $state<AuthStatus | null>(null);
	$effect(() => {
		api.authStatus().then((s) => {
			auth = s;
			if (s.enabled && !s.loggedIn && (!s.trusted || s.setupRequired)) {
				location.assign(`/login?next=${encodeURIComponent(location.pathname)}`);
			}
		}, () => {});
	});
	async function logout() {
		await api.logout().catch(() => {});
		location.assign('/login');
	}

	const system = useSystem();
	const array = useArray();
	const disks = useDisks();
	const jobs = useJobs();

	let running = $derived((jobs.data ?? []).find((j) => j.state === 'running') ?? null);

	// When a job ends (sync, stop, start…) the array changed: fetch it now
	// instead of waiting for the next poll.
	let lastRunningId: string | null = null;
	$effect(() => {
		const id = running?.id ?? null;
		if (lastRunningId && id !== lastRunningId) {
			useArray.refresh();
			useDisks.refresh();
		}
		lastRunningId = id;
	});
	let cancelling = $state(false);
	async function cancelRunning() {
		if (!running) return;
		cancelling = true;
		try {
			await api.cancelJob(running.id);
			await useJobs.refresh();
		} finally {
			cancelling = false;
		}
	}

	const tabs = [
		{ href: '/', label: '대시보드' },
		{ href: '/storage', label: '디스크' },
		{ href: '/shares', label: '공유폴더' },
		{ href: '/apps', label: 'Docker' },
		{ href: '/vms', label: 'VM' },
		{ href: '/system', label: '설정' }
	];

	const isActive = (href: string) =>
		href === '/' ? page.url.pathname === '/' : page.url.pathname.startsWith(href);

	let h = $derived(health(array.data, disks.data, system.data?.configSource, system.data?.configWarnings ?? []));
	let menuOpen = $state(false); // narrow screens: everything in one menu
	let powerOpen = $state(false);
	let issuesOpen = $state(false); // the badge's list of warnings
	let power = $state<'reboot' | 'shutdown' | null>(null);
	function closeMenus() {
		menuOpen = powerOpen = issuesOpen = false;
	}
	function askPower(what: 'reboot' | 'shutdown') {
		closeMenus();
		power = what;
	}
	let themeLabel = $derived(theme.value === 'dark' ? '라이트 테마로 전환' : '다크 테마로 전환');

	let jobText = $derived.by(() => {
		if (!running) return '';
		const p = running.progress;
		const parts = [jobKindLabel[running.kind] ?? running.kind];
		if (p.indefinite) parts.push(p.message || '준비 중');
		else {
			parts.push(`${Math.floor(p.percent)}%`);
			if (p.bytesPerSec > 0) parts.push(rate(p.bytesPerSec));
			if (p.etaNs > 0 && p.percent < 100) parts.push(`남은 시간 ${eta(p.etaNs)}`);
		}
		if (running.trigger === 'schedule') parts.push('예약 작업');
		return parts.join(' · ');
	});

	let arrayText = $derived.by(() => {
		if (array.error) return '서버에 연결할 수 없음';
		if (!array.data) return '불러오는 중…';
		const state = { started: '어레이 시작됨', stopped: '어레이 중지됨', degraded: '어레이 성능 저하', syncing: '어레이 동기화 중' }[array.data.state];
		if (array.data.dataDisks === 0) return `어레이 미구성 · 디스크 ${disks.data?.length ?? 0}개 감지`;
		if (array.data.stoppedByUser) return '어레이 정지됨 (수동) — 대시보드에서 다시 시작할 수 있습니다';
		if (array.data.parityMode === 'none') return `${state} · ${array.data.mirrors?.length ? '' : '패리티 없음 — '}보호되지 않음`;
		if (array.data.parityMode === 'mirror') return `${state} · 미러 ${array.data.protected ? '정상' : '— 지금은 보호되지 않음'}`;
		const snap = array.data.snapshot;
		if (snap) {
			const sync = snap.lastSync ? `마지막 동기화 ${ago(snap.lastSync)}` : '동기화 기록 없음';
			const pending = snap.checkedAt ? ` · 동기화 후 변경 ${snap.pendingChanges}개` : '';
			return `${state} · ${sync}${pending}`;
		}
		return state;
	});
</script>

<svelte:head>
	<title>{system.data?.hostname ?? 'OpenRAID'} · OpenRAID</title>
</svelte:head>

<svelte:window
	onclick={(e) => {
		if (!(e.target as Element).closest?.('[data-menu]')) closeMenus();
	}}
	onkeydown={(e) => {
		if (e.key === 'Escape') closeMenus();
	}}
/>

{#snippet powerItems()}
	{#if auth?.loggedIn}
		<li><button type="button" onclick={logout}><LogOut /> 로그아웃</button></li>
		<li class="menu__line" role="separator"></li>
	{/if}
	<li><button type="button" disabled={!system.data?.writable || !!running} onclick={() => askPower('reboot')}><RotateCw /> 다시 시작</button></li>
	<li><button type="button" class="danger" disabled={!system.data?.writable || !!running} onclick={() => askPower('shutdown')}><Power /> 종료</button></li>
	{#if running}<li class="menu__note">작업이 끝난 뒤에 할 수 있습니다</li>{/if}
{/snippet}

{#if power}<PowerDialog what={power} onclose={() => (power = null)} />{/if}

<div class="shell">
	<header class="header">
		<div class="header__inner">
			<a href="/" class="brand" aria-label="OpenRAID 대시보드">
				<span class="logo" aria-hidden="true">OR</span>
			</a>
			<div class="server">
				<span class="server__name">{system.data?.hostname ?? '…'}</span>
				<span class="muted server__state">· 가동 중</span>
				{#if h.issues.length}
					<!-- the badge opens the list; each warning goes to the page that shows it -->
					<div class="issues" data-menu>
						<button
							type="button"
							class="issues__btn"
							aria-label={`${h.label} ${h.issues.length}개 보기`}
							aria-expanded={issuesOpen}
							aria-controls="issues-menu"
							onclick={() => (issuesOpen = !issuesOpen)}
						>
							<StatusBadge status={h.status} label={h.issues.length > 1 ? `${h.label} ${h.issues.length}` : h.label} />
						</button>
						{#if issuesOpen}
							<ul class="menu menu--issues" id="issues-menu">
								{#each h.issues as text, i (i)}
									<li><a href={h.links[i]} onclick={closeMenus}><span class="issues__text">{text}</span><ChevronRight /></a></li>
								{/each}
							</ul>
						{/if}
					</div>
				{:else}
					<StatusBadge status={h.status} label={h.label} />
				{/if}
			</div>

			<div class="header__actions icon-md">
				<button type="button" class="icon-btn" aria-label="검색"><Search /></button>
				<button type="button" class="icon-btn" aria-label={themeLabel} title={themeLabel} onclick={toggleTheme}>
					{#if theme.value === 'dark'}<Sun />{:else}<Moon />{/if}
				</button>
				<button type="button" class="icon-btn" aria-label="알림"><Bell /></button>
				<div class="power" data-menu>
					<button
						type="button"
						class="icon-btn"
						aria-label="로그아웃, 다시 시작, 종료"
						title="로그아웃 · 다시 시작 · 종료"
						aria-expanded={powerOpen}
						aria-controls="power-menu"
						onclick={() => (powerOpen = !powerOpen)}
					>
						<Power />
					</button>
					{#if powerOpen}
						<ul class="menu" id="power-menu">
							{#if auth?.loggedIn && auth.username}<li class="menu__note">{auth.username}</li>{/if}
							{@render powerItems()}
						</ul>
					{/if}
				</div>
			</div>
			<div class="header__menu icon-md" data-menu>
				<button
					type="button"
					class="icon-btn"
					aria-label="메뉴"
					aria-expanded={menuOpen}
					aria-controls="header-menu"
					onclick={() => (menuOpen = !menuOpen)}
				>
					<Menu />
				</button>
				{#if menuOpen}
					<ul class="menu" id="header-menu">
						<li><button type="button"><Search /> 검색</button></li>
						<li>
							<button type="button" onclick={toggleTheme}>
								{#if theme.value === 'dark'}<Sun />{:else}<Moon />{/if}
								{themeLabel}
							</button>
						</li>
						<li><button type="button"><Bell /> 알림</button></li>
						<li class="menu__line" role="separator"></li>
						{@render powerItems()}
					</ul>
				{/if}
			</div>
		</div>

		<nav class="tabs" aria-label="주 메뉴">
			<div class="tabs__inner">
				{#each tabs as t (t.href)}
					<a href={t.href} class="tab" aria-current={isActive(t.href) ? 'page' : undefined}>{t.label}</a>
				{/each}
			</div>
		</nav>
	</header>

	<main class="content">
		{@render children()}
	</main>

	<footer class="footer">
		<div class="footer__inner">
			{#if running}
				<span class="footer__text" role="status">{jobText}</span>
				<div class="footer__bar">
					<!-- progress, not usage: thresholds above 100 keep it in the neutral ok color -->
					<UsageBar value={running.progress.indefinite ? 0 : running.progress.percent} thin warnAt={101} dangerAt={101} />
				</div>
				{#if system.data?.writable}
					<button type="button" class="icon-btn" aria-label="{jobKindLabel[running.kind] ?? running.kind} 취소" title="취소" disabled={cancelling} onclick={cancelRunning}>
						<X />
					</button>
				{/if}
			{:else}
				<span class="footer__text">{arrayText}</span>
			{/if}
		</div>
	</footer>
</div>

<style>
	.shell {
		min-height: 100vh;
		display: flex;
		flex-direction: column;
	}

	/* Decision: header and tabs stick together so navigation stays reachable. */
	.header {
		position: sticky;
		top: 0;
		z-index: 10;
		background: var(--surface);
		border-bottom: 1px solid var(--border);
	}

	/* §2: 3px accent line on top of the header. */
	.header::before {
		content: '';
		display: block;
		height: var(--accent-line-h);
		background: var(--accent-gradient);
	}

	.header__inner,
	.tabs__inner,
	.footer__inner {
		max-width: var(--content-max);
		margin: 0 auto;
		padding: 0 var(--sp-6);
	}

	.header__inner {
		display: flex;
		align-items: center;
		gap: var(--sp-3);
		height: var(--header-h);
	}

	.logo {
		display: grid;
		place-items: center;
		width: var(--icon-btn);
		height: var(--icon-btn);
		border-radius: var(--r-control);
		background: var(--accent-gradient);
		color: var(--on-accent);
		font-weight: var(--fw-semibold);
		font-size: var(--fs-caption);
	}

	.brand {
		display: flex;
		border-radius: var(--r-control);
	}

	.server {
		display: flex;
		align-items: center;
		gap: var(--sp-2);
		min-width: 0;
	}

	.server__name {
		font-size: var(--fs-card-title);
		font-weight: var(--fw-semibold);
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}

	.server__state {
		white-space: nowrap;
	}

	.header__actions {
		display: flex;
		gap: var(--sp-3);
		margin-left: auto;
	}

	.power {
		position: relative;
	}

	.header__menu {
		display: none;
		position: relative;
		margin-left: auto;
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
		transition:
			background-color var(--duration) ease-out,
			color var(--duration) ease-out;
	}

	.icon-btn:hover {
		background-color: var(--surface-2);
		color: var(--text);
	}

	.menu {
		position: absolute;
		right: 0;
		top: calc(100% + var(--sp-1));
		display: grid;
		gap: var(--sp-2);
		min-width: 12rem;
		margin: 0;
		padding: var(--sp-2);
		list-style: none;
		background: var(--surface);
		border: 1px solid var(--border);
		border-radius: var(--r-control);
	}

	.menu button {
		display: flex;
		align-items: center;
		gap: var(--sp-2);
		width: 100%;
		height: var(--control-h);
		padding: 0 var(--sp-3);
		border: 0;
		border-radius: var(--r-control);
		background-color: transparent;
		white-space: nowrap;
		cursor: pointer;
		transition: background-color var(--duration) ease-out;
	}

	.issues {
		position: relative;
	}

	.issues__btn {
		display: flex;
		padding: 0;
		border: 0;
		border-radius: var(--r-control);
		background: none;
		cursor: pointer;
	}

	.menu--issues {
		left: 0;
		right: auto;
		z-index: 20;
		width: min(24rem, calc(100vw - 2 * var(--sp-4)));
	}

	.menu--issues a {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: var(--sp-2);
		padding: var(--sp-2) var(--sp-3);
		border-radius: var(--r-control);
		color: inherit;
		text-decoration: none;
	}

	.menu--issues a:hover {
		background-color: var(--surface-2);
	}

	.issues__text {
		min-width: 0;
		overflow-wrap: anywhere; /* long warnings wrap, never cut */
	}

	.menu button:hover:not(:disabled) {
		background-color: var(--surface-2);
	}

	.menu button:disabled {
		opacity: 0.5;
		cursor: default;
	}

	.menu .danger {
		color: var(--danger);
	}

	.menu__note {
		padding: var(--sp-1) var(--sp-3);
		font-size: var(--fs-caption);
		color: var(--text-muted);
	}

	.menu__line {
		height: 1px;
		background: var(--border);
	}

	.tabs {
		border-top: 1px solid var(--border);
	}

	.tabs__inner {
		display: flex;
		gap: var(--sp-1);
		height: var(--tabs-h);
		overflow-x: auto;
		scrollbar-width: none;
	}

	.tabs__inner::-webkit-scrollbar {
		display: none;
	}

	.tab {
		display: flex;
		align-items: center;
		padding: 0 var(--sp-3);
		border-bottom: var(--tab-underline-h) solid transparent;
		color: var(--text-muted);
		font-weight: var(--fw-semibold);
		white-space: nowrap;
		transition:
			color var(--duration) ease-out,
			border-color var(--duration) ease-out;
	}

	.tab:hover {
		color: var(--text);
	}

	.tab[aria-current='page'] {
		color: var(--text);
		border-bottom-color: var(--accent);
	}

	.content {
		flex: 1;
		width: 100%;
		max-width: var(--content-max);
		margin: 0 auto;
		padding: var(--sp-6);
	}

	.footer {
		position: sticky;
		bottom: 0;
		z-index: 10;
		background: var(--surface);
		border-top: 1px solid var(--border);
	}

	.footer__inner {
		display: flex;
		align-items: center;
		gap: var(--sp-4);
		height: var(--footer-h);
		font-size: var(--fs-caption);
		color: var(--text-muted);
	}

	.footer__text {
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}

	.footer__bar {
		flex: 1;
		min-width: var(--sp-8);
		max-width: calc(var(--sidebar-min) * 2);
	}

	/* Breakpoints from §2 (media queries cannot use CSS variables). */
	@media (max-width: 640px) {
		.header__inner,
		.tabs__inner,
		.footer__inner,
		.content {
			padding-left: var(--sp-3);
			padding-right: var(--sp-3);
		}

		.server__state {
			display: none;
		}

		.header__actions {
			display: none;
		}

		.header__menu {
			display: block;
		}
	}
</style>
