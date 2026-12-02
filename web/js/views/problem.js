import { tex } from '../tex.js';
import { api, exportURL } from '../api.js';
import { h, clear, enc, skeleton, errorState, fieldLabel, fmtDate, relTime, sourceName, statusBadge, bar, toast, KIND_NAMES } from '../ui.js';
import { watchButton } from '../components.js';
import { graphView, graphLegend, problemHref } from '../graph.js';
import { voteWidget, communityBadge, contributeRow, contributeDialog } from '../contrib.js';

const SCORE_ROWS = [
  ['problem_score', 'Overall', 0.6],
  ['fame', 'Fame', 1],
  ['momentum', 'Momentum', 1],
  ['centrality', 'Centrality', 1],
  ['tractability', 'Tractability', 1],
];

export async function render(root, route, ctx) {
  root.append(skeleton(4));
  let d;
  try {
    d = await api.get('problem', { id: route.arg });
  } catch (e) {
    clear(root).append(e.status === 404
      ? errorState({ message: `No open problem with id “${route.arg}” in this snapshot. It may have been merged or removed in a newer catalog.` })
      : errorState(e, () => render(clear(root), route, ctx)));
    return;
  }
  if (!ctx.isCurrent()) return;
  clear(root);
  const p = d.problem;
  const sc = d.scores || {};
  const meta = p.meta || {};
  const exportBtns = h('div', { class: 'row' });
  const paintExport = (on) => {
    clear(exportBtns);
    exportBtns.append(
      h('a', { class: ['btn', 'small'], href: exportURL({ id: p.id, format: 'md' }), download: '', title: 'Problem, neighbours, recent papers and your notes as Markdown for an agent' }, 'Context pack .md'),
      h('a', { class: ['btn', 'small'], href: exportURL({ id: p.id, format: 'json' }), download: '' }, '.json'));
    if (!on) exportBtns.append(h('span', { class: 'hint' }, 'works without watching too'));
  };
  const wb = watchButton(p.id, d.watched, { small: false, onChange: paintExport });
  wb.dataset.watchMain = '';
  paintExport(d.watched);

  const newCount = d.movement.filter((m) => m.new).length;
  const statement = h('p', { class: 'statement' }, tex(p.statement || p.title));
  const graphBox = h('div', null, h('p', { class: 'hint' }, 'Loading graph…'));

  root.append(
    h('div', { class: 'detail-head' },
      h('div', { class: 'crumbs' }, h('a', { href: '#/problems' }, 'Open problems'), h('span', null, '›'), h('span', null, sourceName(p.source))),
      h('h1', null, tex(p.title || p.id)),
      h('div', { class: 'meta' },
        statusBadge(p.status),
        (p.fields || []).map((f) => fieldLabel(f)),
        p.prize && h('span', { class: ['badge', 'prize'] }, 'Prize ' + p.prize),
        p.lean_name && h('span', { class: ['badge', 'lean'] }, 'Lean'),
        communityBadge(d.community),
        d.rank > 0 && h('span', null, `#${d.rank.toLocaleString('en-US')} by score`),
        h('code', null, p.id)),
      h('div', { class: 'row' }, wb, exportBtns, h('span', { class: 'spacer' }), voteWidget('problem', p.id, d.votes, d.my_vote))),
    h('div', { class: 'detail-grid' },
      h('div', { class: 'stack' },
        h('div', { class: 'panel' }, h('h3', null, 'Statement'), statement),
        h('div', { class: 'panel' },
          h('div', { class: 'section-title' }, h('h3', null, 'Problem graph'), h('a', { class: 'hint', href: '#/problems?sort=centrality' }, 'centrality ' + (sc.centrality || 0).toFixed(2))),
          graphBox),
        movementPanel(d, newCount)),
      h('div', { class: 'stack' },
        h('div', { class: 'panel' },
          h('h3', null, 'Scores'),
          h('div', { class: 'bars' }, SCORE_ROWS.map(([k, label, max]) => [h('span', null, `${label} ${(sc[k] || 0).toFixed(2)}`), bar(sc[k], max)])),
          h('p', { class: 'hint' },
            `Momentum: ${Math.round(sc.momentum_90d || 0)} paper${Math.round(sc.momentum_90d || 0) === 1 ? '' : 's'} addressing it in 90 days · PageRank ${(sc.pagerank || 0).toFixed(2)}` +
            (sc.pageviews_30d ? ` · ${Math.round(sc.pageviews_30d).toLocaleString('en-US')} Wikipedia views / 30 d` : ''))),
        notesPanel(p.id, d.notes),
        sourcePanel(p, meta, d.community),
        h('div', { class: 'panel' },
          h('div', { class: 'section-title' }, h('h3', null, 'Contribute'), h('span', { class: 'hint' }, 'GitHub issue · reviewed')),
          contributeRow([
            ['Suggest a correction', 'correction', { problem: p.id }, 'Status, title, statement, prize, source, fields or tags is wrong'],
            ['Link a paper', 'paper-link', { problem: p.id }, 'A paper that works on or mentions this problem'],
          ])),
        neighboursPanel(d.neighbours))));

  if (p.statement && p.statement.length > 1400) {
    statement.classList.add('clamped');
    const more = h('button', { class: ['ghost', 'small'], type: 'button' }, 'Show full statement');
    more.addEventListener('click', () => { statement.classList.remove('clamped'); more.remove(); });
    statement.after(more);
  }

  api.get('graph', { id: p.id, depth: 2 }).then((g) => {
    clear(graphBox);
    const v = graphView(g, (id) => { location.hash = problemHref(id); });
    if (v) graphBox.append(v, graphLegend());
    else graphBox.append(h('p', { class: 'hint' }, 'No related problems yet: no other statement in the catalog is similar enough (mutual top-5, cosine ≥ 0.70) and the source states no variants.'));
  }).catch((e) => { clear(graphBox).append(h('p', { class: 'hint' }, 'Graph unavailable: ' + e.message)); });

  if (d.watched && newCount > 0) api.post('watchlist/seen', { id: p.id }).catch(() => {});
  // deep link: #/problem/<id>?contribute=correction|paper-link opens the proposal form
  if (route.params.contribute === 'correction' || route.params.contribute === 'paper-link') contributeDialog(route.params.contribute, { problem: p.id });
}

function movementPanel(d, newCount) {
  const mv = d.movement;
  const linked = mv.filter((m) => !m.suggested);
  const suggested = mv.filter((m) => m.suggested);
  return h('div', { class: 'panel' },
    h('div', { class: 'section-title' },
      h('h3', null, 'Movement – related papers'),
      h('span', { class: 'hint' }, newCount ? h('span', { class: 'new-count' }, `${newCount} new since your last visit`) : `${linked.length} linked`)),
    linked.length
      ? collapsible(linked.map(mvRow), 15)
      : h('p', { class: 'hint' }, 'No paper in the snapshot is linked to this problem yet.'),
    suggested.length > 0 && [
      h('h3', null, 'Close by meaning (not linked)'),
      h('div', { class: 'mini-list' }, suggested.map(mvRow))]);
}

// collapsible shows the first n rows and a button for the rest.
function collapsible(rows, n) {
  const list = h('div', { class: 'mini-list' }, rows.slice(0, n));
  if (rows.length <= n) return list;
  const more = h('button', { class: ['ghost', 'small'], type: 'button' }, `Show all ${rows.length}`);
  more.addEventListener('click', () => { list.append(...rows.slice(n)); more.remove(); });
  return h('div', null, list, h('div', { class: 'load-more' }, more));
}

function mvRow(m) {
  const how = m.suggested ? `similar · cos ${m.weight.toFixed(2)}`
    : m.origin === 'embed' ? `${m.type === 'addresses' ? 'likely addresses' : 'mentions'} · cos ${m.weight.toFixed(2)}`
      : m.origin === 'community' ? `${m.type} · community link` : `${m.type} · ${m.origin}`;
  const row = h('div', { class: ['mini-row', 'selectable', m.new && 'is-new'] },
    h('div', { class: 't' }, h('a', { href: '#/item/' + enc(m.id) }, tex(m.title))),
    h('div', { class: 'm' }, m.new && h('span', { class: ['badge', 'new'] }, 'new'), m.date && relTime(m.date)),
    h('div', { class: 'm' }, h('span', { class: 'badge' }, KIND_NAMES[m.kind] || m.kind), m.field && fieldLabel(m.field), h('span', null, how),
      m.url && h('a', { href: m.url, target: '_blank', rel: 'noopener noreferrer' }, 'source ↗')),
    m.summary && h('p', { class: 's' }, tex(m.summary)));
  row._open = () => { location.hash = '#/item/' + enc(m.id); };
  return row;
}

function sourcePanel(p, meta, community) {
  const refs = p.refs && p.refs.length ? p.refs : [{ id: p.id, source: p.source, url: p.source_url, license: p.license, attribution: p.attribution }];
  return h('div', { class: 'panel' },
    h('h3', null, 'Source & license'),
    h('div', { class: 'refs' }, refs.map((r) => h('div', { class: 'ref' },
      h('b', null, sourceName(r.source)), ' ',
      r.url && h('a', { href: r.url, target: '_blank', rel: 'noopener noreferrer' }, 'open ↗'),
      h('br'), 'License: ', r.license || 'unknown',
      r.attribution && [h('br'), r.attribution]))),
    meta.article_url && h('p', { class: 'hint' }, 'Wikipedia: ', h('a', { href: meta.article_url, target: '_blank', rel: 'noopener noreferrer' }, decodeURIComponent(meta.article_url.split('/').pop()).replace(/_/g, ' '))),
    p.lean_name && h('p', { class: 'hint' }, 'Lean: ', h('code', null, p.lean_name)),
    p.difficulty && h('p', { class: 'hint' }, 'Stated difficulty: ' + p.difficulty),
    (p.aliases || []).length > 0 && h('p', { class: 'hint' }, `Merged from ${p.aliases.length} duplicate record${p.aliases.length > 1 ? 's' : ''}.`),
    community && h('p', { class: 'hint' }, communityBadge(community), ' ',
      community === 'contributed' ? 'Proposed in a GitHub issue and approved by a maintainer; the text is the contributor’s.'
        : 'Changed by a community correction (GitHub issue #' + ((meta.corrected_by || []).join(', #')) + ', approved by a maintainer).'));
}

function neighboursPanel(nb) {
  return h('div', { class: 'panel' },
    h('div', { class: 'section-title' }, h('h3', null, 'Graph neighbours'), h('span', { class: 'hint' }, `${nb.length}`)),
    nb.length
      ? h('div', { class: 'mini-list' }, nb.slice(0, 25).map((n) => {
        const row = h('div', { class: ['mini-row', 'selectable'] },
          h('div', { class: 't' }, h('a', { href: problemHref(n.id) }, tex(n.title || n.id))),
          h('span', { class: 'sim' }, n.origin === 'embed' ? n.weight.toFixed(2) : ''),
          h('div', { class: 'm' }, statusBadge(n.status), n.origin === 'embed' ? 'similar statement' : `${n.type.replace('_', ' ')} (${n.origin})`));
        row._open = () => { location.hash = problemHref(n.id); };
        return row;
      }))
      : h('p', { class: 'hint' }, 'No neighbours in the problem graph.'));
}

function notesPanel(problemID, notes) {
  const list = h('div', { class: 'stack' });
  const ta = h('textarea', { placeholder: 'Ideas, attempts, references – stored only on this machine, included in the context pack.' });
  const paint = (ns) => {
    clear(list);
    for (const n of ns) list.append(noteEl(n, reload));
  };
  const reload = async () => {
    const d = await api.get('problem', { id: problemID });
    paint(d.notes);
  };
  const save = async () => {
    const body = ta.value.trim();
    if (!body) return;
    try {
      await api.post('notes', { problem: problemID, body });
      ta.value = '';
      await reload();
      toast('Note saved');
    } catch (e) { toast('Could not save: ' + e.message); }
  };
  ta.addEventListener('keydown', (e) => { if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) save(); });
  paint(notes);
  return h('div', { class: 'panel' },
    h('div', { class: 'section-title' }, h('h3', null, 'Notes'), h('span', { class: 'hint' }, 'local only')),
    list, ta,
    h('div', { class: 'row end' }, h('span', { class: 'hint' }, '⌘/Ctrl + Enter'), h('button', { class: 'primary', type: 'button', onclick: save }, 'Add note')));
}

function noteEl(n, reload) {
  const body = h('div', { class: 'body' }, n.body);
  const del = h('button', { class: ['ghost', 'small'], type: 'button' }, 'Delete');
  const edit = h('button', { class: ['ghost', 'small'], type: 'button' }, 'Edit');
  const el = h('div', { class: 'note' }, body, h('div', { class: 'meta' }, h('span', null, fmtDate(n.updated_at)), h('span', { class: 'row' }, edit, del)));
  del.addEventListener('click', async () => {
    try { await api.post('notes/delete', { id: n.id }); await reload(); } catch (e) { toast(e.message); }
  });
  edit.addEventListener('click', () => {
    const ta = h('textarea', null);
    ta.value = n.body;
    const save = h('button', { class: ['primary', 'small'], type: 'button' }, 'Save');
    save.addEventListener('click', async () => {
      try { await api.post('notes', { id: n.id, body: ta.value }); await reload(); } catch (e) { toast(e.message); }
    });
    el.replaceChildren(ta, h('div', { class: 'row end' }, save));
    ta.focus();
  });
  return el;
}
