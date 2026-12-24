// The notice in 설정 > 전원 while a scheduled switch-off waits for a recording.
// Runs under Node on the Windows host (see e2e-catchup.sh):
//   node ui-power.mjs <vm address> <folder for the picture> [fake]
import { spawn } from 'node:child_process';
import fs from 'node:fs';

process.env.NODE_TLS_REJECT_UNAUTHORIZED = '0'; // the VM's own certificate
process.removeAllListeners('warning');
const [ip, out, fake] = process.argv.slice(2); // fake: show the notice without a recording
const base = `https://${ip}`;
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const ok = (what, good, more = '') => console.log(good ? `   ok: ${what}` : `   FAIL: ${what} ${more}`);

const chrome = spawn('C:\\Program Files\\Google\\Chrome\\Application\\chrome.exe', ['--headless=new', '--disable-gpu', '--ignore-certificate-errors', '--lang=ko-KR',
	'--remote-debugging-port=29445', '--user-data-dir=C:\\freeraid-dev\\chrome-ui', '--window-size=1440,1300', 'about:blank'], { stdio: 'ignore' });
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
const open = async (path) => {
	await send('Page.navigate', { url: base + path });
	await sleep(2500);
};
const shot = async (name) => fs.writeFileSync(`${out}\\${name}.png`, Buffer.from((await send('Page.captureScreenshot', { captureBeyondViewport: true })).data, 'base64'));
fs.mkdirSync(out, { recursive: true });
if (fake) {
	await send('Page.addScriptToEvaluateOnNewDocument', {
		source: `{const real=fetch;window.fetch=async(u,o)=>{const r=await real(u,o);return String(u?.url??u).endsWith('/system/power-schedule')?new Response(JSON.stringify({...await r.json(),off:'04:20',on:'09:00',offPaused:false,onPaused:false,waiting:true}),{headers:{'Content-Type':'application/json'}}):r}}`
	});
}
await open('/system#power');
await sleep(1500);
const text = await js(`document.body.innerText`);
ok('the page says that it waits', text?.includes('녹화·영상 변환이나 내려받기 중이라 기다리고 있습니다'), text?.slice(0, 200));
ok('and that recordings end first', text?.includes('녹화·영상 변환, 앱의 내려받기, 동기화는 끝난 뒤에 끕니다'));
await shot('power-waiting');
process.exit(0);
