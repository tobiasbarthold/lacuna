// Lacuna UI entry: hash router, keyboard shortcuts, theme and data status.
import { api } from './api.js';
import { h, clear, fmtInt, relTime, toast } from './ui.js';
import * as feed from './views/feed.js';
import * as item from './views/item.js';
import * as problems from './views/problems.js';
import * as problem from './views/problem.js';
import * as search from './views/search.js';
import * as idea from './views/idea.js';
import * as watchlist from './views/watchlist.js';
import * as foryou from './views/foryou.js';
import * as settings from './views/settings.js';

const views = { feed, item, problems, problem, search, idea, watchlist, foryou, settings };
const viewEl = document.getElementById('view');
let status = null;
let renderSeq = 0;

export function parseHash() {
  const raw = location.hash.replace(/^#\/?/, '');
  const [path, qs] = raw.split('?');
  const [name, ...rest] = path.split('/');
  return {
    name: views[name] ? name : 'feed',
    arg: rest.length ? decodeURIComponent(rest.join('/')) : '',
    params: Object.fromEntries(new URLSearchParams(qs || '')),
  };
}

// go replaces the current route's query params (keeps the view).
export function setParams(name, params, replace = false) {
  const qs = new URLSearchParams(Object.entries(params).filter(([, v]) => v !== '' && v != null)).toString();
  const hash = '#/' + name + (qs ? '?' + qs : '');
  if (replace) history.replaceState(null, '', hash);
  else location.hash = hash;
}

async function route() {
  const r = parseHash();
  const seq = ++renderSeq;
  document.querySelectorAll('.nav a').forEach((a) => {
    const rt = a.dataset.route;
    a.classList.toggle('active', rt === r.name || (rt === 'problems' && r.name === 'problem') || (rt === 'feed' && r.name === 'item'));
  });
  const root = h('div', { class: 'page' });
  clear(viewEl).append(root);
  if (r.name === 'search') document.getElementById('search-input').value = r.params.q || '';
  try {
    await views[r.name].render(root, r, { status, setParams, isCurrent: () => seq === renderSeq });
  } catch (e) {
    console.error(e);
  }
  if (seq === renderSeq && !r.params._keep) window.scrollTo(0, 0);
}

// --- data status in the sidebar ---

async function loadStatus() {
  const el = document.getElementById('data-status');
  try {
    status = await api.get('status');
    clear(el);
    if (!status.has_data) {
      el.append(h('b', null, 'No data yet'), h('br'), 'Run ', h('code', null, 'lacuna update'));
    } else {
      el.append(h('b', null, fmtInt(status.items)), ' feed items · ', h('b', null, fmtInt(status.problems)), ' problems',
        h('br'), 'Data from ', h('span', { title: status.ref_time }, relTime(status.ref_time)));
    }
    paintBadge(status.watch_new);
    document.getElementById('gh-user').textContent = status.github ? '@' + status.github : '';
  } catch (e) {
    clear(el).append(h('b', null, 'Server offline'), h('br'), 'Start ', h('code', null, 'lacuna serve'));
  }
}

function paintBadge(n) {
  const b = document.getElementById('wl-badge');
  b.hidden = !n;
  b.textContent = n || '';
}

document.addEventListener('lacuna:status', () => { loadStatus(); });

document.addEventListener('lacuna:watchlist', async () => {
  try { const s = await api.get('status'); paintBadge(s.watch_new); } catch { /* ignore */ }
});

// --- theme ---

function applyTheme(t) {
  if (t === 'light' || t === 'dark') document.documentElement.dataset.theme = t;
  else delete document.documentElement.dataset.theme;
}
function currentTheme() {
  const t = document.documentElement.dataset.theme;
  if (t) return t;
  return matchMedia('(prefers-color-scheme: light)').matches ? 'light' : 'dark';
}
function toggleTheme() {
  const next = currentTheme() === 'dark' ? 'light' : 'dark';
  applyTheme(next);
  try { localStorage.setItem('lacuna.theme', next); } catch { /* private mode */ }
  api.post('prefs', { theme: next }).catch(() => {});
  toast(next === 'dark' ? 'Dark theme' : 'Light theme');
}
try {
  const q = new URLSearchParams(location.search).get('theme');
  applyTheme(q || localStorage.getItem('lacuna.theme'));
} catch { /* ignore */ }
api.get('prefs').then((p) => {
  if (p && p.theme && !new URLSearchParams(location.search).get('theme')) applyTheme(p.theme);
}).catch(() => {});

// --- keyboard ---

function selectables() { return [...viewEl.querySelectorAll('.selectable')]; }
function moveSel(d) {
  const els = selectables();
  if (!els.length) return;
  let i = els.findIndex((e) => e.classList.contains('sel'));
  if (i >= 0) els[i].classList.remove('sel');
  i = i < 0 ? (d > 0 ? 0 : els.length - 1) : Math.max(0, Math.min(els.length - 1, i + d));
  els[i].classList.add('sel');
  els[i].scrollIntoView({ block: 'nearest', behavior: 'smooth' });
}
function selected() { return viewEl.querySelector('.selectable.sel'); }

const help = document.getElementById('help');
help.addEventListener('click', (e) => { if (e.target === help || e.target.dataset.close !== undefined) help.hidden = true; });
document.getElementById('help-toggle').addEventListener('click', () => { help.hidden = !help.hidden; });
document.getElementById('theme-toggle').addEventListener('click', toggleTheme);

document.addEventListener('keydown', (e) => {
  if (e.metaKey || e.ctrlKey || e.altKey) return;
  const tag = (e.target.tagName || '').toLowerCase();
  const typing = tag === 'input' || tag === 'textarea' || tag === 'select' || e.target.isContentEditable;
  if (e.key === 'Escape') {
    if (!help.hidden) { help.hidden = true; return; }
    if (typing) { e.target.blur(); return; }
    const r = parseHash();
    if (r.name === 'problem') history.length > 1 ? history.back() : (location.hash = '#/problems');
    else if (r.name === 'item') history.length > 1 ? history.back() : (location.hash = '#/feed');
    return;
  }
  if (typing) return;
  const nav = { 1: '#/feed', 2: '#/foryou', 3: '#/problems', 4: '#/idea', 5: '#/watchlist' };
  if (nav[e.key]) { location.hash = nav[e.key]; e.preventDefault(); return; }
  const sel = selected();
  switch (e.key) {
    case '/': e.preventDefault(); document.getElementById('search-input').focus(); break;
    case '?': help.hidden = !help.hidden; break;
    case 'j': moveSel(1); break;
    case 'k': moveSel(-1); break;
    case 'Enter': case 'o': if (sel && sel._open) { e.preventDefault(); sel._open(); } break;
    case 's': if (sel && sel._star) sel._star(); break;
    case 'h': if (sel && sel._hide) sel._hide(); break;
    case 'w': if (sel && sel._watch) sel._watch(); else { const b = viewEl.querySelector('[data-watch-main]'); if (b) b.click(); } break;
    case 'm': { const b = document.getElementById('load-more'); if (b && !b.disabled) b.click(); break; }
    case 't': toggleTheme(); break;
    default: return;
  }
});

document.getElementById('search-form').addEventListener('submit', (e) => {
  e.preventDefault();
  const q = document.getElementById('search-input').value.trim();
  location.hash = '#/search' + (q ? '?q=' + encodeURIComponent(q) : '');
});

window.addEventListener('hashchange', route);
loadStatus().then(route);
if (new URLSearchParams(location.search).has('harness')) import('../test/harness.js').catch((e) => console.error(e));
setInterval(loadStatus, 60_000);
