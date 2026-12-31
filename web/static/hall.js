(() => {
  // the kit submits a form when "data-submit" changes; the rest here is for the hall
  const live = document.querySelector('[data-live]');
  if (live && window.EventSource) {
    // a page that shows something that has changed offers the news and keeps what is being typed
    const kind = live.dataset.live, id = +live.dataset.id || 0; let busy = false;
    const typing = () => [...document.querySelectorAll('main input:not([type=hidden]),main textarea,main select')].some(e => e.type === 'checkbox' ? e.checked !== e.defaultChecked : e.tagName === 'SELECT' ? [...e.options].some(o => o.selected !== o.defaultSelected) && e.options[0] && !e.options[0].selected : e.value !== e.defaultValue) || document.activeElement?.matches('main input,main textarea,main select');
    const offer = () => { const n = document.getElementById('news'); if (n) n.hidden = false; };
    const start = () => window.live?.addEventListener(kind, e => {
      const d = JSON.parse(e.data); if (id && d.id !== id && live.dataset.any !== '1') return;
      if (busy) return; busy = true;
      setTimeout(async () => {
        busy = false; if (typing()) return offer();
        const r = await fetch(location.href); if (!r.ok || r.redirected || typing()) return offer();
        const doc = new DOMParser().parseFromString(await r.text(), 'text/html'), now = document.querySelector('[data-live]'), next = doc.querySelector('[data-live]');
        if (now && next) now.replaceWith(next); else offer();
      }, 700);
    });
    window.live ? start() : addEventListener('load', start);
  }
  document.addEventListener('click', e => { const b = e.target.closest('[data-copy]'); if (b) { const i = b.parentElement.querySelector('input'); i.select(); navigator.clipboard?.writeText(i.value); b.textContent = 'Copied'; } });
})();
