import { expect, test } from 'vitest';
import type { App } from './api.ts';
import { otherPorts } from './ports.ts';

const app = (name: string, webPort: number, ports: number[], via?: string[]) => ({ name, webPort, ports, via }) as App;
const short = (a: App, list: App[]) => otherPorts(a, list).map((p) => [p.from, p.to, p.app?.name]);

test('a VPN shows every port and the app behind it', () => {
	const vpn = app('gluetun', 8888, [8085, 8888]);
	const qb = app('qbittorrent', 8085, [8085], ['gluetun']);
	expect(short(vpn, [vpn, qb])).toEqual([[8085, 8085, 'qbittorrent']]);
	expect(short(qb, [vpn, qb])).toEqual([]);
});

test('neighbours are joined, the main port is not repeated', () => {
	const a = app('a', 81, [80, 81, 82, 83, 443]);
	expect(short(a, [a])).toEqual([[80, 80, undefined], [82, 83, undefined], [443, 443, undefined]]);
	// without a web page the first port is the main one
	expect(short(app('db', 0, [5432, 5433]), [])).toEqual([[5433, 5433, undefined]]);
});
