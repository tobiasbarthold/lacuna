import { tex } from './tex.js';
// Cards for feed items and problems, shared by all views. Each selectable card exposes
// el._open / el._star / el._hide / el._watch for the keyboard handler in app.js.
import { h, enc, fieldLabel, relTime, impactLabel, sourceName, KIND_NAMES, statusBadge, strengthBadge, bar, toast } from './ui.js';
import { api } from './api.js';
import { communityBadge, voteCount } from './contrib.js';

const add = (el, ...kids) => el.append(...kids.flat(Infinity).filter((k) => k != null && k !== false && k !== ''));

export function itemCard(it, opts = {}) {
  const href = '#/item/' + enc(it.id);
  const starBtn = h('button', { class: 'icon-btn', type: 'button', title: 'Star (s) – trains “For you”', 'aria-label': 'Star' });
  const hideBtn = h('button', { class: 'icon-btn', type: 'button', title: 'Hide (h)', 'aria-label': 'Hide' }, '⊘');
  const card = h('article', { class: ['card', 'selectable'], dataset: { id: it.id } });
  let fb = it.feedback || '';
  const paint = () => {
    starBtn.textContent = fb === 'star' ? '★' : '☆';
    starBtn.classList.toggle('starred', fb === 'star');
    hideBtn.classList.toggle('hidden-on', fb === 'hide');
    card.classList.toggle('is-hidden', fb === 'hide');
  };
  const setFb = async (action) => {
    const next = fb === action ? '' : action;
    try {
      await api.post('feedback', { kind: 'item', id: it.id, action: next });
      fb = next;
      paint();
      toast(next === 'star' ? 'Starred – “For you” will lean towards this' : next === 'hide' ? 'Hidden from the feed' : 'Mark removed');
    } catch (e) { toast('Could not save: ' + e.message); }
  };
  starBtn.addEventListener('click', () => setFb('star'));
  hideBtn.addEventListener('click', () => setFb('hide'));
  paint();
  card._open = () => { location.hash = href; };
  card._star = () => setFb('star');
  card._hide = () => setFb('hide');

  const imp = impactLabel(it.impact);
  const authors = (it.authors || []).slice(0, 3).join(', ') + ((it.authors || []).length > 3 || it.more_authors ? ' et al.' : '');
  add(card,
    opts.rank ? h('span', { class: 'rank-num' }, opts.rank) : null,
    h('div', { class: 'card-main' },
      h('div', { class: 'meta' },
        h('span', { class: 'badge' }, KIND_NAMES[it.kind] || it.kind),
        it.field && fieldLabel(it.field),
        it.date && h('span', { title: new Date(it.date).toUTCString() }, relTime(it.date, opts.ref)),
        (it.sources || []).length > 0 && h('span', null, (it.sources || []).map(sourceName).join(' + ')),
        authors && h('span', { class: 'authors' }, authors),
        voteCount(it.votes)),
      h('h2', { class: 'card-title' }, h('a', { href }, tex(it.title || it.id))),
      it.summary && h('p', { class: 'summary' }, tex(it.summary)),
      opts.why && it.why && h('p', { class: 'why' }, '↳ because you ' + it.why.replace(/^starred /, 'starred “').replace(/^watching /, 'watch “') + '”'),
      (it.tags || []).length > 0 && h('div', { class: 'chips' }, it.tags.slice(0, 7).map((t) =>
        h('button', { type: 'button', class: ['chip', opts.tag === t && 'on'], onclick: () => opts.onTag && opts.onTag(t) }, t)))),
    h('div', { class: 'card-side' },
      it.similarity ? h('span', { class: 'sim', title: 'cosine similarity' }, it.similarity.toFixed(2)) :
        imp && h('span', { class: ['impact', it.impact >= 0.9 && 'hot'], title: 'Predicted impact percentile within its kind and field (last 30 days)' }, imp),
      h('div', { class: 'actions' }, starBtn, hideBtn,
        it.url && h('a', { class: 'icon-btn', href: it.url, target: '_blank', rel: 'noopener noreferrer', title: 'Open source page', 'aria-label': 'Open source' }, '↗'))));
  return card;
}

export function watchButton(id, watched, { small = true, onChange } = {}) {
  let on = !!watched;
  const btn = h('button', { type: 'button', class: ['ghost', small && 'small'], title: 'I want to work on this (w)' });
  const paint = () => {
    btn.textContent = on ? '◉ Working on it' : '○ Work on this';
    btn.classList.toggle('on-watch', on);
  };
  const toggle = async () => {
    try {
      await api.post('watchlist', { id, watch: !on });
      on = !on;
      paint();
      toast(on ? 'Added to “Working on”' : 'Removed from “Working on”');
      document.dispatchEvent(new CustomEvent('lacuna:watchlist'));
      onChange && onChange(on);
    } catch (e) { toast('Could not save: ' + e.message); }
  };
  btn.addEventListener('click', toggle);
  btn._toggle = toggle;
  paint();
  return btn;
}

export function problemCard(p, opts = {}) {
  const href = '#/problem/' + enc(p.id);
  const wb = watchButton(p.id, p.watched);
  const card = h('article', { class: ['card', 'selectable'], dataset: { id: p.id } });
  card._open = () => { location.hash = href; };
  card._watch = () => wb._toggle();
  const sc = p.scores || {};
  const sortKey = opts.sort && opts.sort !== 'score' ? opts.sort : null;
  add(card,
    opts.rank ? h('span', { class: 'rank-num' }, opts.rank) : null,
    h('div', { class: 'card-main' },
      h('div', { class: 'meta' },
        statusBadge(p.status),
        (p.fields || []).map((f) => fieldLabel(f)),
        h('span', null, sourceName(p.source)),
        p.prize && h('span', { class: ['badge', 'prize'] }, p.prize),
        p.lean_name && h('span', { class: ['badge', 'lean'], title: p.lean_name }, 'Lean'),
        communityBadge(p.community),
        voteCount(p.votes),
        opts.match && strengthBadge(p.match)),
      h('h2', { class: 'card-title' }, h('a', { href }, tex(p.title || p.id))),
      p.statement && p.statement !== p.title && h('p', { class: 'summary' }, tex(p.statement))),
    h('div', { class: 'card-side' },
      opts.match && p.match ? h('span', { class: 'sim', title: 'cosine similarity to your idea' }, p.match.score.toFixed(2)) :
        h('span', { class: 'scorebar', title: 'Problem score: fame, momentum, centrality, tractability' }, bar(sc.problem_score, 0.5), (sc.problem_score || 0).toFixed(2)),
      sortKey && sortDetail(sortKey, p),
      wb));
  return card;
}

function sortDetail(key, p) {
  const sc = p.scores || {};
  const v = {
    fame: `fame ${(sc.fame || 0).toFixed(2)}`,
    momentum: `${Math.round(sc.momentum_90d || 0)} papers / 90 d`,
    centrality: `PageRank ${(sc.pagerank || 0).toFixed(2)}`,
    tractability: `tractability ${(sc.tractability || 0).toFixed(2)}`,
    views: `${Math.round(sc.pageviews_30d || 0).toLocaleString('en-US')} views / 30 d`,
    prize: '',
    newest: '',
  }[key];
  return v ? h('span', { class: 'hint' }, v) : null;
}

// moreButton renders "Load more" that calls load() and removes itself when done.
export function moreButton(load) {
  const btn = h('button', { class: 'ghost', type: 'button', id: 'load-more', title: 'Load more (m)' }, 'Load more');
  btn.addEventListener('click', async () => {
    btn.disabled = true;
    btn.textContent = 'Loading…';
    try { await load(); } catch (e) { toast(e.message); btn.disabled = false; btn.textContent = 'Load more'; }
  });
  return h('div', { class: 'load-more' }, btn);
}
