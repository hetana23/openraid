// The VM form's templates, and what its basic view does not show
// (docs/ko/design-vms.md §6).
import type { ISO, VMInput } from './api.ts';

export type Template = { id: string; label: string; os: 'linux' | 'windows'; set: Partial<VMInput> };
export const templates: Template[] = [
	{ id: 'windows11', label: 'Windows 11', os: 'windows', set: { memoryMB: 4096, diskGB: 64, tpm: true, secureBoot: true } },
	{ id: 'windows10', label: 'Windows 10', os: 'windows', set: { memoryMB: 4096, diskGB: 64, tpm: false, secureBoot: false } },
	{ id: 'windows-server', label: 'Windows Server', os: 'windows', set: { memoryMB: 4096, diskGB: 64, tpm: true, secureBoot: true } },
	{ id: 'ubuntu', label: 'Ubuntu', os: 'linux', set: { memoryMB: 4096, diskGB: 32 } },
	{ id: 'debian', label: 'Debian', os: 'linux', set: { memoryMB: 2048, diskGB: 32 } },
	{ id: 'fedora', label: 'Fedora', os: 'linux', set: { memoryMB: 4096, diskGB: 32 } },
	{ id: 'linux', label: '기타 Linux', os: 'linux', set: { memoryMB: 2048, diskGB: 32 } },
	{ id: 'other', label: '기타 OS (BIOS)', os: 'linux', set: { memoryMB: 2048, diskGB: 32, firmware: 'bios', diskBus: 'sata', netModel: 'e1000', video: 'vga' } }
];

export const blank = (): VMInput => ({
	name: '', os: 'linux', cpus: 2, memoryMB: 2048, diskGB: 32, iso: '', autostart: false, performance: false, network: '', pci: [], usb: [],
	description: '', template: 'ubuntu', cpuMode: '', pin: [], machine: '', firmware: '', secureBoot: null, tpm: null, hyperv: null,
	usbController: '', video: '', sound: '', diskBus: '', diskFormat: '', disks: [], isoBus: '', driverISO: '', injectDrivers: null, bootFrom: '', netModel: '', mac: '', nics: [], shares: []
});

/** Names the advanced settings that differ from the template's, so the basic view can say they are there. */
export function hiddenChanges(f: VMInput, isNew: boolean): string[] {
	const t = templates.find((x) => x.id === f.template && x.os === f.os);
	const base: VMInput = { ...blank(), os: f.os, ...t?.set };
	// '' and the option it stands for are the same choice.
	const norm = (v: string | undefined, same: string) => (v === same ? '' : (v ?? ''));
	const secure = (x: VMInput) => x.firmware !== 'bios' && x.machine !== 'i440fx' && (x.secureBoot ?? x.os === 'windows');
	const sw = (v: boolean | null | undefined) => v ?? f.os === 'windows';
	const some = (what: string, n: number | undefined, unit = '개') => (n ? `${what} ${n}${unit}` : '');
	const diff = (what: string, a: unknown, b: unknown) => (a !== b ? what : '');
	return [
		diff('CPU 모드', norm(f.cpuMode, 'host'), ''),
		some('직접 고른 코어', f.pin?.length),
		diff('성능 모드', !!f.performance, false),
		diff('머신 종류', norm(f.machine, 'q35'), ''),
		diff('BIOS', norm(f.firmware, 'uefi'), norm(base.firmware, 'uefi')),
		diff('보안 부팅', secure(f), secure(base)),
		diff('TPM', sw(f.tpm), sw(base.tpm)),
		diff('Hyper-V 최적화', sw(f.hyperv), sw(base.hyperv)),
		diff('USB 컨트롤러', norm(f.usbController, 'xhci'), ''),
		diff('디스크 형식', norm(f.diskFormat, 'raw'), ''),
		diff('디스크 연결 방식', f.diskBus ?? '', base.diskBus),
		some('추가 디스크', f.disks?.length),
		diff('드라이버 ISO', f.driverISO ?? '', ''),
		diff('CD 연결 방식', norm(f.isoBus, 'sata'), ''),
		diff('부팅 순서', norm(f.bootFrom, 'disk'), ''),
		diff('화면 장치', f.video ?? '', base.video),
		diff('소리 장치', norm(f.sound, 'none'), ''),
		some('공유 폴더', f.shares?.length),
		diff('네트워크 카드 종류', f.netModel ?? '', base.netModel),
		isNew && f.mac ? 'MAC 주소' : '',
		some('추가 네트워크 카드', f.nics?.length)
	].filter(Boolean);
}

/** Whether Windows drivers can be taken from an image on the NAS (the server's rule: virtio-win*.iso, or the one chosen). */
export function hasDriverISO(isos: ISO[], chosen: string | undefined): boolean {
	if (chosen && chosen !== 'none') return isos.some((i) => i.name === chosen && !i.missing);
	return isos.some((i) => /^virtio-win.*\.iso$/.test(i.name) && !i.missing);
}

const KEY = 'openraid.vms.advanced';

export function loadAdvanced(): boolean {
	try {
		return localStorage.getItem(KEY) === '1';
	} catch {
		return false;
	}
}

export function saveAdvanced(on: boolean) {
	try {
		localStorage.setItem(KEY, on ? '1' : '0');
	} catch {
		// storage unavailable: the view still applies to this page view
	}
}
