// App form ↔ compose.yaml (docs/ko/design-docker.md §4: every app is a Compose
// project; the form writes a one-service file and can read it back).
import type { AppForm } from './api.ts';

export interface PortRow {
	host: string;
	container: string;
	proto: 'tcp' | 'udp';
}

export interface FolderRow {
	host: string; // "./config" (the app's own folder) or /mnt/user/<share>/...
	container: string;
	readOnly: boolean;
}

export interface EnvRow {
	name: string;
	value: string;
}

export interface SimpleApp {
	name: string;
	image: string;
	network: string; // '' (its own), 'host', 'lan' (an address of its own on the home network), 'service:<other>' (all traffic through that one) or 'container:<name>' (another app's container)
	ip: string; // its address with network 'lan'
	shared: boolean; // also in the openraid network, where apps find each other by name
	dependsOn: string[];
	ports: PortRow[];
	folders: FolderRow[];
	env: EnvRow[];
	devices: string[];
	capAdd: string[];
	security: string[];
	shmSize: string;
	hostname: string;
	privileged: boolean;
	sharedAccount: boolean; // runs as nobody:users, the owner of everything shared
	https: boolean; // the web page speaks HTTPS
	cpuset: string; // the CPUs it may use, "0-3" ('' all)
	memLimit: string; // "2g" ('' no limit)
	// The app's own one only (x-openraid): the web page's address as in
	// Unraid's templates, the apps to start first, seconds to wait after.
	webui: string;
	after: string[];
	delay: number;
}

export const emptyApp = (): SimpleApp => ({
	name: '', image: '', network: '', ip: '', shared: false, dependsOn: [], ports: [], folders: [], env: [], devices: [], capAdd: [], security: [],
	shmSize: '', hostname: '', privileged: false, sharedAccount: false, https: false, cpuset: '', memLimit: '', webui: '', after: [], delay: 0
});

// YAML double-quoted scalar: always safe for ports ("8080:80" would
// otherwise be read as a base-60 number by YAML 1.1 parsers), paths and values.
export function q(s: string): string {
	return '"' + s.replace(/\\/g, '\\\\').replace(/"/g, '\\"').replace(/\n/g, '\\n') + '"';
}

// imageName: the name in what people copy from a project's page, such as
// "docker pull ghcr.io/owner/app:latest" or "https://ghcr.io/owner/app".
export function imageName(text: string): string {
	return text.trim().replace(/^docker\s+pull\s+/, '').replace(/^https?:\/\//, '').replace(/\/+$/, '');
}

// appName: a valid app name made from an image or a title.
export function appName(text: string, taken: string[] = []): string {
	const last = imageName(text).split('@')[0].split('/').at(-1)!.split(':')[0];
	const base = last.toLowerCase().replace(/[^a-z0-9_-]+/g, '-').replace(/^[^a-z0-9]+/, '').slice(0, 50) || 'app';
	let name = base;
	for (let i = 2; taken.includes(name); i++) name = `${base}-${i}`;
	return name;
}

// Compose reads $ in values. Only a value that is one variable, like
// ${PUID}, is meant that way; any other $ (a password) is a plain one.
const variable = /^\$\{\w+\}$/;
const escapeValue = (v: string) => (variable.test(v) ? v : v.replaceAll('$', '$$$$'));
function unescapeValue(v: string): string | null {
	if (variable.test(v)) return v;
	return v.replaceAll('$$', '').includes('$') ? null : v.replaceAll('$$', '$');
}

// Ports a browser cannot open (internal/apps/apps.go has the same list).
export const notWeb = ['21', '22', '25', '53', '1433', '1883', '2222', '3306', '5432', '6379', '27017'];

// Some apps refuse a port they do not listen on themselves: for these the
// number inside the app follows the one on the NAS.
const ownPort = /^(WEBUI_PORT|TORRENTING_PORT|KASM_PORT)$/;
// joined: the container uses another app's container's network (a VPN):
// its ports are published there.
export const joined = (a: { network: string }) => (a.network.startsWith('container:') ? a.network.slice('container:'.length) : '');

function samePorts(a: SimpleApp): SimpleApp {
	if (a.network === 'host' || a.network === 'lan' || joined(a)) return a;
	const moved = new Map<string, string>();
	for (const e of a.env) {
		const p = ownPort.test(e.name) && a.ports.find((x) => x.proto === 'tcp' && x.container === e.value);
		if (p && /^\d+$/.test(p.host.trim())) moved.set(p.container, p.host.trim());
	}
	return {
		...a,
		ports: a.ports.map((p) => ({ ...p, container: moved.get(p.container) ?? p.container })),
		env: a.env.map((e) => (ownPort.test(e.name) ? { ...e, value: moved.get(e.value) ?? e.value } : e))
	};
}

// through: the container whose network this one uses ('' for none).
export const through = (a: SimpleApp) => (a.network.startsWith('service:') ? a.network.slice(8) : '');

// toCompose: the compose service is named after the app.
export const toCompose = (app: SimpleApp) => toComposeAll([app]);

// toComposeAll: the app's own container first, then the ones added to it.
export function toComposeAll(apps: SimpleApp[]): string {
	let list = apps.map((a) => ({ ...a, name: a.name.trim() || 'app' }));
	// A container that goes through another one has its ports there: the
	// numbers the app must know follow them as they would on its own.
	for (const a of list) {
		const via = list.find((x) => x.name === through(a));
		if (!via) continue;
		const moved = samePorts({ ...a, network: '', ports: via.ports });
		via.ports = moved.ports;
		a.env = moved.env;
	}
	list = list.map((a) => (through(a) ? a : samePorts(a)));
	const lines = ['services:'];
	for (const a of list) service(a, lines);
	// The networks made by OpenRAID (Docker settings) that the services use.
	const nets = [...(list.some((a) => a.network === 'lan') ? ['lan'] : []), ...(list.some(sharing) ? ['openraid'] : [])];
	if (nets.length) lines.push('networks:', ...nets.flatMap((n) => [`  ${n}:`, '    external: true']));
	const declared = list.filter((a) => a.network === 'host' || a.network === 'lan' || joined(a)).flatMap((a) => a.ports.filter((p) => p.container.trim()).map((p) => q(p.container.trim() + (p.proto === 'udp' ? '/udp' : ''))));
	const own = list[0];
	const after = own.after.filter((x) => x.trim());
	if (declared.length || own.https || own.webui.trim() || after.length || own.delay > 0) {
		lines.push('x-openraid:');
		if (declared.length) lines.push(`  ports: [${declared.join(', ')}]`);
		if (own.https) lines.push('  https: true');
		if (own.webui.trim()) lines.push(`  webui: ${q(own.webui.trim())}`);
		if (after.length) lines.push(`  after: [${after.map(q).join(', ')}]`);
		if (own.delay > 0) lines.push(`  delay: ${Math.min(600, Math.floor(own.delay))}`);
	}
	return lines.join('\n') + '\n';
}

function service(a: SimpleApp, lines: string[]) {
	lines.push(`  ${a.name}:`, `    image: ${q(imageName(a.image))}`);
	const list = (key: string, items: string[]) => {
		if (items.length) lines.push(`    ${key}:`, ...items.map((i) => `      - ${q(i)}`));
	};
	const ports = a.ports.filter((p) => p.container.trim() && p.host.trim());
	const withProto = (port: string, p: PortRow) => port + (p.proto === 'udp' ? '/udp' : '');
	if (a.hostname.trim()) lines.push(`    hostname: ${q(a.hostname.trim())}`);
	if (a.sharedAccount) {
		lines.push('    user: "${PUID}:${PGID}"');
		// Not root any more: the graphics card needs its group.
		if (a.devices.some((d) => d.trim().startsWith('/dev/dri'))) list('group_add', ['${RENDER_GID}']);
	}
	if (a.privileged) lines.push('    privileged: true');
	if (a.network && a.network !== 'lan') lines.push(`    network_mode: ${a.network === 'host' ? 'host' : q(a.network)}`);
	if (a.network === 'lan') {
		lines.push('    networks:', a.ip.trim() ? `      lan:\n        ipv4_address: ${q(a.ip.trim())}` : '      lan: {}');
		if (a.shared) lines.push('      openraid: {}');
	} else if (sharing(a)) lines.push('    networks:', '      - "default"', '      - "openraid"');
	list('depends_on', a.dependsOn);
	if (a.shmSize.trim()) lines.push(`    shm_size: ${q(a.shmSize.trim())}`);
	if (a.cpuset.trim()) lines.push(`    cpuset: ${q(a.cpuset.trim())}`);
	if (a.memLimit.trim()) lines.push(`    mem_limit: ${q(a.memLimit.trim())}`);
	list('cap_add', a.capAdd);
	list('security_opt', a.security);
	list('environment', a.env.filter((e) => e.name.trim()).map((e) => `${e.name.trim()}=${escapeValue(e.value)}`));
	if (a.network === '') list('ports', ports.map((p) => withProto(`${p.host.trim()}:${p.container.trim()}`, p)));
	list('volumes', a.folders.filter((f) => f.host.trim() && f.container.trim()).map((f) => `${f.host.trim()}:${f.container.trim()}${f.readOnly ? ':ro' : ''}`));
	list('devices', a.devices.filter((d) => d.trim()).map((d) => d.trim()));
	lines.push('    restart: unless-stopped');
}

// sharing: in the openraid network too (only a network of its own can be).
const sharing = (a: SimpleApp) => a.shared && (a.network === '' || a.network === 'lan');

// fromForm: an existing app back in the form; null when the form would
// lose something (then it is edited as a compose file).
export function fromForm(name: string, f: AppForm): SimpleApp | null {
	const a: SimpleApp = {
		...emptyApp(), name, image: f.image, network: f.lan ? 'lan' : (f.network ?? ''), ip: f.lanIp ?? '', shared: !!f.shared, dependsOn: f.dependsOn ?? [], devices: f.devices ?? [], capAdd: f.capAdd ?? [],
		security: f.security ?? [], shmSize: f.shmSize, hostname: f.hostname, privileged: f.privileged, sharedAccount: !!f.sharedAccount, https: f.https,
		cpuset: f.cpuset ?? '', memLimit: f.memLimit ?? '', webui: f.webui ?? '', after: f.after ?? [], delay: f.delay ?? 0
	};
	const port = (text: string, host: string) => {
		const [container, proto = 'tcp'] = text.split('/');
		a.ports.push({ host, container, proto: proto as PortRow['proto'] });
	};
	// The same number, for when the app goes back to its own network.
	for (const p of f.hostPorts ?? []) port(p, p.split('/')[0]);
	for (const p of f.ports ?? []) {
		const i = p.lastIndexOf(':');
		if (i < 1) return null;
		port(p.slice(i + 1), p.slice(0, i));
	}
	for (const v of f.volumes ?? []) {
		const [host, container, mode = 'rw', ...rest] = v.split(':');
		if (!container || rest.length || (mode !== 'rw' && mode !== 'ro')) return null;
		a.folders.push({ host, container, readOnly: mode === 'ro' });
	}
	for (const e of f.env ?? []) {
		const i = e.indexOf('=');
		const value = i < 1 ? null : unescapeValue(e.slice(i + 1));
		if (value === null) return null;
		a.env.push({ name: e.slice(0, i), value });
	}
	return a;
}

// fromForms: all the containers of an app; null as in fromForm.
export function fromForms(forms: AppForm[]): SimpleApp[] | null {
	const out = forms.map((f) => fromForm(f.name, f));
	return out.every((a) => a) ? (out as SimpleApp[]) : null;
}

// writesShares: the container can make files in a shared folder.
export const writesShares = (a: SimpleApp) => a.folders.some((f) => !f.readOnly && f.container.trim() && /^\/mnt\/(user|cache|disk)/.test(f.host.trim()) && !/^\/mnt\/cache\/(appdata|system)(\/|$)/.test(f.host.trim()));
// ownAccount: LinuxServer's images start as root and switch to PUID/PGID
// themselves; they do not start with another user.
export const ownAccount = (a: SimpleApp) => /(^|\/)linuxserver\//.test(imageName(a.image));

// folderLabel: how a folder is called in the form.
export function folderLabel(host: string): string {
	if (!host) return '';
	if (host.startsWith('./')) return `앱 폴더 / ${host.slice(2)}`;
	return host.replace(/^\/mnt\/user\//, '');
}
