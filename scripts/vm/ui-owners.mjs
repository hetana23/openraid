// The "공유 계정으로 실행" box of the app form and 권한 고치기 on the shares
// page, on the test VM.
// Runs under Node on the Windows host (see e2e-docker-ui.sh):
//   node ui-owners.mjs <vm address> <folder for pictures>
import { spawn } from 'node:child_process';
import fs from 'node:fs';

process.env.NODE_TLS_REJECT_UNAUTHORIZED = '0'; // the VM's own certificate
process.removeAllListeners('warning');
const [ip, out, web] = process.argv.slice(2); // web: a local web/build to show instead of the VM's
const base = `https://${ip}`;
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const ok = (what, good, more = '') => console.log(good ? `   ok: ${what}` : `   FAIL: ${what} ${more}`);

const chrome = spawn('C:\\Program Files\\Google\\Chrome\\Application\\chrome.exe', ['--headless=new', '--disable-gpu', '--ignore-certificate-errors', '--lang=ko-KR',
	'--remote-debugging-port=29445', '--user-data-dir=C:\\freeraid-dev\\chrome-ui', '--window-size=1440,2200', 'about:blank'], { stdio: 'ignore' });
process.on('exit', () => chrome.kill());
let page;
for (let i = 0; i < 100 && !page; i++) {
	await sleep(200);
	page = await fetch('http://127.0.0.1:29445/json').then((r) => r.json()).then((l) => l.find((t) => t.type === 'page'), () => null);
}
const ws = new WebSocket(page.webSocketDebuggerUrl);
await new Promise((r) => (ws.onopen = r));
let id = 0;
const waiting = {};
ws.onmessage = (e) => {
	const m = JSON.parse(e.data);
	waiting[m.id]?.(m.result);
	if (m.method === 'Runtime.exceptionThrown') console.log('   FAIL: page error', m.params.exceptionDetails.exception?.description ?? m.params.exceptionDetails.text);
};
const send = (method, params = {}) => new Promise((r) => {
	waiting[++id] = r;
	ws.send(JSON.stringify({ id, method, params }));
});
const js = async (expression) => (await send('Runtime.evaluate', { expression, awaitPromise: true, returnByValue: true })).result?.value;
await send('Page.enable');
await send('Runtime.enable');
// The test VM accepts everyone but has no account yet: skip the page that
// asks to make one.
await send('Page.addScriptToEvaluateOnNewDocument', {
	source: `{const real=fetch;window.fetch=async(u,o)=>String(u?.url??u).endsWith('/auth/status')?new Response(JSON.stringify({enabled:true,setupRequired:false,loggedIn:false,trusted:true,username:'admin'}),{headers:{'Content-Type':'application/json'}}):real(u,o)}`
});
// Serve the page files from a local build (API calls still go to the VM).
const served = { local: 0, vm: 0 };
if (web) {
	await send('Fetch.enable', { patterns: [{ urlPattern: `${base}/*` }] });
	ws.addEventListener('message', (e) => {
		const m = JSON.parse(e.data);
		if (m.method !== 'Fetch.requestPaused') return;
		const u = new URL(m.params.request.url);
		const files = [u.pathname, u.pathname + '.html', '/index.html', '/200.html'].map((p) => web + p.replaceAll('/', '\\'));
		const f = u.pathname.startsWith('/api/') ? null : files.find((p) => fs.existsSync(p) && fs.statSync(p).isFile());
		served[f ? 'local' : 'vm']++;
		if (!f) return ws.send(JSON.stringify({ id: ++id, method: 'Fetch.continueRequest', params: { requestId: m.params.requestId } }));
		const type = f.endsWith('.js') ? 'text/javascript' : f.endsWith('.css') ? 'text/css' : f.endsWith('.woff2') ? 'font/woff2' : f.endsWith('.svg') ? 'image/svg+xml' : 'text/html';
		ws.send(JSON.stringify({ id: ++id, method: 'Fetch.fulfillRequest', params: { requestId: m.params.requestId, responseCode: 200, responseHeaders: [{ name: 'Content-Type', value: type }], body: fs.readFileSync(f).toString('base64') } }));
	});
}
const open = async (path) => {
	await send('Page.navigate', { url: base + path });
	await sleep(2500);
};
const shot = async (name) => fs.writeFileSync(`${out}\\${name}.png`, Buffer.from((await send('Page.captureScreenshot', { captureBeyondViewport: true })).data, 'base64'));
const click = (sel, text) => js(`(()=>{const b=[...document.querySelectorAll('${sel}')].find(b=>b.textContent.trim()==='${text}');b?.click();return !!b})()`);
fs.mkdirSync(out, { recursive: true });

await open('/apps/new?image=jellyfin/jellyfin:latest');
await sleep(6000); // asks the registry what the image needs
const box = `[...document.querySelectorAll('label.check')].find((l) => l.textContent.includes('공유 계정으로 실행'))`;
ok('no box while nothing goes to a share', !(await js(`!!${box}`)));
await click('button', 'Compose');
await sleep(500);
await js(`{const t=document.querySelector('textarea');t.value='services:\\n  jellyfin:\\n    image: jellyfin/jellyfin:latest\\n    restart: unless-stopped\\n    devices: ["/dev/dri:/dev/dri"]\\n    volumes: ["./config:/config", "/mnt/user/data:/media"]\\n';t.dispatchEvent(new Event('input',{bubbles:true}))}`);
await sleep(300);
await click('button', 'UI 설정');
await sleep(2000);
ok('the box shows for an app that writes in a share', await js(`!!${box}`), await js(`document.querySelector('.error')?.textContent`));
await js(`${box}?.querySelector('input').click()`);
await sleep(300);
await shot('app-shared-account');
await click('button', 'Compose');
await sleep(500);
const y = (await js(`document.querySelector('textarea')?.value`)) ?? '';
ok('the file runs as the shared account with the GPU group', y.includes('user: "${PUID}:${PGID}"') && y.includes('${RENDER_GID}'), y);
await click('button', 'UI 설정');
await sleep(1500);
ok('and comes back into the form', await js(`!!${box}?.querySelector('input').checked`));
await open('/shares');
await sleep(1500);
ok('권한 고치기 on the shares page', await js(`[...document.querySelectorAll('button')].some((b)=>b.textContent.trim()==='권한 고치기…')`));
await shot('shares-fix');
console.log('   served', JSON.stringify(served));
process.exit(0);
