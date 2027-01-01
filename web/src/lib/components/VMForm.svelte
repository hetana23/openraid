<script lang="ts">
	// The VM form: a template, then every part of the virtual PC
	// (docs/ko/design-vms.md §6). Empty choices mean the default for the OS.
	import { api, type ISO, type VM, type VMDevice, type VMDisk, type VMInput, type VMNic, type VMOptions } from '#lib/api.ts';
	import { blank, changes, hasDriverISO, templates, type Group } from '#lib/vmform.ts';
	import Button from '#lib/ui/Button.svelte';
	import VMPicture from '#lib/components/VMPicture.svelte';

	let {
		editing = null,
		isos,
		lans,
		writable,
		busy,
		totalGB,
		onsave,
		oncancel,
		onaddiso,
		onerror
	}: {
		editing?: VM | null;
		isos: ISO[];
		lans: { id: string; label: string }[];
		writable: boolean;
		busy: boolean;
		totalGB: number;
		onsave: (v: VMInput, start: boolean) => Promise<boolean>;
		oncancel: () => void;
		onaddiso: () => void;
		onerror: (msg: string) => void;
	} = $props();

	function fromVM(v: VM): VMInput {
		return {
			...blank(), ...v, name: v.name, os: v.os as 'linux' | 'windows', cpus: v.cpus ?? v.vcpus, memoryMB: v.memoryMB ?? 2048, diskGB: v.diskGB ?? 32,
			pin: v.pin ?? [], pci: v.pci ?? [], usb: v.usb ?? [], disks: (v.disks ?? []).map((d) => ({ ...d })), nics: (v.nics ?? []).map((n) => ({ ...n })), shares: v.shares ?? []
		};
	}
	function initial(): VMInput {
		const f = blank();
		pickTemplate('ubuntu', f);
		return f;
	}
	let form = $state<VMInput>(initial());
	let startAfter = $state(true);

	$effect.pre(() => {
		form = editing ? fromVM(editing) : initial();
	});
	function pickTemplate(id: string, f: VMInput = form) {
		const t = templates.find((x) => x.id === id)!;
		Object.assign(f, { template: id, os: t.os, firmware: '', diskBus: '', netModel: '', video: '', secureBoot: null, tpm: null }, t.set);
	}

	// What this PC has: cores, shares, whole disks — and real devices on demand.
	let opts = $state<VMOptions | null>(null);
	$effect(() => {
		api.vmOptions().then((o) => (opts = o), () => {});
	});
	let devices = $state<{ pci: VMDevice[]; usb: VMDevice[]; iommu: boolean } | null>(null);
	const showDevices = () => api.vmDevices().then((d) => (devices = d), (e) => onerror(e instanceof Error ? e.message : String(e)));
	$effect(() => {
		if (editing && (editing.pci?.length || editing.usb?.length)) showDevices();
	});
	const kinds: Record<VMDevice['kind'], string> = { gpu: '그래픽카드', audio: '오디오', usb: 'USB', network: '네트워크', storage: '저장장치', other: '기타' };
	function toggleDevice(list: 'pci' | 'usb', d: VMDevice, on: boolean) {
		const ids = [d.id, ...(d.group ?? [])];
		form[list] = on ? [...new Set([...form[list], ...ids])] : form[list].filter((x) => !ids.includes(x));
	}

	// CPUs: a number, or threads picked on the core map.
	let byHand = $state(false);
	$effect.pre(() => {
		byHand = !!editing?.pin?.length;
	});
	const changed = $derived(changes({ ...form, pin: byHand ? form.pin : [] }, !editing));
	const othersPinned = $derived(new Set((opts?.pinned ?? []).filter((c) => !(editing?.pin ?? []).includes(c))));
	function togglePin(c: number, on: boolean) {
		form.pin = on ? [...new Set([...(form.pin ?? []), c])].sort((a, b) => a - b) : (form.pin ?? []).filter((x) => x !== c);
		form.cpus = Math.max(1, form.pin.length);
	}
	let threads = $derived((opts?.cores ?? []).flat().length || 1);

	// Memory on a slider: the sizes that make sense on this PC.
	const memSizes = $derived([...new Set([512, 1024, 2048, 3072, 4096, 6144, 8192, 12288, 16384, 24576, 32768, 49152, 65536].filter((m) => !totalGB || m <= totalGB * 1024)).add(form.memoryMB)].sort((a, b) => a - b));
	const mem = (mb: number) => (mb < 1024 ? `${mb}MB` : `${mb / 1024}GB`);
	const isWin = $derived(form.os === 'windows');
	const uefi = $derived(form.firmware !== 'bios');
	const q35 = $derived(form.machine !== 'i440fx');
	// Tri-state switches: null = default for the OS.
	const on = (b: boolean | null | undefined, d: boolean) => (b ?? d);

	function addDisk() {
		form.disks = [...(form.disks ?? []), { sizeGB: 32, bus: '' as VMDisk['bus'], format: 'raw' }];
	}
	function addNic() {
		form.nics = [...(form.nics ?? []), { network: '', model: (form.netModel || (isWin ? 'e1000e' : 'virtio')) as VMNic['model'], mac: '' }];
	}
	const freeDisks = $derived((opts?.disks ?? []).filter((d) => !d.blocked && (!d.usedBy || d.usedBy === editing?.name)));

	const template = $derived(templates.find((t) => t.id === form.template && t.os === form.os));
	const extraGB = $derived((form.disks ?? []).reduce((n, d) => n + (d.sizeGB ?? 0), 0));
	const drivers = $derived(isWin && on(form.injectDrivers, !editing) && hasDriverISO(isos, form.driverISO));
	const specs = $derived([
		{ kind: 'cpu' as const, label: 'CPU', value: `${form.cpus}개` },
		{ kind: 'memory' as const, label: '메모리', value: mem(form.memoryMB) },
		{ kind: 'disk' as const, label: '디스크', value: `${form.diskGB || 0}GB${extraGB ? ` + ${extraGB}GB` : ''}` },
		{ kind: 'cd' as const, label: '설치 CD', value: form.iso ? form.iso + (drivers ? ' + 드라이버' : '') : '없음' },
		{ kind: 'network' as const, label: '네트워크', value: lans.find((l) => l.id === form.network)?.label ?? (form.network ? '꺼진 랜 연결' : 'NAS 뒤') }
	]);

	// A wrong value in a folded group: unfold it, or the browser cannot
	// show what is wrong and the button seems dead.
	function unfold(e: Event) {
		(e.target as HTMLElement).closest('details')?.setAttribute('open', '');
	}

	let command = $state<string[] | null>(null);
	// One option per line, its value next to it.
	function cmdLines(args: string[]) {
		const q = (a: string) => (/[\s"']/.test(a) ? JSON.stringify(a) : a);
		const lines: string[] = [q(args[0])];
		for (let i = 1; i < args.length; i++) {
			if (args[i].startsWith('-') && i + 1 < args.length && !args[i + 1].startsWith('-')) lines.push(`${args[i]} ${q(args[++i])}`);
			else lines.push(q(args[i]));
		}
		return lines.join(' \\\n  ');
	}
	async function showCommand() {
		try {
			command = (await api.vmCommand(editing!.name)).args;
		} catch (e) {
			onerror(e instanceof Error ? e.message : String(e));
		}
	}

	async function submit() {
		const v: VMInput = { ...form, name: form.name.trim(), description: form.description?.trim(), pin: byHand ? form.pin : [] };
		if (await onsave(v, !editing && startAfter)) {
			form = initial();
			byHand = false;
		}
	}
</script>

{#snippet head(title: string, list: string[])}
	<summary><span>{title}</span><span class="state" class:changed={list.length}>{list.length ? list.join(', ') : '기본값'}</span></summary>
{/snippet}

<form class="vmform" oninvalidcapture={unfold} onsubmit={(e) => { e.preventDefault(); submit(); }}>
	<aside>
		<VMPicture slim os={form.os} title={template?.label ?? (isWin ? 'Windows' : 'Linux')} name={(editing?.name ?? form.name.trim()) || '이름 없음'} {specs} />
	</aside>

	<div class="fields">
		{#if !editing}
			<div class="tpl" role="group" aria-label="운영체제">
				{#each templates as t (t.id)}
					<button type="button" class:on={form.template === t.id} aria-pressed={form.template === t.id} onclick={() => pickTemplate(t.id)} disabled={!writable}>{t.label}</button>
				{/each}
			</div>
			<label><span>이름 (영문 소문자·숫자·-)</span><input bind:value={form.name} placeholder={isWin ? 'win11' : form.template ?? 'vm'} maxlength="31" disabled={!writable} /></label>
		{/if}
		<div class="iso">
			<label>
				<span>설치 ISO</span>
				<select bind:value={form.iso} disabled={!writable}>
					<option value="">없음</option>
					{#each isos as i (i.name)}<option value={i.name}>{i.name}{i.missing ? ' (파일 없음)' : ''}</option>{/each}
				</select>
			</label>
			<Button disabled={!writable} onclick={onaddiso}>ISO 추가…</Button>
		</div>
		{#if isWin}
			<label class="check"><input type="checkbox" checked={on(form.injectDrivers, !editing)} disabled={!writable} onchange={(e) => (form.injectDrivers = e.currentTarget.checked)} /> Windows 설치 때 VirtIO 드라이버 자동으로 넣기</label>
			{#if hasDriverISO(isos, form.driverISO)}
				<p class="hint">설치 화면에서 드라이버를 따로 고르지 않아도 디스크가 보입니다.</p>
			{:else}
				<p class="hint warn">드라이버가 든 virtio-win ISO 가 없습니다. "설치 ISO" 목록에 넣으면 쓸 수 있습니다{editing ? '' : ' — 지금 만들면 드라이버가 필요 없는 SATA 로 연결합니다'}.</p>
			{/if}
		{/if}
		{#if byHand}
			<p class="hint">CPU: 직접 고른 코어 {form.pin?.length ?? 0}개 — 아래 "CPU 자세히"에서 바꿉니다.</p>
		{:else}
			<label class="slide"><span>CPU <b>{form.cpus}개</b></span>{#key threads}<input type="range" min="1" max={Math.max(threads, form.cpus)} step="1" bind:value={form.cpus} disabled={!writable} />{/key}</label>
		{/if}
		<label class="slide"><span>메모리 <b>{mem(form.memoryMB)}</b> <i>/ PC 전체 {totalGB}GB</i></span><input type="range" min="0" max={memSizes.length - 1} step="1" value={memSizes.indexOf(form.memoryMB)} aria-valuetext={mem(form.memoryMB)} oninput={(e) => (form.memoryMB = memSizes[+e.currentTarget.value])} disabled={!writable} /></label>
		<div class="two">
			<label><span>디스크 크기 (GB){editing ? ' — 늘리기만' : ''}</span><input type="number" min={editing?.diskGB ?? 1} bind:value={form.diskGB} disabled={!writable} /></label>
			<label>
				<span>네트워크</span>
				<select bind:value={form.network} disabled={!writable}>
					<option value="">NAS 뒤에 두기 (다른 PC 에서 VM 으로 접속 안 됨)</option>
					{#each lans as l (l.id)}<option value={l.id}>{l.label}</option>{/each}
					{#if form.network && !lans.some((l) => l.id === form.network)}<option value={form.network}>꺼진 랜 연결 ({form.network})</option>{/if}
				</select>
			</label>
		</div>
		<div class="checks">
			<label class="check"><input type="checkbox" bind:checked={form.autostart} disabled={!writable} /> 서버가 켜질 때 자동 시작</label>
			{#if !editing}<label class="check"><input type="checkbox" bind:checked={startAfter} disabled={!writable} /> 만든 뒤 바로 시작</label>{/if}
		</div>

		<div class="more">
			<p class="caption">자세한 설정 — 그대로 두어도 됩니다</p>
			<details>
				{@render head('CPU 자세히', changed.cpu)}
				<div class="group">
					<label>
						<span>CPU 모드</span>
						<select bind:value={form.cpuMode} disabled={!writable}>
							<option value="">호스트 CPU 그대로 (권장, 가장 빠름)</option>
							<option value="emulated">에뮬레이트 (QEMU64 — 다른 PC 로 옮길 때 호환용)</option>
						</select>
					</label>
					<div class="seg">
						<button type="button" class:on={!byHand} onclick={() => (byHand = false)}>개수로 정하기</button>
						<button type="button" class:on={byHand} onclick={() => ((byHand = true), (form.pin = form.pin?.length ? form.pin : []))}>코어 직접 고르기</button>
					</div>
					{#if byHand}
						<div class="cores" role="group" aria-label="CPU 코어">
							{#each opts?.cores ?? [] as core, i (i)}
								<div class="core" title={`물리 코어 ${i}`}>
									<span class="muted">코어 {i}</span>
									{#each core as c (c)}
										<label class="thread" class:taken={othersPinned.has(c)} title={othersPinned.has(c) ? '다른 VM 이 쓰는 중' : i === 0 ? 'NAS 가 주로 쓰는 코어' : ''}>
											<input type="checkbox" checked={form.pin?.includes(c)} disabled={!writable} onchange={(e) => togglePin(c, e.currentTarget.checked)} />{c}
										</label>
									{/each}
								</div>
							{/each}
						</div>
						<p class="hint">고른 스레드에 VM 의 CPU 를 하나씩 고정합니다 ({form.pin?.length ?? 0}개). 한 코어의 두 스레드를 같이 고르면 좋습니다. 코어 0 은 NAS 용으로 남기세요.</p>
					{/if}
					<label class="check"><input type="checkbox" bind:checked={form.performance} disabled={!writable} /> 성능 모드 — 메모리를 고정하고, 코어를 고르지 않았으면 전용 코어를 자동으로 잡습니다</label>
				</div>
			</details>
			<details>
				{@render head('머신 · 펌웨어', changed.machine)}
				<div class="group">
					<label>
						<span>머신 종류</span>
						<select bind:value={form.machine} disabled={!writable}>
							<option value="">Q35 (권장 — 최신, 그래픽카드 연결에 유리)</option>
							<option value="i440fx">i440FX (오래된 운영체제용)</option>
						</select>
					</label>
					<label>
						<span>BIOS</span>
						<select bind:value={form.firmware} disabled={!writable}>
							<option value="">UEFI (OVMF, 권장)</option>
							<option value="bios">BIOS (SeaBIOS, 오래된 운영체제용)</option>
						</select>
					</label>
					<label class="check" class:off={!uefi || !q35}><input type="checkbox" checked={uefi && q35 && on(form.secureBoot, isWin)} disabled={!writable || !uefi || !q35} onchange={(e) => (form.secureBoot = e.currentTarget.checked)} /> 보안 부팅 (Secure Boot{!uefi || !q35 ? ' — UEFI·Q35 에서만' : ''})</label>
					<label class="check"><input type="checkbox" checked={on(form.tpm, isWin)} disabled={!writable} onchange={(e) => (form.tpm = e.currentTarget.checked)} /> TPM 2.0 (Windows 11 에 필요)</label>
					<label class="check"><input type="checkbox" checked={on(form.hyperv, isWin)} disabled={!writable} onchange={(e) => (form.hyperv = e.currentTarget.checked)} /> Hyper-V 최적화 (Windows 가 더 가볍게 돕니다)</label>
					<label>
						<span>USB 컨트롤러</span>
						<select bind:value={form.usbController} disabled={!writable}>
							<option value="">USB 3.0 (qemu XHCI, 권장)</option>
							<option value="nec">USB 3.0 (NEC XHCI)</option>
							<option value="ehci">USB 2.0 (EHCI)</option>
						</select>
					</label>
				</div>
			</details>
			<details>
				{@render head('디스크 자세히', changed.storage)}
				<div class="group">
					<div class="two">
						<label>
							<span>형식</span>
							<select bind:value={form.diskFormat} disabled={!writable || !!editing}>
								<option value="">raw (권장, 가장 빠름)</option>
								<option value="qcow2">qcow2</option>
							</select>
						</label>
						<label>
							<span>연결 방식</span>
							<select bind:value={form.diskBus} disabled={!writable}>
								<option value="">자동 ({isWin ? 'virtio-win ISO 가 있으면 VirtIO, 없으면 SATA' : 'VirtIO'})</option>
								<option value="virtio">VirtIO (가장 빠름)</option>
								<option value="scsi">SCSI (VirtIO SCSI)</option>
								<option value="sata">SATA (드라이버 없이 됨)</option>
								<option value="usb">USB</option>
							</select>
						</label>
					</div>
					{#each form.disks ?? [] as d, i (i)}
						<div class="row disk">
							<span class="tag">디스크 {i + 2}</span>
							{#if d.file}
								<label><span>크기 (GB) — {d.file}</span><input type="number" min="1" bind:value={d.sizeGB} disabled={!writable} /></label>
							{:else}
								<label>
									<span>종류</span>
									<select value={d.device === undefined ? 'image' : 'whole'} disabled={!writable} onchange={(e) => (e.currentTarget.value === 'whole' ? ((d.device = ''), (d.sizeGB = undefined)) : ((d.device = undefined), (d.sizeGB = 32)))}>
										<option value="image">새 가상 디스크</option>
										<option value="whole">PC 의 디스크 통째로</option>
									</select>
								</label>
								{#if d.device !== undefined}
									<label>
										<span>디스크 (NAS 가 쓰지 않는 것만)</span>
										<select bind:value={d.device} disabled={!writable}>
											<option value="" disabled>고르세요</option>
											{#each freeDisks as h (h.id)}<option value={h.id}>{h.dev} · {h.sizeGB}GB · {h.id}</option>{/each}
										</select>
									</label>
								{:else}
									<label><span>크기 (GB)</span><input type="number" min="1" bind:value={d.sizeGB} disabled={!writable} /></label>
									<label>
										<span>형식</span>
										<select bind:value={d.format} disabled={!writable}><option value="raw">raw</option><option value="qcow2">qcow2</option></select>
									</label>
								{/if}
							{/if}
							<label>
								<span>연결 방식</span>
								<select bind:value={d.bus} disabled={!writable}>
									<option value="">디스크 1 과 같게</option>
									<option value="virtio">VirtIO</option><option value="scsi">SCSI</option><option value="sata">SATA</option><option value="usb">USB</option>
								</select>
							</label>
							<button type="button" class="link" disabled={!writable} onclick={() => (form.disks = form.disks!.filter((_, j) => j !== i))}>빼기</button>
						</div>
					{/each}
					<div class="actions start">
						<Button disabled={!writable || (form.disks?.length ?? 0) >= 8} onclick={addDisk}>디스크 추가</Button>
						{#if editing && (editing.disks?.length ?? 0) > 0}<span class="hint">뺀 디스크의 파일은 VM 폴더에 남습니다.</span>{/if}
					</div>
					<p class="hint">가상 디스크는 SSD 풀의 domains 공유에, 쓰는 만큼만 자리를 차지합니다. "PC 의 디스크 통째로"는 어레이·SSD 풀·부팅 USB 가 아닌 디스크만 고를 수 있습니다.</p>

				</div>
			</details>
			<details>
				{@render head('드라이버 · 부팅', changed.cd)}
				<div class="group">
					<label>
						<span>드라이버 ISO (두 번째 CD)</span>
						<select bind:value={form.driverISO} disabled={!writable}>
							<option value="">자동 ({isWin ? '가장 새 virtio-win' : '없음'})</option>
							<option value="none">없음</option>
							{#each isos as i (i.name)}<option value={i.name}>{i.name}</option>{/each}
						</select>
					</label>
					<label>
						<span>CD 연결 방식</span>
						<select bind:value={form.isoBus} disabled={!writable}>
							<option value="">SATA (권장)</option>
							<option value="usb">USB</option>
						</select>
					</label>
					<label>
						<span>부팅 순서</span>
						<select bind:value={form.bootFrom} disabled={!writable}>
							<option value="">디스크 먼저 (비어 있으면 CD)</option>
							<option value="cd">CD 먼저</option>
						</select>
					</label>
				</div>
			</details>
			<details>
				{@render head('화면 · 소리', changed.display)}
				<div class="group">
					<label>
						<span>화면 장치 (웹 콘솔)</span>
						<select bind:value={form.video} disabled={!writable}>
							<option value="">자동 ({isWin ? '표준 VGA' : 'VirtIO'})</option>
							<option value="virtio">VirtIO GPU</option>
							<option value="vga">표준 VGA</option>
							<option value="vmware">VMware SVGA</option>
							<option value="cirrus">Cirrus (아주 오래된 OS)</option>
							<option value="none">없음 (그래픽카드를 연결할 때)</option>
						</select>
					</label>
					{#if form.video === 'none' && !form.pci.length}<p class="hint warn">그래픽카드를 연결하지 않으면 화면이 나오지 않습니다.</p>{/if}
					<label>
						<span>소리 장치</span>
						<select bind:value={form.sound} disabled={!writable}>
							<option value="">없음</option>
							<option value="ich9">Intel HD Audio (ICH9)</option>
							<option value="ac97">AC97</option>
						</select>
					</label>
					<p class="hint">소리는 웹 콘솔로 나오지 않습니다. 실제 소리는 그래픽카드(HDMI)나 USB 오디오를 연결하세요.</p>

				</div>
			</details>
			<details>
				{@render head('공유 폴더', changed.shares)}
				<div class="group">
					{#if !opts?.shares.length}
						<p class="hint">연결할 공유 폴더가 없습니다 (어레이가 시작돼야 보입니다).</p>
					{:else}
						<div class="shares">
							{#each opts.shares as s (s)}
								<label class="check"><input type="checkbox" checked={form.shares?.includes(s)} disabled={!writable || !opts.virtiofs} onchange={(e) => (form.shares = e.currentTarget.checked ? [...(form.shares ?? []), s] : form.shares!.filter((x) => x !== s))} /> {s}</label>
							{/each}
						</div>
					{/if}
					<p class="hint">
						{#if opts && !opts.virtiofs}이 이미지에는 virtiofsd 가 없어 쓸 수 없습니다.
						{:else}VM 안에서 폴더로 보입니다 (virtiofs). Linux: <code>mount -t virtiofs 공유이름 /mnt/공유이름</code>. Windows: WinFsp 와 virtio-win 의 VirtIO-FS 서비스를 설치하세요.{/if}
					</p>

				</div>
			</details>
			<details>
				{@render head('네트워크 카드', changed.network)}
				<div class="group">
					<div class="two">
						<label>
							<span>종류</span>
							<select bind:value={form.netModel} disabled={!writable}>
								<option value="">자동 ({isWin ? 'virtio-win 이 있으면 VirtIO, 없으면 e1000e' : 'VirtIO'})</option>
								<option value="virtio">VirtIO (가장 빠름)</option>
								<option value="virtio-net">VirtIO (vhost 없이)</option>
								<option value="e1000e">Intel e1000e</option>
								<option value="e1000">Intel e1000</option>
								<option value="rtl8139">Realtek RTL8139</option>
								<option value="vmxnet3">VMware vmxnet3</option>
							</select>
						</label>
						<label><span>MAC 주소</span><input bind:value={form.mac} placeholder={editing ? '' : '자동'} disabled={!writable} class="mono" /></label>
					</div>
					{#each form.nics ?? [] as n, i (i)}
						<div class="row nic">
							<span class="tag">카드 {i + 2}</span>
							<label>
								<span>연결</span>
								<select bind:value={n.network} disabled={!writable}>
									<option value="">NAS 뒤에 두기</option>
									{#each lans as l (l.id)}<option value={l.id}>{l.label}</option>{/each}
								</select>
							</label>
							<label>
								<span>종류</span>
								<select bind:value={n.model} disabled={!writable}>
									<option value="virtio">VirtIO</option><option value="virtio-net">VirtIO (vhost 없이)</option><option value="e1000e">Intel e1000e</option>
									<option value="e1000">Intel e1000</option><option value="rtl8139">Realtek RTL8139</option><option value="vmxnet3">VMware vmxnet3</option>
								</select>
							</label>
							<label><span>MAC 주소</span><input bind:value={n.mac} placeholder="자동" disabled={!writable} class="mono" /></label>
							<button type="button" class="link" disabled={!writable} onclick={() => (form.nics = form.nics!.filter((_, j) => j !== i))}>빼기</button>
						</div>
					{/each}
					<div class="actions start">
						<Button disabled={!writable || (form.nics?.length ?? 0) >= 3} onclick={addNic}>네트워크 카드 추가</Button>
						{#if !lans.length}<span class="hint">VM 이 공유기에서 직접 IP 를 받게 하려면 <a href="/system#network">설정 › 네트워크</a>에서 켜세요.</span>{/if}
					</div>

				</div>
			</details>
			<details ontoggle={(e) => e.currentTarget.open && !devices && showDevices()}>
				<summary><span>그래픽카드 · USB 연결</span><span class="state" class:changed={form.pci.length + form.usb.length}>{form.pci.length + form.usb.length ? `${form.pci.length + form.usb.length}개` : '없음'}</span></summary>
				<div class="group">
					{#if devices}
						{#if !devices.iommu}<p class="hint warn">그래픽카드 같은 PCI 장치를 연결하려면 BIOS 설정에서 IOMMU(Intel VT-d 또는 AMD-Vi)를 켜세요.</p>{/if}
						{#each [['usb', devices.usb], ['pci', devices.pci.filter((d) => d.group || !d.blocked || devices!.iommu)]] as [list, all] (list)}
							{#each all as VMDevice[] as d (d.id)}
								{@const taken = d.usedBy && d.usedBy !== editing?.name ? `VM ${d.usedBy} 가 사용` : ''}
								<label class="check">
									<input type="checkbox" checked={form[list as 'pci' | 'usb'].includes(d.id)} disabled={!writable || !!d.blocked || !!taken} onchange={(e) => toggleDevice(list as 'pci' | 'usb', d, e.currentTarget.checked)} />
									<span>{kinds[d.kind]} · {d.name}{#if d.blocked || taken}<span class="muted">{` — ${d.blocked || taken}`}</span>{:else if d.group?.length}<span class="muted">{` — 묶인 장치 ${d.group.length}개와 함께`}</span>{/if}</span>
								</label>
							{/each}
						{/each}
						<p class="hint">고른 장치는 VM 이 켜져 있는 동안 VM 만 씁니다.</p>
					{:else}
						<p class="hint">불러오는 중…</p>
					{/if}

				</div>
			</details>
			<details>
				<summary><span>설명{editing ? ' · QEMU 명령줄' : ''}</span><span class="state" class:changed={!!form.description}>{form.description || '없음'}</span></summary>
				<div class="group">
					<label><span>설명 (선택)</span><input bind:value={form.description} maxlength="200" placeholder="예: 게임용, 테스트 서버" disabled={!writable} /></label>
					{#if editing}
						{#if command}
							<pre class="cmd">{cmdLines(command)}</pre>
							<button type="button" class="link" onclick={() => (command = null)}>닫기</button>
						{:else}
							<button type="button" class="link" onclick={showCommand}>QEMU 명령줄 보기 (저장된 설정 기준)</button>
						{/if}
					{/if}
				</div>
			</details>
		</div>
	</div>

	<div class="bar">
		<Button onclick={oncancel}>취소</Button>
		<Button variant="primary" type="submit" disabled={!writable || busy || !form.name.trim() || (byHand && !form.pin?.length)}>{editing ? '저장' : startAfter ? '만들고 시작' : '만들기'}</Button>
	</div>
</form>

<style>
	/* Left: what is being made. Right: the choices. In a narrow pane the
	   picture is a slim strip on top. */
	.vmform {
		display: grid;
		gap: var(--sp-4);
		accent-color: var(--accent-start);
	}

	aside {
		min-width: 0;
	}

	@container pane (min-width: 640px) {
		.vmform {
			grid-template-columns: minmax(0, 5fr) minmax(0, 6fr);
			gap: var(--sp-4) var(--sp-6);
		}

		aside {
			position: sticky;
			top: calc(var(--header-h) + var(--tabs-h) + var(--sp-4));
			align-self: start;
		}

		.bar {
			grid-column: 2;
		}
	}

	.fields,
	.group {
		display: grid;
		gap: var(--sp-3);
		min-width: 0;
	}

	.two {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(min(100%, 11rem), 1fr));
		gap: var(--sp-3);
		align-items: end;
	}

	.iso {
		display: flex;
		gap: var(--sp-2);
		align-items: end;
	}

	.iso > label {
		flex: 1;
	}

	.checks {
		display: flex;
		flex-wrap: wrap;
		gap: var(--sp-2) var(--sp-4);
	}

	input:not([type='checkbox'], [type='range']),
	select {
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

	input[type='range'] {
		width: 100%;
		margin: var(--sp-1) 0;
	}

	.slide b {
		color: var(--text);
		font-size: var(--fs-card-title);
		font-weight: var(--fw-semibold);
	}

	.slide i {
		font-style: normal;
	}

	.more {
		border-bottom: 1px solid var(--border);
	}

	.caption {
		font-size: var(--fs-caption);
		color: var(--text-muted);
		padding-bottom: var(--sp-2);
	}

	details {
		border-top: 1px solid var(--border);
	}

	summary {
		display: flex;
		justify-content: space-between;
		align-items: center;
		gap: var(--sp-3);
		min-height: var(--row-h);
		cursor: pointer;
		list-style: none;
	}

	summary::-webkit-details-marker {
		display: none;
	}

	summary > span:first-child::before {
		content: '›';
		display: inline-block;
		width: var(--sp-3);
		margin-right: var(--sp-1);
		text-align: center;
		color: var(--text-muted);
	}

	details[open] > summary > span:first-child::before {
		rotate: 90deg;
	}

	summary > span:first-child {
		flex: none;
	}

	.state {
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		font-size: var(--fs-caption);
		color: var(--text-muted);
	}

	.state.changed {
		color: var(--warn);
	}

	.group {
		padding: var(--sp-1) 0 var(--sp-4) var(--sp-4);
	}

	/* Always in reach, above the page's footer. */
	.bar {
		position: sticky;
		bottom: var(--footer-h);
		z-index: 5;
		display: flex;
		justify-content: flex-end;
		gap: var(--sp-2);
		padding: var(--sp-3) 0;
		background: var(--surface);
		border-top: 1px solid var(--border);
	}

	@media (max-width: 640px) {
		/* Fingers, and no zooming in on a field (iOS does below 16px). */
		input:not([type='checkbox'], [type='range']),
		select {
			height: 44px;
			font-size: 16px;
		}

		summary {
			min-height: 44px;
		}

		.check {
			padding: var(--sp-1) 0;
		}

		.bar > :global(.btn) {
			flex: 1;
			height: 44px;
		}

		.iso > :global(.btn) {
			height: 44px;
		}
	}

	label:not(.check, .thread) {
		display: grid;
		gap: 2px;
		min-width: 0;
	}

	label > span:first-child:not(.muted) {
		font-size: var(--fs-caption);
		color: var(--text-muted);
	}

	.check {
		display: flex;
		gap: var(--sp-2);
		align-items: flex-start;
		font-size: var(--fs-caption);
	}

	.off {
		opacity: 0.6;
	}

	.hint {
		font-size: var(--fs-caption);
		color: var(--text-muted);
		margin: 0;
	}

	.warn {
		color: var(--warn);
	}

	.muted {
		color: var(--text-muted);
	}

	.tpl,
	.seg {
		display: flex;
		flex-wrap: wrap;
		gap: var(--sp-1);
	}

	.tpl button,
	.seg button {
		background: var(--surface-2);
		border: 1px solid var(--border);
		border-radius: var(--r-control);
		padding: var(--sp-1) var(--sp-3);
		color: var(--text-muted);
		cursor: pointer;
		font: inherit;
	}


	.tpl button.on,
	.seg button.on {
		color: var(--text);
		border-color: var(--accent-start);
		box-shadow: inset 0 -2px 0 var(--accent-start);
	}

	.row {
		display: flex;
		flex-wrap: wrap;
		gap: var(--sp-2);
		align-items: end;
	}

	.row > label {
		flex: 1 1 9rem;
	}

	.row.nic > label:first-of-type {
		flex-basis: 16rem;
	}

	.tag {
		flex: 0 0 4.5rem;
		font-size: var(--fs-caption);
		font-weight: var(--fw-semibold);
		padding-bottom: var(--sp-1);
	}

	.cores {
		display: flex;
		flex-wrap: wrap;
		gap: var(--sp-1);
	}

	.core {
		display: grid;
		gap: 2px;
		border: 1px solid var(--border);
		border-radius: var(--r-control);
		padding: 2px var(--sp-1);
		font-size: var(--fs-caption);
	}

	.thread {
		display: flex;
		gap: 4px;
		align-items: center;
	}

	.thread.taken {
		color: var(--warn);
	}

	.shares {
		display: grid;
		grid-template-columns: repeat(auto-fill, minmax(8rem, 1fr));
		gap: var(--sp-1);
	}

	.link {
		justify-self: start;
		background: none;
		border: 0;
		padding: 0 0 var(--sp-1);
		color: var(--accent-start);
		cursor: pointer;
		text-decoration: underline;
		font-size: var(--fs-caption);
	}

	.actions {
		display: flex;
		flex-wrap: wrap;
		justify-content: flex-end;
		align-items: center;
		gap: var(--sp-2);
	}

	.actions.start {
		justify-content: flex-start;
	}

	.mono,
	.cmd,
	code {
		font-family: Consolas, 'Cascadia Mono', Menlo, ui-monospace, monospace;
	}

	.cmd {
		font-size: var(--fs-caption);
		background: var(--surface-2);
		border-radius: var(--r-control);
		padding: var(--sp-2);
		overflow: auto;
		max-height: 20rem;
		margin: 0;
		white-space: pre;
	}
</style>
