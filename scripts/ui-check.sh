#!/usr/bin/env bash
# UI check for `lacuna serve` (package E): runs the keyboard/interaction harness (web/test/harness.js)
# in headless Chrome and takes screenshots of every view and the empty/error states at 1440 and
# 1920 px into docs/screenshots/.
#
# Usage: bash scripts/ui-check.sh DATA_DIR
#   DATA_DIR holds data/lacuna.db (a snapshot or a `lacuna crawl && link && rank` DB) and
#   models/model-potion-science-32M (pre-placed, so the binary makes no network calls).
# Needs Google Chrome, curl, sqlite3 and python3. Ports 7979–7981 must be free.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
DATA="$(cd "$1" && pwd)"
CHROME="${CHROME:-/Applications/Google Chrome.app/Contents/MacOS/Google Chrome}"
RUN="$ROOT/work/ui-check/run-$(date +%Y%m%d-%H%M%S)"
OUT="$ROOT/docs/screenshots"
mkdir -p "$RUN/user" "$RUN/empty" "$RUN/nodata" "$RUN/chrome" "$OUT"
ln -s "$DATA/models" "$RUN/user/models"

go -C "$ROOT" build -o "$RUN/lacuna" ./cmd/lacuna
"$RUN/lacuna" serve --no-browser --port 7979 --data-dir "$RUN/user" --db "$DATA/data/lacuna.db" --web-dir "$ROOT/web" >"$RUN/serve-1.log" 2>&1 &
P1=$!
"$RUN/lacuna" serve --no-browser --port 7980 --data-dir "$RUN/empty" --db "$DATA/data/lacuna.db" --web-dir "$ROOT/web" >"$RUN/serve-2.log" 2>&1 &
P2=$!
"$RUN/lacuna" serve --no-browser --port 7981 --data-dir "$RUN/nodata" --web-dir "$ROOT/web" >"$RUN/serve-3.log" 2>&1 &
P3=$!
trap 'kill $P1 $P2 $P3 2>/dev/null || true' EXIT
for port in 7979 7980 7981; do
  for _ in $(seq 1 100); do
    curl -sf "http://127.0.0.1:$port/api/status" >/dev/null && break
    sleep 0.1
  done
done

chrome() { # chrome URL extra-args...
  local url="$1"; shift
  "$CHROME" --headless=new --disable-gpu --hide-scrollbars --user-data-dir="$RUN/chrome" --no-first-run --no-default-browser-check \
    --disable-extensions --disable-sync --disable-background-networking --disable-component-update --force-device-scale-factor=1 \
    "$@" "$url" 2>/dev/null
}

echo "==> interaction harness"
chrome "http://127.0.0.1:7979/?harness=1#/feed" --window-size=1440,1000 --virtual-time-budget=30000 --dump-dom \
  | python3 -I -c 'import sys,re,html; m=re.search(r"<pre id=\"harness-out\">(.*?)</pre>", sys.stdin.read(), re.S); print(html.unescape(m.group(1)) if m else "ERROR no harness output")' \
  | tee "$RUN/harness.txt"
if grep -q -E '^(FAIL|ERROR)' "$RUN/harness.txt" || ! grep -q DONE "$RUN/harness.txt"; then
  echo "harness failed"; exit 1
fi

echo "==> demo state (stars, hidden entry, watched problems with notes)"
python3 -I - <<'PY'
import json, urllib.request
B = "http://127.0.0.1:7979"
def call(method, path, body=None):
    req = urllib.request.Request(B + path, method=method, data=json.dumps(body).encode() if body is not None else None,
                                 headers={"Content-Type": "application/json", "X-Lacuna": "1"})
    with urllib.request.urlopen(req) as r:
        return json.load(r)
feed = call("GET", "/api/feed?field=ai&kind=paper&limit=60")["items"]
stars = [i for i in feed if any(w in i["title"].lower() for w in ("language model", "llm", "reasoning", "transformer", "agent"))][:4]
for i in stars:
    call("POST", "/api/feedback", {"kind": "item", "id": i["id"], "action": "star"})
rest = [i for i in feed if i not in stars]
if len(rest) > 5:
    call("POST", "/api/feedback", {"kind": "item", "id": rest[5]["id"], "action": "hide"})
watch = ["wiki:List_of_unsolved_problems_in_physics#Quantum_gravity",
         "wiki:List_of_unsolved_problems_in_mathematics#Yang–Mills_existence_and_mass_gap",
         "erdos:78", "fc:ERH.extended_riemann_hypothesis"]
for w in watch:
    call("POST", "/api/watchlist", {"id": w, "watch": True})
call("POST", "/api/notes", {"problem": watch[0], "body": "Idea: compare the asymptotic-safety papers linked here with the swampland conjectures.\nCheck whether any of the new lattice results give a testable prediction."})
call("POST", "/api/notes", {"problem": watch[2], "body": "Try the explicit Ramsey construction via Paley graphs first; the li/cohen variants look most tractable."})
PY

# Logged-in look (a placeholder token, never sent anywhere: screenshots make no GitHub calls) and an own vote.
printf '{"access_token":"placeholder","token_type":"bearer","scope":"public_repo","login":"your-github-name"}' >"$RUN/user/github-token.json"
sqlite3 "$RUN/user/user.db" "INSERT OR REPLACE INTO prefs(key, value) VALUES('vote:problem:erdos:78', 'up:0:0');"

# Visits before the crawl, so the linked papers count as new (a problem page visit marks them seen).
reset_seen() { sqlite3 "$RUN/user/user.db" "UPDATE watchlist SET added_at = 1764000000, last_seen_at = 1764000000 WHERE owner_id LIKE 'wiki:%' OR owner_id = 'erdos:78';"; }

shot() { # shot NAME URL WIDTH HEIGHT
  # headless Chrome occasionally aborts (SIGABRT) on start; retry a few times before failing
  local try
  for try in 1 2 3; do
    chrome "$2" --window-size="$3,$4" --virtual-time-budget=6000 --screenshot="$OUT/$1-$3.png" >/dev/null && break
    [ "$try" = 3 ] && return 1
    sleep 1
  done
  echo "  $OUT/$1-$3.png"
}

A=http://127.0.0.1:7979
for size in "1440 1000" "1920 1080"; do
  read -r W H <<<"$size"
  echo "==> screenshots ${W}x${H}"
  reset_seen
  shot watchlist "$A/#/watchlist" "$W" "$H"
  shot watchlist-light "$A/?theme=light#/watchlist" "$W" "$H"
  shot feed-top "$A/#/feed" "$W" "$H"
  shot feed-new-ai-light "$A/?theme=light#/feed?view=new&field=ai&period=week" "$W" "$H"
  shot feed-physics-tag "$A/#/feed?field=physics&tag=hep-th" "$W" "$H"
  shot item "$A/#/item/arxiv%3A2612.00849" "$W" "$H"
  shot problems-score "$A/#/problems" "$W" "$H"
  shot problems-momentum-light "$A/?theme=light#/problems?sort=momentum&field=physics" "$W" "$H"
  shot problems-prize "$A/#/problems?sort=prize" "$W" "$H"
  shot problem-watched-new "$A/#/problem/wiki%3AList_of_unsolved_problems_in_physics%23Quantum_gravity" "$W" "$H"
  reset_seen
  shot problem-full-page "$A/#/problem/wiki%3AList_of_unsolved_problems_in_physics%23Quantum_gravity" "$W" 2600
  shot problem-erdos78 "$A/#/problem/erdos%3A78" "$W" "$H"
  shot problem-riemann-light "$A/?theme=light#/problem/fc%3AERH.extended_riemann_hypothesis" "$W" "$H"
  shot contribute-correction-logged-out "http://127.0.0.1:7980/#/problem/erdos%3A78?contribute=correction" "$W" "$H"
  shot contribute-new-problem "$A/#/problems?contribute=new-problem" "$W" "$H"
  shot settings "$A/#/settings" "$W" "$H"
  shot settings-logged-out-light "http://127.0.0.1:7980/?theme=light#/settings" "$W" "$H"
  shot search "$A/#/search?q=twin%20prime" "$W" "$H"
  shot search-start "$A/#/search" "$W" "$H"
  shot search-no-results "$A/#/search?q=zzqxv%20blorft" "$W" "$H"
  shot idea-start "$A/#/idea" "$W" "$H"
  shot idea-weak-only "$A/#/idea?q=Alcubierre%20warp%20drive" "$W" "$H"
  shot idea-matches "$A/#/idea?q=spectral%20gap%20of%20random%20regular%20graphs" "$W" "$H"
  shot foryou "$A/#/foryou" "$W" "$H"
  shot foryou-empty "http://127.0.0.1:7980/#/foryou" "$W" "$H"
  shot watchlist-empty "http://127.0.0.1:7980/#/watchlist" "$W" "$H"
  shot state-no-data "http://127.0.0.1:7981/#/feed" "$W" "$H"
  shot state-offline "$A/?simulate=offline#/feed" "$W" "$H"
  shot state-api-error "$A/?simulate=error#/problems" "$W" "$H"
  shot state-not-found "$A/#/problem/nope%3Adoes-not-exist" "$W" "$H"
done
echo "OK: harness passed, screenshots in $OUT (run dir $RUN)"
