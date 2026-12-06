// ER diagram: tables as boxes, foreign keys as lines with crow's feet.
// Drag tables, pan the background, zoom with the wheel; positions are kept.
import { h, clear } from '../util.js';
import { icon } from '../icons.js';
import { call } from '../api.js';
import { toast, fail, select, menu } from '../ui.js';
import { conn, setting, saveSetting, isDefaultSchema } from '../state.js';
import * as act from '../actions.js';

const NS = 'http://www.w3.org/2000/svg';
const ROW = 20, HEAD = 28, PADX = 10, GAPX = 90, GAPY = 36;
const svg = (tag, attrs = {}, ...kids) => {
  const el = document.createElementNS(NS, tag);
  for (const [k, v] of Object.entries(attrs)) if (v !== undefined && v !== null) el.setAttribute(k, v);
  for (const k of kids) if (k) el.append(k);
  return el;
};

let measureCtx;
function textWidth(s, bold) {
  if (!measureCtx) measureCtx = document.createElement('canvas').getContext('2d');
  measureCtx.font = (bold ? '600 ' : '') + '12px system-ui, sans-serif';
  return measureCtx.measureText(s).width;
}

/** erdView(tab, {conn, db, schema}) */
export function erdView(tab, o) {
  const c = conn(o.conn);
  const posKey = 'erd:' + o.conn + ':' + o.db;
  let tables = [];
  let mode = setting('erdMode', 'all'); // all | keys | names
  let schema = o.schema || '';
  let zoom = 1, panX = 20, panY = 20;
  let selected = null;
  let pos = { ...(setting(posKey, {}) || {}) };
  const boxes = new Map(); // key -> {t, x, y, w, h, g, rows}

  const schemaSel = select([['', 'ทุก schema']], '', (v) => { schema = v; draw(true); });
  schemaSel.style.maxWidth = '180px';
  const modeSel = select([['all', 'ทุกคอลัมน์'], ['keys', 'เฉพาะคีย์'], ['names', 'ชื่อตารางอย่างเดียว']], mode, (v) => { mode = v; saveSetting('erdMode', v); draw(false); });
  const find = h('input.inp', { type: 'search', placeholder: 'ค้นหาตาราง…', style: { width: '170px' } });
  find.addEventListener('keydown', (e) => { if (e.key === 'Enter') focusTable(find.value.trim().toLowerCase()); });
  const zl = h('span.muted', { style: { minWidth: '42px', textAlign: 'center' } }, '100%');
  const count = h('span.muted');
  const btn = (ic, text, title, fn) => h('button.btn' + (text ? '' : '.icon'), { title, on: { click: fn } }, icon(ic), text);
  const bar = h('div.toolbar', schemaSel, modeSel, find, h('span.sep'),
    btn('minus', '', 'ย่อ', () => zoomBy(1 / 1.2)), zl, btn('plus', '', 'ขยาย', () => zoomBy(1.2)),
    btn('expand', 'พอดีจอ', 'ให้เห็นทั้งแผนภาพ', () => fit()),
    btn('refresh', 'จัดเรียงใหม่', 'จัดตำแหน่งตารางอัตโนมัติ (ล้างตำแหน่งที่ลากไว้)', () => { pos = {}; saveSetting(posKey, {}); draw(true); }),
    btn('download', 'ส่งออก SVG', 'บันทึกแผนภาพเป็นไฟล์ SVG', () => exportSVG()),
    h('span.grow'), count,
    btn('refresh', '', 'อ่านโครงสร้างใหม่', () => load()));
  const root = svg('svg', { class: 'erd-svg' });
  const defs = svg('defs', {},
    svg('marker', { id: 'erd-one', viewBox: '0 0 12 12', refX: '11', refY: '6', markerWidth: '12', markerHeight: '12', orient: 'auto-start-reverse' },
      svg('path', { d: 'M8 1v10M11 1v10', class: 'erd-mark' })),
    svg('marker', { id: 'erd-many', viewBox: '0 0 14 12', refX: '13', refY: '6', markerWidth: '14', markerHeight: '12', orient: 'auto-start-reverse' },
      svg('path', { d: 'M13 1L1 6l12 5M1 6h12', class: 'erd-mark' })));
  const world = svg('g');
  const edgesG = svg('g', { class: 'erd-edges' });
  const tablesG = svg('g');
  world.append(edgesG, tablesG);
  root.append(defs, world);
  const wrap = h('div.erd-wrap', root);
  const el = h('div.pane', bar, wrap);

  function applyView() {
    world.setAttribute('transform', `translate(${panX},${panY}) scale(${zoom})`);
    zl.textContent = Math.round(zoom * 100) + '%';
  }
  function zoomBy(f, cx, cy) {
    const r = wrap.getBoundingClientRect();
    cx = cx ?? r.width / 2;
    cy = cy ?? r.height / 2;
    const nz = Math.max(0.1, Math.min(3, zoom * f));
    panX = cx - (cx - panX) * (nz / zoom);
    panY = cy - (cy - panY) * (nz / zoom);
    zoom = nz;
    applyView();
  }
  function bounds() {
    let x0 = Infinity, y0 = Infinity, x1 = -Infinity, y1 = -Infinity;
    for (const b of boxes.values()) {
      x0 = Math.min(x0, b.x); y0 = Math.min(y0, b.y); x1 = Math.max(x1, b.x + b.w); y1 = Math.max(y1, b.y + b.h);
    }
    return isFinite(x0) ? { x0, y0, x1, y1 } : { x0: 0, y0: 0, x1: 100, y1: 100 };
  }
  function fit() {
    const r = wrap.getBoundingClientRect();
    const b = bounds();
    zoom = Math.max(0.1, Math.min(1.2, Math.min((r.width - 40) / (b.x1 - b.x0), (r.height - 40) / (b.y1 - b.y0))));
    panX = 20 - b.x0 * zoom;
    panY = 20 - b.y0 * zoom;
    applyView();
  }

  const keyOf = (t) => (t.schema || '') + '.' + t.name;
  const refKey = (t, f) => (f.refSchema || t.schema || '') + '.' + f.refTable;
  const label = (t) => (isDefaultSchema(t.schema) || schema ? '' : t.schema + '.') + t.name;

  function visibleCols(t) {
    if (mode === 'names') return [];
    if (mode === 'keys') return t.columns.filter((x) => x.pk || x.fk);
    return t.columns;
  }

  // layout puts parents left of their children, level by level.
  function layout(list) {
    const byKey = new Map(list.map((t) => [keyOf(t), t]));
    const level = new Map();
    const visiting = new Set();
    const lv = (t) => {
      const k = keyOf(t);
      if (level.has(k)) return level.get(k);
      if (visiting.has(k)) return 0;
      visiting.add(k);
      let n = 0;
      for (const f of t.fks || []) {
        const p = byKey.get(refKey(t, f));
        if (p && p !== t) n = Math.max(n, lv(p) + 1);
      }
      visiting.delete(k);
      level.set(k, n);
      return n;
    };
    const related = new Set();
    for (const t of list) for (const f of t.fks || []) if (byKey.has(refKey(t, f))) { related.add(keyOf(t)); related.add(refKey(t, f)); }
    const cols = [];
    const loners = [];
    for (const t of list) {
      if (!related.has(keyOf(t))) { loners.push(t); continue; }
      const n = lv(t);
      (cols[n] ||= []).push(t);
    }
    let x = 0;
    const maxH = 1400;
    for (const col of cols.filter(Boolean)) {
      let y = 0, w = 0;
      for (const t of col) {
        const b = boxes.get(keyOf(t));
        if (y > 0 && y + b.h > maxH) { x += w + GAPX; y = 0; w = 0; }
        if (!pos[keyOf(t)]) { b.x = x; b.y = y; }
        y += b.h + GAPY;
        w = Math.max(w, b.w);
      }
      x += w + GAPX;
    }
    // unrelated tables in a grid to the right
    let gx = x, gy = 0, rowH = 0;
    const perRow = Math.max(1, Math.ceil(Math.sqrt(loners.length)));
    loners.forEach((t, i) => {
      const b = boxes.get(keyOf(t));
      if (i && i % perRow === 0) { gx = x; gy += rowH + GAPY; rowH = 0; }
      if (!pos[keyOf(t)]) { b.x = gx; b.y = gy; }
      gx += b.w + 40;
      rowH = Math.max(rowH, b.h);
    });
  }

  function draw(relayout) {
    clear(tablesG);
    boxes.clear();
    const list = tables.filter((t) => !schema || (t.schema || '') === schema);
    count.textContent = list.length + ' ตาราง/วิว · ' + list.reduce((n, t) => n + (t.fks || []).length, 0) + ' ความสัมพันธ์';
    for (const t of list) {
      const cols = visibleCols(t);
      let w = textWidth(label(t), true) + PADX * 2 + 10;
      for (const col of cols) w = Math.max(w, textWidth(col.name) + textWidth(col.type) + PADX * 2 + 46);
      w = Math.min(Math.ceil(w), 420);
      const hgt = HEAD + cols.length * ROW + (cols.length ? 6 : 0);
      const p = pos[keyOf(t)];
      const b = { t, x: p ? p[0] : 0, y: p ? p[1] : 0, w, h: hgt, rows: new Map() };
      const g = svg('g', { class: 'erd-table' + (t.kind === 'view' ? ' view' : ''), 'data-key': keyOf(t) });
      g.append(svg('rect', { class: 'erd-box', width: w, height: hgt, rx: 6 }),
        svg('rect', { class: 'erd-head', width: w, height: HEAD, rx: 6 }),
        svg('rect', { class: 'erd-head', y: HEAD - 6, width: w, height: 6 }),
        svg('text', { x: PADX, y: 18, class: 'erd-title' }, document.createTextNode(label(t))));
      cols.forEach((col, i) => {
        const y = HEAD + 3 + i * ROW;
        b.rows.set(col.name, y + ROW / 2);
        const mark = col.pk ? 'PK' : col.fk ? 'FK' : '';
        g.append(
          mark ? svg('text', { x: PADX, y: y + 14, class: 'erd-key ' + (col.pk ? 'pk' : 'fk') }, document.createTextNode(mark)) : null,
          svg('text', { x: PADX + 24, y: y + 14, class: 'erd-col' + (col.nullable ? '' : ' nn') }, document.createTextNode(col.name)),
          svg('text', { x: w - PADX, y: y + 14, class: 'erd-type', 'text-anchor': 'end' }, document.createTextNode(col.type.length > 24 ? col.type.slice(0, 23) + '…' : col.type)));
      });
      b.g = g;
      boxes.set(keyOf(t), b);
      tablesG.append(g);
      hookTable(b);
    }
    if (relayout || [...boxes.keys()].some((k) => !pos[k])) layout(list);
    for (const b of boxes.values()) place(b);
    drawEdges();
    if (relayout) fit();
  }

  function place(b) {
    b.g.setAttribute('transform', `translate(${b.x},${b.y})`);
  }

  function anchor(b, col, toward) {
    const y = b.y + (b.rows.get(col) ?? HEAD / 2);
    return toward >= b.x + b.w / 2 ? [b.x + b.w, y, 1] : [b.x, y, -1];
  }

  function drawEdges() {
    clear(edgesG);
    for (const b of boxes.values()) {
      for (const f of b.t.fks || []) {
        const p = boxes.get(refKey(b.t, f));
        if (!p) continue;
        const [x1, y1, d1] = anchor(b, f.columns[0], p.x + p.w / 2);
        const [x2, y2, d2] = anchor(p, f.refColumns[0], b.x + b.w / 2);
        const k = Math.max(40, Math.abs(x2 - x1) / 2);
        const self = p === b;
        const d = self ? `M${x1} ${y1} C${x1 + 60} ${y1}, ${x2 + 60} ${y2 - 30}, ${x2} ${y2}` : `M${x1} ${y1} C${x1 + d1 * k} ${y1}, ${x2 + d2 * k} ${y2}, ${x2} ${y2}`;
        const on = selected && (selected === keyOf(b.t) || selected === keyOf(p.t));
        const path = svg('path', { d, class: 'erd-edge' + (on ? ' on' : ''), 'marker-start': 'url(#erd-many)', 'marker-end': 'url(#erd-one)' },
          svg('title', {}, document.createTextNode(`${f.name || ''}\n${label(b.t)} (${f.columns.join(', ')}) → ${label(p.t)} (${f.refColumns.join(', ')})`)));
        edgesG.append(path);
      }
    }
    for (const b of boxes.values()) {
      const rel = selected && (selected === keyOf(b.t) || (b.t.fks || []).some((f) => refKey(b.t, f) === selected) || [...boxes.values()].some((x) => keyOf(x.t) === selected && (x.t.fks || []).some((f) => refKey(x.t, f) === keyOf(b.t))));
      b.g.classList.toggle('sel', selected === keyOf(b.t));
      b.g.classList.toggle('rel', !!rel && selected !== keyOf(b.t));
      b.g.classList.toggle('dim', !!selected && !rel);
    }
  }

  function savePos() {
    for (const [k, b] of boxes) pos[k] = [Math.round(b.x), Math.round(b.y)];
    saveSetting(posKey, pos);
  }

  function hookTable(b) {
    b.g.addEventListener('mousedown', (e) => {
      if (e.button !== 0) return;
      e.stopPropagation();
      const sx = e.clientX, sy = e.clientY, ox = b.x, oy = b.y;
      let moved = false;
      const mm = (ev) => {
        const dx = (ev.clientX - sx) / zoom, dy = (ev.clientY - sy) / zoom;
        if (Math.abs(dx) + Math.abs(dy) > 2) moved = true;
        b.x = ox + dx;
        b.y = oy + dy;
        place(b);
        drawEdges();
      };
      const mu = () => {
        removeEventListener('mousemove', mm);
        removeEventListener('mouseup', mu);
        if (moved) savePos();
        else { selected = selected === keyOf(b.t) ? null : keyOf(b.t); drawEdges(); }
      };
      addEventListener('mousemove', mm);
      addEventListener('mouseup', mu);
    });
    const ctx = { conn: o.conn, db: o.db, schema: b.t.schema || '', name: b.t.name, kind: b.t.kind };
    b.g.addEventListener('dblclick', () => act.openData(ctx));
    b.g.addEventListener('contextmenu', (e) => {
      e.preventDefault();
      menu(e.clientX, e.clientY, [
        { label: 'เปิดข้อมูล', icon: 'table', action: () => act.openData(ctx) },
        b.t.kind === 'table' ? { label: 'ออกแบบตาราง', icon: 'design', action: () => act.openDesign(ctx) } : null,
        { label: 'ดูคำสั่งสร้าง (DDL)', icon: 'code', action: () => act.openDDL({ conn: o.conn, db: o.db, obj: { schema: b.t.schema || '', name: b.t.name, kind: b.t.kind } }) },
        { label: 'คิวรี SELECT', icon: 'query', action: () => act.queryTable(ctx) },
      ]);
    });
  }

  // pan and zoom
  wrap.addEventListener('mousedown', (e) => {
    if (e.button !== 0) return;
    const sx = e.clientX - panX, sy = e.clientY - panY;
    let moved = false;
    wrap.classList.add('grab');
    const mm = (ev) => { panX = ev.clientX - sx; panY = ev.clientY - sy; moved = true; applyView(); };
    const mu = () => {
      wrap.classList.remove('grab');
      removeEventListener('mousemove', mm);
      removeEventListener('mouseup', mu);
      if (!moved && selected) { selected = null; drawEdges(); }
    };
    addEventListener('mousemove', mm);
    addEventListener('mouseup', mu);
  });
  wrap.addEventListener('wheel', (e) => {
    e.preventDefault();
    const r = wrap.getBoundingClientRect();
    if (e.ctrlKey || Math.abs(e.deltaY) > Math.abs(e.deltaX)) zoomBy(e.deltaY < 0 ? 1.1 : 1 / 1.1, e.clientX - r.left, e.clientY - r.top);
    else { panX -= e.deltaX; applyView(); }
  }, { passive: false });

  function focusTable(q) {
    if (!q) return;
    const b = [...boxes.values()].find((x) => x.t.name.toLowerCase() === q) || [...boxes.values()].find((x) => x.t.name.toLowerCase().includes(q));
    if (!b) return toast('ไม่พบตาราง ' + q);
    const r = wrap.getBoundingClientRect();
    zoom = Math.max(zoom, 0.8);
    panX = r.width / 2 - (b.x + b.w / 2) * zoom;
    panY = r.height / 2 - (b.y + b.h / 2) * zoom;
    selected = keyOf(b.t);
    applyView();
    drawEdges();
  }

  async function exportSVG() {
    const b = bounds();
    const out = root.cloneNode(true);
    out.setAttribute('xmlns', NS);
    out.setAttribute('width', Math.ceil(b.x1 - b.x0 + 40));
    out.setAttribute('height', Math.ceil(b.y1 - b.y0 + 40));
    out.querySelector('g').setAttribute('transform', `translate(${20 - b.x0},${20 - b.y0})`);
    const css = getComputedStyle(document.documentElement);
    const v = (n) => css.getPropertyValue(n).trim();
    const style = document.createElementNS(NS, 'style');
    style.textContent = `text{font:12px system-ui,sans-serif}.erd-box{fill:${v('--bg')};stroke:${v('--line2')}}.erd-head{fill:${v('--bg3')}}.erd-title{font-weight:600;fill:${v('--text')}}.erd-col{fill:${v('--text')}}.erd-col.nn{font-weight:600}.erd-type{fill:${v('--text3')};font-size:11px}.erd-key{font-size:10px;font-weight:700}.erd-key.pk{fill:#d97706}.erd-key.fk{fill:#2563eb}.erd-edge{fill:none;stroke:${v('--text3')};stroke-width:1.3}.erd-mark{fill:none;stroke:${v('--text3')};stroke-width:1.3}.view .erd-box{stroke-dasharray:4 3}`;
    out.insertBefore(style, out.firstChild);
    out.querySelectorAll('.dim,.sel,.rel,.on').forEach((n) => n.classList.remove('dim', 'sel', 'rel', 'on'));
    try {
      const p = await call('SaveText', 'บันทึก ER diagram', (o.db || 'diagram') + '-erd.svg', '<?xml version="1.0" encoding="UTF-8"?>\n' + new XMLSerializer().serializeToString(out));
      if (p) toast('บันทึกที่ ' + p, 'ok');
    } catch (e) {
      fail(e);
    }
  }

  async function load() {
    clear(tablesG);
    clear(edgesG);
    count.textContent = 'กำลังอ่านโครงสร้าง…';
    try {
      tables = await call('Diagram', o.conn, o.db);
    } catch (e) {
      count.textContent = '';
      return fail(e);
    }
    const schemas = [...new Set(tables.map((t) => t.schema || ''))].filter(Boolean).sort();
    clear(schemaSel);
    schemaSel.append(h('option', { value: '' }, 'ทุก schema'));
    for (const s of schemas) schemaSel.append(h('option', { value: s }, s));
    schemaSel.style.display = schemas.length > 1 ? '' : 'none';
    if (schema && !schemas.includes(schema)) schema = '';
    schemaSel.value = schema;
    if (!tables.length) {
      count.textContent = 'ฐานข้อมูลนี้ยังไม่มีตาราง';
      return;
    }
    draw(Object.keys(pos).length === 0);
    if (Object.keys(pos).length) fit();
  }

  applyView();
  setTimeout(load, 0);
  return {
    el,
    status() { return [c ? c.name + ' › ' + o.db : '']; },
  };
}
