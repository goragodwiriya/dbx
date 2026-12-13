// The server tab: overview, running sessions, settings, users and privileges.
import { h, clear, fmtNum, fmtBytes, cellText } from '../util.js';
import { icon } from '../icons.js';
import { call, copyText } from '../api.js';
import { toast, fail, confirmBox, promptBox, modal, reviewPlan, select, chk, seg } from '../ui.js';
import { conn, live, connect, systemDatabases } from '../state.js';
import * as tree from '../tree.js';

const SUBS = [['overview', 'ภาพรวม'], ['processes', 'การเชื่อมต่อที่ทำงานอยู่'], ['settings', 'ค่าตั้งเซิร์ฟเวอร์'], ['users', 'ผู้ใช้และสิทธิ์']];

function fmtSeconds(s) {
  s = Number(s);
  if (!isFinite(s)) return '?';
  const d = Math.floor(s / 86400), hh = Math.floor((s % 86400) / 3600), mm = Math.floor((s % 3600) / 60);
  if (d) return `${d} วัน ${hh} ชม.`;
  if (hh) return `${hh} ชม. ${mm} นาที`;
  if (mm) return `${mm} นาที ${Math.floor(s % 60)} วินาที`;
  return `${Math.floor(s)} วินาที`;
}

function fmtValue(it) {
  switch (it.kind) {
    case 'bytes': return fmtBytes(Number(it.value));
    case 'seconds': return fmtSeconds(it.value);
    case 'count': return fmtNum(Number(it.value));
    case 'percent': return it.value + ' %';
  }
  return it.value;
}

/** serverView(tab, {conn, sub, db}) */
export function serverView(tab, o) {
  const c = conn(o.conn);
  let sub = o.sub || 'overview';
  let timer = null;
  let shown = true;
  const subBar = seg(SUBS, sub, (v) => { sub = v; render(); });
  const extra = h('span.row', { style: { gap: '6px' } });
  const bar = h('div.toolbar', subBar, h('span.sep'), extra, h('span.grow'),
    h('button.btn', { title: 'โหลดใหม่ (F5)', on: { click: () => render() } }, icon('refresh'), 'รีเฟรช'));
  const body = h('div.srv-body');
  const el = h('div.pane', bar, body);
  el.tabIndex = -1;
  el.addEventListener('keydown', (e) => { if (e.key === 'F5') { e.preventDefault(); render(); } });

  function stopTimer() {
    if (timer) clearInterval(timer);
    timer = null;
  }

  async function render() {
    stopTimer();
    clear(extra);
    clear(body);
    body.append(h('div.muted', { style: { padding: '16px' } }, 'กำลังโหลด…'));
    try {
      await connect(o.conn);
      if (sub === 'overview') await overview();
      else if (sub === 'processes') await processes();
      else if (sub === 'settings') await settings();
      else await users();
    } catch (e) {
      clear(body);
      body.append(h('div.box.err', { style: { margin: '16px' } }, e.message));
    }
  }

  // ---- overview ----
  async function overview() {
    const [items, actions] = await Promise.all([call('ServerOverview', o.conn), call('ServerActions', o.conn).catch(() => [])]);
    clear(body);
    const groups = new Map();
    for (const it of items) {
      if (!groups.has(it.group)) groups.set(it.group, []);
      groups.get(it.group).push(it);
    }
    const cards = h('div.srv-cards');
    for (const [g, list] of groups) {
      const kv = h('div.kv');
      for (const it of list) kv.append(h('b', it.name), h('span', { title: it.hint || it.value }, fmtValue(it)));
      cards.append(h('div.srv-card', h('h4', g), kv));
    }
    body.append(cards);
    if (actions.length) {
      const box = h('div.srv-actions');
      for (const a of actions) {
        box.append(h('button.btn' + (a.danger ? '.danger' : '.line'), { title: a.help, on: { click: () => runAction(a) } }, a.label));
      }
      body.append(h('h4', { style: { margin: '18px 16px 6px' } }, 'คำสั่งดูแลเซิร์ฟเวอร์'), box);
    }
  }

  async function runAction(a) {
    if (c.readOnly) return toast('การเชื่อมต่อนี้ตั้งเป็นอ่านอย่างเดียว');
    let plan;
    try {
      plan = await call('PlanServerAction', o.conn, a.id);
    } catch (e) {
      return fail(e);
    }
    if (a.danger) {
      const typed = await promptBox({ title: a.label, label: h('div.col', h('div.box.err', a.help), h('pre.sql', plan.body.join(';\n') + ';'), h('div', 'พิมพ์ชื่อการเชื่อมต่อ “' + c.name + '” เพื่อยืนยัน')), okText: 'รัน', placeholder: c.name });
      if (typed === null) return;
      if (typed !== c.name) return toast('ชื่อไม่ตรง จึงไม่รัน');
    } else if (!(await confirmBox({ title: a.label, message: a.help, sql: plan.body.join(';\n') + ';', okText: 'รัน' }))) return;
    try {
      const r = await call('ExecPlan', o.conn, tab.db || '', plan);
      if (r.error) return toast(r.error, 'err');
      const sets = (r.results || []).filter((x) => x.rows && x.rows.length);
      if (sets.length) {
        modal({ title: a.label, icon: 'server', wide: true, body: h('div.col', ...sets.map(resultTable)), buttons: [{ text: 'ปิด', cls: 'primary', primary: true }] });
      } else toast('เสร็จแล้ว', 'ok');
      if (sub === 'overview') render();
    } catch (e) {
      fail(e);
    }
  }

  function resultTable(r) {
    const t = h('table.dt', h('thead', h('tr', ...(r.columns || []).map((x) => h('th', x.name)))));
    const tb = h('tbody');
    for (const row of r.rows) tb.append(h('tr', ...row.map((v) => h('td', v === null ? h('span.muted', 'NULL') : String(cellText(v))))));
    t.append(tb);
    return h('div', { style: { maxHeight: '60vh', overflow: 'auto' } }, t);
  }

  // ---- processes ----
  async function processes() {
    let hideIdle = true, filter = '', every = 5, selected = null;
    const q = h('input.inp', { type: 'search', placeholder: 'กรอง…', style: { width: '180px' } });
    q.oninput = () => { filter = q.value.toLowerCase(); paint(); };
    const idle = chk('ซ่อนที่ไม่ได้ทำอะไร', true, (v) => { hideIdle = v; paint(); });
    const auto = select([['0', 'ไม่รีเฟรชเอง'], ['2', 'ทุก 2 วินาที'], ['5', 'ทุก 5 วินาที'], ['10', 'ทุก 10 วินาที']], '5', (v) => { every = Number(v); arm(); });
    const count = h('span.muted');
    extra.append(q, idle, auto, count);
    const tbl = h('div.srv-table');
    const detail = h('pre.sql.srv-sql.hidden');
    let data = null;
    clear(body);
    body.append(tbl, detail);
    const load = async () => {
      try {
        data = await call('ServerProcesses', o.conn);
        data.rows = data.rows || [];
        data.columns = data.columns || [];
        paint();
      } catch (e) {
        stopTimer();
        clear(tbl);
        tbl.append(h('div.box.err', { style: { margin: '16px' } }, e.message));
      }
    };
    const arm = () => {
      stopTimer();
      if (every > 0) timer = setInterval(() => { if (shown && document.contains(el)) load(); }, every * 1000);
    };
    function paint() {
      if (!data) return;
      const cols = data.columns || [];
      const ci = (n) => cols.findIndex((x) => x.name.toLowerCase() === String(n).toLowerCase());
      const idI = ci(data.idCol), sqlI = ci(data.sqlCol), idleI = ci(data.idleCol), timeI = ci(data.timeCol);
      const rows = data.rows.filter((r) => (!hideIdle || idleI < 0 || !(data.idleVals || []).includes(String(r[idleI] ?? ''))) &&
        (!filter || r.some((v) => v !== null && String(cellText(v)).toLowerCase().includes(filter))));
      count.textContent = `${fmtNum(rows.length)} จาก ${fmtNum(data.rows.length)} การเชื่อมต่อ`;
      const tb = h('tbody');
      for (const r of rows) {
        const id = String(r[idI]);
        const btns = h('td.nowrap',
          data.canQuery ? h('button.btn.icon', { title: 'หยุดคำสั่งที่กำลังรัน (การเชื่อมต่อยังอยู่)', on: { click: (e) => { e.stopPropagation(); kill(id, false, r[sqlI]); } } }, icon('stop')) : null,
          h('button.btn.icon', { title: 'ตัดการเชื่อมต่อนี้', on: { click: (e) => { e.stopPropagation(); kill(id, true, r[sqlI]); } } }, icon('unplug')));
        const tr = h('tr' + (selected === id ? '.cur' : ''), btns, ...r.map((v, i) => {
          let text = v === null ? '' : String(cellText(v));
          if (i === timeI && text !== '') text = fmtSeconds(text);
          if (i === sqlI) text = text.replace(/\s+/g, ' ').slice(0, 160);
          return h('td' + (i === sqlI ? '.mono' : ''), text);
        }));
        tr.onclick = () => {
          selected = id;
          detail.textContent = r[sqlI] ? String(r[sqlI]) : '(ไม่มีคำสั่งที่กำลังรัน)';
          detail.classList.remove('hidden');
          paint();
        };
        tb.append(tr);
      }
      clear(tbl);
      tbl.append(h('table.dt', h('thead', h('tr', h('th', ''), ...cols.map((x) => h('th', x.name)))), tb));
      if (!rows.length) tbl.append(h('div.muted', { style: { padding: '16px' } }, hideIdle ? 'ไม่มีการเชื่อมต่อที่กำลังทำงาน (ยกเลิก “ซ่อนที่ไม่ได้ทำอะไร” เพื่อดูทั้งหมด)' : 'ไม่มีการเชื่อมต่ออื่น'));
    }
    async function kill(id, session, sql) {
      if (c.readOnly) return toast('การเชื่อมต่อนี้ตั้งเป็นอ่านอย่างเดียว');
      const ok = await confirmBox({
        title: session ? 'ตัดการเชื่อมต่อ ' + id : 'หยุดคำสั่งของการเชื่อมต่อ ' + id,
        message: session ? 'การเชื่อมต่อนี้จะหลุด งานที่ยังไม่ commit จะถูกยกเลิก' : 'คำสั่งที่กำลังรันจะถูกยกเลิก การเชื่อมต่อยังอยู่',
        sql: sql ? String(sql).slice(0, 2000) : null, okText: session ? 'ตัดการเชื่อมต่อ' : 'หยุดคำสั่ง', danger: true,
      });
      if (!ok) return;
      try {
        await call('KillProcess', o.conn, id, session);
        toast('ส่งคำสั่งแล้ว', 'ok');
        setTimeout(load, 400);
      } catch (e) {
        fail(e);
      }
    }
    await load();
    arm();
  }

  // ---- settings ----
  async function settings() {
    const list = await call('ServerSettings', o.conn);
    let filter = '', cat = '';
    const cats = [...new Set(list.map((s) => s.category).filter(Boolean))].sort();
    const q = h('input.inp', { type: 'search', placeholder: 'ค้นหาชื่อหรือคำอธิบาย…', style: { width: '240px' } });
    q.oninput = () => { filter = q.value.toLowerCase(); paint(); };
    const cs = select([['', 'ทุกหมวด'], ...cats], '', (v) => { cat = v; paint(); });
    cs.style.maxWidth = '260px';
    const count = h('span.muted');
    extra.append(q, cs, count);
    const tbl = h('div.srv-table');
    clear(body);
    body.append(c.driver === 'mysql' ? h('div.muted.srv-note', 'SET GLOBAL มีผลทันทีแต่หายเมื่อรีสตาร์ต ถ้าต้องการถาวรให้แก้ไฟล์ my.cnf ด้วย · ค่าที่เปลี่ยนขณะทำงานไม่ได้จะแจ้งข้อผิดพลาด') :
      c.driver === 'postgres' ? h('div.muted.srv-note', 'บันทึกด้วย ALTER SYSTEM (ไฟล์ postgresql.auto.conf) แล้วโหลดค่าใหม่ · ค่าที่ติด “รีสตาร์ต” มีผลหลังรีสตาร์ตเซิร์ฟเวอร์ · ใส่ DEFAULT เพื่อคืนค่าเดิม') :
        h('div.muted.srv-note', 'บันทึกด้วย sp_configure + RECONFIGURE · ค่าที่ติด “รีสตาร์ต” มีผลหลังรีสตาร์ต SQL Server'), tbl);
    function paint() {
      const rows = list.filter((s) => (!cat || s.category === cat) && (!filter || s.name.toLowerCase().includes(filter) || (s.desc || '').toLowerCase().includes(filter)));
      count.textContent = fmtNum(rows.length) + ' ค่า';
      const tb = h('tbody');
      for (const s of rows.slice(0, 800)) {
        const tr = h('tr', { title: s.desc || '' },
          h('td.mono', s.name),
          h('td.mono', s.value + (s.unit ? ' ' + s.unit : '')),
          h('td', s.restart ? h('span.badge', 'รีสตาร์ต') : null, s.pending ? h('span.badge.warn', 'รอรีสตาร์ต') : null),
          h('td.muted', (s.desc || '').slice(0, 140)),
          h('td', s.editable ? h('button.btn.icon', { title: 'แก้ค่า', on: { click: () => edit(s) } }, icon('edit')) : null));
        tr.ondblclick = () => s.editable && edit(s);
        tb.append(tr);
      }
      clear(tbl);
      tbl.append(h('table.dt', h('thead', h('tr', h('th', 'ชื่อ'), h('th', 'ค่าปัจจุบัน'), h('th', ''), h('th', 'คำอธิบาย'), h('th', ''))), tb));
    }
    async function edit(s) {
      if (c.readOnly) return toast('การเชื่อมต่อนี้ตั้งเป็นอ่านอย่างเดียว');
      let value;
      if (s.options && s.options.length) {
        const sel = select(s.options, s.options.includes(s.value) ? s.value : s.options[0]);
        const m = modal({ title: 'แก้ค่า ' + s.name, icon: 'edit', body: h('div.col', s.desc ? h('div.muted', s.desc) : null, sel), buttons: [{ text: 'ยกเลิก' }, { text: 'ถัดไป', cls: 'primary', primary: true, value: true }] });
        if (!(await m.done)) return;
        value = sel.value;
      } else {
        value = await promptBox({ title: 'แก้ค่า ' + s.name, label: s.desc || s.name, value: s.value, okText: 'ถัดไป', hint: s.unit ? 'หน่วย: ' + s.unit : '' });
        if (value === null) return;
      }
      try {
        const plan = await call('PlanSetting', o.conn, s.name, value);
        if (await reviewPlan({ conn: o.conn, db: '', plan, title: 'เปลี่ยนค่าตั้ง ' + s.name, okText: 'เปลี่ยน' })) {
          toast('เปลี่ยนแล้ว', 'ok');
          render();
        }
      } catch (e) {
        fail(e);
      }
    }
    paint();
  }

  // ---- users ----
  async function users() {
    let db = o.db || tab.db || c.database || '';
    if (c.driver === 'postgres') {
      const l = live(o.conn) || {};
      const dbs = (l.databases || []).filter((d) => !(systemDatabases.postgres || []).includes(d));
      if (!db) db = dbs.includes('postgres') ? 'postgres' : dbs[0] || '';
      const ds = select(dbs, db, (v) => { db = v; o.db = v; render(); });
      extra.append(h('span.muted', 'สิทธิ์ราย schema ของฐานข้อมูล'), ds);
    }
    const list = await call('Users', o.conn, db);
    let filter = '', current = null;
    const left = h('div.usr-list');
    const right = h('div.usr-main');
    clear(body);
    body.append(h('div.usr-grid', left, right));
    const q = h('input.inp', { type: 'search', placeholder: 'ค้นหาผู้ใช้…' });
    q.oninput = () => { filter = q.value.toLowerCase(); paintList(); };
    const items = h('div.usr-items');
    left.append(h('div.row', { style: { gap: '6px' } }, q, h('button.btn.primary', { title: 'เพิ่มผู้ใช้ใหม่', disabled: !!c.readOnly, on: { click: () => open(null) } }, icon('plus'))), items);
    function paintList() {
      clear(items);
      for (const u of list.filter((u) => !filter || (u.name + '@' + (u.host || '')).toLowerCase().includes(filter))) {
        const it = h('div.usr-item' + (current && current.key === u.key ? '.on' : ''), { title: u.key },
          icon(u.login ? 'user' : 'users'),
          h('span.grow', u.name, u.host ? h('span.muted', '@' + u.host) : null),
          u.super ? h('span.badge.warn', 'admin') : null,
          u.locked ? h('span.badge', 'ปิด') : null,
          u.system ? h('span.badge', 'ระบบ') : null,
          u.note ? h('span.badge', u.note) : null);
        it.onclick = () => open(u);
        items.append(it);
      }
      if (!items.children.length) items.append(h('div.muted', { style: { padding: '10px' } }, 'ไม่พบผู้ใช้'));
    }
    async function open(u) {
      current = u ? { key: u.key } : { key: '' };
      paintList();
      clear(right);
      right.append(h('div.muted', { style: { padding: '16px' } }, 'กำลังโหลด…'));
      try {
        const d = await call('UserDetail', o.conn, db, u ? u.key : '');
        editor(d, !u);
      } catch (e) {
        clear(right);
        right.append(h('div.box.err', e.message));
      }
    }
    function editor(d, isNew) {
      clear(right);
      const name = h('input.inp', { value: d.user.name || '', placeholder: 'ชื่อผู้ใช้', spellcheck: false });
      const host = h('input.inp', { value: d.user.host || '%', placeholder: '% = ทุกเครื่อง', spellcheck: false, style: { width: '160px' } });
      const pw = h('input.inp', { type: 'password', placeholder: isNew ? 'รหัสผ่าน' : 'เว้นว่าง = ไม่เปลี่ยน', autocomplete: 'new-password' });
      const gen = h('button.btn', { type: 'button', title: 'สร้างรหัสผ่านสุ่มและคัดลอก', on: { click: () => {
        const a = new Uint8Array(15);
        crypto.getRandomValues(a);
        const s = btoa(String.fromCharCode(...a)).replace(/[+/=]/g, '') + 'a9!';
        pw.value = s;
        pw.type = 'text';
        copyText(s).then(() => toast('สร้างรหัสผ่านและคัดลอกแล้ว'));
      } } }, icon('key'), 'สุ่ม');
      const form = h('div.form',
        h('label', 'ชื่อ'), d.hasHost ? h('div.row', { style: { gap: '6px' } }, name, h('span.muted', '@'), host) : name,
        h('label', 'รหัสผ่าน'), h('div.row', { style: { gap: '6px' } }, pw, gen));
      const opts = {};
      const optBox = h('div.col', { style: { gap: '4px' } });
      for (const op of d.options || []) {
        const box = chk(op.label, op.on, (v) => { opts[op.id] = v; });
        if (op.help) box.title = op.help;
        optBox.append(box);
      }
      if (isNew) for (const op of d.options || []) opts[op.id] = op.on;
      form.append(h('label', 'ตัวเลือก'), optBox);
      const roleState = new Set(d.roles || []);
      if ((d.allRoles || []).length) {
        const rb = h('div.usr-chips');
        for (const r of d.allRoles) rb.append(chk(r, roleState.has(r), (v) => { if (v) roleState.add(r); else roleState.delete(r); }));
        form.append(h('label', 'เป็นสมาชิกของ'), rb);
      } else if ((d.roles || []).length) {
        form.append(h('label', 'บทบาท'), h('span', d.roles.join(', ')));
      }
      // a database made in the same plan, the account getting everything on it
      let dbTouched = false;
      const newDB = h('input.inp', { value: isNew ? '' : d.user.name, placeholder: 'ชื่อฐานข้อมูล', spellcheck: false, disabled: true, style: { width: '200px' } });
      newDB.oninput = () => { dbTouched = true; };
      const mkDB = chk(isNew ? 'สร้างฐานข้อมูลให้ผู้ใช้นี้ด้วย' : 'สร้างฐานข้อมูลใหม่ให้ผู้ใช้นี้', false, (v) => { newDB.disabled = !v; if (v) newDB.focus(); },
        c.driver === 'postgres' ? 'ผู้ใช้เป็นเจ้าของ (OWNER) ฐานข้อมูลใหม่' : c.driver === 'mssql' ? 'ผู้ใช้เป็น db_owner ของฐานข้อมูลใหม่' : 'ให้สิทธิ์ทั้งหมด (ALL PRIVILEGES) บนฐานข้อมูลใหม่');
      form.append(h('label', 'ฐานข้อมูล'), h('div.row', { style: { gap: '8px', flexWrap: 'wrap' } }, mkDB, newDB));
      // privileges
      const state = new Map(); // scope id -> Set of ticked privileges
      for (const s of d.scopes || []) state.set(s.id, new Set(s.granted || []));
      let onlyGranted = !isNew && (d.scopes || []).length > 6;
      let sfilter = '';
      const scopesEl = h('div.usr-scopes');
      const sq = h('input.inp', { type: 'search', placeholder: 'ค้นหาฐานข้อมูล/schema…', style: { width: '200px' } });
      sq.oninput = () => { sfilter = sq.value.toLowerCase(); paintScopes(); };
      const og = chk('เฉพาะที่มีสิทธิ์', onlyGranted, (v) => { onlyGranted = v; paintScopes(); });
      const future = chk('ให้สิทธิ์กับตารางที่จะสร้างในอนาคตด้วย', true);
      const presets = presetsFor(c.driver);
      // MySQL: privileges on every database whose name matches a pattern (user_%)
      const pat = d.dbPrivs ? h('input.inp', { placeholder: 'รูปแบบ เช่น user_%', spellcheck: false, style: { width: '150px' }, title: 'ให้สิทธิ์กับทุกฐานข้อมูลที่ชื่อตรงรูปแบบ: % = อักขระใดก็ได้, _ หมายถึงขีดล่างตรงตัว' }) : null;
      const addPat = () => {
        const v = pat.value.trim() || (name.value.trim() ? name.value.trim() + '_%' : '');
        if (!v) return pat.focus();
        const id = 'db:' + v;
        if (!state.has(id)) {
          d.scopes.splice(d.scopes[0] && d.scopes[0].id === '*' ? 1 : 0, 0, { id, label: v, privs: d.dbPrivs, granted: [], help: 'ทุกฐานข้อมูลที่ชื่อตรงกับรูปแบบนี้ (% = อักขระใดก็ได้) รวมถึงที่จะสร้างภายหลัง' });
          state.set(id, new Set(d.dbPrivs.filter((x) => x !== 'GRANT OPTION')));
        }
        pat.value = '';
        sq.value = sfilter = '';
        paintScopes();
      };
      if (pat) pat.onkeydown = (e) => { if (e.key === 'Enter') { e.preventDefault(); addPat(); } };
      const patBox = pat ? h('span.row', { style: { gap: '4px' } }, pat, h('button.btn.sm', { type: 'button', title: 'เพิ่มสิทธิ์ตามรูปแบบชื่อฐานข้อมูล (เว้นว่าง = ชื่อผู้ใช้_%)', on: { click: addPat } }, icon('plus'), 'รูปแบบ')) : null;
      name.addEventListener('input', () => {
        if (!dbTouched) newDB.value = name.value.trim();
        if (pat) pat.placeholder = 'รูปแบบ เช่น ' + (name.value.trim() || 'user') + '_%';
      });
      function paintScopes() {
        clear(scopesEl);
        for (const s of d.scopes || []) {
          const set = state.get(s.id);
          if (onlyGranted && !set.size && !(s.partial || []).length && s.id !== '*') continue;
          if (sfilter && !s.label.toLowerCase().includes(sfilter)) continue;
          const chips = h('div.usr-chips');
          for (const p of s.privs) {
            const part = (s.partial || []).includes(p) && !set.has(p);
            const b = chk(p, set.has(p), (v) => { if (v) set.add(p); else set.delete(p); }, part ? 'มีสิทธิ์นี้กับบางตารางใน schema — ติ๊กเพื่อให้ทุกตาราง' : '');
            if (part) b.classList.add('partial');
            chips.append(b);
          }
          const pre = h('span.row', { style: { gap: '4px' } }, ...presets.map(([label, list]) => h('button.btn.sm', { type: 'button', on: { click: () => {
            set.clear();
            for (const p of list === '*' ? s.privs.filter((x) => x !== 'GRANT OPTION' && !/^db_deny/.test(x)) : list) if (s.privs.includes(p)) set.add(p);
            paintScopes();
          } } }, label)));
          scopesEl.append(h('div.usr-scope', h('div.row', h('b', s.label), h('span.grow'), pre), s.help ? h('div.muted', { style: { fontSize: '11px' } }, s.help) : null, chips));
        }
        if (!scopesEl.children.length) scopesEl.append(h('div.muted', { style: { padding: '8px' } }, 'ยังไม่มีสิทธิ์ — ยกเลิก “เฉพาะที่มีสิทธิ์” เพื่อเลือกฐานข้อมูล'));
      }
      paintScopes();
      const save = h('button.btn.primary', { type: 'button', disabled: !!c.readOnly }, icon('save'), isNew ? 'สร้างผู้ใช้' : 'บันทึก');
      save.onclick = async () => {
        const change = { key: d.user.key || '', name: name.value.trim(), host: d.hasHost ? host.value.trim() : '', password: pw.value, options: {}, grant: {}, revoke: {}, addRoles: [], dropRoles: [], future: future.input.checked, createDB: mkDB.input.checked ? newDB.value.trim() : '' };
        if (mkDB.input.checked && !change.createDB) return toast('ใส่ชื่อฐานข้อมูลที่จะสร้าง');
        for (const op of d.options || []) if (op.id in opts && (isNew || opts[op.id] !== op.on)) change.options[op.id] = opts[op.id];
        for (const s of d.scopes || []) {
          const before = new Set(s.granted || []), now = state.get(s.id);
          const add = [...now].filter((p) => !before.has(p)), rem = [...before].filter((p) => !now.has(p));
          if (add.length) change.grant[s.id] = add;
          if (rem.length) change.revoke[s.id] = rem;
        }
        for (const r of roleState) if (!(d.roles || []).includes(r)) change.addRoles.push(r);
        for (const r of d.roles || []) if (!roleState.has(r) && (d.allRoles || []).includes(r)) change.dropRoles.push(r);
        try {
          const plan = await call('PlanUser', o.conn, db, change);
          if (await reviewPlan({ conn: o.conn, db, plan, title: isNew ? 'สร้างผู้ใช้ ' + change.name : 'แก้ผู้ใช้ ' + change.name, okText: isNew ? 'สร้าง' : 'บันทึก' })) {
            toast('บันทึกแล้ว', 'ok');
            if (change.createDB) tree.refreshConn(o.conn);
            const fresh = await call('Users', o.conn, db);
            list.splice(0, list.length, ...fresh);
            const key = fresh.find((u) => u.name === change.name && (!d.hasHost || u.host === (change.host || '%')));
            if (key) open(key);
            else paintList();
          }
        } catch (e) {
          fail(e);
        }
      };
      const drop = isNew ? null : h('button.btn.danger', { type: 'button', disabled: !!c.readOnly, on: { click: async () => {
        try {
          const plan = await call('PlanDropUser', o.conn, db, d.user.key);
          if (await reviewPlan({ conn: o.conn, db, plan, title: 'ลบผู้ใช้ ' + d.user.name, okText: 'ลบผู้ใช้', danger: true, message: 'ผู้ใช้นี้จะเข้าสู่ระบบไม่ได้อีก การเชื่อมต่อที่ใช้บัญชีนี้อยู่จะยังทำงานจนกว่าจะหลุด' })) {
            toast('ลบแล้ว', 'ok');
            const fresh = await call('Users', o.conn, db);
            list.splice(0, list.length, ...fresh);
            current = null;
            clear(right);
            paintList();
          }
        } catch (e) {
          fail(e);
        }
      } } }, icon('trash'), 'ลบผู้ใช้');
      right.append(...[
        h('div.row', h('h3', { style: { margin: '0' } }, isNew ? 'ผู้ใช้ใหม่' : d.user.name + (d.user.host ? '@' + d.user.host : '')), h('span.grow'), drop, save),
        d.user.system ? h('div.box.warn', { style: { fontSize: '12px' } }, 'บัญชีของระบบ — แก้ไขแล้วอาจทำให้เซิร์ฟเวอร์ทำงานผิดปกติ') : null,
        form,
        h('div.row', { style: { margin: '10px 0 4px', gap: '8px', flexWrap: 'wrap' } }, h('b', c.driver === 'mssql' ? 'บทบาทในแต่ละฐานข้อมูล' : 'สิทธิ์'), h('span.grow'), c.driver === 'postgres' ? future : null, patBox, sq, og),
        scopesEl,
        (d.extra || []).length ? h('details', h('summary', `สิทธิ์อื่นที่แก้ที่นี่ไม่ได้ (${d.extra.length}) — ระดับตารางหรือคอลัมน์`), h('pre.sql', d.extra.join(';\n') + ';')) : null,
        ...(d.notes || []).map((n) => h('div.muted', { style: { fontSize: '12px' } }, n))].filter(Boolean));
      (isNew ? name : pw).focus();
    }
    paintList();
    if (o.user) {
      const u = list.find((x) => x.key === o.user);
      if (u) open(u);
    }
  }

  render();
  return {
    el,
    // go switches the sub-tab when the tab is opened again from a menu.
    go(s, oo) {
      if (oo.db) o.db = oo.db;
      o.user = oo.user;
      sub = s;
      SUBS.forEach(([v], i) => subBar.children[i] && subBar.children[i].classList.toggle('on', v === s));
      render();
    },
    onShow() { shown = true; },
    onHide() { shown = false; },
    destroy() { stopTimer(); },
    status() { return []; },
  };
}

// presetsFor gives quick buttons per scope: read, read/write, everything, nothing.
function presetsFor(driver) {
  const none = ['ไม่มี', []];
  if (driver === 'mysql') return [['อ่าน', ['SELECT', 'SHOW VIEW']], ['อ่าน/เขียน', ['SELECT', 'INSERT', 'UPDATE', 'DELETE', 'SHOW VIEW']], ['ทั้งหมด', '*'], none];
  if (driver === 'postgres') return [['อ่าน', ['CONNECT', 'USAGE', 'SELECT']], ['อ่าน/เขียน', ['CONNECT', 'TEMPORARY', 'USAGE', 'SELECT', 'INSERT', 'UPDATE', 'DELETE']], ['ทั้งหมด', '*'], none];
  if (driver === 'mssql') return [['อ่าน', ['ACCESS', 'db_datareader']], ['อ่าน/เขียน', ['ACCESS', 'db_datareader', 'db_datawriter']], ['เจ้าของ', ['ACCESS', 'db_owner']], none];
  return [none];
}

