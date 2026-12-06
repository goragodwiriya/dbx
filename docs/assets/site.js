// DBX website: mobile menu, copy buttons, screenshot tabs, lightbox, manual table of contents.
(() => {
  const $$ = (s, el = document) => [...el.querySelectorAll(s)];

  // Mobile menu
  const nav = document.querySelector('.nav');
  const menuBtn = document.querySelector('.menu-btn');
  if (menuBtn) {
    menuBtn.addEventListener('click', () => {
      const open = nav.classList.toggle('open');
      menuBtn.setAttribute('aria-expanded', open);
    });
    $$('.nav nav a').forEach((a) => a.addEventListener('click', () => nav.classList.remove('open')));
  }

  // Copy buttons on code blocks (comments and prompts are left out)
  $$('.code').forEach((box) => {
    const pre = box.querySelector('pre');
    const btn = document.createElement('button');
    btn.className = 'copy';
    btn.type = 'button';
    btn.textContent = 'คัดลอก';
    btn.addEventListener('click', async () => {
      const clone = pre.cloneNode(true);
      clone.querySelectorAll('.c, .p').forEach((n) => n.remove());
      const text = clone.textContent.split('\n').map((l) => l.trimEnd()).filter(Boolean).join('\n');
      try {
        await navigator.clipboard.writeText(text);
        btn.textContent = 'คัดลอกแล้ว ✓';
      } catch {
        btn.textContent = 'คัดลอกไม่ได้';
      }
      setTimeout(() => (btn.textContent = 'คัดลอก'), 1600);
    });
    box.append(btn);
  });

  // Screenshot tabs
  const tabs = $$('.shots-tabs button');
  tabs.forEach((t) => t.addEventListener('click', () => {
    tabs.forEach((x) => x.setAttribute('aria-selected', x === t));
    $$('.shot-panel').forEach((p) => p.classList.toggle('on', p.id === t.getAttribute('aria-controls')));
  }));

  // Lightbox
  const box = document.createElement('div');
  box.className = 'lightbox';
  box.setAttribute('role', 'dialog');
  box.setAttribute('aria-label', 'ภาพหน้าจอขนาดเต็ม');
  const big = document.createElement('img');
  box.append(big);
  document.body.append(box);
  const close = () => box.classList.remove('on');
  box.addEventListener('click', close);
  document.addEventListener('keydown', (e) => { if (e.key === 'Escape') close(); });
  $$('img.zoom').forEach((img) => {
    img.tabIndex = 0;
    const open = () => { big.src = img.currentSrc || img.src; big.alt = img.alt; box.classList.add('on'); };
    img.addEventListener('click', open);
    img.addEventListener('keydown', (e) => { if (e.key === 'Enter') open(); });
  });

  // Manual: highlight the section in view
  const links = $$('.toc a[href^="#"]');
  if (links.length && 'IntersectionObserver' in window) {
    const byId = new Map(links.map((a) => [a.getAttribute('href').slice(1), a]));
    const seen = new Set();
    const io = new IntersectionObserver((entries) => {
      entries.forEach((e) => (e.isIntersecting ? seen.add(e.target.id) : seen.delete(e.target.id)));
      const first = [...byId.keys()].find((id) => seen.has(id));
      if (first) links.forEach((a) => a.classList.toggle('on', a === byId.get(first)));
    }, { rootMargin: '-80px 0px -65% 0px' });
    byId.forEach((_, id) => { const el = document.getElementById(id); if (el) io.observe(el); });
  }
})();
