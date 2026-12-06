// Transfer: copy tables (structure and/or data) to another connection or
// database, also between different engines. A review step shows what will be
// created, dropped or emptied before anything runs.
import { h, clear, fmtNum, driverName } from '../util.js';
import { icon, kindIco } from '../icons.js';
import { call } from '../api.js';
import { modal, chk, select, toast, fail } from '../ui.js';
import { state, conn, live, connect, systemDatabases, defaultSchema, displayName } from '../state.js';
import * as tree from '../tree.js';
import { watch } from './jobs.js';

const KIND_LABEL = { table: 'ตาราง', view: 'วิว', matview: 'materialized view', function: 'ฟังก์ชัน', procedure: 'โพรซีเยอร์', trigger: 'ทริกเกอร์', event: 'อีเวนต์' };
const ACTION = {
  create: ['สร้างใหม่', 'ok'],
  recreate: ['ลบของเดิมแล้วสร้างใหม่', 'err'],
  empty: ['ล้างข้อมูลเดิมแล้วเติม', 'err'],
  append: ['เติมต่อจากข้อมูลเดิม', 'warn'],
  skip: ['ข้าม', 'muted'],
};
const NEW = '\u0001new';

async function databasesOf(id) {
  const c = conn(id);
  if (c && c.driver === 'sqlite') return ['main'];
  const l = await connect(id);
  const sys = systemDatabases[c.driver] || [];
  return (l.databases || []).filter((d) => !sys.includes(d) && d !== 'information_schema');
}

/** transferDialog({conn, db, objects}) — everything is optional. */
export async function transferDialog(o = {}) {
  const conns = state.conns;
  if (!conns.length) return toast('ยังไม่มีการเชื่อมต่อ');
  const first = o.conn || conns[0].id;
  // Default destination: another connection that is already open, so opening
  // the dialog never dials a server the user did not ask for; otherwise the
  // source connection itself (copy into a new database).
  const writable = (c) => !c.readOnly && !(live(c.id) && live(c.id).readOnly);
  const other = conns.find((c) => c.id !== first && writable(c) && live(c.id)) || (writable(conn(first)) ? conn(first) : null);
  const label = (c) => c.name + ' · ' + driverName[c.driver] + (c.env === 'prod' ? ' · PRODUCTION' : '');
  const srcConn = select(conns.map((c) => [c.id, label(c)]), first, () => loadSrc());
  const dstConn = select(conns.map((c) => [c.id, label(c) + (c.readOnly ? ' (อ่านอย่างเดียว)' : '')]), (other || conns[0]).id, () => loadDst());
  for (const opt of dstConn.options) opt.disabled = !!conn(opt.value).readOnly;
  const srcDB = select([], '', () => { loadObjects(); suggestDst(); });
  const dstDB = select([], '', () => drawDst());
  const newName = h('input.inp', { placeholder: 'ชื่อฐานข้อมูลใหม่', spellcheck: false, style: { flex: '1' } });
  const schema = h('input.inp', { value: 'public', spellcheck: false, style: { width: '140px' } });
  schema.oninput = () => { schema.dataset.touched = '1'; };
  const dstExtra = h('div.row', { style: { gap: '6px', flexWrap: 'wrap' } });
  const listEl = h('div.list', { style: { maxHeight: '220px' } });
  const hint = h('div');
  const structure = chk('โครงสร้าง (ตาราง ดัชนี foreign key)', true, () => drawExisting());
  const data = chk('ข้อมูลทุกแถว', true);
  const stop = chk('หยุดทันทีเมื่อเจอข้อผิดพลาด', true);
  const existingWrap = h('span');
  let existing = null;
  let boxes = [];
  let srcDBs = [];
  let dstDBs = [];
  const only = o.objects ? new Set(o.objects.map((x) => (x.schema || '') + '.' + x.name + '.' + x.kind)) : null;

  const S = () => conn(srcConn.value);
  const D = () => conn(dstConn.value);
  const cross = () => S().driver !== D().driver;

  function drawExisting() {
    const prev = existing ? existing.value : 'drop';
    const opts = structure.input.checked
      ? [['drop', 'ลบตารางเดิมแล้วสร้างใหม่'], ['empty', 'คงโครงสร้างเดิม ล้างข้อมูลแล้วเติมใหม่'], ['append', 'คงของเดิม เติมข้อมูลต่อท้าย'], ['skip', 'ข้ามตารางนั้น']]
      : [['empty', 'ล้างข้อมูลเดิมแล้วเติมใหม่'], ['append', 'เติมข้อมูลต่อท้าย'], ['skip', 'ข้ามตารางนั้น']];
    existing = select(opts, opts.some(([v]) => v === prev) ? prev : opts[0][0]);
    clear(existingWrap);
    existingWrap.append(existing);
  }

  async function loadSrc() {
    srcDBs = [];
    try {
      srcDBs = await databasesOf(srcConn.value);
    } catch (e) {
      fail(e);
    }
    const want = srcConn.value === o.conn && o.db ? o.db : srcDB.value;
    clear(srcDB);
    for (const d of srcDBs) srcDB.append(h('option', { value: d }, d));
    if (srcDBs.includes(want)) srcDB.value = want;
    await loadObjects();
    suggestDst();
    drawHint();
  }

  async function loadDst() {
    dstDBs = [];
    try {
      dstDBs = await databasesOf(dstConn.value);
    } catch (e) {
      fail(e);
    }
    suggestDst();
    drawHint();
    drawList();
  }

  // Picks a sensible destination database: the same name when it exists,
  // otherwise a new one (name_copy on the same connection).
  function suggestDst() {
    const sqlite = D().driver === 'sqlite';
    // A tunnel pinned to one database cannot reach any other one.
    const pinned = live(dstConn.value) && live(dstConn.value).lockedDb;
    clear(dstDB);
    for (const d of dstDBs) dstDB.append(h('option', { value: d }, d));
    if (!sqlite && !pinned) dstDB.append(h('option', { value: NEW }, '＋ สร้างฐานข้อมูลใหม่…'));
    const same = dstConn.value === srcConn.value;
    const name = srcDB.value || '';
    if (pinned) dstDB.value = pinned;
    else if (sqlite) dstDB.value = 'main';
    else if (!same && dstDBs.includes(name)) dstDB.value = name;
    else {
      dstDB.value = NEW;
      let n = same ? name + '_copy' : name;
      for (let i = 2; dstDBs.includes(n); i++) n = name + '_copy' + i;
      newName.value = n;
    }
    drawDst();
  }

  function drawDst() {
    clear(dstExtra);
    if (dstDB.value === NEW) dstExtra.append(newName);
    if (defaultSchema[D().driver] && S().driver !== D().driver) {
      if (!schema.dataset.touched) schema.value = defaultSchema[D().driver];
      dstExtra.append(h('span.muted', 'schema'), schema);
    }
    drawHint();
  }

  function drawHint() {
    clear(hint);
    const s = S(), d = D();
    if (cross()) {
      hint.append(h('div.box.warn', { style: { fontSize: '12px' } },
        `ต่างชนิดฐานข้อมูล (${driverName[s.driver]} → ${driverName[d.driver]}): โอนได้เฉพาะตาราง ชนิดข้อมูลจะถูกแปลงให้ใกล้เคียงที่สุด ส่วนวิว โพรซีเยอร์ และทริกเกอร์จะถูกข้าม — กด “ตรวจสอบ” เพื่อดูรายละเอียดก่อนเริ่ม`));
    }
    if (d.via === 'http' || s.via === 'http') {
      hint.append(h('div.muted', { style: { fontSize: '12px' } }, 'ผ่าน PHP tunnel: ข้อมูลถูกส่งทีละชุด ใช้เวลานานกว่าการต่อตรง'));
    }
  }

  async function loadObjects() {
    boxes = [];
    clear(listEl);
    if (!srcDB.value) { listEl.append(h('div.li.muted', 'เลือกฐานข้อมูลต้นทาง')); return; }
    listEl.append(h('div.li.muted', 'กำลังโหลด…'));
    let list = tree.objectsOf(srcConn.value, srcDB.value);
    if (!list) list = await tree.loadObjects(srcConn.value, srcDB.value);
    clear(listEl);
    for (const x of (list || []).filter((x) => KIND_LABEL[x.kind])) {
      const key = (x.schema || '') + '.' + x.name + '.' + x.kind;
      const cb = h('input', { type: 'checkbox', checked: only ? only.has(key) : true });
      const row = h('label.li', cb, kindIco(x.kind), h('span.grow', displayName(x)), h('span.muted', { style: { fontSize: '11px' } }, KIND_LABEL[x.kind]));
      boxes.push({ cb, x, row });
      listEl.append(row);
    }
    if (!boxes.length) listEl.append(h('div.li.muted', 'ฐานข้อมูลนี้ว่าง'));
    drawList();
  }

  // Between engines only tables move; the rest is shown but cannot be picked.
  function drawList() {
    const x = cross();
    for (const b of boxes) {
      const off = x && b.x.kind !== 'table';
      b.cb.disabled = off;
      if (off) b.cb.checked = false;
      b.row.classList.toggle('muted', off);
      b.row.title = off ? 'ต่างชนิดฐานข้อมูล — โอนได้เฉพาะตาราง' : '';
    }
  }

  const all = (v) => boxes.forEach((b) => { if (!b.cb.disabled) b.cb.checked = v; });

  function request() {
    const chosen = boxes.filter((b) => b.cb.checked).map((b) => b.x);
    if (!srcDB.value) throw new Error('เลือกฐานข้อมูลต้นทางก่อน');
    if (!chosen.length) throw new Error('ยังไม่ได้เลือกตารางที่จะโอน');
    if (!structure.input.checked && !data.input.checked) throw new Error('เลือกโครงสร้างหรือข้อมูลอย่างน้อยหนึ่งอย่าง');
    const isNew = dstDB.value === NEW;
    const name = isNew ? newName.value.trim() : dstDB.value;
    if (!name) throw new Error('ใส่ชื่อฐานข้อมูลปลายทาง');
    if (isNew && dstDBs.includes(name)) throw new Error('มีฐานข้อมูลชื่อ ' + name + ' อยู่แล้ว — เลือกจากรายการแทน');
    const everything = chosen.length === boxes.filter((b) => !b.cb.disabled).length && !only;
    return {
      srcConn: srcConn.value, srcDb: srcDB.value, objects: everything ? [] : chosen,
      dstConn: dstConn.value, dstDb: name, dstSchema: schema.value.trim(), createDb: isNew,
      structure: structure.input.checked, data: data.input.checked, existing: existing.value, stopOnError: stop.input.checked,
    };
  }

  drawExisting();
  const m = modal({
    title: 'โอนข้อมูลไปยังการเชื่อมต่ออื่น', icon: 'transfer', wide: true,
    body: h('div.col',
      h('div.form',
        h('label', 'ต้นทาง'), h('div.row', { style: { gap: '6px' } }, srcConn, srcDB),
        h('label', 'ปลายทาง'), h('div.col', { style: { gap: '6px' } }, h('div.row', { style: { gap: '6px' } }, dstConn, dstDB), dstExtra)),
      h('div.row', h('b', 'เลือกสิ่งที่จะโอน'), h('span.grow'), h('button.btn', { on: { click: () => all(true) } }, 'เลือกทั้งหมด'), h('button.btn', { on: { click: () => all(false) } }, 'ไม่เลือกเลย')),
      listEl,
      h('div.form',
        h('label', 'โอน'), h('div.row', { style: { gap: '6px 16px', flexWrap: 'wrap' } }, structure, data),
        h('label', 'ถ้ามีตารางชื่อเดียวกัน'), existingWrap,
        h('span'), stop),
      hint),
    buttons: [
      { text: 'ยกเลิก' },
      {
        text: 'ตรวจสอบก่อนโอน…', cls: 'primary', primary: true,
        onClick: async () => {
          let req;
          try {
            req = request();
          } catch (e) {
            toast(e.message);
            return false;
          }
          const plan = await call('PlanTransfer', req);
          if (!(await review(req, plan))) return false;
          const id = await call('StartTransfer', req);
          watch(id);
          return true;
        },
      },
    ],
  });
  loadSrc();
  loadDst();
  return m.done;
}

function review(req, plan) {
  const s = conn(req.srcConn), d = conn(req.dstConn);
  const tables = plan.items.filter((it) => it.object.kind === 'table');
  const tb = h('tbody');
  for (const it of plan.items) {
    const [text, cls] = ACTION[it.action] || [it.action, ''];
    const nm = displayName(it.object);
    tb.append(h('tr',
      h('td', kindIco(it.object.kind), ' ', nm),
      h('td', h('span', { class: cls }, text)),
      h('td', { style: { textAlign: 'right', color: 'var(--text2)' } }, it.rows > 0 ? '≈ ' + fmtNum(it.rows) + ' แถว' : '')));
  }
  const prodGuard = d.env === 'prod' && plan.destructive > 0;
  const typed = h('input.inp', { placeholder: req.dstDb, spellcheck: false });
  const where = (c, db) => h('b', c.name + ' › ' + db);
  const body = h('div.col',
    h('div', 'จาก ', where(s, req.srcDb), ' ไปยัง ', where(d, req.dstDb), req.createDb ? h('span.muted', ' (สร้างฐานข้อมูลใหม่)') : null),
    h('div.muted', { style: { fontSize: '12px' } }, `${tables.length} ตาราง` + (plan.items.length > tables.length ? ` และอื่น ๆ ${plan.items.length - tables.length} รายการ` : '') + ' · ' +
      [req.structure ? 'โครงสร้าง' : '', req.data ? 'ข้อมูล' : ''].filter(Boolean).join(' + ')),
    plan.destructive ? h('div.box.err', `ของเดิมที่ปลายทางจะถูกลบหรือล้าง ${plan.destructive} รายการ (ดูคอลัมน์ “จะทำอะไร”)`) : null,
    h('div', { style: { maxHeight: '220px', overflow: 'auto', border: '1px solid var(--line)', borderRadius: '8px' } },
      h('table.dt', h('thead', h('tr', h('th', 'รายการ'), h('th', 'จะทำอะไร'), h('th', ''))), tb)),
    plan.notes && plan.notes.length ? h('div.box.warn', { style: { fontSize: '12px' } }, h('ul', { style: { margin: '0', paddingLeft: '18px' } }, plan.notes.map((n) => h('li', n)))) : null,
    plan.sql && plan.sql.length ? h('details', h('summary', `คำสั่ง SQL ที่จะสร้างโครงสร้าง (${plan.sql.length})`), h('pre.sql', { style: { maxHeight: '240px' } }, plan.sql.join(';\n\n') + ';')) : null,
    prodGuard ? h('div.col', { style: { gap: '4px' } }, h('div', 'ปลายทางเป็น ', h('b.err', 'PRODUCTION'), ' — พิมพ์ชื่อฐานข้อมูล ', h('b', req.dstDb), ' เพื่อยืนยัน'), typed) : null);
  const mm = modal({
    title: 'ตรวจสอบก่อนโอนข้อมูล', icon: 'transfer', wide: true, body,
    buttons: [
      { text: 'กลับไปแก้', value: false },
      {
        text: plan.destructive ? 'ลบของเดิมและเริ่มโอน' : 'เริ่มโอน', cls: plan.destructive ? 'danger' : 'primary', primary: !plan.destructive || prodGuard,
        onClick: () => {
          if (prodGuard && typed.value.trim() !== req.dstDb) {
            toast('พิมพ์ชื่อฐานข้อมูลให้ตรงก่อน');
            return false;
          }
          return true;
        },
      },
    ],
  });
  return mm.done.then((v) => v === true);
}
