// Adds a cloud drive in the web UI of the test VM, PC and phone size. A WebDAV
// server must run there on 127.0.0.1:8099 (me / pw-123).
// Runs under Node on the Windows host (see e2e-docker-ui.sh):
//   node ui-drives.mjs <vm address> <folder for pictures>
import { spawn } from 'node:child_process';
import fs from 'node:fs';

process.env.NODE_TLS_REJECT_UNAUTHORIZED = '0'; // the VM's own certificate
process.removeAllListeners('warning');
const [ip, out, web] = process.argv.slice(2); // web: a local web/build to show instead of the VM's
const base = `https://${ip}`;
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const ok = (what, good, more = '') => console.log(good ? `   ok: ${what}` : `   FAIL: ${what} ${more}`);

const chrome = spawn('C:\\Program Files\\Google\\Chrome\\Application\\chrome.exe', ['--headless=new', '--disable-gpu', '--ignore-certificate-errors', '--lang=ko-KR',
	'--remote-debugging-port=9445', '--user-data-dir=C:\\freeraid-dev\\chrome-ui', '--window-size=1440,2200', 'about:blank'], { stdio: 'ignore' });
process.on('exit', () => chrome.kill());
let page;
for (let i = 0; i < 100 && !page; i++) {
	await sleep(200);
	page = await fetch('http://127.0.0.1:9445/json').then((r) => r.json()).then((l) => l.find((t) => t.type === 'page'), () => null);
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
const shot = async (name) => fs.writeFileSync(`${out}\\${name}.png`, Buffer.from((await send('Page.captureScreenshot', { captureBeyondViewport: false })).data, 'base64'));
const click = (sel, text) => js(`(()=>{const b=[...document.querySelectorAll('${sel}')].find(b=>b.textContent.trim()==='${text}');b?.click();return !!b})()`);
fs.mkdirSync(out, { recursive: true });

const set = (label, value) => js(`(()=>{const l=[...document.querySelectorAll('dialog label')].find(l=>l.textContent.includes('${label}'));const e=l?.querySelector('input');if(!e)return false;e.value='${value}';e.dispatchEvent(new Event('input',{bubbles:true}));return true})()`);
const text = (sel) => js(`document.querySelector('${sel}')?.innerText??''`);
const until = async (f, s = 20) => { for (let i = 0; i < s * 2; i++) { if (await f()) return true; await sleep(500); } return false; };
const size = (width, height, mobile = false) => send('Emulation.setDeviceMetricsOverride', { width, height, deviceScaleFactor: mobile ? 2 : 1, mobile });
const card = () => js(`[...document.querySelectorAll('.drive')].map(d=>d.innerText).join('|')`);
const toCard = () => js(`[...document.querySelectorAll('h2')].find(h=>h.textContent.trim()==='외부 드라이브')?.closest('section').scrollIntoView({block:'center'})`).then(() => sleep(300));
await size(1440, 1000);
await open('/shares');
ok('opens the form', await click('button', '드라이브 추가'));
await sleep(300);
ok('PikPak: says where the address is', (await text('dialog')).includes('Access & Integrations'));
await shot('drive-new');
await set('WebDAV 주소', 'http://127.0.0.1:8099');
await set('아이디', 'me');
await set('비밀번호', 'wrong');
await click('dialog button', '연결 확인');
ok('a wrong password is said', await until(async () => (await text('dialog .test')).includes('비밀번호가 틀렸')), await text('dialog .test'));
await set('비밀번호', 'pw-123');
await click('dialog button', '연결 확인');
ok('the test shows what is there', await until(async () => (await text('dialog .test')).includes('영화/')), await text('dialog .test'));
ok('warns about http', (await text('dialog')).includes('암호화되지 않고'));
await shot('drive-tested');
await click('dialog button', '저장하고 연결');
ok('connected', await until(async () => (await card()).includes('연결됨')), await card());
await js(`document.querySelector('.drive ~ details')?.setAttribute('open','')`);
await toCard();
await shot('drive-card');
await size(390, 844, true);
await open('/shares');
await toCard();
ok('phone: no sideways scrolling', await js(`document.documentElement.scrollWidth<=390`), await js(`String(document.documentElement.scrollWidth)`));
await shot('drive-phone-card');
await click('.drive button', '편집');
await sleep(400);
ok('editing does not show the password', (await js(`document.querySelector('dialog input[type=password]').value`)) === '' && (await text('dialog')).includes('저장된 것 그대로'));
ok('phone: the form fits', await js(`document.querySelector('dialog').scrollWidth<=document.querySelector('dialog').clientWidth`));
await shot('drive-phone-form');
await click('dialog button', '취소');
await js(`window.confirm=()=>true`);
await click('.drive button', '지우기…');
ok('deleted', await until(async () => (await card()) === ''), await card());
process.exit(0);
