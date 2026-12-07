// The object tree: connections → databases → [schemas] → groups → objects.
// It is drawn as a flat list of rows and only the rows on screen exist in
// the DOM, so a database with thousands of tables stays quick.
import { h, clear, on, emit, debounce } from './util.js';
import { icon, kindIco } from './icons.js';
import { menu, seg } from './ui.js';
import { call, copyText } from './api.js';
import { state, conn, live, connect, isConnecting, systemDatabases, setting, saveSetting, defaultSchema, hasSchemas } from './state.js';
import * as act from './actions.js';

const RH = 26;
const SEP = '\u0001';
const GROUPS = [
  ['table', 'ตาราง'],
  ['view', 'วิว'],
  ['matview', 'Materialized view'],
  ['function', 'ฟังก์ชัน'],
  ['procedure', 'โพรซีเยอร์'],
  ['trigger', 'ทริกเกอร์'],
  ['event', 'อีเวนต์'],
  ['sequence', 'ซีเควนซ์'],
];

const opened = new Set();
const errors = new Map(); // key -> message
const objects = new Map(); // conn SEP db -> {loading, list}
let selKey = null;
let filter = '';
// The search box looks for tables (and other objects) or for databases.
// Searching databases leaves their contents unfiltered, so a database found
// that way opens like any other.
let mode = 'obj'; // obj | db
let rows = [];
let treeEl, innerEl;

const k = (...p) => p.join(SEP);

export function initTree(side) {
  mode = setting('treeSearch', 'obj') === 'db' ? 'db' : 'obj';
  const ph = () => (mode === 'db' ? 'ค้นหาฐานข้อมูล…' : 'ค้นหาตาราง…') + ' (Ctrl+F)';
  const inp = h('input.inp', { type: 'search', placeholder: ph(), spellcheck: false });
  inp.addEventListener('input', debounce(() => { filter = inp.value.trim().toLowerCase(); render(); }, 120));
  inp.addEventListener('keydown', (e) => {
    if (e.key === 'ArrowDown') { e.preventDefault(); treeEl.focus(); if (rows.length) select(rows[0].key); }
    if (e.key === 'Escape') { inp.value = ''; filter = ''; render(); treeEl.focus(); }
  });
  const setMode = (v) => {
    mode = v;
    modeSeg.set(v);
    saveSetting('treeSearch', v);
    inp.placeholder = ph();
    render();
    inp.focus();
  };
  const modeSeg = seg([['obj', 'ตาราง'], ['db', 'ฐานข้อมูล']], mode, setMode);
  modeSeg.classList.add('small');
  modeSeg.title = 'ค้นหาอะไร — กด Ctrl+F ซ้ำในช่องค้นหาเพื่อสลับ';
  side.append(h('div.side-head',
    h('div.row', inp, h('button.btn.icon.line', { title: 'การเชื่อมต่อใหม่', on: { click: () => act.newConnection() } }, icon('plus'))),
    modeSeg));
  treeEl = h('div.tree', { tabindex: 0 });
  innerEl = h('div', { style: { position: 'relative' } });
  treeEl.append(innerEl);
  side.append(treeEl);
  treeEl.addEventListener('scroll', () => paint(), { passive: true });
  new ResizeObserver(() => paint()).observe(treeEl);
  treeEl.addEventListener('mousedown', onMouse);
  treeEl.addEventListener('dblclick', onDbl);
  treeEl.addEventListener('contextmenu', onContext);
  treeEl.addEventListener('keydown', onKey);
  document.addEventListener('keydown', (e) => {
    if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'f' && !e.defaultPrevented && !document.querySelector('.overlay')) {
      if (document.activeElement && document.activeElement.closest('.cm-editor')) return;
      e.preventDefault();
      if (document.activeElement === inp) return setMode(mode === 'obj' ? 'db' : 'obj');
      inp.focus();
      inp.select();
    }
  });
  on('conns', render);
  on('live', render);
  on('connecting', render);
  render();
}

// ---- data ----

export function objectsOf(id, db) {
  const o = objects.get(k(id, db));
  return o && o.list ? o.list : null;
}

export async function loadObjects(id, db, force) {
  const key = k(id, db);
  const cur = objects.get(key);
  if (cur && (cur.loading || (cur.list && !force))) return cur.loading || cur.list;
  const entry = { loading: null, list: cur ? cur.list : null };
  objects.set(key, entry);
  errors.delete(k('d', id, db));
  entry.loading = call('Objects', id, db).then((list) => {
    entry.list = list;
    return list;
  }).catch((e) => {
    errors.set(k('d', id, db), e.message);
    entry.list = null;
    return [];
  }).finally(() => {
    entry.loading = null;
    render();
    emit('objects', { conn: id, db });
  });
  render();
  return entry.loading;
}

export async function refreshDB(id, db) {
  if (opened.has(k('d', id, db)) || objects.has(k(id, db))) await loadObjects(id, db, true);
}

export async function refreshConn(id) {
  errors.delete(k('c', id));
  for (const key of [...objects.keys()]) if (key.startsWith(id + SEP)) objects.delete(key);
  const l = live(id);
  if (l) {
    try {
      l.databases = await call('Databases', id);
    } catch (e) {
      errors.set(k('c', id), e.message);
    }
    for (const db of l.databases || []) if (opened.has(k('d', id, db))) loadObjects(id, db, true);
  }
  render();
}

export async function expandConn(id) {
  opened.add(k('c', id));
  errors.delete(k('c', id));
  render();
  try {
    const l = await connect(id);
    const c = conn(id);
    // Open the one database there is (SQLite, or a connection with a default database).
    const dbs = l.databases || [];
    const target = c && c.database && dbs.includes(c.database) ? c.database : dbs.length === 1 ? dbs[0] : null;
    if (target) expandDB(id, target);
  } catch (e) {
    errors.set(k('c', id), e.message);
  }
  render();
}

/** reveal(id) selects a connection's row and scrolls it into view. */
export function reveal(id) {
  render();
  select(k('c', id));
}

export function expandDB(id, db) {
  const dk = k('d', id, db);
  if (!opened.has(dk)) {
    opened.add(dk);
    const c = conn(id);
    const ds = c && defaultSchema[c.driver];
    if (ds) opened.add(k('s', id, db, ds)), opened.add(k('g', id, db, ds, 'table'));
    else opened.add(k('g', id, db, '', 'table'));
  }
  loadObjects(id, db);
  render();
}

/** Loads the object lists of several databases, three at a time, so the table search reaches them. */
async function loadMany(id, dbs) {
  let i = 0;
  const worker = async () => {
    while (i < dbs.length) await loadObjects(id, dbs[i++]);
  };
  await Promise.all([worker(), worker(), worker()]);
}

// ---- flatten ----

const has = (name, f) => !f || name.toLowerCase().includes(f);

// f filters object names; '' shows everything.
function groupRows(out, c, db, schema, list, depth, f) {
  for (const [kind, label] of GROUPS) {
    const items = list.filter((o) => o.kind === kind && (!hasSchemas(c.driver) || o.schema === schema));
    if (!items.length) continue;
    const shown = items.filter((o) => has(o.name, f));
    if (f && !shown.length) continue;
    const gk = k('g', c.id, db, schema, kind);
    const isOpen = !!f || opened.has(gk);
    out.push({ key: gk, depth, type: 'group', label, ico: ['folder', ''], count: f ? shown.length + '/' + items.length : items.length, open: isOpen, conn: c.id, db, schema, kind });
    if (!isOpen) continue;
    for (const o of shown) {
      out.push({ key: k('o', c.id, db, o.schema || '', kind, o.name, o.ident || o.args || ''), depth: depth + 1, type: 'obj', label: o.name, sub: o.args !== undefined && (kind === 'function' || kind === 'procedure') ? '(' + o.args + ')' : o.table ? o.table : '', ico: kind, open: null, conn: c.id, db, schema: o.schema || '', obj: o, tip: o.comment });
    }
  }
}

function hasMatch(list, f, schema) {
  return list.some((o) => o.kind !== 'schema' && (schema === undefined || o.schema === schema) && has(o.name, f));
}

function flatten() {
  const out = [];
  let lastGroup = null;
  const groups = new Set(state.conns.map((c) => c.group || ''));
  const useGroups = groups.size > 1 || (groups.size === 1 && !groups.has(''));
  const fo = mode === 'obj' ? filter : ''; // filter on object names
  let offline = 0;
  for (const c of state.conns) {
    const depth0 = useGroups ? 1 : 0;
    const l = live(c.id);
    const ck = k('c', c.id);
    const cOpen = opened.has(ck);
    // Searching databases: a connection whose own name matches shows all of its databases.
    const cHit = mode === 'db' && !!filter && has(c.name, filter);
    const fd = mode === 'db' && !cHit ? filter : ''; // filter on database names
    const forced = !!(fo || fd);
    let sub = [];
    if (cOpen || forced) {
      if (errors.has(ck) && cOpen) sub.push({ key: ck + SEP + 'err', depth: depth0 + 1, type: 'msg', label: errors.get(ck) });
      if (l) {
        const sys = systemDatabases[c.driver] || [];
        const dbs = [...(l.databases || [])].sort((a, b) => (sys.includes(a) ? 1 : 0) - (sys.includes(b) ? 1 : 0));
        const unsearched = [];
        for (const db of dbs) {
          const dk = k('d', c.id, db);
          const ob = objects.get(k(c.id, db));
          const list = ob && ob.list;
          if (fd && !has(db, fd)) continue;
          let dOpen = opened.has(dk);
          if (fo) {
            if (!list) {
              if (ob && ob.loading) sub.push({ key: dk, depth: depth0 + 1, type: 'db', label: db, ico: 'database', open: false, spin: true, conn: c.id, db, sys: sys.includes(db) });
              else if (!sys.includes(db)) unsearched.push(db);
              continue;
            }
            if (!hasMatch(list, fo)) continue;
            dOpen = true;
          }
          sub.push({ key: dk, depth: depth0 + 1, type: 'db', label: db, ico: 'database', open: dOpen, spin: ob && !!ob.loading, conn: c.id, db, sys: sys.includes(db) });
          if (!dOpen) continue;
          if (errors.has(dk)) sub.push({ key: dk + SEP + 'err', depth: depth0 + 2, type: 'msg', label: errors.get(dk) });
          if (!list) continue;
          if (hasSchemas(c.driver)) {
            for (const s of list.filter((o) => o.kind === 'schema')) {
              const sk = k('s', c.id, db, s.name);
              if (fo && !hasMatch(list, fo, s.name)) continue;
              const sOpen = opened.has(sk) || !!fo;
              const n = list.filter((o) => o.schema === s.name && o.kind !== 'schema').length;
              sub.push({ key: sk, depth: depth0 + 2, type: 'schema', label: s.name, ico: 'schema', open: sOpen, count: n || '', conn: c.id, db, schema: s.name });
              if (sOpen) groupRows(sub, c, db, s.name, list, depth0 + 3, fo);
            }
          } else groupRows(sub, c, db, '', list, depth0 + 2, fo);
        }
        if (fo && unsearched.length) {
          sub.push({ key: ck + SEP + 'more', depth: depth0 + 1, type: 'more', label: `ค้นในอีก ${unsearched.length} ฐานข้อมูลที่ยังไม่ได้เปิด`, conn: c.id, dbs: unsearched });
        }
      } else if (filter && !cHit) offline++;
    }
    if (filter && !cHit && !sub.some((r) => r.type === 'obj' || r.type === 'db' || r.type === 'more')) continue;
    if (useGroups && (c.group || '') !== lastGroup) {
      lastGroup = c.group || '';
      const fk = k('f', lastGroup);
      out.push({ key: fk, depth: 0, type: 'folder', label: lastGroup || 'ไม่มีกลุ่ม', ico: ['folder', ''], open: !opened.has(fk + SEP + 'closed') });
    }
    if (useGroups && opened.has(k('f', c.group || '') + SEP + 'closed')) continue;
    const showSub = cOpen || (forced && sub.length > 0);
    out.push({ key: ck, depth: depth0, type: 'conn', label: c.name, open: showSub, conn: c.id, spin: isConnecting(c.id), c, on: !!l });
    if (showSub) out.push(...sub);
  }
  if (offline) out.push({ key: 'note' + SEP + 'offline', depth: 0, type: 'note', label: `ไม่ได้ค้นใน ${offline} การเชื่อมต่อที่ยังไม่ได้เชื่อมต่อ` });
  return out;
}

// ---- drawing ----

let paintKey = '';
export function render() {
  if (!treeEl) return;
  rows = flatten();
  if (selKey && !rows.some((r) => r.key === selKey)) selKey = null;
  innerEl.style.height = rows.length * RH + 8 + 'px';
  paintKey = '';
  paint(true);
}

function paint(force) {
  const top = treeEl.scrollTop, hgt = treeEl.clientHeight || 800;
  const r0 = Math.max(0, Math.floor(top / RH) - 5), r1 = Math.min(rows.length, Math.ceil((top + hgt) / RH) + 5);
  const key = r0 + ':' + r1;
  if (!force && key === paintKey) return;
  paintKey = key;
  clear(innerEl);
  if (filter && rows.every((r) => r.type === 'note')) {
    innerEl.append(h('div.empty', h('div', 'ไม่พบ' + (mode === 'db' ? 'ฐานข้อมูล' : 'ตาราง') + ' “' + filter + '”'),
      ...rows.map((r) => h('div.muted', { style: { fontSize: '12px', marginTop: '6px' } }, r.label))));
    return;
  }
  if (!rows.length) {
    innerEl.append(h('div.empty', filter ? 'ไม่พบ “' + filter + '”' : h('div.col', { style: { alignItems: 'center' } },
      h('div', 'ยังไม่มีการเชื่อมต่อ'),
      h('button.btn.primary', { on: { click: () => act.newConnection() } }, icon('plus'), 'เพิ่มการเชื่อมต่อ'))));
    return;
  }
  for (let i = r0; i < r1; i++) innerEl.append(rowEl(rows[i], i));
}

function highlight(label, r) {
  if (!filter || !(mode === 'obj' ? r.type === 'obj' : r.type === 'db' || r.type === 'conn')) return label;
  const i = label.toLowerCase().indexOf(filter);
  if (i < 0) return label;
  return [label.slice(0, i), h('mark', label.slice(i, i + filter.length)), label.slice(i + filter.length)];
}

function rowEl(r, i) {
  const pad = 4 + r.depth * 14;
  const style = { position: 'absolute', left: '0', right: '0', top: 4 + i * RH + 'px', paddingLeft: pad + 'px' };
  if (r.type === 'msg') {
    return h('div.tn', { style: { ...style, height: 'auto', whiteSpace: 'normal' }, 'data-i': i, title: r.label }, h('span.tw'), h('span.lbl.err', { style: { fontSize: '12px' } }, r.label));
  }
  if (r.type === 'more' || r.type === 'note') {
    return h('div.tn.' + r.type + (r.key === selKey ? '.sel' : ''), { style, 'data-i': i, title: r.type === 'more' ? 'คลิกเพื่อโหลดรายการตารางของฐานข้อมูลเหล่านี้แล้วค้นต่อ' : r.label },
      h('span.tw'), icon(r.type === 'more' ? 'search' : 'info', 'muted'), h('span.lbl', r.label));
  }
  const tw = h('span.tw', r.open === null ? null : icon('chevron'));
  let ico;
  if (r.type === 'conn') ico = h('span.dot' + (r.on ? '.on' : ''), { style: r.c.color ? { '--c': r.c.color } : {} });
  else if (Array.isArray(r.ico)) ico = icon(r.ico[0], r.ico[1]);
  else ico = kindIco(r.ico);
  const el = h('div.tn' + (r.open ? '.open' : '') + (r.key === selKey ? '.sel' : '') + (r.sys ? '.sys' : ''), { style, 'data-i': i, title: r.tip || (r.type === 'conn' ? connTip(r.c) : r.label) },
    tw, r.spin ? h('span.spin') : ico,
    h('span.lbl', highlight(r.label, r), r.sub ? h('span.muted', { style: { fontSize: '11px' } }, ' ' + r.sub) : null),
    r.type === 'conn' && r.c.env === 'prod' ? h('span.env.prod', 'PROD') : null,
    r.type === 'conn' && r.c.env === 'test' ? h('span.env.test', 'TEST') : null,
    r.type === 'conn' && r.c.readOnly ? icon('shield', 'muted') : null,
    r.count !== undefined && r.count !== '' ? h('span.cnt', String(r.count)) : null);
  return el;
}

function connTip(c) {
  const where = c.driver === 'sqlite' ? c.path : (c.user ? c.user + '@' : '') + c.host + (c.port ? ':' + c.port : '');
  const via = c.via === 'ssh' ? ' ผ่าน SSH ' + c.ssh.host : c.via === 'http' ? ' ผ่าน ' + c.http.url : '';
  return c.name + '\n' + where + via;
}

// ---- interaction ----

function rowAt(target) {
  const el = target.closest && target.closest('.tn');
  if (!el) return null;
  return rows[+el.dataset.i] || null;
}

function select(key) {
  selKey = key;
  // Only move the highlight: rebuilding the rows here would swallow double-clicks.
  for (const el of innerEl.children) {
    const r = rows[+el.dataset.i];
    el.classList.toggle('sel', !!r && r.key === key);
  }
  const i = rows.findIndex((r) => r.key === key);
  if (i >= 0) {
    const top = 4 + i * RH;
    if (top < treeEl.scrollTop) treeEl.scrollTop = top - 4;
    else if (top + RH > treeEl.scrollTop + treeEl.clientHeight) treeEl.scrollTop = top + RH - treeEl.clientHeight + 4;
  }
  emit('treeSelect', current());
}

/** current() → {conn, db, schema, obj} of the selected row. */
export function current() {
  const r = rows.find((x) => x.key === selKey);
  if (!r) return {};
  return { conn: r.conn, db: r.db, schema: r.schema, obj: r.obj, kind: r.kind, type: r.type };
}

function toggle(r) {
  if (r.open === null || r.type === 'msg') return;
  if (r.type === 'folder') {
    const ck = r.key + SEP + 'closed';
    if (opened.has(ck)) opened.delete(ck);
    else opened.add(ck);
    render();
    return;
  }
  if (r.open) {
    opened.delete(r.key);
    render();
    return;
  }
  if (r.type === 'conn') expandConn(r.conn);
  else if (r.type === 'db') expandDB(r.conn, r.db);
  else {
    opened.add(r.key);
    // A schema opens with its tables showing, like a database does.
    if (r.type === 'schema' && !opened.has(r.key + SEP + 'seen')) {
      opened.add(r.key + SEP + 'seen');
      opened.add(k('g', r.conn, r.db, r.schema, 'table'));
    }
    render();
  }
}

function activate(r) {
  if (r.type === 'more') {
    loadMany(r.conn, r.dbs);
    return;
  }
  if (r.type === 'note') return;
  if (r.type === 'obj') {
    const o = r.obj;
    if (o.kind === 'table' || o.kind === 'view' || o.kind === 'matview') act.openData({ conn: r.conn, db: r.db, schema: o.schema || '', name: o.name, kind: o.kind });
    else act.openDDL({ conn: r.conn, db: r.db, obj: o });
  } else toggle(r);
}

function onMouse(e) {
  const r = rowAt(e.target);
  if (!r || r.type === 'msg') return;
  if (r.type === 'more' || r.type === 'note') {
    if (e.button === 0) activate(r);
    return;
  }
  if (e.button === 0 && e.target.closest('.tw')) {
    e.preventDefault();
    select(r.key);
    toggle(r);
    treeEl.focus();
    return;
  }
  if (e.button === 0 || e.button === 2) select(r.key);
}

function onDbl(e) {
  const r = rowAt(e.target);
  if (!r || r.type === 'msg' || r.type === 'more' || r.type === 'note' || e.target.closest('.tw')) return;
  activate(r);
}

function onKey(e) {
  if (!rows.length) return;
  let i = rows.findIndex((r) => r.key === selKey);
  const r = rows[i];
  const go = (j) => {
    j = Math.max(0, Math.min(rows.length - 1, j));
    while (rows[j] && rows[j].type === 'msg' && j > 0) j--;
    select(rows[j].key);
  };
  switch (e.key) {
    case 'ArrowDown': e.preventDefault(); go(i < 0 ? 0 : i + 1 + (rows[i + 1] && rows[i + 1].type === 'msg' ? 1 : 0)); break;
    case 'ArrowUp': e.preventDefault(); go(i < 0 ? 0 : i - 1); break;
    case 'Home': e.preventDefault(); go(0); break;
    case 'End': e.preventDefault(); go(rows.length - 1); break;
    case 'ArrowRight':
      e.preventDefault();
      if (r && r.open === false) toggle(r);
      else if (r && r.open) go(i + 1);
      break;
    case 'ArrowLeft':
      e.preventDefault();
      if (r && r.open) toggle(r);
      else if (r) {
        for (let j = i - 1; j >= 0; j--) if (rows[j].depth < r.depth) { go(j); break; }
      }
      break;
    case 'Enter': e.preventDefault(); if (r) activate(r); break;
    case 'F5': e.preventDefault(); if (r) refreshRow(r); break;
    case 'ContextMenu': {
      e.preventDefault();
      const el = innerEl.querySelector('.tn.sel');
      if (el && r) showMenu(r, el.getBoundingClientRect().left + 30, el.getBoundingClientRect().bottom);
      break;
    }
  }
}

function refreshRow(r) {
  if (r.type === 'conn') return refreshConn(r.conn);
  if (r.db) return loadObjects(r.conn, r.db, true);
}

function onContext(e) {
  const r = rowAt(e.target);
  e.preventDefault();
  if (!r) {
    menu(e.clientX, e.clientY, [{ label: 'การเชื่อมต่อใหม่', icon: 'plus', action: () => act.newConnection() }]);
    return;
  }
  showMenu(r, e.clientX, e.clientY);
}

function showMenu(r, x, y) {
  const c = conn(r.conn);
  const l = c && live(c.id);
  const ro = c && c.readOnly;
  let items = [];
  if (r.type === 'folder' || r.type === 'more' || r.type === 'note' || r.type === 'msg') return;
  if (r.type === 'conn') {
    items = [
      l ? { label: 'ตัดการเชื่อมต่อ', icon: 'unplug', action: () => act.disconnectConn(c.id) } : { label: 'เชื่อมต่อ', icon: 'plug', action: () => expandConn(c.id) },
      { label: 'คิวรีใหม่', icon: 'query', key: 'Ctrl+T', action: () => act.newQuery({ conn: c.id }) },
      c.driver !== 'sqlite' ? { label: 'จัดการเซิร์ฟเวอร์ (สถานะ การเชื่อมต่อ ค่าตั้ง)', icon: 'server', action: () => act.openServer({ conn: c.id }) } : null,
      c.driver !== 'sqlite' ? { label: 'ผู้ใช้และสิทธิ์…', icon: 'users', action: () => act.openServer({ conn: c.id, sub: 'users' }) } : null,
      c.driver !== 'sqlite' ? { label: 'สร้างฐานข้อมูลใหม่…', icon: 'db', disabled: ro, action: () => act.createDatabase(c.id) } : null,
      { label: 'รีเฟรช', icon: 'refresh', key: 'F5', action: () => refreshConn(c.id) },
      '-',
      { label: 'แก้ไขการเชื่อมต่อ…', icon: 'edit', action: () => act.editConnection(c.id) },
      { label: 'เปลี่ยนชื่อการเชื่อมต่อ…', icon: 'edit', action: () => act.renameConnection(c.id) },
      { label: 'ทำสำเนา', icon: 'copy', action: () => act.duplicateConnection(c.id) },
      c.via === 'http' ? '-' : null,
      c.via === 'http' ? { label: 'ข้อมูล tunnel บนเซิร์ฟเวอร์', icon: 'globe', action: () => act.tunnelInfo(c.id) } : null,
      c.via === 'http' ? { label: 'ลบไฟล์ tunnel ออกจากเซิร์ฟเวอร์…', icon: 'trash', danger: true, action: () => act.removeTunnel(c.id) } : null,
      '-',
      { label: 'ลบการเชื่อมต่อ…', icon: 'trash', danger: true, action: () => act.deleteConnection(c.id) },
    ];
  } else if (r.type === 'db') {
    items = [
      { label: 'คิวรีใหม่', icon: 'query', key: 'Ctrl+T', action: () => act.newQuery({ conn: r.conn, db: r.db }) },
      { label: 'สร้างตารางใหม่', icon: 'plus', disabled: ro, action: () => act.newTable({ conn: r.conn, db: r.db, schema: defaultSchema[c.driver] || '' }) },
      hasSchemas(c.driver) ? { label: 'สร้าง schema…', icon: 'schema', disabled: ro, action: () => act.createSchema(r.conn, r.db) } : null,
      '-',
      { label: 'นำเข้าไฟล์ SQL / CSV…', icon: 'upload', disabled: ro, action: () => act.importInto({ conn: r.conn, db: r.db }) },
      { label: 'สำรองฐานข้อมูล (dump)…', icon: 'archive', action: () => act.dumpDatabase({ conn: r.conn, db: r.db }) },
      { label: 'โอน/สำเนาไปยังที่อื่น…', icon: 'transfer', action: () => act.transferData({ conn: r.conn, db: r.db }) },
      { label: 'เครื่องมือ: ตรวจสอบ ซ่อม บีบอัด เปลี่ยน engine/collation…', icon: 'wrench', action: () => act.maintenance({ conn: r.conn, db: r.db }) },
      { label: 'ER diagram', icon: 'erd', action: () => act.openERD({ conn: r.conn, db: r.db }) },
      c.driver !== 'sqlite' ? { label: 'ผู้ใช้และสิทธิ์…', icon: 'users', action: () => act.openServer({ conn: r.conn, sub: 'users', db: r.db }) } : null,
      '-',
      { label: 'รีเฟรช', icon: 'refresh', key: 'F5', action: () => loadObjects(r.conn, r.db, true) },
      { label: 'คัดลอกชื่อ', icon: 'copy', action: () => copyText(r.db) },
      c.driver !== 'sqlite' ? { label: 'เปลี่ยนชื่อฐานข้อมูล…', icon: 'edit', disabled: ro, action: () => act.renameDatabase(r.conn, r.db) } : null,
      c.driver !== 'sqlite' ? '-' : null,
      c.driver !== 'sqlite' ? { label: 'ลบฐานข้อมูล…', icon: 'trash', danger: true, disabled: ro, action: () => act.dropDatabase(r.conn, r.db) } : null,
    ];
  } else if (r.type === 'schema') {
    items = [
      { label: 'คิวรีใหม่', icon: 'query', action: () => act.newQuery({ conn: r.conn, db: r.db, sql: c.driver === 'postgres' && r.schema !== 'public' ? 'SET search_path TO ' + r.schema + ';\n' : '' }) },
      { label: 'สร้างตารางใหม่', icon: 'plus', disabled: ro, action: () => act.newTable({ conn: r.conn, db: r.db, schema: r.schema }) },
      { label: 'ER diagram ของ schema นี้', icon: 'erd', action: () => act.openERD({ conn: r.conn, db: r.db, schema: r.schema }) },
      { label: 'รีเฟรช', icon: 'refresh', action: () => loadObjects(r.conn, r.db, true) },
      '-',
      c.driver === 'postgres' ? { label: 'เปลี่ยนชื่อ schema…', icon: 'edit', disabled: ro, action: () => act.renameObject(r.conn, r.db, { kind: 'schema', name: r.schema, schema: r.schema }) } : null,
      { label: 'ลบ schema…', icon: 'trash', danger: true, disabled: ro, action: () => act.dropObject(r.conn, r.db, { kind: 'schema', name: r.schema, schema: r.schema }) },
    ];
  } else if (r.type === 'group') {
    items = [
      r.kind === 'table' ? { label: 'สร้างตารางใหม่', icon: 'plus', disabled: ro, action: () => act.newTable({ conn: r.conn, db: r.db, schema: r.schema }) } : null,
      { label: 'รีเฟรช', icon: 'refresh', action: () => loadObjects(r.conn, r.db, true) },
    ];
  } else if (r.type === 'obj') {
    const o = r.obj;
    const isTable = o.kind === 'table';
    const isView = o.kind === 'view' || o.kind === 'matview';
    const ctx = { conn: r.conn, db: r.db, schema: o.schema || '', name: o.name, kind: o.kind };
    items = [
      isTable || isView ? { label: 'เปิดข้อมูล', icon: 'table', key: 'Enter', action: () => act.openData(ctx) } : null,
      isTable ? { label: 'ออกแบบตาราง', icon: 'design', action: () => act.openDesign(ctx) } : null,
      isTable || isView ? { label: 'คิวรี SELECT', icon: 'query', action: () => act.queryTable(ctx) } : null,
      { label: 'ดูคำสั่งสร้าง (DDL)', icon: 'code', action: () => act.openDDL({ conn: r.conn, db: r.db, obj: o }) },
      '-',
      isTable || isView ? { label: 'ส่งออกข้อมูล…', icon: 'download', action: () => act.exportTable({ ...ctx, table: o.name }) } : null,
      isTable ? { label: 'นำเข้า CSV เข้าตารางนี้…', icon: 'upload', disabled: ro, action: () => act.importInto({ conn: r.conn, db: r.db, schema: o.schema || '', table: o.name, format: 'csv' }) } : null,
      isTable || isView ? { label: 'สำรองเฉพาะตารางนี้…', icon: 'archive', action: () => act.dumpDatabase({ conn: r.conn, db: r.db, objects: [o] }) } : null,
      isTable ? { label: 'โอนตารางนี้ไปยังที่อื่น…', icon: 'transfer', action: () => act.transferData({ conn: r.conn, db: r.db, objects: [o] }) } : null,
      isTable ? { label: 'เครื่องมือ: ตรวจสอบ ซ่อม บีบอัด เปลี่ยน engine/collation…', icon: 'wrench', action: () => act.maintenance({ conn: r.conn, db: r.db, objects: [o] }) } : null,
      '-',
      { label: 'คัดลอกชื่อ', icon: 'copy', action: () => copyText(o.name) },
      { label: 'เปลี่ยนชื่อ…', icon: 'edit', disabled: ro, action: () => act.renameObject(r.conn, r.db, o) },
      isTable ? { label: 'ทำสำเนาตาราง…', icon: 'copy', disabled: ro, action: () => act.copyTable(r.conn, r.db, o) } : null,
      '-',
      isTable ? { label: 'ล้างข้อมูลทั้งหมด (TRUNCATE)…', icon: 'trash', danger: true, disabled: ro, action: () => act.truncateTable(r.conn, r.db, o) } : null,
      { label: 'ลบ' + (isTable ? 'ตาราง' : '') + '…', icon: 'trash', danger: true, disabled: ro, action: () => act.dropObject(r.conn, r.db, o) },
    ];
  }
  menu(x, y, items);
}

export function focusTree() {
  if (treeEl) treeEl.focus();
}

/** forgetConn collapses a connection and drops what was loaded for it. */
export function forgetConn(id) {
  for (const key of [...opened]) if (key.startsWith(k('c', id)) || key.startsWith(k('d', id) + SEP) || key.startsWith(k('s', id) + SEP) || key.startsWith(k('g', id) + SEP)) opened.delete(key);
  for (const key of [...objects.keys()]) if (key.startsWith(id + SEP)) objects.delete(key);
  errors.delete(k('c', id));
  render();
}
