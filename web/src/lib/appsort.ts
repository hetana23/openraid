// Order of the app list on the Docker page. The choice is a per-viewer
// convenience kept in localStorage, like the theme.
import type { App } from './api.ts';

export const sortLabels = {
	name: '이름',
	state: '상태',
	update: '업데이트',
	port: '접속 포트',
	cpu: 'CPU 사용량',
	mem: '메모리 사용량',
	auto: '자동 시작',
	up: '켜진 시간'
};
export type SortKey = keyof typeof sortLabels;
export interface Sort {
	key: SortKey;
	desc: boolean;
}

// The direction a choice starts with: what one looks for comes first.
export const firstDesc = (key: SortKey) => ['cpu', 'mem', 'up'].includes(key);

const stateRank: Record<App['state'], number> = { error: 0, partial: 1, starting: 2, running: 3, paused: 4, stopped: 5 };
const isOn = (a: App) => a.state === 'running' || a.state === 'partial';

// undefined: the app has no such value and goes last, in both directions.
function value(a: App, key: SortKey): number | undefined {
	switch (key) {
		case 'state':
			return a.error || a.trouble || a.health === 'unhealthy' ? 0 : stateRank[a.state];
		case 'update':
			return a.updateAvailable ? 0 : a.updateChecked ? 1 : 2;
		case 'port':
			return a.webPort || a.ports?.[0];
		case 'cpu':
			return isOn(a) ? a.cpuPercent : undefined;
		case 'mem':
			return isOn(a) ? a.memBytes : undefined;
		case 'auto':
			return a.autostart ? 0 : 1;
		case 'up':
			return isOn(a) && a.startedAt ? -Date.parse(a.startedAt) : undefined; // larger: on for longer
	}
}

export function sortApps(list: App[], { key, desc }: Sort): App[] {
	const byName = (a: App, b: App) => a.name.localeCompare(b.name, 'ko', { numeric: true });
	const dir = desc ? -1 : 1;
	return [...list].sort((a, b) => {
		if (key === 'name') return dir * byName(a, b);
		const x = value(a, key);
		const y = value(b, key);
		if (x === undefined || y === undefined) return Number(x === undefined) - Number(y === undefined) || byName(a, b);
		return dir * (x - y) || byName(a, b);
	});
}

const KEY = 'openraid.apps.sort';

export function loadSort(): Sort {
	try {
		const s = JSON.parse(localStorage.getItem(KEY) ?? '');
		if (Object.hasOwn(sortLabels, s.key)) return { key: s.key, desc: !!s.desc };
	} catch {
		// nothing stored, damaged or no storage
	}
	return { key: 'name', desc: false };
}

export function saveSort(s: Sort) {
	try {
		localStorage.setItem(KEY, JSON.stringify(s));
	} catch {
		// storage unavailable: the order still applies to this page view
	}
}
