// Decimal units, matching how drives are labelled (8 TB = 8e12 bytes).
export function bytes(n: number): string {
	const units = ['B', 'KB', 'MB', 'GB', 'TB', 'PB'];
	let i = 0;
	while (n >= 1000 && i < units.length - 1) {
		n /= 1000;
		i++;
	}
	return `${n.toFixed(i === 0 ? 0 : 1)} ${units[i]}`;
}

export function rate(bytesPerSec: number): string {
	return `${bytes(bytesPerSec)}/s`;
}

// "1:05:30" / "4:12" style remaining time.
export function eta(ns: number): string {
	const s = Math.max(0, Math.round(ns / 1e9));
	const h = Math.floor(s / 3600);
	const m = Math.floor((s % 3600) / 60);
	const sec = s % 60;
	const mm = h > 0 ? String(m).padStart(2, '0') : String(m);
	return `${h > 0 ? `${h}:` : ''}${mm}:${String(sec).padStart(2, '0')}`;
}

export const jobKindLabel: Record<string, string> = {
	sync: '패리티 동기화',
	'force-sync': '강제 패리티 동기화',
	scrub: '패리티 검사',
	stop: '어레이 정지',
	start: '어레이 시작',
	import: '어레이 가져오기',
	create: '어레이 만들기',
	'add-disk': '디스크 추가',
	replace: '디스크 교체',
	rebuild: '디스크 복구',
	repair: '손상된 파일 되살리기',
	'parity-swap': '패리티 옮기기',
	'copy-in': '파일 가져오기',
	'net-copy-in': '네트워크로 가져오기',
	'shr-try': '시놀로지 디스크 시험',
	'keep-shr': '시놀로지 디스크 이어 쓰기',
	'shr-mirror': '미러 만들기',
	update: 'OS 업데이트 준비',
	'app-backup': '앱 데이터 백업',
	'app-move': '앱 폴더를 SSD 로 옮기기'
};

export const jobStateLabel: Record<string, string> = {
	succeeded: '완료',
	failed: '실패',
	cancelled: '취소됨',
	refused: '거부됨'
};

export function percent(used: number, total: number): number {
	return total > 0 ? Math.round((used / total) * 100) : 0;
}

export function duration(seconds: number): string {
	const d = Math.floor(seconds / 86400);
	const h = Math.floor((seconds % 86400) / 3600);
	const m = Math.floor((seconds % 3600) / 60);
	if (d > 0) return `${d}일 ${h}시간`;
	if (h > 0) return `${h}시간 ${m}분`;
	return `${m}분`;
}

// Relative time in Korean: "방금", "5분 전", "2시간 전", "3일 전".
export function ago(iso: string, now = Date.now()): string {
	const s = Math.max(0, Math.round((now - new Date(iso).getTime()) / 1000));
	if (s < 60) return '방금';
	if (s < 3600) return `${Math.floor(s / 60)}분 전`;
	if (s < 86400) return `${Math.floor(s / 3600)}시간 전`;
	return `${Math.floor(s / 86400)}일 전`;
}

export const roleLabel: Record<string, string> = {
	parity: '패리티',
	data: '데이터',
	mirror: '미러',
	cache: 'SSD 풀',
	unassigned: '미할당'
};

// SSD wear (mirrors storage.SSDWear in Go): written per day over the drive's
// whole life, and years left if it keeps wearing at the same pace.
export function wearPerDay(w: { writtenBytes: number; powerOnHours: number }): number {
	if (w.powerOnHours < 24 || !w.writtenBytes) return 0;
	return w.writtenBytes / Math.floor(w.powerOnHours / 24);
}

export function wearYearsLeft(w: { usedPercent: number; powerOnHours: number }): number {
	if (w.usedPercent <= 0 || w.powerOnHours < 24 * 7) return 0;
	const perDay = w.usedPercent / (w.powerOnHours / 24);
	return (100 - w.usedPercent) / perDay / 365;
}

// wearLevel: ok below 80 %, warn from 80, danger from 90 (as the backend's warnings).
export function wearLevel(usedPercent: number): 'ok' | 'warn' | 'danger' | 'unknown' {
	if (usedPercent < 0) return 'unknown';
	return usedPercent >= 90 ? 'danger' : usedPercent >= 80 ? 'warn' : 'ok';
}
