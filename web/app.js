(() => {
  "use strict";

  const BBOX = { minLon: 8.5, minLat: 52.5, maxLon: 31.0, maxLat: 66.5 };
  const W = 800;
  const H = 600;
  const SVG_NS = "http://www.w3.org/2000/svg";
  const STATE_KEY = "ais-scope.view.v1";

  const el = {
    health: document.getElementById("health"),
    map: document.getElementById("map"),
    land: document.getElementById("land"),
    grid: document.getElementById("grid"),
    flagged: document.getElementById("flagged"),
    tracks: document.getElementById("tracks"),
    trackHits: document.getElementById("track-hits"),
    vessels: document.getElementById("vessels"),
    slider: document.getElementById("time-slider"),
    timeLabel: document.getElementById("time-label"),
    play: document.getElementById("play"),
    latest: document.getElementById("live"),
    zoomIn: document.getElementById("zoom-in"),
    zoomOut: document.getElementById("zoom-out"),
    resetView: document.getElementById("reset-view"),
    vesselCount: document.getElementById("vessel-count"),
    vesselList: document.getElementById("vessel-list"),
    flaggedCount: document.getElementById("flagged-count"),
    flaggedList: document.getElementById("flagged-list"),
    tabVessels: document.getElementById("tab-vessels"),
    tabFlagged: document.getElementById("tab-flagged"),
    panelVessels: document.getElementById("panel-vessels"),
    panelFlagged: document.getElementById("panel-flagged"),
    detail: document.getElementById("detail"),
    detailFields: document.getElementById("detail-fields"),
    anomalyList: document.getElementById("anomaly-list"),
  };

  const state = {
    view: { x: 0, y: 0, w: W, h: H },
    range: { first: null, last: null },
    vessels: [],
    selected: null,
    track: [],
    anomalies: [],
    flagged: [],
    highlighted: null,
    activeTab: "vessels",
    timer: null,
    debounce: null,
    viewDebounce: null,
  };

  // --- persistence ----------------------------------------------------------
  function restoreState() {
    try {
      const saved = JSON.parse(localStorage.getItem(STATE_KEY) || "{}");
      if (Array.isArray(saved.view) && saved.view.length === 4 && saved.view.every(Number.isFinite)) {
        const [x, y, w, h] = saved.view;
        if (w > 0 && h > 0) state.view = { x, y, w, h };
      }
      if (Number.isFinite(saved.selected)) state.selected = saved.selected;
      if (Number.isFinite(saved.slider)) {
        el.slider.value = String(Math.max(0, Math.min(1000, saved.slider)));
      }
    } catch (err) {
      console.warn("could not restore map state", err);
    }
    clampView();
  }

  function saveState() {
    try {
      localStorage.setItem(STATE_KEY, JSON.stringify({
        view: [state.view.x, state.view.y, state.view.w, state.view.h],
        selected: state.selected,
        slider: Number(el.slider.value),
      }));
    } catch (err) {
      console.warn("could not save map state", err);
    }
  }

  // --- geometry and viewBox -------------------------------------------------
  function project(lon, lat) {
    return {
      x: ((lon - BBOX.minLon) / (BBOX.maxLon - BBOX.minLon)) * W,
      y: ((BBOX.maxLat - lat) / (BBOX.maxLat - BBOX.minLat)) * H,
    };
  }

  // The SVG viewBox magnifies everything when zoomed in. Multiply marker
  // geometries by this inverse factor so they stay a constant screen size.
  function markerScale() {
    return state.view.w / W;
  }

  function clampView() {
    const v = state.view;
    v.w = Math.max(20, Math.min(W * 2, v.w));
    v.h = v.w * (H / W);
    v.x = Math.max(-40, Math.min(W - v.w + 40, v.x));
    v.y = Math.max(-40, Math.min(H - v.h + 40, v.y));
  }

  function applyView() {
    clampView();
    const v = state.view;
    el.map.setAttribute("viewBox", `${v.x.toFixed(2)} ${v.y.toFixed(2)} ${v.w.toFixed(2)} ${v.h.toFixed(2)}`);
    clearTimeout(state.viewDebounce);
    state.viewDebounce = setTimeout(saveState, 200);
  }

  // Re-render screen-space decorations after a zoom (panning needs none because
  // the scale is unchanged). Debounced so wheel zooming stays responsive.
  let overlayTimer = null;
  function refreshOverlays() {
    clearTimeout(overlayTimer);
    overlayTimer = setTimeout(() => {
      const s = markerScale();
      drawGrid(s);
      renderVessels();
      renderFlagged();
      renderTrack();
    }, 40);
  }

  function zoomAt(factor, clientX, clientY) {
    const rect = el.map.getBoundingClientRect();
    const px = clientX === undefined ? 0.5 : Math.max(0, Math.min(1, (clientX - rect.left) / rect.width));
    const py = clientY === undefined ? 0.5 : Math.max(0, Math.min(1, (clientY - rect.top) / rect.height));
    const v = state.view;
    const anchorX = v.x + px * v.w;
    const anchorY = v.y + py * v.h;
    const newW = Math.max(20, Math.min(W * 2, v.w * factor));
    v.x = anchorX - px * newW;
    v.y = anchorY - py * (newW * H / W);
    v.w = newW;
    v.h = newW * H / W;
    applyView();
    refreshOverlays();
  }

  function resetView() {
    state.view = { x: 0, y: 0, w: W, h: H };
    applyView();
    saveState();
    refreshOverlays();
  }

  function focusOn(lat, lon, scale = 0.55) {
    const p = project(lon, lat);
    state.view.w = W * scale;
    state.view.h = H * scale;
    state.view.x = p.x - state.view.w / 2;
    state.view.y = p.y - state.view.h / 2;
    applyView();
    saveState();
    refreshOverlays();
  }

  // --- SVG helpers ----------------------------------------------------------
  function svg(tag, attrs, text) {
    const node = document.createElementNS(SVG_NS, tag);
    for (const [key, value] of Object.entries(attrs || {})) {
      node.setAttribute(key, String(value));
    }
    if (text !== undefined) node.textContent = text;
    return node;
  }

  function h(value) {
    return String(value ?? "")
      .replaceAll("&", "&amp;")
      .replaceAll("<", "&lt;")
      .replaceAll(">", "&gt;")
      .replaceAll('"', "&quot;")
      .replaceAll("'", "&#39;");
  }

  function fmtTime(value) {
    if (!value) return "—";
    const d = new Date(value);
    return Number.isNaN(d.getTime()) ? "—" : d.toISOString().replace("T", " ").slice(0, 19) + "Z";
  }

  function fmtNum(value, digits = 1) {
    return value === null || value === undefined ? "—" : Number(value).toFixed(digits);
  }

  async function api(path) {
    const resp = await fetch(path, { headers: { Accept: "application/json" } });
    if (!resp.ok) throw new Error(`${path}: ${resp.status}`);
    return resp.json();
  }

  // --- static layers --------------------------------------------------------
  function drawGrid(s = markerScale()) {
    el.grid.replaceChildren();
    el.grid.append(svg("rect", { x: 0, y: 0, width: W, height: H, class: "grid-line" }));
    const fontSize = (10 * s).toFixed(1);
    for (let lon = 10; lon <= 30; lon += 5) {
      const { x } = project(lon, BBOX.minLat);
      el.grid.append(svg("line", { x1: x, y1: 0, x2: x, y2: H, class: "grid-line" }));
      el.grid.append(svg("text", { x: x + 3, y: 14, class: "grid-label", style: `font-size:${fontSize}px` }, `${lon}°E`));
    }
    for (let lat = 55; lat <= 65; lat += 5) {
      const { y } = project(BBOX.minLon, lat);
      el.grid.append(svg("line", { x1: 0, y1: y, x2: W, y2: y, class: "grid-line" }));
      el.grid.append(svg("text", { x: 4, y: y - 4 * s, class: "grid-label", style: `font-size:${fontSize}px` }, `${lat}°N`));
    }
  }

  function ringPath(ring) {
    if (!ring || ring.length < 2) return "";
    return ring.map((point, i) => {
      const p = project(Number(point[0]), Number(point[1]));
      return `${i === 0 ? "M" : "L"}${p.x.toFixed(1)},${p.y.toFixed(1)}`;
    }).join(" ") + " Z";
  }

  async function loadLand(path) {
    renderLand(await api(path));
  }

  function renderLand(geojson) {
    el.land.replaceChildren();
    for (const feature of geojson.features || []) {
      const geom = feature.geometry || {};
      let rings = [];
      if (geom.type === "Polygon") rings = geom.coordinates;
      else if (geom.type === "MultiPolygon") rings = geom.coordinates.flat();
      for (const ring of rings) {
        const d = ringPath(ring);
        if (d) el.land.append(svg("path", { d, class: "land" }));
      }
    }
  }

  // --- data loading ---------------------------------------------------------
  async function loadHealth() {
    const health = await api("/api/v1/health");
    const s = health.store;
    const mb = (s.db_bytes / (1024 * 1024)).toFixed(1);
    const cap = (s.max_db_bytes / (1024 * 1024)).toFixed(0);
    el.health.innerHTML =
      `<strong>${h(health.source)}</strong> · ${h(s.positions)} positions · ` +
      `${h(s.vessels)} vessels · ${h(s.anomalies)} flags<br>` +
      `DB ${h(mb)}/${h(cap)} MiB · last ingest ${h(fmtTime(health.ingest.last_success_at))}` +
      (health.ingest.last_error ? `<br><span class="code">source error: ${h(health.ingest.last_error)}</span>` : "");
    state.range.first = s.first_fix ? Date.parse(s.first_fix) : null;
    state.range.last = s.last_fix ? Date.parse(s.last_fix) : null;
    updateTimeLabel();
  }

  function selectedTime() {
    const { first, last } = state.range;
    if (!first || !last) return null;
    const frac = Number(el.slider.value) / 1000;
    return new Date(first + (last - first) * frac).toISOString();
  }

  function updateTimeLabel() {
    el.timeLabel.textContent = `t = ${fmtTime(selectedTime())}`;
  }

  async function loadVessels() {
    const t = selectedTime();
    if (!t) {
      state.vessels = [];
      renderVessels();
      return;
    }
    const query = new URLSearchParams({
      bbox: `${BBOX.minLon},${BBOX.minLat},${BBOX.maxLon},${BBOX.maxLat}`,
      t,
      limit: "1000",
    });
    const data = await api(`/api/v1/vessels?${query}`);
    state.vessels = data.items || [];
    renderVessels();
  }

  async function loadFlags() {
    const data = await api("/api/v1/map/flags?limit=100");
    state.flagged = data.items || [];
    renderFlagged();
    renderFlaggedList();
  }

  // --- rendering ------------------------------------------------------------
  function renderVessels() {
    el.vessels.replaceChildren();
    const s = markerScale();
    el.vesselCount.textContent = String(state.vessels.length);
    el.vesselList.innerHTML = state.vessels.length
      ? ""
      : `<li>No stored positions in this window. Run <code>go run ./cmd/ais-scope ingest</code>.</li>`;

    for (const v of state.vessels) {
      const { x, y } = project(v.lon, v.lat);
      const stale = v.stale_s > 600;
      const group = v.ship_type_group || "unknown";
      const marker = svg("g", {
        transform: `translate(${x.toFixed(1)},${y.toFixed(1)}) rotate(${(v.cog_deg ?? 0).toFixed(0)}) scale(${s.toFixed(4)})`,
        class: `vessel-marker ${group}${stale ? " stale" : ""}${v.mmsi === state.selected ? " active" : ""}`,
      });
      marker.append(svg("path", { d: "M0,-7 L4,6 L0,3 L-4,6 Z", class: "vessel-shape" }));
      marker.append(svg("title", {}, `${v.flag_emoji || "🏳"} ${v.name || "Unknown"} (${v.mmsi}) · ${v.ship_type_label} · ${fmtNum(v.sog_kn)} kn`));
      marker.addEventListener("click", () => {
        if (ignoreClick) return;
        selectVessel(v.mmsi);
      });
      el.vessels.append(marker);

      const li = document.createElement("li");
      li.tabIndex = 0;
      li.className = v.mmsi === state.selected ? "selected" : "";
      li.innerHTML =
        `<span class="sog">${fmtNum(v.sog_kn)} kn</span>` +
        `<span class="flag">${h(v.flag_emoji)}</span> ` +
        `<strong>${h(v.name || "(unnamed)")}</strong> ` +
        `<span class="mmsi">${h(v.mmsi)} · ${h(v.country_name || v.flag)}</span><br>` +
        `<span class="type">${h(v.ship_type_label)}</span>`;
      li.addEventListener("click", () => selectVessel(v.mmsi));
      li.addEventListener("keydown", (event) => {
        if (event.key === "Enter" || event.key === " ") {
          event.preventDefault();
          selectVessel(v.mmsi);
        }
      });
      el.vesselList.append(li);
    }
  }

  function anomalyPoints(anomaly) {
    const ev = anomaly.evidence || {};
    if (!Number.isFinite(Number(ev.from_lat)) || !Number.isFinite(Number(ev.to_lat))) return null;
    return {
      from: project(Number(ev.from_lon), Number(ev.from_lat)),
      to: project(Number(ev.to_lon), Number(ev.to_lat)),
    };
  }

  function renderFlagged() {
    el.flagged.replaceChildren();
    const s = markerScale();
    for (const item of state.flagged) {
      if (item.points && item.points.length > 1) {
        const points = item.points.map((p) => {
          const q = project(Number(p[0]), Number(p[1]));
          return `${q.x.toFixed(1)},${q.y.toFixed(1)}`;
        }).join(" ");
        const line = svg("polyline", { points, class: "flagged-track" });
        line.append(svg("title", {}, `${item.flag_emoji} ${item.name || item.mmsi} — ${item.anomalies.length} review flag(s)`));
        line.addEventListener("click", () => {
          if (ignoreClick) return;
          selectVessel(item.mmsi);
        });
        el.flagged.append(line);
      }
      for (const anomaly of item.anomalies || []) {
        const pts = anomalyPoints(anomaly);
        if (!pts) continue;
        const radius = (3 + 7 * Number(anomaly.severity || 0)) * s;
        const group = svg("g", { class: "flag-event" });
        group.append(svg("line", {
          x1: pts.from.x, y1: pts.from.y, x2: pts.to.x, y2: pts.to.y, class: "flag-segment",
        }));
        group.append(svg("circle", {
          cx: pts.to.x, cy: pts.to.y, r: radius.toFixed(1), class: "flag-point",
        }));
        group.append(svg("title", {},
          `${anomaly.code} · ${anomaly.summary} · severity ${anomaly.severity} · MMSI ${item.mmsi}`));
        group.addEventListener("click", async () => {
          if (ignoreClick) return;
          await selectVessel(item.mmsi, false);
          state.highlighted = { ...anomaly, mmsi: item.mmsi };
          renderTrack();
          focusOn(Number(anomaly.evidence.to_lat), Number(anomaly.evidence.to_lon));
        });
        el.flagged.append(group);
      }
    }
    renderTrackHits();
  }

  function setActiveTab(tab) {
    state.activeTab = tab;
    const vessels = tab === "vessels";
    el.tabVessels.setAttribute("aria-selected", String(vessels));
    el.tabFlagged.setAttribute("aria-selected", String(!vessels));
    el.tabVessels.tabIndex = vessels ? 0 : -1;
    el.tabFlagged.tabIndex = vessels ? -1 : 0;
    el.panelVessels.hidden = !vessels;
    el.panelFlagged.hidden = vessels;
  }

  function renderFlaggedList() {
    el.flaggedCount.textContent = String(state.flagged.length);
    el.flaggedCount.parentElement.classList.toggle("empty", state.flagged.length === 0);
    el.flaggedList.innerHTML = state.flagged.length
      ? ""
      : `<li>No flagged tracks in the stored window.</li>`;

    for (const item of state.flagged) {
      const flags = item.anomalies || [];
      const latest = flags[0];
      const li = document.createElement("li");
      li.tabIndex = 0;
      li.className = item.mmsi === state.selected ? "selected" : "";
      li.innerHTML =
        `<span class="severity">sev ${h(item.max_severity ?? "—")}</span><br>` +
        `<span class="flag">${h(item.flag_emoji)}</span> ` +
        `<strong>${h(item.name || "(unnamed)")}</strong><br>` +
        `<span class="mmsi">${h(item.mmsi)} · ${h(item.country_name || item.flag)}</span><br>` +
        `<span class="flags">${flags.length} review flag(s) · ${h(fmtTime(latest?.ended_at || latest?.started_at))}</span>`;
      const choose = () => {
        selectFlagged(item, latest).catch((err) => console.warn("flagged track selection failed", err));
      };
      li.addEventListener("click", choose);
      li.addEventListener("keydown", (event) => {
        if (event.key === "Enter" || event.key === " ") {
          event.preventDefault();
          choose();
        }
      });
      el.flaggedList.append(li);
    }
  }

  async function selectFlagged(item, anomaly) {
    await selectVessel(item.mmsi, false);
    const flag = anomaly || (item.anomalies || [])[0];
    if (!flag) return;
    state.highlighted = { ...flag, mmsi: item.mmsi };
    renderTrack();
    const ev = flag.evidence || {};
    if (Number.isFinite(Number(ev.to_lat)) && Number.isFinite(Number(ev.to_lon))) {
      focusOn(Number(ev.to_lat), Number(ev.to_lon));
    }
  }

  async function selectVessel(mmsi, keepFocus = true) {
    state.selected = mmsi;
    state.highlighted = null;
    saveState();
    renderVessels();
    renderFlaggedList();
    try {
      const [detail, track, anomalies] = await Promise.all([
        api(`/api/v1/vessels/${mmsi}`),
        api(`/api/v1/vessels/${mmsi}/track?limit=5000`),
        api("/api/v1/anomalies?limit=500"),
      ]);
      const relevant = (anomalies.items || []).filter((a) => a.mmsi === mmsi);
      renderDetail(detail.vessel, detail.fix, track, relevant);
      if (keepFocus && detail.fix && !isWithinView(detail.fix.lat, detail.fix.lon)) {
        focusOn(detail.fix.lat, detail.fix.lon, 0.5);
      }
    } catch (err) {
      el.detail.hidden = false;
      el.detailFields.innerHTML = `<dt>Error</dt><dd>${h(err.message)}</dd>`;
    }
  }

  function isWithinView(lat, lon) {
    const p = project(lon, lat);
    const v = state.view;
    return p.x >= v.x && p.x <= v.x + v.w && p.y >= v.y && p.y <= v.y + v.h;
  }

  function renderDetail(vessel, fix, track, anomalies) {
    state.track = track.points || [];
    state.anomalies = anomalies;
    el.detail.hidden = false;
    const fields = [
      ["Name", vessel.name || "(unnamed)"],
      ["Flag", `${vessel.flag_emoji || "🏳"} ${vessel.country_name || vessel.flag || "Unknown"}`],
      ["MMSI", vessel.mmsi],
      ["IMO", vessel.imo ?? "—"],
      ["Callsign", vessel.call_sign || "—"],
      ["Ship type", `${vessel.ship_type_label} (${vessel.ship_type ?? "—"})`],
      ["Length / beam (m)", `${fmtNum(vessel.length_m)} / ${fmtNum(vessel.beam_m)}`],
      ["Draught (m)", fmtNum(vessel.draught_m)],
      ["Destination", vessel.destination || "—"],
      ["Last position", fmtTime(fix?.event_ts)],
      ["Speed / course", `${fmtNum(fix?.sog_kn)} kn / ${fmtNum(fix?.cog_deg)}°`],
      ["Track points", state.track.length],
    ];
    el.detailFields.innerHTML = fields
      .map(([k, v]) => `<dt>${h(k)}</dt><dd>${h(v)}</dd>`)
      .join("");

    el.anomalyList.innerHTML = anomalies.length
      ? ""
      : `<li>No flags for this vessel in the stored window.</li>`;
    anomalies.forEach((a) => {
      const ev = a.evidence || {};
      const li = document.createElement("li");
      li.tabIndex = 0;
      li.innerHTML =
        `<span class="code">${h(a.code)}</span> · severity ${h(a.severity)} · confidence ${h(a.confidence)}<br>` +
        `${h(a.summary)}<br>` +
        `<span class="evidence">${fmtTime(a.started_at)} → ${fmtTime(a.ended_at)} · ` +
        `${fmtNum(ev.distance_m, 0)} m in ${fmtNum(ev.dt_s, 0)} s · ` +
        `${fmtNum(ev.implied_speed_kn, 0)} kn · ${h(a.detector_version)}</span><br>` +
        `<span class="evidence">Not a determination of wrongdoing.</span>`;
      const focus = () => {
        state.highlighted = a;
        if (Number.isFinite(Number(ev.to_lat))) {
          focusOn(Number(ev.to_lat), Number(ev.to_lon));
        }
        renderTrack();
      };
      li.addEventListener("click", focus);
      li.addEventListener("keydown", (event) => {
        if (event.key === "Enter" || event.key === " ") {
          event.preventDefault();
          focus();
        }
      });
      el.anomalyList.append(li);
    });
    renderTrack();
  }

  function renderTrack() {
    el.tracks.replaceChildren();
    const s = markerScale();
    // userSpaceOnUse markers need their size re-applied in inverse zoom units
    // so direction arrows stay the same size as the rest of the overlay.
    const arrow = document.getElementById("track-arrow");
    if (arrow) {
      arrow.setAttribute("markerWidth", (10 * s).toFixed(2));
      arrow.setAttribute("markerHeight", (10 * s).toFixed(2));
      arrow.setAttribute("refX", (7 * s).toFixed(2));
      arrow.setAttribute("refY", (5 * s).toFixed(2));
    }
    if (state.track.length > 1) {
      const points = state.track
        .map((p) => project(Number(p[0]), Number(p[1])))
        .map((p) => `${p.x.toFixed(1)},${p.y.toFixed(1)}`)
        .join(" ");
      el.tracks.append(svg("polyline", { points, class: "selected-track" }));

      const firstPoint = project(Number(state.track[0][0]), Number(state.track[0][1]));
      el.tracks.append(svg("circle", {
        cx: firstPoint.x, cy: firstPoint.y, r: (3.5 * s).toFixed(2), class: "track-start",
      }));
    }

    if (state.track.length) {
      const last = state.track[state.track.length - 1];
      const p = project(Number(last[0]), Number(last[1]));
      // Local coordinates inside a translated + inverse-scaled group keep the
      // ring, crosshair and label the same size at every zoom level.
      const group = svg("g", {
        class: "current-position",
        transform: `translate(${p.x.toFixed(1)},${p.y.toFixed(1)}) scale(${s.toFixed(4)})`,
      });
      group.append(svg("circle", { cx: 0, cy: 0, r: 5, class: "current-ring" }));
      group.append(svg("circle", { cx: 0, cy: 0, r: 3.5, class: "current-dot" }));
      group.append(svg("line", { x1: -10, y1: 0, x2: -5, y2: 0, class: "current-cross" }));
      group.append(svg("line", { x1: 5, y1: 0, x2: 10, y2: 0, class: "current-cross" }));
      group.append(svg("text", { x: 10, y: -8, class: "current-label" }, `MMSI ${state.selected}`));
      el.tracks.append(group);
    }

    const ev = state.highlighted?.evidence;
    if (ev && ev.from_lat !== undefined) {
      const a = project(Number(ev.from_lon), Number(ev.from_lat));
      const b = project(Number(ev.to_lon), Number(ev.to_lat));
      el.tracks.append(svg("line", { x1: a.x, y1: a.y, x2: b.x, y2: b.y, class: "flag-segment" }));
    }
    renderTrackHits();
  }

  function trackHit(points, label, onClick) {
    const hitPoints = points.map((p) => {
      const q = project(Number(p[0]), Number(p[1]));
      return `${q.x.toFixed(1)},${q.y.toFixed(1)}`;
    }).join(" ");
    const line = svg("polyline", { points: hitPoints, class: "track-hit" });
    line.append(svg("title", {}, label));
    line.addEventListener("click", (event) => {
      event.stopPropagation();
      if (ignoreClick) return;
      onClick().catch((err) => console.warn("track selection failed", err));
    });
    return line;
  }

  // Invisible wide strokes live above the visible tracks but below vessel
  // markers. Flagged hits are added last so they win where tracks overlap.
  function renderTrackHits() {
    el.trackHits.replaceChildren();
    if (state.selected !== null && state.track.length > 1) {
      el.trackHits.append(trackHit(
        state.track,
        `Selected track · MMSI ${state.selected}`,
        () => selectVessel(state.selected),
      ));
    }
    for (const item of state.flagged) {
      if (!item.points || item.points.length < 2) continue;
      el.trackHits.append(trackHit(
        item.points,
        `${item.flag_emoji} ${item.name || item.mmsi} · select flagged track`,
        () => selectFlagged(item),
      ));
    }
  }

  // --- interaction ----------------------------------------------------------
  let press = null;
  let drag = null;
  let ignoreClick = false;
  const DRAG_THRESHOLD = 4;

  el.map.addEventListener("pointerdown", (event) => {
    if (event.button !== 0) return;
    press = {
      id: event.pointerId,
      x: event.clientX, y: event.clientY,
      vx: state.view.x, vy: state.view.y,
    };
  });
  el.map.addEventListener("pointermove", (event) => {
    if (!press || event.pointerId !== press.id) return;
    const dx = event.clientX - press.x;
    const dy = event.clientY - press.y;
    if (!drag && Math.hypot(dx, dy) < DRAG_THRESHOLD) return;
    if (!drag) {
      // Capture only after a real drag starts. Capturing on pointerdown would
      // retarget the click away from tracks, flags and vessel markers.
      drag = { x: press.x, y: press.y, vx: press.vx, vy: press.vy };
      el.map.setPointerCapture(event.pointerId);
      el.map.classList.add("dragging");
    }
    const rect = el.map.getBoundingClientRect();
    state.view.x = drag.vx - ((event.clientX - drag.x) / rect.width) * state.view.w;
    state.view.y = drag.vy - ((event.clientY - drag.y) / rect.height) * state.view.h;
    applyView();
  });
  const endPress = (event) => {
    if (press && event.pointerId !== press.id) return;
    press = null;
    if (drag) {
      if (el.map.hasPointerCapture(event.pointerId)) {
        el.map.releasePointerCapture(event.pointerId);
      }
      drag = null;
      ignoreClick = true;
      setTimeout(() => { ignoreClick = false; }, 0);
    }
    el.map.classList.remove("dragging");
  };
  el.map.addEventListener("pointerup", endPress);
  el.map.addEventListener("pointercancel", endPress);
  el.map.addEventListener("wheel", (event) => {
    event.preventDefault();
    zoomAt(event.deltaY > 0 ? 1.18 : 1 / 1.18, event.clientX, event.clientY);
  }, { passive: false });
  el.map.addEventListener("keydown", (event) => {
    const step = state.view.w * 0.08;
    if (event.key === "ArrowLeft") state.view.x -= step;
    else if (event.key === "ArrowRight") state.view.x += step;
    else if (event.key === "ArrowUp") state.view.y -= step;
    else if (event.key === "ArrowDown") state.view.y += step;
    else if (event.key === "+" || event.key === "=") { zoomAt(1 / 1.2); return; }
    else if (event.key === "-" || event.key === "_") { zoomAt(1.2); return; }
    else if (event.key === "0") { resetView(); return; }
    else return;
    event.preventDefault();
    applyView();
  });
  el.zoomIn.addEventListener("click", () => zoomAt(1 / 1.3));
  el.zoomOut.addEventListener("click", () => zoomAt(1.3));
  el.resetView.addEventListener("click", resetView);

  el.tabVessels.addEventListener("click", () => setActiveTab("vessels"));
  el.tabFlagged.addEventListener("click", () => setActiveTab("flagged"));
  const tabs = [el.tabVessels, el.tabFlagged];
  tabs.forEach((tab, index) => {
    tab.addEventListener("keydown", (event) => {
      let next = null;
      if (event.key === "ArrowRight") next = tabs[(index + 1) % tabs.length];
      else if (event.key === "ArrowLeft") next = tabs[(index + tabs.length - 1) % tabs.length];
      else if (event.key === "Home") next = tabs[0];
      else if (event.key === "End") next = tabs[tabs.length - 1];
      if (!next) return;
      event.preventDefault();
      setActiveTab(next === el.tabVessels ? "vessels" : "flagged");
      next.focus();
    });
  });

  el.slider.addEventListener("input", () => {
    stopPlayback();
    updateTimeLabel();
    saveState();
    clearTimeout(state.debounce);
    state.debounce = setTimeout(() => {
      loadVessels().catch((err) => console.error(err));
    }, 120);
  });

  function stopPlayback() {
    if (state.timer) clearInterval(state.timer);
    state.timer = null;
    el.play.textContent = "Play";
    el.play.setAttribute("aria-label", "Play replay");
  }

  el.play.addEventListener("click", () => {
    if (state.timer) {
      stopPlayback();
      return;
    }
    if (!state.range.first || !state.range.last) return;
    el.play.textContent = "Pause";
    el.play.setAttribute("aria-label", "Pause replay");
    state.timer = setInterval(() => {
      const next = Math.min(1000, Number(el.slider.value) + 5);
      el.slider.value = String(next);
      updateTimeLabel();
      loadVessels().catch((err) => console.error(err));
      if (next >= 1000) stopPlayback();
    }, 200);
  });

  el.latest.addEventListener("click", () => {
    stopPlayback();
    el.slider.value = "1000";
    updateTimeLabel();
    saveState();
    loadVessels().catch((err) => console.error(err));
  });

  // --- boot -----------------------------------------------------------------
  restoreState();
  applyView();
  drawGrid();
  Promise.all([
    loadHealth(),
    loadLand("/data/baltic_land.geojson").catch((err) => console.warn("shoreline load failed", err)),
    loadFlags().catch((err) => console.warn("flag load failed", err)),
  ])
    .then(loadVessels)
    .then(() => {
      if (state.selected !== null) {
        selectVessel(state.selected, false).catch((err) => console.warn("restore selection failed", err));
      }
    })
    .catch((err) => {
      el.health.textContent = `Health error: ${err.message}`;
      el.vesselList.innerHTML = `<li>Health error: ${h(err.message)}</li>`;
    });
})();
