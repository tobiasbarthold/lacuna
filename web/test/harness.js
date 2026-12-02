// UI interaction check, loaded by app.js when the page URL has ?harness=1 (scripts/ui-check.sh).
// Not embedded in the binary (web/embed.go only embeds index.html, *.css and js/).
const out = [];
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const W = () => window, D = () => document;
const key = (k) => D().dispatchEvent(new KeyboardEvent('keydown', { key: k, bubbles: true }));
const check = (name, ok, extra = '') => out.push(`${ok ? 'PASS' : 'FAIL'} ${name} ${extra}`);
async function run() {
  await sleep(1500);
  key('j');
  const sel = D().querySelector('.selectable.sel');
  check('j selects first card', !!sel);
  const id = sel && sel.dataset.id;
  key('s'); await sleep(400);
  check('s stars', sel.querySelector('.icon-btn.starred') !== null);
  let fb = await (await fetch('/api/feed?limit=100', { headers: { 'X-Lacuna': '1' } })).json();
  check('star persisted', fb.items.some((i) => i.id === id && i.feedback === 'star'));
  key('s'); await sleep(400);
  check('s again unstars', sel.querySelector('.icon-btn.starred') === null);
  key('j'); key('k');
  check('k moves back', D().querySelector('.selectable.sel') === sel);
  key('m'); await sleep(800);
  check('m loads more', D().querySelectorAll('.card').length > 30, D().querySelectorAll('.card').length);
  key('3'); await sleep(1200);
  check('3 -> problems', W().location.hash.startsWith('#/problems'), W().location.hash);
  key('j');
  const p = D().querySelector('.selectable.sel');
  const pid = p.dataset.id;
  const before = p.querySelector('.on-watch') !== null;
  key('w'); await sleep(400);
  check('w toggles watch', (p.querySelector('.on-watch') !== null) !== before);
  key('w'); await sleep(400);
  check('w toggles back', (p.querySelector('.on-watch') !== null) === before);
  key('Enter'); await sleep(1500);
  check('Enter opens problem', W().location.hash === '#/problem/' + encodeURIComponent(pid), W().location.hash);
  check('graph rendered', D().querySelector('.graph-wrap svg') !== null || D().body.textContent.includes('No related problems'));
  const ta = D().querySelector('textarea');
  ta.value = 'harness note';
  [...D().querySelectorAll('button')].find((b) => b.textContent === 'Add note').click();
  await sleep(800);
  const note = [...D().querySelectorAll('.note .body')].find((n) => n.textContent === 'harness note');
  check('note added', !!note);
  if (note) {
    [...note.parentElement.querySelectorAll('button')].find((b) => b.textContent === 'Delete').click();
    await sleep(800);
    check('note deleted', ![...D().querySelectorAll('.note .body')].some((n) => n.textContent === 'harness note'));
  }
  check('vote widget', D().querySelector('.vote-widget .vote-btn.up') !== null);
  const corr = [...D().querySelectorAll('.contribute button')].find((b) => b.textContent === 'Suggest a correction');
  if (corr) corr.click();
  await sleep(700);
  const pf = D().getElementById('cf-problem');
  check('correction dialog', !!D().querySelector('.overlay .dialog') && pf && pf.value === pid, pf && pf.value);
  key('Escape'); await sleep(300);
  check('Esc closes dialog only', !D().querySelector('.overlay .dialog') && W().location.hash.startsWith('#/problem/'), W().location.hash);
  key('Escape'); await sleep(1200);
  check('Esc goes back', W().location.hash.startsWith('#/problems'), W().location.hash);
  key('/');
  check('/ focuses search', D().activeElement && D().activeElement.id === 'search-input');
  D().activeElement.blur();
  const t0 = D().documentElement.dataset.theme;
  key('t');
  check('t toggles theme', D().documentElement.dataset.theme !== t0, `${t0} -> ${D().documentElement.dataset.theme}`);
  key('t');
  key('?');
  check('? opens help', !D().getElementById('help').hidden);
  key('Escape');
  check('Esc closes help', D().getElementById('help').hidden);
  const inp = D().getElementById('search-input');
  inp.value = 'collatz';
  D().getElementById('search-form').requestSubmit();
  await sleep(1500);
  check('search submit', W().location.hash === '#/search?q=collatz' && D().querySelectorAll('.card').length > 0, D().querySelectorAll('.card').length);
  W().location.hash = '#/idea?q=' + encodeURIComponent('black hole information paradox');
  await sleep(1500);
  check('idea view', D().querySelectorAll('.card').length > 0, D().querySelectorAll('.card').length);
  W().location.hash = '#/settings';
  await sleep(1200);
  const txt = D().getElementById('view').textContent;
  check('settings view', txt.includes('GitHub account') && txt.includes('LLM backend') && D().getElementById('llm-kind') !== null);
  await fetch('/api/prefs', { method: 'POST', headers: { 'Content-Type': 'application/json', 'X-Lacuna': '1' }, body: JSON.stringify({ theme: '' }) });
  try { localStorage.removeItem('lacuna.theme'); } catch { /* ignore */ }
  report(out.join('\n') + '\nDONE');
}
function report(text) {
  const pre = document.createElement('pre');
  pre.id = 'harness-out';
  pre.textContent = text;
  document.body.append(pre);
}
run().catch((e) => report(out.join('\n') + '\nERROR ' + e.stack));
