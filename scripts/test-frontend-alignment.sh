#!/usr/bin/env bash
# Browser test for Canvas2D map alignment. Serves web/ statically, runs the
# alignment page in headless Chromium, and fails if any projected layer drifts.
set -euo pipefail

cd "$(dirname "$0")/.."
PORT="${PORT:-18191}"
TMP="$(mktemp -d /tmp/opencode/ais-scope-alignment.XXXXXX)"
SERVER_PID=""

cleanup() {
  if [[ -n "$SERVER_PID" ]]; then
    kill "$SERVER_PID" 2>/dev/null || true
    wait "$SERVER_PID" 2>/dev/null || true
  fi
  rm -rf "$TMP"
}
trap cleanup EXIT

echo "==> serving web/ on 127.0.0.1:$PORT"
python3 -m http.server "$PORT" --bind 127.0.0.1 --directory web >"$TMP/server.log" 2>&1 &
SERVER_PID=$!

ready=0
for _ in {1..50}; do
  if curl -fsS "http://127.0.0.1:$PORT/renderer.js" >/dev/null 2>&1; then
    ready=1
    break
  fi
  sleep 0.1
done
if [[ "$ready" -ne 1 ]]; then
  echo "static test server did not start" >&2
  cat "$TMP/server.log" >&2
  exit 1
fi

run_browser_test() {
  local page="$1"
  local label="$2"
  local profile="$TMP/profile-$page"

  echo "==> running $label in Chromium"
  LC_ALL=C.UTF-8 TZ=UTC chromium --headless=new \
    --no-sandbox --disable-gpu --disable-dev-shm-usage \
    --user-data-dir="$profile" --virtual-time-budget=3000 \
    --dump-dom "http://127.0.0.1:$PORT/$page" \
    >"$TMP/dom-$page.html" 2>"$TMP/chromium-$page.log" || true

  if ! grep -q 'data-test="pass"' "$TMP/dom-$page.html"; then
    echo "$label failed" >&2
    sed -n '/<pre id="results">/,/<\/pre>/p' "$TMP/dom-$page.html" >&2
    tail -40 "$TMP/chromium-$page.log" >&2
    exit 1
  fi
}

run_browser_test renderer-alignment.test.html "renderer alignment checks"
run_browser_test timeline.test.html "replay timeline checks"
run_browser_test vessel-loader.test.html "replay snapshot loader checks"
run_browser_test geometry-cache.test.html "projected geometry cache checks"
run_browser_test loading-status.test.html "loading and throttle indicator checks"
run_browser_test incident-priority.test.html "incident priority, ranking and vessel order checks"
run_browser_test map-clarity.test.html "jump stub and incident cluster checks"
# Loads index.html with a stubbed API at 1440x900 and 390x844: no horizontal
# page scroll, one-row tabs and header, map >= 60 % of the viewport height.
run_browser_test layout.test.html "desktop and phone layout checks"

echo "OK: alignment, hit testing, track-section rendering, replay timeline/loader, geometry-cache, loading-status, incident-priority, vessel-order, map-clarity and layout checks passed"
