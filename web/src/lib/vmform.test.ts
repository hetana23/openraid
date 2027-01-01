import { expect, test } from 'vitest';
import { blank, hasDriverISO, hiddenChanges, templates } from './vmform.ts';

const from = (id: string) => {
	const t = templates.find((x) => x.id === id)!;
	return { ...blank(), template: id, os: t.os, ...t.set };
};

test('a template as it is hides nothing', () => {
	for (const t of templates) expect(hiddenChanges(from(t.id), true), t.id).toEqual([]);
});

test('spelled-out defaults are not changes', () => {
	const f = { ...from('windows11'), cpuMode: 'host', machine: 'q35', firmware: 'uefi', usbController: 'xhci', diskFormat: 'raw', isoBus: 'sata', bootFrom: 'disk', sound: 'none', hyperv: true } as const;
	expect(hiddenChanges({ ...f }, true)).toEqual([]);
});

test('changes are named', () => {
	const f = { ...from('windows11'), tpm: false, pin: [2, 3], diskBus: 'sata' as const, shares: ['media'], mac: '52:54:00:00:00:01' };
	expect(hiddenChanges(f, true)).toEqual(['직접 고른 코어 2개', 'TPM', '디스크 연결 방식', '공유 폴더 1개', 'MAC 주소']);
	expect(hiddenChanges(f, false)).not.toContain('MAC 주소'); // every existing VM has one
});

test('a VM from before templates', () => {
	expect(hiddenChanges({ ...blank(), template: '', os: 'windows' }, false)).toEqual([]);
});

test('driver ISO', () => {
	const isos = [{ name: 'win.iso', size: 1 }, { name: 'virtio-win-0.1.iso', size: 1 }];
	expect(hasDriverISO(isos, '')).toBe(true);
	expect(hasDriverISO(isos, 'none')).toBe(true); // no second CD, but still a source
	expect(hasDriverISO(isos, 'gone.iso')).toBe(false);
	expect(hasDriverISO([{ name: 'virtio-win.iso', size: 0, missing: true }], '')).toBe(false);
});
