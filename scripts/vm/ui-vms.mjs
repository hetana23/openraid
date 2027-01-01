// Screenshots of the VM form on the test VM (new VM with the details,
// and editing a VM). Runs under Node on the Windows host:
// Runs under Node on the Windows host (see e2e-docker-ui.sh):
//   node ui-vms.mjs <vm address> <folder for pictures>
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
const shot = async (name) => fs.writeFileSync(`${out}\\${name}.png`, Buffer.from((await send('Page.captureScreenshot', { captureBeyondViewport: true })).data, 'base64'));
const click = (sel, text) => js(`(()=>{const b=[...document.querySelectorAll('${sel}')].find(b=>b.textContent.trim()==='${text}');b?.click();return !!b})()`);
fs.mkdirSync(out, { recursive: true });

// Basic and advanced view: what each shows, that a choice made in the
// advanced view is kept and named in the basic one, and is remembered.
const legends = () => js(`[...document.querySelectorAll('.vmform legend')].map(l=>l.textContent).join(',')`);
const note = () => js(`document.querySelector('.view .hint')?.textContent??''`);
const set = (label, value) => js(`(()=>{const l=[...document.querySelectorAll('.vmform label')].find(l=>l.textContent.includes('${label}'));const e=l?.querySelector('select,input');if(!e)return false;e.value='${value}';e.dispatchEvent(new Event(e.tagName==='SELECT'?'change':'input',{bubbles:true}));return true})()`);
const inject = () => js(`[...document.querySelectorAll('.vmform label.check')].find(l=>l.textContent.includes('VirtIO 드라이버 자동'))?.querySelector('input').checked??null`);
const form = (name) => js(`document.getElementById('vm-form')?.scrollIntoView()`).then(() => shot(name));
await open('/vms');
await js(`localStorage.removeItem('openraid.vms.advanced')`);
await open('/vms');
await sleep(1500);
const basic = await legends();
ok('basic view first', basic === '템플릿,기본,CPU · 메모리,저장장치,설치 미디어 (CD),네트워크,실제 장치', basic);
ok('Linux has no driver choice', (await inject()) === null);
await click('.tpl button', 'Windows 11');
await sleep(300);
ok('Windows: drivers on by default', (await inject()) === true);
ok('nothing hidden has changed', (await note()).startsWith('꼭 필요한'), await note());
await form('vm-basic');
await click('.seg button', '고급 보기');
await sleep(300);
const adv = await legends();
ok('advanced view has everything', ['머신 · 펌웨어', '화면 · 소리', '공유 폴더'].every((x) => adv.includes(x)), adv);
await click('.seg button', '코어 직접 고르기');
await js(`document.querySelectorAll('.thread input')[1]?.click()`);
await click('button', '디스크 추가');
await click('button', '네트워크 카드 추가');
await set('USB 컨트롤러', 'nec');
await sleep(500);
await form('vm-advanced');
await click('.seg button', '기본 보기');
await sleep(300);
const noteNow = await note();
ok('hidden changes are named', ['직접 고른 코어 1개', 'USB 컨트롤러', '추가 디스크 1개', '추가 네트워크 카드 1개'].every((x) => noteNow.includes(x)), noteNow);
await form('vm-basic-changed');
await click('.seg button', '고급 보기');
await open('/vms');
ok('the view is remembered', (await legends()).includes('머신'));
await click('.seg button', '기본 보기');
// Make a VM from the basic view.
await js(`document.querySelector('.tpl button')?.click()`);
await sleep(200);
await set('이름 (', 'ui-win');
await js(`[...document.querySelectorAll('.vmform label.check')].find(l=>l.textContent.includes('만든 뒤 바로'))?.querySelector('input').click()`);
await set('설치 ISO', 'Windows10.iso');
await click('.vmform button', '만들기');
await sleep(2500);
const made = JSON.parse(await js(`fetch('/api/v1/vms').then(r=>r.text())`)).find((v) => v.name === 'ui-win');
ok('made from the basic view', made?.injectDrivers === true && made.tpm === true && made.template === 'windows11', JSON.stringify(made));
await js(`[...document.querySelectorAll('tr')].find(r=>r.textContent.includes('ui-win'))?.querySelectorAll('button').forEach(b=>b.textContent.trim()==='편집'&&b.click())`);
await sleep(500);
ok('editing shows the choice', (await inject()) === true && (await note()).startsWith('꼭 필요한'), await note());
await form('vm-edit');
await send('Emulation.setDeviceMetricsOverride', { width: 390, height: 844, deviceScaleFactor: 2, mobile: true });
await sleep(500);
ok('no sideways scrolling on a phone', await js(`document.documentElement.scrollWidth<=390`), await js(`String(document.documentElement.scrollWidth)`));
ok('one column on a phone', (await js(`getComputedStyle(document.querySelector('.vmform')).gridTemplateColumns.split(' ').length`)) === 1);
await form('vm-phone');
await js(`fetch('/api/v1/vms/ui-win?disk=1',{method:'DELETE'})`);
console.log('   ok: shots', JSON.stringify(served));
process.exit(0);
