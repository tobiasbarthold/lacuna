// Contributions from the app: votes, proposals (new problem, paper ↔ problem link, correction)
// and the community provenance badge. Logged in to GitHub (Settings), actions become issues /
// reactions made by the user's account; logged out, GitHub's prefilled issue form opens instead.
import { api } from './api.js';
import { h, toast } from './ui.js';

let ghCache = null;
let ghAt = 0;

// github returns the login state (cached for 20 s; force reloads).
export async function github(force = false) {
  if (!force && ghCache && Date.now() - ghAt < 20000) return ghCache;
  try {
    ghCache = await api.get('github');
  } catch {
    ghCache = { logged_in: false };
  }
  ghAt = Date.now();
  return ghCache;
}
export function forgetGitHub() { ghCache = null; }

// openExternal opens a URL in a new tab (the desktop app routes it to the system browser).
export function openExternal(url) {
  const w = window.open(url, '_blank', 'noopener,noreferrer');
  if (!w && !document.documentElement.classList.contains('desktop')) location.href = url;
}

function authError(e) {
  if (e && e.code === 'github_auth') {
    forgetGitHub();
    toast('GitHub login expired – log in again under Settings');
    return true;
  }
  return false;
}

// communityBadge marks text that came from GitHub contributions (maintainer-reviewed, untrusted).
export function communityBadge(c) {
  if (!c) return null;
  const text = c === 'contributed' ? 'community' : 'community-corrected';
  const title = c === 'contributed'
    ? 'Proposed by the community in a GitHub issue and approved by a maintainer. Treat it like any user-written text.'
    : 'A community correction (GitHub issue, approved by a maintainer) changed this entry.';
  return h('span', { class: ['badge', 'community'], title }, text);
}

// voteCount is the compact score shown next to entries ("▲ 3 ▼ 1"), null without votes.
export function voteCount(v) {
  if (!v || (!v.up && !v.down)) return null;
  return h('span', { class: 'votes', title: `Community votes (GitHub reactions, counted daily): ${v.up} up, ${v.down} down` },
    `▲ ${v.up}`, v.down ? ` ▼ ${v.down}` : '');
}

// voteWidget renders ▲ / ▼ buttons with the snapshot's counts and the user's own vote.
export function voteWidget(kind, id, votes, myVote) {
  let mine = myVote || '';
  const base = { up: (votes && votes.up) || 0, down: (votes && votes.down) || 0 };
  const up = h('button', { type: 'button', class: ['vote-btn', 'up'], title: 'Vote up (a 👍 reaction on GitHub)', 'aria-label': 'Vote up' });
  const down = h('button', { type: 'button', class: ['vote-btn', 'down'], title: 'Vote down (a 👎 reaction on GitHub)', 'aria-label': 'Vote down' });
  const note = h('span', { class: 'hint' });
  const paint = () => {
    // counts come from the last daily snapshot; the user's fresh vote is added on top
    // (the snapshot may or may not contain the user's earlier vote yet: show at least their own)
    const was = myVote || '';
    const count = (d) => Math.max(base[d] - (was === d && mine !== d ? 1 : 0) + (mine === d && was !== d ? 1 : 0), mine === d ? 1 : 0);
    const n = { up: count('up'), down: count('down') };
    up.textContent = `▲ ${Math.max(0, n.up)}`;
    down.textContent = `▼ ${Math.max(0, n.down)}`;
    up.classList.toggle('on', mine === 'up');
    down.classList.toggle('on', mine === 'down');
    up.setAttribute('aria-pressed', mine === 'up' ? 'true' : 'false');
    down.setAttribute('aria-pressed', mine === 'down' ? 'true' : 'false');
    note.textContent = mine ? 'your vote · counted with the next daily snapshot' : 'community votes';
  };
  const cast = async (dir) => {
    const next = mine === dir ? '' : dir;
    up.disabled = down.disabled = true;
    try {
      const r = await api.post('vote', { kind, id, vote: next });
      if (r.voted === false && r.url && next) {
        openExternal(r.url);
        toast('Not logged in: GitHub’s vote form opened in your browser');
      } else {
        mine = r.vote || '';
        toast(mine ? `Voted ${mine} on GitHub (issue #${r.issue})` : 'Vote taken back');
      }
    } catch (e) {
      if (!authError(e)) toast('Vote failed: ' + e.message);
    } finally {
      up.disabled = down.disabled = false;
      paint();
    }
  };
  up.addEventListener('click', () => cast('up'));
  down.addEventListener('click', () => cast('down'));
  paint();
  return h('div', { class: 'vote-widget' }, up, down, note);
}

// --- proposal dialogs ---

const FORMS = {
  'new-problem': {
    title: 'Propose a new open problem',
    intro: 'A problem in AI, mathematics or physics that the catalog is missing (no biology).',
    fields: [
      ['title', 'Problem title', 'input', { placeholder: 'e.g. Hadwiger–Nelson problem', required: true }],
      ['statement', 'Statement', 'textarea', { placeholder: 'A precise statement; Markdown and $…$ LaTeX are fine.', required: true }],
      ['field', 'Field', 'select', { options: [['math', 'Mathematics'], ['physics', 'Physics'], ['ai', 'AI'], ['math, physics', 'Mathematics + Physics'], ['ai, math', 'AI + Mathematics']], required: true }],
      ['status', 'Status', 'select', { options: [['open', 'open'], ['partial', 'partial'], ['solved', 'solved'], ['unknown', 'unknown']], required: true }],
      ['source', 'Source URL', 'input', { placeholder: 'https://arxiv.org/abs/… (where it is posed or surveyed)' }],
      ['tags', 'Tags', 'input', { placeholder: 'comma-separated keywords' }],
      ['prize', 'Prize', 'input', { placeholder: 'e.g. $500 (as stated by the source)' }],
      ['notes', 'Notes', 'textarea', { placeholder: 'Known partial results, why it matters …' }],
    ],
  },
  'paper-link': {
    title: 'Link a paper to an open problem',
    intro: 'Tell Lacuna that a paper works on (or mentions) a problem in the catalog.',
    fields: [
      ['paper', 'Paper', 'input', { placeholder: 'arXiv id or URL (arXiv, DOI, journal page)', required: true }],
      ['paper_title', 'Paper title', 'input', { placeholder: 'needed when the paper is not in Lacuna’s feed' }],
      ['problem', 'Problem id', 'input', { placeholder: 'e.g. erdos:20, lts:…, wiki:…', required: true }],
      ['relation', 'Relation', 'select', { options: [['addresses', 'addresses (works on it)'], ['mentions', 'mentions']], required: true }],
      ['evidence', 'Evidence', 'textarea', { placeholder: 'Where in the paper (section, theorem) and what it shows.' }],
    ],
  },
  correction: {
    title: 'Suggest a correction',
    intro: 'Fix one attribute of this catalog entry. Status changes need evidence.',
    fields: [
      ['problem', 'Problem id', 'input', { required: true, readonly: true }],
      ['field', 'What is wrong', 'select', { options: [['status', 'status'], ['title', 'title'], ['statement', 'statement'], ['prize', 'prize'], ['source_url', 'source URL'], ['fields', 'fields'], ['tags', 'tags']], required: true }],
      ['value', 'Correct value', 'textarea', { placeholder: 'status: open, partial, solved or unknown · fields/tags: comma-separated', required: true }],
      ['evidence', 'Evidence', 'textarea', { placeholder: 'Links or references that support the correction.' }],
    ],
  },
};

// contributeDialog opens the proposal form of kind with prefilled values.
export async function contributeDialog(kind, prefill = {}) {
  const form = FORMS[kind];
  const gh = await github(true);
  const inputs = {};
  const body = h('div', { class: 'form-grid' });
  for (const [id, label, type, o] of form.fields) {
    let el;
    if (type === 'select') {
      el = h('select', { id: 'cf-' + id }, o.options.map(([v, t]) => h('option', { value: v, selected: prefill[id] === v }, t)));
    } else if (type === 'textarea') {
      el = h('textarea', { id: 'cf-' + id, placeholder: o.placeholder || '' });
      el.value = prefill[id] || '';
    } else {
      el = h('input', { id: 'cf-' + id, type: 'text', placeholder: o.placeholder || '', readonly: !!o.readonly });
      el.value = prefill[id] || '';
    }
    inputs[id] = el;
    body.append(h('label', { for: 'cf-' + id }, label, o.required ? h('span', { class: 'req' }, ' *') : null), el);
  }
  const consent = h('input', { type: 'checkbox', id: 'cf-consent' });
  const consentRow = h('label', { class: 'consent', for: 'cf-consent' }, consent,
    kind === 'new-problem' ? ' I license this contribution under CC BY 4.0 and it contains no biology.' : ' I license this contribution under CC BY 4.0.');
  const err = h('p', { class: 'form-error', hidden: true });
  const submit = h('button', { class: 'primary', type: 'submit' }, gh.logged_in ? 'Open issue as @' + (gh.login || 'you') : 'Continue on GitHub ↗');
  const cancel = h('button', { class: 'ghost', type: 'button' }, 'Cancel');
  const who = gh.logged_in
    ? h('p', { class: 'hint' }, `Creates a GitHub issue in ${gh.repo} under your account (@${gh.login}). A maintainer reviews it before it enters the catalog; the daily snapshot picks it up after approval.`)
    : h('div', { class: ['callout', 'info'] }, h('span', { class: 'ico' }, 'ⓘ'),
      h('div', null, h('b', null, 'Not logged in. '), 'Continue opens GitHub’s prefilled issue form in your browser. ',
        h('a', { href: '#/settings' }, 'Log in under Settings'), ' to submit directly from Lacuna.'));
  const card = h('form', { class: ['overlay-card', 'dialog'], role: 'dialog', 'aria-label': form.title },
    h('h2', null, form.title), h('p', { class: 'sub' }, form.intro), who, body, gh.logged_in ? consentRow : null, err,
    h('div', { class: 'row end' }, cancel, submit));
  const ov = h('div', { class: 'overlay' }, card);
  const close = () => { ov.remove(); document.removeEventListener('keydown', onKey, true); };
  // While the dialog is open the app's keyboard shortcuts are off (typing still works: no preventDefault).
  const onKey = (e) => { e.stopImmediatePropagation(); if (e.key === 'Escape') close(); };
  document.addEventListener('keydown', onKey, true);
  ov.addEventListener('click', (e) => { if (e.target === ov) close(); });
  cancel.addEventListener('click', close);
  card.addEventListener('submit', async (e) => {
    e.preventDefault();
    const values = {};
    for (const [id] of form.fields) values[id] = inputs[id].value.trim();
    const missing = form.fields.filter(([id, , , o]) => o.required && !values[id]).map(([, label]) => label);
    if (missing.length) { err.hidden = false; err.textContent = 'Required: ' + missing.join(', '); return; }
    if (gh.logged_in && !consent.checked) { err.hidden = false; err.textContent = 'Please agree to the CC BY 4.0 license.'; return; }
    submit.disabled = true;
    try {
      const r = await api.post('contribute', { kind, values, consent: consent.checked });
      close();
      if (r.created) {
        toast(`Issue #${r.number} opened – the bot checks it, a maintainer reviews it`);
        openExternal(r.url);
      } else {
        openExternal(r.url);
        toast('GitHub’s prefilled form opened in your browser');
      }
    } catch (e2) {
      submit.disabled = false;
      if (!authError(e2)) { err.hidden = false; err.textContent = e2.message; }
    }
  });
  document.body.append(ov);
  const first = form.fields.find(([id, , , o]) => !o.readonly && !prefill[id]);
  (first ? inputs[first[0]] : submit).focus();
}

// contributeMenu renders the proposal buttons for a problem or item page.
export function contributeRow(buttons) {
  return h('div', { class: ['row', 'contribute'] }, buttons.map(([label, kind, prefill, title]) =>
    h('button', { type: 'button', class: ['ghost', 'small'], title: title || '', onclick: () => contributeDialog(kind, prefill) }, label)));
}

