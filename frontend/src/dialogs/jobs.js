// Background jobs (export, backup, import): a panel with progress bars.
import { h, clear, fmtNum, fmtBytes } from '../util.js';
import { icon } from '../icons.js';
import { call } from '../api.js';
import { toast, fail } from '../ui.js';
import * as tree from '../tree.js';

let panel = null;
let button = null;
let timer = 0;
let jobs = [];
const known = new Map(); // id -> state, to notice when a job finishes

export function initJobs(btn) {
  button = btn;
  button.onclick = () => (panel ? closePanel() : openPanel());
  poll();
}

const pending = new Set(); // jobs started here whose end we must still report

export function watch(id) {
  if (id) pending.add(id);
  openPanel();
  poll();
}

function openPanel() {
  if (panel) return;
  panel = h('div.jobs');
  document.body.append(panel);
  render();
  poll();
}

function closePanel() {
  if (panel) panel.remove();
  panel = null;
}

document.addEventListener('mousedown', (e) => {
  if (panel && !panel.contains(e.target) && !(button && button.contains(e.target)) && !e.target.closest('.overlay')) closePanel();
});

async function poll() {
  clearTimeout(timer);
  try {
    jobs = (await call('Jobs')) || [];
  } catch {
    jobs = [];
  }
  for (const j of jobs) {
    const before = known.get(j.id);
    if (j.state !== 'running' && (before === 'running' || pending.has(j.id))) finished(j);
    if (j.state !== 'running') pending.delete(j.id);
    known.set(j.id, j.state);
  }
  render();
  const running = jobs.some((j) => j.state === 'running');
  if (running || panel) timer = setTimeout(poll, running ? 500 : 2000);
}

function finished(j) {
  if (j.state === 'done') toast(j.title + ' — เสร็จแล้ว' + (j.errors && j.errors.length ? ` (มีข้อผิดพลาด ${j.errors.length} รายการ)` : ''), j.errors && j.errors.length ? 'err' : 'ok', 5000);
  else if (j.state === 'error') toast(j.title + ' — ไม่สำเร็จ: ' + j.message, 'err');
  if (j.kind === 'import' && j.conn && j.db) tree.loadObjects(j.conn, j.db, true);
  if (j.kind === 'transfer' && j.conn) tree.refreshConn(j.conn).then(() => tree.loadObjects(j.conn, j.db, true));
}

function render() {
  const running = jobs.filter((j) => j.state === 'running').length;
  if (button) {
    const old = button.querySelector('.badge');
    if (old) old.remove();
    if (running) button.append(h('span.badge', String(running)));
  }
  if (!panel) return;
  clear(panel);
  panel.append(h('header', icon('activity'), h('span', { style: { marginLeft: '8px' } }, 'งานเบื้องหลัง'), h('span.grow'),
    jobs.some((j) => j.state !== 'running') ? h('button.btn', { on: { click: () => call('ClearJobs').then(poll).catch(fail) } }, 'ล้างที่เสร็จแล้ว') : null,
    h('button.btn.icon', { title: 'ปิด', on: { click: closePanel } }, icon('x'))));
  if (!jobs.length) {
    panel.append(h('div.job.muted', 'ยังไม่มีงาน — การส่งออก สำรอง นำเข้า และโอนข้อมูลจะแสดงที่นี่'));
    return;
  }
  for (const j of jobs) {
    const pct = j.total > 0 ? Math.min(100, (j.done / j.total) * 100) : j.state === 'done' ? 100 : 0;
    const indet = j.state === 'running' && !(j.total > 0);
    const prog = j.total > 0 ? (j.unit === 'ไบต์' ? fmtBytes(j.done) + ' / ' + fmtBytes(j.total) : fmtNum(j.done) + ' / ' + fmtNum(j.total) + ' ' + j.unit) : '';
    const st = { running: ['activity', ''], done: ['check', 'ok'], error: ['alert', 'err'], cancelled: ['x', 'muted'] }[j.state] || ['info', ''];
    const el = h('div.job.' + j.state,
      h('div.t', h('span', { class: st[1] }, icon(st[0])), h('span.grow', j.title)),
      h('div.bar' + (indet ? '.indet' : ''), h('div', { style: { width: pct + '%' } })),
      h('div.m', [prog, j.message].filter(Boolean).join(' · ')));
    if (j.errors && j.errors.length) {
      el.append(h('div.m.err', j.errors.slice(0, 5).join('\n'), j.errors.length > 5 ? '\n… และอีก ' + (j.errors.length - 5) + ' รายการ' : ''));
    }
    const acts = h('div.row', { style: { marginTop: '6px' } });
    if (j.state === 'running') acts.append(h('button.btn.line', { on: { click: () => call('CancelJob', j.id).then(poll).catch(fail) } }, icon('stop'), 'หยุด'));
    if (j.state === 'done' && j.path && j.kind !== 'import') acts.append(h('button.btn.line', { on: { click: () => call('OpenFolder', j.path).catch(fail) } }, icon('open'), 'เปิดโฟลเดอร์'));
    if (acts.children.length) el.append(acts);
    panel.append(el);
  }
}
