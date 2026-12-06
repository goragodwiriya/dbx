// Maintenance tools: check, repair, compact (optimize / vacuum), analyze,
// change engine or collation, truncate, reset auto increment … on chosen
// tables or the whole database. Pick a tool, review its SQL, then watch it
// run table by table.
import { h, clear, uid, fmtNum, fmtBytes, cellText } from '../util.js';
import { icon } from '../icons.js';
import { call } from '../api.js';
import { modal, toast, fail } from '../ui.js';
import { conn } from '../state.js';
import * as tree from '../tree.js';

/** toolsDialog({conn, db, objects?}) — objects preselects tables. */
export async function toolsDialog(o) {
  const c = conn(o.conn);
  if (!c || !o.db) return toast('เลือกฐานข้อมูลในรายการทางซ้ายก่อน');
  let info;
  try {
    info = await call('Maintenance', o.conn, o.db);
  } catch (e) {
    return fail(e);
  }
  const keyOf = (x) => (x.schema || '') + '.' + x.name;
  const picked = new Set((o.objects || []).filter((x) => x.kind === 'table').map(keyOf));
  const fromTable = picked.size > 0;
  if (!fromTable) for (const t of info.tables) picked.add(keyOf(t));
  let tool = null;
  let arg = '';
  let filter = '';

  const m = modal({ title: 'เครื่องมือ — ' + c.name + ' › ' + o.db, icon: 'wrench', wide: true, body: h('div'), onClose: () => stop() });
  m.el.classList.add('tools-modal');
  // put appends to the body, skipping the parts left out (null).
  const put = (...items) => m.body.append(...items.filter(Boolean));

  // ---- step 1: choose ----
  function dbLine() {
    const d = info.db || {};
    const parts = [];
    if (d.size >= 0) parts.push('ขนาด ' + fmtBytes(d.size));
    if (d.free > 0) parts.push('คืนพื้นที่ได้ราว ' + fmtBytes(d.free));
    if (d.collation) parts.push('collation ' + d.collation);
    if (d.note) parts.push(d.note);
    parts.push(fmtNum(info.tables.length) + ' ตาราง');
    return h('div.muted', { style: { fontSize: '12px' } }, parts.join(' · '));
  }

  function choose() {
    clear(m.body);
    clear(m.footer);
    const groups = new Map();
    for (const t of info.tools) {
      if (!groups.has(t.group)) groups.set(t.group, []);
      groups.get(t.group).push(t);
    }
    const listEl = h('div.tool-list');
    for (const [g, list] of groups) {
      listEl.append(h('div.tg', g));
      for (const t of list) {
        const off = t.writes && info.readOnly;
        const it = h('div.ti' + (tool && tool.id === t.id ? '.on' : '') + (off ? '.off' : '') + (t.danger ? '.danger' : ''), { title: off ? 'การเชื่อมต่อนี้อ่านอย่างเดียว' : t.help }, t.label);
        if (!off) it.onclick = () => { pick(t); choose(); };
        listEl.append(it);
      }
    }
    const right = h('div.tool-main');
    if (!tool) {
      right.append(h('div.muted', { style: { padding: '24px 4px' } }, 'เลือกเครื่องมือทางซ้าย'));
    } else {
      right.append(h('div.tool-head', h('b', tool.label)), h('div.muted', { style: { fontSize: '12px' } }, tool.help));
      if (tool.danger) right.append(h('div.box.err', { style: { fontSize: '12px' } }, 'ลบข้อมูลถาวร กู้คืนไม่ได้ — ตรวจรายชื่อตารางให้ดีก่อนรัน'));
      if (tool.locks) right.append(h('div.box.warn', { style: { fontSize: '12px' } }, 'ล็อกตารางระหว่างทำงาน ผู้ใช้อื่นอาจต้องรอ — ตารางใหญ่ควรทำนอกเวลาใช้งาน'));
      if (tool.arg) right.append(h('div.form', h('label', tool.arg), argControl()));
      if (tool.scope === 'table') right.append(tableList());
      else right.append(h('div.box', { style: { fontSize: '12px' } }, 'ทำครั้งเดียวกับทั้งฐานข้อมูล ', h('b', o.db)));
    }
    put(dbLine(), info.statsError ? h('div.box.warn', { style: { fontSize: '12px' } }, 'อ่านสถานะตารางไม่ได้: ' + info.statsError) : null, h('div.tools-grid', listEl, right));
    const next = h('button.btn.primary', { type: 'button', disabled: !tool }, 'ตรวจสอบก่อนรัน…');
    next.onclick = () => plan();
    m.footer.append(h('button.btn.line', { type: 'button', on: { click: () => m.close() } }, 'ปิด'), next);
  }

  function pick(t) {
    tool = t;
    arg = t.default || (t.options && t.options.length && t.input !== 'number' ? t.options[0].value : '');
    // Tools that delete data never start with every table ticked.
    if (t.danger && !fromTable) picked.clear();
  }

  function argControl() {
    if (tool.input === 'number') {
      const inp = h('input.inp', { type: 'number', min: '0', value: arg, style: { width: '160px' } });
      inp.oninput = () => { arg = inp.value; };
      return inp;
    }
    const sel = h('select.inp', { style: { maxWidth: '420px' } });
    let grp = null, last = null;
    for (const x of tool.options || []) {
      const opt = h('option', { value: x.value }, x.label);
      if (x.group) {
        if (x.group !== last) {
          grp = h('optgroup', { label: x.group });
          sel.append(grp);
          last = x.group;
        }
        grp.append(opt);
      } else sel.append(opt);
    }
    sel.value = arg;
    sel.onchange = () => { arg = sel.value; };
    return sel;
  }

  function tableList() {
    const wrap = h('div.col', { style: { gap: '6px', minHeight: '0' } });
    const tb = h('tbody');
    const count = h('span.muted', { style: { fontSize: '12px' } });
    const shown = () => info.tables.filter((t) => !filter || t.name.toLowerCase().includes(filter.toLowerCase()));
    const paint = () => {
      clear(tb);
      for (const t of shown()) {
        const k = keyOf(t);
        const cb = h('input', { type: 'checkbox', checked: picked.has(k) });
        cb.onchange = () => { if (cb.checked) picked.add(k); else picked.delete(k); upd(); };
        const tr = h('tr', { title: t.note || '' },
          h('td', h('label.chk', cb, (t.schema && t.schema !== 'public' && t.schema !== 'dbo' ? t.schema + '.' : '') + t.name)),
          h('td.muted', [t.engine, t.collation].filter(Boolean).join(' · ')),
          h('td.num', t.rows >= 0 ? fmtNum(t.rows) : ''),
          h('td.num', t.size >= 0 ? fmtBytes(t.size) : ''),
          h('td.num', t.free > 0 ? fmtBytes(t.free) : ''));
        tb.append(tr);
      }
      upd();
    };
    const upd = () => { count.textContent = 'เลือก ' + fmtNum(picked.size) + ' จาก ' + fmtNum(info.tables.length) + ' ตาราง'; };
    const q = h('input.inp', { type: 'search', placeholder: 'กรองชื่อตาราง…', value: filter, style: { width: '180px' } });
    q.oninput = () => { filter = q.value; paint(); };
    const btn = (text, fn) => h('button.btn', { type: 'button', on: { click: () => { fn(); paint(); } } }, text);
    const hasFree = info.tables.some((t) => t.free > 0);
    wrap.append(
      h('div.row', { style: { gap: '6px', flexWrap: 'wrap' } }, q, btn('เลือกทั้งหมด', () => shown().forEach((t) => picked.add(keyOf(t)))), btn('ไม่เลือกเลย', () => shown().forEach((t) => picked.delete(keyOf(t)))),
        hasFree ? btn('เฉพาะที่มีพื้นที่ว่าง', () => { picked.clear(); info.tables.filter((t) => t.free > 0).forEach((t) => picked.add(keyOf(t))); }) : null, h('span.grow'), count),
      h('div.tool-tables', h('table.dt', h('thead', h('tr', h('th', 'ตาราง'), h('th', 'engine / collation'), h('th.num', 'แถว (ประมาณ)'), h('th.num', 'ขนาด'), h('th.num', 'พื้นที่ว่าง'))), tb)));
    paint();
    return wrap;
  }

  function request() {
    const objects = tool.scope === 'table' ? info.tables.filter((t) => picked.has(keyOf(t))).map((t) => ({ schema: t.schema || '', name: t.name, kind: 'table' })) : [];
    return { conn: o.conn, db: o.db, tool: tool.id, arg: String(arg ?? ''), objects };
  }

  // ---- step 2: review ----
  async function plan() {
    const req = request();
    if (tool.scope === 'table' && !req.objects.length) return toast('ยังไม่ได้เลือกตาราง');
    let p;
    try {
      p = await call('PlanMaint', req);
    } catch (e) {
      return fail(e);
    }
    clear(m.body);
    clear(m.footer);
    const steps = p.steps.filter((s) => s.sql && s.sql.length);
    const sql = steps.map((s) => s.sql.map((x) => x + ';').join('\n')).join('\n');
    const guard = c.env === 'prod' && (tool.danger || tool.locks);
    const typed = h('input.inp', { placeholder: o.db, spellcheck: false });
    put(
      h('div', h('b', tool.label), ' · ', tool.scope === 'table' ? fmtNum(req.objects.length) + ' ตาราง' : 'ทั้งฐานข้อมูล ' + o.db),
      tool.danger ? h('div.box.err', 'ข้อมูลในตารางเหล่านี้จะถูกลบถาวร') : null,
      tool.locks ? h('div.box.warn', { style: { fontSize: '12px' } }, 'ตารางจะถูกล็อกระหว่างทำ') : null,
      p.steps.length > steps.length ? h('div.muted', { style: { fontSize: '12px' } }, `ข้าม ${p.steps.length - steps.length} ตารางที่ไม่มีอะไรต้องทำ`) : null,
      h('pre.sql', { style: { maxHeight: '320px' } }, sql || '-- ไม่มีคำสั่งที่ต้องรัน'),
      guard ? h('div.col', { style: { gap: '4px' } }, h('div', 'การเชื่อมต่อนี้เป็น ', h('b.err', 'PRODUCTION'), ' — พิมพ์ชื่อฐานข้อมูล ', h('b', o.db), ' เพื่อยืนยัน'), typed) : null);
    const go = h('button.btn' + (tool.danger ? '.danger' : '.primary'), { type: 'button', disabled: !steps.length }, tool.danger ? 'ลบข้อมูลและเริ่ม' : 'เริ่ม');
    go.onclick = () => {
      if (guard && typed.value.trim() !== o.db) return toast('พิมพ์ชื่อฐานข้อมูลให้ตรงก่อน');
      runAll(req, p);
    };
    m.footer.append(h('button.btn.line', { type: 'button', on: { click: () => choose() } }, 'กลับไปแก้'), go);
    (guard ? typed : go).focus();
  }

  // ---- step 3: run ----
  let running = false, stopped = false, session = '';
  function stop() {
    stopped = true;
    if (running && session) call('Cancel', o.conn, session).catch(() => {});
  }

  async function runAll(req, p) {
    clear(m.body);
    clear(m.footer);
    running = true;
    stopped = false;
    const bar = h('div');
    const head = h('div');
    const tb = h('tbody');
    put(head, h('div.bar', bar), h('div.tool-tables', { style: { maxHeight: '52vh' } }, h('table.dt.tool-run', h('thead', h('tr', h('th', 'รายการ'), h('th', 'ผล'), h('th.num', 'เวลา'))), tb)));
    const stopBtn = h('button.btn.line', { type: 'button', on: { click: () => { stop(); stopBtn.disabled = true; stopBtn.textContent = 'กำลังหยุด…'; } } }, 'หยุด');
    m.footer.append(stopBtn);
    let ok = 0, bad = 0, warn = 0;
    const total = p.steps.length;
    for (let i = 0; i < total; i++) {
      const s = p.steps[i];
      const name = s.object && s.object.name ? (s.object.schema && s.object.schema !== 'public' && s.object.schema !== 'dbo' ? s.object.schema + '.' : '') + s.object.name : 'ฐานข้อมูล ' + o.db;
      const res = h('td.res');
      const ms = h('td.num.muted');
      tb.append(h('tr', h('td', name), res, ms));
      head.textContent = `${tool.label} — ${i + 1} / ${total}`;
      bar.style.width = Math.round((i / total) * 100) + '%';
      if (stopped) { res.append(h('span.muted', 'ไม่ได้รัน (หยุดแล้ว)')); continue; }
      if (s.skip) { res.append(h('span.muted', s.skip)); continue; }
      res.append(h('span.muted', 'กำลังทำ…'));
      res.scrollIntoView({ block: 'nearest' });
      session = 'mt-' + uid();
      try {
        const r = await call('RunMaint', req, i, session);
        clear(res);
        ms.textContent = r.ms >= 1000 ? (r.ms / 1000).toFixed(1) + ' วิ' : Math.round(r.ms) + ' ms';
        const lines = summary(r.results);
        const w = !r.error && isWarning(r.results);
        if (r.error) { bad++; res.append(h('div.err', icon('alert'), ' ', r.error)); }
        else { w ? warn++ : ok++; res.append(h('div' + (w ? '.warnc' : '.ok'), icon(w ? 'alert' : 'check'), ' ', w ? 'พบสิ่งที่ควรดู' : 'สำเร็จ')); }
        for (const l of lines) res.append(h('div.line', l));
      } catch (e) {
        bad++;
        clear(res);
        res.append(h('div.err', icon('alert'), ' ', e.message));
      }
    }
    running = false;
    bar.style.width = '100%';
    head.textContent = `${tool.label} — ${stopped ? 'หยุดแล้ว' : 'เสร็จ'}: สำเร็จ ${ok}` + (warn ? ` · ควรดู ${warn}` : '') + (bad ? ` · ผิดพลาด ${bad}` : '');
    clear(m.footer);
    const again = h('button.btn.line', { type: 'button' }, 'เลือกเครื่องมืออื่น');
    again.onclick = async () => {
      try {
        info = await call('Maintenance', o.conn, o.db);
      } catch (e) {
        fail(e);
      }
      choose();
    };
    m.footer.append(again, h('button.btn.primary', { type: 'button', on: { click: () => m.close() } }, 'ปิด'));
    if (tool.writes) tree.loadObjects(o.conn, o.db, true);
  }

  choose();
  return m.done;
}

// summary turns a step's result sets into short lines: MySQL's Msg_type/
// Msg_text, PRAGMA answers, DBCC messages, checksums …
function summary(results) {
  const out = [];
  for (const r of results || []) {
    if (r.error || !r.rows || !r.rows.length) continue;
    const cols = (r.columns || []).map((x) => x.name.toLowerCase());
    const mt = cols.indexOf('msg_type'), tx = cols.indexOf('msg_text');
    for (const row of r.rows.slice(0, 8)) {
      out.push(mt >= 0 && tx >= 0 ? `${row[mt]}: ${row[tx]}` : row.map((v) => cellText(v) ?? 'NULL').join(' · '));
    }
    if (r.rows.length > 8) out.push(`… อีก ${fmtNum(r.rows.length - 8)} แถว`);
  }
  return out;
}

// isWarning spots answers that report a problem without failing.
function isWarning(results) {
  for (const r of results || []) {
    if (!r.rows || !r.rows.length) continue;
    const cols = (r.columns || []).map((x) => x.name.toLowerCase());
    const mt = cols.indexOf('msg_type');
    if (mt >= 0) {
      if (r.rows.some((row) => /^(error|warning)$/i.test(String(row[mt])))) return true;
      continue;
    }
    const sql = (r.sql || '').toLowerCase();
    if (/integrity_check|quick_check/.test(sql) && r.rows.some((row) => String(row[0]).toLowerCase() !== 'ok')) return true;
    if (/foreign_key_check/.test(sql)) return true;
  }
  return false;
}
