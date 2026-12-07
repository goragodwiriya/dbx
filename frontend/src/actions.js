// Everything the menus, tree and toolbar can do, in one place.
import { h } from './util.js';
import { call } from './api.js';
import { toast, fail, confirmBox, promptBox, modal, reviewPlan, select, chk } from './ui.js';
import { state, conn, live, connect, disconnect, loadConnections, qualified, displayName } from './state.js';
import { openTab, closeConnTabs, allTabs, closeTab, activeTab, showTab } from './tabs.js';
import * as tree from './tree.js';
import { dataView } from './views/data.js';
import { queryView } from './views/query.js';
import { designView } from './views/design.js';
import { ddlView } from './views/ddl.js';
import { connectionDialog } from './dialogs/connection.js';
import { exportDialog, dumpDialog, importDialog } from './dialogs/transfer.js';
import { transferDialog } from './dialogs/xfer.js';
import { toolsDialog } from './dialogs/tools.js';
import { serverView } from './views/server.js';
import { erdView } from './views/erd.js';

const ref = (o) => displayName(o);

// ---- connections ----

export async function newConnection() {
  const saved = await connectionDialog(null);
  if (saved) afterSave(saved);
}

export async function editConnection(id) {
  const c = conn(id);
  if (!c) return;
  const saved = await connectionDialog(c);
  if (saved) afterSave(saved, true);
}

async function afterSave(r, edited) {
  if (edited) {
    tree.forgetConn(r.conn.id);
    state.live.delete(r.conn.id);
  }
  await loadConnections();
  if (r.connect) tree.expandConn(r.conn.id);
}

export async function duplicateConnection(id) {
  try {
    await call('DuplicateConnection', id);
    await loadConnections();
    toast('ทำสำเนาแล้ว');
  } catch (e) {
    fail(e);
  }
}

export async function deleteConnection(id) {
  const c = conn(id);
  if (!c) return;
  if (!(await confirmBox({ title: 'ลบการเชื่อมต่อ', message: `ลบ “${c.name}” ออกจากรายการ? (ฐานข้อมูลจริงไม่ถูกแตะต้อง)`, okText: 'ลบ', danger: true }))) return;
  if (!(await closeConnTabs(id))) return;
  await call('DeleteConnection', id);
  tree.forgetConn(id);
  state.live.delete(id);
  await loadConnections();
}

export async function disconnectConn(id) {
  if (!(await closeConnTabs(id, true))) return;
  await disconnect(id);
  tree.forgetConn(id);
}

export async function tunnelInfo(id) {
  try {
    const t = await call('TunnelInfo', id);
    const kv = h('div.kv');
    const put = (k, v) => kv.append(h('b', k), h('span', v === undefined || v === null || v === '' ? '—' : String(v)));
    put('PHP', t.php + ' (' + t.sapi + ')');
    put('เว็บเซิร์ฟเวอร์', t.server);
    put('ระบบ', t.os);
    put('ไดรเวอร์', (t.drivers || []).join(', '));
    put('ส่วนขยาย', Object.entries(t.ext || {}).filter(([, v]) => v).map(([k]) => k).join(', '));
    put('ขีดจำกัด', Object.entries(t.limits || {}).map(([k, v]) => k + '=' + v).join(', '));
    put('อ่านอย่างเดียว', t.readonly ? 'ใช่' : 'ไม่');
    put('ใช้ค่าของเว็บ', t.siteConfig ? 'ใช่' + (t.site && t.site.kind ? ' (' + t.site.kind + ')' : '') : 'ไม่');
    put('ฐานข้อมูล', t.serverVersion);
    if (t.connectError) put('ต่อฐานข้อมูลไม่ได้', t.connectError);
    modal({ title: 'tunnel บนเซิร์ฟเวอร์', icon: 'globe', body: kv, buttons: [{ text: 'ปิด', cls: 'primary', primary: true }] });
  } catch (e) {
    fail(e);
  }
}

export async function removeTunnel(id) {
  const c = conn(id);
  if (!(await confirmBox({ title: 'ลบไฟล์ tunnel', message: `สั่งให้ไฟล์ ${c.http.url} ลบตัวเองออกจากเซิร์ฟเวอร์? หลังจากนี้จะต่อผ่าน tunnel นี้ไม่ได้จนกว่าจะอัปโหลดไฟล์ใหม่`, okText: 'ลบไฟล์', danger: true }))) return;
  try {
    await call('RemoveTunnel', id);
    state.live.delete(id);
    tree.forgetConn(id);
    toast('ลบไฟล์ tunnel บนเซิร์ฟเวอร์แล้ว', 'ok');
  } catch (e) {
    fail(e);
  }
}

// ---- tabs ----

let qn = 0;
// The connection and database a new editor tab should use: the one being
// worked on (active tab, then the tree), as long as it is connected.
function workingContext() {
  const t = activeTab();
  if (t && t.conn && live(t.conn)) return { conn: t.conn, db: t.db || '' };
  const cur = tree.current();
  if (cur.conn && live(cur.conn)) return { conn: cur.conn, db: cur.db || '' };
  const open = state.conns.filter((c) => live(c.id));
  if (open.length === 1) return { conn: open[0].id, db: '' };
  return { conn: '', db: '' };
}

export async function newQuery(o = {}) {
  let id = o.conn;
  if (!id && !o.explicit) {
    const cur = tree.current();
    id = cur.conn;
    if (!o.db) o.db = cur.db;
  }
  if (!id && !o.explicit) {
    const open = state.conns.filter((c) => live(c.id));
    if (open.length === 1) id = open[0].id;
    else if (state.conns.length === 1) id = state.conns[0].id;
  }
  let db = o.db || '';
  if (id) {
    try {
      const l = await connect(id);
      const c = conn(id);
      if (!db) db = c.database || '';
      if (!db && l.databases && l.databases.length === 1) db = l.databases[0];
    } catch (e) {
      fail(e);
      id = '';
      db = '';
    }
  }
  qn++;
  return openTab({
    key: o.path ? 'file\u0001' + o.path : undefined,
    title: o.title || 'คิวรี ' + qn,
    icon: 'query',
    conn: id || '',
    db,
    make: (tab) => queryView(tab, { sql: o.sql || '', path: o.path, run: o.run }),
  });
}

// ---- SQL files ----

/**
 * openSqlFile(file, intoTab?) opens a file read by the app ({path, name, text,
 * error}) in the editor: an already open tab of that file is shown, an empty
 * tab is reused, otherwise a new tab joins the connection being worked on.
 */
export async function openSqlFile(f, intoTab) {
  if (!f) return;
  if (f.error) return toast(f.error, 'err');
  if (f.conn) return openDatabaseFile(f);
  const same = allTabs().find((t) => t.path === f.path);
  if (same) return showTab(same);
  const t = intoTab || activeTab();
  if (t && t.view && t.view.isBlank && t.view.isBlank() && !t.dirty) {
    t.view.loadFile(f);
    return t;
  }
  const ctx = workingContext();
  return newQuery({ conn: ctx.conn || '', db: ctx.db, sql: f.text, path: f.path, title: f.name, explicit: true });
}

// A SQLite file handed over ("Open With DBX", a drop, the command line) opens
// as its connection in the tree; the app has found or saved that connection.
async function openDatabaseFile(f) {
  if (f.added || !conn(f.conn)) await loadConnections();
  if (!conn(f.conn)) return;
  if (f.added) toast(`เพิ่มการเชื่อมต่อ “${conn(f.conn).name}” ให้ไฟล์นี้แล้ว`);
  await tree.expandConn(f.conn);
  tree.reveal(f.conn);
}

export async function openSqlFiles(list) {
  for (const f of list || []) await openSqlFile(f);
}

export async function pickSqlFile() {
  try {
    await openSqlFile(await call('OpenSQLFile'));
  } catch (e) {
    fail(e);
  }
}

export async function openRecent(path) {
  try {
    await openSqlFile(await call('OpenRecent', path));
  } catch (e) {
    fail(e);
  }
}

export function openData(o) {
  openTab({
    key: ['data', o.conn, o.db, o.schema, o.name].join('\u0001'),
    title: ref(o),
    icon: o.kind === 'table' ? 'table' : 'view',
    conn: o.conn,
    db: o.db,
    make: (tab) => dataView(tab, o),
  });
}

export function openDesign(o) {
  openTab({
    key: ['design', o.conn, o.db, o.schema, o.name].join('\u0001'),
    title: 'ออกแบบ ' + ref(o),
    icon: 'design',
    conn: o.conn,
    db: o.db,
    make: (tab) => designView(tab, o),
  });
}

export function newTable(o) {
  const c = conn(o.conn);
  if (c && c.readOnly) return toast('การเชื่อมต่อนี้ตั้งเป็นอ่านอย่างเดียว');
  openTab({
    title: 'ตารางใหม่',
    icon: 'design',
    conn: o.conn,
    db: o.db,
    make: (tab) => designView(tab, { ...o, name: '', isNew: true }),
  });
}

export function openDDL(o) {
  openTab({
    key: ['ddl', o.conn, o.db, o.obj.schema || '', o.obj.kind, o.obj.name, o.obj.ident || ''].join('\u0001'),
    title: ref(o.obj),
    icon: 'code',
    conn: o.conn,
    db: o.db,
    make: (tab) => ddlView(tab, o),
  });
}

export function queryTable(o) {
  const c = conn(o.conn);
  const sql = 'SELECT * FROM ' + qualified(c.driver, o.schema, o.name) + ';\n';
  newQuery({ conn: o.conn, db: o.db, sql, title: o.name, run: true });
}

// ---- DDL actions ----

async function plan(req) {
  try {
    return await call('PlanAction', req);
  } catch (e) {
    fail(e);
    return null;
  }
}

function closeObjectTabs(connID, db, name) {
  for (const t of allTabs()) {
    if (t.conn === connID && t.db === db && t.key && t.key.split('\u0001').includes(name)) closeTab(t, true);
  }
}

export async function createDatabase(id) {
  const c = conn(id);
  let charsets = [];
  try {
    const meta = await call('DesignMeta', id);
    charsets = meta.charsets || [];
  } catch { /* optional */ }
  const name = h('input.inp', { placeholder: 'ชื่อฐานข้อมูล', autofocus: true });
  const body = h('div.form', h('label', 'ชื่อ'), name);
  let cs = null, coll = null;
  if (c.driver === 'mysql' && charsets.length) {
    const def = charsets.find((x) => x.name === 'utf8mb4') ? 'utf8mb4' : charsets[0].name;
    coll = select([['', 'ค่าเริ่มต้น']], '');
    const fillColl = (n) => {
      const ch = charsets.find((x) => x.name === n);
      coll.innerHTML = '';
      coll.append(h('option', { value: '' }, 'ค่าเริ่มต้น' + (ch && ch.default ? ' (' + ch.default + ')' : '')));
      for (const x of (ch && ch.collations) || []) coll.append(h('option', { value: x }, x));
    };
    cs = select(charsets.map((x) => x.name), def, fillColl);
    fillColl(def);
    body.append(h('label', 'ชุดอักขระ'), cs, h('label', 'การเรียงลำดับ'), coll);
  } else if (c.driver === 'postgres') {
    cs = select([['', 'ค่าเริ่มต้น'], 'UTF8', 'LATIN1', 'SQL_ASCII'], 'UTF8');
    body.append(h('label', 'Encoding'), cs);
  } else if (c.driver === 'mssql' && charsets.length) {
    const ch = charsets[0];
    const thai = (ch.collations || []).includes('Thai_CI_AS') ? 'Thai_CI_AS' : '';
    coll = select([['', 'ค่าเริ่มต้นของเซิร์ฟเวอร์' + (ch.default ? ' (' + ch.default + ')' : '')], ...(ch.collations || [])], thai);
    body.append(h('label', 'Collation'), coll, h('span'), h('div.muted', { style: { fontSize: '12px' } }, 'Thai_CI_AS เรียงและเทียบภาษาไทยถูกต้อง ไม่สนตัวพิมพ์เล็ก/ใหญ่'));
  }
  const m = modal({
    title: 'สร้างฐานข้อมูลใหม่', icon: 'db', body,
    buttons: [{ text: 'ยกเลิก' }, { text: 'ถัดไป', cls: 'primary', primary: true, onClick: () => (name.value.trim() ? true : (toast('กรุณาใส่ชื่อ'), false)) }],
  });
  if (!(await m.done)) return;
  const p = await plan({ conn: id, action: 'createDatabase', name: name.value.trim(), charset: cs ? cs.value : '', collation: coll ? coll.value : '' });
  if (p && (await reviewPlan({ conn: id, db: '', plan: p, title: 'สร้างฐานข้อมูล', okText: 'สร้าง' }))) {
    toast('สร้างฐานข้อมูลแล้ว', 'ok');
    await tree.refreshConn(id);
    tree.expandDB(id, name.value.trim());
  }
}

export async function dropDatabase(id, db) {
  const c = conn(id);
  const typed = await promptBox({ title: 'ลบฐานข้อมูล', label: h('div.col', h('div.box.err', `ฐานข้อมูล “${db}” และข้อมูลทั้งหมดในนั้นจะถูกลบถาวร กู้คืนไม่ได้`), h('div', 'พิมพ์ชื่อฐานข้อมูลเพื่อยืนยัน')), okText: 'ถัดไป', placeholder: db });
  if (typed === null) return;
  if (typed !== db) return toast('ชื่อไม่ตรง จึงไม่ลบ');
  if (!(await closeConnTabs(id))) return;
  const p = await plan({ conn: id, db, action: 'dropDatabase' });
  if (p && (await reviewPlan({ conn: id, db, plan: p, title: 'ลบฐานข้อมูล', okText: 'ลบถาวร', danger: true }))) {
    toast('ลบ ' + db + ' แล้ว', 'ok');
    if (c) await tree.refreshConn(id);
  }
}

export async function createSchema(id, db) {
  const name = await promptBox({ title: 'สร้าง schema', label: 'ชื่อ schema', okText: 'ถัดไป' });
  if (!name) return;
  const p = await plan({ conn: id, db, action: 'createSchema', name });
  if (p && (await reviewPlan({ conn: id, db, plan: p, okText: 'สร้าง' }))) tree.loadObjects(id, db, true);
}

export async function dropObject(id, db, o) {
  const kinds = { table: 'ตาราง', view: 'วิว', matview: 'materialized view', function: 'ฟังก์ชัน', procedure: 'โพรซีเยอร์', trigger: 'ทริกเกอร์', event: 'อีเวนต์', sequence: 'ซีเควนซ์', schema: 'schema' };
  const p = await plan({ conn: id, db, action: 'drop', object: o });
  if (!p) return;
  const ok = await reviewPlan({ conn: id, db, plan: p, title: 'ลบ' + (kinds[o.kind] || '') + ' ' + o.name, okText: 'ลบถาวร', danger: true, message: o.kind === 'table' ? 'ตารางและข้อมูลทั้งหมดในตารางจะถูกลบถาวร' : null });
  if (ok) {
    closeObjectTabs(id, db, o.name);
    toast('ลบ ' + o.name + ' แล้ว', 'ok');
    tree.loadObjects(id, db, true);
  }
}

export async function truncateTable(id, db, o) {
  const p = await plan({ conn: id, db, action: 'truncate', object: o });
  if (p && (await reviewPlan({ conn: id, db, plan: p, title: 'ล้างข้อมูลตาราง ' + o.name, okText: 'ล้างข้อมูล', danger: true, message: 'ทุกแถวในตารางนี้จะถูกลบ โครงสร้างตารางยังอยู่' }))) {
    toast('ล้างข้อมูลแล้ว', 'ok');
  }
}

export async function renameObject(id, db, o) {
  const name = await promptBox({ title: 'เปลี่ยนชื่อ', label: 'ชื่อใหม่ของ ' + o.name, value: o.name, okText: 'ถัดไป' });
  if (!name || name === o.name) return;
  const p = await plan({ conn: id, db, action: 'rename', object: o, name });
  if (p && (await reviewPlan({ conn: id, db, plan: p, okText: 'เปลี่ยนชื่อ' }))) {
    closeObjectTabs(id, db, o.name);
    toast('เปลี่ยนชื่อเป็น ' + name + ' แล้ว', 'ok');
    tree.loadObjects(id, db, true);
  }
}

export async function renameDatabase(id, db) {
  const name = await promptBox({ title: 'เปลี่ยนชื่อฐานข้อมูล', label: 'ชื่อใหม่ของ ' + db, value: db, okText: 'ถัดไป' });
  if (!name || name === db) return;
  const p = await plan({ conn: id, db, action: 'renameDatabase', name });
  if (!p) return;
  // tabs still point at the old name
  const open = allTabs().filter((t) => t.conn === id && t.db === db && !t.path);
  if (open.length && !(await confirmBox({ title: 'ปิดแท็บ', message: `ปิด ${open.length} แท็บของฐานข้อมูล ${db} ก่อนเปลี่ยนชื่อ?` }))) return;
  for (const t of open) if (!(await closeTab(t))) return;
  if (await reviewPlan({ conn: id, db: '', plan: p, title: 'เปลี่ยนชื่อฐานข้อมูล ' + db + ' เป็น ' + name, okText: 'เปลี่ยนชื่อ', danger: conn(id).driver === 'mysql' })) {
    toast('เปลี่ยนชื่อเป็น ' + name + ' แล้ว', 'ok');
    await tree.refreshConn(id);
    tree.expandDB(id, name);
  }
}

export async function renameConnection(id) {
  const c = conn(id);
  if (!c) return;
  const name = await promptBox({ title: 'เปลี่ยนชื่อการเชื่อมต่อ', label: 'ชื่อที่แสดง', value: c.name, okText: 'เปลี่ยนชื่อ' });
  if (!name || name.trim() === c.name) return;
  try {
    await call('SaveConnection', { ...c, name: name.trim() }, {});
    await loadConnections();
    toast('เปลี่ยนชื่อแล้ว', 'ok');
  } catch (e) {
    fail(e);
  }
}

export async function copyTable(id, db, o) {
  const name = h('input.inp', { value: o.name + '_copy', autofocus: true });
  const data = chk('คัดลอกข้อมูลด้วย', true);
  const m = modal({
    title: 'ทำสำเนาตาราง ' + o.name, icon: 'copy',
    body: h('div.form', h('label', 'ชื่อตารางใหม่'), name, h('span'), data),
    buttons: [{ text: 'ยกเลิก' }, { text: 'ถัดไป', cls: 'primary', primary: true, onClick: () => !!name.value.trim() }],
  });
  if (!(await m.done)) return;
  const p = await plan({ conn: id, db, action: 'copy', object: o, name: name.value.trim(), withData: data.input.checked });
  if (p && (await reviewPlan({ conn: id, db, plan: p, okText: 'สร้างสำเนา' }))) tree.loadObjects(id, db, true);
}

// ---- transfer ----

export const exportTable = (o) => exportDialog(o);
export const dumpDatabase = (o) => dumpDialog(o);
export const importInto = (o) => importDialog(o);
export const transferData = (o) => transferDialog(o);
export const maintenance = (o) => toolsDialog(o);

// ---- server, users, diagrams ----

/** openServer({conn, sub, db, user}) — sub: overview | processes | settings | users */
export function openServer(o) {
  const c = conn(o.conn);
  if (!c) return;
  if (c.driver === 'sqlite') return toast('SQLite เป็นไฟล์ ไม่มีเซิร์ฟเวอร์หรือผู้ใช้ให้จัดการ — ใช้ “เครื่องมือ” ของฐานข้อมูลแทน');
  const t = openTab({
    key: 'server\u0001' + o.conn,
    title: 'เซิร์ฟเวอร์ ' + c.name,
    icon: 'server',
    conn: o.conn,
    db: o.db || '',
    make: (tab) => serverView(tab, o),
  });
  if (t && t.view && t.view.go && o.sub) t.view.go(o.sub, o);
}

export function openERD(o) {
  openTab({
    key: ['erd', o.conn, o.db, o.schema || ''].join('\u0001'),
    title: 'ER ' + o.db + (o.schema && o.schema !== 'public' && o.schema !== 'dbo' ? '.' + o.schema : ''),
    icon: 'erd',
    conn: o.conn,
    db: o.db,
    make: (tab) => erdView(tab, o),
  });
}
