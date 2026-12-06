// A table's rows: filter, sort, page, edit in place and save in one transaction.
import { h, fmtNum, fmtMs } from '../util.js';
import { icon } from '../icons.js';
import { call, copyText } from '../api.js';
import { toast, fail, confirmBox, menu, select } from '../ui.js';
import { Grid } from '../grid.js';
import { conn, setting, saveSetting, quoteIdent, quoteLit, qualified } from '../state.js';
import * as act from '../actions.js';

export function dataView(tab, o) {
  const c = conn(o.conn);
  const drv = c.driver;
  let where = '', order = [], limit = Number(setting('pageSize', 500)) || 500, offset = 0;
  let res = null, total = null, loading = false, hiddenIdx = -1, autoInc = new Set(), generated = new Set();
  let lastMs = 0;

  const grid = new Grid({
    sort: 'server',
    onSort: (ord) => guard(() => { order = ord; offset = 0; return load(); }),
    onChange: () => updateBar(),
    onSelect: () => tab.status(),
    readOnlyCol: (ci) => ci === hiddenIdx || generated.has(ci),
    skipOnCopy: (ci) => ci === hiddenIdx || autoInc.has(ci) || generated.has(ci),
    extraMenu: (g) => {
      const ci = g.activeColumn();
      if (ci < 0 || !res) return [];
      const col = res.columns[ci].name;
      const v = g.value(g.act.r, ci);
      const cond = v === null ? quoteIdent(drv, col) + ' IS NULL' : typeof v === 'object' ? null : quoteIdent(drv, col) + ' = ' + quoteLit(v);
      const ncond = v === null ? quoteIdent(drv, col) + ' IS NOT NULL' : typeof v === 'object' ? null : quoteIdent(drv, col) + ' <> ' + quoteLit(v);
      return [
        { label: 'คัดลอกเป็นคำสั่ง INSERT', icon: 'code', action: () => copyText(insertSQL(g)) },
        '-',
        cond ? { label: 'กรองเฉพาะค่านี้', icon: 'filter', action: () => setWhere(cond) } : null,
        ncond ? { label: 'กรองไม่เอาค่านี้', action: () => setWhere(ncond) } : null,
      ];
    },
  });

  // ---- toolbar ----
  const btn = (ic, text, title, fn, cls = '') => h('button.btn' + cls, { title, on: { click: fn } }, icon(ic), text);
  const bRefresh = btn('refresh', '', 'รีเฟรช (F5)', () => guard(() => load({ refresh: true, keepScroll: true })), '.icon');
  const bAdd = btn('plus', 'เพิ่มแถว', 'เพิ่มแถว (Insert)', () => grid.addRow());
  const bDel = btn('minus', 'ลบแถว', 'ลบแถวที่เลือก (Ctrl+Delete)', () => grid.deleteSelected());
  const bSave = btn('save', 'บันทึก', 'บันทึกการแก้ไขทั้งหมด (Ctrl+S)', () => save(), '.primary');
  const bUndo = btn('undo', 'ยกเลิก', 'ยกเลิกการแก้ไขทั้งหมด', () => discard());
  const whereInp = h('input.inp.where', { placeholder: "เงื่อนไข เช่น  id > 100 AND name LIKE '%สม%'  แล้วกด Enter", spellcheck: false, title: 'ส่วน WHERE ของคำสั่ง SELECT' });
  whereInp.addEventListener('keydown', (e) => {
    if (e.key === 'Enter') { e.preventDefault(); applyWhere(); }
    if (e.key === 'Escape' && whereInp.value) { e.preventDefault(); whereInp.value = ''; applyWhere(); }
  });
  const bFilter = btn('filter', '', 'กรอง (Enter)', () => applyWhere(), '.icon.line');
  const bClear = btn('x', '', 'ล้างเงื่อนไข', () => { whereInp.value = ''; applyWhere(); }, '.icon');
  const bExport = btn('download', 'ส่งออก', 'ส่งออกข้อมูลเป็น CSV / JSON / SQL / Excel', () => act.exportTable({ conn: o.conn, db: o.db, schema: o.schema, table: o.name, where }));
  const bDesign = o.kind === 'table' ? btn('design', 'ออกแบบ', 'ออกแบบโครงสร้างตาราง', () => act.openDesign(o)) : null;
  const toolbar = h('div.toolbar', bRefresh, h('span.sep'), bAdd, bDel, h('span.sep'), bSave, bUndo, h('span.sep'),
    h('span.muted', { style: { fontFamily: 'var(--mono)', fontSize: '12px' } }, 'WHERE'), whereInp, bFilter, bClear, h('span.sep'), bExport, bDesign);

  const note = h('div.note.hidden');

  // ---- info bar ----
  const bPrev = btn('prev', '', 'หน้าก่อน', () => guard(() => { offset = Math.max(0, offset - limit); return load(); }), '.icon');
  const bNext = btn('next', '', 'หน้าถัดไป', () => guard(() => { offset += limit; return load(); }), '.icon');
  const range = h('span');
  const totalEl = h('span');
  const sizeSel = select([['100', '100 แถว/หน้า'], ['500', '500 แถว/หน้า'], ['1000', '1,000 แถว/หน้า'], ['5000', '5,000 แถว/หน้า']], String(limit), (v) => guard(() => {
    limit = Number(v);
    offset = 0;
    saveSetting('pageSize', limit);
    return load();
  }));
  sizeSel.style.height = '22px';
  const changesEl = h('span');
  const sqlBtn = h('button.btn', { style: { height: '22px' }, title: 'คำสั่ง SQL ที่ใช้ดึงข้อมูลหน้านี้', on: {
    click: (e) => menu(e.clientX, e.clientY - 80, [
      { label: 'คัดลอก SQL', icon: 'copy', action: () => res && copyText(res.sql) },
      { label: 'เปิดในหน้าคิวรี', icon: 'query', action: () => res && act.newQuery({ conn: o.conn, db: o.db, sql: res.sql + ';\n' }) },
    ]),
  } }, icon('code'), 'SQL');
  const info = h('div.infobar', bPrev, range, bNext, totalEl, sizeSel, h('span.grow'), changesEl, sqlBtn);

  const el = h('div.pane', toolbar, note, grid.el, info);
  el.addEventListener('keydown', (e) => {
    const ctrl = e.ctrlKey || e.metaKey;
    if (ctrl && e.key.toLowerCase() === 's') { e.preventDefault(); save(); }
    else if (e.key === 'F5') { e.preventDefault(); guard(() => load({ refresh: true, keepScroll: true })); }
    else if (ctrl && e.key.toLowerCase() === 'f') { e.preventDefault(); whereInp.focus(); whereInp.select(); }
  });

  function showNote(text, kind) {
    note.className = 'note' + (kind ? ' ' + kind : '') + (text ? '' : ' hidden');
    note.textContent = text || '';
  }

  function setWhere(cond) {
    whereInp.value = cond;
    applyWhere();
  }

  function applyWhere() {
    guard(() => {
      where = whereInp.value.trim();
      offset = 0;
      total = null;
      return load();
    });
  }

  /** Runs fn only after the user saves or drops pending edits. */
  async function guard(fn) {
    grid.commitEdit();
    if (grid.hasChanges()) {
      const ok = await confirmBox({ title: 'มีการแก้ไขที่ยังไม่บันทึก', message: 'ทิ้งการแก้ไขแล้วโหลดข้อมูลใหม่?', okText: 'ทิ้งการแก้ไข', danger: true });
      if (!ok) return;
    }
    try {
      await fn();
    } catch (e) {
      fail(e);
    }
  }

  async function load(opt = {}) {
    if (loading) return;
    loading = true;
    bRefresh.disabled = true;
    el.style.cursor = 'progress';
    try {
      const r = await call('Browse', { conn: o.conn, db: o.db, schema: o.schema, table: o.name, where, order, limit, offset, refresh: !!opt.refresh });
      const same = res && res.columns.length === r.columns.length && res.columns.every((x, i) => x.name === r.columns[i].name);
      res = r;
      lastMs = r.ms;
      hiddenIdx = r.ident && r.ident.hidden ? r.columns.findIndex((x) => x.name === r.ident.hidden) : -1;
      const keyCols = r.ident && (r.ident.kind === 'pk') ? r.ident.columns.map((n) => r.columns.findIndex((x) => x.name === n)) : [];
      const t = r.table || { columns: [] };
      autoInc = new Set();
      generated = new Set();
      r.columns.forEach((col, i) => {
        const ci = t.columns.find((x) => x.name === col.name);
        if (ci && ci.autoIncrement) autoInc.add(i);
        if (ci && ci.generated) generated.add(i);
        if (ci && ci.type) col.type = ci.type;
      });
      grid.o.editable = r.editable;
      grid.setData({
        columns: r.columns, rows: r.rows, hidden: hiddenIdx >= 0 ? [hiddenIdx] : [], keyCols, order,
        keepScroll: !!opt.keepScroll, keepWidths: same,
        empty: where ? 'ไม่มีแถวที่ตรงกับเงื่อนไข' : 'ตารางนี้ยังไม่มีข้อมูล' + (r.editable ? ' — กด “เพิ่มแถว” เพื่อเริ่มกรอก' : ''),
      });
      if (!r.editable) showNote((o.kind === 'table' ? 'แก้ไขไม่ได้: ' : 'วิวนี้ดูได้อย่างเดียว') + (r.reason && o.kind === 'table' ? r.reason : ''), '');
      else if (r.reason) showNote(r.reason, '');
      else showNote('');
      if (opt.focus) grid.focus();
      updateBar();
      tab.status();
    } catch (e) {
      showNote(e.message, 'err');
      throw e;
    } finally {
      loading = false;
      bRefresh.disabled = false;
      el.style.cursor = '';
    }
  }

  function updateBar() {
    const n = res ? res.rows.length : 0;
    range.textContent = n ? `แถว ${fmtNum(offset + 1)}–${fmtNum(offset + n)}` : offset ? 'ไม่มีแถวในหน้านี้' : '';
    bPrev.disabled = offset === 0;
    bNext.disabled = !res || !res.more;
    totalEl.textContent = '';
    if (res) {
      if (total && total.n !== null && total.where === where) {
        totalEl.append('จากทั้งหมด ' + fmtNum(total.n) + ' แถว');
      } else {
        const approx = !where && res.table && res.table.rows > 0 ? '≈ ' + fmtNum(res.table.rows) + ' แถว ' : '';
        totalEl.append(approx, h('a', { href: '#', on: { click: (e) => { e.preventDefault(); count(); } } }, 'นับจำนวนจริง'));
      }
    }
    const editable = res && res.editable;
    const k = grid.counts();
    const dirty = k.u + k.i + k.d > 0;
    bAdd.disabled = !editable;
    bDel.disabled = !editable;
    bSave.disabled = !dirty;
    bUndo.disabled = !dirty;
    changesEl.textContent = dirty ? [k.u && 'แก้ ' + k.u, k.i && 'เพิ่ม ' + k.i, k.d && 'ลบ ' + k.d].filter(Boolean).join(' · ') + ' แถว (ยังไม่บันทึก)' : '';
    changesEl.className = dirty ? 'err' : '';
    tab.setDirty(dirty);
  }

  async function count() {
    totalEl.textContent = 'กำลังนับ…';
    try {
      const n = await call('CountRows', o.conn, o.db, o.schema, o.name, where);
      total = { n, where };
    } catch (e) {
      fail(e);
    }
    updateBar();
  }

  function keyOf(r) {
    const row = grid.rows[r];
    const id = res.ident;
    const key = {};
    if (id.kind === 'rowid' || id.kind === 'ctid') key[id.hidden] = row[hiddenIdx];
    else for (const n of id.columns || []) key[n] = row[res.columns.findIndex((x) => x.name === n)];
    return key;
  }

  function valuesOf(map) {
    const v = {};
    for (const [ci, val] of map) if (ci !== hiddenIdx && !generated.has(ci)) v[res.columns[ci].name] = val;
    return v;
  }

  async function save() {
    grid.commitEdit();
    const list = grid.changes();
    if (!list.length) {
      toast('ไม่มีการแก้ไขให้บันทึก');
      return;
    }
    const changes = list.map((x) => (x.op === 'insert' ? { op: 'insert', key: {}, values: valuesOf(x.values) } : x.op === 'update' ? { op: 'update', key: keyOf(x.r), values: valuesOf(x.values) } : { op: 'delete', key: keyOf(x.r), values: {} }));
    const req = { conn: o.conn, db: o.db, schema: o.schema, table: o.name, changes, preview: false };
    const dels = list.filter((x) => x.op === 'delete').length;
    try {
      if (dels || c.env === 'prod' || setting('previewSave', false)) {
        const p = await call('SaveChanges', { ...req, preview: true });
        const ok = await confirmBox({
          title: 'ยืนยันการบันทึก',
          message: (dels ? `จะลบ ${dels} แถว` : 'จะบันทึกการแก้ไข') + (c.env === 'prod' ? ' บนฐานข้อมูล Production' : '') + ' — ทั้งหมดรันในทรานแซกชันเดียว ถ้ามีรายการใดผิดพลาดจะไม่มีอะไรถูกเปลี่ยน',
          sql: p.sql.join(';\n') + ';',
          okText: 'บันทึก',
          danger: dels > 0 || c.env === 'prod',
        });
        if (!ok) return;
      }
      bSave.disabled = true;
      const r = await call('SaveChanges', req);
      if (r.error) {
        const bad = list[r.errorAt];
        if (bad) {
          grid.act = { r: bad.r, c: grid.act ? grid.act.c : 0 };
          grid.anchor = null;
          grid.rowMode = false;
          grid.ensureVisible(bad.r, grid.act.c);
          grid.selected();
        }
        showNote('บันทึกไม่สำเร็จ ไม่มีอะไรถูกเปลี่ยน: ' + r.error, 'err');
        toast('บันทึกไม่สำเร็จ: ' + r.error, 'err');
        updateBar();
        return;
      }
      toast(`บันทึกแล้ว ${r.applied} รายการ`, 'ok');
      grid.discard();
      if (total && total.n !== null) total = null;
      await load({ keepScroll: true });
    } catch (e) {
      fail(e);
      updateBar();
    }
  }

  async function discard() {
    grid.commitEdit();
    if (!grid.hasChanges()) return;
    if (await confirmBox({ title: 'ยกเลิกการแก้ไข', message: 'ทิ้งการแก้ไขที่ยังไม่บันทึกทั้งหมด?', okText: 'ทิ้งการแก้ไข', danger: true })) {
      grid.discard();
      showNote(res && res.reason ? res.reason : '');
    }
  }

  function insertSQL(g) {
    const rows = g.selectedRows();
    const cols = res.columns.map((x, i) => i).filter((i) => i !== hiddenIdx && !generated.has(i));
    const head = 'INSERT INTO ' + qualified(drv, o.schema, o.name) + ' (' + cols.map((i) => quoteIdent(drv, res.columns[i].name)).join(', ') + ') VALUES ';
    return rows.map((r) => head + '(' + cols.map((i) => {
      const v = g.value(r, i);
      return v === undefined ? 'DEFAULT' : v !== null && typeof v === 'object' ? 'NULL' : quoteLit(v);
    }).join(', ') + ');').join('\n');
  }

  load({ focus: true }).catch(() => {});

  return {
    el,
    async canClose() {
      grid.commitEdit();
      if (!grid.hasChanges()) return true;
      return confirmBox({ title: 'ปิดแท็บ', message: 'มีการแก้ไขที่ยังไม่บันทึก ปิดโดยไม่บันทึก?', okText: 'ปิดโดยไม่บันทึก', danger: true });
    },
    destroy() {
      grid.destroy();
    },
    status() {
      const out = [];
      if (grid.act && res && res.rows.length) {
        const s = grid.selection();
        const nr = s.r1 - s.r0 + 1, nc = s.c1 - s.c0 + 1;
        if (nr > 1 || nc > 1) out.push(grid.rowMode ? `เลือก ${fmtNum(nr)} แถว` : `เลือก ${fmtNum(nr)}×${nc}`);
        else out.push(res.columns[grid.cols[grid.act.c]].name);
      }
      if (res) out.push(fmtNum(res.rows.length) + ' แถว', fmtMs(lastMs));
      return out;
    },
  };
}
