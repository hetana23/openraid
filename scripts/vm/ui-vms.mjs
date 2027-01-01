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
const shot = async (name) => fs.writeFileSync(`${out}\\${name}.png`, Buffer.from((await send('Page.captureScreenshot', { captureBeyondViewport: false })).data, 'base64'));
const click = (sel, text) => js(`(()=>{const b=[...document.querySelectorAll('${sel}')].find(b=>b.textContent.trim()==='${text}');b?.click();return !!b})()`);
fs.mkdirSync(out, { recursive: true });

// The list and detail page, the form with its folded groups, on a PC and a phone.
const groups = () => js(`[...document.querySelectorAll('.more summary')].map(s=>s.innerText.replace(/\s+/g,' ')).join('|')`);
const set = (label, value) => js(`(()=>{const l=[...document.querySelectorAll('.vmform label')].find(l=>l.textContent.includes('${label}'));const e=l?.querySelector('select,input');if(!e)return false;e.value='${value}';e.dispatchEvent(new Event(e.tagName==='SELECT'?'change':'input',{bubbles:true}));return true})()`);
const val = (label) => js(`[...document.querySelectorAll('.vmform label')].find(l=>l.textContent.includes('${label}'))?.querySelector('select,input').value??null`);
const inject = () => js(`[...document.querySelectorAll('.vmform label.check')].find(l=>l.textContent.includes('VirtIO 드라이버 자동'))?.querySelector('input').checked??null`);
const seen = (sel) => js(`!!document.querySelector('${sel}')?.checkVisibility()`);
const specs = () => js(`[...document.querySelectorAll('.pane dd')].filter(d=>d.checkVisibility()).map(d=>d.textContent).join('|')`);
const size = (width, height, mobile = false) => send('Emulation.setDeviceMetricsOverride', { width, height, deviceScaleFactor: mobile ? 2 : 1, mobile });
const columns = (sel) => js(`getComputedStyle(document.querySelector('${sel}')).gridTemplateColumns.split(' ').length`);
await size(1440, 1000);
await open('/vms?new=1');
await sleep(1000);
ok('picture beside the choices', (await columns('.vmform')) === 2);
ok('Linux has no driver choice', (await inject()) === null);
await click('.tpl button', 'Windows 11');
await sleep(300);
ok('Windows: drivers on by default', (await inject()) === true);
ok('a template as it is: every group says so', !/개|,/.test((await groups()).replace(/공유 폴더/g, '')), await groups());
await shot('vm-new');
await js(`document.querySelectorAll('.more details').forEach(d=>d.open=true)`);
await click('.seg button', '코어 직접 고르기');
await sleep(300);
await js(`document.querySelectorAll('.thread input')[1]?.click()`);
await click('button', '디스크 추가');
await click('button', '네트워크 카드 추가');
await set('USB 컨트롤러', 'nec');
await sleep(500);
await shot('vm-groups');
await js(`document.querySelectorAll('.more details').forEach(d=>d.open=false)`);
await sleep(200);
const g = await groups();
ok('folded groups name what changed', ['직접 고른 코어 1개', 'USB 컨트롤러', '추가 디스크 1개', '추가 카드 1개'].every((x) => g.includes(x)), g);
// A wrong value inside a folded group must come into view.
await set('이름 (', 'ui-bad');
await js(`(()=>{const n=[...document.querySelectorAll('.more details')].flatMap(d=>[...d.querySelectorAll('input[type=number]')])[0];n.value='-5';n.dispatchEvent(new Event('input',{bubbles:true}))})()`);
await click('.vmform button', '만들고 시작');
await sleep(500);
ok('a wrong value unfolds its group', (await js(`[...document.querySelectorAll('.more details[open]')].length`)) === 1);
// The draft stays while the ISO list is open.
await click('.vmform button', 'ISO 추가…');
await sleep(400);
ok('ISO list opens over the form', (await seen('.isos, .pane .form')) && !(await seen('.vmform')));
await js(`history.back()`);
await sleep(400);
ok('the draft is still there', (await seen('.vmform')) && (await val('이름 (')) === 'ui-bad');

await open('/vms?new=1');
await click('.tpl button', 'Windows 11');
await set('이름 (', 'ui-win');
await js(`[...document.querySelectorAll('.vmform label.check')].find(l=>l.textContent.includes('만든 뒤 바로'))?.querySelector('input').click()`);
await js(`(()=>{const r=document.querySelectorAll('.slide input');r[0].value='3';r[0].dispatchEvent(new Event('input',{bubbles:true}));r[1].value='2';r[1].dispatchEvent(new Event('input',{bubbles:true}))})()`);
await sleep(300);
ok('the picture follows the sliders', (await specs()).startsWith('3개|2GB|'), await specs());
await click('.vmform button', '만들기');
await sleep(2500);
const made = JSON.parse(await js(`fetch('/api/v1/vms').then(r=>r.text())`)).find((v) => v.name === 'ui-win');
ok('made as chosen', made?.injectDrivers === true && made.tpm === true && made.template === 'windows11' && made.cpus === 3 && made.memoryMB === 2048, JSON.stringify(made));
ok('then the VM is shown', (await js(`location.search`)) === '?vm=ui-win' && (await js(`document.querySelector('.pane h2').textContent`)) === 'ui-win');
await shot('vm-made');
await click('.pane button', '편집');
await sleep(800);
ok('editing starts from the VM itself', (await specs()).startsWith('3개|2GB|64GB') && (await inject()) === true && (await js(`document.querySelector('.slide input').value`)) === '3', await specs());
await set('디스크 크기', '70');
await sleep(6000); // past a refresh of the list
ok('a refresh does not undo typing', (await val('디스크 크기')) === '70');
await shot('vm-edit');
await click('.vmform button', '저장');
await sleep(2000);
const saved = JSON.parse(await js(`fetch('/api/v1/vms').then(r=>r.text())`)).find((v) => v.name === 'ui-win');
ok('saved, nothing else changed', JSON.stringify({ ...made, diskGB: 70 }) === JSON.stringify(saved), JSON.stringify([made, saved]));

// A running VM shows its own screen. Firmware without Secure Boot: that
// hangs in a VM inside a VM.
await js(`fetch('/api/v1/vms',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({name:'ui-run',os:'linux',cpus:1,memoryMB:512,diskGB:1,firmware:'bios',network:'',pci:[],usb:[],iso:''})}).then(()=>fetch('/api/v1/vms/ui-run/start',{method:'POST'}))`);
await sleep(4000);
await open('/vms?vm=ui-run');
await sleep(3000);
ok('live screen', (await js(`document.querySelector('.screen img')?.naturalWidth??0`)) > 100, await js(`fetch('/api/v1/vms/ui-run/screen').then(async r=>r.status+' '+(await r.text()).slice(0,200))`));
await shot('vm-live');
await js(`document.querySelector('button.screen')?.click()`);
await sleep(2500);
ok('a click on it opens the console', await js(`!!document.querySelector('dialog[open] canvas')`));

await size(390, 844, true);
for (const [name, path] of [['list', ''], ['vm', '?vm=ui-run'], ['new', '?new=1'], ['iso', '?iso=1']]) {
	await open('/vms' + path);
	ok(`phone ${name}: no sideways scrolling`, await js(`document.documentElement.scrollWidth<=390`), await js(`String(document.documentElement.scrollWidth)`));
	ok(`phone ${name}: list or detail, not both`, (await seen('nav.list')) === !path && (await seen('.pane')) === !!path);
	await shot(`phone-${name}`);
}
await open('/vms?new=1');
ok('phone: one column, buttons in reach', (await columns('.vmform')) === 1 && (await js(`document.querySelector('.bar').getBoundingClientRect().bottom<=innerHeight`)));
await open('/vms');
await js(`document.querySelector('nav.list a').click()`);
await sleep(400);
await js(`history.back()`);
await sleep(400);
ok('phone: back returns to the list', await seen('nav.list'));
await js(`fetch('/api/v1/vms/ui-run/stop?force=1',{method:'POST'})`);
await sleep(2500);
for (const v of ['ui-run', 'ui-win']) await js(`fetch('/api/v1/vms/${v}?disk=1',{method:'DELETE'})`);
ok('cleaned up', !(await js(`fetch('/api/v1/vms').then(r=>r.text())`)).includes('"ui-'));
console.log('   ok: shots', JSON.stringify(served));
process.exit(0);
