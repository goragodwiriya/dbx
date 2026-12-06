// Toasts, dialogs and context menus.
import { h, clear } from './util.js';
import { icon } from './icons.js';
import { call, copyText } from './api.js';

// ---- toast ----

let toasts;
export function toast(msg, kind = '', ms) {
  if (!toasts) document.body.append((toasts = h('div#toasts')));
  const el = h('div.toast' + (kind ? '.' + kind : ''), msg);
  toasts.append(el);
  const t = setTimeout(() => el.remove(), ms || (kind === 'err' ? 7000 : 3000));
  el.onclick = () => { clearTimeout(t); el.remove(); };
}

export function fail(e) {
  toast(e && e.message ? e.message : String(e), 'err');
}

// ---- modal ----

const stack = [];

/**
 * modal({title, body, buttons:[{text, cls, onClick, close}], wide, left})
 * Returns {el, body, footer, close, done}. done is a promise that resolves
 * with the value passed to close().
 */
export function modal(o) {
  let resolve;
  const done = new Promise((r) => (resolve = r));
  const body = h('div.body', o.body);
  const footer = h('footer');
  if (o.left) footer.append(h('div.left', o.left));
  const overlay = h('div.overlay');
  const box = h('div.modal' + (o.wide ? '.wide' : ''), { role: 'dialog' },
    h('header', o.icon ? icon(o.icon) : null, h('span', o.title),
      h('button.btn.icon.x', { title: 'ปิด (Esc)', on: { click: () => close(undefined) } }, icon('x'))),
    body, footer);
  overlay.append(box);
  let closed = false;
  function close(v) {
    if (closed) return;
    closed = true;
    overlay.remove();
    const i = stack.indexOf(api);
    if (i >= 0) stack.splice(i, 1);
    if (o.onClose) o.onClose(v);
    resolve(v);
    if (api.restoreFocus && document.contains(api.restoreFocus)) api.restoreFocus.focus();
  }
  const api = { el: box, body, footer, close, done, restoreFocus: document.activeElement };
  for (const b of o.buttons || []) {
    const btn = h('button.btn' + (b.cls ? '.' + b.cls.split(' ').join('.') : '.line'), { type: 'button' }, b.icon ? icon(b.icon) : null, b.text);
    btn.onclick = async () => {
      if (b.onClick) {
        btn.disabled = true;
        try {
          const r = await b.onClick(api, btn);
          if (r !== false && b.close !== false) close(r === undefined ? b.value : r);
        } catch (e) {
          fail(e);
        } finally {
          btn.disabled = false;
        }
      } else close(b.value);
    };
    if (b.primary) api.primary = btn;
    footer.append(btn);
  }
  overlay.addEventListener('mousedown', (e) => {
    if (e.target === overlay && o.dismiss !== false) close(undefined);
  });
  box.addEventListener('keydown', (e) => {
    if (e.key === 'Escape') {
      e.stopPropagation();
      close(undefined);
    } else if (e.key === 'Enter' && !e.shiftKey && api.primary && e.target.tagName === 'INPUT' && e.target.type !== 'checkbox') {
      e.preventDefault();
      api.primary.click();
    }
  });
  document.body.append(overlay);
  stack.push(api);
  setTimeout(() => {
    const f = box.querySelector('[autofocus]') || box.querySelector('.body input:not([type=checkbox]):not([readonly]), .body select, .body textarea') || api.primary;
    if (f) f.focus();
    if (f && f.select && f.tagName === 'INPUT') f.select();
  }, 0);
  return api;
}

export const modalOpen = () => stack.length > 0;

export function confirmBox({ title = 'ยืนยัน', message, sql, list, okText = 'ตกลง', danger = false, icon: ic }) {
  const m = modal({
    title,
    icon: ic || (danger ? 'alert' : null),
    body: h('div.col',
      message ? h('div', message) : null,
      list && list.length ? h('div.box.warn', h('ul', list.map((x) => h('li', x)))) : null,
      sql ? h('pre.sql', sql) : null),
    buttons: [
      { text: 'ยกเลิก', value: false },
      { text: okText, cls: danger ? 'danger' : 'primary', value: true, primary: true },
    ],
    wide: !!sql,
  });
  return m.done.then((v) => v === true);
}

export function promptBox({ title, label, value = '', okText = 'ตกลง', hint, placeholder }) {
  const inp = h('input.inp', { value, placeholder, autofocus: true });
  const m = modal({
    title,
    body: h('div.col', label ? h('label', label) : null, inp, hint ? h('div.muted', hint) : null),
    buttons: [
      { text: 'ยกเลิก' },
      { text: okText, cls: 'primary', primary: true, onClick: () => inp.value.trim() || false },
    ],
  });
  return m.done.then((v) => (typeof v === 'string' ? v : null));
}

// ---- context menu ----

let openMenu = null;
export function closeMenu() {
  if (openMenu) {
    openMenu.remove();
    openMenu = null;
  }
}

/** menu(x, y, [{label, icon, key, danger, disabled, action} | '-']) */
export function menu(x, y, items) {
  closeMenu();
  const el = h('div.menu', { role: 'menu' });
  for (const it of items) {
    if (!it) continue;
    if (it === '-') {
      if (el.lastChild && el.lastChild.tagName !== 'HR') el.append(h('hr'));
      continue;
    }
    const mi = h('div.mi' + (it.danger ? '.danger' : '') + (it.disabled ? '.dis' : ''), it.icon ? icon(it.icon) : h('span', { style: { width: '16px' } }), h('span', it.label), it.key ? h('span.k', it.key) : null);
    mi.onclick = () => {
      closeMenu();
      try {
        const r = it.action && it.action();
        if (r && r.catch) r.catch(fail);
      } catch (e) {
        fail(e);
      }
    };
    el.append(mi);
  }
  if (el.lastChild && el.lastChild.tagName === 'HR') el.lastChild.remove();
  document.body.append(el);
  const r = el.getBoundingClientRect();
  el.style.left = Math.max(4, Math.min(x, innerWidth - r.width - 4)) + 'px';
  el.style.top = Math.max(4, Math.min(y, innerHeight - r.height - 4)) + 'px';
  openMenu = el;
}
document.addEventListener('mousedown', (e) => {
  if (openMenu && !openMenu.contains(e.target)) closeMenu();
}, true);
document.addEventListener('keydown', (e) => { if (e.key === 'Escape') closeMenu(); }, true);
window.addEventListener('blur', closeMenu);
window.addEventListener('resize', closeMenu);

// ---- plans (DDL the user reviews before it runs) ----

// maskSecrets hides passwords in SQL that is shown or copied.
export function maskSecrets(sql) {
  return sql.replace(/((?:PASSWORD\s*=?\s*|IDENTIFIED BY\s+)N?)'(?:[^']|'')*'/gi, "$1'••••••'");
}

function planText(p) {
  if (p.secret) return maskSecrets(planTextRaw(p));
  return planTextRaw(p);
}

function planTextRaw(p) {
  const parts = [];
  if (p.pre && p.pre.length) parts.push(...p.pre.map((s) => s + ';'));
  if (p.tx && p.body.length > 1) parts.push('-- ทั้งหมดนี้รันในทรานแซกชันเดียว');
  parts.push(...p.body.map((s) => s + ';'));
  if (p.post && p.post.length) parts.push(...p.post.map((s) => s + ';'));
  return parts.join('\n\n');
}

/**
 * reviewPlan shows the statements, runs them on OK and resolves with true
 * when everything succeeded.
 */
export async function reviewPlan({ conn, db, plan, title = 'ตรวจคำสั่งก่อนรัน', okText = 'รัน', danger = false, message }) {
  if (!plan || !plan.body || plan.body.length === 0) {
    toast(plan && plan.note ? plan.note : 'ไม่มีอะไรเปลี่ยน');
    return false;
  }
  const errBox = h('div.box.err.hidden');
  const m = modal({
    title,
    icon: danger ? 'alert' : 'code',
    wide: true,
    body: h('div.col',
      message ? h('div', message) : null,
      plan.note ? h('div.box.warn', plan.note) : null,
      h('pre.sql', planText(plan)),
      errBox),
    left: h('span.muted', plan.body.length + ' คำสั่ง'),
    buttons: [
      { text: 'คัดลอก SQL', icon: 'copy', close: false, onClick: async () => { await copyText(planText(plan)); toast('คัดลอกแล้ว'); return false; } },
      { text: 'ยกเลิก', value: false },
      {
        text: okText, cls: danger ? 'danger' : 'primary', primary: true,
        onClick: async () => {
          errBox.classList.add('hidden');
          const r = await call('ExecPlan', conn, db || '', plan);
          if (r.error) {
            errBox.textContent = r.error;
            errBox.classList.remove('hidden');
            return false;
          }
          return true;
        },
      },
    ],
  });
  return (await m.done) === true;
}

// ---- small helpers ----

/** seg([[value,label],...], current, onChange) → segmented control */
export function seg(options, value, onChange) {
  const el = h('div.seg');
  const set = (v) => {
    value = v;
    for (const b of el.children) b.classList.toggle('on', b.dataset.v === v);
  };
  for (const [v, label] of options) {
    const b = h('button', { type: 'button', 'data-v': v }, label);
    b.onclick = () => { if (value !== v) { set(v); onChange(v); } };
    el.append(b);
  }
  set(value);
  el.set = set;
  el.get = () => value;
  return el;
}

export function select(options, value, onChange, cls = '') {
  const el = h('select.inp' + cls);
  for (const o of options) {
    const [v, label] = Array.isArray(o) ? o : [o, o];
    el.append(h('option', { value: v }, label));
  }
  el.value = value;
  if (onChange) el.onchange = () => onChange(el.value);
  return el;
}

export function chk(label, checked, onChange, title) {
  const inp = h('input', { type: 'checkbox', checked });
  if (onChange) inp.onchange = () => onChange(inp.checked);
  const el = h('label.chk', { title }, inp, label);
  el.input = inp;
  return el;
}

export function fill(el, ...kids) {
  clear(el);
  for (const k of kids.flat()) if (k) el.append(k);
  return el;
}

/** Makes a vertical or horizontal splitter that resizes target. */
export function dragResize(handle, { axis = 'x', get, set, onEnd }) {
  handle.addEventListener('mousedown', (e) => {
    e.preventDefault();
    const start = axis === 'x' ? e.clientX : e.clientY;
    const base = get();
    handle.classList.add('drag');
    document.body.style.cursor = axis === 'x' ? 'col-resize' : 'row-resize';
    document.body.style.userSelect = 'none';
    const move = (ev) => set(base + ((axis === 'x' ? ev.clientX : ev.clientY) - start));
    const up = () => {
      handle.classList.remove('drag');
      document.body.style.cursor = '';
      document.body.style.userSelect = '';
      removeEventListener('mousemove', move);
      removeEventListener('mouseup', up);
      if (onEnd) onEnd();
    };
    addEventListener('mousemove', move);
    addEventListener('mouseup', up);
  });
}
