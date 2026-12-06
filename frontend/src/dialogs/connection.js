// New / edit connection, including the tunnel.php generator.
import { h, clear, fmtMs } from '../util.js';
import { icon } from '../icons.js';
import { call, copyText } from '../api.js';
import { modal, seg, chk, select, toast, fail } from '../ui.js';
import { state } from '../state.js';

const COLORS = ['', '#2563eb', '#16a34a', '#d97706', '#dc2626', '#7c3aed', '#0891b2', '#db2777', '#64748b'];
const PORTS = { mysql: 3306, postgres: 5432, mssql: 1433 };

function blank() {
  return {
    id: '', name: '', group: '', color: '', env: 'dev', readOnly: false,
    driver: 'mysql', via: 'direct', host: '127.0.0.1', port: 3306, user: '', database: '', path: '', sslMode: '',
    ssh: { host: '', port: 22, user: '', auth: 'password', keyPath: '', hostKey: '' },
    http: { url: '', insecure: false, siteConfig: false },
    timeout: 0,
  };
}

/** Resolves {conn, connect} when saved, or null. */
export function connectionDialog(existing) {
  const f = existing ? JSON.parse(JSON.stringify(existing)) : blank();
  f.ssh = { ...blank().ssh, ...(f.ssh || {}) };
  f.http = { ...blank().http, ...(f.http || {}) };
  const has = existing ? { password: existing.hasPassword, sshPassword: existing.hasSshPassword, sshPassphrase: existing.hasSshPassphrase, tunnelKey: existing.hasTunnelKey } : {};
  const sec = {}; // secrets typed in this dialog: name -> string (null = remove)
  let lastTest = null;

  const form = h('div.form');
  const result = h('div');
  const status = h('span.muted');
  const body = h('div.col', form, result);

  const m = modal({
    title: existing ? 'แก้ไขการเชื่อมต่อ' : 'การเชื่อมต่อใหม่',
    icon: 'plug',
    wide: true,
    body,
    left: [h('button.btn.line', { on: { click: () => test() } }, icon('activity'), 'ทดสอบการเชื่อมต่อ'), status],
    buttons: [
      { text: 'ยกเลิก' },
      { text: 'บันทึก', onClick: () => save(false) },
      { text: 'บันทึกและเชื่อมต่อ', cls: 'primary', primary: true, onClick: () => save(true) },
    ],
    dismiss: false,
  });

  // ---- field helpers ----

  const get = (path) => path.split('.').reduce((o, k) => (o ? o[k] : undefined), f);
  const set = (path, v) => {
    const ks = path.split('.');
    let o = f;
    for (const k of ks.slice(0, -1)) o = o[k];
    o[ks[ks.length - 1]] = v;
  };

  function text(path, o = {}) {
    const v = get(path);
    const i = h('input.inp' + (o.mono ? '.mono' : ''), { value: v === undefined || v === null ? '' : String(v), placeholder: o.placeholder, type: o.type || 'text', spellcheck: false, autofocus: o.autofocus });
    if (o.type === 'number') i.min = 0;
    i.addEventListener('input', () => set(path, o.type === 'number' ? Number(i.value) || 0 : i.value));
    if (o.width) i.style.width = o.width;
    return i;
  }

  function secret(name, placeholder) {
    const i = h('input.inp', { type: 'password', autocomplete: 'new-password', placeholder: has[name] ? '•••••• (บันทึกไว้แล้ว — เว้นว่างเพื่อใช้ค่าเดิม)' : placeholder || '' });
    if (sec[name]) i.value = sec[name];
    i.addEventListener('input', () => { sec[name] = i.value; });
    const eye = h('button.btn.icon', { type: 'button', title: 'แสดง/ซ่อน', on: { click: () => { i.type = i.type === 'password' ? 'text' : 'password'; } } }, icon('view'));
    const parts = [i, eye];
    if (has[name]) {
      parts.push(h('button.btn', { type: 'button', title: 'ลบค่าที่บันทึกไว้', on: { click: () => { sec[name] = ''; has[name] = false; i.value = ''; i.placeholder = 'ไม่มี (จะลบค่าที่เคยบันทึก)'; } } }, 'ล้าง'));
    }
    return h('div.row', ...parts.map((p, n) => (n === 0 ? (p.classList.add('grow'), p) : p)));
  }

  const row = (label, ...input) => [h('label', label), input.length > 1 ? h('div.row', ...input) : input[0]];
  const hint = (t) => h('div.hint', t);
  const section = (t) => h('div.fieldset', t);

  // ---- layout ----

  function render() {
    clear(form);
    const groups = [...new Set(state.conns.map((c) => c.group).filter(Boolean))];
    const sqlite = f.driver === 'sqlite';
    if (sqlite && f.via === 'ssh') f.via = 'direct';
    const http = f.via === 'http';

    form.append(...row('ชนิดฐานข้อมูล', seg([['mysql', 'MySQL / MariaDB'], ['postgres', 'PostgreSQL'], ['sqlite', 'SQLite'], ['mssql', 'SQL Server']], f.driver, (v) => {
      if (PORTS[f.driver] === f.port || !f.port) f.port = PORTS[v] || 0;
      f.sslMode = '';
      f.driver = v;
      render();
    })));
    const vias = sqlite ? [['direct', 'ไฟล์ในเครื่องนี้'], ['http', 'ผ่านเว็บ (PHP)']] : [['direct', 'ต่อตรง'], ['ssh', 'ผ่าน SSH'], ['http', 'ผ่านเว็บ (PHP)']];
    form.append(...row('เชื่อมต่อแบบ', seg(vias, f.via, (v) => { f.via = v; render(); })));
    form.append(hint(f.via === 'direct' ? (sqlite ? 'เปิดไฟล์ฐานข้อมูลบนเครื่องนี้' : 'เครื่องนี้ต่อพอร์ตฐานข้อมูลได้โดยตรง เช่น เครื่องตัวเองหรือในวง LAN')
      : f.via === 'ssh' ? 'ต่อเข้าเซิร์ฟเวอร์ด้วย SSH ก่อน แล้วค่อยต่อฐานข้อมูลจากที่นั่น (ไม่ต้องเปิดพอร์ตฐานข้อมูลสู่ภายนอก)'
        : 'ใช้กับโฮสติ้งที่เข้าได้แค่ทางเว็บ: อัปโหลดไฟล์ tunnel.php หนึ่งไฟล์ แล้วโปรแกรมจะคุยกับฐานข้อมูลผ่านไฟล์นั้น (เข้ารหัสทุกครั้ง)'));

    if (http) {
      form.append(section('เว็บ (PHP tunnel)'));
      form.append(...row('URL ของไฟล์', text('http.url', { placeholder: 'https://example.com/dbx-tunnel.php', mono: true, autofocus: !existing })));
      const keyRow = secret('tunnelKey', 'กุญแจที่ใส่ไว้ในไฟล์ tunnel');
      keyRow.append(h('button.btn.line', { type: 'button', on: { click: () => tunnelWizard() } }, icon('file'), 'สร้างไฟล์ tunnel.php…'));
      form.append(...row('กุญแจ', keyRow));
      form.append(hint('ยังไม่มีไฟล์? กด “สร้างไฟล์ tunnel.php” แล้วอัปโหลดไปไว้ในเว็บของคุณ'));
      form.append(h('span'), chk('ใช้ค่าเชื่อมต่อฐานข้อมูลของเว็บ', f.http.siteConfig, (v) => { f.http.siteConfig = v; render(); }, 'อ่านจาก settings/database.php (Kotchasan), wp-config.php (WordPress) หรือ .env (Laravel)'));
      form.append(...row('ไฟล์ CA ของเว็บ', text('http.caFile', { placeholder: 'เว้นว่างเพื่อใช้ CA ของระบบ', mono: true })));
    }

    if (f.via === 'ssh') {
      form.append(section('SSH'));
      form.append(...row('เครื่อง SSH', text('ssh.host', { placeholder: 'เช่น server.example.com', autofocus: !existing }), h('span.muted', 'พอร์ต'), text('ssh.port', { type: 'number', width: '80px' })));
      form.append(...row('ผู้ใช้ SSH', text('ssh.user', { placeholder: 'เช่น ubuntu' })));
      form.append(...row('ยืนยันตัวตน', seg([['password', 'รหัสผ่าน'], ['key', 'ไฟล์คีย์'], ['agent', 'ssh-agent']], f.ssh.auth || 'password', (v) => { f.ssh.auth = v; render(); })));
      if (f.ssh.auth === 'key') {
        const kp = text('ssh.keyPath', { placeholder: '~/.ssh/id_ed25519', mono: true });
        form.append(...row('ไฟล์คีย์', kp, h('button.btn.line', { type: 'button', on: { click: async () => { const p = await call('PickOpenPath', 'เลือกไฟล์คีย์ SSH', []).catch(fail); if (p) { kp.value = p; f.ssh.keyPath = p; } } } }, 'เลือก…')));
        form.append(...row('รหัสผ่านของคีย์', secret('sshPassphrase', 'ถ้าคีย์มีรหัสผ่าน')));
      } else if (f.ssh.auth === 'password' || !f.ssh.auth) {
        form.append(...row('รหัสผ่าน SSH', secret('sshPassword')));
      } else {
        form.append(hint('ใช้คีย์ที่โหลดไว้ใน ssh-agent ของเครื่องนี้'));
      }
      if (f.ssh.hostKey) {
        form.append(...row('ลายนิ้วมือเครื่อง', h('span.mono', { style: { wordBreak: 'break-all' } }, f.ssh.hostKey), h('button.btn', { type: 'button', title: 'ใช้เมื่อเซิร์ฟเวอร์เปลี่ยนคีย์โดยตั้งใจ', on: { click: () => { f.ssh.hostKey = ''; render(); } } }, 'ล้าง')));
      }
    }

    form.append(section(sqlite ? 'ไฟล์ฐานข้อมูล' : 'ฐานข้อมูล' + (f.via === 'ssh' ? ' (มองจากเครื่อง SSH)' : http ? ' (มองจากเว็บเซิร์ฟเวอร์)' : '')));
    if (sqlite) {
      const p = text('path', { placeholder: http ? 'เส้นทางบนเซิร์ฟเวอร์ เช่น /var/www/data/app.db' : '/home/me/data/app.db', mono: true, autofocus: !existing && !http });
      if (http) form.append(...row('ไฟล์บนเซิร์ฟเวอร์', p));
      else {
        form.append(...row('ไฟล์', p,
          h('button.btn.line', { type: 'button', on: { click: async () => { const x = await call('PickOpenPath', 'เลือกไฟล์ SQLite', [{ name: 'SQLite', pattern: '*.db;*.sqlite;*.sqlite3;*.db3' }]).catch(fail); if (x) { p.value = x; f.path = x; if (!f.name) f.name = x.split('/').pop(); } } } }, 'เลือก…'),
          h('button.btn.line', { type: 'button', on: { click: async () => { const x = await call('PickSavePath', 'สร้างไฟล์ SQLite ใหม่', 'database.db', [{ name: 'SQLite', pattern: '*.db;*.sqlite' }]).catch(fail); if (!x) return; try { await call('CreateSQLiteFile', x); p.value = x; f.path = x; if (!f.name) f.name = x.split('/').pop(); toast('สร้างไฟล์แล้ว', 'ok'); } catch (e) { fail(e); } } } }, 'สร้างไฟล์ใหม่…')));
      }
    } else if (http && f.http.siteConfig) {
      form.append(hint('ใช้เครื่อง ผู้ใช้ และรหัสผ่านฐานข้อมูลจากไฟล์ตั้งค่าของเว็บ'));
      form.append(...row('ฐานข้อมูล', text('database', { placeholder: 'เว้นว่าง = ตามไฟล์ตั้งค่าของเว็บ' })));
    } else {
      form.append(...row('เครื่อง (host)', text('host', { placeholder: http ? 'localhost' : f.driver === 'mssql' ? '127.0.0.1 หรือ เครื่อง\\INSTANCE' : '127.0.0.1', autofocus: !existing && f.via === 'direct' }), h('span.muted', 'พอร์ต'), text('port', { type: 'number', width: '90px' })));
      if (f.driver === 'mssql') form.append(hint('ผู้ใช้แบบ SQL Server authentication เช่น sa · ชื่อ instance ใส่ต่อท้ายเครื่องด้วย \\ (เช่น server\\SQLEXPRESS) แล้วเว้นพอร์ตว่าง'));
      form.append(...row('ผู้ใช้', text('user')));
      form.append(...row('รหัสผ่าน', secret('password')));
      form.append(...row('ฐานข้อมูล', text('database', { placeholder: 'ไม่บังคับ — เว้นว่างเพื่อเห็นทุกฐานข้อมูล' })));
      if (!http) {
        const modes = [['', 'อัตโนมัติ'], ['verify-full', 'TLS ตรวจ CA และชื่อเครื่อง'], ['disable', 'ไม่ใช้ TLS']];
        if (f.driver === 'postgres') modes.push(['prefer', 'ใช้ TLS ถ้ามี'], ['require', 'บังคับ TLS']);
        if (f.driver === 'mssql') modes.push(['require', 'เข้ารหัส TLS แต่ไม่ตรวจใบรับรอง (ใบรับรองที่ลงนามเอง)']);
        if (f.env === 'prod' && f.via === 'direct') form.append(hint('ใช้งานจริงผ่าน TCP จะตรวจ CA และชื่อเครื่องเสมอ'));
        else form.append(...row('TLS', select(modes, modes.some(([v]) => v === f.sslMode) ? f.sslMode : '', (v) => { f.sslMode = v; })));
        form.append(...row('ไฟล์ CA', text('caFile', { placeholder: 'เว้นว่างเพื่อใช้ CA ของระบบ', mono: true })));
      }
    }

    form.append(section('ทั่วไป'));
    form.append(...row('ชื่อที่แสดง', text('name', { placeholder: autoName() || 'เช่น เว็บหลัก (Production)' })));
    const sw = h('div.swatches');
    for (const col of COLORS) {
      const b = h('button' + (f.color === col ? '.on' : ''), { type: 'button', title: col || 'ไม่มีสี', style: { background: col || 'var(--bg3)' } });
      b.onclick = () => { f.color = col; for (const x of sw.children) x.classList.toggle('on', x === b); };
      sw.append(b);
    }
    form.append(...row('สี', sw));
    form.append(...row('ใช้กับ', seg([['dev', 'พัฒนา'], ['test', 'ทดสอบ'], ['prod', 'ใช้งานจริง']], f.env || 'dev', (v) => { f.env = v; if (v === 'prod' && !f.color) f.color = '#dc2626'; render(); })));
    form.append(hint('“ใช้งานจริง” จะถามยืนยันก่อนแก้ไขข้อมูลหรือโครงสร้างทุกครั้ง'));
    form.append(...row('ประวัติ SQL', select([['', 'อัตโนมัติ (ปิดเมื่อใช้งานจริง)'], ['off', 'ปิด'], ['on', 'บันทึก']], f.historyMode || '', (v) => { f.historyMode = v; })));
    const grp = text('group', { placeholder: 'ไม่บังคับ เช่น ลูกค้า A' });
    grp.setAttribute('list', 'dbx-groups');
    form.append(...row('กลุ่ม', grp, h('datalist', { id: 'dbx-groups' }, groups.map((g) => h('option', { value: g })))));
    form.append(h('span'), chk('อ่านอย่างเดียว (ป้องกันการแก้ไขโดยไม่ตั้งใจ)', f.readOnly, (v) => { f.readOnly = v; }));
  }

  function autoName() {
    if (f.driver === 'sqlite') return f.path ? f.path.split('/').pop() : '';
    if (f.via === 'http' && f.http.url) {
      try { return new URL(f.http.url).host; } catch { return ''; }
    }
    if (f.via === 'ssh' && f.ssh.host) return f.ssh.host;
    return f.host ? (f.user ? f.user + '@' : '') + f.host : '';
  }

  function secretsInput() {
    const out = {};
    for (const k of ['password', 'sshPassword', 'sshPassphrase', 'tunnelKey']) if (k in sec && (sec[k] !== '' || !has[k])) out[k] = sec[k];
    return out;
  }

  function payload() {
    const c = JSON.parse(JSON.stringify(f));
    for (const k of ['hasPassword', 'hasSshPassword', 'hasSshPassphrase', 'hasTunnelKey', 'connected']) delete c[k];
    if (!c.name.trim()) c.name = autoName() || 'การเชื่อมต่อใหม่';
    c.port = Number(c.port) || 0;
    c.ssh.port = Number(c.ssh.port) || 22;
    c.http.url = c.http.url.trim();
    c.http.insecure = false;
    c.host = c.host.trim();
    return c;
  }

  async function test() {
    status.className = 'muted';
    status.textContent = 'กำลังทดสอบ…';
    clear(result);
    try {
      const r = await call('TestConnection', payload(), secretsInput());
      lastTest = r;
      status.className = 'ok';
      status.textContent = 'เชื่อมต่อได้ · ' + fmtMs(r.ms);
      const box = h('div.box.ok', h('b', icon('check'), ' เชื่อมต่อสำเร็จ'), h('div', r.version));
      if (r.hostKey && !f.ssh.hostKey) {
        f.ssh.hostKey = r.hostKey;
        box.append(h('div', { style: { fontSize: '12px', marginTop: '4px' } }, 'ลายนิ้วมือเครื่อง SSH (จะจำไว้เพื่อป้องกันการปลอมเครื่อง): ', h('span.mono', r.hostKey)));
      }
      if (r.tunnel) box.append(h('div', { style: { fontSize: '12px', marginTop: '4px' } }, `tunnel: PHP ${r.tunnel.php} · ${r.tunnel.server || ''} · ไดรเวอร์ ${(r.tunnel.drivers || []).join(', ')}${r.tunnel.readonly ? ' · อ่านอย่างเดียว' : ''}`));
      if (r.tunnel) {
        const t = r.tunnel;
        const destination = t.targetMode === 'client' ? 'เลือกจากแอป' : (t.target?.path || t.target?.dbname || t.site?.dbname || (t.targetMode === 'fixed' ? 'ทุกฐานข้อมูลของผู้ใช้ ' + (t.target?.user || '') : ''));
        box.append(h('div', 'ปลายทาง ' + destination + ' · IP ที่โฮสต์เห็น ' + t.clientIP + ' · หมดอายุ ' + (t.expires === -1 ? 'ไม่มี' : new Date(t.expires * 1000).toLocaleString('th-TH')) + (t.replayReady ? ' · ระบบกันคำขอซ้ำพร้อม' : '')));
      }
      result.append(box);
    } catch (e) {
      status.className = 'err';
      status.textContent = 'เชื่อมต่อไม่ได้';
      result.append(h('div.box.err', explain(e.message)));
    }
  }

  async function save(connect) {
    try {
      const v = await call('SaveConnection', payload(), secretsInput());
      return { conn: v, connect };
    } catch (e) {
      fail(e);
      return false;
    }
  }

  // ---- tunnel.php wizard ----

  async function tunnelWizard() {
    let key = sec.tunnelKey || '';
    if (!key && !has.tunnelKey) key = await call('NewTunnelKey');
    if (!key && has.tunnelKey) {
      const ok = await new Promise((resolve) => {
        const mm = modal({
          title: 'กุญแจ tunnel', body: h('div', 'กุญแจเดิมถูกเก็บไว้อย่างปลอดภัยและอ่านกลับไม่ได้ สร้างกุญแจใหม่สำหรับไฟล์ใหม่หรือไม่? (ไฟล์เดิมบนเว็บจะใช้กับการเชื่อมต่อนี้ไม่ได้อีก)'),
          buttons: [{ text: 'ยกเลิก', value: false }, { text: 'สร้างกุญแจใหม่', cls: 'primary', primary: true, value: true }],
        });
        mm.done.then(resolve);
      });
      if (!ok) return;
      key = await call('NewTunnelKey');
    }
    const target = {
      driver: { postgres: 'pgsql', mssql: 'sqlsrv' }[f.driver] || f.driver,
      host: f.host.trim() || 'localhost',
      port: Number(f.port) || 0,
      dbname: f.database,
      user: f.user,
      path: f.path,
    };
    const opts = { key, siteConfig: f.http.siteConfig, target };
    let generated;
    const fname = 'dbx-' + Math.random().toString(16).slice(2, 10) + '.php';
    const ips = h('input.inp', { placeholder: 'เว้นว่าง = ทุก IP  หรือ เช่น 203.0.113.5, 198.51.100.0/24', spellcheck: false });
    const expHint = h('div.muted', { style: { fontSize: '12px' } });
    const exp = select([['1', '1 วัน'], ['7', '7 วัน'], ['30', '30 วัน'], ['90', '90 วัน'], ['never', 'ไม่มีวันหมดอายุ']], '1', (v) => {
      expHint.textContent = v === 'never' ? 'ไฟล์จะใช้ได้จนกว่าจะลบไฟล์หรือสร้างกุญแจใหม่ — ควรจำกัด IP และใช้ผู้ใช้ฐานข้อมูลที่มีสิทธิ์เท่าที่จำเป็น' : '';
    });
    const ro = chk('อ่านอย่างเดียว', true);
    const site = chk('ใช้ค่าเชื่อมต่อฐานข้อมูลของเว็บ (Kotchasan / WordPress / Laravel)', opts.siteConfig);
    const external = chk('อ่านกุญแจจาก DBX_TUNNEL_KEY บนเซิร์ฟเวอร์', false);
    // Empty = every database the user can open; a name pins the file to that database.
    const dbInput = h('input.inp', { value: f.database || '', placeholder: 'เว้นว่าง = ทุกฐานข้อมูลที่ผู้ใช้นี้มีสิทธิ์', spellcheck: false });
    const envKey = h('button.btn.line', { type: 'button', style: { alignSelf: 'flex-start' }, on: { click: async () => { await copyText(key); toast('คัดลอกค่าสำหรับ DBX_TUNNEL_KEY แล้ว'); } } }, 'คัดลอกกุญแจสำหรับตั้งบนเซิร์ฟเวอร์');
    const collect = () => {
      opts.externalKey = external.input.checked;
      opts.writable = !ro.input.checked;
      opts.siteConfig = site.input.checked;
      opts.allowIps = ips.value.split(/[\s,]+/).filter(Boolean);
      opts.noExpiry = exp.value === 'never';
      opts.expireDays = opts.noExpiry ? 0 : Number(exp.value);
      target.dbname = dbInput.value.trim();
      return opts;
    };
    const ready = () => {
      collect();
      if (target.driver !== 'sqlite' && !opts.siteConfig && !target.user) {
        toast('ระบุผู้ใช้ฐานข้อมูลในหน้าการเชื่อมต่อก่อนสร้างไฟล์', 'err');
        return false;
      }
      return true;
    };
    const steps = h('ol', { style: { margin: '0', paddingLeft: '20px', lineHeight: '1.8' } },
      h('li', 'บันทึกไฟล์ ', h('span.mono', fname), ' สำหรับเซิร์ฟเวอร์และผู้ใช้ที่ระบุในการเชื่อมต่อนี้'),
      h('li', 'อัปโหลดไฟล์ไปไว้ในเว็บ เช่น ผ่าน SFTP หรือ HTTPS File Manager ของโฮสติ้ง'),
      h('li', 'ใส่ URL ของไฟล์นั้นในช่อง “URL ของไฟล์” แล้วกด “ทดสอบการเชื่อมต่อ”'));
    const wm = modal({
      title: 'สร้างไฟล์ tunnel.php', icon: 'globe', wide: true,
      body: h('div.col',
        h('div.box', steps),
        h('div.form', ...(target.driver === 'sqlite' ? [] : [h('label', 'ฐานข้อมูล'), dbInput]), h('label', 'ตัวเลือก'), h('div.col', ro, site, external, envKey), h('label', 'จำกัด IP'), ips, h('label', 'หมดอายุ'), h('div.col', exp, expHint)),
        h('div.muted', { style: { fontSize: '12px' } }, 'ไฟล์นี้ต้องใช้กุญแจทุกครั้ง ข้อมูลเข้ารหัสแบบ AES-256-GCM/XChaCha20 ใครไม่มีกุญแจจะเห็นเป็นหน้า 404 · ใช้งานเสร็จแล้วลบไฟล์ได้จากเมนูของการเชื่อมต่อ')),
      buttons: [
        { text: 'คัดลอกโค้ด', icon: 'copy', close: false, onClick: async () => { if (!ready()) return false; await copyText(await call('BuildTunnel', opts)); generated = { ...opts }; toast('คัดลอกโค้ด PHP แล้ว'); return false; } },
        { text: 'ปิด' },
        {
          text: 'บันทึกไฟล์…', icon: 'save', cls: 'primary', primary: true,
          onClick: async () => {
            if (!ready()) return false;
            const p = await call('SaveTunnel', opts, fname);
            if (!p) return false;
            generated = { ...opts };
            toast('บันทึกที่ ' + p, 'ok');
            return true;
          },
        },
      ],
    });
    await wm.done;
    if (!generated) return;
    sec.tunnelKey = generated.key;
    has.tunnelKey = false;
    f.readOnly = !generated.writable || f.readOnly;
    f.http.siteConfig = generated.siteConfig;
    // The tunnel only accepts the database it was built for.
    if (!generated.siteConfig && generated.target.dbname) f.database = generated.target.dbname;
    if (!f.http.url) f.http.url = 'https://';
    render();
  }

  render();
  return m.done.then((v) => (v && v.conn ? v : null));
}

/** Adds a plain-language hint to common connection errors. */
function explain(msg) {
  const tips = [
    [/connection refused|connect: connection refused/i, 'เครื่องปลายทางไม่รับการเชื่อมต่อที่พอร์ตนี้ — ฐานข้อมูลทำงานอยู่หรือไม่ พอร์ตถูกต้องหรือไม่'],
    [/access denied|password authentication failed|authentication failed/i, 'ชื่อผู้ใช้หรือรหัสผ่านไม่ถูกต้อง หรือผู้ใช้นี้ไม่ได้รับอนุญาตจากเครื่องนี้'],
    [/no such host|server misbehaving|lookup /i, 'หาเครื่องตามชื่อนี้ไม่เจอ — ตรวจสอบชื่อเครื่อง'],
    [/i\/o timeout|deadline exceeded|timeout/i, 'รอนานเกินไป — อาจมีไฟร์วอลล์กั้น หรือเครื่องปลายทางไม่ตอบ'],
    [/unknown database|does not exist/i, 'ไม่มีฐานข้อมูลชื่อนี้ — ลองเว้นช่องฐานข้อมูลว่างไว้'],
    [/404/i, 'ไม่พบไฟล์ tunnel หรือกุญแจไม่ตรงกัน (tunnel ตอบ 404 กับคำขอที่ไม่มีกุญแจถูกต้อง)'],
    [/x509|certificate/i, 'ใบรับรอง HTTPS ไม่ถูกต้อง — ถ้าเป็นเครื่องทดสอบ ติ๊ก “ยอมรับใบรับรองที่ลงนามเอง”'],
    [/decryption password incorrect|passphrase/i, 'รหัสผ่านของไฟล์คีย์ SSH ไม่ถูกต้อง (ช่อง “รหัสผ่านของคีย์”)'],
    [/unable to authenticate|no supported methods remain/i, 'เซิร์ฟเวอร์ SSH ไม่ยอมรับผู้ใช้/รหัสผ่าน/คีย์นี้'],
    [/host key/i, 'ลายนิ้วมือเครื่อง SSH ไม่ตรงกับที่เคยจำไว้ — ถ้าเซิร์ฟเวอร์เปลี่ยนคีย์จริง กด “ล้าง” ที่ลายนิ้วมือแล้วลองใหม่'],
  ];
  const t = tips.find(([re]) => re.test(msg));
  return t ? [h('div', msg), h('div', { style: { marginTop: '6px', color: 'var(--text)' } }, '💡 ', t[1])] : msg;
}
