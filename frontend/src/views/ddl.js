// Read-only view of an object's CREATE statement.
import { h } from '../util.js';
import { icon } from '../icons.js';
import { call, copyText } from '../api.js';
import { toast } from '../ui.js';
import { conn, live } from '../state.js';
import { createEditor } from '../editor.js';
import * as act from '../actions.js';

export function ddlView(tab, o) {
  const c = conn(o.conn);
  const l = live(o.conn);
  const box = h('div.qeditor', { style: { flex: '1' } });
  const ed = createEditor(box, { doc: '-- กำลังโหลด…', driver: c.driver, version: l && l.version, readOnly: true });
  const load = async () => {
    try {
      ed.setText(await call('DDL', o.conn, o.db, o.obj));
    } catch (e) {
      ed.setText('-- ' + e.message);
    }
  };
  const btn = (ic, text, title, fn) => h('button.btn', { title, on: { click: fn } }, icon(ic), text);
  const el = h('div.pane',
    h('div.toolbar',
      btn('refresh', '', 'โหลดใหม่', load),
      btn('copy', 'คัดลอก', 'คัดลอกทั้งหมด', () => copyText(ed.getText()).then(() => toast('คัดลอกแล้ว'))),
      btn('query', 'เปิดในหน้าคิวรี', 'เปิดคำสั่งนี้ในหน้าคิวรีเพื่อแก้ไขและรัน', () => act.newQuery({ conn: o.conn, db: o.db, sql: ed.getText() + '\n', title: o.obj.name })),
      h('span.grow'),
      h('span.muted', o.obj.kind + (o.obj.table ? ' ของตาราง ' + o.obj.table : ''))),
    box);
  load();
  return { el, destroy: () => ed.destroy() };
}
