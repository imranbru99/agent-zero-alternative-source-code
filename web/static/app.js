(() => {
  const $ = (s, r = document) => r.querySelector(s), $$ = (s, r = document) => [...r.querySelectorAll(s)];
  $$('[data-toggle]').forEach(b => b.onclick = () => document.getElementById(b.dataset.toggle).classList.toggle('open'));
  $$('[data-submit]').forEach(s => s.onchange = () => s.form.submit());
  $$('[data-print]').forEach(b => b.onclick = () => print());
  const sent = new WeakMap();
  document.addEventListener('submit', e => {
    const b = e.submitter, f = e.target; if (b && b.dataset.confirm && !confirm(b.dataset.confirm)) return e.preventDefault();
    if (e.defaultPrevented || f.getAttribute('method') !== 'post') return;
    const what = [b?.getAttribute('formaction') || f.getAttribute('action'), ...[...new FormData(f)].map(([k, v]) => k + '=' + (v.name ?? v)), b?.name, b?.value].join('\n');
    if (sent.get(f) === what) return e.preventDefault(); // a double click sends the same form only once
    setTimeout(() => { if (!e.defaultPrevented) { sent.set(f, what); setTimeout(() => sent.delete(f), 10000); } });
  });
  const links = $$('aside nav a').filter(a => location.pathname === a.pathname || (!['/app', '/admin'].includes(a.pathname) && location.pathname.startsWith(a.pathname + '/')));
  if (links.length) links.at(-1).classList.add('on');
  if (document.body.classList.contains('app')) {
    const es = new EventSource('/app/live'); window.live = es;
    addEventListener('pagehide', () => es.close()); addEventListener('pageshow', e => { if (e.persisted) location.reload(); });
    es.addEventListener('notification', e => {
      const d = JSON.parse(e.data), u = $('#unread'); u.hidden = false; u.textContent = +(u.textContent || 0) + 1;
      const t = document.createElement('a'); t.className = 'toast'; t.textContent = d.title; t.href = d.href || '/app/notifications'; document.body.append(t); setTimeout(() => t.remove(), 6000);
    });
  }
})();
(() => {
  // Pages with data-watch follow their job or project. Changed parts are replaced one by one,
  // so that text somebody is typing is kept.
  const w = document.querySelector('[data-watch]'); if (!w) return;
  const want = w.dataset.watch, parts = () => document.querySelectorAll('[data-part]');
  const log = document.querySelector('.term[data-part]');
  const end = () => { if (log) log.scrollTop = log.scrollHeight; }; end();
  const last = new Map(); parts().forEach(p => last.set(p.dataset.part, p.innerHTML));
  const busy = el => [...el.querySelectorAll('textarea,input:not([type=hidden]):not([type=checkbox])')].some(x => x === document.activeElement || x.value !== x.defaultValue);
  let timer = 0, again = false, loading = false;
  const load = async () => {
    if (loading) { again = true; return; } loading = true;
    try {
      const r = await fetch(location.href); if (!r.ok) return;
      const doc = new DOMParser().parseFromString(await r.text(), 'text/html');
      parts().forEach(p => {
        const n = doc.querySelector(`[data-part="${p.dataset.part}"]`); if (!n || n.innerHTML === last.get(p.dataset.part)) return;
        if (n.dataset.key !== undefined && n.dataset.key === p.dataset.key && busy(p)) return;
        const low = p === log && p.scrollHeight - p.scrollTop - p.clientHeight < 80, open = [...p.querySelectorAll('details[open]')].map(d => d.closest('[id]')?.id);
        last.set(p.dataset.part, n.innerHTML); if (n.dataset.key !== undefined) p.dataset.key = n.dataset.key;
        p.replaceChildren(...n.childNodes); open.forEach(i => i && document.getElementById(i)?.querySelector('details')?.setAttribute('open', '')); if (low) end();
      });
    } catch { } finally { loading = false; if (again) { again = false; soon(); } }
  };
  const soon = () => { clearTimeout(timer); timer = setTimeout(load, 150); };
  window.live?.addEventListener('job', e => { const d = JSON.parse(e.data); if (want === 'all' || want === 'any' || +want === d.job || want === 'p' + d.project) soon(); });
  window.live?.addEventListener('open', soon); // also after a lost connection
  window.live?.addEventListener('out', e => {
    const d = JSON.parse(e.data), o = document.getElementById('o' + d.op); if (!o) return;
    const low = log && log.scrollHeight - log.scrollTop - log.clientHeight < 80, inner = o.scrollHeight - o.scrollTop - o.clientHeight < 40;
    o.hidden = false; o.append(d.text); if (o.textContent.length > 9000) o.textContent = o.textContent.slice(-7000); if (inner) o.scrollTop = o.scrollHeight; if (low) end();
  });
  document.addEventListener('keydown', e => { if (e.key === 'Enter' && !e.shiftKey && !e.isComposing && e.target.matches?.('[data-enter]') && e.target.value.trim()) { e.preventDefault(); e.target.form.requestSubmit(); } });
})();
