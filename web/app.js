(() => {
  "use strict";

  const BBOX = { minLon: 8.5, minLat: 52.5, maxLon: 31.0, maxLat: 66.5 };
  const W = 800;
  const H = 600;
  const SVG_NS = "http://www.w3.org/2000/svg";

  const el = {
    health: document.getElementById("health"),
    grid: document.getElementById("grid"),
    vessels: document.getElementById("vessels"),
    tracks: document.getElementById("tracks"),
    slider: document.getElementById("time-slider"),
    timeLabel: document.getElementById("time-label"),
    play: document.getElementById("play"),
    latest: document.getElementById("live"),
    vesselCount: document.getElementById("vessel-count"),
    vesselList: document.getElementById("vessel-list"),
    detail: document.getElementById("detail"),
    detailFields: document.getElementById("detail-fields"),
    anomalyList: document.getElementById("anomaly-list"),
  };

  const state = {
    range: { first: null, last: null },
    vessels: [],
    selected: null,
    track: [],
    anomalies: [],
    highlighted: null,
    timer: null,
    debounce: null,
  };

  function project(lon, lat) {
    const x = ((lon - BBOX.minLon) / (BBOX.maxLon - BBOX.minLon)) * W;
    const y = ((BBOX.maxLat - lat) / (BBOX.maxLat - BBOX.minLat)) * H;
    return { x, y };
  }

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

  function drawGrid() {
    el.grid.replaceChildren();
    el.grid.append(svg("rect", { x: 0, y: 0, width: W, height: H, class: "grid-line" }));
    for (let lon = 10; lon <= 30; lon += 5) {
      const { x } = project(lon, BBOX.minLat);
      el.grid.append(svg("line", { x1: x, y1: 0, x2: x, y2: H, class: "grid-line" }));
      el.grid.append(svg("text", { x: x + 3, y: 14, class: "grid-label" }, `${lon}°E`));
    }
    for (let lat = 55; lat <= 65; lat += 5) {
      const { y } = project(BBOX.minLon, lat);
      el.grid.append(svg("line", { x1: 0, y1: y, x2: W, y2: y, class: "grid-line" }));
      el.grid.append(svg("text", { x: 4, y: y - 4, class: "grid-label" }, `${lat}°N`));
    }
  }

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

  function renderVessels() {
    el.vessels.replaceChildren();
    el.vesselCount.textContent = String(state.vessels.length);
    el.vesselList.innerHTML = state.vessels.length
      ? ""
      : `<li>No stored positions in this window. Run <code>go run ./cmd/ais-scope ingest</code>.</li>`;

    for (const v of state.vessels) {
      const { x, y } = project(v.lon, v.lat);
      const stale = v.stale_s > 600;
      const marker = svg("g", {
        transform: `translate(${x.toFixed(1)},${y.toFixed(1)}) rotate(${(v.cog_deg ?? 0).toFixed(0)})`,
      });
      marker.append(svg("path", {
        d: "M0,-7 L4,6 L0,3 L-4,6 Z",
        class: `vessel-marker${stale ? " stale" : ""}`,
      }));
      const title = svg("title", {}, `${v.name || "Unknown"} (${v.mmsi}) ${fmtNum(v.sog_kn)} kn`);
      marker.append(title);
      marker.addEventListener("click", () => selectVessel(v.mmsi));
      el.vessels.append(marker);

      const li = document.createElement("li");
      li.tabIndex = 0;
      li.className = v.mmsi === state.selected ? "selected" : "";
      li.innerHTML =
        `<span class="sog">${fmtNum(v.sog_kn)} kn</span>` +
        `<strong>${h(v.name || "(unnamed)")}</strong> ` +
        `<span class="mmsi">${h(v.mmsi)} · ${h(v.flag)}</span>`;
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

  async function selectVessel(mmsi) {
    state.selected = mmsi;
    state.highlighted = null;
    renderVessels();
    try {
      const [detail, track, anomalies] = await Promise.all([
        api(`/api/v1/vessels/${mmsi}`),
        api(`/api/v1/vessels/${mmsi}/track?limit=5000`),
        api("/api/v1/anomalies?limit=500"),
      ]);
      const relevant = (anomalies.items || []).filter((a) => a.mmsi === mmsi);
      renderDetail(detail.vessel, detail.fix, track, relevant);
    } catch (err) {
      el.detail.hidden = false;
      el.detailFields.innerHTML = `<dt>Error</dt><dd>${h(err.message)}</dd>`;
    }
  }

  function renderDetail(vessel, fix, track, anomalies) {
    state.track = track.points || [];
    state.anomalies = anomalies;
    el.detail.hidden = false;
    const fields = [
      ["Name", vessel.name || "(unnamed)"],
      ["MMSI", vessel.mmsi],
      ["Flag / MID", vessel.flag],
      ["IMO", vessel.imo ?? "—"],
      ["Callsign", vessel.call_sign || "—"],
      ["Ship type", vessel.ship_type ?? "—"],
      ["Length / beam (m)", `${fmtNum(vessel.length_m)} / ${fmtNum(vessel.beam_m)}`],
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
    anomalies.forEach((a, index) => {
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
      li.addEventListener("click", () => {
        state.highlighted = a;
        renderTrack();
      });
      li.addEventListener("keydown", (event) => {
        if (event.key === "Enter" || event.key === " ") {
          event.preventDefault();
          state.highlighted = a;
          renderTrack();
        }
      });
      el.anomalyList.append(li);
      void index;
    });
    renderTrack();
  }

  function renderTrack() {
    el.tracks.replaceChildren();
    if (state.track.length > 1) {
      const points = state.track
        .map((p) => project(Number(p[0]), Number(p[1])))
        .map((p) => `${p.x.toFixed(1)},${p.y.toFixed(1)}`)
        .join(" ");
      el.tracks.append(svg("polyline", { points, class: "trail" }));
    }
    const ev = state.highlighted?.evidence;
    if (ev && ev.from_lat !== undefined) {
      const a = project(Number(ev.from_lon), Number(ev.from_lat));
      const b = project(Number(ev.to_lon), Number(ev.to_lat));
      el.tracks.append(svg("line", {
        x1: a.x, y1: a.y, x2: b.x, y2: b.y, class: "highlight",
      }));
    }
  }

  function stopPlayback() {
    if (state.timer) clearInterval(state.timer);
    state.timer = null;
    el.play.textContent = "Play";
    el.play.setAttribute("aria-label", "Play replay");
  }

  el.slider.addEventListener("input", () => {
    stopPlayback();
    updateTimeLabel();
    clearTimeout(state.debounce);
    state.debounce = setTimeout(() => {
      loadVessels().catch((err) => console.error(err));
    }, 120);
  });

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
    loadVessels().catch((err) => console.error(err));
  });

  drawGrid();
  loadHealth()
    .then(loadVessels)
    .catch((err) => {
      el.health.textContent = `Health error: ${err.message}`;
      el.vesselList.innerHTML = `<li>Health error: ${h(err.message)}</li>`;
    });
})();
