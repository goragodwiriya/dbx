// Takes the screenshots for the website (docs/img/*.webp).
//
//   make screenshots          (or: node scripts/screenshots.mjs [outdir])
//
// Runs build/dbx in browser mode against a throwaway DBX_HOME holding the demo
// store from scripts/demo.sql and a few saved connections that are never
// opened, then drives headless Chrome through the DevTools protocol. Nothing
// touches the real ~/.config/dbx or keyring. Needs google-chrome (or
// chromium, set CHROME=…), sqlite3 and Node 22+.
import { spawn, execFileSync } from 'node:child_process';
import { mkdtempSync, mkdirSync, readFileSync, writeFileSync, existsSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';

const root = resolve(import.meta.dirname, '..');
const out = resolve(process.argv[2] || join(root, 'docs/img'));
const W = 1440, H = 900, SCALE = 2;
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

const tmp = mkdtempSync(join(tmpdir(), 'dbx-shots-'));
const home = join(tmp, 'home');
mkdirSync(home);
const shop = join(tmp, 'shop.db');
execFileSync('sqlite3', [shop], { input: readFileSync(join(root, 'scripts/demo.sql')) });
const children = [];
const cleanup = () => {
  for (const c of children) c.kill('SIGKILL');
  try { rmSync(tmp, { recursive: true, force: true, maxRetries: 10, retryDelay: 100 }); } catch { console.error('left behind: ' + tmp); }
};
process.on('exit', cleanup);
process.on('SIGINT', () => process.exit(130));

// ---- DBX in browser mode ----

const dbx = spawn(join(root, 'build/dbx'), ['serve', '-port', '0', '-open=false'], {
  env: { ...process.env, DBX_HOME: home, DBX_SECRETS: 'file', LANG: 'th_TH.UTF-8' },
});
children.push(dbx);
const appURL = await new Promise((ok, fail) => {
  let buf = '';
  dbx.stdout.on('data', (d) => {
    buf += d;
    const m = buf.match(/http:\/\/127\.0\.0\.1:\d+\/#token=[0-9a-f]+/);
    if (m) ok(m[0]);
  });
  dbx.on('exit', (c) => fail(new Error('dbx serve exited ' + c)));
});
const base = appURL.split('/#')[0];
const token = appURL.split('token=')[1];
async function rpc(method, ...args) {
  const r = await fetch(base + '/rpc/' + method, { method: 'POST', headers: { 'X-DBX-Token': token, 'Content-Type': 'application/json' }, body: JSON.stringify(args) });
  const j = await r.json();
  if (j.error) throw new Error(method + ': ' + j.error);
  return j.result;
}

const conn = (c) => ({ id: '', group: '', color: '', env: 'dev', readOnly: false, via: 'direct', host: '', port: 0, user: '', database: '', path: '', sslMode: '', ssh: { host: '', port: 22, user: '', auth: 'password', keyPath: '', hostKey: '' }, http: { url: '', insecure: false, siteConfig: false }, timeout: 0, ...c });
await rpc('SaveSettings', { theme: 'light' });
for (const [c, s] of [
  [{ name: 'ร้านค้าออนไลน์ (ตัวอย่าง)', driver: 'sqlite', path: shop, color: '#16a34a' }, {}],
  [{ name: 'เว็บหลัก', group: 'ลูกค้า A', driver: 'mysql', via: 'http', host: 'localhost', port: 3306, user: 'shop', env: 'prod', color: '#dc2626', http: { url: 'https://shop.example.com/dbx-3f9a1c.php', insecure: false, siteConfig: false } }, { password: 'demo', tunnelKey: 'AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=' }],
  [{ name: 'รายงานยอดขาย', group: 'ลูกค้า A', driver: 'postgres', via: 'ssh', host: '127.0.0.1', port: 5432, user: 'report', env: 'test', color: '#d97706', ssh: { host: 'db.example.com', port: 22, user: 'deploy', auth: 'agent', keyPath: '', hostKey: '' } }, {}],
  [{ name: 'ERP', driver: 'mssql', host: '10.0.0.20', port: 1433, user: 'sa', color: '#7c3aed' }, { password: 'demo' }],
  [{ name: 'Localhost', driver: 'mysql', host: '127.0.0.1', port: 3306, user: 'root', color: '#2563eb' }, {}],
]) await rpc('SaveConnection', conn(c), s);

// ---- headless Chrome ----

const chromeBin = process.env.CHROME || ['google-chrome', 'chromium', 'chromium-browser'].find((b) => { try { execFileSync('which', [b]); return true; } catch { return false; } });
const profile = join(tmp, 'chrome');
const chrome = spawn(chromeBin, ['--headless=new', '--remote-debugging-port=0', '--user-data-dir=' + profile, '--no-first-run', '--no-default-browser-check',
  '--hide-scrollbars', '--force-color-profile=srgb', '--lang=th-TH', `--window-size=${W},${H}`, 'about:blank'], { stdio: 'ignore' });
children.push(chrome);
let port;
for (let i = 0; i < 100 && !port; i++) {
  await sleep(100);
  if (existsSync(join(profile, 'DevToolsActivePort'))) port = readFileSync(join(profile, 'DevToolsActivePort'), 'utf8').split('\n')[0];
}
if (!port) throw new Error('Chrome did not start');
const page = (await (await fetch(`http://127.0.0.1:${port}/json/list`)).json()).find((t) => t.type === 'page');
const ws = new WebSocket(page.webSocketDebuggerUrl);
await new Promise((r) => ws.addEventListener('open', r, { once: true }));
let seq = 0;
const pending = new Map();
ws.addEventListener('message', (e) => {
  const m = JSON.parse(e.data);
  if (m.id && pending.has(m.id)) {
    const { ok, fail } = pending.get(m.id);
    pending.delete(m.id);
    m.error ? fail(new Error(m.error.message)) : ok(m.result);
  }
});
const cdp = (method, params = {}) => new Promise((ok, fail) => { const id = ++seq; pending.set(id, { ok, fail }); ws.send(JSON.stringify({ id, method, params })); });

async function js(expr) {
  const r = await cdp('Runtime.evaluate', { expression: expr, awaitPromise: true, returnByValue: true });
  if (r.exceptionDetails) throw new Error(r.exceptionDetails.exception?.description || r.exceptionDetails.text);
  return r.result.value;
}
async function waitFor(expr, what, ms = 15000) {
  for (const end = Date.now() + ms; Date.now() < end; await sleep(100)) {
    if (await js(expr)) return;
  }
  // Leave a picture of the stuck screen next to the screenshots.
  const { data } = await cdp('Page.captureScreenshot', { format: 'png' });
  writeFileSync(join(out, '_failed.png'), Buffer.from(data, 'base64'));
  throw new Error('timed out waiting for ' + (what || expr) + ' (see _failed.png)');
}

// Page helpers: find an element by CSS selector and visible text.
const helpers = `window.__f = (sel, text, exact) => {
  const all = [...document.querySelectorAll(sel)].filter((e) => e.offsetParent !== null || e.getClientRects().length);
  const t = (e) => (e.querySelector(':scope > .lbl')?.firstChild?.textContent ?? e.textContent).trim();
  return all.find((e) => exact === false ? t(e).includes(text) : t(e) === text) || null;
};`;
const q = (sel, text, exact = true) => `window.__f(${JSON.stringify(sel)}, ${JSON.stringify(text)}, ${exact})`;

async function at(sel, text, exact) {
  await waitFor(`!!${q(sel, text, exact)}`, `${sel} “${text}”`);
  return js(`(() => { const r = ${q(sel, text, exact)}.getBoundingClientRect(); return { x: r.left + Math.min(r.width / 2, 60), y: r.top + r.height / 2 }; })()`);
}
async function mouse(x, y, button = 'left', clickCount = 1) {
  await cdp('Input.dispatchMouseEvent', { type: 'mouseMoved', x, y });
  for (let n = 1; n <= clickCount; n++) {
    await cdp('Input.dispatchMouseEvent', { type: 'mousePressed', x, y, button, clickCount: n, buttons: button === 'left' ? 1 : 2 });
    await cdp('Input.dispatchMouseEvent', { type: 'mouseReleased', x, y, button, clickCount: n });
  }
}
async function click(sel, text, opts = {}) {
  const p = await at(sel, text, opts.exact);
  await mouse(p.x, p.y, opts.button || 'left', opts.count || 1);
  await sleep(opts.wait ?? 300);
}
const button = (text, opts) => click('button', text, opts);
const tree = (label, opts) => click('.tree .tn', label, opts);
const menuItem = (label) => click('.menu .mi', label);
// Select a tree row, then Enter: opens a table or expands a node. Steadier
// than a double click while the tree is still repainting.
async function open(label, wait = 1200) {
  await sleep(400);
  await tree(label);
  await js('document.querySelector(".tree").focus()');
  await key('Enter');
  await sleep(wait);
}
async function key(k, mods = 0, code) {
  const vk = { Enter: 13, Escape: 27 }[k] || k.toUpperCase().charCodeAt(0);
  const base = { key: k, code: code || (k.length === 1 ? 'Key' + k.toUpperCase() : k), windowsVirtualKeyCode: vk, modifiers: mods };
  await cdp('Input.dispatchKeyEvent', { type: 'rawKeyDown', ...base });
  await cdp('Input.dispatchKeyEvent', { type: 'keyUp', ...base });
  await sleep(250);
}
const closeModal = async () => {
  await js('[...document.querySelectorAll(".modal header .x")].pop()?.click()');
  await waitFor('!document.querySelector(".modal")', 'the dialog to close');
  await sleep(500);
};

mkdirSync(out, { recursive: true });
rmSync(join(out, '_failed.png'), { force: true });
async function shot(name, settle = 600) {
  await sleep(settle);
  await js('document.querySelector(".menu")?.remove(); document.activeElement?.blur?.()');
  await cdp('Input.dispatchMouseEvent', { type: 'mouseMoved', x: W - 2, y: H - 2 });
  await sleep(150);
  const { data } = await cdp('Page.captureScreenshot', { format: 'webp', quality: 88 });
  writeFileSync(join(out, name + '.webp'), Buffer.from(data, 'base64'));
  console.log('  ' + name + '.webp');
}

// ---- scenes ----

await cdp('Page.enable');
await cdp('Emulation.setDeviceMetricsOverride', { width: W, height: H, deviceScaleFactor: SCALE, mobile: false });
await cdp('Emulation.setEmulatedMedia', { features: [{ name: 'prefers-color-scheme', value: 'light' }] });
await cdp('Page.navigate', { url: appURL });
await waitFor('document.readyState === "complete" && !!document.querySelector("#topbar .btn")', 'the app');
await js(helpers);
await sleep(800);
console.log('writing to ' + out);

await shot('welcome');

// Open the demo store and its products table.
const demo = 'ร้านค้าออนไลน์ (ตัวอย่าง)';
await open(demo, 1500);
await waitFor(`!!${q('.tree .tn', 'products')}`, 'tables in the tree');
await open('products');
await waitFor('[...document.querySelectorAll(".grid .gb")].some((g) => g.textContent.includes("CF-001"))', 'the data grid');
await tree('products');
await shot('data');


// Query with a join.
await tree('orders');
await button('คิวรีใหม่', { wait: 1200 });
await waitFor('!!document.querySelector(".cm-content")', 'the SQL editor');
await js('document.querySelectorAll(".cm-content")[document.querySelectorAll(".cm-content").length - 1].focus()');
await cdp('Input.insertText', { text: `-- ยอดซื้อของลูกค้าแต่ละคน\nSELECT c.first_name || ' ' || c.last_name AS customer,\n       c.province,\n       COUNT(o.id)  AS orders,\n       SUM(o.total) AS spent\nFROM customers c\nJOIN orders o ON o.customer_id = c.id\nWHERE o.status <> 'cancelled'\nGROUP BY c.id\nORDER BY spent DESC\nLIMIT 50;` });
await sleep(300);
await button('รัน', { wait: 1500 });
await waitFor('document.body.innerText.includes("spent")', 'query results');
await shot('query');

// Table designer.
await tree('orders', { button: 'right' });
await menuItem('ออกแบบตาราง');
await waitFor('[...document.querySelectorAll("input")].some((i) => i.value === "customer_id")', 'the designer');
await shot('design');

// ER diagram of the database.
await tree('main');
await button('ER diagram', { wait: 2000 });
await waitFor('!!document.querySelector("svg g, .erd svg")', 'the diagram');
await shot('erd', 1200);

// The same diagram in the dark theme.
const theme = `document.querySelector('button[title="สลับโหมดสว่าง/มืด"]').click()`;
await js(theme);
await shot('dark', 800);
await js(theme);
await sleep(300);

// Export dialog.
await tree('customers', { button: 'right' });
await menuItem('ส่งออกข้อมูล…');
await waitFor('!!document.querySelector(".modal")', 'the export dialog');
await shot('export');
await closeModal();

// Maintenance tools.
await tree('main');
await button('เครื่องมือ', { wait: 1500 });
await waitFor('!!document.querySelector(".modal")', 'the tools dialog');
await click('.modal :is(div, button, li, label, a)', 'อัปเดตสถิติ (ANALYZE)', { wait: 1000 });
await shot('tools', 800);
await closeModal();

// Transfer between connections.
await tree('main');
await button('โอนข้อมูล', { wait: 1500 });
await waitFor('!!document.querySelector(".modal")', 'the transfer dialog');
await shot('transfer', 1000);
await closeModal();

// A connection through the PHP tunnel, then the tunnel.php wizard.
await tree('เว็บหลัก', { button: 'right' });
await menuItem('แก้ไขการเชื่อมต่อ…');
await waitFor('!!document.querySelector(".modal")', 'the connection dialog');
await shot('connection');
await button('สร้างไฟล์ tunnel.php…', { exact: false, wait: 800 });
const again = await js(`!!${q('button', 'สร้างกุญแจใหม่')}`);
if (again) await button('สร้างกุญแจใหม่', { wait: 800 });
await waitFor('document.body.innerText.includes("จำกัด IP")', 'the tunnel wizard');
await shot('tunnel');

console.log('done');
await cdp('Browser.close').catch(() => {});
await new Promise((r) => { chrome.on('exit', r); setTimeout(r, 3000); });
process.exit(0);
