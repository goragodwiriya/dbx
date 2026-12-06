// Entry point: builds the window and wires the pieces together.
import { h, $, on } from './util.js';
import { icon } from './icons.js';
import { call, isDesktop } from './api.js';
import { toast, fail, modal, chk, dragResize } from './ui.js';
import { state, loadConnections, setting, saveSetting } from './state.js';
import { initTabs, refreshWelcome, allTabs, closeTabs } from './tabs.js';
import { initTree, current } from './tree.js';
import { initJobs } from './dialogs/jobs.js';
import { welcomeView } from './views/welcome.js';
import * as act from './actions.js';

function applyTheme() {
  const t = setting('theme', 'system');
  const dark = t === 'dark' || (t === 'system' && matchMedia('(prefers-color-scheme: dark)').matches);
  document.documentElement.classList.toggle('dark', dark);
}

function needDB(what) {
  const cur = current();
  if (!cur.conn || !cur.db) {
    toast('เลือกฐานข้อมูลในรายการทางซ้ายก่อน แล้วค่อยกด “' + what + '”');
    return null;
  }
  return cur;
}

function topbar() {
  const bar = $('#topbar');
  const btn = (ic, text, title, fn, cls = '') => h('button.btn' + cls, { title, on: { click: fn } }, icon(ic), text);
  const jobsBtn = btn('activity', 'งาน', 'งานเบื้องหลัง: ส่งออก สำรอง นำเข้า โอนข้อมูล', () => {});
  const themeBtn = btn(document.documentElement.classList.contains('dark') ? 'sun' : 'moon', '', 'สลับโหมดสว่าง/มืด', () => {
    const dark = !document.documentElement.classList.contains('dark');
    saveSetting('theme', dark ? 'dark' : 'light');
    applyTheme();
    themeBtn.replaceChildren(icon(dark ? 'sun' : 'moon'));
  }, '.icon');
  bar.append(
    h('div.brand', h('img', { src: 'icon.svg', alt: '' }), 'DBX'),
    btn('plus', 'การเชื่อมต่อ', 'เพิ่มการเชื่อมต่อใหม่', () => act.newConnection()),
    btn('query', 'คิวรีใหม่', 'เปิดหน้าคิวรีใหม่ (Ctrl+T)', () => act.newQuery()),
    btn('open', 'เปิดไฟล์', 'เปิดไฟล์ SQL มาแก้ในตัวแก้ (Ctrl+O)', () => act.pickSqlFile()),
    h('span.sep'),
    btn('upload', 'นำเข้า', 'นำเข้าไฟล์ SQL หรือ CSV สู่ฐานข้อมูลที่เลือก', () => { const c = needDB('นำเข้า'); if (c) act.importInto({ conn: c.conn, db: c.db, schema: c.obj && c.obj.kind === 'table' ? c.obj.schema || '' : '', table: c.obj && c.obj.kind === 'table' ? c.obj.name : '', format: c.obj && c.obj.kind === 'table' ? 'csv' : 'sql' }); }),
    btn('download', 'ส่งออก', 'ส่งออกข้อมูลของตารางที่เลือก', () => {
      const c = current();
      if (!c.obj || !['table', 'view', 'matview'].includes(c.obj.kind)) return toast('เลือกตารางในรายการทางซ้ายก่อน แล้วค่อยกด “ส่งออก” (ผลลัพธ์คิวรีส่งออกได้จากหน้าคิวรี)');
      act.exportTable({ conn: c.conn, db: c.db, schema: c.obj.schema || '', table: c.obj.name });
    }),
    btn('archive', 'สำรอง', 'สำรองฐานข้อมูลที่เลือกเป็นไฟล์ .sql', () => { const c = needDB('สำรอง'); if (c) act.dumpDatabase({ conn: c.conn, db: c.db }); }),
    btn('transfer', 'โอนข้อมูล', 'คัดลอกตารางหรือทั้งฐานข้อมูลไปยังการเชื่อมต่ออื่น (ข้ามชนิดฐานข้อมูลได้)', () => {
      const c = current();
      act.transferData(c.conn ? { conn: c.conn, db: c.db, objects: c.obj && c.obj.kind === 'table' ? [c.obj] : undefined } : {});
    }),
    btn('erd', 'ER diagram', 'แผนภาพตารางและความสัมพันธ์ของฐานข้อมูลที่เลือก', () => { const c = needDB('ER diagram'); if (c) act.openERD({ conn: c.conn, db: c.db, schema: c.schema || '' }); }),
    btn('server', 'เซิร์ฟเวอร์', 'สถานะ การเชื่อมต่อที่ทำงานอยู่ ค่าตั้ง ผู้ใช้และสิทธิ์ ของการเชื่อมต่อที่เลือก', () => {
      const c = current();
      if (!c.conn) return toast('เลือกการเชื่อมต่อในรายการทางซ้ายก่อน');
      act.openServer({ conn: c.conn, db: c.db });
    }),
    btn('wrench', 'เครื่องมือ', 'ตรวจสอบ ซ่อม บีบอัด อัปเดตสถิติ เปลี่ยน engine/collation ล้างข้อมูล … ของฐานข้อมูลหรือตารางที่เลือก', () => {
      const c = needDB('เครื่องมือ');
      if (c) act.maintenance({ conn: c.conn, db: c.db, objects: c.obj && c.obj.kind === 'table' ? [c.obj] : undefined });
    }),
    h('span.sp'),
    jobsBtn,
    themeBtn,
    btn('info', '', 'เกี่ยวกับและการตั้งค่า', () => about(), '.icon'));
  initJobs(jobsBtn);
}

function about() {
  const i = state.info;
  const kv = h('div.kv',
    h('b', 'รุ่น'), h('span', i.version),
    h('b', 'สัญญาอนุญาต'), h('span', 'MIT · © 2026 Goragod Wiriya'),
    h('b', 'โหมด'), h('span', i.mode === 'desktop' ? 'แอปเดสก์ท็อป' : 'เบราว์เซอร์ (dbx serve)'),
    h('b', 'ที่เก็บการตั้งค่า'), h('span.mono', i.configDir),
    h('b', 'ที่เก็บรหัสผ่าน'), h('span', i.secretBackend === 'keyring' ? 'keyring ของระบบ (Secret Service)' : 'ไฟล์เข้ารหัส AES-GCM ในที่เก็บการตั้งค่า'));
  const prev = chk('ให้ดูคำสั่ง SQL ก่อนบันทึกการแก้ไขในตารางทุกครั้ง', !!setting('previewSave', false), (v) => saveSetting('previewSave', v));
  const theme = h('div.seg');
  for (const [v, label] of [['system', 'ตามระบบ'], ['light', 'สว่าง'], ['dark', 'มืด']]) {
    const b = h('button' + (setting('theme', 'system') === v ? '.on' : ''), { type: 'button' }, label);
    b.onclick = () => { saveSetting('theme', v); applyTheme(); for (const x of theme.children) x.classList.toggle('on', x === b); };
    theme.append(b);
  }
  modal({
    title: 'DBX', icon: 'info',
    body: h('div.col', kv, h('div.fieldset', 'การตั้งค่า'), h('div.row', h('span', 'ธีม'), theme), prev,
      h('div.muted', { style: { fontSize: '12px' } }, 'การแก้ไขบนการเชื่อมต่อ “ใช้งานจริง” และการลบแถวจะแสดงคำสั่งให้ยืนยันเสมอ')),
    buttons: [
      { text: 'เปิดโฟลเดอร์ตั้งค่า', icon: 'open', close: false, onClick: () => call('OpenFolder', i.configDir).then(() => false) },
      { text: 'ปิด', cls: 'primary', primary: true },
    ],
  });
}

function sidebar() {
  const side = $('#sidebar');
  side.style.width = (Number(setting('sidebarWidth', 270)) || 270) + 'px';
  initTree(side);
  dragResize($('#splitter'), {
    axis: 'x',
    get: () => side.getBoundingClientRect().width,
    set: (v) => { side.style.width = Math.max(180, Math.min(600, v)) + 'px'; },
    onEnd: () => saveSetting('sidebarWidth', Math.round(side.getBoundingClientRect().width)),
  });
}

function keys() {
  document.addEventListener('keydown', (e) => {
    const ctrl = e.ctrlKey || e.metaKey;
    if (document.querySelector('.overlay')) return;
    if (ctrl && !e.shiftKey && e.key.toLowerCase() === 't') {
      e.preventDefault();
      act.newQuery();
    } else if (ctrl && !e.shiftKey && e.key.toLowerCase() === 'o') {
      e.preventDefault();
      act.pickSqlFile();
    }
  });
  // The page's own context menu is useless here, except where text is edited.
  document.addEventListener('contextmenu', (e) => {
    if (e.defaultPrevented) return;
    if (e.target.closest('input, textarea, .cm-editor, pre, .msgs')) return;
    e.preventDefault();
  });
  window.addEventListener('beforeunload', (e) => {
    if (!isDesktop() && allTabs().some((t) => t.dirty)) {
      e.preventDefault();
      e.returnValue = '';
    }
  });
}

async function start() {
  try {
    const [info, settings] = await Promise.all([call('Info'), call('Settings')]);
    state.info = info || {};
    state.settings = settings || {};
  } catch (e) {
    document.body.append(h('div.box.err', { style: { margin: '40px' } }, 'เปิดโปรแกรมไม่สำเร็จ: ' + e.message));
    return;
  }
  applyTheme();
  matchMedia('(prefers-color-scheme: dark)').addEventListener('change', applyTheme);
  topbar();
  sidebar();
  initTabs(welcomeView);
  keys();
  on('conns', refreshWelcome);
  on('live', refreshWelcome);
  try {
    await loadConnections();
  } catch (e) {
    fail(e);
  }
  desktopEvents();
  const files = await call('TakeFiles').catch(() => []);
  if (files && files.length) await act.openSqlFiles(files);
  else if (!state.conns.length) setTimeout(() => act.newConnection(), 200);
}

// Files handed over while the window is open ("Open With DBX", a drop), and
// the close button while tabs hold unsaved work.
function desktopEvents() {
  const rt = window.runtime;
  if (!rt || !rt.EventsOn) return;
  rt.EventsOn('dbx:files', async () => {
    try {
      await act.openSqlFiles(await call('TakeFiles'));
    } catch (e) {
      fail(e);
    }
  });
  rt.EventsOn('dbx:close', async () => {
    if (document.querySelector('.overlay')) return;
    const dirty = allTabs().filter((t) => t.dirty);
    if (await closeTabs(dirty)) call('Quit');
  });
}

// Desktop bindings appear a moment after the page loads.
function ready(fn, tries = 0) {
  if (isDesktop() || tries > 80 || location.protocol !== 'wails:') fn();
  else setTimeout(() => ready(fn, tries + 1), 25);
}

ready(start);
