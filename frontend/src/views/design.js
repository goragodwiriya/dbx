// Table designer: columns, indexes, foreign keys and the DDL. Saving shows
// the exact ALTER/CREATE statements before anything runs.
import { h, clear, uid, driverName } from '../util.js';
import { icon } from '../icons.js';
import { call, copyText } from '../api.js';
import { toast, fail, confirmBox, reviewPlan, select, modal } from '../ui.js';
import { conn, quoteIdent, qualified, defaultSchema } from '../state.js';
import * as tree from '../tree.js';
import * as act from '../actions.js';

const defaultID = {
  mysql: { type: 'int', autoIncrement: true },
  postgres: { type: 'integer', autoIncrement: true },
  sqlite: { type: 'INTEGER', autoIncrement: false },
  mssql: { type: 'int', autoIncrement: true },
};

export function designView(tab, o) {
  const c = conn(o.conn);
  const drv = c.driver;
  let isNew = !!o.isNew;
  let origName = o.name || '';
  let meta = { types: [], canReorder: true };
  let info = null; // TableInfo as loaded
  let model = null;
  let snapshot = '';
  let cur = 0;
  let sub = 'cols';
  const listID = 'types-' + uid();

  const btn = (ic, text, title, fn, cls = '') => h('button.btn' + cls, { title, on: { click: fn } }, icon(ic), text);
  const bSave = btn('save', isNew ? 'สร้างตาราง' : 'บันทึก', 'ตรวจคำสั่งแล้วบันทึก (Ctrl+S)', () => save(), '.primary');
  const bSQL = btn('code', 'ดู SQL', 'ดูคำสั่งที่จะรันโดยยังไม่บันทึก', () => save(true));
  const bRevert = btn('undo', 'ยกเลิกการแก้ไข', 'กลับไปเป็นโครงสร้างตามฐานข้อมูล', () => revert());
  const bRefresh = btn('refresh', '', 'โหลดโครงสร้างใหม่', () => revert(true), '.icon');
  const bOpen = btn('table', 'เปิดข้อมูล', 'เปิดข้อมูลในตารางนี้', () => act.openData({ conn: o.conn, db: o.db, schema: o.schema, name: origName, kind: 'table' }));
  const toolbar = h('div.toolbar', bSave, bSQL, bRevert, bRefresh, h('span.grow'), bOpen);

  const head = h('div.dhead');
  const stabs = h('div.stabs');
  const body = h('div.design');
  const datalist = h('datalist', { id: listID });
  const el = h('div.pane', toolbar, head, stabs, body, datalist);
  el.addEventListener('keydown', (e) => {
    if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 's') {
      e.preventDefault();
      if (document.activeElement && document.activeElement.blur) document.activeElement.dispatchEvent(new Event('change'));
      save();
    }
  });

  function toModel(t) {
    return {
      name: t.name,
      schema: t.schema || o.schema || '',
      comment: t.comment || '',
      engine: t.engine || '',
      collation: t.collation || '',
      columns: t.columns.map((x) => ({ ...x, origName: x.name })),
      indexes: (t.indexes || []).filter((x) => !x.primary).map((x) => ({ ...x, origName: x.name })),
    };
  }

  function newModel() {
    const id = defaultID[drv];
    return {
      name: '',
      schema: o.schema || defaultSchema[drv] || '',
      comment: '',
      engine: meta.defaultEngine || '',
      collation: '',
      columns: [{ name: 'id', type: id.type, nullable: false, default: null, autoIncrement: id.autoIncrement, comment: '', pk: true, origName: '' }],
      indexes: [],
    };
  }

  const json = () => JSON.stringify(model);
  function touch() {
    tab.setDirty(!isNew ? json() !== snapshot : true);
  }

  async function load(refresh) {
    try {
      const [m, t] = await Promise.all([
        call('DesignMeta', o.conn).catch(() => meta),
        isNew ? null : call('TableInfo', o.conn, o.db, o.schema, origName),
      ]);
      meta = m || meta;
      clear(datalist);
      for (const ty of meta.types || []) datalist.append(h('option', { value: ty }));
      info = t;
      model = isNew ? newModel() : toModel(t);
      snapshot = isNew ? '' : json();
      if (!refresh) cur = 0;
      render();
      touch();
    } catch (e) {
      clear(body);
      body.append(h('div.note.err', e.message));
    }
  }

  async function revert(force) {
    if (!force && json() !== snapshot && !(await confirmBox({ title: 'ยกเลิกการแก้ไข', message: 'ทิ้งการแก้ไขโครงสร้างที่ยังไม่บันทึก?', okText: 'ทิ้งการแก้ไข', danger: true }))) return;
    if (isNew) {
      model = newModel();
      render();
      touch();
      return;
    }
    load(true);
  }

  // ---- drawing ----

  function render() {
    renderHead();
    renderTabs();
    renderBody();
    bOpen.classList.toggle('hidden', isNew);
    bRevert.disabled = false;
    bSave.lastChild.textContent = isNew ? 'สร้างตาราง' : 'บันทึก';
  }

  function inp(value, onChange, extra = {}) {
    const i = h('input.inp', { value: value === null || value === undefined ? '' : value, spellcheck: false, ...extra });
    i.addEventListener('input', () => { onChange(i.value); touch(); });
    return i;
  }

  function renderHead() {
    clear(head);
    const name = inp(model.name, (v) => { model.name = v; }, { placeholder: 'ชื่อตาราง', autofocus: isNew });
    head.append(h('label', 'ชื่อตาราง'), name);
    if (drv !== 'sqlite') head.append(h('label', 'หมายเหตุ'), inp(model.comment, (v) => { model.comment = v; }, { placeholder: 'คำอธิบายตาราง (ไม่บังคับ)' }));
    else head.append(h('span'), h('span'));
    if (drv === 'mysql') {
      const eng = select(['', ...(meta.engines || [])].map((x) => [x, x || 'ค่าเริ่มต้น' + (meta.defaultEngine ? ' (' + meta.defaultEngine + ')' : '')]), model.engine || '', (v) => { model.engine = v; touch(); });
      const colls = [];
      for (const cs of meta.charsets || []) for (const x of cs.collations || []) colls.push(x);
      const coll = select(['', ...colls].map((x) => [x, x || 'ค่าเริ่มต้นของฐานข้อมูล']), model.collation || '', (v) => { model.collation = v; touch(); });
      if (model.collation && !colls.includes(model.collation)) coll.append(h('option', { value: model.collation }, model.collation));
      coll.value = model.collation || '';
      head.append(h('label', 'Engine'), eng, h('label', 'Collation'), coll);
    } else if (defaultSchema[drv]) {
      head.append(h('label', 'Schema'), h('span', model.schema || defaultSchema[drv]), h('span'), h('span'));
    }
    if (isNew) setTimeout(() => name.focus(), 0);
  }

  function renderTabs() {
    clear(stabs);
    const tabs = [['cols', 'คอลัมน์ (' + model.columns.length + ')'], ['idx', 'ดัชนี (' + model.indexes.length + ')']];
    if (!isNew) tabs.push(['fk', 'Foreign key (' + ((info && info.fks) || []).length + ')'], ['ddl', 'DDL']);
    for (const [k, label] of tabs) {
      const t = h('div.stab' + (sub === k ? '.on' : ''), label);
      t.onclick = () => { sub = k; renderTabs(); renderBody(); };
      stabs.append(t);
    }
  }

  function renderBody() {
    clear(body);
    if (sub === 'cols') renderCols();
    else if (sub === 'idx') renderIdx();
    else if (sub === 'fk') renderFK();
    else renderDDL();
  }

  function changed(col) {
    if (!col.origName || !info) return false;
    const old = info.columns.find((x) => x.name === col.origName);
    if (!old) return false;
    return ['name', 'type', 'nullable', 'default', 'autoIncrement', 'comment', 'pk'].some((k) => (old[k] ?? null) !== (col[k] ?? null));
  }

  function renderCols() {
    const canMove = isNew || meta.canReorder;
    const bar = h('div.toolbar',
      h('button.btn', { on: { click: () => addCol(model.columns.length) } }, icon('plus'), 'เพิ่มคอลัมน์'),
      h('button.btn', { on: { click: () => addCol(cur + 1) }, title: 'แทรกคอลัมน์ใหม่ใต้คอลัมน์ที่เลือก' }, icon('plus'), 'แทรก'),
      h('button.btn', { on: { click: () => delCol(cur) }, disabled: !model.columns.length }, icon('trash'), 'ลบคอลัมน์'),
      h('span.sep'),
      h('button.btn.icon', { title: 'เลื่อนขึ้น', disabled: !canMove || cur <= 0, on: { click: () => move(-1) } }, icon('up')),
      h('button.btn.icon', { title: 'เลื่อนลง', disabled: !canMove || cur >= model.columns.length - 1, on: { click: () => move(1) } }, icon('down')),
      !canMove ? h('span.muted', { style: { fontSize: '12px' } }, (driverName[drv] || drv) + ' ย้ายลำดับคอลัมน์ไม่ได้ (คอลัมน์ใหม่จะต่อท้าย)') : null);
    const hasComment = drv !== 'sqlite';
    const table = h('table.dt', h('thead', h('tr',
      h('th', { style: { width: '28px' } }, '#'),
      h('th', 'ชื่อ'), h('th', 'ชนิดข้อมูล'),
      h('th.c', { title: 'ยอมให้เป็น NULL (ว่าง)' }, 'NULL ได้'),
      h('th.c', { title: 'คีย์หลัก (Primary key)' }, 'คีย์หลัก'),
      h('th.c', { title: 'ตัวเลขเพิ่มเองอัตโนมัติ' }, 'เพิ่มอัตโนมัติ'),
      h('th', { title: "ค่าเริ่มต้น เช่น 0, 'ข้อความ', CURRENT_TIMESTAMP — เว้นว่าง = ไม่มี" }, 'ค่าเริ่มต้น'),
      hasComment ? h('th', 'หมายเหตุ') : null,
      h('th', { style: { width: '34px' } }))));
    const tb = h('tbody');
    model.columns.forEach((col, i) => {
      const tr = h('tr' + (i === cur ? '.cur' : '') + (!col.origName ? '.newc' : changed(col) ? '.modc' : ''));
      tr.addEventListener('focusin', () => {
        if (cur === i) return;
        cur = i;
        for (const r of tb.children) r.classList.remove('cur');
        tr.classList.add('cur');
        const [up, down] = bar.querySelectorAll('.btn.icon');
        up.disabled = !canMove || cur <= 0;
        down.disabled = !canMove || cur >= model.columns.length - 1;
      });
      const mark = () => { tr.classList.toggle('modc', !!col.origName && changed(col)); };
      const cb = (k, title) => {
        const x = h('input', { type: 'checkbox', checked: !!col[k], title });
        x.onchange = () => {
          col[k] = x.checked;
          if (k === 'pk' && x.checked) { col.nullable = false; renderBody(); }
          if (k === 'autoIncrement' && x.checked && !col.pk && drv !== 'postgres') { col.pk = true; col.nullable = false; renderBody(); }
          mark();
          touch();
        };
        return h('td.c', x);
      };
      const name = inp(col.name, (v) => { col.name = v; mark(); }, { placeholder: 'ชื่อคอลัมน์' });
      const type = inp(col.type, (v) => { col.type = v; mark(); }, { list: listID, placeholder: 'เช่น varchar(255)' });
      const def = inp(col.default, (v) => { col.default = v === '' ? null : v; mark(); }, { placeholder: col.generated ? 'คำนวณ' : 'ไม่มี', disabled: !!col.generated, title: col.generated ? 'คอลัมน์คำนวณ: ' + col.generated : "ตัวเลขใส่ได้เลย ข้อความใส่ในเครื่องหมาย ' ' หรือนิพจน์ เช่น CURRENT_TIMESTAMP" });
      const tds = [
        h('td.gen', String(i + 1)),
        h('td', name),
        h('td', type),
        cb('nullable', 'ยอมให้เป็น NULL'),
        cb('pk', 'คีย์หลัก'),
        cb('autoIncrement', 'เพิ่มค่าอัตโนมัติ'),
        h('td', def),
        hasComment ? h('td', inp(col.comment, (v) => { col.comment = v; mark(); }, { placeholder: '' })) : null,
        h('td.c', h('button.btn.icon', { title: 'ลบคอลัมน์', on: { click: () => delCol(i) } }, icon('x'))),
      ];
      tr.append(...tds.filter(Boolean));
      tb.append(tr);
    });
    table.append(tb);
    body.append(bar, table);
    if (drv === 'sqlite' && !isNew) body.append(h('div.muted', { style: { padding: '10px 14px', fontSize: '12px' } }, 'SQLite: การเปลี่ยนชนิดหรือลบคอลัมน์จะสร้างตารางใหม่แล้วย้ายข้อมูลให้อัตโนมัติ (ข้อมูลเดิมไม่หาย)'));
  }

  function addCol(at) {
    at = Math.max(0, Math.min(at, model.columns.length));
    model.columns.splice(at, 0, { name: '', type: drv === 'mssql' ? 'nvarchar(255)' : drv === 'sqlite' ? 'TEXT' : 'varchar(255)', nullable: true, default: null, autoIncrement: false, comment: '', pk: false, origName: '' });
    cur = at;
    renderTabs();
    renderBody();
    touch();
    const rows = body.querySelectorAll('tbody tr');
    if (rows[at]) rows[at].querySelector('input').focus();
  }

  function delCol(i) {
    if (i < 0 || i >= model.columns.length) return;
    model.columns.splice(i, 1);
    cur = Math.min(cur, model.columns.length - 1);
    renderTabs();
    renderBody();
    touch();
  }

  function move(d) {
    const j = cur + d;
    if (j < 0 || j >= model.columns.length) return;
    const [x] = model.columns.splice(cur, 1);
    model.columns.splice(j, 0, x);
    cur = j;
    renderBody();
    touch();
  }

  function renderIdx() {
    const bar = h('div.toolbar',
      h('button.btn', { on: { click: () => { model.indexes.push({ name: '', columns: [], unique: false, primary: false, kind: '', origName: '' }); renderTabs(); renderBody(); touch(); } } }, icon('plus'), 'เพิ่มดัชนี'),
      h('span.muted', { style: { fontSize: '12px' } }, 'ดัชนีช่วยให้ค้นหาเร็วขึ้น — คีย์หลักกำหนดที่แท็บคอลัมน์'));
    const kinds = drv === 'mysql' ? [['', 'ปกติ'], ['FULLTEXT', 'FULLTEXT'], ['SPATIAL', 'SPATIAL']] : null;
    const table = h('table.dt', h('thead', h('tr', h('th', 'ชื่อดัชนี'), h('th', 'คอลัมน์ (คั่นด้วย ,)'), h('th.c', 'ห้ามซ้ำ'), kinds ? h('th', 'ชนิด') : null, h('th', { style: { width: '34px' } }))));
    const tb = h('tbody');
    const names = model.columns.map((x) => x.name).filter(Boolean);
    model.indexes.forEach((ix, i) => {
      const cols = inp((ix.columns || []).join(', '), (v) => { ix.columns = v.split(',').map((s) => s.trim()).filter(Boolean); ix.lengths = undefined; }, { placeholder: names.slice(0, 2).join(', '), list: listID + '-c' });
      const uq = h('input', { type: 'checkbox', checked: !!ix.unique });
      uq.onchange = () => { ix.unique = uq.checked; touch(); };
      const kind = kinds ? select(kinds, (ix.kind || '').toUpperCase() === 'BTREE' ? '' : (ix.kind || '').toUpperCase(), (v) => { ix.kind = v; touch(); }) : null;
      tb.append(h('tr' + (!ix.origName ? '.newc' : ''),
        h('td', inp(ix.name, (v) => { ix.name = v; }, { placeholder: 'ตั้งชื่อให้อัตโนมัติถ้าเว้นว่าง' })),
        h('td', cols),
        h('td.c', uq),
        kinds ? h('td', kind) : null,
        h('td.c', h('button.btn.icon', { title: 'ลบดัชนี', on: { click: () => { model.indexes.splice(i, 1); renderTabs(); renderBody(); touch(); } } }, icon('x')))));
    });
    const dl = h('datalist', { id: listID + '-c' }, names.map((n) => h('option', { value: n })));
    table.append(tb);
    body.append(bar, table, dl);
    if (!model.indexes.length) body.append(h('div.muted', { style: { padding: '14px' } }, 'ยังไม่มีดัชนี'));
  }

  function renderFK() {
    const fks = (info && info.fks) || [];
    const q = (n) => quoteIdent(drv, n);
    const tpl = 'ALTER TABLE ' + qualified(drv, o.schema, origName) + '\n  ADD CONSTRAINT ' + q('fk_' + origName + '_col') + '\n  FOREIGN KEY (' + q('col') + ') REFERENCES ' + q('other_table') + ' (' + q('id') + ')\n  ON DELETE ' + (drv === 'mssql' ? 'NO ACTION' : 'RESTRICT') + ' ON UPDATE CASCADE;\n';
    const bar = h('div.toolbar',
      drv !== 'sqlite' ? h('button.btn', { on: { click: () => act.newQuery({ conn: o.conn, db: o.db, sql: tpl, title: 'FK ' + origName }) } }, icon('plus'), 'เพิ่ม foreign key (เขียน SQL)') : null,
      h('span.muted', { style: { fontSize: '12px' } }, drv === 'sqlite' ? 'SQLite กำหนด foreign key ได้ตอนสร้างตารางเท่านั้น' : 'foreign key ตรวจว่าค่าในคอลัมน์มีอยู่จริงในตารางที่อ้างถึง'));
    const table = h('table.dt', h('thead', h('tr', h('th', 'ชื่อ'), h('th', 'คอลัมน์'), h('th', 'อ้างถึง'), h('th', 'เมื่อลบ'), h('th', 'เมื่อแก้'), h('th', { style: { width: '34px' } }))));
    const tb = h('tbody');
    for (const fk of fks) {
      const drop = drv === 'sqlite' ? null : h('button.btn.icon', {
        title: 'ลบ foreign key นี้',
        on: {
          click: async () => {
            const sql = drv === 'mysql' ? 'ALTER TABLE ' + qualified(drv, o.schema, origName) + ' DROP FOREIGN KEY ' + q(fk.name) : 'ALTER TABLE ' + qualified(drv, o.schema, origName) + ' DROP CONSTRAINT ' + q(fk.name);
            if (await reviewPlan({ conn: o.conn, db: o.db, plan: { body: [sql], tx: false }, title: 'ลบ foreign key', okText: 'ลบ', danger: true })) load(true);
          },
        },
      }, icon('x'));
      tb.append(h('tr',
        h('td', fk.name),
        h('td', fk.columns.join(', ')),
        h('td', (fk.refSchema && fk.refSchema !== o.schema ? fk.refSchema + '.' : '') + fk.refTable + ' (' + fk.refColumns.join(', ') + ')'),
        h('td', fk.onDelete || ''),
        h('td', fk.onUpdate || ''),
        h('td.c', drop)));
    }
    table.append(tb);
    body.append(bar, table);
    if (!fks.length) body.append(h('div.muted', { style: { padding: '14px' } }, 'ไม่มี foreign key'));
  }

  async function renderDDL() {
    const pre = h('pre.ddl', 'กำลังโหลด…');
    const bar = h('div.toolbar', h('button.btn', { on: { click: () => copyText(pre.textContent).then(() => toast('คัดลอกแล้ว')) } }, icon('copy'), 'คัดลอก'));
    body.append(bar, pre);
    try {
      pre.textContent = await call('DDL', o.conn, o.db, { kind: 'table', name: origName, schema: o.schema || '' });
    } catch (e) {
      pre.textContent = e.message;
    }
  }

  // ---- saving ----

  function check() {
    if (!model.name.trim()) return 'กรุณาตั้งชื่อตาราง';
    if (!model.columns.length) return 'ตารางต้องมีอย่างน้อย 1 คอลัมน์';
    const seen = new Set();
    for (const col of model.columns) {
      if (!col.name.trim()) return 'มีคอลัมน์ที่ยังไม่ได้ตั้งชื่อ';
      if (!col.type.trim()) return 'กรุณาระบุชนิดข้อมูลของคอลัมน์ ' + col.name;
      const k = col.name.trim().toLowerCase();
      if (seen.has(k)) return 'ชื่อคอลัมน์ซ้ำ: ' + col.name;
      seen.add(k);
    }
    for (const ix of model.indexes) {
      if (!ix.columns || !ix.columns.length) return 'ดัชนี ' + (ix.name || 'ใหม่') + ' ยังไม่ได้เลือกคอลัมน์';
      for (const n of ix.columns) if (!seen.has(n.toLowerCase())) return 'ดัชนี ' + (ix.name || 'ใหม่') + ' อ้างคอลัมน์ที่ไม่มี: ' + n;
    }
    return '';
  }

  function design() {
    const d = JSON.parse(json());
    d.name = d.name.trim();
    for (const col of d.columns) {
      col.name = col.name.trim();
      col.type = col.type.trim();
    }
    for (const ix of d.indexes) {
      if (!ix.name) ix.name = (ix.unique ? 'uq_' : 'idx_') + d.name + '_' + ix.columns.join('_');
      ix.columns = ix.columns.map((n) => model.columns.find((x) => x.name.trim().toLowerCase() === n.toLowerCase()).name.trim());
    }
    return d;
  }

  async function save(previewOnly) {
    const err = check();
    if (err) {
      toast(err, 'err');
      return;
    }
    const d = design();
    try {
      const p = isNew ? await call('PlanCreate', o.conn, o.db, d) : await call('PlanAlter', o.conn, o.db, o.schema || '', origName, d);
      if (previewOnly) {
        const text = [...(p.pre || []), ...(p.body || []), ...(p.post || [])].map((s) => s + ';').join('\n\n') || '-- ไม่มีอะไรเปลี่ยน';
        modal({ title: 'คำสั่ง SQL', icon: 'code', wide: true, body: h('div.col', p.note ? h('div.box.warn', p.note) : null, h('pre.sql', text)), buttons: [{ text: 'คัดลอก', icon: 'copy', close: false, onClick: async () => { await copyText(text); toast('คัดลอกแล้ว'); return false; } }, { text: 'ปิด', cls: 'primary', primary: true }] });
        return;
      }
      if (c.readOnly) return toast('การเชื่อมต่อนี้ตั้งเป็นอ่านอย่างเดียว', 'err');
      const ok = await reviewPlan({ conn: o.conn, db: o.db, plan: p, title: isNew ? 'สร้างตาราง ' + d.name : 'แก้ไขโครงสร้าง ' + origName, okText: isNew ? 'สร้างตาราง' : 'บันทึก' });
      if (!ok) return;
      toast(isNew ? 'สร้างตาราง ' + d.name + ' แล้ว' : 'บันทึกโครงสร้างแล้ว', 'ok');
      isNew = false;
      origName = d.name;
      o.name = d.name;
      tab.setTitle('ออกแบบ ' + (o.schema && o.schema !== 'public' ? o.schema + '.' : '') + d.name);
      tree.loadObjects(o.conn, o.db, true);
      await load(true);
    } catch (e) {
      fail(e);
    }
  }

  load();

  return {
    el,
    async canClose() {
      if (!model || (!isNew && json() === snapshot) || (isNew && !model.name && model.columns.length <= 1)) return true;
      return confirmBox({ title: 'ปิดแท็บ', message: 'โครงสร้างที่แก้ไว้ยังไม่ได้บันทึก ปิดโดยไม่บันทึก?', okText: 'ปิดโดยไม่บันทึก', danger: true });
    },
    status() {
      return model ? [model.columns.length + ' คอลัมน์'] : [];
    },
  };
}
