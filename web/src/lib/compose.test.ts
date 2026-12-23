import { describe, expect, it } from 'vitest';
import type { AppForm } from './api.ts';
import { appName, emptyApp, fromForm, fromForms, imageName, joined, q, ownAccount, through, toCompose, toComposeAll, writesShares } from './compose.ts';

const form = (f: Partial<AppForm>): AppForm => ({
	name: 'web', dependsOn: null, image: 'nginx', env: null, ports: null, volumes: null, devices: null, capAdd: null, security: null,
	network: '', shmSize: '', hostname: '', privileged: false, hostPorts: null, https: false, ...f
});

describe('app form', () => {
	it('takes image names from any registry, as copied', () => {
		for (const s of ['ghcr.io/owner/app:1', ' docker pull ghcr.io/owner/app:1\n', 'https://ghcr.io/owner/app:1']) {
			expect(imageName(s)).toBe('ghcr.io/owner/app:1');
		}
		expect(imageName('nginx')).toBe('nginx');
	});

	it('makes app names', () => {
		expect(appName('ghcr.io/Owner/My.App:1')).toBe('my-app');
		expect(appName('nginx@sha256:abc', ['nginx', 'nginx-2'])).toBe('nginx-3');
	});

	it('writes a one-service compose file', () => {
		const y = toCompose({
			...emptyApp(),
			name: 'web',
			image: 'nginx:1.27',
			ports: [
				{ host: '8081', container: '80', proto: 'tcp' },
				{ host: '', container: '443', proto: 'tcp' },
				{ host: '5353', container: '53', proto: 'udp' }
			],
			folders: [
				{ host: './html', container: '/usr/share/nginx/html', readOnly: true },
				{ host: '/mnt/user/media', container: '/media', readOnly: false }
			],
			env: [
				{ name: 'PUID', value: '${PUID}' },
				{ name: 'PASS', value: 'a$b"c' }
			]
		});
		expect(y).toBe(
			[
				'services:',
				'  web:',
				'    image: "nginx:1.27"',
				'    environment:',
				'      - "PUID=${PUID}"',
				'      - "PASS=a$$b\\"c"',
				'    ports:',
				'      - "8081:80"',
				'      - "5353:53/udp"',
				'    volumes:',
				'      - "./html:/usr/share/nginx/html:ro"',
				'      - "/mnt/user/media:/media"',
				'    restart: unless-stopped',
				''
			].join('\n')
		);
		expect(q('a"b\\c')).toBe('"a\\"b\\\\c"');
	});

	it('declares the ports of an app in the NAS network', () => {
		const y = toCompose({ ...emptyApp(), name: 'ha', image: 'ha', network: 'host', https: true, ports: [{ host: '', container: '8123', proto: 'tcp' }] });
		expect(y).toContain('    network_mode: host\n');
		expect(y).not.toContain('    ports:');
		expect(y).toContain('x-openraid:\n  ports: ["8123"]\n  https: true\n');
	});

	it("goes through another app's container (an installed VPN)", () => {
		const qbit = { ...emptyApp(), name: 'qbittorrent', image: 'lscr.io/linuxserver/qbittorrent', network: 'container:gluetun', env: [{ name: 'WEBUI_PORT', value: '8080' }],
			ports: [{ host: '8081', container: '8080', proto: 'tcp' as const }, { host: '', container: '6881', proto: 'udp' as const }] };
		const text = toComposeAll([qbit]);
		expect(text).toContain('network_mode: "container:gluetun"');
		expect(text).not.toContain('    ports:');
		// Its ports are published by the VPN: OpenRAID is told which they are.
		expect(text).toContain('x-openraid:\n  ports: ["8080", "6881/udp"]');
		expect(text).toContain('"WEBUI_PORT=8080"');
		expect(joined(qbit)).toBe('gluetun');
		expect(joined(emptyApp())).toBe('');
	});

	it('gives an app its own address on the home network, or a name other apps find', () => {
		const home = { ...emptyApp(), name: 'home', image: 'ghcr.io/home-assistant/home-assistant:stable', network: 'lan', ip: '192.168.0.241',
			ports: [{ host: '8123', container: '8123', proto: 'tcp' as const }] };
		let text = toComposeAll([home]);
		expect(text).toContain('    networks:\n      lan:\n        ipv4_address: "192.168.0.241"');
		expect(text).toContain('networks:\n  lan:\n    external: true');
		expect(text).not.toContain('    ports:');
		expect(text).toContain('ports: ["8123"]');
		expect(toComposeAll([{ ...home, ip: '' }])).toContain('      lan: {}');
		const proxy = { ...emptyApp(), name: 'proxy', image: 'jc21/nginx-proxy-manager', shared: true, ports: [{ host: '8181', container: '81', proto: 'tcp' as const }] };
		text = toComposeAll([proxy]);
		expect(text).toContain('    networks:\n      - "default"\n      - "openraid"');
		expect(text).toContain('networks:\n  openraid:\n    external: true');
		expect(text).toContain('"8181:81"');
		// The VPN's network has no networks of its own.
		expect(toComposeAll([{ ...proxy, network: 'container:gluetun' }])).not.toContain('networks:');
		// Back in the form.
		const back = fromForms([{ name: 'home', image: home.image, network: '', lan: true, lanIp: '192.168.0.241', hostPorts: ['8123'],
			dependsOn: null, env: null, ports: null, volumes: null, devices: null, capAdd: null, security: null, shmSize: '', hostname: '', privileged: false, https: false }]);
		expect(back?.[0]).toMatchObject({ network: 'lan', ip: '192.168.0.241' });
	});

	it('runs as the shared account, with the graphics card group', () => {
		const a = { ...emptyApp(), name: 'tv', image: 'jellyfin/jellyfin', sharedAccount: true, devices: ['/dev/dri'] };
		const y = toCompose(a);
		expect(y).toContain('    user: "${PUID}:${PGID}"\n    group_add:\n      - "${RENDER_GID}"\n');
		expect(toCompose({ ...a, devices: [] })).not.toContain('group_add');
		expect(toCompose({ ...a, sharedAccount: false })).not.toMatch(/user:|group_add/);
		expect(fromForm('tv', form({ sharedAccount: true }))!.sharedAccount).toBe(true);
		const at = (host: string, readOnly = false) => writesShares({ ...a, folders: [{ host, container: '/x', readOnly }] });
		expect([at('/mnt/user/movie'), at('/mnt/user/movie', true), at('./config'), at('/mnt/cache/appdata/x'), at('/mnt/cache/fast')]).toEqual([true, false, false, false, true]);
		expect(ownAccount({ ...a, image: 'lscr.io/linuxserver/sonarr:latest' })).toBe(true);
		expect(ownAccount(a)).toBe(false);
	});

	it('writes limits, the web address and the start order', () => {
		const app = { ...emptyApp(), name: 'web', image: 'traefik/whoami', cpuset: '0-1', memLimit: '512m', webui: 'http://[IP]:[PORT:80]/admin', after: ['db'], delay: 10 };
		const text = toComposeAll([app]);
		expect(text).toContain('    cpuset: "0-1"\n    mem_limit: "512m"');
		expect(text).toContain('x-openraid:\n  webui: "http://[IP]:[PORT:80]/admin"\n  after: ["db"]\n  delay: 10');
		expect(toComposeAll([emptyApp()])).not.toContain('x-openraid');
	});

	it('reads its own files back', () => {
		const a = fromForm('web', form({ ports: ['127.0.0.1:8081:80', '53:53/udp'], volumes: ['./c:/c:ro'], env: ['A=x$$y=z', 'TZ=${TZ}'] }))!;
		expect(a.ports).toEqual([
			{ host: '127.0.0.1:8081', container: '80', proto: 'tcp' },
			{ host: '53', container: '53', proto: 'udp' }
		]);
		expect(a.folders).toEqual([{ host: './c', container: '/c', readOnly: true }]);
		expect(a.env).toEqual([{ name: 'A', value: 'x$y=z' }, { name: 'TZ', value: '${TZ}' }]);
	});

	it('switches an app between the two networks', () => {
		const a = fromForm('ha', form({ network: 'host', hostPorts: ['8123'] }))!;
		expect(toCompose({ ...a, network: '' })).toContain('- "8123:8123"');
		expect(toCompose(a)).toContain('ports: ["8123"]');
	});

	it('keeps both sides of a port the same where the app needs it', () => {
		const y = toCompose(fromForm('qb', form({ ports: ['8081:8080', '6881:6881/udp'], env: ['WEBUI_PORT=8080'] }))!);
		expect(y).toContain('- "8081:8081"');
		expect(y).toContain('WEBUI_PORT=8081');
	});

	it('leaves files it would damage to the compose editor', () => {
		for (const f of [{ ports: ['80'] }, { volumes: ['/data'] }, { volumes: ['./a:/a:z'] }, { env: ['A'] }, { env: ['A=${X}-1'] }]) {
			expect(fromForm('web', form(f))).toBeNull();
		}
	});
});

describe('containers added to an app', () => {
	it('sends all traffic through the VPN, with the ports there', () => {
		const qb = { ...emptyApp(), name: 'qb', image: 'qb', network: 'service:vpn', dependsOn: ['vpn'], env: [{ name: 'WEBUI_PORT', value: '8080' }] };
		const vpn = { ...emptyApp(), name: 'vpn', image: 'gluetun', capAdd: ['NET_ADMIN'], devices: ['/dev/net/tun'], ports: [{ host: '9090', container: '8080', proto: 'tcp' as const }] };
		const y = toComposeAll([qb, vpn]);
		expect(y).toContain('  qb:\n    image: "qb"\n    network_mode: "service:vpn"\n    depends_on:\n      - "vpn"');
		expect(y).toContain('WEBUI_PORT=9090');
		expect(y).toContain('- "9090:9090"');
		expect(y.split('ports:').length).toBe(2); // only the VPN opens ports
		const back = fromForms([form({ name: 'qb', image: 'qb', network: 'service:vpn', dependsOn: ['vpn'] }), form({ name: 'vpn', image: 'gluetun', ports: ['9090:9090'] })])!;
		expect(back.map((a) => a.name)).toEqual(['qb', 'vpn']);
		expect(through(back[0])).toBe('vpn');
	});
});
