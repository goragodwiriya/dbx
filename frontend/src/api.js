// One way to reach the Go side, whichever shell the page runs in:
// the Wails window (window.go bindings) or browser mode (POST /rpc/<Method>).

let token = null;

function rpcToken() {
  if (token) return token;
  const m = location.hash.match(/token=([0-9a-f]+)/);
  if (m) {
    token = m[1];
    sessionStorage.setItem('dbx-token', token);
    history.replaceState(null, '', location.pathname);
  } else {
    token = sessionStorage.getItem('dbx-token');
  }
  return token;
}

export const isDesktop = () => !!(window.go && window.go.app && window.go.app.App);

export async function call(method, ...args) {
  if (isDesktop()) {
    try {
      return await window.go.app.App[method](...args);
    } catch (e) {
      throw new Error(typeof e === 'string' ? e : (e && e.message) || String(e));
    }
  }
  let res;
  try {
    res = await fetch('/rpc/' + method, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', 'X-DBX-Token': rpcToken() || '' },
      body: JSON.stringify(args),
    });
  } catch (e) {
    throw new Error('ติดต่อโปรแกรม DBX ไม่ได้ — โปรแกรมยังทำงานอยู่หรือไม่?');
  }
  if (res.status === 403) throw new Error('สิทธิ์หมดอายุ — เปิดลิงก์จากหน้าต่าง terminal ที่รัน dbx serve อีกครั้ง');
  const j = await res.json();
  if (j.error) throw new Error(j.error);
  return j.result;
}

export async function copyText(text) {
  if (window.runtime && window.runtime.ClipboardSetText) {
    if (await window.runtime.ClipboardSetText(text)) return;
  }
  try {
    await navigator.clipboard.writeText(text);
  } catch {
    const ta = document.createElement('textarea');
    ta.value = text;
    document.body.appendChild(ta);
    ta.select();
    document.execCommand('copy');
    ta.remove();
  }
}
