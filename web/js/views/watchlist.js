import { tex } from '../tex.js';
import { api, exportURL } from '../api.js';
import { h, clear, enc, pageHead, skeleton, errorState, state, fieldLabel, relTime, sourceName, statusBadge, toast } from '../ui.js';

export async function render(root, route, ctx) {
  root.classList.add('narrow');
  const exportBtns = h('div', { class: 'row' },
    h('a', { class: 'btn', href: exportURL({ format: 'md' }), download: '', title: 'All watched problems with neighbours, recent papers and notes' }, 'Export context pack (.md)'),
    h('a', { class: 'btn', href: exportURL({ format: 'json' }), download: '' }, '.json'));
  root.append(pageHead('Working on', 'Problems you want to work on. New papers since your last visit are highlighted; export everything as a context pack for your agents.', exportBtns));
  const body = h('div', null, skeleton(3));
  root.append(body);
  let d;
  try {
    d = await api.get('watchlist');
  } catch (e) {
    clear(body).append(errorState(e, () => render(clear(root), route, ctx)));
    return;
  }
  if (!ctx.isCurrent()) return;
  clear(body);
  if (!d.watchlist.length) {
    exportBtns.remove();
    body.append(state({
      icon: '◉', title: 'Nothing here yet',
      text: 'Open a problem and press “Work on this” (or w on a selected problem). Lacuna then tracks new papers on it, keeps your notes and builds a context pack (Markdown + JSON) you can hand to an agent.',
      actions: [h('a', { class: 'btn', href: '#/problems' }, 'Browse open problems'), h('a', { class: 'btn', href: '#/idea' }, 'Idea → problems')],
    }));
    return;
  }
  const totalNew = d.watchlist.reduce((n, w) => n + w.new_count, 0);
  body.append(h('p', { class: 'count-line' }, `${d.watchlist.length} problem${d.watchlist.length > 1 ? 's' : ''}` +
    (totalNew ? ` · ${totalNew} new paper${totalNew > 1 ? 's' : ''} since your last visits` : ' · nothing new since your last visits')));
  body.append(h('div', { class: 'list' }, d.watchlist.map((w) => watchCard(w, () => render(clear(root), route, ctx)))));
}

function watchCard(w, rerender) {
  const href = '#/problem/' + enc(w.id);
  const unwatch = h('button', { class: ['ghost', 'small'], type: 'button', title: 'Stop working on this (w)' }, 'Remove');
  const doUnwatch = async () => {
    try {
      await api.post('watchlist', { id: w.id, watch: false });
      toast('Removed from “Working on”');
      document.dispatchEvent(new CustomEvent('lacuna:watchlist'));
      rerender();
    } catch (e) { toast(e.message); }
  };
  unwatch.addEventListener('click', doUnwatch);
  const card = h('article', { class: ['card', 'selectable', 'watch-card', w.new_count > 0 && 'is-new'] },
    h('div', { class: 'card-main' },
      h('div', { class: 'meta' },
        w.missing ? h('span', { class: 'badge' }, 'not in this snapshot') : statusBadge(w.status),
        (w.fields || []).map((f) => fieldLabel(f)),
        w.source && h('span', null, sourceName(w.source)),
        h('span', null, 'added ' + relTime(w.added_at)),
        w.notes > 0 && h('span', null, `${w.notes} note${w.notes > 1 ? 's' : ''}`)),
      h('h2', { class: 'card-title' }, h('a', { href }, tex(w.title || w.id))),
      w.new_count > 0
        ? h('div', { class: 'latest' }, w.latest.map((m) => h('a', { href: '#/item/' + enc(m.id) }, h('span', { class: ['badge', 'new'] }, 'new'), ' ', tex(m.title))),
          w.new_count > w.latest.length && h('a', { class: 'hint', href }, `+ ${w.new_count - w.latest.length} more`))
        : h('p', { class: 'hint' }, `${w.linked} linked paper${w.linked === 1 ? '' : 's'} · nothing new since ${relTime(w.last_seen)}`)),
    h('div', { class: 'card-side' },
      w.new_count > 0 && h('span', { class: 'new-count' }, `${w.new_count} new`),
      h('div', { class: 'row' },
        h('a', { class: ['btn', 'small'], href: exportURL({ id: w.id, format: 'md' }), download: '' }, 'Pack .md'),
        unwatch)));
  card._open = () => { location.hash = href; };
  card._watch = doUnwatch;
  return card;
}
