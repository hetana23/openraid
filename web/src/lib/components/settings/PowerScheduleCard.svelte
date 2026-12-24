<script lang="ts">
	// On and off at set times, each with its own switch. A switched-off one
	// keeps its time and days.
	import { api, type PowerSchedule } from '#lib/api.ts';
	import { dayTime, nextTime, weekdays } from '#lib/power.ts';
	import Card from '#lib/ui/Card.svelte';
	import Button from '#lib/ui/Button.svelte';
	import Toggle from '#lib/ui/Toggle.svelte';
	import Sun from '@lucide/svelte/icons/sun';
	import Moon from '@lucide/svelte/icons/moon';

	let { writable }: { writable: boolean } = $props();
	const all = '0123456';
	let p = $state<PowerSchedule | null>(null);
	let on = $state({ active: false, clock: '07:00', days: all });
	let off = $state({ active: false, clock: '23:30', days: all });
	let error = $state('');
	let notice = $state('');
	let loadedAt = 0;
	let now = $state(new Date()); // the NAS's time
	function show(s: PowerSchedule) {
		p = s;
		loadedAt = Date.now();
		now = new Date(s.now);
		if (s.on) on = { active: !s.onPaused, clock: s.on, days: s.onDays || all };
		if (s.off) off = { active: !s.offPaused, clock: s.off, days: s.offDays || all };
		saved = JSON.stringify([on, off]);
	}
	let saved = $state('');
	$effect(() => {
		api.powerSchedule().then(show, () => {}); // not on this system: no card
		const t = setInterval(() => p && (now = new Date(new Date(p.now).getTime() + Date.now() - loadedAt)), 30000);
		return () => clearInterval(t);
	});
	let changed = $derived(JSON.stringify([on, off]) !== saved);
	let noDay = $derived((on.active && !on.days) || (off.active && !off.days));
	let summary = $derived.by(() => {
		const at = (s: typeof on) => {
			const t = s.active && s.days ? nextTime(now, s.clock, s.days) : null;
			return t && dayTime(now, t);
		};
		const [a, b] = [at(off), at(on)];
		return [a && `다음 꺼짐: ${a}`, b && `다음 켜짐: ${b}`].filter(Boolean).join(' · ') || '예약이 없습니다.';
	});
	async function save() {
		error = notice = '';
		const days = (d: string) => (d === all ? '' : d);
		try {
			show(await api.setPowerSchedule({
				on: on.clock, onDays: days(on.days), onPaused: !on.active,
				off: off.clock, offDays: days(off.days), offPaused: !off.active
			}));
			notice = '저장했습니다.';
		} catch (e) {
			error = e instanceof Error ? e.message : String(e);
		}
	}
	const pad = (n: number) => String(n).padStart(2, '0');
	const hours = Array.from({ length: 24 }, (_, i) => pad(i));
	const mins = Array.from({ length: 12 }, (_, i) => pad(i * 5));
	const flip = (days: string, d: string) => [...all].filter((x) => days.includes(x) !== (x === d)).join('');
</script>

{#snippet when(label: string, s: typeof on)}
	<div class="when">
		<div class="clock">
			<select aria-label={`${label} 시`} value={s.clock.slice(0, 2)} disabled={!writable} onchange={(e) => (s.clock = e.currentTarget.value + s.clock.slice(2))}>
				{#each hours as h (h)}<option>{h}</option>{/each}
			</select>
			<span>:</span>
			<select aria-label={`${label} 분`} value={s.clock.slice(3)} disabled={!writable} onchange={(e) => (s.clock = s.clock.slice(0, 3) + e.currentTarget.value)}>
				{#each mins.includes(s.clock.slice(3)) ? mins : [...mins, s.clock.slice(3)] as m (m)}<option>{m}</option>{/each}
			</select>
		</div>
		<div class="days" role="group" aria-label={`${label} 요일`}>
			{#each '1234560' as d (d)}
				<button type="button" aria-label={`${weekdays[+d]}요일`} aria-pressed={s.days.includes(d)} disabled={!writable} onclick={() => (s.days = flip(s.days, d))}>{weekdays[+d]}</button>
			{/each}
		</div>
	</div>
{/snippet}

{#if p}
	<Card title="예약 전원">
		<div class="form">
			<div class="part">
				<div class="head"><Sun size={18} /><Toggle label="켜기" bind:checked={on.active} disabled={!writable || (!p.supported && !on.active)} /></div>
				{#if !p.supported}<p class="muted">이 PC 는 정해진 시각에 켜는 기능이 없습니다.</p>{/if}
				{#if on.active}
					{@render when('켜는', on)}
					<p class="muted">처음 한 번은 실제로 켜지는지 확인하세요. BIOS 에서 "RTC 알람"을 켜야 하는 PC 가 있습니다.</p>
				{/if}
			</div>
			<div class="part">
				<div class="head"><Moon size={18} /><Toggle label="끄기" bind:checked={off.active} disabled={!writable} /></div>
				{#if off.active}
					{@render when('끄는', off)}
					<p class="muted">공유 폴더나 앱을 쓰는 중이어도 꺼집니다. 녹화·영상 변환, 앱의 내려받기, 동기화는 끝난 뒤에 끕니다. 토렌트는 기다리지 않습니다.</p>
				{/if}
			</div>
			<div class="part">
				<p class="muted" role="status">{summary}</p>
				{#if p.waiting}<p class="warn">끄는 시각이 지났지만 녹화·영상 변환이나 내려받기 중이라 기다리고 있습니다. 끝나면 끕니다.</p>{/if}
				{#if off.active && !on.active}<p class="warn">저절로 켜지지 않습니다. 켜려면 전원 버튼을 눌러야 합니다.</p>{/if}
				{#if noDay}<p class="warn">요일을 하나 이상 고르세요.</p>{/if}
				{#if p.missed?.length && !changed}<p class="warn">꺼져 있으면 실행되지 않는 작업: {p.missed.join(', ')}</p>{/if}
				{#if error}<p class="error" role="alert">{error}</p>{/if}
				{#if notice && !changed}<p class="ok" role="status">{notice}</p>{/if}
				<div class="end"><Button variant="primary" disabled={!writable || !changed || noDay} onclick={save}>저장</Button></div>
			</div>
		</div>
	</Card>
{/if}

<style>
	.form {
		display: grid;
		min-width: 0;
		font-size: var(--fs-caption);
		word-break: keep-all;
	}

	.form p {
		margin: 0;
	}

	.part {
		display: grid;
		gap: var(--sp-3);
		min-width: 0;
		padding: var(--sp-3) 0;
		border-top: 1px solid var(--border);
	}

	.part:first-child {
		padding-top: 0;
		border-top: 0;
	}

	.part:last-child {
		padding-bottom: 0;
	}

	.head {
		display: grid;
		grid-template-columns: auto 1fr;
		align-items: center;
		gap: var(--sp-2);
		font-size: var(--fs-body);
		font-weight: var(--fw-semibold);
	}

	.when {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--sp-3);
	}

	.clock {
		display: flex;
		align-items: center;
		gap: var(--sp-1);
	}

	.clock select {
		appearance: none;
		width: 44px;
		height: var(--control-h);
		padding: 0;
		border: 1px solid var(--border);
		border-radius: var(--r-control);
		background: var(--surface-2);
		color: var(--text);
		font: inherit;
		font-size: var(--fs-body);
		text-align: center;
		text-align-last: center;
		cursor: pointer;
	}

	.days {
		display: flex;
		gap: 6px;
	}

	.days button {
		display: grid;
		place-items: center;
		width: 30px;
		height: 30px;
		padding: 0;
		border: 1px solid var(--border);
		border-radius: 50%;
		background: transparent;
		color: var(--text-muted);
		font-size: var(--fs-caption);
		line-height: 1;
		cursor: pointer;
	}

	.days button[aria-pressed='true'] {
		border-color: var(--accent);
		background: color-mix(in srgb, var(--accent) 18%, transparent);
		color: var(--text);
	}

	.end {
		display: flex;
		justify-content: flex-end;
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
