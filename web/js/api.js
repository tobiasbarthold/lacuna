// JSON API client. Errors carry .status, .code ("no_data") and .offline (server unreachable).

export class APIError extends Error {
  constructor(message, { status = 0, code = '', offline = false } = {}) {
    super(message);
    this.status = status;
    this.code = code;
    this.offline = offline;
  }
}

// ?simulate=offline|error (page URL) renders the designed failure states (screenshot tests).
const simulate = new URLSearchParams(location.search).get('simulate');

async function request(method, path, params, body) {
  if (simulate === 'offline' && path !== 'prefs') throw new APIError('The Lacuna server is not reachable.', { offline: true });
  if (simulate === 'error' && path !== 'prefs' && path !== 'status') throw new APIError('database disk image is malformed (HTTP 500)', { status: 500 });
  const url = new URL('/api/' + path, location.origin);
  for (const [k, v] of Object.entries(params || {})) {
    if (v !== undefined && v !== null && v !== '') url.searchParams.set(k, v);
  }
  let res;
  try {
    res = await fetch(url, {
      method,
      // X-Lacuna marks UI calls; cross-site pages cannot send it (the server refuses API calls without it).
      headers: body ? { 'Content-Type': 'application/json', 'X-Lacuna': '1' } : { 'X-Lacuna': '1' },
      body: body ? JSON.stringify(body) : undefined,
    });
  } catch (e) {
    throw new APIError('The Lacuna server is not reachable.', { offline: true });
  }
  let data = null;
  const text = await res.text();
  try { data = text ? JSON.parse(text) : null; } catch { data = null; }
  if (!res.ok) {
    throw new APIError((data && data.error) || `HTTP ${res.status}`, { status: res.status, code: data && data.code });
  }
  return data;
}

export const api = {
  get: (path, params) => request('GET', path, params),
  post: (path, body) => request('POST', path, null, body),
};

// Export links are plain downloads.
export function exportURL(params) {
  const url = new URL('/api/export', location.origin);
  for (const [k, v] of Object.entries(params)) if (v) url.searchParams.set(k, v);
  return url.pathname + url.search;
}
