// First screen: saved connections as cards, and the keys worth knowing.
import { h, clear, driverName, viaName } from '../util.js';
import { call } from '../api.js';
import { icon } from '../icons.js';
import { state, live } from '../state.js';
import * as tree from '../tree.js';
import * as act from '../actions.js';

export function welcomeView() {
  const cards = h('div.cards');
  for (const c of state.conns) {
    const where = c.driver === 'sqlite' ? (c.path || '').split('/').pop() : c.via === 'http' ? hostOf(c.http.url) : c.host;
    const card = h('div.card', { title: 'คลิกเพื่อเชื่อมต่อ · ดับเบิลคลิกเพื่อเปิดหน้าคิวรี' },
      h('span.cbar', { style: { background: c.color || 'var(--line2)' } }),
      h('div', { style: { minWidth: 0 } },
        h('div.t', c.name, c.env === 'prod' ? h('span.env.prod', { style: { marginLeft: '6px', fontSize: '10px', padding: '0 5px', borderRadius: '3px' } }, 'PROD') : null),
        h('div.s', driverName[c.driver] + ' · ' + viaName[c.via]),
        h('div.s', where || ''),
        live(c.id) ? h('div.s.ok', 'เชื่อมต่ออยู่') : null));
    card.onclick = () => tree.expandConn(c.id);
    card.ondblclick = () => act.newQuery({ conn: c.id });
    cards.append(card);
  }
  const add = h('div.card.add', icon('plus'), 'เพิ่มการเชื่อมต่อ');
  add.onclick = () => act.newConnection();
  cards.append(add);

  // Recent SQL files, filled in once the list arrives.
  const recent = h('div.recent');
  call('RecentFiles').then((list) => {
    clear(recent);
    if (!list || !list.length) {
      recent.append(h('div.muted', 'ยังไม่มี — เปิดไฟล์ .sql ด้วยปุ่ม “เปิดไฟล์”, Ctrl+O, ลากไฟล์มาวาง หรือคลิกขวาที่ไฟล์ › เปิดด้วย DBX'));
      return;
    }
    for (const p of list) {
      const i = p.lastIndexOf('/');
      const row = h('div.rf', { title: p }, icon('file'), h('span.n', p.slice(i + 1)), h('span.d', p.slice(0, i)),
        h('button.x', { title: 'เอาออกจากรายการ', on: { click: (e) => { e.stopPropagation(); call('ForgetRecent', p).then(() => row.remove()); } } }, icon('x')));
      row.onclick = () => act.openRecent(p);
      recent.append(row);
    }
  }).catch(() => {});

  const key = (k, d) => [h('span', ...k.split(' ').map((x, i) => (x === '+' ? ' + ' : h('kbd', x)))), h('span', d)];
  return h('div.welcome', h('div.inner',
    h('h1', 'DBX'),
    h('p.lead', 'จัดการฐานข้อมูล MySQL / MariaDB / PostgreSQL / SQLite / SQL Server ในที่เดียว และใช้เป็นตัวแก้ไฟล์ SQL ได้ — ต่อตรง ผ่าน SSH หรือผ่านเว็บด้วยไฟล์ PHP ไฟล์เดียว'),
    h('h3', state.conns.length ? 'การเชื่อมต่อ' : 'เริ่มต้นด้วยการเพิ่มการเชื่อมต่อ'),
    cards,
    h('div.row', { style: { marginTop: '26px' } }, h('h3', { style: { margin: '0' } }, 'ไฟล์ SQL ล่าสุด'), h('span.grow'),
      h('button.btn', { on: { click: () => act.pickSqlFile() } }, icon('open'), 'เปิดไฟล์…'),
      h('button.btn', { on: { click: () => act.newQuery() } }, icon('query'), 'คิวรีใหม่')),
    recent,
    h('h3', 'ทางลัดที่ใช้บ่อย'),
    h('div.keys',
      key('Ctrl + T', 'เปิดหน้าคิวรีใหม่ (ของการเชื่อมต่อ/ฐานข้อมูลที่เลือกอยู่)'),
      key('Ctrl + Enter', 'รันคำสั่งที่เคอร์เซอร์อยู่ หรือส่วนที่เลือก'),
      key('Ctrl + Shift + Enter', 'รันทุกคำสั่งในหน้าคิวรี'),
      key('Ctrl + F', 'ค้นหาตารางในรายการทางซ้าย (ในหน้าข้อมูล: ไปที่ช่องกรอง)'),
      key('Ctrl + S', 'บันทึกการแก้ไขข้อมูล / โครงสร้าง / ไฟล์ SQL'),
      key('Ctrl + O', 'เปิดไฟล์ SQL'),
      key('Ctrl + Shift + F', 'จัดรูปแบบ SQL (ในหน้าคิวรี)'),
      key('Ctrl + /', 'ใส่/เอาเครื่องหมายคอมเมนต์ (ในหน้าคิวรี)'),
      key('Enter', 'แก้ไขช่องที่เลือกในตาราง (หรือพิมพ์ทับได้เลย)'),
      key('Ctrl + 0', 'ตั้งค่าช่องที่เลือกเป็น NULL'),
      key('Ctrl + Z', 'ย้อนการแก้ไขในตาราง'),
      key('Ctrl + W', 'ปิดแท็บ')),
    h('p.muted', { style: { marginTop: '28px', fontSize: '12px' } },
      'DBX ' + (state.info.version || '') + ' · เก็บการตั้งค่าที่ ' + (state.info.configDir || '') + ' · รหัสผ่านเก็บใน ' + (state.info.secretBackend === 'keyring' ? 'keyring ของระบบ' : 'ไฟล์เข้ารหัส'))));
}

function hostOf(u) {
  try {
    return new URL(u).host;
  } catch {
    return u || '';
  }
}
