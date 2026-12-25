// Overall server health — the "3-second answer" of DESIGN_GUIDE.md §0.
import type { ArrayStatus, Disk, SystemInfo } from './api.ts';
import { percent } from './format.ts';
import { TEMP_DANGER, TEMP_WARN, USAGE_DANGER, type Status } from './status.ts';

// A sync older than this with unsynced changes is worth a warning.
const SYNC_STALE_MS = 24 * 60 * 60 * 1000;

export interface Health {
	status: Status;
	label: string; // short word for the badge
	issues: string[]; // human-readable problems, worst first
	links: string[]; // where to look at each issue (same order)
}

// Where each kind of problem is looked at and fixed.
const STORAGE = '/storage';
const CONFIG = '/system#backup';
const LOGS = '/system#logs';

export function health(
	array: ArrayStatus | null,
	disks: Disk[] | null,
	configSource?: SystemInfo['configSource'],
	configWarnings: string[] = []
): Health {
	if (!array || !disks) return { status: 'unknown', label: '알 수 없음', issues: [], links: [] };

	// [text, where] pairs; split into issues/links at the end
	type Issue = [string, string];
	const dangerL: Issue[] = [];
	const warnL: Issue[] = [];
	let at = STORAGE; // where the next pushed issues are looked at
	const danger = { push: (...t: string[]) => dangerL.push(...t.map((x): Issue => [x, at])) };
	const warn = { push: (...t: string[]) => warnL.push(...t.map((x): Issue => [x, at])) };

	// Settings come from the boot USB; anything else means changes may not stick.
	at = CONFIG;
	if (configSource === 'builtin') danger.push('부팅 USB 설정을 읽지 못해 기본 설정으로 동작 중');
	if (configSource === 'backup') warn.push('설정 파일이 손상되어 백업(.bak)으로 동작 중');
	at = LOGS;
	warn.push(...configWarnings);
	at = STORAGE;
	const configured = array.dataDisks > 0;

	if (configured && array.state === 'stopped') {
		if (array.stoppedByUser) warn.push('어레이가 정지되어 있음 (수동)');
		else danger.push('어레이 중지됨');
	}
	if (array.state === 'degraded') danger.push('어레이 성능 저하');
	// A mirror reports its own problem.
	if (configured && !array.protected && array.state !== 'stopped' && array.parityMode !== 'mirror') warn.push('패리티 보호 없음');

	// Snapshot parity (SnapRAID) protects only what the last sync captured.
	const snap = array.snapshot;
	if (configured && snap) {
		if (snap.errors > 0) danger.push(`손상된 곳 ${snap.errors}개 — 대시보드에서 손상된 파일을 되살리세요`);
		if (snap.syncInProgress) warn.push('중단된 패리티 동기화가 있음');
		if (!snap.lastSync) warn.push('패리티 동기화가 한 번도 실행되지 않음');
		else if (snap.pendingChanges > 0 && Date.now() - Date.parse(snap.lastSync) > SYNC_STALE_MS)
			warn.push(`마지막 동기화 이후 파일 ${snap.pendingChanges}개가 보호되지 않음`);
	}
	// Backend-reported problems (missing disks are already covered per disk).
	for (const p of array.problems ?? []) if (!p.includes('찾을 수 없음')) warn.push(p);

	for (const d of disks) {
		if (d.state === 'failed' || d.state === 'missing') danger.push(`${d.name} 사용 불가`);
		if (d.tempC != null && d.tempC >= TEMP_DANGER) danger.push(`${d.name} ${d.tempC}°C`);
		else if (d.tempC != null && d.tempC >= TEMP_WARN) warn.push(`${d.name} ${d.tempC}°C`);
		if (d.smartKnown && !d.smartOk) warn.push(`${d.name} SMART 경고`);
		if ((d.role === 'data' || d.role === 'cache') && percent(d.usedBytes, d.sizeBytes) >= USAGE_DANGER)
			warn.push(`${d.name} 공간 부족`);
	}

	const split = (l: Issue[]) => ({ issues: l.map((i) => i[0]), links: l.map((i) => i[1]) });
	if (dangerL.length) return { status: 'danger', label: '오류', ...split([...dangerL, ...warnL]) };
	if (warnL.length) return { status: 'warn', label: '경고', ...split(warnL) };
	// No array yet (e.g. the read-only "host" backend): nothing is wrong, but
	// nothing is protected either, so don't claim "Healthy".
	if (!configured) return { status: 'unknown', label: '어레이 없음', issues: ['어레이가 구성되지 않았습니다'], links: [STORAGE] };
	return { status: 'ok', label: '정상', issues: [], links: [] };
}
