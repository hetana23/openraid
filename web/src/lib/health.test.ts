import { describe, expect, it } from 'vitest';
import type { ArrayStatus, Disk } from './api.ts';
import { health } from './health.ts';

const array = (over: Partial<ArrayStatus> = {}): ArrayStatus => ({
	state: 'started',
	parityMode: 'snapshot',
	protected: true,
	sizeBytes: 8e12,
	usedBytes: 1e12,
	parityDisks: 1,
	dataDisks: 2,
	snapshot: {
		lastSync: new Date().toISOString(),
		checkedAt: new Date().toISOString(),
		pendingChanges: 0,
		neverScrubbedPct: 0,
		oldestScrubDays: 0,
		errors: 0,
		syncInProgress: false,
		warnings: [],
		added: 0,
		removed: 0,
		updated: 0,
		moved: 0
	} as ArrayStatus['snapshot'],
	stoppedByUser: false,
	problems: [],
	...over
});

const disk = (over: Partial<Disk> = {}): Disk =>
	({
		id: 'ata-X',
		name: 'disk1',
		role: 'data',
		state: 'active',
		sizeBytes: 4e12,
		usedBytes: 1e12,
		tempC: 35,
		smartKnown: true,
		smartOk: true,
		...over
	}) as Disk;

describe('health', () => {
	it('is unknown until data arrives', () => {
		expect(health(null, null).status).toBe('unknown');
	});
	it('is healthy for a protected, started array', () => {
		expect(health(array(), [disk()]).status).toBe('ok');
	});
	it('is an error when a disk is missing or the array is degraded', () => {
		const h = health(array({ state: 'degraded' }), [disk({ state: 'missing' })]);
		expect(h.status).toBe('danger');
		expect(h.issues.join(' ')).toContain('disk1 사용 불가');
	});
	it('only warns for an array the user stopped', () => {
		const h = health(array({ state: 'stopped', stoppedByUser: true }), [disk()]);
		expect(h.status).toBe('warn');
	});
	it('treats the built-in config as an error (changes would not stick)', () => {
		expect(health(array(), [disk()], 'builtin').status).toBe('danger');
	});
	it('passes config warnings through (e.g. boot USB pulled out)', () => {
		const h = health(array(), [disk()], 'file', ['부팅 USB 를 찾을 수 없습니다']);
		expect(h.status).toBe('warn');
		expect(h.issues).toContain('부팅 USB 를 찾을 수 없습니다');
	});
	it('warns about hot and full disks', () => {
		const h = health(array(), [disk({ tempC: 50, usedBytes: 3.9e12 })]);
		expect(h.issues).toEqual(expect.arrayContaining(['disk1 50°C', 'disk1 공간 부족']));
	});
	it('does not call an unconfigured system healthy', () => {
		expect(health(array({ dataDisks: 0 }), []).label).toBe('어레이 없음');
	});

	it('links each issue to the page that shows it', () => {
		const h = health(array({ protected: false }), [], 'backup', ['share x: folder missing']);
		expect(h.issues.length).toBe(h.links.length);
		expect(h.links[h.issues.indexOf('설정 파일이 손상되어 백업(.bak)으로 동작 중')]).toBe('/system#backup');
		expect(h.links[h.issues.indexOf('share x: folder missing')]).toBe('/system#logs');
		expect(h.links[h.issues.indexOf('패리티 보호 없음')]).toBe('/storage');
	});

	it('a mirror says itself what is wrong, never "no parity"', () => {
		const mirror = { parityMode: 'mirror' as const, parityDisks: 0, snapshot: null };
		expect(health(array(mirror), [disk()]).status).toBe('ok');
		const h = health(array({ ...mirror, protected: false, problems: ['disk1 미러를 만드는 중입니다'] }), [disk()]);
		expect(h.status).toBe('warn');
		expect(h.issues).toEqual(['disk1 미러를 만드는 중입니다']);
	});
});
