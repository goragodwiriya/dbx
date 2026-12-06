// Workspace tabs. Each tab holds a view: {el, onShow, onHide, canClose, destroy, status}.
import { h, $, clear, uid, emit, on } from './util.js';
import { call } from './api.js';
import { icon } from './icons.js';
import { menu, confirmBox } from './ui.js';
import { conn, live } from './state.js';
import { driverName, viaName } from './util.js';

const tabs = [];
let active = null;
let welcome = null;
let tabbar, tabbody, statusbar, tabtools;

export function initTabs(makeWelcome) {
  tabbar = $('#tabbar');
  tabtools = $('#tabtools');
  tabbody = $('#tabbody');
  statusbar = $('#statusbar');
  welcome = makeWelcome;
  tabbar.addEventListener('wheel', (e) => {
    if (Math.abs(e.deltaY) > Math.abs(e.deltaX)) {
      tabbar.scrollLeft += e.deltaY;
      e.preventDefault();
    }
  }, { passive: false });
  document.addEventListener('keydown', (e) => {
    const ctrl = e.ctrlKey || e.metaKey;
    if (!ctrl || document.querySelector('.overlay')) return;
    if (e.key.toLowerCase() === 'w' && !e.shiftKey) {
      e.preventDefault();
      if (active) closeTab(active);
    } else if (e.key === 'Tab' || e.key === 'PageDown' || e.key === 'PageUp') {
      if (!tabs.length) return;
      e.preventDefault();
      const back = e.key === 'PageUp' || (e.key === 'Tab' && e.shiftKey);
      const i = tabs.indexOf(active);
      showTab(tabs[(i + (back ? -1 : 1) + tabs.length) % tabs.length]);
    }
  });
  on('conns', () => { renderBar(); updateStatus(); });
  on('live', () => updateStatus());
  renderBar();
  showWelcome();
}

function showWelcome() {
  if (tabs.length) return;
  clear(tabbody);
  if (welcome) tabbody.append(welcome());
  updateStatus();
}

export function refreshWelcome() {
  if (!tabs.length) showWelcome();
}

export const allTabs = () => tabs.slice();
export const activeTab = () => active;

/**
 * openTab({key, title, icon, conn, db, make(tab) → view})
 * A tab with the same key is shown instead of opening a second one.
 */
export function openTab(o) {
  if (o.key) {
    const t = tabs.find((x) => x.key === o.key);
    if (t) {
      showTab(t);
      return t;
    }
  }
  if (!tabs.length) clear(tabbody);
  const tab = {
    id: uid(),
    key: o.key,
    title: o.title,
    icon: o.icon || 'file',
    conn: o.conn,
    db: o.db,
    dirty: false,
    pane: h('div.pane.hidden'),
    setTitle(t) { tab.title = t; renderBar(); },
    setDirty(d) { if (tab.dirty !== !!d) { tab.dirty = !!d; renderBar(); } },
    setDB(db) { tab.db = db; updateStatus(); },
    setConn(id) { tab.conn = id; tab.db = ''; renderBar(); updateStatus(); },
    status() { updateStatus(); },
  };
  const i = active ? tabs.indexOf(active) + 1 : tabs.length;
  tabs.splice(i, 0, tab);
  tabbody.append(tab.pane);
  tab.view = o.make(tab);
  if (tab.view.el) tab.pane.append(tab.view.el);
  showTab(tab);
  return tab;
}

export function showTab(tab) {
  if (active === tab) return;
  if (active) {
    active.pane.classList.add('hidden');
    if (active.view.onHide) active.view.onHide();
  }
  active = tab;
  tab.pane.classList.remove('hidden');
  if (tab.view.onShow) tab.view.onShow();
  renderBar();
  updateStatus();
  const el = tabbar.querySelector(`[data-id="${tab.id}"]`);
  if (el) el.scrollIntoView({ block: 'nearest', inline: 'nearest' });
  emit('tab', tab);
}

export async function closeTab(tab, force) {
  if (!force && tab.view.canClose && !(await tab.view.canClose())) return false;
  const i = tabs.indexOf(tab);
  if (i < 0) return true;
  tabs.splice(i, 1);
  if (tab.view.destroy) {
    try { tab.view.destroy(); } catch { /* ignore */ }
  }
  tab.pane.remove();
  if (active === tab) {
    active = null;
    if (tabs.length) showTab(tabs[Math.min(i, tabs.length - 1)]);
  }
  renderBar();
  if (!tabs.length) showWelcome();
  return true;
}

export async function closeTabs(list) {
  for (const t of list) if (!(await closeTab(t))) return false;
  return true;
}

/** Closes the tabs of a connection (after delete or disconnect). Tabs that
 * hold a SQL file stay open, detached from the connection. */
export async function closeConnTabs(connID, ask) {
  const mine = tabs.filter((t) => t.conn === connID);
  const files = mine.filter((t) => t.path && t.view.detach);
  const list = mine.filter((t) => !files.includes(t));
  if (ask && list.length && !(await confirmBox({ title: 'ปิดแท็บ', message: `ปิด ${list.length} แท็บของการเชื่อมต่อนี้?` + (files.length ? ` (แท็บไฟล์ SQL ${files.length} แท็บยังเปิดไว้ แต่ไม่ผูกกับการเชื่อมต่อ)` : '') }))) return false;
  if (!(await closeTabs(list))) return false;
  for (const t of files) await t.view.detach();
  return true;
}

let unsavedSent = 0;
// The desktop window asks before closing while any tab holds unsaved work.
function reportUnsaved() {
  const n = tabs.filter((t) => t.dirty).length;
  if (n !== unsavedSent) {
    unsavedSent = n;
    call('SetUnsaved', n).catch(() => {});
  }
}

let shownTitle = '';
function renderBar() {
  reportUnsaved();
  const title = active ? active.title + (active.dirty ? ' •' : '') + ' — DBX' : 'DBX';
  if (title !== shownTitle) {
    shownTitle = title;
    document.title = title;
    if (window.runtime && window.runtime.WindowSetTitle) window.runtime.WindowSetTitle(title);
  }
  if (!tabbar) return;
  clear(tabbar);
  if (tabtools) {
    clear(tabtools);
    if (tabs.length > 0) {
      tabtools.append(h('button.btn', { title: 'ปิดทุกแท็บ (แท็บที่ยังไม่ได้บันทึกจะถามก่อน)', on: { click: () => closeTabs(tabs.slice()) } }, icon('x'), 'ปิดทั้งหมด'));
    }
  }
  for (const t of tabs) {
    const c = t.conn && conn(t.conn);
    const el = h('div.tab' + (t === active ? '.on' : ''), { 'data-id': t.id, title: tabTip(t) },
      c && c.color ? h('span.cbar', { style: { background: c.color } }) : null,
      icon(t.icon),
      h('span.t', t.title),
      t.dirty ? h('span.dirty', { title: 'ยังไม่ได้บันทึก' }) : null,
      h('button.x', { title: 'ปิด (Ctrl+W)', on: { click: (e) => { e.stopPropagation(); closeTab(t); } } }, icon('x')));
    el.addEventListener('mousedown', (e) => {
      if (e.button === 1) { e.preventDefault(); closeTab(t); }
      else if (e.button === 0) showTab(t);
    });
    el.addEventListener('contextmenu', (e) => {
      e.preventDefault();
      menu(e.clientX, e.clientY, [
        { label: 'ปิด', icon: 'x', key: 'Ctrl+W', action: () => closeTab(t) },
        { label: 'ปิดแท็บอื่น', action: () => closeTabs(tabs.filter((x) => x !== t)) },
        { label: 'ปิดแท็บทางขวา', action: () => closeTabs(tabs.slice(tabs.indexOf(t) + 1)) },
        { label: 'ปิดทั้งหมด', action: () => closeTabs(tabs.slice()) },
      ]);
    });
    tabbar.append(el);
  }
}

function tabTip(t) {
  const c = t.conn && conn(t.conn);
  return [t.path || t.title, c ? c.name + (t.db ? ' › ' + t.db : '') : t.path ? 'ยังไม่ได้เลือกการเชื่อมต่อ' : ''].filter(Boolean).join('\n');
}

export function updateStatus() {
  if (!statusbar) return;
  clear(statusbar);
  const t = active;
  const c = t && t.conn && conn(t.conn);
  if (c) {
    const l = live(c.id);
    statusbar.append(...[
      h('span', { style: { color: c.color || 'inherit', fontWeight: 600 } }, c.name),
      h('span', driverName[c.driver] + (l && l.version ? ' ' + shortVersion(l.version) : '')),
      h('span', viaName[c.via] || ''),
      t.db ? h('span', icon('db'), ' ', t.db) : null,
      c.readOnly ? h('span.err', 'อ่านอย่างเดียว') : null,
      c.env === 'prod' ? h('span.env.prod', { style: { padding: '0 6px', borderRadius: '3px' } }, 'PRODUCTION') : null,
    ].filter(Boolean));
  } else {
    statusbar.append(h('span', 'DBX — จัดการฐานข้อมูล MySQL / MariaDB / PostgreSQL / SQLite / SQL Server และแก้ไฟล์ SQL'));
  }
  statusbar.append(h('span.sp'));
  const extra = t && t.view && t.view.status ? t.view.status() : null;
  if (extra) for (const s of [].concat(extra)) if (s) statusbar.append(typeof s === 'string' ? h('span', s) : s);
}

function shortVersion(v) {
  const m = v.match(/^(\d+\.\d+(\.\d+)?)(-\d+)?-?(MariaDB)?/i);
  if (/mariadb/i.test(v) && m) return 'MariaDB ' + m[1];
  if (/^PostgreSQL/i.test(v)) return v.split(' ').slice(0, 2).join(' ');
  const ms = v.match(/^Microsoft SQL Server (\d{4}|vNext)/);
  if (ms) return ms[1];
  if (/^Microsoft SQL Azure/.test(v)) return '(Azure)';
  return v.length > 30 ? v.slice(0, 30) + '…' : v;
}
