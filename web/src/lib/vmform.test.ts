import { expect, test } from 'vitest';
import { blank, changes, hasDriverISO, templates } from './vmform.ts';

const from = (id: string) => {
	const t = templates.find((x) => x.id === id)!;
	return { ...blank(), template: id, os: t.os, ...t.set };
};

const all = (f: ReturnType<typeof blank>, isNew: boolean) => Object.values(changes(f, isNew)).flat();

test('a template as it is hides nothing', () => {
	for (const t of templates) expect(all(from(t.id), true), t.id).toEqual([]);
});

test('spelled-out defaults are not changes', () => {
	const f = { ...from('windows11'), cpuMode: 'host', machine: 'q35', firmware: 'uefi', usbController: 'xhci', diskFormat: 'raw', isoBus: 'sata', bootFrom: 'disk', sound: 'none', hyperv: true } as const;
	expect(all({ ...f }, true)).toEqual([]);
});

test('changes are named', () => {
	const f = { ...from('windows11'), tpm: false, pin: [2, 3], diskBus: 'sata' as const, shares: ['media'], mac: '52:54:00:00:00:01' };
	expect(all(f, true)).toEqual(['직접 고른 코어 2개', 'TPM', '연결 방식', '공유 폴더 1개', 'MAC 주소']);
	expect(all(f, false)).not.toContain('MAC 주소'); // every existing VM has one
});

test('changes are in their group', () => {
	const c = changes({ ...from('ubuntu'), sound: 'ich9', performance: true }, true);
	expect(c.display).toEqual(['소리 장치']);
	expect(c.cpu).toEqual(['성능 모드']);
	expect(c.machine).toEqual([]);
});

test('a VM from before templates', () => {
	expect(all({ ...blank(), template: '', os: 'windows' }, false)).toEqual([]);
});

test('driver ISO', () => {
	const isos = [{ name: 'win.iso', size: 1 }, { name: 'virtio-win-0.1.iso', size: 1 }];
	expect(hasDriverISO(isos, '')).toBe(true);
	expect(hasDriverISO(isos, 'none')).toBe(true); // no second CD, but still a source
	expect(hasDriverISO(isos, 'gone.iso')).toBe(false);
	expect(hasDriverISO([{ name: 'virtio-win.iso', size: 0, missing: true }], '')).toBe(false);
});
