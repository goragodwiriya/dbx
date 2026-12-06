// Small DOM and formatting helpers shared by every view.

/** h('div.cls#id', {attrs, on:{click}}, ...children) */
export function h(tag, props, ...kids) {
  const m = tag.match(/^([a-z0-9-]+)?((?:[.#][\w-]+)*)$/i);
  const el = document.createElement((m && m[1]) || 'div');
  if (m && m[2]) {
    for (const part of m[2].match(/[.#][\w-]+/g)) {
      if (part[0] === '.') el.classList.add(part.slice(1));
      else el.id = part.slice(1);
    }
  }
  if (props && (typeof props !== 'object' || props instanceof Node || Array.isArray(props))) {
    kids.unshift(props);
    props = null;
  }
  if (props) {
    for (const [k, v] of Object.entries(props)) {
      if (v === undefined || v === null || v === false) continue;
      if (k === 'on') for (const [ev, fn] of Object.entries(v)) el.addEventListener(ev, fn);
      else if (k === 'style' && typeof v === 'object') Object.assign(el.style, v);
      else if (k === 'class') el.className += ' ' + v;
      else if (k === 'html') el.innerHTML = v;
      else if (k in el && k !== 'list' && typeof v !== 'string') el[k] = v;
      else if (k === 'value' || k === 'checked' || k === 'disabled' || k === 'title' || k === 'placeholder') el[k] = v;
      else el.setAttribute(k, v === true ? '' : v);
    }
  }
  add(el, kids);
  return el;
}

function add(el, kids) {
  for (const k of kids) {
    if (k === null || k === undefined || k === false) continue;
    if (Array.isArray(k)) add(el, k);
    else el.append(k instanceof Node ? k : document.createTextNode(String(k)));
  }
}

export const $ = (sel, root = document) => root.querySelector(sel);

export function clear(el) {
  while (el.firstChild) el.firstChild.remove();
  return el;
}

export function fmtNum(n) {
  if (n === null || n === undefined || n < 0) return '?';
  return Number(n).toLocaleString('th-TH');
}

export function fmtBytes(n) {
  if (n === null || n === undefined || n < 0) return '?';
  const u = ['B', 'KB', 'MB', 'GB', 'TB'];
  let i = 0;
  while (n >= 1024 && i < u.length - 1) { n /= 1024; i++; }
  return (i ? n.toFixed(n < 10 ? 1 : 0) : n) + ' ' + u[i];
}

export function fmtMs(ms) {
  if (ms === undefined || ms === null) return '';
  if (ms < 1) return '<1 ms';
  if (ms < 1000) return Math.round(ms) + ' ms';
  return (ms / 1000).toFixed(ms < 10000 ? 2 : 1) + ' s';
}

export function debounce(fn, ms) {
  let t;
  return (...a) => { clearTimeout(t); t = setTimeout(() => fn(...a), ms); };
}

export function uid() {
  return Math.random().toString(36).slice(2, 10);
}

/** A tiny event hub: on(name, fn) / emit(name, data). */
const handlers = {};
export function on(name, fn) {
  (handlers[name] ||= new Set()).add(fn);
  return () => handlers[name].delete(fn);
}
export function emit(name, data) {
  for (const fn of handlers[name] || []) fn(data);
}

export function cellText(v) {
  if (v === null || v === undefined) return null;
  if (typeof v === 'object') return '(BLOB ' + fmtBytes(v.n) + ')';
  return v;
}

export function isNumericType(t) {
  t = (t || '').toUpperCase();
  return /INT|DECIMAL|NUMERIC|FLOAT|DOUBLE|REAL|SERIAL|NUMBER|MONEY/.test(t) && !/INTERVAL|POINT/.test(t);
}

export function plural(n, word) {
  return fmtNum(n) + ' ' + word;
}

export const driverName = { mysql: 'MySQL / MariaDB', postgres: 'PostgreSQL', sqlite: 'SQLite', mssql: 'SQL Server' };
export const viaName = { direct: 'ต่อตรง', ssh: 'SSH', http: 'HTTP tunnel' };
