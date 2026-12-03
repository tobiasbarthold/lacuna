// Settings: GitHub login (device flow) for contributions and votes, and the LLM backend for
// "Idea → problems" (applied at once, no restart).
import { api } from '../api.js';
import { h, clear, pageHead, toast } from '../ui.js';
import { github, forgetGitHub, openExternal } from '../contrib.js';

// add appends children, skipping null/false (the DOM's append would print them).
const add = (el, ...kids) => { el.append(...kids.flat().filter((k) => k != null && k !== false && k !== '')); return el; };

export async function render(root, route, ctx) {
  root.classList.add('narrow');
  const ghPanel = h('div', { class: 'panel' }, h('p', { class: 'hint' }, 'Loading…'));
  const llmPanel = h('div', { class: 'panel' }, h('p', { class: 'hint' }, 'Loading…'));
  root.append(pageHead('Settings', 'Stored on this machine only.'), h('div', { class: 'stack' }, ghPanel, llmPanel));
  renderGitHub(ghPanel, ctx);
  renderLLM(llmPanel, ctx);
}

// --- GitHub ---

let pollTimer = null;

async function renderGitHub(panel, ctx) {
  clearTimeout(pollTimer);
  const gh = await github(true);
  if (!ctx.isCurrent()) return;
  add(clear(panel), h('div', { class: 'section-title' }, h('h3', null, 'GitHub account'),
    h('span', { class: 'hint' }, gh.logged_in ? 'logged in' : 'optional')));
  const scopeNote = h('details', { class: 'scope-note' },
    h('summary', null, 'What does Lacuna get access to?'),
    h('p', null, 'Lacuna is a GitHub OAuth app (client id ', h('code', null, 'Ov23liMWD6DgDZr6lV8d'), ') and asks for the ',
      h('code', null, 'public_repo'), ' scope. OAuth apps have no narrower scope that allows opening issues and reactions, so this scope ',
      h('b', null, 'technically permits writing to all your public repositories'), '. Lacuna only ever calls the issues and reactions API of ',
      h('code', null, gh.repo || 'tobiasbarthold/lacuna'), ' (and reads your user name). The token stays in ',
      h('code', null, 'github-token.json'), ' in your Lacuna data folder (readable only by you); log out here to delete it and revoke the app at ',
      h('a', { href: 'https://github.com/settings/applications', target: '_blank', rel: 'noopener noreferrer' }, 'github.com/settings/applications'), '.'));

  if (gh.logged_in) {
    document.dispatchEvent(new CustomEvent('lacuna:status'));
    const out = h('button', { class: 'ghost', type: 'button' }, 'Log out');
    out.addEventListener('click', async () => {
      try { await api.post('github/logout', {}); forgetGitHub(); toast('Logged out – token deleted'); renderGitHub(panel, ctx); } catch (e) { toast(e.message); }
    });
    add(panel, 
      h('p', null, 'Logged in as ', h('b', null, '@' + (gh.login || '?')), '. Votes (▲ ▼) and proposals become issues and reactions in ',
        h('a', { href: `https://github.com/${gh.repo}/issues`, target: '_blank', rel: 'noopener noreferrer' }, gh.repo), ' under your account.'),
      h('div', { class: 'row' }, out), scopeNote);
    return;
  }
  if (gh.pending) {
    const p = gh.pending;
    // One click copies the code and opens GitHub, so the code is already in the clipboard on github.com.
    const copy = h('button', { class: 'primary', type: 'button' }, 'Copy code & open GitHub ↗');
    copy.addEventListener('click', async () => {
      try { await navigator.clipboard.writeText(p.user_code); toast('Code copied – paste it on GitHub'); } catch { /* clipboard denied: the code stays visible */ }
      openExternal(p.verification_uri);
    });
    const cancel = h('button', { class: ['ghost', 'small'], type: 'button' }, 'Cancel');
    cancel.addEventListener('click', async () => { await api.post('github/logout', {}).catch(() => {}); forgetGitHub(); renderGitHub(panel, ctx); });
    add(panel, 
      h('p', null, 'Enter this code on ', h('a', { href: p.verification_uri, target: '_blank', rel: 'noopener noreferrer' }, p.verification_uri), ':'),
      h('div', { class: 'device-code' }, h('code', null, p.user_code), copy),
      h('p', { class: 'hint' }, h('span', { class: 'spinner' }), ' Waiting for GitHub … (code valid until ', new Date(p.expires_at).toLocaleTimeString(), ')'),
      h('div', { class: 'row' }, cancel), scopeNote);
    pollTimer = setTimeout(() => { if (ctx.isCurrent()) renderGitHub(panel, ctx); }, 2500);
    return;
  }
  const login = h('button', { class: 'primary', type: 'button' }, 'Log in with GitHub');
  login.addEventListener('click', async () => {
    login.disabled = true;
    try {
      await api.post('github/login', {});
      renderGitHub(panel, ctx); // shows the code first; GitHub opens from the next button
    } catch (e) {
      login.disabled = false;
      toast('GitHub login failed: ' + e.message);
    }
  });
  add(panel, 
    h('p', null, 'Log in to vote (▲ ▼) and to propose problems, paper links and corrections directly from Lacuna. ',
      'Without a login every action opens GitHub’s prefilled issue form in your browser instead.'),
    gh.error && h('p', { class: 'form-error' }, gh.error),
    h('div', { class: 'row' }, login, h('span', { class: 'hint' }, 'GitHub device flow: you enter a short code on github.com, Lacuna never sees your password.')),
    scopeNote);
}

// --- LLM backend ---

const KINDS = [
  ['none', 'None – embeddings + full text only'],
  ['ollama', 'Ollama (local)'],
  ['openai', 'OpenAI-compatible server (llama-server, LM Studio …)'],
  ['opencode', 'opencode CLI (free hosted models)'],
];

async function renderLLM(panel, ctx) {
  let st;
  try { st = await api.get('llm'); } catch (e) { add(clear(panel), h('p', { class: 'form-error' }, e.message)); return; }
  if (!ctx.isCurrent()) return;
  const kind = h('select', { id: 'llm-kind', 'aria-label': 'Backend' }, KINDS.map(([v, t]) => h('option', { value: v, selected: (st.saved_spec || 'none').split(':')[0] === v }, t)));
  const model = h('input', { type: 'text', id: 'llm-model', placeholder: 'model (empty = default)' });
  const savedModel = (st.saved_spec || '').split(':').slice(1).join(':');
  model.value = savedModel;
  const url = h('input', { type: 'text', id: 'llm-url', placeholder: '' });
  url.value = st.saved_url || '';
  const urlRow = h('div', { class: 'form-grid' }, h('label', { for: 'llm-model' }, 'Model'), model, h('label', { for: 'llm-url' }, 'URL'), url);
  const note = h('p', { class: 'hint' });
  const paint = () => {
    const k = kind.value;
    urlRow.hidden = k === 'none';
    url.disabled = k === 'opencode';
    url.placeholder = k === 'ollama' ? st.defaults.ollama : k === 'openai' ? st.defaults.openai : 'not used';
    model.placeholder = k === 'ollama' ? 'e.g. qwen3:4b (empty = first installed model)' : k === 'opencode' ? st.defaults.opencode_model : 'model name (empty = server default)';
    note.textContent = {
      none: 'Ideas are matched by embeddings and full text on this machine.',
      ollama: 'Ideas are expanded into technical sub-queries by a local model (≥ 4B parameters recommended).',
      openai: 'Any /v1/chat/completions server on this machine. Remote endpoints and API keys only via $LACUNA_LLM_URL / $LACUNA_LLM_API_KEY.',
      opencode: 'Runs the opencode CLI with a free hosted model. It only ever gets ideas you type here – never paper text or agent requests.',
    }[k];
  };
  kind.addEventListener('change', paint);
  const result = h('div', { class: 'llm-result' });
  const save = h('button', { class: 'primary', type: 'button' }, 'Save and apply');
  const test = h('button', { class: 'ghost', type: 'button' }, 'Test with “Alcubierre warp drive”');
  save.addEventListener('click', async () => {
    const spec = kind.value === 'none' ? 'none' : kind.value + (model.value.trim() ? ':' + model.value.trim() : '');
    save.disabled = true;
    try {
      st = await api.post('llm', { spec, url: url.value.trim() });
      toast(st.enabled ? `Idea expansion now via ${st.expander}` : 'Idea expansion off (embeddings only)');
      document.dispatchEvent(new CustomEvent('lacuna:status'));
      renderLLM(panel, ctx);
      return;
    } catch (e) { toast('Not saved: ' + e.message); }
    save.disabled = false;
  });
  test.addEventListener('click', async () => {
    test.disabled = true;
    add(clear(result), h('p', { class: 'hint' }, h('span', { class: 'spinner' }), ' Asking the backend …'));
    try {
      const r = await api.post('llm/test', {});
      add(clear(result), r.error
        ? h('p', { class: 'form-error' }, `${r.backend}: ${r.error}`)
        : h('div', null, h('p', { class: 'hint' }, `${r.backend} answered in ${(r.ms / 1000).toFixed(1)} s:`),
          h('div', { class: 'chips' }, (r.queries || []).map((q) => h('span', { class: 'chip' }, q)))));
    } catch (e) { add(clear(result), h('p', { class: 'form-error' }, e.message)); }
    test.disabled = false;
  });
  const status = h('p', { class: 'hint' });
  const paintStatus = () => {
    add(clear(status), 'Active now: ', h('b', null, st.enabled ? st.expander : 'none (embeddings + full text)'),
      st.error ? h('span', { class: 'form-error' }, ' · ' + st.error) : null);
  };
  paintStatus();
  add(clear(panel), 
    h('div', { class: 'section-title' }, h('h3', null, 'LLM backend for Idea → problems'), h('span', { class: 'hint' }, 'optional')),
    h('p', null, 'An LLM turns an idea into the technical vocabulary that open problems use before matching. Changes apply immediately.'),
    h('div', { class: 'form-grid' }, h('label', { for: 'llm-kind' }, 'Backend'), kind), urlRow, note,
    (st.env_override || []).length > 0 && h('div', { class: ['callout', 'warn'] }, h('span', { class: 'ico' }, '!'),
      h('div', null, 'The environment variable ', h('code', null, st.env_override.join(', ')), ' overrides the saved choice.')),
    !st.configurable && h('p', { class: 'form-error' }, 'This instance runs with a fixed backend.'),
    h('div', { class: 'row' }, save, st.enabled && test), status, result);
  if (!st.configurable) save.disabled = true;
  paint();
}
