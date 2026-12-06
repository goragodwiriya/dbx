// The data grid: draws only the rows and columns on screen, so a page of
// 10,000 rows scrolls as fast as one of 10. It tracks edits (changed cells,
// new rows, deleted rows) until the view saves or discards them.
import { h, fmtBytes, isNumericType } from './util.js';
import { menu, modal, toast } from './ui.js';
import { copyText } from './api.js';

const RH = 26;
const HH = 28;
const ESC = { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' };
const esc = (s) => String(s).replace(/[&<>"]/g, (c) => ESC[c]);
const clamp = (v, a, b) => Math.max(a, Math.min(b, v));

function copyCell(v) {
  if (v === null || v === undefined || typeof v === 'object') return '';
  return /[\t\n"]/.test(v) ? '"' + v.replace(/"/g, '""') + '"' : v;
}

/** Splits clipboard text (Excel/Sheets style TSV, quoted cells allowed). */
export function parseTSV(text) {
  const rows = [];
  let row = [], cell = '', i = 0, q = false;
  text = text.replace(/\r\n?/g, '\n');
  while (i < text.length) {
    const ch = text[i];
    if (q) {
      if (ch === '"' && text[i + 1] === '"') { cell += '"'; i += 2; continue; }
      if (ch === '"') { q = false; i++; continue; }
      cell += ch; i++; continue;
    }
    if (ch === '"' && cell === '') { q = true; i++; continue; }
    if (ch === '\t') { row.push(cell); cell = ''; i++; continue; }
    if (ch === '\n') { row.push(cell); rows.push(row); row = []; cell = ''; i++; continue; }
    cell += ch; i++;
  }
  if (cell !== '' || row.length) { row.push(cell); rows.push(row); }
  return rows;
}

export class Grid {
  /**
   * opts: editable, sort ('server' | 'local' | false), onSort(order),
   * onChange(), onSelect(), extraMenu(grid) → items, empty (text when no rows)
   */
  constructor(opts = {}) {
    this.o = opts;
    this.el = h('div.grid', { tabindex: 0 });
    this.head = h('div.gh');
    this.body = h('div.gb');
    this.rowsEl = h('div');
    this.body.append(this.rowsEl);
    this.el.append(this.head, this.body);
    this.columns = [];
    this.rows = [];
    this.cols = [];
    this.w = [];
    this.x = [];
    this.num = [];
    this.keyCols = new Set();
    this.order = [];
    this.edits = new Map();
    this.ins = new Set();
    this.del = new Set();
    this.undoStack = [];
    this.act = null;
    this.anchor = null;
    this.rowMode = false;
    this.editor = null;
    this.raf = 0;
    this.el.addEventListener('scroll', () => this.schedule(), { passive: true });
    this.ro = new ResizeObserver(() => this.schedule());
    this.ro.observe(this.el);
    this.el.addEventListener('mousedown', (e) => this.onMouseDown(e));
    this.el.addEventListener('dblclick', (e) => this.onDblClick(e));
    this.el.addEventListener('contextmenu', (e) => this.onContext(e));
    this.el.addEventListener('keydown', (e) => this.onKey(e));
    this.el.addEventListener('copy', (e) => this.onCopy(e));
    this.el.addEventListener('paste', (e) => this.onPaste(e));
  }

  destroy() {
    this.ro.disconnect();
    cancelAnimationFrame(this.raf);
  }

  focus() {
    this.el.focus({ preventScroll: true });
  }

  /** setData({columns, rows, hidden:[i], keyCols:[i], order:[{col,desc}], keepScroll, keepWidths}) */
  setData(d) {
    this.cancelEdit();
    const sameShape = d.keepWidths && this.columns.length === (d.columns || []).length;
    this.columns = d.columns || [];
    this.rows = d.rows || [];
    this.orig = null;
    const hidden = new Set(d.hidden || []);
    this.cols = this.columns.map((_, i) => i).filter((i) => !hidden.has(i));
    this.keyCols = new Set(d.keyCols || []);
    this.order = d.order || [];
    this.num = this.columns.map((c) => isNumericType(c.type));
    this.edits.clear();
    this.ins.clear();
    this.del.clear();
    this.undoStack = [];
    if (!sameShape) this.autoWidths();
    if (!d.keepScroll) {
      this.el.scrollTop = 0;
      this.el.scrollLeft = 0;
      this.act = this.rows.length && this.cols.length ? { r: 0, c: 0 } : null;
    } else if (this.act) {
      if (!this.rows.length || !this.cols.length) this.act = null;
      else this.act = { r: clamp(this.act.r, 0, this.rows.length - 1), c: clamp(this.act.c, 0, this.cols.length - 1) };
    }
    this.anchor = null;
    this.rowMode = false;
    if (d.empty !== undefined) this.o.empty = d.empty;
    this.layout();
    this.selected();
  }

  /** Adds rows to the end (the next page of a query result). */
  appendRows(rows) {
    this.rows.push(...rows);
    if (this.orig) this.orig.push(...rows);
    this.layout();
  }

  autoWidths() {
    const sample = this.rows.slice(0, 200);
    this.w = this.columns.map((col, c) => {
      let n = 0;
      for (const row of sample) {
        const v = row[c];
        const len = v === null || v === undefined ? 4 : typeof v === 'object' ? 14 : Math.min(v.length, 60);
        if (len > n) n = len;
      }
      const head = col.name.length * 7.6 + (col.type || '').length * 5.8 + 34;
      return Math.round(clamp(Math.max(n * 7.3 + 20, head), 64, 340));
    });
  }

  layout() {
    this.gnW = Math.max(44, String(this.rows.length).length * 8 + 22);
    this.x = [];
    let x = this.gnW;
    for (const c of this.cols) {
      this.x.push(x);
      x += this.w[c];
    }
    this.total = x;
    this.renderHead();
    this.body.style.height = Math.max(this.rows.length * RH, this.rows.length ? 0 : 80) + 'px';
    this.body.style.width = this.total + 'px';
    this.head.style.width = this.total + 'px';
    this.render(true);
  }

  renderHead() {
    let s = `<div class="ghc gn" style="width:${this.gnW}px" title="เลือกทั้งหมด"></div>`;
    this.cols.forEach((c, vc) => {
      const col = this.columns[c];
      const oi = this.order.findIndex((o) => o.col === col.name);
      const so = oi >= 0 ? `<span class="so">${this.order[oi].desc ? '▼' : '▲'}${this.order.length > 1 ? oi + 1 : ''}</span>` : '';
      const ty = (col.type || '').toLowerCase();
      s += `<div class="ghc${this.keyCols.has(c) ? ' key' : ''}" data-c="${vc}" style="width:${this.w[c]}px" title="${esc(col.name)}${ty ? ' — ' + esc(ty) : ''}${this.o.sort ? '\nคลิกเพื่อเรียง (Shift = หลายคอลัมน์)' : ''}"><span class="nm">${esc(col.name)}</span><span class="ty">${esc(ty)}</span>${so}<span class="rz" data-rz="${vc}"></span></div>`;
    });
    this.head.innerHTML = s;
  }

  schedule() {
    if (!this.raf) this.raf = requestAnimationFrame(() => { this.raf = 0; this.render(); });
  }

  render(force) {
    const el = this.el;
    const top = el.scrollTop, hgt = el.clientHeight || 600;
    const r0 = Math.max(0, Math.floor(top / RH) - 6);
    const r1 = Math.min(this.rows.length, Math.ceil((top + hgt) / RH) + 6);
    const sl = el.scrollLeft, sw = el.clientWidth || 1200;
    let c0 = 0;
    while (c0 < this.cols.length - 1 && this.x[c0] + this.w[this.cols[c0]] < sl + this.gnW) c0++;
    let c1 = c0;
    while (c1 < this.cols.length && this.x[c1] < sl + sw) c1++;
    c0 = Math.max(0, c0 - 1);
    c1 = Math.min(this.cols.length, c1 + 1);
    const key = r0 + ':' + r1 + ':' + c0 + ':' + c1;
    if (!force && key === this.lastKey) return;
    this.lastKey = key;
    this.c0 = c0;
    this.c1 = c1;
    let s = '';
    if (!this.rows.length) {
      s = `<div class="empty">${esc(this.o.empty || 'ไม่มีข้อมูล')}</div>`;
    } else {
      this.sel = this.selection();
      for (let r = r0; r < r1; r++) s += this.rowHTML(r);
    }
    this.rowsEl.innerHTML = s;
  }

  rowHTML(r) {
    const row = this.rows[r];
    const ed = this.edits.get(r);
    const s0 = this.sel;
    const rowSel = this.rowMode && s0 && r >= s0.r0 && r <= s0.r1;
    const inRows = s0 && !this.rowMode && (s0.r1 > s0.r0 || s0.c1 > s0.c0) && r >= s0.r0 && r <= s0.r1;
    const cls = 'gr' + (this.ins.has(r) ? ' ins' : '') + (this.del.has(r) ? ' del' : '') + (rowSel ? ' sel' : '');
    let s = `<div class="${cls}" data-r="${r}" style="top:${r * RH}px;width:${this.total}px"><div class="gc gn" style="width:${this.gnW}px">${this.ins.has(r) ? '＊' : r + 1}</div>`;
    if (this.c0 > 0) s += `<div style="width:${this.x[this.c0] - this.gnW}px;flex:none"></div>`;
    for (let vc = this.c0; vc < this.c1; vc++) {
      const c = this.cols[vc];
      const changed = ed !== undefined && ed.has(c);
      const v = changed ? ed.get(c) : row[c];
      let k = 'gc', t;
      if (v === undefined) { k += ' null'; t = 'ค่าเริ่มต้น'; }
      else if (v === null) { k += ' null'; t = 'NULL'; }
      else if (typeof v === 'object') { k += ' bin'; t = '(ไบนารี ' + fmtBytes(v.n) + ')'; }
      else {
        t = esc((v.length > 400 ? v.slice(0, 400) + '…' : v).replace(/\r?\n/g, '↵'));
        if (this.num[c]) k += ' num';
      }
      if (changed && !this.ins.has(r)) k += ' chg';
      if (inRows && vc >= s0.c0 && vc <= s0.c1) k += ' rs';
      if (this.act && this.act.r === r && this.act.c === vc) k += ' act';
      s += `<div class="${k}" data-c="${vc}" style="width:${this.w[c]}px">${t}</div>`;
    }
    return s + '</div>';
  }

  // ---- values & selection ----

  value(r, c) {
    const ed = this.edits.get(r);
    return ed && ed.has(c) ? ed.get(c) : this.rows[r][c];
  }

  selection() {
    if (!this.act) return null;
    const a = this.anchor || this.act;
    let c0 = Math.min(a.c, this.act.c), c1 = Math.max(a.c, this.act.c);
    if (this.rowMode) { c0 = 0; c1 = this.cols.length - 1; }
    return { r0: Math.min(a.r, this.act.r), r1: Math.max(a.r, this.act.r), c0, c1 };
  }

  selectedRows() {
    const s = this.selection();
    if (!s) return [];
    const out = [];
    for (let r = s.r0; r <= s.r1; r++) out.push(r);
    return out;
  }

  activeColumn() {
    return this.act ? this.cols[this.act.c] : -1;
  }

  selected() {
    this.render(true);
    if (this.o.onSelect) this.o.onSelect(this);
  }

  selectAll() {
    if (!this.rows.length) return;
    this.rowMode = true;
    this.anchor = { r: 0, c: 0 };
    this.act = { r: this.rows.length - 1, c: this.act ? this.act.c : 0 };
    this.selected();
  }

  ensureVisible(r, vc) {
    const el = this.el;
    const top = r * RH;
    if (top < el.scrollTop) el.scrollTop = top;
    else if (HH + top + RH > el.scrollTop + el.clientHeight) el.scrollTop = HH + top + RH - el.clientHeight;
    if (vc !== undefined && vc !== null && this.x[vc] !== undefined) {
      const left = this.x[vc], w = this.w[this.cols[vc]];
      if (left - this.gnW < el.scrollLeft) el.scrollLeft = left - this.gnW;
      else if (left + w > el.scrollLeft + el.clientWidth) el.scrollLeft = Math.min(left - this.gnW, left + w - el.clientWidth);
    }
  }

  // ---- mouse ----

  hit(target) {
    const cell = target.closest && target.closest('.gc');
    const row = target.closest && target.closest('.gr');
    if (!cell || !row || !this.rowsEl.contains(row)) return null;
    return { r: +row.dataset.r, vc: cell.classList.contains('gn') ? -1 : +cell.dataset.c };
  }

  inSelection(r, vc) {
    const s = this.selection();
    return s && r >= s.r0 && r <= s.r1 && (vc < 0 || (vc >= s.c0 && vc <= s.c1));
  }

  onMouseDown(e) {
    if (e.target === this.editor) return;
    const rz = e.target.closest('.rz');
    if (rz) { this.startResize(e, +rz.dataset.rz); return; }
    const hc = e.target.closest('.ghc');
    if (hc) {
      e.preventDefault();
      this.commitEdit();
      this.focus();
      if (e.button !== 0) return;
      if (hc.classList.contains('gn')) this.selectAll();
      else this.headerClick(+hc.dataset.c, e.shiftKey);
      return;
    }
    const p = this.hit(e.target);
    if (!p) return;
    e.preventDefault();
    this.commitEdit();
    this.focus();
    if (e.button === 2 && this.inSelection(p.r, p.vc)) return;
    if (e.button !== 0 && e.button !== 2) return;
    if (p.vc < 0) {
      if (e.shiftKey && this.act) {
        if (!this.anchor || !this.rowMode) this.anchor = { r: this.act.r, c: 0 };
        this.act = { r: p.r, c: this.act.c };
      } else {
        this.anchor = { r: p.r, c: 0 };
        this.act = { r: p.r, c: this.act ? this.act.c : 0 };
      }
      this.rowMode = true;
    } else if (e.shiftKey && this.act) {
      if (!this.anchor || this.rowMode) this.anchor = { ...this.act };
      this.rowMode = false;
      this.act = { r: p.r, c: p.vc };
    } else {
      this.rowMode = false;
      this.anchor = null;
      this.act = { r: p.r, c: p.vc };
    }
    this.selected();
    if (e.button !== 0) return;
    const move = (ev) => {
      const q = this.hit(document.elementFromPoint(ev.clientX, ev.clientY) || document.body);
      if (!q) return;
      const nc = this.rowMode || q.vc < 0 ? this.act.c : q.vc;
      if (q.r === this.act.r && nc === this.act.c) return;
      if (!this.anchor) this.anchor = { ...this.act };
      this.act = { r: q.r, c: nc };
      this.selected();
    };
    const up = () => {
      removeEventListener('mousemove', move);
      removeEventListener('mouseup', up);
    };
    addEventListener('mousemove', move);
    addEventListener('mouseup', up);
  }

  onDblClick(e) {
    const rz = e.target.closest('.rz');
    if (rz) { this.autoFit(+rz.dataset.rz); return; }
    const p = this.hit(e.target);
    if (!p || p.vc < 0) return;
    if (this.o.editable) this.startEdit();
    else this.openValue(p.r, p.vc);
  }

  headerClick(vc, add) {
    if (!this.o.sort) return;
    const name = this.columns[this.cols[vc]].name;
    const i = this.order.findIndex((o) => o.col === name);
    let order = add ? this.order.slice() : [];
    if (i < 0) order.push({ col: name, desc: false });
    else if (!this.order[i].desc) {
      if (add) order[i] = { col: name, desc: true };
      else order = [{ col: name, desc: true }];
    } else if (add) order.splice(i, 1);
    if (this.o.sort === 'local') this.sortLocal(order);
    else if (this.o.onSort) this.o.onSort(order);
  }

  sortLocal(order) {
    if (this.edits.size || this.ins.size || this.del.size) {
      toast('บันทึกหรือยกเลิกการแก้ไขก่อนเรียงข้อมูล');
      return;
    }
    if (!this.orig) this.orig = this.rows.slice();
    this.order = order;
    if (!order.length) this.rows = this.orig.slice();
    else {
      const keys = order.map((o) => ({ c: this.columns.findIndex((x) => x.name === o.col), d: o.desc ? -1 : 1 }));
      const coll = new Intl.Collator('th', { numeric: true });
      this.rows = this.orig.slice().sort((a, b) => {
        for (const k of keys) {
          const x = a[k.c], y = b[k.c];
          if (x === y) continue;
          if (x === null || x === undefined) return -k.d;
          if (y === null || y === undefined) return k.d;
          let r;
          if (this.num[k.c]) r = Number(x) - Number(y);
          else r = coll.compare(typeof x === 'object' ? '' : x, typeof y === 'object' ? '' : y);
          if (r) return r * k.d;
        }
        return 0;
      });
    }
    this.renderHead();
    this.render(true);
  }

  startResize(e, vc) {
    e.preventDefault();
    e.stopPropagation();
    const c = this.cols[vc];
    const x0 = e.clientX, w0 = this.w[c];
    let raf = 0;
    const move = (ev) => {
      this.w[c] = Math.max(40, w0 + ev.clientX - x0);
      if (!raf) raf = requestAnimationFrame(() => { raf = 0; this.layout(); });
    };
    const up = () => {
      removeEventListener('mousemove', move);
      removeEventListener('mouseup', up);
    };
    addEventListener('mousemove', move);
    addEventListener('mouseup', up);
  }

  autoFit(vc) {
    const c = this.cols[vc];
    let n = this.columns[c].name.length * 7.6 + 34;
    for (let r = 0; r < Math.min(this.rows.length, 1000); r++) {
      const v = this.value(r, c);
      const len = v === null || v === undefined ? 4 : typeof v === 'object' ? 14 : Math.min(v.length, 120);
      n = Math.max(n, len * 7.3 + 20);
    }
    this.w[c] = Math.round(clamp(n, 50, 800));
    this.layout();
  }

  // ---- keyboard ----

  onKey(e) {
    if (this.editor) return;
    const ctrl = e.ctrlKey || e.metaKey;
    if (!this.act) {
      if (!this.rows.length || !this.cols.length) return;
      this.act = { r: 0, c: 0 };
    }
    const { r, c } = this.act;
    const last = this.rows.length - 1, lastC = this.cols.length - 1;
    const page = Math.max(1, Math.floor(this.el.clientHeight / RH) - 2);
    let to = null;
    switch (e.key) {
      case 'ArrowUp': to = [ctrl ? 0 : r - 1, c]; break;
      case 'ArrowDown': to = [ctrl ? last : r + 1, c]; break;
      case 'ArrowLeft': to = [r, ctrl ? 0 : c - 1]; break;
      case 'ArrowRight': to = [r, ctrl ? lastC : c + 1]; break;
      case 'Home': to = ctrl ? [0, 0] : [r, 0]; break;
      case 'End': to = ctrl ? [last, lastC] : [r, lastC]; break;
      case 'PageUp': to = [r - page, c]; break;
      case 'PageDown': to = [r + page, c]; break;
      case 'Tab': to = [r, c + (e.shiftKey ? -1 : 1)]; break;
      case 'Enter':
      case 'F2':
        e.preventDefault();
        if (e.shiftKey || !this.o.editable) this.openValue(r, c);
        else this.startEdit();
        return;
      case 'Escape':
        if (this.anchor || this.rowMode) {
          this.anchor = null;
          this.rowMode = false;
          this.selected();
        }
        return;
      case 'Delete':
        if (ctrl) { e.preventDefault(); this.deleteSelected(); return; }
      // fall through
      case 'Backspace':
        if (this.o.editable) { e.preventDefault(); this.startEdit(''); }
        return;
      case 'Insert':
        if (this.o.editable) { e.preventDefault(); this.addRow(); }
        return;
    }
    if (to) {
      e.preventDefault();
      const nr = clamp(to[0], 0, last), nc = clamp(to[1], 0, lastC);
      if (e.shiftKey && e.key !== 'Tab') {
        if (!this.anchor) this.anchor = { r, c };
      } else {
        this.anchor = null;
        this.rowMode = false;
      }
      this.act = { r: nr, c: nc };
      this.ensureVisible(nr, nc);
      this.selected();
      return;
    }
    if (ctrl && !e.shiftKey && !e.altKey) {
      const k = e.key.toLowerCase();
      if (k === 'a') { e.preventDefault(); this.selectAll(); return; }
      if (k === 'z') { e.preventDefault(); this.undo(); return; }
      if (k === '0' && this.o.editable) { e.preventDefault(); this.setNull(); return; }
      return;
    }
    if (!ctrl && !e.altKey && e.key.length === 1 && this.o.editable) {
      e.preventDefault();
      this.startEdit(e.key);
    }
  }

  // ---- editing ----

  canEditCell(r, c, quiet) {
    if (!this.o.editable || this.del.has(r)) return false;
    if (this.o.readOnlyCol && this.o.readOnlyCol(c)) {
      if (!quiet) toast('คอลัมน์ ' + this.columns[c].name + ' คำนวณโดยฐานข้อมูล แก้ไขไม่ได้');
      return false;
    }
    const v = this.value(r, c);
    if (v !== null && typeof v === 'object') {
      if (!quiet) toast('ข้อมูลไบนารีแก้ในตารางไม่ได้ ใช้คำสั่ง SQL แทน');
      return false;
    }
    return true;
  }

  startEdit(initial) {
    if (!this.act) return;
    const { r, c: vc } = this.act;
    const c = this.cols[vc];
    if (!this.canEditCell(r, c)) return;
    const cur = this.value(r, c);
    const text = cur === null || cur === undefined ? '' : cur;
    if (initial === undefined && (text.includes('\n') || text.length > 200)) {
      this.openValue(r, vc);
      return;
    }
    this.ensureVisible(r, vc);
    const inp = h('input.ed', { spellcheck: false });
    inp.value = initial !== undefined ? initial : text;
    if (cur === null) inp.placeholder = 'NULL';
    else if (cur === undefined) inp.placeholder = 'ค่าเริ่มต้น';
    Object.assign(inp.style, { top: r * RH + 'px', left: this.x[vc] + 'px', width: Math.max(this.w[c], 160) + 'px', height: RH + 'px' });
    this.editor = inp;
    this.editing = { r, c, orig: cur };
    this.body.append(inp);
    inp.focus();
    if (initial === undefined) inp.select();
    inp.addEventListener('keydown', (e) => {
      const ctrl = e.ctrlKey || e.metaKey;
      if (ctrl && e.key.toLowerCase() === 's') {
        this.commitEdit();
        this.focus();
        return; // bubbles to the view, which saves
      }
      e.stopPropagation();
      if (e.key === 'Enter' && e.shiftKey) {
        e.preventDefault();
        const v = inp.value;
        this.cancelEdit();
        this.openValue(r, vc, v);
      } else if (e.key === 'Enter') { e.preventDefault(); this.commitEdit(); this.moveBy(1, 0); }
      else if (e.key === 'Tab') { e.preventDefault(); this.commitEdit(); this.moveBy(0, e.shiftKey ? -1 : 1); }
      else if (e.key === 'Escape') { e.preventDefault(); this.cancelEdit(); this.focus(); }
      else if (e.key === 'ArrowUp' || e.key === 'ArrowDown') { e.preventDefault(); this.commitEdit(); this.moveBy(e.key === 'ArrowUp' ? -1 : 1, 0); }
      else if (ctrl && e.key === '0') { e.preventDefault(); this.cancelEdit(); this.setNull(); this.focus(); }
    });
    inp.addEventListener('blur', () => { if (this.editor === inp) this.commitEdit(); });
  }

  commitEdit() {
    const inp = this.editor;
    if (!inp) return;
    const { r, c, orig } = this.editing;
    this.editor = null;
    this.editing = null;
    inp.remove();
    if ((orig === null || orig === undefined) && inp.value === '') return;
    this.setValue(r, c, inp.value);
  }

  cancelEdit() {
    if (!this.editor) return;
    const inp = this.editor;
    this.editor = null;
    this.editing = null;
    inp.remove();
  }

  moveBy(dr, dc) {
    if (!this.act) return;
    this.act = { r: clamp(this.act.r + dr, 0, this.rows.length - 1), c: clamp(this.act.c + dc, 0, this.cols.length - 1) };
    this.anchor = null;
    this.rowMode = false;
    this.ensureVisible(this.act.r, this.act.c);
    this.selected();
    this.focus();
  }

  /** Sets one cell; group collects undo steps for a multi-cell action. */
  setValue(r, c, v, group, quiet) {
    if (!this.canEditCell(r, c, quiet || !!group)) return;
    const base = this.rows[r][c];
    let ed = this.edits.get(r);
    const had = !!ed && ed.has(c);
    const prev = had ? ed.get(c) : undefined;
    if (had ? prev === v : base === v) return;
    const step = { k: 'cell', r, c, had, prev };
    if (group) group.push(step);
    else this.undoStack.push(step);
    if (!this.ins.has(r) && v === base) {
      ed.delete(c);
      if (!ed.size) this.edits.delete(r);
    } else {
      if (!ed) this.edits.set(r, (ed = new Map()));
      ed.set(c, v);
    }
    if (!quiet) this.touched();
  }

  touched() {
    this.render(true);
    if (this.o.onChange) this.o.onChange(this);
    if (this.o.onSelect) this.o.onSelect(this);
  }

  eachSelectedCell(fn) {
    const s = this.selection();
    if (!s) return;
    for (let r = s.r0; r <= s.r1; r++) for (let vc = s.c0; vc <= s.c1; vc++) fn(r, this.cols[vc]);
  }

  setNull() {
    const group = [];
    this.eachSelectedCell((r, c) => this.setValue(r, c, null, group, true));
    if (group.length) this.undoStack.push({ k: 'group', items: group });
    this.touched();
  }

  openValue(r, vc, override) {
    const c = this.cols[vc];
    const col = this.columns[c];
    const cur = this.value(r, c);
    const editable = this.canEditCell(r, c, true);
    if (cur !== null && typeof cur === 'object') {
      toast('ค่าไบนารีขนาด ' + fmtBytes(cur.n));
      return;
    }
    const ta = h('textarea.inp.mono', { rows: 14, spellcheck: false, readOnly: !editable, style: { width: '100%' } });
    ta.value = override !== undefined ? override : cur === null || cur === undefined ? '' : cur;
    const info = h('span.muted', cur === null ? 'ค่าปัจจุบัน: NULL' : (ta.value.length + ' ตัวอักษร'));
    ta.oninput = () => { info.textContent = ta.value.length + ' ตัวอักษร'; };
    const buttons = [{ text: 'คัดลอก', icon: 'copy', close: false, onClick: async () => { await copyText(ta.value); toast('คัดลอกแล้ว'); return false; } }];
    if (editable) {
      buttons.push({ text: 'ตั้งเป็น NULL', onClick: () => { this.setValue(r, c, null); return true; } });
      buttons.push({ text: 'ยกเลิก' });
      buttons.push({ text: 'ตกลง', cls: 'primary', primary: true, onClick: () => { this.setValue(r, c, ta.value); return true; } });
    } else buttons.push({ text: 'ปิด', cls: 'primary', primary: true });
    const m = modal({ title: col.name + (col.type ? ' (' + col.type.toLowerCase() + ')' : ''), body: ta, buttons, wide: true, left: info });
    ta.addEventListener('keydown', (e) => {
      if ((e.ctrlKey || e.metaKey) && e.key === 'Enter' && m.primary) { e.preventDefault(); m.primary.click(); }
    });
    m.done.then(() => this.focus());
  }

  // ---- rows ----

  addRow(values) {
    const r = this.rows.length;
    this.rows.push(new Array(this.columns.length).fill(undefined));
    this.ins.add(r);
    if (values) this.edits.set(r, new Map(values));
    this.undoStack.push({ k: 'insert', r });
    this.layout();
    this.act = { r, c: 0 };
    this.anchor = null;
    this.rowMode = false;
    this.ensureVisible(r, 0);
    this.touched();
    this.focus();
  }

  deleteSelected() {
    if (!this.o.editable) return;
    const rows = this.selectedRows().filter((r) => !this.del.has(r));
    if (!rows.length) return;
    for (const r of rows) this.del.add(r);
    this.undoStack.push({ k: 'delete', rows });
    this.touched();
  }

  /** Puts the selected rows back the way they were loaded. */
  revertSelected() {
    const group = [];
    for (const r of this.selectedRows()) {
      const ed = this.edits.get(r);
      if (this.ins.has(r)) {
        if (!this.del.has(r)) { this.del.add(r); group.push({ k: 'delete', rows: [r] }); }
        continue;
      }
      if (ed) {
        for (const [c, v] of ed) group.push({ k: 'cell', r, c, had: true, prev: v });
        this.edits.delete(r);
      }
      if (this.del.has(r)) { this.del.delete(r); group.push({ k: 'undel', r }); }
    }
    if (group.length) this.undoStack.push({ k: 'group', items: group });
    this.touched();
  }

  undo() {
    const u = this.undoStack.pop();
    if (!u) { toast('ไม่มีอะไรให้ย้อนกลับ'); return; }
    this.applyUndo(u);
    if (this.act) this.act = { r: clamp(this.act.r, 0, Math.max(0, this.rows.length - 1)), c: this.act.c };
    if (!this.rows.length) this.act = null;
    this.layout();
    this.touched();
  }

  applyUndo(u) {
    if (u.k === 'group') {
      for (const x of u.items.slice().reverse()) this.applyUndo(x);
    } else if (u.k === 'cell') {
      let ed = this.edits.get(u.r);
      if (u.had) {
        if (!ed) this.edits.set(u.r, (ed = new Map()));
        ed.set(u.c, u.prev);
      } else if (ed) {
        ed.delete(u.c);
        if (!ed.size) this.edits.delete(u.r);
      }
    } else if (u.k === 'delete') {
      for (const r of u.rows) this.del.delete(r);
    } else if (u.k === 'undel') {
      this.del.add(u.r);
    } else if (u.k === 'insert') {
      this.ins.delete(u.r);
      this.edits.delete(u.r);
      this.del.delete(u.r);
      this.rows.splice(u.r, 1);
    }
  }

  discard() {
    this.cancelEdit();
    this.rows = this.rows.filter((_, r) => !this.ins.has(r));
    this.edits.clear();
    this.ins.clear();
    this.del.clear();
    this.undoStack = [];
    if (this.act && this.act.r >= this.rows.length) this.act = this.rows.length ? { r: this.rows.length - 1, c: this.act.c } : null;
    this.layout();
    this.touched();
  }

  hasChanges() {
    return this.changes().length > 0;
  }

  /** Pending edits in the order they should be written. */
  changes() {
    const out = [];
    for (const r of [...this.del].sort((a, b) => a - b)) if (!this.ins.has(r)) out.push({ op: 'delete', r });
    for (const [r, ed] of this.edits) if (!this.ins.has(r) && !this.del.has(r) && ed.size) out.push({ op: 'update', r, values: ed });
    for (const r of [...this.ins].sort((a, b) => a - b)) if (!this.del.has(r)) out.push({ op: 'insert', r, values: this.edits.get(r) || new Map() });
    return out;
  }

  counts() {
    let u = 0, i = 0, d = 0;
    for (const ch of this.changes()) {
      if (ch.op === 'update') u++;
      else if (ch.op === 'insert') i++;
      else d++;
    }
    return { u, i, d };
  }

  // ---- clipboard ----

  selectionText(withHead) {
    const s = this.selection();
    if (!s) return null;
    const lines = [];
    if (withHead) {
      const hd = [];
      for (let vc = s.c0; vc <= s.c1; vc++) hd.push(this.columns[this.cols[vc]].name);
      lines.push(hd.join('\t'));
    }
    for (let r = s.r0; r <= s.r1; r++) {
      const a = [];
      for (let vc = s.c0; vc <= s.c1; vc++) a.push(copyCell(this.value(r, this.cols[vc])));
      lines.push(a.join('\t'));
    }
    return lines.join('\n');
  }

  onCopy(e) {
    if (this.editor) return;
    const t = this.selectionText(false);
    if (t === null) return;
    e.preventDefault();
    e.clipboardData.setData('text/plain', t);
    const s = this.selection();
    toast('คัดลอก ' + ((s.r1 - s.r0 + 1) * (s.c1 - s.c0 + 1)).toLocaleString() + ' ช่อง');
  }

  onPaste(e) {
    if (this.editor || !this.o.editable || !this.act) return;
    const text = e.clipboardData.getData('text/plain');
    if (!text) return;
    e.preventDefault();
    this.pasteText(text);
  }

  async pasteFromClipboard() {
    let text = '';
    try {
      if (window.runtime && window.runtime.ClipboardGetText) text = await window.runtime.ClipboardGetText();
      else text = await navigator.clipboard.readText();
    } catch {
      toast('อ่านคลิปบอร์ดไม่ได้ — ใช้ Ctrl+V แทน');
      return;
    }
    if (text) this.pasteText(text);
  }

  pasteText(text) {
    const data = parseTSV(text);
    if (!data.length) return;
    const s = this.selection();
    const group = [];
    if (data.length === 1 && data[0].length === 1 && (s.r1 > s.r0 || s.c1 > s.c0)) {
      this.eachSelectedCell((r, c) => this.setValue(r, c, data[0][0], group, true));
    } else {
      let added = false;
      data.forEach((cells, i) => {
        const r = s.r0 + i;
        if (r >= this.rows.length) {
          this.rows.push(new Array(this.columns.length).fill(undefined));
          this.ins.add(r);
          group.push({ k: 'insert', r });
          added = true;
        }
        cells.forEach((v, j) => {
          const vc = s.c0 + j;
          if (vc < this.cols.length) this.setValue(r, this.cols[vc], v, group, true);
        });
      });
      if (added) this.layout();
    }
    if (group.length) this.undoStack.push({ k: 'group', items: group });
    this.touched();
  }

  // ---- context menu ----

  onContext(e) {
    const p = this.hit(e.target);
    if (!p) return;
    e.preventDefault();
    const ed = this.o.editable;
    const cell = this.act ? this.value(this.act.r, this.cols[this.act.c]) : null;
    const items = [
      { label: 'คัดลอก', icon: 'copy', key: 'Ctrl+C', action: () => copyText(this.selectionText(false)) },
      { label: 'คัดลอกพร้อมชื่อคอลัมน์', action: () => copyText(this.selectionText(true)) },
      ...(this.o.extraMenu ? this.o.extraMenu(this) : []),
      '-',
    ];
    if (ed) {
      items.push(
        { label: 'แก้ไขค่า', icon: 'edit', key: 'Enter', action: () => this.startEdit() },
        { label: 'แก้ไขในหน้าต่างใหญ่', key: 'Shift+Enter', action: () => this.openValue(this.act.r, this.act.c) },
        { label: 'ตั้งเป็น NULL', key: 'Ctrl+0', action: () => this.setNull() },
        { label: 'วาง', key: 'Ctrl+V', action: () => this.pasteFromClipboard() },
        '-',
        { label: 'เพิ่มแถว', icon: 'plus', key: 'Insert', action: () => this.addRow() },
        { label: 'ทำสำเนาแถวนี้', icon: 'copy', action: () => this.duplicateRow() },
        { label: 'ลบแถวที่เลือก', icon: 'trash', key: 'Ctrl+Del', danger: true, action: () => this.deleteSelected() },
        { label: 'คืนค่าเดิมของแถวที่เลือก', icon: 'undo', disabled: !this.hasChanges(), action: () => this.revertSelected() },
      );
    } else if (cell !== undefined) {
      items.push({ label: 'ดูค่าเต็ม', icon: 'view', key: 'Enter', action: () => this.openValue(this.act.r, this.act.c) });
    }
    menu(e.clientX, e.clientY, items);
  }

  duplicateRow() {
    if (!this.act) return;
    const r = this.act.r;
    const vals = new Map();
    for (let c = 0; c < this.columns.length; c++) {
      if (this.o.skipOnCopy && this.o.skipOnCopy(c)) continue;
      const v = this.value(r, c);
      if (v === undefined || (v !== null && typeof v === 'object')) continue;
      vals.set(c, v);
    }
    this.addRow(vals);
  }
}
