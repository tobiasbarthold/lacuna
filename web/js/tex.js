// tex-lite: renders the inline TeX found in titles and statements ($K_k$, \le, \mathbb R, \frac{1}{2})
// as readable text with <sub>/<sup>. Not a TeX engine – just enough to make catalog text legible
// without shipping a math library.

const SYM = {
  alpha: 'α', beta: 'β', gamma: 'γ', delta: 'δ', epsilon: 'ε', varepsilon: 'ε', zeta: 'ζ', eta: 'η', theta: 'θ', vartheta: 'ϑ',
  iota: 'ι', kappa: 'κ', lambda: 'λ', mu: 'μ', nu: 'ν', xi: 'ξ', pi: 'π', varpi: 'ϖ', rho: 'ρ', varrho: 'ϱ', sigma: 'σ',
  varsigma: 'ς', tau: 'τ', upsilon: 'υ', phi: 'φ', varphi: 'φ', chi: 'χ', psi: 'ψ', omega: 'ω',
  Gamma: 'Γ', Delta: 'Δ', Theta: 'Θ', Lambda: 'Λ', Xi: 'Ξ', Pi: 'Π', Sigma: 'Σ', Upsilon: 'Υ', Phi: 'Φ', Psi: 'Ψ', Omega: 'Ω',
  le: '≤', leq: '≤', leqslant: '⩽', ge: '≥', geq: '≥', geqslant: '⩾', ne: '≠', neq: '≠', approx: '≈', sim: '∼', simeq: '≃',
  cong: '≅', equiv: '≡', propto: '∝', ll: '≪', gg: '≫', lt: '<', gt: '>',
  cdot: '·', times: '×', div: '÷', pm: '±', mp: '∓', ast: '∗', star: '⋆', circ: '∘', bullet: '•', oplus: '⊕', otimes: '⊗',
  infty: '∞', in: '∈', notin: '∉', ni: '∋', subset: '⊂', subseteq: '⊆', supset: '⊃', supseteq: '⊇', cup: '∪', cap: '∩',
  bigcup: '⋃', bigcap: '⋂', setminus: '∖', emptyset: '∅', varnothing: '∅', forall: '∀', exists: '∃', neg: '¬', lnot: '¬',
  wedge: '∧', land: '∧', vee: '∨', lor: '∨', to: '→', rightarrow: '→', leftarrow: '←', mapsto: '↦', Rightarrow: '⇒',
  implies: '⇒', Leftarrow: '⇐', Leftrightarrow: '⇔', iff: '⇔', leftrightarrow: '↔', uparrow: '↑', downarrow: '↓',
  sum: '∑', prod: '∏', int: '∫', oint: '∮', partial: '∂', nabla: '∇', sqrt: '√', ldots: '…', dots: '…', cdots: '⋯',
  vdots: '⋮', ddots: '⋱', lfloor: '⌊', rfloor: '⌋', lceil: '⌈', rceil: '⌉', langle: '⟨', rangle: '⟩', mid: '|', vert: '|',
  lvert: '|', rvert: '|', Vert: '‖', lVert: '‖', rVert: '‖', perp: '⊥', parallel: '∥', angle: '∠', prime: '′', ell: 'ℓ',
  hbar: 'ℏ', Re: 'ℜ', Im: 'ℑ', aleph: 'ℵ', wp: '℘', colon: ':', backslash: '\\', triangle: '△', square: '□', checkmark: '✓',
  quad: ' ', qquad: '  ', ',': ' ', ';': ' ', ':': ' ', '!': '', ' ': ' ', '{': '{', '}': '}', '|': '‖', '#': '#', '%': '%',
  '&': '&', _: '_', $: '$',
};
const WORDS = new Set(['log', 'ln', 'lg', 'exp', 'sin', 'cos', 'tan', 'sec', 'csc', 'cot', 'arcsin', 'arccos', 'arctan', 'sinh',
  'cosh', 'tanh', 'max', 'min', 'sup', 'inf', 'lim', 'liminf', 'limsup', 'deg', 'dim', 'det', 'gcd', 'lcm', 'ker', 'Pr', 'arg', 'mod', 'bmod', 'Hom', 'rank', 'tr']);
const BB = { N: 'ℕ', Z: 'ℤ', Q: 'ℚ', R: 'ℝ', C: 'ℂ', P: 'ℙ', F: '𝔽', H: 'ℍ', E: '𝔼', A: '𝔸', K: '𝕂' };
const ACCENT = { tilde: '̃', hat: '̂', widehat: '̂', bar: '̄', overline: '̅', vec: '⃗', dot: '̇', ddot: '̈' };
const DROP = new Set(['rm', 'it', 'bf', 'sf', 'tt', 'cal', 'scriptstyle', 'left', 'right', 'big', 'Big', 'bigg', 'Bigg', 'bigl', 'bigr', 'Bigl', 'Bigr', 'displaystyle', 'textstyle', 'limits', 'nolimits', 'mathstrut']);
const STYLE = new Set(['mathrm', 'text', 'textrm', 'textit', 'textbf', 'operatorname', 'mathbf', 'mathit', 'mathsf', 'boldsymbol', 'bm', 'mathcal', 'mathscr', 'mathfrak', 'emph', 'mbox']);

// Parser over a math string producing a tree: strings, {sub: [...]}, {sup: [...]}.
function parseMath(s) {
  let i = 0;
  const group = () => { // reads {...} or a single token
    while (s[i] === ' ') i++;
    if (s[i] === '{') {
      i++;
      const out = seq('}');
      i++;
      return out;
    }
    if (s[i] === '\\') return [macro()];
    return s[i] !== undefined ? [s[i++]] : [];
  };
  const macro = () => {
    i++; // backslash
    let name = '';
    if (/[a-zA-Z]/.test(s[i] || '')) while (/[a-zA-Z]/.test(s[i] || '')) name += s[i++];
    else name = s[i++] || '';
    if (DROP.has(name)) return '';
    if (name === 'mathbb' || name === 'Bbb') {
      const g = flat(group());
      return [...g].map((c) => BB[c] || c).join('');
    }
    if (STYLE.has(name)) return group();
    if (ACCENT[name]) {
      const g = flat(group());
      return g.length === 1 ? g + ACCENT[name] : g;
    }
    if (name === 'frac' || name === 'dfrac' || name === 'tfrac') {
      const a = flat(group()), b = flat(group());
      const wrap = (x) => (x.length > 1 && /[+\-−\s]/.test(x) ? `(${x})` : x);
      return `${wrap(a)}/${wrap(b)}`;
    }
    if (name === 'binom') { const a = flat(group()), b = flat(group()); return `C(${a}, ${b})`; }
    if (name === 'sqrt') {
      while (s[i] === ' ') i++;
      if (s[i] === '[') { const j = s.indexOf(']', i); i = j < 0 ? i : j + 1; }
      const g = flat(group());
      return g.length > 1 ? `√(${g})` : `√${g}`;
    }
    if (name === 'pmod') return ` (mod ${flat(group())})`;
    if (WORDS.has(name)) return name === 'bmod' ? ' mod ' : name;
    if (SYM[name] !== undefined) return SYM[name];
    return name; // unknown macro: show its name rather than a backslash
  };
  const seq = (end) => {
    const out = [];
    while (i < s.length && s[i] !== end) {
      const c = s[i];
      if (c === '\\') out.push(macro());
      else if (c === '_' || c === '^') { i++; out.push({ [c === '_' ? 'sub' : 'sup']: group() }); }
      else if (c === '{') { i++; out.push(...seq('}')); i++; }
      else if (c === '}') i++;
      else if (c === '~') { out.push(' '); i++; }
      else { out.push(c); i++; }
    }
    return out;
  };
  return seq(undefined);
}

function flat(tree) {
  return tree.flat(Infinity).map((x) => (typeof x === 'string' ? x : flat(x.sub || x.sup))).join('');
}

function toNodes(tree, out) {
  for (const x of tree.flat(Infinity)) {
    if (typeof x === 'string') { if (x) out.push(document.createTextNode(x)); continue; }
    const el = document.createElement(x.sub ? 'sub' : 'sup');
    const kids = [];
    toNodes(x.sub || x.sup, kids);
    el.append(...kids);
    out.push(el);
  }
  return out;
}

// splitMath splits text into [plain, math, plain, math, …] on $…$, $$…$$, \(…\), \[…\].
function splitMath(text) {
  const parts = [];
  const re = /\$\$([^$]+)\$\$|\$([^$\n]{1,400})\$|\\\((.+?)\\\)|\\\[(.+?)\\\]/g;
  let last = 0, m;
  while ((m = re.exec(text))) {
    parts.push(text.slice(last, m.index), m[1] || m[2] || m[3] || m[4]);
    last = re.lastIndex;
  }
  parts.push(text.slice(last));
  return parts;
}

const HAS_TEX = /\$|\\\(|\\\[/;

// tex returns nodes for text (plain text stays plain).
export function tex(text) {
  if (!text || !HAS_TEX.test(text)) return [text || ''];
  const out = [];
  splitMath(text).forEach((part, k) => {
    if (k % 2 === 0) { if (part) out.push(document.createTextNode(part)); return; }
    try { toNodes(parseMath(part), out); } catch { out.push(document.createTextNode(part)); }
  });
  return out;
}

// texPlain flattens to a string (SVG labels, title attributes).
export function texPlain(text) {
  if (!text || !HAS_TEX.test(text)) return text || '';
  return splitMath(text).map((part, k) => {
    if (k % 2 === 0) return part;
    try {
      return parseMath(part).flat(Infinity).map((x) => (typeof x === 'string' ? x : (x.sub ? '_' : '^') + flat(x.sub || x.sup))).join('');
    } catch { return part; }
  }).join('');
}
