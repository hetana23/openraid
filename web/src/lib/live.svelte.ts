// Shared live data. Each resource is polled once no matter how many
// components use it; polling stops when the last user unmounts.
// Replace with WebSocket push once the API has it.
import { api } from './api.ts';

export interface Live<T> {
	data: T | null;
	error: string | null;
}

export interface Resource<T> {
	(): Live<T>; // call from a component's <script> to subscribe for its lifetime
	refresh: () => Promise<void>; // fetch now, e.g. after an action
}

function shared<T>(
	fn: () => Promise<T>,
	intervalMs = 5000,
	onData?: (data: T) => void
): Resource<T> {
	const state = $state<Live<T>>({ data: null, error: null });
	let refs = 0;
	let timer: ReturnType<typeof setInterval> | undefined;

	const tick = async () => {
		try {
			const data = await fn();
			state.data = data;
			state.error = null;
			onData?.(data);
		} catch (e) {
			state.error = e instanceof Error ? e.message : String(e);
		}
	};

	const shown = () => {
		if (!document.hidden) tick();
	};

	const use = () => {
		$effect(() => {
			if (refs++ === 0) {
				tick();
				timer = setInterval(tick, intervalMs);
				// Browsers slow the timer down in a hidden tab: catch up when it shows.
				document.addEventListener('visibilitychange', shown);
			}
			return () => {
				if (--refs === 0) {
					clearInterval(timer);
					document.removeEventListener('visibilitychange', shown);
				}
			};
		});
		return state;
	};
	return Object.assign(use, { refresh: tick });
}

// Recent network throughput for the sparkline (~3 minutes at 3 s).
const HISTORY = 60;
export const netHistory = $state<{ rx: number[]; tx: number[] }>({ rx: [], tx: [] });

export const useSystem = shared(api.system, 3000);
export const useArray = shared(api.array);
export const useDisks = shared(api.disks);
export const useShares = shared(api.shares, 30000);
export const useApps = shared(api.apps);
export const useVMs = shared(api.vms);
export const useNotifications = shared(api.notifications, 30000);
export const useJobs = shared(api.jobs, 2000);
export const useNetwork = shared(api.network, 3000, (ifs) => {
	const rx = ifs.reduce((n, i) => n + i.rxBytesPerSec, 0);
	const tx = ifs.reduce((n, i) => n + i.txBytesPerSec, 0);
	netHistory.rx = [...netHistory.rx, rx].slice(-HISTORY);
	netHistory.tx = [...netHistory.tx, tx].slice(-HISTORY);
});
