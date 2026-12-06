// The SQL editor tab: run the statement at the cursor or everything, see
// each result in its own tab, load more rows, export, history, files.
import { h, clear, uid, fmtNum, fmtMs } from '../util.js';
import { icon } from '../icons.js';
import { call, copyText } from '../api.js';
import { toast, fail, confirmBox, modal, select, dragResize } from '../ui.js';
import { Grid } from '../grid.js';
import { createEditor } from '../editor.js';
import { conn, live, setting, saveSetting } from '../state.js';
import * as tree from '../tree.js';
import * as act from '../actions.js';

const DDL_RE = /^\s*(CREATE|ALTER|DROP|RENAME|TRUNCATE|COMMENT)\b/i;

export function queryView(tab, o) {
  const c = conn(tab.conn);
  const session = 'q-' + uid();
  let path = o.path || '';
  let saved = path ? o.sql || '' : '';
  let running = false;
  let results = [];
  let cur = -1; // index into results of the shown result set, -1 = messages
  let lastRun = null;
  let limit = Number(setting('queryLimit', 1000)) || 1000;

  // ---- toolbar ----
  const btn = (ic, text, title, fn, cls = '') => h('button.btn' + cls, { title, on: { click: fn } }, icon(ic), text);
  const bRun = btn('play', 'รัน', 'รันคำสั่งที่เคอร์เซอร์อยู่ หรือส่วนที่เลือก (Ctrl+Enter)', () => run('current'), '.run');
  const bAll = btn('playAll', 'รันทั้งหมด', 'รันทุกคำสั่ง (Ctrl+Shift+Enter หรือ F5)', () => run('all'));
  const bStop = btn('stop', 'หยุด', 'หยุดคำสั่งที่กำลังรัน', () => stop());
  bStop.disabled = true;
  const l = live(tab.conn);
  const dbs = (l && l.databases) || [];
  const dbSel = select([['', '— เลือกฐานข้อมูล —'], ...dbs], tab.db || '', (v) => { tab.setDB(v); loadCompletion(); });
  dbSel.title = 'ฐานข้อมูลที่ใช้รันคำสั่ง';
  dbSel.style.maxWidth = '220px';
  const limSel = select([['100', 'แสดงไม่เกิน 100 แถว'], ['1000', 'แสดงไม่เกิน 1,000 แถว'], ['5000', 'แสดงไม่เกิน 5,000 แถว'], ['20000', 'แสดงไม่เกิน 20,000 แถว']], String(limit), (v) => { limit = Number(v); saveSetting('queryLimit', limit); });
  limSel.title = 'SELECT ที่ไม่มี LIMIT จะถูกจำกัดจำนวนแถวที่ดึงมาแสดง (กด “โหลดเพิ่ม” เพื่อดูต่อ)';
  const toolbar = h('div.toolbar', bRun, bAll, bStop, h('span.sep'), icon('db', 'ico-db'), dbSel, h('span.sep'),
    btn('open', '', 'เปิดไฟล์ SQL', () => openFile(), '.icon'),
    btn('save', '', 'บันทึกเป็นไฟล์ (Ctrl+S)', () => saveFile(), '.icon'),
    btn('history', 'ประวัติ', 'คำสั่งที่เคยรัน', () => showHistory()),
    h('span.grow'), limSel);

  // ---- editor ----
  const edBox = h('div.qeditor');
  const ed = createEditor(edBox, {
    doc: o.sql || '',
    driver: c.driver,
    version: l && l.version,
    onRun: (mode) => run(mode),
    onSave: () => saveFile(),
    onChange: () => tab.setDirty(ed.getText() !== saved && ed.getText().trim() !== ''),
    placeholder: 'พิมพ์คำสั่ง SQL ที่นี่ แล้วกด Ctrl+Enter เพื่อรันคำสั่งที่เคอร์เซอร์อยู่',
  });
  const split = h('div.hsplit', { title: 'ลากเพื่อปรับขนาด' });

  // ---- results ----
  const rtabs = h('div.rtabs');
  const rbody = h('div.rbody');
  const grid = new Grid({ editable: false, sort: 'local', onSelect: () => tab.status() });
  const msgs = h('div.msgs');
  const rinfo = h('div.infobar');
  const results_ = h('div.qresults', rtabs, rbody);
  const qsplit = h('div.qsplit', edBox, split, results_);
  dragResize(split, {
    axis: 'y',
    get: () => edBox.getBoundingClientRect().height,
    set: (v) => { edBox.style.flex = '0 0 ' + Math.max(60, Math.min(v, qsplit.clientHeight - 80)) + 'px'; },
  });
  const el = h('div.pane', toolbar, qsplit);
  el.addEventListener('keydown', (e) => {
    if (e.key === 'Escape' && running) { e.preventDefault(); stop(); }
  });

  showIdle();

  function showIdle() {
    clear(rtabs);
    clear(rbody);
    rbody.append(h('div.msgs', h('div.muted', { style: { padding: '12px 0' } },
      h('div', h('kbd', 'Ctrl'), ' + ', h('kbd', 'Enter'), '  รันคำสั่งที่เคอร์เซอร์อยู่ (หรือส่วนที่เลือก)'),
      h('div', { style: { marginTop: '6px' } }, h('kbd', 'Ctrl'), ' + ', h('kbd', 'Shift'), ' + ', h('kbd', 'Enter'), '  รันทุกคำสั่ง'),
      h('div', { style: { marginTop: '6px' } }, h('kbd', 'Ctrl'), ' + ', h('kbd', 'Space'), '  แนะนำชื่อตารางและคอลัมน์'))));
  }

  async function loadCompletion() {
    if (!tab.db) {
      ed.setSchema({});
      return;
    }
    try {
      ed.setSchema(await call('Completion', tab.conn, tab.db));
    } catch {
      /* completion is optional */
    }
  }

  function setRunning(v) {
    running = v;
    bRun.disabled = v;
    bAll.disabled = v;
    bStop.disabled = !v;
    if (v) {
      clear(rtabs);
      clear(rbody);
      rbody.append(h('div.msgs', h('div.row', h('span.spin', { style: { width: '14px', height: '14px', border: '2px solid var(--line2)', borderTopColor: 'var(--accent)', borderRadius: '50%', animation: 'spin .7s linear infinite' } }), 'กำลังรัน… ', h('span.muted', '(Esc เพื่อหยุด)'))));
    }
  }

  async function run(mode, confirmed) {
    if (running) return;
    const text = ed.getText();
    if (!text.trim()) {
      toast('ยังไม่มีคำสั่งให้รัน');
      return;
    }
    const sel = ed.selection();
    const m = mode === 'current' && !sel.empty ? 'selection' : mode;
    setRunning(true);
    ed.clearMarks();
    const started = performance.now();
    try {
      const r = await call('Run', { conn: tab.conn, db: tab.db || '', session, sql: text, mode: m, cursor: ed.cursor(), selStart: sel.from, selEnd: sel.to, confirmed: !!confirmed, limit });
      if (r.needConfirm) {
        setRunning(false);
        showIdle();
        const ok = await confirmBox({ title: 'ตรวจสอบก่อนรัน', message: 'คำสั่งต่อไปนี้อาจเปลี่ยนแปลงหรือลบข้อมูลจำนวนมาก:', list: r.reasons, okText: 'รันต่อ', danger: true });
        if (ok) return run(mode, true);
        return;
      }
      lastRun = { ms: r.ms || performance.now() - started };
      setRunning(false);
      showResults(r.results || []);
      if (r.db && r.db !== tab.db) {
        tab.setDB(r.db);
        if (![...dbSel.options].some((x) => x.value === r.db)) dbSel.append(h('option', { value: r.db }, r.db));
        dbSel.value = r.db;
        loadCompletion();
      }
      if ((r.results || []).some((x) => !x.error && DDL_RE.test(x.sql))) {
        if (tab.db) tree.loadObjects(tab.conn, tab.db, true);
        if (/^\s*(CREATE|DROP)\s+(DATABASE|SCHEMA)\b/im.test(text)) tree.refreshConn(tab.conn);
        loadCompletion();
      }
    } catch (e) {
      setRunning(false);
      showResults([{ sql: text.slice(0, 2000), error: e.message, start: 0, end: 0, ms: 0 }]);
    }
  }

  async function stop() {
    if (!running) return;
    try {
      await call('Cancel', tab.conn, session);
      toast('ส่งคำสั่งหยุดแล้ว');
    } catch (e) {
      fail(e);
    }
  }

  function showResults(list) {
    results = list;
    ed.mark(list.filter((x) => x.end > x.start).map((x) => ({ from: x.start, to: x.end, err: !!x.error })));
    const sets = list.map((x, i) => (x.hasRows ? i : -1)).filter((i) => i >= 0);
    const hasErr = list.some((x) => x.error);
    clear(rtabs);
    sets.forEach((i, n) => {
      const x = list[i];
      const t = h('div.rtab', { 'data-i': i, title: x.sql }, 'ผลลัพธ์' + (sets.length > 1 ? ' ' + (n + 1) : ''), h('span.muted', ' (' + fmtNum(x.rows.length) + (x.more ? '+' : '') + ')'));
      t.onclick = () => showSet(i);
      rtabs.append(t);
    });
    const mt = h('div.rtab' + (hasErr ? '.err' : ''), { 'data-i': -1 }, hasErr ? 'ข้อผิดพลาด' : 'ข้อความ');
    mt.onclick = () => showSet(-1);
    rtabs.append(mt);
    showSet(hasErr || !sets.length ? -1 : sets[0]);
  }

  function showSet(i) {
    cur = i;
    for (const t of rtabs.children) t.classList.toggle('on', +t.dataset.i === i);
    clear(rbody);
    if (i < 0) {
      renderMessages();
      rbody.append(msgs);
    } else {
      const x = results[i];
      grid.setData({ columns: x.columns || [], rows: x.rows || [], empty: 'ไม่มีแถวที่ตรงกับคำสั่ง' });
      rbody.append(grid.el, rinfo);
      renderInfo();
    }
    tab.status();
  }

  function renderInfo() {
    const x = results[cur];
    clear(rinfo);
    rinfo.append(h('span', fmtNum(x.rows.length) + ' แถว' + (x.more ? ' (ยังมีอีก)' : '')), h('span', fmtMs(x.ms)));
    if (x.more && x.limited) {
      rinfo.append(h('button.btn.line', { style: { height: '22px' }, on: { click: (e) => loadMore(e.currentTarget) } }, icon('down'), 'โหลดเพิ่ม'));
    } else if (x.more) {
      rinfo.append(h('span.muted', 'แสดง ' + fmtNum(x.rows.length) + ' แถวแรก — ใส่ LIMIT/OFFSET เองเพื่อดูส่วนที่เหลือ'));
    }
    rinfo.append(h('span.grow'),
      h('button.btn', { style: { height: '22px' }, title: 'คัดลอกคำสั่งนี้', on: { click: () => copyText(x.original || x.sql).then(() => toast('คัดลอกแล้ว')) } }, icon('copy'), 'SQL'),
      h('button.btn', { style: { height: '22px' }, title: 'ส่งออกผลลัพธ์ทั้งหมดของคำสั่งนี้เป็นไฟล์', on: { click: () => act.exportTable({ conn: tab.conn, db: tab.db, sql: x.original || x.sql }) } }, icon('download'), 'ส่งออก'));
  }

  async function loadMore(b) {
    const x = results[cur];
    b.disabled = true;
    try {
      const r = await call('RunPage', { conn: tab.conn, db: tab.db || '', session, sql: x.original, limit: x.limit || limit, offset: x.rows.length });
      const add = r.rows || [];
      x.more = r.more;
      grid.appendRows(add);
      // keep the tab label in step
      const t = rtabs.querySelector(`[data-i="${cur}"] .muted`);
      if (t) t.textContent = ' (' + fmtNum(x.rows.length) + (x.more ? '+' : '') + ')';
      renderInfo();
      tab.status();
    } catch (e) {
      fail(e);
      b.disabled = false;
    }
  }

  function renderMessages() {
    clear(msgs);
    if (!results.length) {
      msgs.append(h('div.muted', 'ไม่มีผลลัพธ์'));
      return;
    }
    let ok = 0, bad = 0, affected = 0;
    for (const x of results) {
      if (x.error) bad++;
      else ok++;
      affected += x.affected || 0;
    }
    msgs.append(h('div.m', h('b', bad ? `สำเร็จ ${ok} คำสั่ง ผิดพลาด ${bad} คำสั่ง` : `สำเร็จทั้งหมด ${ok} คำสั่ง`),
      lastRun ? h('span.muted', '  เวลารวม ' + fmtMs(lastRun.ms)) : null,
      bad && results.length > 1 ? h('div.muted', 'หยุดที่คำสั่งที่ผิดพลาด คำสั่งถัดจากนั้นยังไม่ได้รัน') : null));
    for (const x of results) {
      let what;
      if (x.error) what = h('div.err', icon('alert'), ' ', x.error);
      else if (x.hasRows) what = h('div.ok', icon('check'), ' ได้ ' + fmtNum(x.rows.length) + (x.more ? '+' : '') + ' แถว');
      else what = h('div.ok', icon('check'), ' สำเร็จ' + (x.affected ? ' — มีผลกับ ' + fmtNum(x.affected) + ' แถว' : '') + (x.insertId ? ' (id ล่าสุด ' + x.insertId + ')' : ''));
      const sql = (x.sql || '').trim();
      msgs.append(h('div.m', h('div.row', what, h('span.grow'), h('span.muted', fmtMs(x.ms))), h('pre', sql.length > 600 ? sql.slice(0, 600) + '…' : sql)));
    }
  }

  // ---- files & history ----

  async function openFile() {
    try {
      const p = await call('PickOpenPath', 'เปิดไฟล์ SQL', [{ name: 'SQL', pattern: '*.sql;*.sql.gz;*.txt' }]);
      if (!p) return;
      const text = await call('ReadText', p);
      const name = p.split('/').pop();
      if (ed.getText().trim() && ed.getText() !== saved) {
        act.newQuery({ conn: tab.conn, db: tab.db, sql: text, path: p, title: name });
        return;
      }
      ed.setText(text);
      path = p;
      saved = text;
      tab.setTitle(name);
      tab.setDirty(false);
    } catch (e) {
      fail(e);
    }
  }

  async function saveFile() {
    const text = ed.getText();
    try {
      let p = path;
      if (p) await call('WriteText', p, text);
      else {
        p = await call('SaveText', 'บันทึกคำสั่ง SQL', (tab.title.replace(/[^\p{L}\p{N}_-]+/gu, '_') || 'query') + '.sql', text);
        if (!p) return false;
      }
      path = p;
      saved = text;
      tab.setTitle(p.split('/').pop());
      tab.setDirty(false);
      toast('บันทึกที่ ' + p, 'ok');
      return true;
    } catch (e) {
      fail(e);
      return false;
    }
  }

  async function showHistory() {
    const q = h('input.inp', { type: 'search', placeholder: 'ค้นหาในประวัติ…', style: { width: '100%' } });
    const list = h('div.list.hist', { style: { maxHeight: '55vh' } });
    const all = h('label.chk', h('input', { type: 'checkbox' }), 'ทุกการเชื่อมต่อ');
    const load = async () => {
      const items = await call('History', all.firstChild.checked ? '' : tab.conn, q.value.trim());
      clear(list);
      if (!items.length) list.append(h('div.li.muted', 'ไม่มีประวัติ'));
      for (const it of items) {
        const row = h('div.li', { title: 'คลิกเพื่อใส่ในตัวแก้ · ดับเบิลคลิกเพื่อใส่แล้วปิด' },
          h('pre', it.sql),
          h('div.meta', h('span', new Date(it.time).toLocaleString('th-TH')), it.db ? h('span', it.db) : null, it.error ? h('span.err', 'ผิดพลาด') : h('span', fmtMs(it.ms)), it.rows ? h('span', fmtNum(it.rows) + ' แถว') : null));
        row.onclick = () => { ed.insert(it.sql.trim() + (/;\s*$/.test(it.sql) ? '\n' : ';\n')); toast('ใส่คำสั่งในตัวแก้แล้ว'); };
        row.ondblclick = () => m.close();
        list.append(row);
      }
    };
    q.oninput = () => load().catch(fail);
    all.firstChild.onchange = () => load().catch(fail);
    const m = modal({ title: 'ประวัติคำสั่ง', icon: 'history', wide: true, body: h('div.col', h('div.row', q, all), list), buttons: [
      { text: 'ล้างประวัติการเชื่อมต่อนี้', close: false, onClick: async () => {
        if (await confirmBox({ title: 'ล้างประวัติ', message: 'ลบประวัติ SQL ของ ' + c.name + ' ทั้งหมด?', okText: 'ล้างประวัติ', danger: true })) {
          await call('ClearHistory', tab.conn);
          await load();
        }
        return false;
      } },
      { text: 'ปิด', cls: 'primary', primary: true },
    ] });
    load().catch(fail);
  }

  loadCompletion();
  if (o.run) setTimeout(() => run('all'), 0);
  setTimeout(() => ed.focus(), 0);
  if (path) tab.setDirty(false);

  return {
    el,
    onShow() {
      setTimeout(() => ed.focus(), 0);
    },
    async canClose() {
      const text = ed.getText();
      if (!text.trim() || text === saved) return true;
      const m = modal({
        title: 'ปิดแท็บ “' + tab.title + '”',
        body: h('div', 'คำสั่งในแท็บนี้ยังไม่ได้บันทึกเป็นไฟล์ (คำสั่งที่รันแล้วยังดูได้ใน “ประวัติ”)'),
        buttons: [
          { text: 'ยกเลิก', value: false },
          { text: 'ปิดโดยไม่บันทึก', cls: 'danger', value: true },
          { text: 'บันทึก', cls: 'primary', primary: true, onClick: () => saveFile().then((ok) => ok || false) },
        ],
      });
      return (await m.done) === true;
    },
    destroy() {
      grid.destroy();
      ed.destroy();
      call('CloseSession', tab.conn, session).catch(() => {});
    },
    status() {
      if (cur >= 0 && results[cur]) {
        const x = results[cur];
        const out = [];
        if (grid.act && x.rows.length) {
          const s = grid.selection();
          const nr = s.r1 - s.r0 + 1, nc = s.c1 - s.c0 + 1;
          if (nr > 1 || nc > 1) out.push(`เลือก ${fmtNum(nr)}×${nc}`);
        }
        out.push(fmtNum(x.rows.length) + ' แถว', fmtMs(x.ms));
        return out;
      }
      return lastRun ? ['เวลา ' + fmtMs(lastRun.ms)] : [];
    },
  };
}
