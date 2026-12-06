// Export a table or query, back up (dump) a database, import SQL or CSV.
import { h, clear } from '../util.js';
import { icon, kindIco } from '../icons.js';
import { call } from '../api.js';
import { modal, seg, chk, select, toast, fail } from '../ui.js';
import { conn } from '../state.js';
import * as tree from '../tree.js';
import { watch } from './jobs.js';

const stamp = () => {
  const d = new Date();
  const p = (n) => String(n).padStart(2, '0');
  return `${d.getFullYear()}${p(d.getMonth() + 1)}${p(d.getDate())}-${p(d.getHours())}${p(d.getMinutes())}`;
};
const safe = (s) => (s || 'export').replace(/[^\p{L}\p{N}_.-]+/gu, '_');

function pathField(pick) {
  const inp = h('input.inp.mono.grow', { placeholder: 'ยังไม่ได้เลือก', spellcheck: false });
  const b = h('button.btn.line', { type: 'button', on: { click: async () => { try { const p = await pick(); if (p) inp.value = p; } catch (e) { fail(e); } } } }, icon('open'), 'เลือก…');
  const el = h('div.row', inp, b);
  el.input = inp;
  return el;
}

// ---- export ----

export function exportDialog(o) {
  const fmts = { csv: 'csv', tsv: 'tsv', json: 'json', sql: 'sql', html: 'html' };
  let format = 'csv';
  const base = o.sql ? 'query-' + stamp() : safe(o.table);
  const where = h('input.inp.mono', { value: o.where || '', placeholder: 'ไม่บังคับ เช่น created_at >= \'2025-01-01\'', spellcheck: false });
  const bom = chk('ใส่ BOM เพื่อให้ Excel แสดงภาษาไทยถูกต้อง', true);
  const path = pathField(() => call('PickSavePath', 'บันทึกไฟล์ส่งออก', base + '.' + fmts[format], [{ name: format.toUpperCase(), pattern: '*.' + fmts[format] }]));
  const fixExt = () => {
    const v = path.input.value;
    if (v) path.input.value = v.replace(/\.(csv|tsv|json|sql|html)$/i, '') + '.' + fmts[format];
    bom.classList.toggle('hidden', !(format === 'csv' || format === 'tsv'));
  };
  const form = h('div.form',
    h('label', 'ข้อมูลจาก'), o.sql ? h('pre.sql', { style: { maxHeight: '120px' } }, o.sql) : h('span', h('b', (o.schema && o.schema !== 'public' ? o.schema + '.' : '') + o.table), h('span.muted', ' ใน ' + o.db)),
    o.sql ? null : h('label', 'WHERE'), o.sql ? null : where,
    h('label', 'รูปแบบ'), seg([['csv', 'CSV'], ['tsv', 'TSV'], ['json', 'JSON'], ['sql', 'SQL INSERT'], ['html', 'HTML']], format, (v) => { format = v; fixExt(); }),
    h('span'), bom,
    h('label', 'บันทึกที่'), path);
  const m = modal({
    title: 'ส่งออกข้อมูล', icon: 'download', wide: true, body: form,
    buttons: [
      { text: 'ยกเลิก' },
      {
        text: 'ส่งออก', cls: 'primary', primary: true,
        onClick: async () => {
          if (!path.input.value) {
            const p = await call('PickSavePath', 'บันทึกไฟล์ส่งออก', base + '.' + fmts[format], [{ name: format.toUpperCase(), pattern: '*.' + fmts[format] }]);
            if (!p) return false;
            path.input.value = p;
          }
          const id = await call('StartExport', { conn: o.conn, db: o.db || '', schema: o.schema || '', table: o.sql ? '' : o.table, sql: o.sql || '', where: o.sql ? '' : where.value.trim(), format, path: path.input.value, bom: bom.input.checked && (format === 'csv' || format === 'tsv') });
          watch(id);
          return true;
        },
      },
    ],
  });
  return m.done;
}

// ---- dump ----

const KIND_LABEL = { table: 'ตาราง', view: 'วิว', matview: 'materialized view', function: 'ฟังก์ชัน', procedure: 'โพรซีเยอร์', trigger: 'ทริกเกอร์', event: 'อีเวนต์', sequence: 'ซีเควนซ์' };

export async function dumpDialog(o) {
  const c = conn(o.conn);
  let list = tree.objectsOf(o.conn, o.db);
  if (!list) {
    try {
      list = await tree.loadObjects(o.conn, o.db);
    } catch (e) {
      fail(e);
      return;
    }
  }
  list = (list || []).filter((x) => x.kind !== 'schema');
  const only = o.objects ? new Set(o.objects.map((x) => (x.schema || '') + '.' + x.name + '.' + x.kind)) : null;
  const boxes = [];
  const listEl = h('div.list', { style: { maxHeight: '260px' } });
  for (const x of list) {
    const cb = h('input', { type: 'checkbox', checked: !only || only.has((x.schema || '') + '.' + x.name + '.' + x.kind) });
    boxes.push([cb, x]);
    listEl.append(h('label.li', cb, kindIco(x.kind), h('span.grow', (x.schema && x.schema !== 'public' ? x.schema + '.' : '') + x.name), h('span.muted', { style: { fontSize: '11px' } }, KIND_LABEL[x.kind] || x.kind)));
  }
  if (!list.length) listEl.append(h('div.li.muted', 'ฐานข้อมูลนี้ว่าง'));
  const all = (v) => boxes.forEach(([cb]) => { cb.checked = v; });
  const structure = chk('โครงสร้าง (CREATE)', true);
  const data = chk('ข้อมูล (INSERT)', true);
  const drop = chk('ใส่ DROP … IF EXISTS ก่อนสร้าง', true);
  const gz = chk('บีบอัดเป็น .sql.gz', false, () => fixExt());
  const name = () => safe((o.objects && o.objects.length === 1 ? o.objects[0].name : o.db)) + '-' + stamp() + (gz.input.checked ? '.sql.gz' : '.sql');
  const path = pathField(() => call('PickSavePath', 'บันทึกไฟล์สำรอง', name(), [{ name: 'SQL', pattern: '*.sql;*.sql.gz' }]));
  function fixExt() {
    const v = path.input.value;
    if (v) path.input.value = v.replace(/\.sql(\.gz)?$/i, '') + (gz.input.checked ? '.sql.gz' : '.sql');
  }
  const m = modal({
    title: 'สำรองฐานข้อมูล ' + o.db, icon: 'archive', wide: true,
    body: h('div.col',
      h('div.row', h('b', 'เลือกสิ่งที่จะสำรอง'), h('span.grow'), h('button.btn', { on: { click: () => all(true) } }, 'เลือกทั้งหมด'), h('button.btn', { on: { click: () => all(false) } }, 'ไม่เลือกเลย')),
      listEl,
      h('div.row', { style: { flexWrap: 'wrap', gap: '6px 16px' } }, structure, data, drop, gz),
      h('div.form', { style: { gridTemplateColumns: '80px 1fr' } }, h('label', 'บันทึกที่'), path),
      c.via === 'http' ? h('div.muted', { style: { fontSize: '12px' } }, 'ผ่าน PHP tunnel: ข้อมูลจะถูกดึงทีละส่วน ใช้เวลานานกว่าการต่อตรง') : null),
    buttons: [
      { text: 'ยกเลิก' },
      {
        text: 'เริ่มสำรอง', cls: 'primary', primary: true,
        onClick: async () => {
          const chosen = boxes.filter(([cb]) => cb.checked).map(([, x]) => x);
          if (!chosen.length) { toast('ยังไม่ได้เลือกอะไรเลย'); return false; }
          if (!structure.input.checked && !data.input.checked) { toast('เลือกโครงสร้างหรือข้อมูลอย่างน้อยหนึ่งอย่าง'); return false; }
          if (!path.input.value) {
            const p = await call('PickSavePath', 'บันทึกไฟล์สำรอง', name(), [{ name: 'SQL', pattern: '*.sql;*.sql.gz' }]);
            if (!p) return false;
            path.input.value = p;
          }
          const id = await call('StartDump', { conn: o.conn, db: o.db, objects: chosen.length === boxes.length ? [] : chosen, structure: structure.input.checked, data: data.input.checked, drop: drop.input.checked, path: path.input.value });
          watch(id);
          return true;
        },
      },
    ],
  });
  return m.done;
}

// ---- import ----

export async function importDialog(o) {
  const c = conn(o.conn);
  let format = o.format || 'sql';
  let preview = null;
  let tableInfo = null;
  let mapping = [];
  let list = tree.objectsOf(o.conn, o.db) || (await tree.loadObjects(o.conn, o.db).catch(() => [])) || [];
  const tables = list.filter((x) => x.kind === 'table');
  const tKey = (x) => (x.schema || '') + '\u0001' + x.name;
  const tableSel = select([['', '— เลือกตาราง —'], ...tables.map((x) => [tKey(x), (x.schema && x.schema !== 'public' ? x.schema + '.' : '') + x.name])], o.table ? (o.schema || (c.driver === 'postgres' ? 'public' : '')) + '\u0001' + o.table : '', () => loadTable());
  const path = pathField(async () => {
    const p = await call('PickOpenPath', 'เลือกไฟล์ที่จะนำเข้า', [{ name: 'SQL / CSV', pattern: '*.sql;*.sql.gz;*.gz;*.csv;*.tsv;*.txt' }]);
    if (p) setTimeout(() => fileChanged(p), 0);
    return p;
  });
  path.input.addEventListener('change', () => fileChanged(path.input.value));
  const fmtSeg = seg([['sql', 'ไฟล์ SQL (.sql, .sql.gz)'], ['csv', 'CSV / TSV เข้าตาราง']], format, (v) => { format = v; draw(); });
  const stop = chk('หยุดทันทีเมื่อเจอข้อผิดพลาด', true);
  const delim = select([['', 'ตรวจอัตโนมัติ'], [',', 'จุลภาค ,'], [';', 'อัฒภาค ;'], ['\t', 'แท็บ'], ['|', 'ขีดตั้ง |']], '', () => loadPreview());
  const header = chk('แถวแรกเป็นชื่อคอลัมน์', true, () => { autoMap(); drawMap(); });
  const emptyNull = chk('ช่องว่างให้เป็น NULL', false);
  const opts = h('div.col');
  const mapEl = h('div');

  function fileChanged(p) {
    if (/\.(csv|tsv|txt)$/i.test(p)) format = 'csv';
    else if (/\.(sql|gz)$/i.test(p)) format = 'sql';
    fmtSeg.set(format);
    draw();
  }

  function draw() {
    clear(opts);
    if (format === 'sql') {
      opts.append(h('div.form', h('label', 'ตัวเลือก'), stop),
        h('div.muted', { style: { fontSize: '12px' } }, 'รันทุกคำสั่งในไฟล์กับฐานข้อมูล ' + o.db + (c.via === 'http' ? ' (ผ่าน tunnel จะส่งเป็นชุด ๆ)' : '')));
    } else {
      opts.append(h('div.form', h('label', 'เข้าตาราง'), tableSel, h('label', 'ตัวคั่น'), delim, h('span'), h('div.row', header, emptyNull, stop)), mapEl);
      loadPreview();
    }
  }

  async function loadTable() {
    tableInfo = null;
    const [schema, name] = tableSel.value.split('\u0001');
    if (name) {
      try {
        tableInfo = await call('TableInfo', o.conn, o.db, schema, name);
      } catch (e) {
        fail(e);
      }
    }
    autoMap();
    drawMap();
  }

  async function loadPreview() {
    preview = null;
    if (format !== 'csv' || !path.input.value) { drawMap(); return; }
    try {
      preview = await call('PreviewCSV', path.input.value, delim.value);
    } catch (e) {
      preview = null;
      clear(mapEl);
      mapEl.append(h('div.box.err', e.message));
      return;
    }
    if (!tableInfo && tableSel.value) await loadTable();
    else { autoMap(); drawMap(); }
  }

  function autoMap() {
    if (!preview || !preview.length || !tableInfo) { mapping = []; return; }
    const cols = tableInfo.columns.map((x) => x.name);
    const first = preview[0];
    mapping = first.map((v, i) => {
      if (header.input.checked) {
        const hit = cols.find((n) => n.toLowerCase() === String(v).trim().toLowerCase());
        return hit || '';
      }
      return cols[i] || '';
    });
  }

  function drawMap() {
    clear(mapEl);
    if (format !== 'csv') return;
    if (!path.input.value) { mapEl.append(h('div.muted', 'เลือกไฟล์ CSV ก่อน')); return; }
    if (!preview) return;
    if (!tableInfo) { mapEl.append(h('div.muted', 'เลือกตารางปลายทางเพื่อจับคู่คอลัมน์')); return; }
    const cols = tableInfo.columns.map((x) => x.name);
    const n = Math.max(...preview.map((r) => r.length));
    const sample = header.input.checked ? preview.slice(1, 4) : preview.slice(0, 3);
    const t = h('table.dt', h('thead', h('tr', h('th', 'คอลัมน์ในไฟล์'), h('th', 'ตัวอย่างข้อมูล'), h('th', 'ใส่ในคอลัมน์'))));
    const tb = h('tbody');
    for (let i = 0; i < n; i++) {
      const s = select([['', '— ข้าม —'], ...cols], mapping[i] || '', (v) => { mapping[i] = v; });
      tb.append(h('tr',
        h('td', header.input.checked ? (preview[0][i] ?? '') : 'คอลัมน์ ' + (i + 1)),
        h('td.mono', { style: { maxWidth: '260px', overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap', color: 'var(--text2)' } }, sample.map((r) => r[i] ?? '').join(' | ')),
        h('td', s)));
    }
    t.append(tb);
    mapEl.append(h('div', { style: { maxHeight: '260px', overflow: 'auto', border: '1px solid var(--line)', borderRadius: '8px', marginTop: '8px' } }, t));
  }

  draw();
  if (o.table) loadTable();
  const m = modal({
    title: 'นำเข้าข้อมูลสู่ ' + o.db, icon: 'upload', wide: true,
    body: h('div.col', h('div.form', h('label', 'ไฟล์'), path, h('label', 'ชนิด'), fmtSeg), opts),
    buttons: [
      { text: 'ยกเลิก' },
      {
        text: 'เริ่มนำเข้า', cls: 'primary', primary: true,
        onClick: async () => {
          if (!path.input.value) { toast('เลือกไฟล์ก่อน'); return false; }
          const req = { conn: o.conn, db: o.db, path: path.input.value, format, stopOnError: stop.input.checked, schema: '', table: '', delimiter: '', header: false, emptyNull: false, columns: [] };
          if (format === 'csv') {
            const [schema, name] = tableSel.value.split('\u0001');
            if (!name) { toast('เลือกตารางปลายทางก่อน'); return false; }
            if (mapping.length && !mapping.some(Boolean)) { toast('ยังไม่ได้จับคู่คอลัมน์ใดเลย'); return false; }
            Object.assign(req, { schema, table: name, delimiter: delim.value, header: header.input.checked, emptyNull: emptyNull.input.checked, columns: mapping });
          }
          const id = await call('StartImport', req);
          watch(id);
          return true;
        },
      },
    ],
  });
  return m.done;
}
