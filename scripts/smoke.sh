#!/usr/bin/env bash
# Offline smoke test: ingest recorded fixtures, start the API/UI, and check the
# bounded data budget. Never contacts Digitraffic.
set -euo pipefail

cd "$(dirname "$0")/.."
PORT="${PORT:-18089}"
TMP="$(mktemp -d /tmp/opencode/ais-scope-smoke.XXXXXX)"
DB="$TMP/ais-scope.db"
BIN="$TMP/ais-scope"
SERVER_PID=""

cleanup() {
  if [[ -n "$SERVER_PID" ]]; then
    kill "$SERVER_PID" 2>/dev/null || true
    wait "$SERVER_PID" 2>/dev/null || true
  fi
  rm -rf "$TMP"
}
trap cleanup EXIT

echo "==> building app binary"
go build -o "$BIN" ./cmd/ais-scope

echo "==> ingesting recorded Digitraffic fixtures into $DB"
"$BIN" ingest \
  --db "$DB" \
  --fixture-locations testdata/digitraffic_locations.json \
  --fixture-vessels testdata/digitraffic_vessels.json \
  --retention 72h \
  --max-db-mb 50

echo "==> starting API and UI on 127.0.0.1:$PORT"
"$BIN" serve \
  --db "$DB" \
  --web web \
  --addr "127.0.0.1:$PORT" \
  --poll 0 \
  --retention 72h \
  --max-db-mb 50 >"$TMP/server.log" 2>&1 &
SERVER_PID=$!

for _ in $(seq 1 50); do
  if curl -fsS "http://127.0.0.1:$PORT/api/v1/health" >"$TMP/health.json" 2>/dev/null; then
    break
  fi
  sleep 0.1
done
if [[ ! -s "$TMP/health.json" ]]; then
  echo "server did not become healthy" >&2
  cat "$TMP/server.log" >&2
  exit 1
fi

echo "==> checking API responses"
jq -e '.status == "ok" and .source == "digitraffic" and .store.positions > 0 and .store.vessels > 0' "$TMP/health.json" >/dev/null
jq -e '.store.flagged_retention_hours == 8760' "$TMP/health.json" >/dev/null
jq -e '.ram.max_bytes == 104857600 and .ram.positions > 0' "$TMP/health.json" >/dev/null
grep -q "loaded previous session data from database" "$TMP/server.log"
curl -fsS "http://127.0.0.1:$PORT/api/v1/detectors" >"$TMP/detectors.json"
jq -e '.count == 10 and (.active | index("teleport")) != null and (.items | length == 10) and (.severity_bands | length == 5)' "$TMP/detectors.json" >/dev/null
curl -fsS "http://127.0.0.1:$PORT/api/v1/vessels?limit=10" >"$TMP/vessels.json"
jq -e '.count > 0 and (.items[0] | has("mmsi") and has("last_seen"))' "$TMP/vessels.json" >/dev/null
curl -fsS "http://127.0.0.1:$PORT/api/v1/anomalies" >"$TMP/anomalies.json"
jq -e 'has("count") and has("items")' "$TMP/anomalies.json" >/dev/null
curl -fsS "http://127.0.0.1:$PORT/api/v1/map/flags" >"$TMP/flags.json"
jq -e 'has("count") and has("items") and has("caveat")' "$TMP/flags.json" >/dev/null
jq -e 'all(.items[]; has("incidents") and has("points"))' "$TMP/flags.json" >/dev/null
jq -e 'all(.items[].anomalies[]?; has("first_in_incident") and has("incident_key"))' "$TMP/flags.json" >/dev/null
for path in /api/v1/admin/settings /api/v1/admin/db/prune /api/v1/admin/db/clear /api/v1/flags/230000001/review; do
  if curl -fsS "http://127.0.0.1:$PORT$path" >/dev/null 2>&1; then
    echo "admin endpoint $path is still exposed" >&2
    exit 1
  fi
done
jq -e '.store.max_db_bytes == 52428800 and .store.retention_hours == 72 and .store.flagged_retention_hours == 8760' "$TMP/health.json" >/dev/null
curl -fsS "http://127.0.0.1:$PORT/data/baltic_land.geojson" >"$TMP/land.json"
jq -e '(.features | length) > 0 and .bbox[2] >= 36' "$TMP/land.json" >/dev/null
curl -fsS "http://127.0.0.1:$PORT/data/inland_water.geojson" >"$TMP/water.json"
jq -e '(.features | length) > 20 and
       ([.features[].properties.name] | index("Lake Ladoga")) != null and
       ([.features[].properties.name] | index("Lake Onega")) != null and
       ([.features[].properties.name] | index("Lake Saimaa")) != null' "$TMP/water.json" >/dev/null
curl -fsS "http://127.0.0.1:$PORT/" >"$TMP/index.html"
grep -q "AIS Scope" "$TMP/index.html"
grep -q "zoom-in" "$TMP/index.html"
grep -q "Natural Earth" "$TMP/index.html"
grep -q "tab-flagged" "$TMP/index.html"
grep -q "tab-thresholds" "$TMP/index.html"
grep -q "detector-catalog" "$TMP/index.html"
grep -q 'id="map-stage"' "$TMP/index.html"
grep -q 'id="basemap-canvas"' "$TMP/index.html"
grep -q 'id="feature-canvas"' "$TMP/index.html"
grep -q 'id="map-tooltip"' "$TMP/index.html"
grep -q 'id="load-status"' "$TMP/index.html"
grep -q 'id="throttle-status"' "$TMP/index.html"
grep -q 'type="module" src="/app.js"' "$TMP/index.html"
grep -q "vesselQuery" web/app.js
grep -q "eventTypeLow" web/app.js
grep -q "catalog-toggle" web/app.js
grep -q "syncMaxAgeSelect" web/app.js
if grep -q "staleOnly" web/app.js; then
  echo "staleOnly filter state should be removed" >&2
  exit 1
fi
grep -q "suspected_collision-v0.2" internal/detector/collision.go
grep -q 'Port exclusion' internal/detector/catalog.go
grep -q 'Track age' internal/detector/catalog.go
if grep -q "<footer>" "$TMP/index.html"; then
  echo "footer should be removed" >&2
  exit 1
fi
grep -q "point-latest" "$TMP/index.html"
grep -q "past-position-warning" "$TMP/index.html"
grep -q "time-ticks" "$TMP/index.html"
grep -q "time-label.past" web/styles.css
grep -q "tab-flagged-low .badge" web/styles.css
grep -q "niceTickStep" web/timeline.js
grep -q "hourTickTimes" web/timeline.js
grep -q "clusterEvents" web/timeline.js
grep -q "spansMultipleDays" web/timeline.js
grep -q "tickLabel" web/timeline.js
grep -q "isHighPriorityIncident" web/incident-priority.js
grep -q "MOTION_DIRECTION_MISMATCH" web/incident-priority.js
if grep -q "MOTION_SPEED_MISMATCH" web/incident-priority.js; then
  echo "MOTION_SPEED_MISMATCH should be lower priority" >&2
  exit 1
fi
grep -q "loadWater" web/app.js
grep -q "drawWater" web/renderer.js
grep -q "filter-menu" "$TMP/index.html"
grep -q "about-toggle" "$TMP/index.html"
grep -q "about-menu" "$TMP/index.html"
grep -q "dismiss-incidents" "$TMP/index.html"
grep -q "dismissIncidents" web/app.js
grep -q "loadDetectorCatalog" web/app.js
grep -q "LIVE_REFRESH_MS" web/app.js
grep -q "createLoadTracker" web/app.js
grep -q "noteThrottle" web/app.js
grep -q "\.status-pill" web/styles.css
grep -q "filter-type-list" "$TMP/index.html"
grep -q "meter-value" web/styles.css
grep -q "height: calc(100vh - 3rem)" web/styles.css
grep -q "import { MapRenderer }" web/app.js
grep -q "syncScene" web/app.js
grep -q "heading: v.cog_deg" web/app.js
grep -q "stale: v.stale_s" web/app.js
grep -q "renderFlaggedList" web/app.js
grep -q "fitTrack" web/app.js
grep -q "clientToView" web/app.js
grep -q "renderCities" web/app.js
grep -q "timeZoneName" web/app.js
grep -q "STALE_SECONDS" web/app.js
grep -q "selectTrackPoint" web/app.js
grep -q "function deselect" web/app.js
grep -q "MIN_VIEW_W" web/app.js
grep -q "INCIDENT_MIN_VIEW_W" web/app.js
grep -q "export class MapRenderer" web/renderer.js
grep -q "function clipSegment" web/renderer.js
grep -q "buildPickIndex" web/renderer.js
grep -q "indexLine" web/renderer.js
grep -q "clientToView" web/renderer.js
grep -q "SHIP_PATH" web/renderer.js
grep -q 'ctx.lineJoin = "miter"' web/renderer.js
grep -q "setLineDash" web/renderer.js
grep -q "min-height: 0; overflow: hidden" web/styles.css
grep -q '#map canvas' web/styles.css
grep -q 'cursor: grab' web/styles.css
grep -q '.map-tooltip' web/styles.css
grep -q "AIS track (selected)" "$TMP/index.html"
grep -q "incidentsOf" web/app.js
grep -q "maxAgeMin" web/app.js
grep -q "scrollIntoView" web/app.js
grep -q "related_name" web/app.js
grep -q "track-sections.js" web/app.js
grep -q "classifiedTrackRuns" web/track-sections.js
grep -q "sectionKindAt" web/track-sections.js
grep -q "sectionedTrackRuns" web/track-sections.js
grep -q "sectionedTrackRuns" web/renderer.js
grep -q "strokeSection" web/renderer.js
grep -q "make test-frontend" README.md
for stale in \
  'track-canvas' 'view-clip' 'gesturing' 'marker-scale' 'renderTrackHits' \
  'shiftTrackCanvas' 'buildGestureMarkers' 'svg#map' 'vessel-marker' \
  'viewBox' 'xMidYMid slice' 'flagPalette' 'shipScale' 'markerScale' \
  'overlayBoxes' 'flagTrackPath' 'renderTriggerSpot' 'flag-point.trigger-spot' \
  'clip-path: url(#view-clip)' 'clip-path: url(#view-clip-rect)' 'POC'; do
  if grep -Rq "$stale" web/index.html web/app.js web/styles.css; then
    echo "stale map implementation reference still present: $stale" >&2
    exit 1
  fi
done
jq -e '.items[0] | has("ship_type_label") and has("flag_emoji")' "$TMP/vessels.json" >/dev/null

echo "==> checking data budget"
BYTES=$(stat -c %s "$DB")
MAX=$((50 * 1024 * 1024))
if (( BYTES > MAX )); then
  echo "database $BYTES bytes exceeds $MAX byte cap" >&2
  exit 1
fi
TOTAL=$(du -sc testdata "$DB" | tail -1 | cut -f1)
if (( TOTAL > 1024 * 1024 )); then
  echo "smoke data $TOTAL KiB exceeds 1 GiB budget" >&2
  exit 1
fi

echo "OK: $(jq -r '.store.positions' "$TMP/health.json") positions, $(jq -r '.store.vessels' "$TMP/health.json") vessels, DB $((BYTES / 1024)) KiB"
