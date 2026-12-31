import { expect, test } from 'vitest';
import type { App } from './api.ts';
import { sortApps, type SortKey } from './appsort.ts';

const app = (name: string, more: Partial<App> = {}) => ({ name, state: 'running', cpuPercent: 0, memBytes: 0, ...more }) as App;
const list = [
	app('web10', { cpuPercent: 5, memBytes: 10, webPort: 9000, startedAt: '2026-12-30T00:00:00Z' }),
	app('db', { state: 'stopped', cpuPercent: 0, autostart: true }),
	app('web2', { cpuPercent: 50, memBytes: 5, ports: [80], startedAt: '2026-12-01T00:00:00Z', updateAvailable: true }),
	app('bad', { cpuPercent: 1, memBytes: 99, trouble: 'x', webPort: 8080, startedAt: '2026-12-31T00:00:00Z' })
];
const order = (key: SortKey, desc = false) => sortApps(list, { key, desc }).map((a) => a.name).join(' ');

test('by name, numbers as numbers', () => {
	expect(order('name')).toBe('bad db web2 web10');
	expect(order('name', true)).toBe('web10 web2 db bad');
});

test('an app without the value is last in both directions', () => {
	expect(order('cpu', true)).toBe('web2 web10 bad db');
	expect(order('cpu')).toBe('bad web10 web2 db');
	expect(order('mem', true)).toBe('bad web10 web2 db');
	expect(order('port')).toBe('web2 bad web10 db');
	expect(order('port', true)).toBe('web10 bad web2 db');
});

test('longest running first when descending', () => {
	expect(order('up', true)).toBe('web2 web10 bad db');
	expect(order('up')).toBe('bad web10 web2 db');
});

test('trouble, updates and autostart come first; ties by name', () => {
	expect(order('state')).toBe('bad web2 web10 db');
	expect(order('update')).toBe('web2 bad db web10');
	expect(order('auto')).toBe('db bad web2 web10');
});

test('the given list is left alone', () => {
	order('name');
	expect(list[0].name).toBe('web10');
});
