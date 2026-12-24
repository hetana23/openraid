// Ports of an app, for the Docker page: all of them, none left out.
import type { App } from './api.ts';

export interface PortRange {
	from: number;
	to: number;
	app?: App; // the app behind it, when that one goes through this app (a VPN)
}

// The ports besides the main one; neighbours are joined (50000–50010).
export function otherPorts(a: App, list: App[]): PortRange[] {
	const main = a.webPort || a.ports?.[0];
	const out: PortRange[] = [];
	for (const p of [...new Set(a.ports ?? [])].sort((x, y) => x - y)) {
		if (p === main) continue;
		const app = list.find((x) => x.name !== a.name && x.via?.includes(a.name) && x.ports?.includes(p));
		const last = out.at(-1);
		if (last && last.to === p - 1 && last.app === app) last.to = p;
		else out.push({ from: p, to: p, app });
	}
	return out;
}
