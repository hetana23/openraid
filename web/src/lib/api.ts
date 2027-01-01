// Typed client for the openraidd REST API. Types mirror internal/storage and
// internal/api in the Go code; keep them in sync when the API changes.

export type DiskRole = 'parity' | 'data' | 'mirror' | 'cache' | 'unassigned';
export type DiskState = 'active' | 'standby' | 'missing' | 'failed';
export type ArrayState = 'stopped' | 'started' | 'degraded' | 'syncing';
export type ParityMode = 'realtime' | 'snapshot' | 'mirror' | 'none';

export interface Disk {
	id: string;
	name: string;
	device: string;
	model: string;
	serial: string;
	sizeBytes: number;
	usedBytes: number;
	role: DiskRole;
	state: DiskState;
	tempC: number | null;
	smartKnown: boolean; // false: SMART unreadable, smartOk is meaningless
	smartOk: boolean;
	warnings: string[] | null;
	rotational: boolean;
	transport: string;
	system: boolean; // holds the running OS — never assign to the array
	partitions: Partition[] | null;
	contents?: string; // what the disk holds now, e.g. 시놀로지 데이터
	wear?: SSDWear | null; // SSDs: from SMART
}

// SSDWear: how worn an SSD is (docs/ko/design-cache-pool.md §5).
export interface SSDWear {
	usedPercent: number; // manufacturer's estimate, 100 = rated life used; -1 unknown
	writtenBytes: number; // 0 unknown
	powerOnHours: number;
}

export interface CacheStatus {
	mounted: boolean;
	mount: string;
	filesystem: string; // xfs | ext4 | btrfs | btrfs-raid1
	devices: string[];
	sizeBytes: number;
	usedBytes: number;
}

export interface Partition {
	name: string;
	path: string;
	sizeBytes: number;
	fstype: string;
	label: string;
	mountpoints: string[] | null;
}

export interface ArrayStatus {
	state: ArrayState;
	parityMode: ParityMode;
	protected: boolean;
	sizeBytes: number;
	usedBytes: number;
	parityDisks: number;
	dataDisks: number;
	snapshot: SnapshotInfo | null; // snapshot parity (SnapRAID)
	stoppedByUser: boolean;
	problems: string[] | null;
	rebuildPending?: string[]; // replaced slots still to be rebuilt from parity
	cache?: CacheStatus | null; // SSD cache pool, when one is set up
	mirrors?: MirrorStatus[]; // Synology disks used as they are, one per slot
}

// MirrorStatus: a Synology disk and its second disk (storage.MirrorStatus in Go).
export interface MirrorStatus {
	slot: string;
	state: 'none' | 'ok' | 'checking' | 'copying' | 'degraded' | 'stopped';
	percent: number;
	secondsLeft: number; // 0 unknown
	rejoin?: string; // id of a connected disk that was left out
	sizeBytes: number; // a new second disk must be at least this big
}

export interface SnapshotInfo {
	lastSync: string | null; // RFC 3339
	checkedAt: string | null;
	pendingChanges: number;
	changesUnavailable?: string; // why pendingChanges is unknown (e.g. a disk is missing)
	added: number;
	removed: number;
	updated: number;
	moved: number;
	neverScrubbedPct: number;
	oldestScrubDays: number;
	errors: number;
	syncInProgress: boolean;
	warnings: string[] | null;
}

export interface SystemInfo {
	name: string;
	version: string;
	commit: string;
	hostname: string;
	os: string;
	arch: string;
	daemonUptimeSeconds: number;
	configSource: 'file' | 'backup' | 'builtin' | 'defaults';
	configWarnings?: string[]; // config problems that did not stop the daemon
	writable: boolean; // this client may change things (local-only until login exists)
	backend: string;
	cpuPercent: number;
	cpuCores: number;
	memTotalBytes: number;
	memUsedBytes: number;
	uptimeSeconds: number; // host uptime
	load1: number;
	cpuTempC: number | null;
}

export interface NetInterface {
	name: string;
	up: boolean;
	speedMbps: number;
	rxBytesPerSec: number;
	txBytesPerSec: number;
	addrs?: string[]; // real interfaces: CIDR, IPv4 first
	mac?: string;
}

export interface Notification {
	id: string;
	level: 'ok' | 'warn' | 'danger';
	title?: string; // real notifications have a short title
	message: string;
	time: string; // RFC 3339
}

export type ShareAccess = 'private' | 'public-read' | 'public';
// NFS export of a share: off, read-only, read-write.
export type NFSMode = '' | 'ro' | 'rw';

export interface Share {
	name: string;
	comment: string;
	usedBytes: number;
	smb: boolean;
	recycle?: boolean; // deleted files stay in #recycle for recycleDays
	recycleDays?: number;
	timeMachine?: boolean;
	timeMachineGB?: number;
	usageAt?: string; // when usedBytes was measured (daily)
	ownersFixed?: number; // root's files the daily pass last handed over
	ownersFixedAt?: string;
	ownersOther?: number; // files of other accounts: Windows cannot delete them
	nfs: boolean;
	nfsMode?: NFSMode;
	nfsHosts?: string[]; // empty: the local networks
	disks?: string[]; // placement rule: new files go to these data disks (empty: automatic)
	disksOn?: string[]; // data disks that hold the share's folder now
	useCache: boolean;
	// Real shares (snapraid backend); absent in the mock inventory.
	access?: ShareAccess;
	users?: string[];
	readUsers?: string[];
	path?: string;
	exists?: boolean;
	storage?: ShareStorage;
	folder?: string; // inside the pool, e.g. data/movie (usually the name)
}

// What sharing a folder would do, shown before it is shared.
export interface ShareFolderInfo {
	path: string;
	exists: boolean;
	entries: number; // files and folders whose owner becomes nobody:users
	more: boolean; // more than entries
	overlaps: string[]; // shares that contain this folder or lie inside it
}

export type ShareStorage = 'array' | 'cache';

export interface ShareInput {
	name: string;
	comment: string;
	access: ShareAccess;
	users: string[];
	readUsers: string[];
	storage?: ShareStorage;
	folder?: string; // "" = the folder named like the share
	recycle?: boolean; // deleted files stay in #recycle
	recycleDays?: number; // 0: 30
	nfsMode?: NFSMode;
	nfsHosts?: string[];
	disks?: string[];
	timeMachine?: boolean; // Macs back up here
	timeMachineGB?: number; // 0: no limit
}

export interface ShareUser {
	name: string;
	hasPassword: boolean;
	shares: string[];
}

export interface App {
	name: string;
	image: string;
	webUrl: string;
	state: 'running' | 'paused' | 'stopped' | 'partial' | 'starting' | 'error';
	health?: 'healthy' | 'unhealthy' | 'starting'; // containers with a health check
	autoUpdate?: boolean; // updates by itself when a new version is found
	webPath?: string; // follows the port in the web page's address
	cpuPercent: number;
	memBytes: number;
	updateAvailable: boolean;
	updateChecked?: boolean; // compared with the registry since the service started
	// Real apps (Docker); absent in the mock inventory.
	webPort?: number; // first published port: http://<this host>:<port>
	ports?: number[];
	services?: number;
	running?: number;
	op?: 'install' | 'update' | 'start' | 'stop' | 'restart' | 'remove' | 'backup';
	// Its part in the current or last run of updates.
	update?: { state: 'running' | 'done' | 'failed'; stage?: 'pull' | 'wait' | 'start' | 'check' | 'undo'; percent: number; bytes?: number };
	error?: string;
	trouble?: string; // it fails by itself (crashes, unhealthy)
	lastBackup?: string; // RFC 3339
	autostart?: boolean;
	host?: boolean; // uses the NAS's own network
	webTls?: boolean; // the web page speaks HTTPS
	startedAt?: string; // RFC 3339
	links?: { host: number; app: number; type: string }[];
	folders?: { app: string; nas: string }[]; // nas "": the app's own folder
	containers?: string[]; // its containers' names
	via?: string[]; // apps whose container's network it uses (a VPN)
	address?: string; // its own address on the home network: the web page is there
}

// Network addressing (docs/ko/design-settings.md §5).
export interface InterfaceConfig {
	mac: string;
	mode: 'dhcp' | 'static';
	address: string; // 192.168.0.50/24
	gateway: string;
	dns: string[] | null;
	mtu: number;
	bridge: boolean; // VMs may use this port
	bond?: string; // MAC of the port this one backs up
}

export interface NetLink {
	name: string;
	mac: string;
	up: boolean;
	speedMbps: number;
	addrs: string[];
	gateway: string;
	bridge?: string; // the bridge VMs attach to
	config: InterfaceConfig;
}

export interface NetworkStatus {
	links: NetLink[];
	dns: string[];
	pending?: string; // RFC 3339: a change waits for its confirmation until then
	change?: NetworkPending; // that change, so a reloaded page can still confirm it
	warnings?: string[]; // e.g. two ports in one subnet
}

export interface NetworkPending {
	token: string;
	deadline: string;
	urls: string[];
	mac?: string; // the port that changes
}

// What GET /system/network/pending says: still waiting, or how it ended.
export type NetworkPendingState =
	| { state: 'waiting'; deadline: string; secondsLeft: number }
	| { state: 'confirmed' | 'cancelled' | 'reverted'; why?: string };

// Firewall and web UI ports (docs/ko/design-settings.md §6).
export interface SecuritySettings {
	firewall: boolean;
	allow: string[]; // empty: the private ranges
	httpPort: number;
	httpsPort: number; // 0: no HTTPS
}

export interface SecurityStatus extends SecuritySettings {
	defaultAllow: string[];
	client: string; // this browser's address
	services: { name: string; reason: string; tcp: number[] | null; udp: number[] | null; open: boolean; forwarded: boolean }[];
	pending?: string;
}

export interface SecurityPending {
	token: string;
	deadline: string;
	port: number;
}

export interface RestorePreview {
	created: string;
	hostname: string;
	version: string;
	restores: string[];
	keeps: string[];
	warnings: string[];
}

export interface AppSettings {
	backup: string; // cron or "off"
	keep: number;
	enabled: boolean; // false: every app stays off
	updateCheck: string; // cron or "off"
	autoUpdate: boolean;
	// Apps may take their own address on the home network (Unraid's br0).
	lan: AppsLAN | null;
	lanTaken?: string[]; // addresses apps use there (read only)
	// App folders left on the data disk after an SSD pool was added (read only).
	leftover?: string[];
	leftoverBytes?: number;
}

export interface AppsLAN {
	parent: string; // the NAS port, eno1
	subnet: string; // 192.168.0.0/24
	gateway: string; // the router
	range: string; // the addresses apps take, 192.168.0.240/28
}

// Docker's disk space in bytes.
export interface DockerSpace {
	images: number;
	unused: number; // part of images no app needs
	appData: number;
	logs: number;
	where: string;
}

// An app of LinuxServer's public list, with the list's own field names.
export interface StoreApp {
	name: string;
	description: string;
	category: string;
	project_url: string;
	project_logo: string;
	monthly_pulls: number;
	tags: { tag: string; desc: string }[] | null;
	config: {
		networking?: string;
		privileged?: boolean;
		hostname?: { hostname: string; optional: boolean };
		env_vars?: { name: string; value: string; desc: string; optional: boolean }[];
		volumes?: { path: string; host_path: string; desc: string; optional: boolean }[];
		ports?: { external: string; internal: string; desc: string; optional: boolean }[];
		devices?: { path: string; host_path: string; desc: string; optional: boolean }[];
		caps?: { cap_add: string; optional: boolean }[];
		security_opt?: { compose_var: string; optional: boolean }[];
		custom?: { name_compose: string; value: string; optional: boolean }[];
	} | null;
}

// A Docker Hub search result.
export interface FoundImage {
	image: string;
	description: string;
	stars: number;
	pulls: number;
	official: boolean;
}

// A compose file the app form can show (compose.ts).
export interface AppForm {
	name: string;
	dependsOn: string[] | null;
	image: string;
	env: string[] | null;
	ports: string[] | null;
	volumes: string[] | null;
	devices: string[] | null;
	capAdd: string[] | null;
	security: string[] | null;
	network: string;
	shmSize: string;
	hostname: string;
	privileged: boolean;
	hostPorts: string[] | null;
	https: boolean;
	lan?: boolean; // an address of its own on the home network
	lanIp?: string;
	cpuset?: string; // the CPUs it may use, "0-3"
	memLimit?: string; // "2g"
	webui?: string; // http://[IP]:[PORT:8080]/admin
	after?: string[] | null; // apps to start first
	delay?: number; // seconds to wait after starting it
	shared?: boolean; // apps find it by name (the openraid network)
	sharedAccount?: boolean; // runs as nobody:users, like SMB
}

// Array behaviour (docs/ko/design-settings.md §7); effective values.
export interface StorageSettings {
	sync: string;
	scrub: string;
	scrubPercent: number;
	scrubOlderThanDays: number;
	maxDeleted: number;
	autostart: boolean;
	createPolicy: string;
	minFree: string;
	filesystem: string;
	spindownMinutes: number;
}

export interface AppInput {
	name: string;
	compose: string;
	env: string;
	forms?: AppForm[]; // only when read, and only when the form can show the app
}

export interface AppReport {
	errors: string[];
	warnings: string[];
	services: string[];
	ports: number[];
}

// An installation image in the isos folder; link: a file elsewhere on the NAS
// (removing it from the list leaves that file).
export type ISO = { name: string; size: number; link?: string; missing?: boolean };
// Where an image already on the NAS can be picked from: shares (HDD) or SSD pool.
export type ISORoot = 'user' | 'cache';
export type ISOFolder = { folders: string[]; files: { name: string; size: number }[] };

export interface VMInput {
	name: string;
	os: 'linux' | 'windows';
	cpus: number;
	memoryMB: number;
	diskGB: number;
	iso: string;
	autostart: boolean;
	performance: boolean;
	network: string; // a port's bridge, or "" for the VMs' own network
	pci: string[];
	usb: string[];
	// Details: empty / absent = the default for the OS.
	description?: string;
	template?: string;
	cpuMode?: '' | 'host' | 'emulated';
	pin?: number[]; // host threads chosen by hand, one per vCPU
	machine?: '' | 'q35' | 'i440fx';
	firmware?: '' | 'uefi' | 'bios';
	secureBoot?: boolean | null;
	tpm?: boolean | null;
	hyperv?: boolean | null;
	usbController?: '' | 'xhci' | 'ehci' | 'nec';
	video?: '' | 'virtio' | 'vga' | 'vmware' | 'cirrus' | 'none';
	sound?: '' | 'ich9' | 'ac97' | 'none';
	diskBus?: '' | VMBus;
	diskFormat?: '' | 'raw' | 'qcow2';
	disks?: VMDisk[];
	isoBus?: '' | 'sata' | 'usb';
	driverISO?: string; // '' newest virtio-win (Windows), 'none', or a file
	injectDrivers?: boolean | null; // Windows Setup finds the VirtIO drivers by itself; null: on for a new Windows VM
	bootFrom?: '' | 'disk' | 'cd';
	netModel?: '' | VMNetModel;
	mac?: string;
	nics?: VMNic[];
	shares?: string[];
}
export type VMBus = 'virtio' | 'scsi' | 'sata' | 'usb';
export type VMNetModel = 'virtio' | 'virtio-net' | 'e1000e' | 'e1000' | 'rtl8139' | 'vmxnet3';
// A disk beyond the first: an image (file set by the server) or a whole disk.
export interface VMDisk {
	file?: string;
	sizeGB?: number;
	bus?: VMBus;
	format?: 'raw' | 'qcow2';
	device?: string; // /dev/disk/by-id name
}
export interface VMNic {
	network: string;
	model: VMNetModel;
	mac: string; // '' = new
}
// What the VM form can offer on this PC.
export interface VMOptions {
	cores: number[][];
	pinned: number[];
	shares: string[];
	disks: { id: string; dev: string; sizeGB: number; blocked?: string; usedBy?: string }[];
	virtiofs: boolean;
}

// Something real that can be given to a VM.
export interface VMDevice {
	id: string;
	kind: 'gpu' | 'audio' | 'usb' | 'network' | 'storage' | 'other';
	name: string;
	group?: string[]; // cannot be separated from these
	blocked?: string;
	usedBy?: string;
}

// The mock inventory has only the first five fields.
export interface VM extends Partial<Omit<VMInput, 'name' | 'os'>> {
	name: string;
	os: string;
	state: 'running' | 'paused' | 'stopped' | 'stopping';
	vcpus: number;
	memBytes: number;
	error?: string; // why it did not start
}

// A 401 means the session ended (or never existed): go to the login page,
// then come back here.
function toLogin(res: Response) {
	if (res.status === 401 && typeof location !== 'undefined' && !location.pathname.startsWith('/login')) {
		location.assign(`/login?next=${encodeURIComponent(location.pathname + location.search)}`);
	}
}

async function get<T>(path: string): Promise<T> {
	const res = await fetch(`/api/v1${path}`);
	toLogin(res);
	if (!res.ok) throw new Error(`${path}: ${res.status} ${res.statusText}`);
	return res.json() as Promise<T>;
}

async function post<T = void>(path: string, body?: unknown, method = 'POST'): Promise<T> {
	const res = await fetch(`/api/v1${path}`, {
		method,
		headers: body === undefined ? undefined : { 'Content-Type': 'application/json' },
		body: body === undefined ? undefined : JSON.stringify(body)
	});
	if (!path.startsWith('/auth/')) toLogin(res);
	if (!res.ok) {
		// The API answers errors as {"error": "..."}; show that rather than the status.
		const msg = await res.json().then((j) => j?.error, () => null);
		throw new Error(msg ?? `${path}: ${res.status} ${res.statusText}`);
	}
	const text = await res.text();
	return (text ? JSON.parse(text) : undefined) as T;
}

export interface Progress {
	percent: number;
	bytesPerSec: number;
	etaNs: number;
	bytesDone: number;
	message: string;
	indefinite: boolean;
}

export interface PlanStep {
	title: string;
	destructive: boolean;
}

export interface DiskRef {
	slot: string;
	id: string;
	device: string;
	model: string;
	serial: string;
	sizeBytes: number;
	contents?: string; // what would be lost
}

// A previewed operation (design §6.1): nothing changes until applied.
export interface Plan {
	id: string;
	op: string;
	title: string;
	steps: PlanStep[] | null;
	warnings: string[] | null;
	destroys: DiskRef[] | null;
	confirm?: string; // to tick although nothing is erased
	fingerprint: string;
	createdAt: string;
	expiresAt: string;
}

/** A sign-in, or wrong passwords in a row from one address. */
export interface Login {
	time: string;
	address: string;
	via: 'web' | 'recovery' | 'ssh';
	ok: boolean;
	count: number;
}

export type JobState = 'running' | 'succeeded' | 'failed' | 'cancelled' | 'refused';

export interface Job {
	id: string;
	kind: 'sync' | 'scrub' | string;
	trigger: 'manual' | 'schedule';
	state: JobState;
	progress: Progress;
	log: string[] | null;
	startedAt: string;
	endedAt: string | null;
	error?: string;
	reasons?: string[];
}

export interface RAIDArray {
	uuid: string;
	name: string;
	level: string;
	devices: number;
	present: number;
	members: string[];
}

// A Synology/mdadm disk set the migration assistant can copy from.
export interface RAIDSource {
	host: string;
	disks: string[];
	arrays: RAIDArray[];
	problem: string;
}

export interface AuthStatus {
	enabled: boolean; // login exists (false in development)
	setupRequired: boolean; // no admin password yet
	loggedIn: boolean;
	trusted: boolean; // this machine itself: no login needed
	username: string; // the admin's name, once logged in
	defaultUser: string; // suggested on the setup page
	hasRecovery: boolean; // a recovery key exists
}

export interface SSHKey {
	type: string;
	comment: string;
	fingerprint: string;
}

export interface SSHStatus {
	enabled: boolean;
	active: boolean;
	passwordLogin: boolean;
	adminUser: string;
	keys: SSHKey[];
	authorizedKeys: string;
}

export interface SystemSettings {
	hostname: string;
	timezone: string;
	ntpServers: string[];
}

export interface SystemSettingsStatus extends SystemSettings {
	ntpSynced: boolean;
	now: string;
}

export interface TLSInfo {
	enabled: boolean;
	certificate?: { fingerprint: string; names: string[]; ips: string[]; notAfter: string; custom?: boolean; managed?: boolean; issuer?: string; warnings?: string[] };
}

export interface UPSStatus {
	present: boolean;
	name?: string;
	onBattery: boolean;
	charge: number; // -1: unknown
	runtimeSec: number;
	load: number;
	minutes: number; // -1: only when the battery is low
	problem?: string;
}

export interface PowerSchedule {
	supported: boolean; // can switch itself on
	now: string; // the NAS's own time, without a zone
	missed?: string[];
	waiting?: boolean; // the time has come, but a recording still runs
	off: string; // 00:30, '' when never set
	offDays: string; // '12345': 0 is Sunday, '' is every day
	offPaused: boolean; // keeps its time, does nothing
	on: string;
	onDays: string;
	onPaused: boolean;
}

export interface DomainStatus {
	provider: '' | 'duckdns' | 'cloudflare';
	domain: string;
	busy: boolean;
	step?: string;
	error?: string;
	notAfter?: string;
}

export type NotifyType = 'email' | 'telegram' | 'discord' | 'webhook' | 'gotify' | 'pushover';
export interface NotifyChannel {
	name: string;
	type: NotifyType;
	enabled: boolean;
	email?: { host: string; port: number; security: 'starttls' | 'tls' | 'none'; username?: string; password?: string; from: string; to: string[] };
	telegram?: { token: string; chatId: string };
	discord?: { webhook: string };
	webhook?: { url: string }; // JSON POST of the event
	gotify?: { server: string; token: string };
	pushover?: { user: string; token: string };
}
export interface NotifySettings {
	minLevel: 'info' | 'warning' | 'error';
	channels: NotifyChannel[];
}
export interface NotifyDelivery {
	channel: string;
	time: string;
	error: string;
}

export interface SlotInfo {
	slot: 'a' | 'b';
	version: string;
	serial: number;
	state: 'good' | 'trying' | 'bad' | 'rolledback' | 'none';
	triesLeft: number;
}
export interface UpdateRelease {
	version: string;
	serial: number;
	date: string;
	notes: string;
	security: boolean;
}
export interface UpdateStatus {
	running: SlotInfo;
	other: SlotInfo | null;
	source: string;
	disabled: string;
	checkedAt: string | null;
	checkError: string;
	available: UpdateRelease | null;
	staged: boolean;
	bootFree?: number; // bytes free on the boot USB
	bootTotal?: number;
	spaceWarning?: string; // the next update may not fit
}

// The user's scripts (Unraid's User Scripts).
export interface UserScript {
	name: string;
	description: string;
	schedule: string; // cron, "off", "array-start", "array-stop"
	script?: string; // the text (one script only)
	running: boolean;
	lastStart?: string;
	lastEnd?: string;
	lastExit?: number; // -1: stopped or failed to start
	lastBy?: string;
}

// A backup job: a pool folder copied to another NAS's shared folder.
export interface BackupJob {
	name: string;
	description: string;
	direction: 'push' | 'pull'; // push: this NAS → the other; pull: the other → this one
	source: string; // folder in the pool, e.g. data/사진: what a push sends, where a pull puts the copy
	host: string;
	share: string;
	path: string; // folder inside the share ('' = the share itself)
	user: string;
	password?: string; // sent on save only; '' keeps the saved one
	mode: 'mirror' | 'versions';
	keepDays: number;
	schedule: string; // cron or "off"
	paused?: boolean; // came back from a settings backup: waits for a save
	hasPassword: boolean;
	running: boolean;
	progress?: string;
	last?: { start: string; end: string; ok: boolean; error?: string; partial?: boolean; by: string; files: number; bytes: number; pruned?: number };
}

// A cloud drive (WebDAV), attached read-only under /mnt/drives.
export interface CloudDrive {
	name: string;
	url: string;
	path: string; // only this folder of it ('' all)
	user: string;
	password?: string; // sent on save only; '' keeps the saved one
	access: 'private' | 'public-read';
	users: string[];
	off: boolean;
	hasPassword: boolean;
	folder: string;
	state: 'off' | 'waiting' | 'connected' | 'down';
	error?: string;
}

// A saved state of a stopped VM (disk, UEFI variables, TPM).
export interface VMSnapshot {
	id: string;
	time: string;
	label: string;
	diskGB: number;
}

export const api = {
	updateStatus: () => get<UpdateStatus>('/system/update'),
	scripts: () => get<UserScript[]>('/scripts'),
	script: (name: string) => get<UserScript>(`/scripts/${encodeURIComponent(name)}`),
	saveScript: (old: string, s: { name: string; description: string; schedule: string; script: string }) =>
		old ? post(`/scripts/${encodeURIComponent(old)}`, s, 'PUT') : post('/scripts', s),
	deleteScript: (name: string) => post(`/scripts/${encodeURIComponent(name)}`, undefined, 'DELETE'),
	runScript: (name: string) => post(`/scripts/${encodeURIComponent(name)}/run`),
	stopScript: (name: string) => post(`/scripts/${encodeURIComponent(name)}/stop`),
	scriptLog: (name: string) => get<{ log: string }>(`/scripts/${encodeURIComponent(name)}/log`),
	drives: () => get<CloudDrive[]>('/drives'),
	saveDrive: (old: string, d: Partial<CloudDrive>) => (old ? post(`/drives/${encodeURIComponent(old)}`, d, 'PUT') : post('/drives', d)),
	deleteDrive: (name: string) => post(`/drives/${encodeURIComponent(name)}`, undefined, 'DELETE'),
	switchDrive: (name: string, on: boolean) => post(`/drives/${encodeURIComponent(name)}/${on ? 'on' : 'off'}`),
	testDrive: (old: string, d: Partial<CloudDrive>) => post<{ names: string[]; count: number }>(`/drives-test${old ? `?drive=${encodeURIComponent(old)}` : ''}`, d),
	backupJobs: () => get<BackupJob[]>('/backup-jobs'),
	saveBackupJob: (old: string, j: Partial<BackupJob>) =>
		old ? post(`/backup-jobs/${encodeURIComponent(old)}`, j, 'PUT') : post('/backup-jobs', j),
	deleteBackupJob: (name: string) => post(`/backup-jobs/${encodeURIComponent(name)}`, undefined, 'DELETE'),
	testBackupJob: (old: string, j: Partial<BackupJob>) => post<{ ok: boolean }>(`/backup-jobs-test${old ? `?job=${encodeURIComponent(old)}` : ''}`, j),
	runBackupJob: (name: string) => post(`/backup-jobs/${encodeURIComponent(name)}/run`),
	stopBackupJob: (name: string) => post(`/backup-jobs/${encodeURIComponent(name)}/stop`),
	backupJobLog: (name: string) => get<{ log: string }>(`/backup-jobs/${encodeURIComponent(name)}/log`),
	checkUpdate: () => post<UpdateStatus>('/system/update/check'),
	stageUpdate: () => post('/system/update/stage'),
	unstageUpdate: () => post<UpdateStatus>('/system/update/unstage'),
	rollbackUpdate: () => post<UpdateStatus>('/system/update/rollback'),
	reboot: () => post('/system/reboot'),
	notifySettings: () => get<{ settings: NotifySettings; deliveries: NotifyDelivery[] }>('/notifications/settings'),
	setNotifySettings: (s: NotifySettings) => post('/notifications/settings', s, 'PUT'),
	testNotify: (c: NotifyChannel) => post('/notifications/test', c),
	systemSettings: () => get<SystemSettingsStatus>('/system/settings'),
	setSystemSettings: (s: SystemSettings) => post<SystemSettingsStatus>('/system/settings', s, 'PUT'),
	tls: () => get<TLSInfo>('/system/tls'),
	installTLS: (cert: string, key: string) => post<TLSInfo>('/system/tls', { cert, key }, 'PUT'),
	removeCustomTLS: () => post<TLSInfo>('/system/tls', undefined, 'DELETE'),
	githubLogin: () => get<{ user: string }>('/system/github-login'),
	setGithubLogin: (token: string) => post('/system/github-login', { token }, 'PUT'),
	removeGithubLogin: () => post('/system/github-login', undefined, 'DELETE'),
	powerSchedule: () => get<PowerSchedule>('/system/power-schedule'),
	setPowerSchedule: (s: Omit<PowerSchedule, 'supported' | 'now' | 'missed' | 'waiting'>) => post<PowerSchedule>('/system/power-schedule', s, 'PUT'),
	ups: () => get<UPSStatus>('/system/ups'),
	setUPS: (minutes: number) => post<UPSStatus>('/system/ups', { minutes }, 'PUT'),
	domain: () => get<DomainStatus>('/system/domain'),
	setDomain: (provider: string, domain: string, token: string) =>
		post<DomainStatus>('/system/domain', { provider, domain, token, acceptTerms: true }, 'PUT'),
	removeDomain: () => post<DomainStatus>('/system/domain', undefined, 'DELETE'),
	regenerateTLS: () => post<TLSInfo>('/system/tls/regenerate'),
	ssh: () => get<SSHStatus>('/system/ssh'),
	setSSH: (enabled: boolean, passwordLogin: boolean, authorizedKeys: string) =>
		post<SSHStatus>('/system/ssh', { enabled, passwordLogin, authorizedKeys }, 'PUT'),
	authStatus: () => get<AuthStatus>('/auth/status'),
	setupAdmin: (username: string, password: string) => post<{ recoveryKey: string }>('/auth/setup', { username, password }),
	login: (username: string, password: string) => post('/auth/login', { username, password }),
	recover: (username: string, recoveryKey: string, newPassword: string) =>
		post<{ recoveryKey: string }>('/auth/recover', { username, recoveryKey, newPassword }),
	newRecoveryKey: (password: string) => post<{ recoveryKey: string }>('/auth/recovery-key', { password }),
	logout: () => post('/auth/logout'),
	changePassword: (current: string, next: string) => post('/auth/password', { current, new: next }),
	shareUsers: () => get<ShareUser[]>('/share-users'),
	createShare: (s: ShareInput) => post('/shares', s),
	updateShare: (name: string, s: ShareInput) => post(`/shares/${encodeURIComponent(name)}`, s, 'PUT'),
	emptyRecycle: (name: string) => post<{ freed: number }>(`/shares/${encodeURIComponent(name)}/empty-recycle`),
	fixOwners: (name: string) => post<{ fixed: number }>(`/shares/${encodeURIComponent(name)}/fix-owners`),
	shareFolder: (folder: string, storage: ShareStorage) =>
		get<ShareFolderInfo>(`/share-folder?folder=${encodeURIComponent(folder)}&storage=${storage}`),
	deleteShare: (name: string) => post(`/shares/${encodeURIComponent(name)}`, undefined, 'DELETE'),
	createShareUser: (name: string, password: string) => post('/share-users', { name, password }),
	setSharePassword: (name: string, password: string) =>
		post(`/share-users/${encodeURIComponent(name)}/password`, { password }, 'PUT'),
	deleteShareUser: (name: string) => post(`/share-users/${encodeURIComponent(name)}`, undefined, 'DELETE'),
	importSources: () => get<{ raid: RAIDSource[] }>('/storage/import-sources'),
	system: () => get<SystemInfo>('/system'),
	array: () => get<ArrayStatus>('/array'),
	disks: () => get<Disk[]>('/disks'),
	shares: () => get<Share[]>('/shares'),
	apps: () => get<App[]>('/apps'),
	vms: () => get<VM[]>('/vms'),
	createVM: (v: VMInput) => post('/vms', v),
	updateVM: (v: VMInput) => post(`/vms/${encodeURIComponent(v.name)}`, v, 'PUT'),
	deleteVM: (name: string, disk: boolean) => post(`/vms/${encodeURIComponent(name)}${disk ? '?disk=1' : ''}`, undefined, 'DELETE'),
	startVM: (name: string) => post(`/vms/${encodeURIComponent(name)}/start`),
	vmSnapshots: (name: string) => get<VMSnapshot[]>(`/vms/${encodeURIComponent(name)}/snapshots`),
	takeVMSnapshot: (name: string, label: string) => post<VMSnapshot>(`/vms/${encodeURIComponent(name)}/snapshots`, { label }),
	restoreVMSnapshot: (name: string, id: string) => post(`/vms/${encodeURIComponent(name)}/snapshots/${id}/restore`),
	deleteVMSnapshot: (name: string, id: string) => post(`/vms/${encodeURIComponent(name)}/snapshots/${id}`, undefined, 'DELETE'),
	netShares: (host: string, user: string, password: string) => post<{ shares: string[]; login: string }>('/net-import/shares', { host, user, password }),
	cloneVM: (name: string, to: string) => post(`/vms/${encodeURIComponent(name)}/clone`, { name: to }),
	stopVM: (name: string, force: boolean) => post(`/vms/${encodeURIComponent(name)}/stop${force ? '?force=1' : ''}`),
	vmOptions: () => get<VMOptions>('/vm-options'),
	vmScreenURL: (name: string) => `/api/v1/vms/${encodeURIComponent(name)}/screen`, // a PNG of what it shows now
	vmCommand: (name: string) => get<{ args: string[] }>(`/vms/${encodeURIComponent(name)}/command`),
	vmDevices: () => get<{ pci: VMDevice[]; usb: VMDevice[]; iommu: boolean }>('/vm-devices'),
	openAppPorts: (container: string, ports: string[]) => post('/app-ports', { container, ports }),
	isos: () => get<ISO[]>('/isos'),
	isoFiles: (root: ISORoot, path: string) => get<ISOFolder>(`/iso-files?root=${root}&path=${encodeURIComponent(path)}`),
	linkISO: (root: ISORoot, path: string) => post<{ name: string }>('/iso-links', { root, path }),
	deleteISO: (name: string) => post(`/isos/${encodeURIComponent(name)}`, undefined, 'DELETE'),
	network: () => get<NetInterface[]>('/network'),
	notifications: () => get<Notification[]>('/notifications'),
	jobs: () => get<Job[]>('/jobs'),
	tryShr: (id: string) => post<Job>('/storage/shr-try', { id }),
	createPlan: (op: string, params?: unknown) => post<Plan>('/storage/plans', { op, params }),
	applyPlan: (id: string, acknowledged: boolean) =>
		post<Job>(`/storage/plans/${encodeURIComponent(id)}/apply`, { acknowledged }),
	startSync: () => post<Job>('/storage/sync', {}),
	startScrub: () => post<Job>('/storage/scrub', {}),
	cancelJob: (id: string) => post(`/jobs/${encodeURIComponent(id)}/cancel`),
	app: (name: string) => get<AppInput>(`/apps/${encodeURIComponent(name)}`),
	checkApp: (a: AppInput, update: boolean) => post<AppReport>('/apps/check', { ...a, update }),
	// name: the installed app it belongs to, "" for a new one.
	readAppForm: (name: string, compose: string) => post<AppForm[]>('/apps/form', { name, compose }),
	createApp: (a: AppInput, acknowledged: boolean) => post('/apps', { ...a, acknowledged }),
	updateApp: (a: AppInput, acknowledged: boolean) => post(`/apps/${encodeURIComponent(a.name)}`, { ...a, acknowledged }, 'PUT'),
	deleteApp: (name: string, removeData: boolean) =>
		post(`/apps/${encodeURIComponent(name)}${removeData ? '?data=1' : ''}`, undefined, 'DELETE'),
	appLogs: (name: string, tail = 200) => get<{ log: string }>(`/apps/${encodeURIComponent(name)}/logs?tail=${tail}`),
	checkAppUpdates: () => post<{ checkedAt: string; error?: string }>('/apps/check-updates'),
	updateAppImages: (name: string) => post(`/apps/${encodeURIComponent(name)}/update`),
	backupApps: () => post<Job>('/apps/backup'),
	restartApp: (name: string) => post(`/apps/${encodeURIComponent(name)}/restart`),
	setAppAutostart: (name: string, on: boolean) => post(`/apps/${encodeURIComponent(name)}/autostart`, { on }, 'PUT'),
	setAppAutoUpdate: (name: string, on: boolean) => post(`/apps/${encodeURIComponent(name)}/autoupdate`, { on }, 'PUT'),
	appBackups: (name: string) => get<string[]>(`/apps/${encodeURIComponent(name)}/backups`),
	restoreApp: (name: string, at: string) => post(`/apps/${encodeURIComponent(name)}/restore`, { at }),
	appStore: () => get<StoreApp[]>('/app-store'),
	searchImages: (q: string) => get<FoundImage[]>(`/app-store/search?q=${encodeURIComponent(q)}`),
	imageNeeds: (ref: string) => get<{ ports: string[]; folders: string[] }>(`/app-store/image?ref=${encodeURIComponent(ref)}`),
	folders: (path: string, root: 'user' | 'cache' = 'user') =>
		get<string[]>(`/system/folders?path=${encodeURIComponent(path)}${root === 'cache' ? '&root=cache' : ''}`),
	dockerSpace: () => get<DockerSpace>('/system/docker-space'),
	pruneImages: () => post('/system/docker-prune'),
	appSettings: () => get<AppSettings>('/apps/settings'),
	setAppSettings: (v: AppSettings) => post('/apps/settings', v, 'PUT'),
	moveAppData: () => post('/apps/move-appdata'),
	storageSettings: () => get<StorageSettings>('/storage/settings'),
	setStorageSettings: (v: StorageSettings) => post<StorageSettings>('/storage/settings', v, 'PUT'),
	shutdown: () => post('/system/shutdown'),
	// The file itself is the body (post() sends JSON).
	restoreConfig: async (file: File, apply: boolean): Promise<RestorePreview> => {
		const res = await fetch(`/api/v1/system/config-restore${apply ? '?apply=1' : ''}`, { method: 'POST', body: file, headers: { 'Content-Type': 'application/gzip' } });
		toLogin(res);
		const j = await res.json().catch(() => null);
		if (!res.ok) throw new Error(j?.error ?? `${res.status} ${res.statusText}`);
		return j;
	},
	logins: () => get<Login[]>('/auth/logins'),
	logs: (source: string) => get<{ log: string }>(`/system/logs?source=${source}`),
	wake: () => get<{ enabled: boolean; macs: string[] }>('/system/wake'),
	setWake: (enabled: boolean) => post<{ enabled: boolean; macs: string[] }>('/system/wake', { enabled }, 'PUT'),
	security: () => get<SecurityStatus>('/system/security'),
	setSecurity: (s: SecuritySettings) => post<{ pending: SecurityPending | null }>('/system/security', s, 'PUT'),
	securityPending: (token: string) => get<{ deadline: string; secondsLeft: number }>(`/system/security/pending?token=${encodeURIComponent(token)}`),
	confirmSecurity: (token: string) => post('/system/security/confirm', { token }),
	cancelSecurity: (token: string) => post('/system/security/cancel', { token }),
	networkStatus: () => get<NetworkStatus>('/system/network'),
	setNetwork: (c: InterfaceConfig) => post<NetworkPending>('/system/network', c, 'PUT'),
	networkPending: (token: string) => get<NetworkPendingState>(`/system/network/pending?token=${encodeURIComponent(token)}`),
	confirmNetwork: (token: string) => post('/system/network/confirm', { token }),
	cancelNetwork: (token: string) => post('/system/network/cancel', { token }),
	startApp: (name: string) => post(`/apps/${encodeURIComponent(name)}/start`),
	pauseApp: (name: string) => post(`/apps/${encodeURIComponent(name)}/pause`),
	resumeApp: (name: string) => post(`/apps/${encodeURIComponent(name)}/resume`),
	stopApp: (name: string) => post(`/apps/${encodeURIComponent(name)}/stop`)
};
