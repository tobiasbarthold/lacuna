// Desktop glue for the shared web UI (served only inside the Lacuna desktop app):
// external links open in the system browser, export downloads go through a native
// save dialog, and the sidebar gets an "Update data" button.
(function () {
  'use strict';

  function openExternal(href) {
    if (window.runtime && window.runtime.BrowserOpenURL) {
      window.runtime.BrowserOpenURL(href);
      return true;
    }
    return false;
  }

  async function save(href) {
    try {
      const res = await fetch('/desktop/save', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ url: href }),
      });
      if (!res.ok && res.status !== 204) {
        alert('Saving failed: ' + (await res.text()));
      }
    } catch (err) {
      alert('Saving failed: ' + err);
    }
  }

  document.addEventListener('click', (ev) => {
    if (ev.defaultPrevented || ev.button !== 0) return;
    const a = ev.target instanceof Element ? ev.target.closest('a[href]') : null;
    if (!a) return;
    let url;
    try {
      url = new URL(a.getAttribute('href'), location.href);
    } catch (_) {
      return;
    }
    if (url.origin === location.origin) {
      if (a.hasAttribute('download') && url.pathname.startsWith('/api/export')) {
        ev.preventDefault();
        save(url.pathname + url.search);
      }
      return;
    }
    if (/^(https?|mailto):$/.test(url.protocol) && openExternal(url.href)) {
      ev.preventDefault();
    }
  }, true);

  // window.open (e.g. a login page) → system browser.
  const nativeOpen = window.open;
  window.open = function (href, ...rest) {
    try {
      const url = new URL(href, location.href);
      if (url.origin !== location.origin && openExternal(url.href)) return null;
    } catch (_) { /* fall through */ }
    return nativeOpen.call(window, href, ...rest);
  };

  function addUpdateButton() {
    const row = document.querySelector('.sidebar-foot .foot-row');
    if (!row || document.getElementById('desktop-update')) return;
    const b = document.createElement('button');
    b.id = 'desktop-update';
    b.type = 'button';
    b.className = 'ghost small';
    b.title = 'Download the latest data snapshot (Ctrl/Cmd+U)';
    b.textContent = '↻ Update data';
    b.style.flex = '1';
    b.addEventListener('click', () => {
      b.disabled = true;
      fetch('/desktop/update', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: '{}' })
        .finally(() => setTimeout(() => { b.disabled = false; }, 3000));
    });
    const own = document.createElement('div');
    own.className = 'foot-row';
    own.append(b);
    row.before(own);
  }

  document.documentElement.classList.add('desktop');
  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', addUpdateButton);
  } else {
    addUpdateButton();
  }
})();
