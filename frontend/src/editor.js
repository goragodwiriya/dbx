// The SQL editor (CodeMirror 6) with the engine's dialect and completion of
// the current database's tables and columns.
import { EditorView, keymap, lineNumbers, highlightActiveLine, highlightActiveLineGutter, drawSelection, dropCursor, rectangularSelection, crosshairCursor, highlightSpecialChars, Decoration, placeholder as cmPlaceholder } from '@codemirror/view';
import { EditorState, Compartment, StateField, StateEffect } from '@codemirror/state';
import { defaultKeymap, history, historyKeymap, indentWithTab } from '@codemirror/commands';
import { sql, MySQL, MariaSQL, PostgreSQL, SQLite, MSSQL, StandardSQL } from '@codemirror/lang-sql';
import { format as formatSQL } from 'sql-formatter';
import { syntaxHighlighting, HighlightStyle, bracketMatching, indentOnInput } from '@codemirror/language';
import { autocompletion, completionKeymap, closeBrackets, closeBracketsKeymap } from '@codemirror/autocomplete';
import { searchKeymap, highlightSelectionMatches } from '@codemirror/search';
import { tags as t } from '@lezer/highlight';

const hl = HighlightStyle.define([
  { tag: t.keyword, color: 'var(--hl-kw)', fontWeight: '600' },
  { tag: [t.string, t.special(t.string)], color: 'var(--hl-str)' },
  { tag: [t.number, t.bool, t.null], color: 'var(--hl-num)' },
  { tag: [t.lineComment, t.blockComment, t.comment], color: 'var(--hl-cmt)', fontStyle: 'italic' },
  { tag: [t.typeName, t.standard(t.name)], color: 'var(--hl-type)' },
  { tag: [t.special(t.name), t.quote], color: 'var(--hl-id)' },
  { tag: t.operator, color: 'var(--hl-op)' },
  { tag: [t.punctuation, t.bracket], color: 'var(--text2)' },
]);

const theme = EditorView.theme({
  '&': { height: '100%', backgroundColor: 'var(--bg)', color: 'var(--text)' },
  '.cm-content': { caretColor: 'var(--text)', padding: '6px 0' },
  '.cm-gutters': { backgroundColor: 'var(--bg2)', color: 'var(--text3)', border: 'none', borderRight: '1px solid var(--line)' },
  '.cm-activeLine': { backgroundColor: 'color-mix(in srgb, var(--accent) 6%, transparent)' },
  '.cm-activeLineGutter': { backgroundColor: 'color-mix(in srgb, var(--accent) 10%, transparent)', color: 'var(--text)' },
  '.cm-cursor, .cm-dropCursor': { borderLeftColor: 'var(--text)' },
  '&.cm-focused .cm-selectionBackground, .cm-selectionBackground, ::selection': { backgroundColor: 'var(--sel) !important' },
  '.cm-selectionMatch': { backgroundColor: 'color-mix(in srgb, var(--warn) 22%, transparent)' },
  '.cm-matchingBracket': { backgroundColor: 'color-mix(in srgb, var(--ok) 25%, transparent)', outline: 'none' },
  '.cm-tooltip': { backgroundColor: 'var(--bg)', border: '1px solid var(--line2)', borderRadius: '6px', boxShadow: 'var(--shadow)' },
  '.cm-tooltip-autocomplete > ul > li[aria-selected]': { backgroundColor: 'var(--accent)', color: 'var(--on-accent)' },
  '.cm-tooltip-autocomplete > ul': { fontFamily: 'var(--mono)', fontSize: '12px' },
  '.cm-panels': { backgroundColor: 'var(--bg2)', color: 'var(--text)' },
  '.cm-panels.cm-panels-top': { borderBottom: '1px solid var(--line)' },
  '.cm-searchMatch': { backgroundColor: 'color-mix(in srgb, var(--warn) 30%, transparent)' },
  '.cm-placeholder': { color: 'var(--text3)' },
  '.cm-textfield': { backgroundColor: 'var(--bg)', border: '1px solid var(--line2)', borderRadius: '4px', color: 'var(--text)' },
  '.cm-button': { backgroundImage: 'none', backgroundColor: 'var(--bg)', border: '1px solid var(--line2)', borderRadius: '4px', color: 'var(--text)' },
});

// Marks for the statement that just ran (green) or failed (red underline).
const setMarks = StateEffect.define();
const marks = StateField.define({
  create: () => Decoration.none,
  update(deco, tr) {
    deco = deco.map(tr.changes);
    for (const e of tr.effects) if (e.is(setMarks)) deco = e.value;
    if (tr.docChanged) deco = Decoration.none;
    return deco;
  },
  provide: (f) => EditorView.decorations.from(f),
});

function dialectFor(driver, version) {
  if (driver === 'postgres') return PostgreSQL;
  if (driver === 'sqlite') return SQLite;
  if (driver === 'mssql') return MSSQL;
  if (driver !== 'mysql') return StandardSQL;
  if (/mariadb/i.test(version || '')) return MariaSQL;
  return MySQL;
}

// sql-formatter's name for each engine.
function formatterLanguage(driver, version) {
  if (driver === 'postgres') return 'postgresql';
  if (driver === 'sqlite') return 'sqlite';
  if (driver === 'mssql') return 'transactsql';
  if (driver === 'mysql') return /mariadb/i.test(version || '') ? 'mariadb' : 'mysql';
  return 'sql';
}

/** Turns {"table": [cols], "schema.table": [cols]} into lang-sql's namespace. */
function namespace(map) {
  const out = {};
  for (const [k, cols] of Object.entries(map || {})) {
    const i = k.indexOf('.');
    if (i > 0) {
      const s = k.slice(0, i);
      if (!out[s] || Array.isArray(out[s])) out[s] = Array.isArray(out[s]) ? { ...out[s] } : out[s] || {};
      out[s][k.slice(i + 1)] = cols;
    } else out[k] = cols;
  }
  return out;
}

/**
 * createEditor(parent, {doc, driver, version, readOnly, onRun(mode), onSave(), onChange(), placeholder})
 */
export function createEditor(parent, o = {}) {
  const lang = new Compartment();
  const ro = new Compartment();
  let driver = o.driver, version = o.version, schema = {};
  const langExt = () => sql({ dialect: dialectFor(driver, version), schema: namespace(schema), upperCaseKeywords: true });
  const run = (mode) => () => { if (o.onRun) o.onRun(mode); return true; };
  const keys = [
    { key: 'Mod-Enter', run: run('current'), preventDefault: true },
    { key: 'Shift-Mod-Enter', run: run('all'), preventDefault: true },
    { key: 'F5', run: run('all'), preventDefault: true },
    { key: 'Mod-s', run: () => { if (o.onSave) o.onSave(); return true; }, preventDefault: true },
    { key: 'Shift-Mod-s', run: () => { if (o.onSaveAs) o.onSaveAs(); return true; }, preventDefault: true },
    { key: 'Shift-Mod-f', run: () => { api.format(); return true; }, preventDefault: true },
  ];
  const view = new EditorView({
    parent,
    state: EditorState.create({
      doc: o.doc || '',
      extensions: [
        keymap.of(keys),
        lineNumbers(),
        highlightActiveLineGutter(),
        highlightSpecialChars(),
        history(),
        drawSelection(),
        dropCursor(),
        EditorState.allowMultipleSelections.of(true),
        indentOnInput(),
        syntaxHighlighting(hl),
        bracketMatching(),
        closeBrackets(),
        autocompletion({ activateOnTyping: true, icons: false }),
        rectangularSelection(),
        crosshairCursor(),
        highlightActiveLine(),
        highlightSelectionMatches(),
        keymap.of([...closeBracketsKeymap, ...defaultKeymap, ...searchKeymap, ...historyKeymap, ...completionKeymap, indentWithTab]),
        lang.of(langExt()),
        ro.of(EditorState.readOnly.of(!!o.readOnly)),
        marks,
        theme,
        EditorView.lineWrapping,
        o.placeholder ? cmPlaceholder(o.placeholder) : [],
        EditorView.updateListener.of((u) => { if (u.docChanged && o.onChange) o.onChange(); }),
      ],
    }),
  });
  const api = {
    view,
    getText: () => view.state.doc.toString(),
    setText(text) {
      view.dispatch({ changes: { from: 0, to: view.state.doc.length, insert: text } });
    },
    insert(text) {
      const r = view.state.selection.main;
      view.dispatch({ changes: { from: r.from, to: r.to, insert: text }, selection: { anchor: r.from + text.length } });
      view.focus();
    },
    cursor: () => view.state.selection.main.head,
    selection() {
      const r = view.state.selection.main;
      return { from: r.from, to: r.to, empty: r.empty };
    },
    setDialect(d, v) {
      driver = d;
      version = v;
      view.dispatch({ effects: lang.reconfigure(langExt()) });
    },
    setSchema(map) {
      schema = map || {};
      view.dispatch({ effects: lang.reconfigure(langExt()) });
    },
    setReadOnly(v) {
      view.dispatch({ effects: ro.reconfigure(EditorState.readOnly.of(v)) });
    },
    /** mark([{from, to, err}]) highlights statements that ran. */
    mark(list) {
      const len = view.state.doc.length;
      const ranges = [];
      for (const m of list) {
        const from = Math.max(0, Math.min(m.from, len)), to = Math.max(from, Math.min(m.to, len));
        if (to > from) ranges.push(Decoration.mark({ class: m.err ? 'cm-errline' : 'cm-ran' }).range(from, to));
      }
      ranges.sort((a, b) => a.from - b.from);
      view.dispatch({ effects: setMarks.of(Decoration.set(ranges, true)) });
      if (list.length) {
        const err = list.find((m) => m.err);
        if (err) view.dispatch({ selection: { anchor: Math.min(err.from, len) }, scrollIntoView: true });
      }
    },
    clearMarks() {
      view.dispatch({ effects: setMarks.of(Decoration.none) });
    },
    /** format() lays out the selection, or the whole text, with the engine's rules. */
    format() {
      const r = view.state.selection.main;
      const from = r.empty ? 0 : r.from, to = r.empty ? view.state.doc.length : r.to;
      const text = view.state.sliceDoc(from, to);
      if (!text.trim()) return true;
      let out;
      try {
        out = formatSQL(text, { language: formatterLanguage(driver, version), keywordCase: 'upper', tabWidth: 2, linesBetweenQueries: 1 });
      } catch (e) {
        if (o.onError) o.onError(new Error('จัดรูปแบบไม่ได้: ' + String(e.message || e).split('\n')[0]));
        return false;
      }
      if (out !== text) view.dispatch({ changes: { from, to, insert: out }, selection: { anchor: from, head: from + out.length } });
      view.focus();
      return true;
    },
    focus: () => view.focus(),
    destroy: () => view.destroy(),
  };
  return api;
}
