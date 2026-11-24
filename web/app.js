(() => {
  "use strict";

  const BBOX = { minLon: 8.5, minLat: 52.5, maxLon: 31.0, maxLat: 66.5 };
  // Small offline place-name set for orientation; no external map dependency.
  const CITIES = [
    ["Stockholm", 59.33, 18.07], ["Gothenburg", 57.71, 11.97], ["Helsinki", 60.17, 24.94],
    ["Turku", 60.45, 22.27], ["Tallinn", 59.44, 24.75], ["Riga", 56.95, 24.11],
    ["Vilnius", 54.69, 25.28], ["Gdańsk", 54.35, 18.65], ["Szczecin", 53.43, 14.55],
    ["Copenhagen", 55.68, 12.57], ["Klaipėda", 55.71, 21.14], ["Kaliningrad", 54.71, 20.51],
    ["Oulu", 65.01, 25.47], ["Luleå", 65.58, 22.15], ["Visby", 57.64, 18.30],
  ];
  const W = 800;
  const H = 600;
  // Manual zoom can go roughly ten 1.3x button steps closer than the old floor.
  const MIN_VIEW_W = 5 / Math.pow(1.3, 20);
  // Base projected-coordinate precision. The deepest manual zoom needs more
  // digits than this, so coordDigits() scales it with the current view.
  const COORD_DIGITS = 4;
  const MAX_COORD_DIGITS = 9;
  // Auto-fitting a track keeps a little context instead of zooming to the manual limit.
  const TRACK_FIT_MIN_W = 20;
  // Focusing an incident used to zoom to the manual floor when two fixes (or a
  // nearby third vessel) were almost coincident, which made the map unusable.
  // Keep incident views at a scale where the dashes and markers stay legible.
  const INCIDENT_MIN_VIEW_W = 8;
  // Markers are drawn at a fixed pixel size, so incident zoom is derived
  // from the distance between the objects that must stay distinguishable.
  const SHIP_MARKER_SPAN_PX = 20;    // rendered vessel triangle, incl. 1.5x scale
  const TRACK_DOT_DIAMETER_PX = 6.4; // two ordinary track-point radii
  const INCIDENT_MAX_VIEW_W = W * 0.5;
  // A vessel marker is stale once its last fix is older than twenty minutes.
  const STALE_SECONDS = 20 * 60;
  const LIVE_REFRESH_MS = 5000;
  // Only the stretches of track within an hour of an incident are drawn. Both
  // ends of an incident get the full hour, so a long-running finding keeps its
  // approach and aftermath on the map.
  const INCIDENT_TRACK_WINDOW_MS = 60 * 60 * 1000;
  const SHIP_TYPES = [
    ["cargo", "Cargo"], ["tanker", "Tanker"], ["passenger", "Passenger"],
    ["fishing", "Fishing"], ["tug", "Tug"], ["military", "Military"],
    ["leisure", "Leisure"], ["other", "Other"], ["unknown", "Unknown"],
  ];
  const SVG_NS = "http://www.w3.org/2000/svg";
  const STATE_KEY = "ais-scope.view.v1";
  const REVIEW_KEY = "ais-scope.review.v1";
  // Incident cards are collapsed by default so a vessel with a long review
  // history does not push the track lists off the bottom of the sidebar.
  const INCIDENT_PREVIEW = 3;
  // The three detector families that deserve a reviewer's attention first.
  // Everything else (jumps, gaps, speed changes, land, encounters, …) is the
  // lower-priority tab.
  const HIGH_PRIORITY_CODES = new Set([
    // Sustained course/speed mismatch
    "SIDESLIP", "HEADING_OFFSET_PERSISTENT",
    "MOTION_SPEED_MISMATCH", "MOTION_DIRECTION_MISMATCH",
    // Contradictory identity
    "MMSI_SIMULTANEOUS_POSITIONS", "IMO_INVALID", "MID_MISMATCH",
    "DIMENSIONS_CHANGED", "TYPE_CHANGED", "IDENTITY_CHANGED", "IMO_CONFLICT",
    // Suspected collision
    "SUSPECTED_COLLISION",
  ]);
  // Gap findings and teleports get their own dashed evidence-line colours so
  // they stand out from ordinary solid anomaly segments on the map.
  const GAP_DASH_CODES = new Set([
    "GAP_PROJECTION_DEVIATION", "GAP_COURSE_CHANGE", "GAP_UNCOVERED",
  ]);
  const DARK_GAP_CODES = new Set([
    "GAP_PROJECTION_DEVIATION", "GAP_COURSE_CHANGE", "GAP_IMPOSSIBLE_SPEED",
    "GAP_UNCOVERED", "GAP_AT_BERTH",
  ]);
  // Storage and API timestamps stay UTC; displayed times are converted to the
  // browser's local zone. Today's date is redundant, and the compact playhead
  // ticks omit the zone to keep the timeline readable.
  const LOCAL_DATETIME = new Intl.DateTimeFormat(undefined, {
    year: "numeric", month: "2-digit", day: "2-digit",
    hour: "2-digit", minute: "2-digit",
    hourCycle: "h23", timeZoneName: "short",
  });
  const LOCAL_CLOCK = new Intl.DateTimeFormat(undefined, {
    hour: "2-digit", minute: "2-digit", hourCycle: "h23",
  });

  const el = {
    health: document.getElementById("health"),
    map: document.getElementById("map"),
    viewClipRect: document.getElementById("view-clip-rect"),
    trackCanvas: document.getElementById("track-canvas"),
    mapStatus: document.getElementById("map-status"),
    land: document.getElementById("land"),
    cities: document.getElementById("cities"),
    grid: document.getElementById("grid"),
    flagged: document.getElementById("flagged"),
    tracks: document.getElementById("tracks"),
    trackHits: document.getElementById("track-hits"),
    trackPoints: document.getElementById("track-points"),
    vessels: document.getElementById("vessels"),
    slider: document.getElementById("time-slider"),
    timeLabel: document.getElementById("time-label"),
    timeTicks: document.getElementById("time-ticks"),
    play: document.getElementById("play"),
    latest: document.getElementById("live"),
    zoomIn: document.getElementById("zoom-in"),
    zoomOut: document.getElementById("zoom-out"),
    resetView: document.getElementById("reset-view"),
    vesselCount: document.getElementById("vessel-count"),
    vesselList: document.getElementById("vessel-list"),
    vesselSearch: document.getElementById("vessel-search"),
    flaggedCount: document.getElementById("flagged-count"),
    flaggedCountLow: document.getElementById("flagged-count-low"),
    flaggedList: document.getElementById("flagged-list"),
    flaggedListLow: document.getElementById("flagged-list-low"),
    flaggedType: document.getElementById("flagged-type"),
    flaggedTypeLow: document.getElementById("flagged-type-low"),
    tabVessels: document.getElementById("tab-vessels"),
    tabFlagged: document.getElementById("tab-flagged"),
    tabFlaggedLow: document.getElementById("tab-flagged-low"),
    tabThresholds: document.getElementById("tab-thresholds"),
    panelVessels: document.getElementById("panel-vessels"),
    panelFlagged: document.getElementById("panel-flagged"),
    panelFlaggedLow: document.getElementById("panel-flagged-low"),
    panelThresholds: document.getElementById("panel-thresholds"),
    detectorCatalog: document.getElementById("detector-catalog"),
    detail: document.getElementById("detail"),
    detailFields: document.getElementById("detail-fields"),
    focusVessel: document.getElementById("focus-vessel"),
    pointControls: document.getElementById("point-controls"),
    pointPrev: document.getElementById("point-prev"),
    pointNext: document.getElementById("point-next"),
    pointLatest: document.getElementById("point-latest"),
    pastWarning: document.getElementById("past-position-warning"),
    anomalyList: document.getElementById("anomaly-list"),
    expandIncidents: document.getElementById("expand-incidents"),
    dismissIncidents: document.getElementById("dismiss-incidents"),
    filterToggle: document.getElementById("filter-toggle"),
    filterMenu: document.getElementById("filter-menu"),
    filterQuery: document.getElementById("filter-query"),
    filterFlag: document.getElementById("filter-flag"),
    filterTypeList: document.getElementById("filter-type-list"),
    filterSpeed: document.getElementById("filter-speed"),
    filterMaxAge: document.getElementById("filter-max-age"),
    filterFlagged: document.getElementById("filter-flagged"),
    filterReset: document.getElementById("filter-reset"),
    filterClose: document.getElementById("filter-close"),
    aboutToggle: document.getElementById("about-toggle"),
    aboutMenu: document.getElementById("about-menu"),
    aboutClose: document.getElementById("about-close"),
  };

  const state = {
    view: { x: 0, y: 0, w: W, h: H },
    range: { first: null, last: null },
    vessels: [],
    selected: null,
    track: [],
    // null means the newest fix; otherwise an index into state.track.
    selectedPoint: null,
    detail: { vessel: null, fix: null, anomalies: [] },
    anomalies: [],
    flagged: [],
    catalog: null,
    // Bumped by the server on each ingest snapshot; unchanged data needs no
    // re-fetch of the expensive map endpoints.
    dataVersion: null,
    highlighted: null,
    activeTab: "vessels",
    incidentsExpanded: false,
    filters: {
      query: "", vesselQuery: "", eventType: "", eventTypeLow: "",
      flag: "", types: [], minSog: null, maxAgeMin: 60, flaggedOnly: false,
    },
    timer: null,
    debounce: null,
    viewDebounce: null,
  };
  // Invalidates in-flight detail requests when the selection changes or clears.
  let selectionToken = 0;

  // Review decisions live only in this browser. Each key identifies one
  // incident, so a new incident starts pending again without any server write.
  function loadReviewedIncidents() {
    try {
      const saved = JSON.parse(localStorage.getItem(REVIEW_KEY) || "[]");
      return new Set(Array.isArray(saved) ? saved.filter((key) => typeof key === "string") : []);
    } catch (err) {
      console.warn("could not restore review state", err);
      return new Set();
    }
  }

  const reviewedIncidents = loadReviewedIncidents();

  function saveReviewedIncidents() {
    try {
      localStorage.setItem(REVIEW_KEY, JSON.stringify([...reviewedIncidents]));
    } catch (err) {
      console.warn("could not save review state", err);
    }
  }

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

  // Scale local marker geometry by the inverse of the viewBox-to-screen
  // magnification. That makes every screen-space decoration a fixed pixel size
  // at any zoom and on any viewport, including tall/narrow screens where
  // "slice" covers by height instead of width.
  function markerScale() {
    return state.view.w / mapPixelSpan();
  }

  function clampView() {
    const v = state.view;
    v.w = Math.max(MIN_VIEW_W, Math.min(W * 2, v.w));
    v.h = v.w * (H / W);
    v.x = Math.max(-40, Math.min(W - v.w + 40, v.x));
    v.y = Math.max(-40, Math.min(H - v.h + 40, v.y));
  }

  // Gesture handlers can update the view many times per frame. Coalesce the
  // viewBox writes into one animation frame so the browser lays out the SVG
  // scene once instead of once per pointermove.
  let viewFrame = 0;
  function applyView() {
    clampView();
    clearTimeout(state.viewDebounce);
    state.viewDebounce = setTimeout(saveState, 200);
    if (viewFrame) return;
    viewFrame = requestAnimationFrame(() => {
      viewFrame = 0;
      const v = state.view;
      const digits = coordDigits();
      el.map.setAttribute("viewBox", `${v.x.toFixed(digits)} ${v.y.toFixed(digits)} ${v.w.toFixed(digits)} ${v.h.toFixed(digits)}`);
      // The flagged layer is clipped to the current view so very long dashed
      // paths do not generate an unbounded number of offscreen dashes.
      if (el.viewClipRect) {
        const m = 24 / viewScale();
        el.viewClipRect.setAttribute("x", (v.x - m).toFixed(digits));
        el.viewClipRect.setAttribute("y", (v.y - m).toFixed(digits));
        el.viewClipRect.setAttribute("width", (v.w + 2 * m).toFixed(digits));
        el.viewClipRect.setAttribute("height", (v.h + 2 * m).toFixed(digits));
      }
      // While a gesture is active the marker layers are hidden and replaced by
      // canvas dots, so there is nothing for culling to reveal until it ends.
      if (!el.map.classList.contains("gesturing")) cullOverlays();
      // A plain pan only translates the existing bitmap; zoom and pinch change
      // the scale and need a full redraw.
      if (!panningCanvas) drawTrackCanvas();
    });
  }

  // Screen-space sizes must keep their full precision at the deepest zoom,
  // where markerScale() is a tiny fraction. Rounding these to two or even four
  // decimals collapses markers and dots to zero size.
  function screenSize(value) {
    return String(value);
  }

  // Four decimals are plenty when the view spans the whole map, but at the
  // deepest manual zoom 0.0001 units is several screen pixels. Without extra
  // digits a slow drag changes nothing until it jumps, which looks like a stall.
  // Keep the last digit below half a pixel at the current scale.
  function coordDigits() {
    const scale = viewScale();
    return Math.max(COORD_DIGITS, Math.min(MAX_COORD_DIGITS, Math.ceil(Math.log10(scale)) + 2));
  }

  // Every constant-size decoration reads its scale from this one CSS variable,
  // so a zoom only has to update the variable instead of rebuilding thousands
  // of SVG nodes.
  function applyMarkerScale(s = markerScale()) {
    el.map.style.setProperty("--marker-scale", screenSize(s));
  }

  // Re-apply screen-space sizes after a zoom or resize (panning needs none
  // because the scale is unchanged). Debounced so wheel zooming stays
  // responsive. The grid is the only layer still rebuilt here: it has a couple
  // of dozen nodes and its labels need a screen-space vertical offset.
  let overlayTimer = null;
  function refreshOverlays() {
    clearTimeout(overlayTimer);
    overlayTimer = setTimeout(() => {
      const s = markerScale();
      applyMarkerScale(s);
      drawGrid(s);
      if (!el.map.classList.contains("gesturing")) cullOverlays();
      drawTrackCanvas();
    }, 40);
  }

  // A small hint for work that can stall a phone. Showing it before a long
  // synchronous render lets the browser paint the badge first.
  function showMapStatus(text) {
    if (!el.mapStatus) return;
    el.mapStatus.textContent = text;
    el.mapStatus.hidden = false;
  }
  function hideMapStatus() {
    if (!el.mapStatus) return;
    el.mapStatus.hidden = true;
  }
  function afterPaint() {
    return new Promise((resolve) => {
      // A background tab never fires rAF; fall back to a timer so loads still
      // complete instead of waiting for a paint that will not happen.
      let done = false;
      const finish = () => { if (!done) { done = true; resolve(); } };
      requestAnimationFrame(() => requestAnimationFrame(finish));
      setTimeout(finish, 100);
    });
  }
  // Let the badge paint before the synchronous SVG work starts; otherwise the
  // browser cannot show it until the main thread is free again.
  async function withMapStatus(text, work) {
    showMapStatus(text);
    await afterPaint();
    try {
      return work();
    } finally {
      // Hide only after the new scene has been painted, so the badge never
      // disappears while the map is still rebuilding.
      await afterPaint();
      hideMapStatus();
    }
  }

  // Projected bounding box of a set of track points or already-projected
  // points, stored on overlay groups so a zoom can hide offscreen detail
  // without touching each of the thousands of anomaly nodes inside them.
  function overlayBBox(points) {
    if (!points || !points.length) return "";
    let minX = Infinity, minY = Infinity, maxX = -Infinity, maxY = -Infinity;
    for (const point of points) {
      const p = Array.isArray(point) ? project(Number(point[0]), Number(point[1])) : point;
      if (!Number.isFinite(p.x) || !Number.isFinite(p.y)) continue;
      if (p.x < minX) minX = p.x;
      if (p.y < minY) minY = p.y;
      if (p.x > maxX) maxX = p.x;
      if (p.y > maxY) maxY = p.y;
    }
    if (!Number.isFinite(minX)) return "";
    return [minX, minY, maxX, maxY].map((n) => n.toFixed(coordDigits())).join(",");
  }

  // Kept in sync by cullOverlays() so a gesture never has to walk thousands of
  // hidden nodes again just to parse their boxes and colours.
  let visibleFlaggedNodes = [];
  const overlayBoxes = new WeakMap();

  function parsedOverlayBox(node) {
    let box = overlayBoxes.get(node);
    if (!box) {
      const raw = node.getAttribute("data-bbox");
      if (!raw) return null;
      box = raw.split(",").map(Number);
      if (box.length < 4 || box.some((n) => !Number.isFinite(n))) return null;
      overlayBoxes.set(node, box);
    }
    return box;
  }

  // Build the visible part of a flagged track as one or more SVG subpaths. At
  // deep zoom the dash length shrinks with the viewBox, so a path that runs far
  // offscreen would otherwise make the browser lay out thousands of dashes.
  function flagTrackPath(points, minX, minY, maxX, maxY) {
    if (!points || points.length < 2) return "";
    const digits = coordDigits();
    const fmt = (p) => `${p.x.toFixed(digits)},${p.y.toFixed(digits)}`;
    const segments = [];
    let current = null;
    for (let i = 0; i < points.length - 1; i++) {
      const seg = clipSegment(points[i], points[i + 1], minX, minY, maxX, maxY);
      if (!seg) { current = null; continue; }
      if (!current) {
        current = [seg[0]];
        segments.push(current);
      } else if (Math.hypot(seg[0].x - current[current.length - 1].x,
        seg[0].y - current[current.length - 1].y) > 0.01) {
        current = [seg[0]];
        segments.push(current);
      }
      current.push(seg[1]);
    }
    return segments.map((seg) => `M${seg.map(fmt).join("L")}`).join(" ");
  }

  function cullOverlays() {
    const v = state.view;
    // Culling works in viewBox units, so the margin must be derived from the
    // actual viewBox-to-screen scale, which is largest along the covered axis.
    const margin = 24 / viewScale();
    const minX = v.x - margin, maxX = v.x + v.w + margin;
    const minY = v.y - margin, maxY = v.y + v.h + margin;
    const clipTrackPoints = v.w < 100;
    const visibleFlags = [];
    for (const layer of [el.vessels, el.flagged, el.trackHits]) {
      for (const node of layer.children) {
        const box = parsedOverlayBox(node);
        if (!box) continue;
        const [x0, y0, x1, y1] = box;
        const visible = x1 >= minX && x0 <= maxX && y1 >= minY && y0 <= maxY;
        const display = visible ? "" : "none";
        if (node.style.display !== display) node.style.display = display;
        if (visible && layer === el.flagged) {
          if (node._flagKind === "track" && node._flagPoints) {
            // _flagPoints is one entry per time window; clip each run on its
            // own so the gaps between incidents stay gaps.
            const d = clipTrackPoints
              ? node._flagPoints
                .map((seg) => flagTrackPath(seg, minX, minY, maxX, maxY))
                .filter(Boolean).join(" ")
              : node._flagFullPath;
            if (d && node.getAttribute("d") !== d) node.setAttribute("d", d);
          }
          visibleFlags.push({
            node,
            kind: node._flagKind,
            x: (x0 + box[2]) / 2, y: (y0 + box[3]) / 2,
            color: node._flagColor || FALLBACK_SHIP_COLOR,
            points: node._flagPoints,
            opacity: node._flagOpacity,
          });
        }
      }
    }
    visibleFlaggedNodes = visibleFlags;
  }

  // The selected track is painted on a canvas. A wide SVG stroke with a
  // marker at every vertex has to be re-rasterised in full on every viewBox
  // change; one screen-space canvas path is much cheaper at deep zoom.
  const TRACK_COLOR = "#9ceaff";
  const FALLBACK_SHIP_COLOR = "#8fa8bb";
  const SHIP_PATH = [[0, -7], [4, 6], [0, 3], [-4, 6]];
  const canvasShift = { x: 0, y: 0 };
  const shipColors = new Map();
  // Stand-ins for the SVG layers hidden during a gesture, captured once so the
  // canvas can draw the same ship silhouettes and colours without restyling
  // thousands of nodes on every frame.
  let gestureMarkers = null;

  function shipTypeColor(group) {
    if (!shipColors.has(group)) {
      const value = getComputedStyle(document.documentElement)
        .getPropertyValue(`--type-${group}`).trim();
      shipColors.set(group, value || FALLBACK_SHIP_COLOR);
    }
    return shipColors.get(group);
  }

  // Flagged stand-ins use the same palette as the SVG layers. Resolve the CSS
  // variables once, and store the chosen colour on each node while it is
  // rendered, so entering a gesture never has to read thousands of DOM nodes.
  let flagPalette = null;
  function flagColor(reviewed, kind) {
    if (!flagPalette) {
      const style = getComputedStyle(document.documentElement);
      flagPalette = {
        track: style.getPropertyValue("--danger").trim() || "#ef7d7d",
        event: style.getPropertyValue("--warning").trim() || "#f2b366",
        reviewed: "#799a91",
      };
    }
    return reviewed ? flagPalette.reviewed : flagPalette[kind];
  }

  function buildGestureMarkers() {
    const markers = [];
    // Skip offscreen ships here instead of building objects that the draw
    // loop immediately discards; this keeps dense areas cheap to enter.
    const view = state.view;
    const margin = 24 / viewScale();
    const minX = view.x - margin, maxX = view.x + view.w + margin;
    const minY = view.y - margin, maxY = view.y + view.h + margin;
    for (const v of filteredVessels()) {
      const p = project(v.lon, v.lat);
      if (p.x < minX || p.x > maxX || p.y < minY || p.y > maxY) continue;
      markers.push({
        kind: "ship", x: p.x, y: p.y,
        color: shipTypeColor(v.ship_type_group || "unknown"),
        heading: v.cog_deg ?? 0,
        stale: v.stale_s > STALE_SECONDS,
        active: v.mmsi === state.selected,
      });
    }
    for (const flag of visibleFlaggedNodes) {
      const selected = flag.node.classList.contains("selected-flag");
      if (flag.kind === "track" && flag.points) {
        for (const seg of flag.points) {
          if (seg.length < 2) continue;
          markers.push({
            kind: "flagTrack", points: seg,
            color: selected ? TRACK_COLOR : flag.color,
            opacity: selected ? 1 : (flag.opacity ?? 0.7),
            selected,
          });
        }
      } else {
        markers.push({
          kind: "flag", x: flag.x, y: flag.y, color: flag.color,
          selected,
        });
      }
    }
    return markers;
  }

  function resetTrackCanvasShift() {
    canvasShift.x = 0;
    canvasShift.y = 0;
    if (el.trackCanvas && el.trackCanvas.style.transform) el.trackCanvas.style.transform = "";
  }

  // Panning does not change the scale, so the already painted bitmap can simply
  // be translated. Repaint if it drifts too far from the current view instead
  // of leaving an uncovered edge.
  function shiftTrackCanvas(dx, dy) {
    if (!el.trackCanvas) return;
    canvasShift.x += dx;
    canvasShift.y += dy;
    const r = mapGeometry();
    if (Math.abs(canvasShift.x) > r.width * 0.3 || Math.abs(canvasShift.y) > r.height * 0.3) {
      drawTrackCanvas();
      return;
    }
    el.trackCanvas.style.transform =
      `translate(${canvasShift.x.toFixed(2)}px, ${canvasShift.y.toFixed(2)}px)`;
  }

  // Liang-Barsky segment clip. Used before stroking canvas polylines so a track
  // that runs far outside the viewport does not make the canvas engine lay out
  // thousands of offscreen dashes at deep zoom.
  function clipSegment(a, b, minX, minY, maxX, maxY) {
    const dx = b.x - a.x, dy = b.y - a.y;
    let t0 = 0, t1 = 1;
    const p = [-dx, dx, -dy, dy];
    const q = [a.x - minX, maxX - a.x, a.y - minY, maxY - a.y];
    for (let i = 0; i < 4; i++) {
      if (p[i] === 0) {
        if (q[i] < 0) return null;
        continue;
      }
      const r = q[i] / p[i];
      if (p[i] < 0) {
        if (r > t1) return null;
        if (r > t0) t0 = r;
      } else {
        if (r < t0) return null;
        if (r < t1) t1 = r;
      }
    }
    return [
      { x: a.x + t0 * dx, y: a.y + t0 * dy },
      { x: a.x + t1 * dx, y: a.y + t1 * dy },
    ];
  }

  function strokeClippedPolyline(ctx, points, width, height, margin = 8) {
    const minX = -margin, minY = -margin;
    const maxX = width + margin, maxY = height + margin;
    ctx.beginPath();
    let prevEnd = null;
    for (let i = 0; i < points.length - 1; i++) {
      const seg = clipSegment(points[i], points[i + 1], minX, minY, maxX, maxY);
      if (!seg) { prevEnd = null; continue; }
      if (!prevEnd || Math.hypot(seg[0].x - prevEnd.x, seg[0].y - prevEnd.y) > 0.01) {
        ctx.moveTo(seg[0].x, seg[0].y);
      }
      ctx.lineTo(seg[1].x, seg[1].y);
      prevEnd = seg[1];
    }
    ctx.stroke();
  }

  function drawTrackCanvas() {
    if (!el.trackCanvas) return;
    const ctx = el.trackCanvas.getContext("2d");
    if (!ctx) return;
    resetTrackCanvasShift();
    const r = mapGeometry();
    const dpr = window.devicePixelRatio || 1;
    const w = Math.max(1, Math.round(r.width));
    const h = Math.max(1, Math.round(r.height));
    const pw = Math.round(w * dpr), ph = Math.round(h * dpr);
    if (el.trackCanvas.width !== pw || el.trackCanvas.height !== ph) {
      el.trackCanvas.width = pw;
      el.trackCanvas.height = ph;
    }
    if (el.trackCanvas.style.width !== `${w}px`) el.trackCanvas.style.width = `${w}px`;
    if (el.trackCanvas.style.height !== `${h}px`) el.trackCanvas.style.height = `${h}px`;
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    ctx.clearRect(0, 0, w, h);

    const v = state.view;
    const scale = viewScale();
    const offX = (r.width - v.w * scale) / 2;
    const offY = (r.height - v.h * scale) / 2;
    const toScreen = (p) => ({ x: (p.x - v.x) * scale + offX, y: (p.y - v.y) * scale + offY });
    const baseMarkerScale = markerScale();

    // Flagged tracks are dashed in the normal view. Drawing them with a screen-
    // space dash pattern avoids the SVG dash blowup at deep zoom, and keeping
    // them on the canvas lets all of #flagged stay hidden during a gesture.
    // Clip each polyline to the visible bitmap first: at the deepest zoom an
    // unclipped path can still be hundreds of thousands of screen pixels long,
    // which makes the dash layout itself stall the UI.
    if (gestureMarkers && gestureMarkers.length) {
      const flagScale = baseMarkerScale * scale;
      for (const marker of gestureMarkers) {
        if (marker.kind !== "flagTrack" || !marker.points || marker.points.length < 2) continue;
        const screenPoints = marker.points.map(toScreen)
          .filter((p) => Number.isFinite(p.x) && Number.isFinite(p.y));
        if (screenPoints.length < 2) continue;
        ctx.save();
        ctx.lineWidth = (marker.selected ? 2.6 : 1.6) * flagScale;
        const dash = marker.selected ? [6, 4] : [5, 4];
        ctx.setLineDash(dash.map((v) => v * flagScale));
        ctx.lineJoin = "miter";
        ctx.lineCap = "butt";
        ctx.strokeStyle = marker.color;
        ctx.globalAlpha = marker.opacity;
        strokeClippedPolyline(ctx, screenPoints, w, h);
        ctx.restore();
      }
    }

    // Paint the selected track next. In the normal view #vessels sits above
    // the track layers, so the gesture stand-ins must follow the same order.
    if (state.track.length >= 2) {
      // Keep only points that are visibly apart. During a gesture use a coarser
      // tolerance so the path has fewer segments while frames are being painted.
      const tolerance = el.map.classList.contains("gesturing") ? 4 : 1.2;
      // An incident window is drawn as a dashed section in the SVG flagged
      // layer. The solid canvas stroke must leave those sections open or they
      // would be hidden underneath it.
      const flagged = filteredFlagged().find((item) => item.mmsi === state.selected);
      const windows = flagged && flagged.points && flagged.points.length >= 2
        ? incidentTrackWindows(flagged) : [];
      const inWindow = (ts) => Number.isFinite(ts) &&
        windows.some(([from, to]) => ts >= from && ts <= to);
      const points = [];
      let last = null;
      const add = (point, anomalous) => {
        if (!point) return;
        if (!last || Math.hypot(point.x - last.x, point.y - last.y) >= tolerance) {
          points.push({ x: point.x, y: point.y, anomalous });
          last = point;
        }
      };
      for (const point of state.track) {
        const lon = Number(point[0]), lat = Number(point[1]);
        if (!Number.isFinite(lon) || !Number.isFinite(lat)) continue;
        add(toScreen(project(lon, lat)), inWindow(Number(point[2])));
      }
      // Always end exactly at the last fix, even when it was decimated away.
      const end = state.track[state.track.length - 1];
      const endScreen = toScreen(project(Number(end[0]), Number(end[1])));
      if (!last || Math.hypot(endScreen.x - last.x, endScreen.y - last.y) > 0.1) {
        add(endScreen, inWindow(Number(end[2])));
      }
      // A segment belongs to the dashed section only when both ends are inside
      // a window; the solid runs then meet it exactly at the window boundary.
      const runs = [];
      let run = [];
      for (const point of points) {
        if (run.length && run[run.length - 1].anomalous && point.anomalous) {
          if (run.length >= 2) runs.push(run);
          run = [];
        }
        run.push(point);
      }
      if (run.length >= 2) runs.push(run);
      if (runs.length) {
        ctx.lineWidth = tolerance > 2 ? 1.6 : 2.6;
        ctx.lineJoin = "round";
        ctx.lineCap = "round";
        ctx.strokeStyle = TRACK_COLOR;
        ctx.globalAlpha = selectedTrackStale() ? 0.35 : 1;
        for (const part of runs) strokeClippedPolyline(ctx, part, w, h);
        ctx.globalAlpha = 1;
      }
    }

    if (gestureMarkers && gestureMarkers.length) {
      // Same on-screen size as the SVG ship icon: local geometry is scaled by
      // --marker-scale * 1.5 in view units, then by the viewBox-to-screen scale.
      const shipScale = baseMarkerScale * 1.5 * scale;
      // Incident stand-ins first; ships are drawn last, matching the SVG layer
      // order where #vessels sits above #flagged and #track-points.
      for (const marker of gestureMarkers) {
        if (marker.kind !== "flag") continue;
        const s = toScreen(marker);
        if (s.x < -24 || s.y < -24 || s.x > w + 24 || s.y > h + 24) continue;
        ctx.fillStyle = marker.color;
        const half = marker.selected ? 8 : 4;
        ctx.beginPath();
        ctx.moveTo(s.x, s.y - half);
        ctx.lineTo(s.x + half, s.y);
        ctx.lineTo(s.x, s.y + half);
        ctx.lineTo(s.x - half, s.y);
        ctx.closePath();
        ctx.fill();
      }
      for (const marker of gestureMarkers) {
        if (marker.kind !== "ship") continue;
        const s = toScreen(marker);
        if (s.x < -24 || s.y < -24 || s.x > w + 24 || s.y > h + 24) continue;
        ctx.save();
        ctx.translate(s.x, s.y);
        ctx.rotate((Number(marker.heading) || 0) * Math.PI / 180);
        ctx.scale(shipScale, shipScale);
        ctx.beginPath();
        ctx.moveTo(SHIP_PATH[0][0], SHIP_PATH[0][1]);
        for (let i = 1; i < SHIP_PATH.length; i++) ctx.lineTo(SHIP_PATH[i][0], SHIP_PATH[i][1]);
        ctx.closePath();
        ctx.globalAlpha = marker.stale ? 0.38 : 1;
        ctx.fillStyle = marker.color;
        ctx.fill();
        ctx.globalAlpha = marker.stale ? 0.55 : 1;
        // SVG paths use non-scaling-stroke, so their 1px outline stays 1px on
        // screen. Divide by the canvas transform to get the same result.
        ctx.lineJoin = "miter";
        ctx.lineCap = "butt";
        ctx.lineWidth = (marker.active ? 2 : 1) / shipScale;
        ctx.strokeStyle = marker.active ? "#fff" : "#06131b";
        ctx.stroke();
        ctx.restore();
      }
    }
  }

  // Cache the map's screen geometry for the duration of a gesture. Calling
  // getScreenCTM() on every pointermove forces a synchronous layout of the
  // whole SVG scene, which is what makes pinch zoom stutter on phones.
  let mapGeom = null;
  function mapGeometry(refresh = false) {
    if (refresh || !mapGeom) {
      const r = el.map.getBoundingClientRect();
      mapGeom = { left: r.left, top: r.top, width: r.width, height: r.height };
    }
    return mapGeom;
  }
  // Screen pixels covered by the viewBox width at zoom 1. "slice" scales by
  // the larger ratio so the viewBox covers the whole SVG viewport; the excess
  // is clipped instead of leaving letterbox bars.
  function mapPixelSpan() {
    const r = mapGeometry();
    return Math.max(r.width, r.height * W / H) || W;
  }

  function viewScale() {
    return mapPixelSpan() / state.view.w || 1;
  }

  // Convert a screen point into viewBox coordinates. This is the same mapping
  // as getScreenCTM().inverse() for the xMidYMid slice aspect ratio, but uses
  // the cached rectangle so no layout is forced mid-gesture.
  function clientToView(clientX, clientY) {
    const r = mapGeometry();
    const scale = viewScale();
    const offX = (r.width - state.view.w * scale) / 2;
    const offY = (r.height - state.view.h * scale) / 2;
    return {
      x: state.view.x + (clientX - r.left - offX) / scale,
      y: state.view.y + (clientY - r.top - offY) / scale,
    };
  }

  function zoomAt(factor, clientX, clientY) {
    const v = state.view;
    const anchor = clientX === undefined
      ? { x: v.x + v.w / 2, y: v.y + v.h / 2 }
      : clientToView(clientX, clientY);
    const newW = Math.max(MIN_VIEW_W, Math.min(W * 2, v.w * factor));
    const newH = newW * H / W;
    const fx = (anchor.x - v.x) / v.w;
    const fy = (anchor.y - v.y) / v.h;
    v.x = anchor.x - fx * newW;
    v.y = anchor.y - fy * newH;
    v.w = newW;
    v.h = newH;
    applyView();
    refreshOverlays();
  }

  function resetView() {
    state.view = { x: 0, y: 0, w: W, h: H };
    applyView();
    saveState();
    refreshOverlays();
  }

  function focusProjected(p, width) {
    const w = Math.max(MIN_VIEW_W, Math.min(W, width));
    const h = w * H / W;
    state.view = { x: p.x - w / 2, y: p.y - h / 2, w, h };
    applyView();
    saveState();
    refreshOverlays();
  }

  function focusOn(lat, lon, scale = 0.55) {
    focusProjected(project(lon, lat), W * scale);
  }

  // Pan to a point without changing the current zoom level.
  function centerOn(p) {
    const v = state.view;
    v.x = p.x - v.w / 2;
    v.y = p.y - v.h / 2;
    applyView();
    saveState();
    refreshOverlays();
  }

  // Zoom as far in as possible while keeping the whole selected track visible.
  // The only padding is a small margin so markers at the ends stay on screen;
  // the lower width bound keeps auto-fit wider than the manual zoom limit.
  // If the view is already closer than a full fit, keep that zoom and pan to
  // the ship instead of zooming out when a track is selected.
  function fitTrack() {
    if (!state.track.length) return;
    const points = state.track.map((p) => project(Number(p[0]), Number(p[1])));
    const xs = points.map((p) => p.x);
    const ys = points.map((p) => p.y);
    const minX = Math.min(...xs), maxX = Math.max(...xs);
    const minY = Math.min(...ys), maxY = Math.max(...ys);
    const spanX = maxX - minX;
    const spanY = maxY - minY;
    const padX = Math.max(spanX * 0.06, W * 0.004);
    const padY = Math.max(spanY * 0.06, H * 0.004);
    const widthX = spanX + 2 * padX;
    const widthY = (spanY + 2 * padY) * W / H;
    const fitW = Math.max(TRACK_FIT_MIN_W, Math.min(W, Math.max(widthX, widthY)));
    if (fitW > state.view.w) {
      const point = selectedPoint() || state.track[state.track.length - 1];
      centerOn(project(Number(point[0]), Number(point[1])));
      return;
    }
    const h = fitW * H / W;
    state.view = {
      x: (minX + maxX) / 2 - fitW / 2,
      y: (minY + maxY) / 2 - h / 2,
      w: fitW, h,
    };
    applyView();
    saveState();
    refreshOverlays();
  }

  // Move the playhead to the start of an incident so the map shows the traffic
  // at the time of the event, not just its latest snapshot.
  function seekToIncident(anomaly) {
    const ts = Date.parse(anomaly?.started_at || anomaly?.ended_at);
    const { first, last } = state.range;
    if (!Number.isFinite(ts) || !first || !last || last <= first) return;
    stopPlayback();
    const frac = (ts - first) / (last - first);
    el.slider.value = String(Math.max(0, Math.min(1000, Math.round(frac * 1000))));
    updateTimeLabel();
    saveState();
    clearTimeout(state.debounce);
    loadVessels().catch((err) => console.error(err));
  }

  // Clicking an incident zooms to the fix that triggered it. A fixed zoom step
  // cannot work here because markers keep the same on-screen size at every
  // zoom: the view width has to come from the distance between the objects the
  // reviewer needs to tell apart.
  function focusIncident(anomaly) {
    seekToIncident(anomaly);
    const pts = anomalyPoints(anomaly);
    if (!pts) {
      fitTrack();
      return;
    }
    const target = anomaly.code === "SUSPECTED_COLLISION"
      ? collisionFocus(anomaly, pts.to)
      : trackFocus(pts.to);
    if (target) focusProjected(target.center, Math.max(INCIDENT_MIN_VIEW_W, target.width));
    else focusOn(Number(anomaly.evidence.to_lat), Number(anomaly.evidence.to_lon), 0.25);
  }

  // A collision flag is placed at the midpoint of the close approach. Both
  // ships and any nearby third vessel must fit without their icons touching.
  function collisionFocus(anomaly, trigger) {
    const ev = anomaly.evidence || {};
    const mmsis = Array.isArray(ev.both_tracks) ? ev.both_tracks.map(Number) : [];
    let pa = fixNearTime(ev.track_points && ev.track_points.a, ev.cpa_time || anomaly.ended_at);
    let pb = fixNearTime(ev.track_points && ev.track_points.b, ev.cpa_time || anomaly.ended_at);
    if (!pa || !pb) {
      const va = (state.vessels || []).find((v) => v.mmsi === mmsis[0]);
      const vb = (state.vessels || []).find((v) => v.mmsi === mmsis[1]);
      if (va) pa = [null, va.lat, va.lon];
      if (vb) pb = [null, vb.lat, vb.lon];
    }
    if (!pa || !pb) return null;
    const a = project(Number(pa[2]), Number(pa[1]));
    const b = project(Number(pb[2]), Number(pb[1]));
    const pairSep = Math.hypot(a.x - b.x, a.y - b.y);
    if (!(pairSep > 0)) return null;
    const center = { x: (a.x + b.x) / 2, y: (a.y + b.y) / 2 };
    let minSep = pairSep;
    for (const v of state.vessels || []) {
      if (v.mmsi === mmsis[0] || v.mmsi === mmsis[1]) continue;
      const p = project(Number(v.lon), Number(v.lat));
      if (!Number.isFinite(p.x) || !Number.isFinite(p.y)) continue;
      if (Math.hypot(p.x - center.x, p.y - center.y) > pairSep * 20 + 20) continue;
      minSep = Math.min(minSep, Math.hypot(p.x - a.x, p.y - a.y), Math.hypot(p.x - b.x, p.y - b.y));
    }
    // 2.5 ship widths of clearance keeps both subjects clear of each other and
    // of nearby traffic. The lower bound makes the pair itself span a couple of
    // marker widths; the old pairSep * 1.4 could put the view width below 0.2
    // when two AIS fixes were only metres apart.
    const width = minSep * mapPixelSpan() / (SHIP_MARKER_SPAN_PX * 2.5);
    const pairWidth = pairSep * mapPixelSpan() / (SHIP_MARKER_SPAN_PX * 2);
    return { center, width: Math.max(pairWidth, Math.min(INCIDENT_MAX_VIEW_W, width)) };
  }

  function fixNearTime(points, isoTime) {
    if (!Array.isArray(points) || !points.length) return null;
    const target = Date.parse(isoTime);
    if (!Number.isFinite(target)) return points[0];
    let best = null;
    let bestDelta = Infinity;
    for (const p of points) {
      const delta = Math.abs(Date.parse(p[0]) - target);
      if (delta < bestDelta) {
        bestDelta = delta;
        best = p;
      }
    }
    return best;
  }

  // For track-based flags, zoom until the closest fixes at the trigger are
  // several dot diameters apart. This also covers the sideslip case, where
  // closely spaced fixes are otherwise hard to distinguish.
  function trackFocus(trigger) {
    const near = (state.track || [])
      .map((p) => project(Number(p[0]), Number(p[1])))
      .filter((p) => Number.isFinite(p.x) && Number.isFinite(p.y))
      .map((p) => ({ p, d: (p.x - trigger.x) ** 2 + (p.y - trigger.y) ** 2 }))
      .sort((a, b) => a.d - b.d)
      .slice(0, 3)
      .map((o) => o.p);
    let spacing = Infinity;
    for (let i = 0; i < near.length; i++) {
      for (let j = i + 1; j < near.length; j++) {
        const d = Math.hypot(near[i].x - near[j].x, near[i].y - near[j].y);
        if (d > 0) spacing = Math.min(spacing, d);
      }
    }
    if (!Number.isFinite(spacing)) return null;
    // Duplicate or metre-spaced fixes must not force a map-wide zoom. The
    // incident floor in focusIncident() applies as well.
    return {
      center: trigger,
      width: Math.max(INCIDENT_MIN_VIEW_W,
        Math.min(INCIDENT_MAX_VIEW_W, spacing * mapPixelSpan() / (TRACK_DOT_DIAMETER_PX * 4))),
    };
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

  function localParts(formatter, value) {
    const date = new Date(value);
    if (Number.isNaN(date.getTime())) return null;
    const parts = formatter.formatToParts(date).filter((part) => part.type !== "literal");
    return Object.fromEntries(parts.map((part) => [part.type, part.value]));
  }

  function timeZoneLabel(parts) {
    return parts.timeZoneName ? ` ${parts.timeZoneName}` : "";
  }

  function fmtTime(value, withZone = true) {
    if (!value) return "—";
    const p = localParts(LOCAL_DATETIME, value);
    if (!p) return "—";
    const now = localParts(LOCAL_DATETIME, Date.now());
    const isToday = now && p.year === now.year && p.month === now.month && p.day === now.day;
    const clock = `${p.hour}:${p.minute}`;
    const zone = withZone ? timeZoneLabel(p) : "";
    return isToday ? `${clock}${zone}` : `${p.year}-${p.month}-${p.day} ${clock}${zone}`;
  }

  function fmtNum(value, digits = 1) {
    return value === null || value === undefined ? "—" : Number(value).toFixed(digits);
  }

  async function api(path, attempt = 0) {
    // Let the browser use ETag revalidation instead of forcing a full download.
    const resp = await fetch(path, { headers: { Accept: "application/json" } });
    if ((resp.status === 429 || resp.status === 503) && attempt < 2) {
      const delay = Math.min(2000, Number(resp.headers.get("Retry-After")) * 1000 || 500);
      await new Promise((resolve) => setTimeout(resolve, delay));
      return api(path, attempt + 1);
    }
    if (!resp.ok) {
      let detail = "";
      try { detail = (await resp.json()).error || ""; } catch (err) { /* non-JSON error */ }
      throw new Error(`${path}: ${resp.status}${detail ? ` — ${detail}` : ""}`);
    }
    return resp.json();
  }

  // Coalesce identical requests from the poll, playback and selection paths.
  const inFlight = new Map();
  function apiOnce(path) {
    if (inFlight.has(path)) return inFlight.get(path);
    const request = api(path).finally(() => inFlight.delete(path));
    inFlight.set(path, request);
    return request;
  }

  function renderCatalog(data) {
    const cards = (data.items || []).map((item, index) => {
      const rules = (item.thresholds || []).map((rule) =>
        `<div><dt>${h(rule.label)}</dt><dd>${h(rule.value)}</dd></div>`).join("");
      const status = item.status === "active" ? "In use" : "Planned";
      const codes = (item.codes || []).join(" · ");
      const rulesId = `catalog-rules-${index}`;
      return `<section class="catalog-card ${h(item.status)}">` +
        `<div class="catalog-head"><h4><button type="button" class="catalog-toggle" ` +
        `aria-expanded="false" aria-controls="${rulesId}">` +
        `<span>${h(item.name)}</span><span class="catalog-chevron" aria-hidden="true">▸</span>` +
        `</button></h4><span class="catalog-status">${status}</span></div>` +
        `<div class="catalog-code">${h(item.id)}</div>` +
        `<p class="catalog-summary">${h(item.summary)}</p>` +
        `<div class="catalog-codes">${h(codes)}</div>` +
        `<dl id="${rulesId}" class="catalog-rules" hidden>${rules}</dl></section>`;
    }).join("");
    const bands = (data.severity_bands || []).map((band) =>
      `<div><dt>${h(band.label)}</dt><dd>${h(band.range)}</dd></div>`).join("");
    el.detectorCatalog.innerHTML =
      `<p class="catalog-note">${h(data.note)}</p>${cards}` +
      `<div class="catalog-bands"><h4>Severity bands</h4><dl class="catalog-rules">${bands}</dl></div>`;
  }

  async function loadDetectorCatalog() {
    const data = await api("/api/v1/detectors");
    state.catalog = data;
    renderCatalog(data);
  }

  // Threshold cards stay folded until the reviewer opens the event type they
  // care about; only the <dl> is folded, not the card summary.
  el.detectorCatalog.addEventListener("click", (event) => {
    const toggle = event.target.closest(".catalog-toggle");
    if (!toggle) return;
    const expanded = toggle.getAttribute("aria-expanded") === "true";
    toggle.setAttribute("aria-expanded", String(!expanded));
    const rules = document.getElementById(toggle.getAttribute("aria-controls"));
    if (rules) rules.hidden = expanded;
  });

  // --- static layers --------------------------------------------------------
  function drawGrid(s = markerScale()) {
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
      el.grid.append(svg("text", { x: 4, y: y - 4 * s, class: "grid-label" }, `${lat}°N`));
    }
  }

  function ringPath(ring) {
    if (!ring || ring.length < 2) return "";
    return ring.map((point, i) => {
      const p = project(Number(point[0]), Number(point[1]));
      return `${i === 0 ? "M" : "L"}${p.x.toFixed(coordDigits())},${p.y.toFixed(coordDigits())}`;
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

  function renderCities() {
    el.cities.replaceChildren();
    for (const [name, lat, lon] of CITIES) {
      const p = project(lon, lat);
      const group = svg("g", {
        class: "city",
        style: `transform: translate(${p.x.toFixed(coordDigits())}px, ${p.y.toFixed(coordDigits())}px) scale(var(--marker-scale))`,
      });
      group.append(svg("circle", { cx: 0, cy: 0, r: 1.6, class: "city-dot" }));
      group.append(svg("text", { x: 4, y: -3, class: "city-label" }, name));
      el.cities.append(group);
    }
  }

  // --- data loading ---------------------------------------------------------
  async function loadHealth() {
    const health = await api("/api/v1/health");
    state.dataVersion = health.data_version ?? health.ingest?.snapshots ?? 0;
    const s = health.store;
    const r = health.ram || {};
    const mb = s.db_bytes / (1024 * 1024);
    const cap = s.max_db_bytes / (1024 * 1024);
    const pct = cap > 0 ? Math.min(100, (mb / cap) * 100) : 0;
    const barClass = pct >= 90 ? "full" : pct >= 70 ? "warn" : "";
    const ramMB = (r.bytes || 0) / (1024 * 1024);
    const ramCap = (r.max_bytes || 0) / (1024 * 1024);
    const ramPct = ramCap > 0 ? Math.min(100, (ramMB / ramCap) * 100) : 0;
    const ramClass = ramPct >= 90 ? "full" : ramPct >= 70 ? "warn" : "";
    const sourceError = health.ingest.last_error
      ? ` · <span class="source-error" title="${h(health.ingest.last_error)}">source error</span>`
      : "";
    el.health.innerHTML =
      `${h(s.positions)} stored · ` +
      `${h(r.positions || 0)} in RAM · ${h(s.vessels)} vessels · ${h(s.anomalies)} flags · ` +
      `last ingest ${h(fmtTime(health.ingest.last_success_at))}${sourceError}` +
      `<span class="usage-meter" title="Database ${pct.toFixed(0)}% of limit">` +
      `<span class="meter-label">DB</span>` +
      `<span class="db-meter"><span class="db-bar ${barClass}" style="width:${pct.toFixed(1)}%"></span></span>` +
      `<span class="meter-value">${mb.toFixed(1)}/${cap.toFixed(0)} MiB</span></span>` +
      `<span class="usage-meter" title="RAM buffer ${ramPct.toFixed(0)}% of limit">` +
      `<span class="meter-label">RAM</span>` +
      `<span class="db-meter"><span class="ram-bar ${ramClass}" style="width:${ramPct.toFixed(1)}%"></span></span>` +
      `<span class="meter-value">${ramMB.toFixed(1)}/${ramCap.toFixed(0)} MiB</span></span>`;
    state.range.first = s.first_fix ? Date.parse(s.first_fix) : null;
    state.range.last = s.last_fix ? Date.parse(s.last_fix) : null;
    updateTimeLabel();
    renderTimeTicks();
    return health;
  }

  function selectedTime() {
    const { first, last } = state.range;
    if (!first || !last) return null;
    const frac = Number(el.slider.value) / 1000;
    return new Date(first + (last - first) * frac).toISOString();
  }

  function playheadMs() {
    const t = selectedTime();
    if (t) return Date.parse(t);
    return Date.now();
  }

  function updateTimeLabel() {
    el.timeLabel.textContent = `t = ${fmtTime(selectedTime())}`;
  }

  function fmtClock(value) {
    const p = localParts(LOCAL_CLOCK, value);
    return p ? `${p.hour}:${p.minute}` : "—";
  }

  function renderTimeTicks() {
    el.timeTicks.replaceChildren();
    const { first, last } = state.range;
    if (!first || !last || last <= first) return;
    for (let i = 0; i <= 4; i++) {
      const frac = i / 4;
      const tick = document.createElement("span");
      tick.className = "time-tick";
      tick.style.left = `${frac * 100}%`;
      tick.textContent = fmtClock(first + (last - first) * frac);
      el.timeTicks.append(tick);
    }
    // Red ticks mark the start of each incident, making the useful parts of
    // the timeline easy to seek to.
    const seen = new Set();
    for (const item of state.flagged) {
      for (const flag of incidentsOf(item)) {
        const ts = Date.parse(flag.started_at);
        if (!Number.isFinite(ts) || ts < first || ts > last) continue;
        const pct = Math.round(((ts - first) / (last - first)) * 100);
        if (seen.has(pct)) continue;
        seen.add(pct);
        const tick = document.createElement("span");
        tick.className = "time-event";
        tick.style.left = `${pct}%`;
        tick.title = `${fmtTime(ts, false)} · MMSI ${item.mmsi}`;
        el.timeTicks.append(tick);
      }
    }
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
    const data = await apiOnce(`/api/v1/vessels?${query}`);
    state.vessels = data.items || [];
    refreshFilterOptions();
    renderVessels();
  }

  async function loadFlags() {
    const data = await apiOnce("/api/v1/map/flags?limit=100");
    state.flagged = applyReviewStateToFlags(data).items || [];
    await withMapStatus("Rendering flagged tracks…", () => {
      renderFlagged();
      renderFlaggedList();
      renderTimeTicks();
      refreshFilterOptions();
    });
  }

  // --- rendering ------------------------------------------------------------
  function flaggedMMSIs() {
    return new Set(state.flagged.map((item) => item.mmsi));
  }

  // The API still sends every flag point for map highlighting, but the review
  // list and timeline show only the first flag of each incident.
  function incidentsOf(item) {
    if (item.incidents && item.incidents.length) return item.incidents;
    return (item.anomalies || []).filter((a) => a.first_in_incident !== false);
  }

  function isHighPriorityIncident(a) {
    return HIGH_PRIORITY_CODES.has(a?.code);
  }

  function incidentCodes(items) {
    const codes = new Set();
    for (const item of items) {
      for (const a of incidentsOf(item)) {
        if (a?.code) codes.add(a.code);
      }
    }
    return [...codes].sort();
  }

  function hasIncidentCode(item, code) {
    return !code || incidentsOf(item).some((a) => a?.code === code);
  }

  function fillEventTypeOptions(select, codes, current) {
    select.replaceChildren();
    const all = document.createElement("option");
    all.value = "";
    all.textContent = "All event types";
    select.append(all);
    for (const code of codes) {
      const option = document.createElement("option");
      option.value = code;
      option.textContent = code;
      select.append(option);
    }
    const value = codes.includes(current) ? current : "";
    select.value = value;
    return value;
  }

  function incidentTime(a) {
    const ts = Date.parse(a?.ended_at || a?.started_at);
    return Number.isFinite(ts) ? ts : 0;
  }

  // The detail list shows one card per incident, newest first. Sorting here as
  // well as filtering keeps the three-card preview stable even if the API
  // ordering changes.
  function sortedIncidents(anomalies) {
    return anomalies
      .filter((a) => a.first_in_incident !== false)
      .sort((a, b) => incidentTime(b) - incidentTime(a));
  }

  // Merge the +/- 1h windows around a vessel's incidents. Overlapping windows
  // are joined so a continuous run of fixes stays a single segment instead of
  // being cut at each incident boundary.
  function incidentTrackWindows(item) {
    const windows = [];
    for (const a of incidentsOf(item)) {
      const started = Date.parse(a?.started_at);
      if (!Number.isFinite(started)) continue;
      const ended = Date.parse(a?.ended_at);
      const to = (Number.isFinite(ended) ? ended : started) + INCIDENT_TRACK_WINDOW_MS;
      windows.push([started - INCIDENT_TRACK_WINDOW_MS, to]);
    }
    windows.sort((a, b) => a[0] - b[0]);
    const merged = [];
    for (const w of windows) {
      const last = merged[merged.length - 1];
      if (last && w[0] <= last[1]) last[1] = Math.max(last[1], w[1]);
      else merged.push([...w]);
    }
    return merged;
  }

  // Keep only the parts of a flagged vessel's track that fall inside an
  // incident window. Each segment stays as raw [lon, lat, unix_ms] points so
  // the timestamp survives until every consumer has seen the clip. Separate
  // segments must never be joined by the renderer: there can be hours of
  // unshown movement between two incidents.
  function incidentTrackSegments(item) {
    const points = item?.points || [];
    if (points.length < 2) return [];
    const windows = incidentTrackWindows(item);
    if (!windows.length) return [];
    const segments = [];
    let current = null;
    for (const p of points) {
      const ts = Number(p?.[2]);
      const inside = Number.isFinite(ts) &&
        windows.some(([from, to]) => ts >= from && ts <= to);
      if (!inside) {
        current = null;
        continue;
      }
      if (!current) {
        current = [];
        segments.push(current);
      }
      current.push(p);
    }
    return segments.filter((seg) => seg.length >= 2);
  }

  // Great-circle initial bearing, matching core.BearingDeg on the API side.
  function bearingDeg(lat1, lon1, lat2, lon2) {
    const rad = Math.PI / 180;
    const p1 = lat1 * rad, p2 = lat2 * rad, dLon = (lon2 - lon1) * rad;
    const y = Math.sin(dLon) * Math.cos(p2);
    const x = Math.cos(p1) * Math.sin(p2) - Math.sin(p1) * Math.cos(p2) * Math.cos(dLon);
    return ((Math.atan2(y, x) / rad) + 360) % 360;
  }

  function wrap180(deg) {
    return ((deg + 180) % 360 + 360) % 360 - 180;
  }

  // For a dark gap, work out the course and average speed that would get the
  // vessel from its last observed fix to its reappearance, then compare them
  // with the pre-gap course and speed. Those deltas explain the gap's projected-
  // position deviation. This is deliberately different from the detector's
  // course_change_deg, which is just the observed before/after COG contrast.
  function gapDeltas(ev) {
    const num = (v) => Number.isFinite(Number(v)) ? Number(v) : null;
    const fromLat = num(ev.from_lat), fromLon = num(ev.from_lon);
    const toLat = num(ev.to_lat), toLon = num(ev.to_lon);
    const cog = num(ev.cog_before_deg), sog = num(ev.sog_before_kn);
    const implied = num(ev.implied_avg_kn);
    // New evidence carries the exact detector values. Older incidents only have
    // the inputs, so derive the same deltas from the observed endpoints.
    const recordedCourse = num(ev.required_course_delta_deg);
    const recordedSpeed = num(ev.required_speed_delta_kn);
    const course = recordedCourse !== null ? recordedCourse :
      (fromLat !== null && fromLon !== null && toLat !== null &&
        toLon !== null && cog !== null
        ? wrap180(bearingDeg(fromLat, fromLon, toLat, toLon) - cog)
        : null);
    const speed = recordedSpeed !== null ? recordedSpeed :
      (implied !== null && sog !== null ? implied - sog : null);
    return { course, speed, sog, implied };
  }

  // The compact metadata line under each incident card. Collision findings do
  // not carry the teleport distance/implied-speed fields, so they get their own
  // kinematics: speed at the close approach and the observed deltas.
  function incidentEvidenceLine(a) {
    const ev = a.evidence || {};
    const when = `${fmtTime(a.started_at)} → ${fmtTime(a.ended_at)}`;
    const signed = (v, digits) => v === null ? "—" :
      `${v > 0 ? "+" : ""}${v.toFixed(digits)}`;
    const gapSeconds = Number(ev.gap_s);
    const gap = Number.isFinite(gapSeconds) ? fmtNum(gapSeconds / 60, 0) : "—";
    if (a.code === "SUSPECTED_COLLISION") {
      return `${when} · CPA ${fmtNum(ev.cpa_m, 0)} m · ` +
        `SOG at event ${fmtNum(ev.pre_sog_kn, 1)} kn · ` +
        `Δspeed ${fmtNum(ev.speed_change_kn, 1)} kn · ` +
        `Δcourse ${fmtNum(ev.course_change_deg, 0)}° · ` +
        `Δslip ${fmtNum(ev.sideslip_change_deg, 0)}° · ${h(a.detector_version)}`;
    }
    if (ev.teleport_from_gap === true) {
      const d = gapDeltas(ev);
      return `${when} · gap ${gap} min · ` +
        `Δcourse ${signed(d.course, 0)}° · ` +
        `Δspeed ${signed(d.speed, 1)} kn (${fmtNum(d.sog, 1)}→${fmtNum(d.implied, 1)} kn) · ` +
        `${fmtNum(d.implied, 0)} kn → teleport · ${h(a.detector_version)}`;
    }
    if (DARK_GAP_CODES.has(a.code)) {
      const d = gapDeltas(ev);
      if (a.code === "GAP_AT_BERTH") {
        return `${when} · gap ${gap} min · alongside · ${h(a.detector_version)}`;
      }
      return `${when} · gap ${gap} min · ` +
        `Δcourse ${signed(d.course, 0)}° · ` +
        `Δspeed ${signed(d.speed, 1)} kn (${fmtNum(d.sog, 1)}→${fmtNum(d.implied, 1)} kn) · ` +
        `${fmtNum(ev.projection_error_km, 1)} km off projection · ${h(a.detector_version)}`;
    }
    return `${when} · ${fmtNum(ev.distance_m, 0)} m in ${fmtNum(ev.dt_s, 0)} s · ` +
      `${fmtNum(ev.implied_speed_kn, 0)} kn · ${h(a.detector_version)}`;
  }

  function applyReviewState(a) {
    a.reviewed = reviewedIncidents.has(a.incident_key);
    return a;
  }

  // The API is read-only, so every review flag shown in the UI is derived from
  // the browser's saved decisions rather than from stored anomaly metadata.
  function applyReviewStateToFlags(data) {
    for (const item of data.items || []) {
      for (const a of [...(item.anomalies || []), ...(item.incidents || [])]) applyReviewState(a);
      const incidents = item.incidents || item.anomalies || [];
      item.reviewed = incidents.length > 0 && incidents.every((a) => a.reviewed);
    }
    return data;
  }

  function filteredVessels() {
    const f = state.filters;
    const query = f.query.trim().toLowerCase();
    const flagged = flaggedMMSIs();
    return state.vessels.filter((v) => {
      if (query && !`${v.name || ""} ${v.mmsi}`.toLowerCase().includes(query)) return false;
      if (f.flag && v.flag !== f.flag) return false;
      if (f.types.length && !f.types.includes(v.ship_type_group || "unknown")) return false;
      if (f.minSog !== null && !(v.sog_kn >= f.minSog)) return false;
      if (f.maxAgeMin !== null &&
          !(Number.isFinite(v.stale_s) && v.stale_s <= f.maxAgeMin * 60)) return false;
      if (f.flaggedOnly && !flagged.has(v.mmsi)) return false;
      return true;
    });
  }

  // The flag list shares the text/flag/type filters. Speed and staleness do not
  // apply because a historic flag is deliberately kept with its old fix.
  function filteredFlagged() {
    const f = state.filters;
    const query = f.query.trim().toLowerCase();
    return state.flagged.filter((item) => {
      if (query && !`${item.name || ""} ${item.mmsi}`.toLowerCase().includes(query)) return false;
      if (f.flag && item.flag !== f.flag) return false;
      if (f.types.length && !f.types.includes(item.ship_type?.group || "unknown")) return false;
      return true;
    });
  }

  function fillFilterOptions(select, options, current) {
    select.replaceChildren();
    const all = document.createElement("option");
    all.value = "";
    all.textContent = select === el.filterFlag ? "All flags" : "All types";
    select.append(all);
    for (const [value, label] of options) {
      const option = document.createElement("option");
      option.value = value;
      option.textContent = label;
      select.append(option);
    }
    select.value = options.some(([value]) => value === current) ? current : "";
  }

  function fillTypeOptions(labels) {
    el.filterTypeList.replaceChildren();
    const known = new Set(SHIP_TYPES.map(([value]) => value));
    const entries = SHIP_TYPES.map(([value, fallback]) => [value, labels.get(value) || fallback]);
    for (const [value, label] of labels) {
      if (!known.has(value)) entries.push([value, label || value]);
    }
    for (const [value, label] of entries) {
      const row = document.createElement("label");
      row.className = "type-option";
      const box = document.createElement("input");
      box.type = "checkbox";
      box.value = value;
      box.checked = state.filters.types.includes(value);
      const icon = document.createElement("span");
      icon.className = `type-icon ${known.has(value) ? value : "other"}`;
      const text = document.createElement("span");
      text.textContent = label;
      row.append(box, icon, text);
      el.filterTypeList.append(row);
    }
  }

  function refreshFilterOptions() {
    const flags = new Set();
    const types = new Map();
    for (const v of state.vessels) {
      if (v.flag) flags.add(v.flag);
      const group = v.ship_type_group || "unknown";
      if (!types.has(group)) types.set(group, v.ship_type_label || group);
    }
    for (const item of state.flagged) {
      if (item.flag) flags.add(item.flag);
      if (item.ship_type && !types.has(item.ship_type.group || "unknown")) {
        types.set(item.ship_type.group || "unknown", item.ship_type.label || "Unknown");
      }
    }
    fillFilterOptions(el.filterFlag, [...flags].sort().map((v) => [v, v]), state.filters.flag);
    fillTypeOptions(types);
    if (el.filterFlag.value !== state.filters.flag) state.filters.flag = el.filterFlag.value;
  }

  function renderVessels() {
    el.vessels.replaceChildren();
    const vessels = filteredVessels();
    for (const v of vessels) {
      const { x, y } = project(v.lon, v.lat);
      const stale = v.stale_s > STALE_SECONDS;
      const group = v.ship_type_group || "unknown";
      const xy = x.toFixed(coordDigits());
      const yy = y.toFixed(coordDigits());
      const marker = svg("g", {
        "data-bbox": `${xy},${yy},${xy},${yy}`,
        // Ship markers are 1.5x the original size so they are easier to click.
        style: `transform: translate(${xy}px, ${yy}px) rotate(${(v.cog_deg ?? 0).toFixed(0)}deg) scale(calc(var(--marker-scale) * 1.5))`,
        class: `vessel-marker ${group}${stale ? " stale" : ""}${v.mmsi === state.selected ? " active" : ""}`,
      });
      marker.append(svg("path", { d: "M0,-7 L4,6 L0,3 L-4,6 Z", class: "vessel-shape" }));
      marker.append(svg("title", {}, `${v.flag_emoji || "🏳"} ${v.name || "Unknown"} (${v.mmsi}) · ${v.ship_type_label} · ${fmtNum(v.sog_kn)} kn`));
      marker.addEventListener("click", (event) => {
        event.stopPropagation();
        if (ignoreClick) return;
        if (v.mmsi === state.selected && state.track.length) fitTrack();
        else selectVessel(v.mmsi);
      });
      el.vessels.append(marker);
    }
    renderVesselList(vessels);
    cullOverlays();
  }

  // The sidebar list is separate from the marker layer so a zoom (which only
  // changes marker sizes) never has to rebuild hundreds of list rows. The list
  // search is deliberately local to the list; map markers follow the Filters
  // menu query instead.
  function renderVesselList(vessels = filteredVessels()) {
    const query = state.filters.vesselQuery.trim().toLowerCase();
    const shown = query
      ? vessels.filter((v) => `${v.name || ""} ${v.mmsi}`.toLowerCase().includes(query))
      : vessels;
    el.vesselCount.textContent = String(shown.length);
    el.vesselCount.title = query
      ? `${shown.length} of ${vessels.length} vessels in the list`
      : `${vessels.length} of ${state.vessels.length} vessels shown`;
    el.vesselList.innerHTML = shown.length
      ? ""
      : query
        ? `<li>No vessels match the vessel search.</li>`
        : `<li>No vessels match the current filters. Run <code>go run ./cmd/ais-scope ingest</code> or reset filters.</li>`;

    for (const v of shown) {
      const li = document.createElement("li");
      li.tabIndex = 0;
      li.className = v.mmsi === state.selected ? "selected" : "";
      li.innerHTML =
        `<span class="sog">${fmtNum(v.sog_kn)} kn</span>` +
        `<span class="flag">${h(v.flag_emoji)}</span> ` +
        `<strong>${h(v.name || "(unnamed)")}</strong> ` +
        `<span class="mmsi">${h(v.mmsi)} · ${h(v.country_name || v.flag)}</span><br>` +
        `<span class="type">${h(v.ship_type_label)}</span>`;
      const choose = () => {
        if (v.mmsi === state.selected && state.track.length) fitTrack();
        else selectVessel(v.mmsi);
      };
      li.addEventListener("click", choose);
      li.addEventListener("keydown", (event) => {
        if (event.key === "Enter" || event.key === " ") {
          event.preventDefault();
          choose();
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

  // Gap deviations and unobserved gaps get purple dashed segments, teleports
  // yellow dashed ones. Everything else keeps the solid orange segment that
  // marks the exact flagged fix. Review state is handled by the parent group;
  // selected-flag lets CSS restyle the selected vessel's evidence as dashed
  // selected-track cyan.
  function evidenceSegmentClass(anomaly, selected = false) {
    const base = GAP_DASH_CODES.has(anomaly?.code)
      ? "gap-segment"
      : anomaly?.code === "TELEPORT" ? "teleport-segment" : "flag-segment";
    return selected ? `${base} selected-flag` : base;
  }

  function renderFlagged() {
    el.flagged.replaceChildren();
    for (const item of filteredFlagged()) {
      const selected = item.mmsi === state.selected;
      // Draw only the parts of the track close to an incident. Distant incidents
      // produce separate runs; joining them would draw a straight line across
      // hours of unshown movement.
      const segments = incidentTrackSegments(item);
      if (segments.length) {
        const viewSegments = segments.map((seg) => seg.map((p) =>
          project(Number(p[0]), Number(p[1]))));
        const pathOf = (pts) => "M" + pts.map((q) =>
          `${q.x.toFixed(coordDigits())},${q.y.toFixed(coordDigits())}`).join("L");
        const d = viewSegments.map(pathOf).join(" ");
        // Flagged tracks opt out of non-scaling-stroke; their CSS stroke and
        // dash lengths are multiplied by --marker-scale instead. A fixed dash
        // pattern combined with that vector effect made the browser lay out
        // more and more dashes the further the viewBox was zoomed in. cullOverlays()
        // replaces this full path with just its visible segments when zoomed in.
        const line = svg("path", {
          d, class: `flagged-track${item.reviewed ? " reviewed" : ""}${selected ? " selected-flag" : ""}`,
          "data-bbox": overlayBBox(segments.flat()),
          "data-mmsi": item.mmsi,
        });
        line._flagKind = "track";
        line._flagColor = flagColor(item.reviewed, "track");
        line._flagPoints = viewSegments;
        line._flagFullPath = d;
        line._flagOpacity = item.reviewed ? 0.45 : 0.7;
        line.append(svg("title", {},
          `${item.flag_emoji} ${item.name || item.mmsi} — ${incidentsOf(item).length} incident(s)` +
          ` · track shown ±1 h around incidents` +
          (item.reviewed ? " · reviewed" : " · pending review")));
        line.addEventListener("click", (event) => {
          event.stopPropagation();
          if (ignoreClick) return;
          if (item.mmsi === state.selected && state.track.length) fitTrack();
          else selectVessel(item.mmsi);
        });
        el.flagged.append(line);
      }
      for (const anomaly of item.anomalies || []) {
        const pts = anomalyPoints(anomaly);
        if (!pts) continue;
        const group = svg("g", {
          class: `flag-event${anomaly.reviewed ? " reviewed" : ""}${selected ? " selected-flag" : ""}`,
          "data-bbox": overlayBBox([pts.from, pts.to]),
          "data-mmsi": item.mmsi,
        });
        group._flagKind = "event";
        group._flagColor = flagColor(anomaly.reviewed, "event");
        group.append(svg("line", {
          x1: pts.from.x, y1: pts.from.y, x2: pts.to.x, y2: pts.to.y,
          class: evidenceSegmentClass(anomaly),
        }));
        // Orange trigger spot: same on-screen size as the green start-of-track
        // dot, so it marks a precise fix instead of scaling with severity.
        group.append(svg("circle", {
          cx: pts.to.x, cy: pts.to.y, class: "flag-point",
        }));
        group.append(svg("title", {},
          `${anomaly.code} · ${anomaly.summary} · severity ${anomaly.severity} · MMSI ${item.mmsi}` +
          (anomaly.related_name ? ` · other vessel ${anomaly.related_name}` : "")));
        group.addEventListener("click", async (event) => {
          event.stopPropagation();
          if (ignoreClick) return;
          const detail = await selectVessel(item.mmsi, false);
          if (!detail) return;
          state.highlighted = { ...anomaly, mmsi: item.mmsi };
          renderTrack();
          focusIncident(anomaly);
        });
        el.flagged.append(group);
      }
    }
    renderTrackHits();
    cullOverlays();
  }

  // Selecting a vessel only toggles classes on the flagged layer. Rebuilding
  // it would recreate every incident window path and hit stroke on each click.
  function updateFlaggedSelection() {
    const selected = state.selected === null ? null : String(state.selected);
    for (const node of el.flagged.children) {
      node.classList.toggle("selected-flag",
        selected !== null && node.getAttribute("data-mmsi") === selected);
    }
  }

  function setActiveTab(tab) {
    state.activeTab = tab;
    const panels = [
      [tab === "vessels", el.tabVessels, el.panelVessels],
      [tab === "flagged", el.tabFlagged, el.panelFlagged],
      [tab === "flagged-low", el.tabFlaggedLow, el.panelFlaggedLow],
      [tab === "thresholds", el.tabThresholds, el.panelThresholds],
    ];
    for (const [active, button, panel] of panels) {
      button.setAttribute("aria-selected", String(active));
      button.tabIndex = active ? 0 : -1;
      panel.hidden = !active;
    }
  }

  // A track with any high-priority incident belongs in the high tab; the lower
  // tab keeps tracks whose incidents are all low priority. That way each vessel
  // appears once, under its most important finding. Each panel has its own event
  // type dropdown so a reviewer can narrow the two lists independently.
  function renderFlaggedList() {
    const visible = filteredFlagged();
    const groups = {
      flagged: visible.filter((item) => incidentsOf(item).some(isHighPriorityIncident)),
      "flagged-low": visible.filter((item) => !incidentsOf(item).some(isHighPriorityIncident)),
    };
    state.filters.eventType = fillEventTypeOptions(
      el.flaggedType, incidentCodes(groups.flagged), state.filters.eventType);
    state.filters.eventTypeLow = fillEventTypeOptions(
      el.flaggedTypeLow, incidentCodes(groups["flagged-low"]), state.filters.eventTypeLow);
    const shown = {
      flagged: groups.flagged.filter((item) => hasIncidentCode(item, state.filters.eventType)),
      "flagged-low": groups["flagged-low"].filter((item) => hasIncidentCode(item, state.filters.eventTypeLow)),
    };
    for (const [tab, countEl] of [["flagged", el.flaggedCount], ["flagged-low", el.flaggedCountLow]]) {
      const pending = shown[tab].filter((item) => !item.reviewed).length;
      countEl.textContent = String(pending);
      countEl.parentElement.classList.toggle("empty", pending === 0);
    }
    renderFlaggedPanel(el.flaggedList, shown.flagged, "high");
    renderFlaggedPanel(el.flaggedListLow, shown["flagged-low"], "lower");
  }

  function renderFlaggedPanel(list, items, priority) {
    list.replaceChildren();
    if (!items.length) {
      const empty = document.createElement("li");
      empty.textContent = state.flagged.length
        ? `No ${priority}-priority flagged tracks match the current filters.`
        : "No flagged tracks in the stored window.";
      list.append(empty);
      return;
    }
    const ordered = [...items].sort((a, b) => Number(a.reviewed) - Number(b.reviewed));
    for (const item of ordered) {
      const flags = sortedIncidents(incidentsOf(item));
      const latest = flags[0];
      const li = document.createElement("li");
      li.tabIndex = 0;
      li.className = `${item.reviewed ? "reviewed" : "pending"}${item.mmsi === state.selected ? " selected" : ""}`;
      li.innerHTML =
        `<span class="severity">sev ${h(item.max_severity ?? "—")}</span> · ` +
        (item.reviewed
          ? `<span class="reviewed-label">✓ reviewed</span>`
          : `<span class="severity">pending review</span>`) + `<br>` +
        `<span class="flag">${h(item.flag_emoji)}</span> ` +
        `<strong>${h(item.name || "(unnamed)")}</strong><br>` +
        `<span class="mmsi">${h(item.mmsi)} · ${h(item.country_name || item.flag)}</span><br>` +
        `<span class="flags">${flags.length} incident(s) · latest ` +
        `<span class="incident-type">${h(latest?.code || "—")}</span> · ` +
        `${h(fmtTime(latest?.ended_at || latest?.started_at))}</span>`;
      const choose = () => {
        if (item.mmsi === state.selected && state.track.length) {
          if (latest) {
            state.highlighted = { ...latest, mmsi: item.mmsi };
            renderTrack();
            focusIncident(latest);
          } else {
            fitTrack();
          }
          return;
        }
        selectFlagged(item, latest).catch((err) => console.warn("flagged track selection failed", err));
      };
      li.addEventListener("click", choose);
      li.addEventListener("keydown", (event) => {
        if (event.key === "Enter" || event.key === " ") {
          event.preventDefault();
          choose();
        }
      });
      list.append(li);
    }
  }

  function markReviewed(mmsi) {
    const keys = new Set();
    const collect = (a) => {
      if (a && a.incident_key) keys.add(a.incident_key);
    };
    state.anomalies.filter((a) => a.mmsi === mmsi).forEach(collect);
    for (const item of state.flagged) {
      if (item.mmsi !== mmsi) continue;
      (item.incidents || []).forEach(collect);
      (item.anomalies || []).forEach(collect);
    }
    if (!keys.size) return;
    for (const key of keys) reviewedIncidents.add(key);
    saveReviewedIncidents();
    refreshData(true).catch((err) => console.warn("review refresh failed", err));
  }

  el.dismissIncidents.addEventListener("click", () => {
    if (state.selected === null) return;
    markReviewed(state.selected).catch((err) => console.warn("dismiss failed", err));
  });

  async function selectFlagged(item, anomaly) {
    const detail = await selectVessel(item.mmsi, false);
    if (!detail) return;
    const flag = anomaly || (item.incidents || item.anomalies || [])[0];
    if (flag) {
      state.highlighted = { ...flag, mmsi: item.mmsi };
      renderTrack();
      focusIncident(flag);
    } else {
      fitTrack();
    }
  }

  // Reload the selected vessel's detail without changing the view or clearing a
  // highlighted incident; used by periodic live refreshes.
  async function loadSelection(mmsi, token = selectionToken) {
    const [detail, track, anomalies] = await Promise.all([
      apiOnce(`/api/v1/vessels/${mmsi}`),
      apiOnce(`/api/v1/vessels/${mmsi}/track?limit=5000`),
      apiOnce("/api/v1/anomalies?limit=500"),
    ]);
    if (token !== selectionToken || state.selected !== mmsi) return null;
    const relevant = (anomalies.items || []).filter((a) => a.mmsi === mmsi).map(applyReviewState);
    await withMapStatus("Rendering track…", () => {
      renderDetail(detail.vessel, detail.fix, track, relevant);
    });
    return detail;
  }

  // Centre and zoom on the selected vessel exactly as first selecting it does.
  function focusSelectedVessel() {
    if (state.selected === null) return;
    if (state.track.length) fitTrack();
    else if (state.detail.fix) {
      focusOn(state.detail.fix.lat, state.detail.fix.lon, Math.min(0.5, state.view.w / W));
    }
  }

  async function selectVessel(mmsi, focus = true) {
    const token = ++selectionToken;
    state.selected = mmsi;
    state.selectedPoint = null;
    state.highlighted = null;
    saveState();
    renderVessels();
    updateFlaggedSelection();
    renderFlaggedList();
    try {
      const detail = await loadSelection(mmsi, token);
      if (!detail || token !== selectionToken || state.selected !== mmsi) return null;
      // A selected track is always centred and fitted unless the view is
      // already closer, in which case fitTrack keeps the zoom. Clicking it
      // again has the same effect after the track has been loaded here.
      if (focus) focusSelectedVessel();
      return detail;
    } catch (err) {
      if (token !== selectionToken) return null;
      el.detail.hidden = false;
      state.selectedPoint = null;
      el.pointControls.hidden = true;
      el.pastWarning.hidden = true;
      el.detailFields.innerHTML = `<dl><dt>Error</dt><dd>${h(err.message)}</dd></dl>`;
      return null;
    }
  }

  let lastDetailMMSI = null;

  function ageMinutes(value) {
    const ts = typeof value === "number" ? value : Date.parse(value);
    if (!Number.isFinite(ts)) return null;
    const ref = playheadMs();
    const minutes = (ref - ts) / 60000;
    return Math.max(0, minutes);
  }

  function fmtAge(value) {
    const minutes = ageMinutes(value);
    return minutes === null ? "—" : `${fmtNum(minutes, 0)} min`;
  }

  // Age colouring uses the same thresholds for live and historical fixes:
  // past 30 minutes warns, past 60 minutes is dangerously stale.
  function ageClass(value) {
    const minutes = ageMinutes(value);
    if (minutes === null) return "";
    return minutes > 60 ? "age-danger" : minutes > 30 ? "age-warning" : "";
  }

  function selectedPoint() {
    return state.selectedPoint === null ? null : state.track[state.selectedPoint] || null;
  }

  function positionFields() {
    const point = selectedPoint();
    if (point) {
      const ts = Number(point[2]);
      return [
        ["Speed / course", `${fmtNum(point[3])} kn / ${fmtNum(point[4])}°`],
        ["Coordinates", `${fmtNum(Number(point[1]), 5)}, ${fmtNum(Number(point[0]), 5)}`],
        ["Time", fmtTime(ts)],
        ["Position age", fmtAge(ts), ageClass(ts)],
        ["Track point", `${state.selectedPoint + 1} of ${state.track.length}`],
      ];
    }
    const fix = state.detail.fix;
    return [
      ["Speed / course", `${fmtNum(fix?.sog_kn)} kn / ${fmtNum(fix?.cog_deg)}°`],
      ["Coordinates", fix ? `${fmtNum(fix.lat, 5)}, ${fmtNum(fix.lon, 5)}` : "—"],
      ["Time", fmtTime(fix?.event_ts)],
      ["Position age", fmtAge(fix?.event_ts), ageClass(fix?.event_ts)],
    ];
  }

  function renderDetailFields() {
    const vessel = state.detail.vessel;
    if (!vessel) return;
    const historical = selectedPoint() !== null;
    const groups = [
      ["Identity", [
        ["Name", vessel.name || "(unnamed)"],
        ["Flag", `${vessel.flag_emoji || "🏳"} ${vessel.country_name || vessel.flag || "Unknown"}`],
        ["MMSI", vessel.mmsi],
        ["IMO", vessel.imo ?? "—"],
        ["Callsign", vessel.call_sign || "—"],
      ]],
      [historical ? "Historical position report" : "Latest position report", positionFields()],
      ["Vessel", [
        ["Ship type", `${vessel.ship_type_label} (${vessel.ship_type ?? "—"})`],
        ["Length / beam (m)", `${fmtNum(vessel.length_m)} / ${fmtNum(vessel.beam_m)}`],
        ["Draught (m)", fmtNum(vessel.draught_m)],
      ]],
      ["Voyage", [
        ["Destination", vessel.destination || "—"],
        ["Track points", state.track.length],
      ]],
    ];
    el.detailFields.innerHTML = groups
      .map(([title, fields]) =>
        `<section class="detail-group"><h3>${h(title)}</h3><dl>` +
        fields.map(([k, v, cls]) =>
          `<dt>${h(k)}</dt><dd${cls ? ` class="${h(cls)}"` : ""}>${h(v)}</dd>`).join("") +
        `</dl></section>`)
      .join("");
    el.pastWarning.hidden = !historical;
    const hasTrack = state.track.length > 1;
    el.pointControls.hidden = !hasTrack;
    el.pointLatest.hidden = !historical;
    el.pointPrev.disabled = !hasTrack || (historical && state.selectedPoint === 0);
    el.pointNext.disabled = !historical;
    fitDetailColumns();
  }

  // The right-hand detail column is only useful while its value cells can show
  // at least 14 characters. Measure against a 14ch probe so the decision follows
  // the actual sidebar width and font (a landscape tablet is the common case).
  function fitDetailColumns() {
    if (el.detail.hidden) return;
    const groups = el.detailFields.querySelectorAll(".detail-group");
    // With two rows and column-first flow, groups 2 and 3 are the right column.
    if (groups.length < 4) return;
    el.detailFields.classList.remove("single-column");
    const probe = document.createElement("span");
    probe.style.cssText = "position:absolute;visibility:hidden;width:14ch;white-space:nowrap;pointer-events:none";
    groups[2].append(probe);
    const needed = probe.getBoundingClientRect().width;
    probe.remove();
    const valueWidths = [...groups].slice(2).flatMap((group) =>
      [...group.querySelectorAll("dd")].map((dd) => dd.clientWidth));
    el.detailFields.classList.toggle(
      "single-column", valueWidths.length > 0 && Math.min(...valueWidths) < needed);
  }

  function renderDetail(vessel, fix, track, anomalies) {
    state.track = track.points || [];
    if (state.selectedPoint !== null &&
        (state.selectedPoint < 0 || state.selectedPoint >= state.track.length - 1)) {
      state.selectedPoint = null;
    }
    state.anomalies = anomalies;
    state.detail = { vessel, fix, anomalies };
    el.detail.hidden = false;
    // Bring the detail panel into view when the selection changes, but leave
    // the sidebar scroll alone on refreshes of the same ship. A new vessel
    // starts with its incident list collapsed again.
    if (lastDetailMMSI !== vessel.mmsi) {
      lastDetailMMSI = vessel.mmsi;
      state.incidentsExpanded = false;
      el.detail.scrollIntoView({ behavior: "smooth", block: "start" });
    }
    renderDetailFields();

    // Every flagged point is drawn on the track, but the review list shows
    // only the first flag of each incident.
    renderIncidents(anomalies);
    renderTrack();
  }

  function renderIncidents(anomalies) {
    const incidents = sortedIncidents(anomalies);
    el.dismissIncidents.hidden = !incidents.some((a) => !a.reviewed);
    renderIncidentList(el.anomalyList, incidents);
  }

  function renderIncidentList(list, incidents) {
    list.replaceChildren();
    const shown = state.incidentsExpanded ? incidents : incidents.slice(0, INCIDENT_PREVIEW);
    if (!incidents.length) {
      const empty = document.createElement("li");
      empty.textContent = "No incidents for this vessel in the stored window.";
      list.append(empty);
    }
    for (const a of shown) {
      const li = document.createElement("li");
      li.tabIndex = 0;
      if (a.reviewed) li.className = "reviewed";
      const relatedMMSI = Number(a.related_mmsi) || 0;
      const other = relatedMMSI
        ? (a.related_name ? `${a.related_name} (MMSI ${relatedMMSI})` : `MMSI ${relatedMMSI}`)
        : "";
      li.innerHTML =
        `<span class="code">${h(a.code)}</span> · severity ${h(a.severity)} · confidence ${h(a.confidence)}` +
        (a.reviewed ? ` · <span class="reviewed-label">✓ reviewed</span>` : ` · <span class="severity">pending</span>`) + `<br>` +
        `${h(a.summary)}<br>` +
        (other
          ? `<button type="button" class="related-vessel" data-mmsi="${h(String(relatedMMSI))}">Other vessel: ${h(other)}</button><br>`
          : "") +
        `<span class="evidence">${incidentEvidenceLine(a)}</span>`;
      const relatedButton = li.querySelector("button.related-vessel");
      if (relatedButton) {
        relatedButton.addEventListener("click", (event) => {
          event.preventDefault();
          event.stopPropagation();
          seekToIncident(a);
          selectVessel(relatedMMSI).catch((err) =>
            console.warn("related vessel selection failed", err));
        });
        relatedButton.addEventListener("keydown", (event) => {
          if (event.key === "Enter" || event.key === " ") event.stopPropagation();
        });
      }
      const focus = () => {
        state.highlighted = a;
        renderTrack();
        focusIncident(a);
      };
      li.addEventListener("click", focus);
      li.addEventListener("keydown", (event) => {
        if (event.key === "Enter" || event.key === " ") {
          event.preventDefault();
          focus();
        }
      });
      list.append(li);
    }
    el.expandIncidents.hidden = incidents.length <= INCIDENT_PREVIEW;
    if (!el.expandIncidents.hidden) {
      el.expandIncidents.textContent = state.incidentsExpanded
        ? `Show ${INCIDENT_PREVIEW} newest`
        : `Show all ${incidents.length} incidents`;
      el.expandIncidents.setAttribute("aria-expanded", String(state.incidentsExpanded));
    }
  }

  // The newest fix is represented by null so a live refresh can keep an older
  // point selected without it silently becoming the newest one.
  function selectTrackPoint(index) {
    const last = state.track.length - 1;
    if (last < 0 || !Number.isInteger(index) || index < 0 || index > last) return;
    state.selectedPoint = index === last ? null : index;
    renderDetailFields();
    renderTrack();
  }

  function stepTrackPoint(delta) {
    const last = state.track.length - 1;
    if (last < 1) return;
    const current = state.selectedPoint === null ? last : state.selectedPoint;
    selectTrackPoint(Math.min(last, Math.max(0, current + delta)));
  }

  function showLatestPoint() {
    if (state.selectedPoint === null) return;
    state.selectedPoint = null;
    renderDetailFields();
    renderTrack();
  }

  // Clear the vessel, highlighted incident and selected track point together.
  // Empty-map clicks and Escape both land here.
  function deselect() {
    if (state.selected === null && state.highlighted === null && el.detail.hidden) return;
    selectionToken += 1;
    state.selected = null;
    state.selectedPoint = null;
    state.highlighted = null;
    state.track = [];
    state.anomalies = [];
    state.detail = { vessel: null, fix: null, anomalies: [] };
    state.incidentsExpanded = false;
    lastDetailMMSI = null;
    el.detail.hidden = true;
    el.detailFields.replaceChildren();
    el.pointControls.hidden = true;
    el.pastWarning.hidden = true;
    el.anomalyList.replaceChildren();
    el.expandIncidents.hidden = true;
    el.dismissIncidents.hidden = true;
    saveState();
    renderVessels();
    updateFlaggedSelection();
    renderFlaggedList();
    renderTrack();
  }

  function selectedTrackStale() {
    const vessel = state.vessels.find((v) => v.mmsi === state.selected);
    if (vessel && Number.isFinite(vessel.stale_s)) return vessel.stale_s > STALE_SECONDS;
    const last = state.track[state.track.length - 1];
    const ts = last ? Number(last[2]) : NaN;
    const ref = playheadMs();
    return Number.isFinite(ts) && (ref - ts) / 1000 > STALE_SECONDS;
  }

  function renderTrack() {
    el.tracks.replaceChildren();
    const staleClass = selectedTrackStale() ? " stale" : "";
    if (state.track.length > 1) {
      const firstPoint = project(Number(state.track[0][0]), Number(state.track[0][1]));
      el.tracks.append(svg("circle", {
        cx: firstPoint.x, cy: firstPoint.y, class: `track-start${staleClass}`,
      }));
    }

    if (state.track.length) {
      const last = state.track[state.track.length - 1];
      const p = project(Number(last[0]), Number(last[1]));
      // Local coordinates inside a translated + inverse-scaled group keep the
      // ring, crosshair and label the same size at every zoom level.
      const group = svg("g", {
        class: "current-position",
        style: `transform: translate(${p.x.toFixed(coordDigits())}px, ${p.y.toFixed(coordDigits())}px) scale(var(--marker-scale))`,
      });
      group.append(svg("circle", { cx: 0, cy: 0, r: 10, class: "current-ring" }));
      group.append(svg("circle", { cx: 0, cy: 0, r: 6, class: "current-dot" }));
      group.append(svg("line", { x1: -18, y1: 0, x2: -12, y2: 0, class: "current-cross" }));
      group.append(svg("line", { x1: 12, y1: 0, x2: 18, y2: 0, class: "current-cross" }));
      group.append(svg("text", { x: 16, y: -12, class: "current-label" }, `MMSI ${state.selected}`));
      group.addEventListener("click", (event) => {
        event.stopPropagation();
        if (!ignoreClick) showLatestPoint();
      });
      el.tracks.append(group);
    }

    const ev = state.highlighted?.evidence;
    if (ev && Number.isFinite(Number(ev.from_lat)) && Number.isFinite(Number(ev.from_lon)) &&
        Number.isFinite(Number(ev.to_lat)) && Number.isFinite(Number(ev.to_lon))) {
      const a = project(Number(ev.from_lon), Number(ev.from_lat));
      const b = project(Number(ev.to_lon), Number(ev.to_lat));
      el.tracks.append(svg("line", {
        x1: a.x, y1: a.y, x2: b.x, y2: b.y,
        class: evidenceSegmentClass(state.highlighted, true),
      }));
    }
    renderTrackPoints();
    renderTriggerSpot();
    renderTrackHits();
    drawTrackCanvas();
  }

  // Mark the exact fix that triggered the highlighted incident. It is drawn
  // after the clickable track dots so the orange spot stays visible on top.
  function renderTriggerSpot() {
    const ev = state.highlighted?.evidence;
    if (!ev || !Number.isFinite(Number(ev.to_lat)) || !Number.isFinite(Number(ev.to_lon))) return;
    const p = project(Number(ev.to_lon), Number(ev.to_lat));
    const spot = svg("circle", {
      cx: p.x.toFixed(coordDigits()), cy: p.y.toFixed(coordDigits()),
      class: "flag-point trigger-spot selected-flag",
    });
    spot.append(svg("title", {}, `Flagged location · ${state.highlighted.code}`));
    el.trackPoints.append(spot);
  }

  // Small clickable dots for every fix in the selected track. They sit above
  // the invisible track hit strokes, so clicking a dot selects that fix instead
  // of just fitting the map to the track.
  function renderTrackPoints() {
    el.trackPoints.replaceChildren();
    if (state.selected === null || state.track.length < 2) return;
    const last = state.track.length - 1;
    const current = state.selectedPoint === null ? last : state.selectedPoint;
    state.track.forEach((point, index) => {
      const lon = Number(point[0]);
      const lat = Number(point[1]);
      if (!Number.isFinite(lon) || !Number.isFinite(lat)) return;
      const p = project(lon, lat);
      const radius = index === last ? 5 : index === current ? 4.2 : 3.2;
      const circle = svg("circle", {
        cx: p.x.toFixed(coordDigits()), cy: p.y.toFixed(coordDigits()),
        "data-index": index,
        style: `--point-r: ${radius}px`,
        class: `track-point${index === current ? " selected" : ""}${index === last ? " latest" : ""}`,
      });
      if (state.track.length <= 200) {
        circle.append(svg("title", {},
          `${fmtTime(Number(point[2]), false)} · ${fmtNum(point[3])} kn · click for details`));
      }
      el.trackPoints.append(circle);
    });
  }

  function trackHit(points, label, onClick, kind = "") {
    const hitPoints = points.map((p) => {
      const q = project(Number(p[0]), Number(p[1]));
      return `${q.x.toFixed(coordDigits())},${q.y.toFixed(coordDigits())}`;
    }).join(" ");
    const line = svg("polyline", {
      points: hitPoints, class: "track-hit", "data-bbox": overlayBBox(points),
      "data-hit": kind,
    });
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
  // They are expensive to build (thousands of points), so keep them across
  // track-point steps and only rebuild when the flagged set or filters change.
  let flaggedHitKey = null;
  function renderTrackHits() {
    for (const node of Array.from(el.trackHits.children)) {
      if (node.getAttribute("data-hit") === "selected") node.remove();
    }
    const items = filteredFlagged().filter((item) => item.points && item.points.length >= 2);
    // Include the incident windows in the cache key: the drawn track (and so
    // its hit area) changes when the underlying incidents change.
    const key = items.map((item) =>
      `${item.mmsi}:${item.reviewed ? 1 : 0}:` +
      incidentTrackWindows(item).map(([from, to]) => `${from}-${to}`).join(",")).join("|");
    if (key !== flaggedHitKey) {
      flaggedHitKey = key;
      el.trackHits.replaceChildren();
      for (const item of items) {
        const label = `${item.flag_emoji} ${item.name || item.mmsi} · select flagged track`;
        const onClick = () => item.mmsi === state.selected && state.track.length
          ? Promise.resolve(fitTrack())
          : selectFlagged(item);
        for (const seg of incidentTrackSegments(item)) {
          el.trackHits.append(trackHit(seg, label, onClick, "flagged"));
        }
      }
    }
    if (state.selected !== null && state.track.length > 1) {
      el.trackHits.prepend(trackHit(
        state.track,
        `Selected track · MMSI ${state.selected} · click to fit`,
        () => { fitTrack(); return Promise.resolve(); },
        "selected",
      ));
    }
    cullOverlays();
  }

  // --- interaction ----------------------------------------------------------
  let press = null;
  let drag = null;
  let ignoreClick = false;
  let suppressTimer = null;
  const DRAG_THRESHOLD = 4;
  // Every active pointer is tracked so a two-finger pinch can zoom around the
  // gesture midpoint instead of letting the browser handle the touch action.
  const pointers = new Map();
  let pinch = null;

  // Progressive rendering: while a gesture is active the heavy SVG marker
  // layers are hidden, the canvas shows cheap stand-in dots, and a plain pan
  // only translates the existing canvas bitmap. Full detail returns shortly
  // after the last input so the scene is complete once the view settles.
  let gestureTimer = null;
  let panningCanvas = false;
  function beginGesture() {
    clearTimeout(gestureTimer);
    if (!el.map.classList.contains("gesturing")) {
      // Build the stand-ins before hiding the SVG layers. getComputedStyle in
      // the builders would otherwise force a full restyle of every marker
      // under the newly changed .gesturing rule, which is the slow part of
      // entering the optimized render in dense views.
      gestureMarkers = buildGestureMarkers();
      drawTrackCanvas();
      el.map.classList.add("gesturing");
    }
  }
  function endGesture() {
    clearTimeout(gestureTimer);
    gestureTimer = setTimeout(() => {
      panningCanvas = false;
      // Decide what is visible while the layers are still hidden. Revealing
      // them first makes Chromium lay out thousands of nodes that culling is
      // about to hide again, which is especially costly at deep zoom.
      cullOverlays();
      gestureMarkers = null;
      el.map.classList.remove("gesturing");
      drawTrackCanvas();
    }, 120);
  }

  function pinchMetrics() {
    if (pointers.size < 2) return null;
    const [a, b] = pointers.values();
    return {
      dist: Math.hypot(a.x - b.x, a.y - b.y),
      x: (a.x + b.x) / 2,
      y: (a.y + b.y) / 2,
    };
  }

  el.map.addEventListener("pointerdown", (event) => {
    if (event.pointerType === "mouse" && event.button !== 0) return;
    // Do not enter the optimized render on pointerdown: hiding the marker
    // layers before pointerup changes the click target, so a plain click on a
    // ship never reaches its handler. Start it only when a drag or pinch
    // actually begins.
    mapGeometry(true);
    pointers.set(event.pointerId, { x: event.clientX, y: event.clientY });
    if (pointers.size === 1) {
      press = {
        id: event.pointerId,
        x: event.clientX, y: event.clientY,
        vx: state.view.x, vy: state.view.y,
      };
      return;
    }
    // A second pointer turns the gesture into a pinch. Clicks are suppressed
    // until every finger is up so the pinch cannot clear the selection.
    drag = null;
    panningCanvas = false;
    beginGesture();
    el.map.classList.remove("dragging");
    ignoreClick = true;
    clearTimeout(suppressTimer);
    for (const id of pointers.keys()) {
      if (!el.map.hasPointerCapture(id)) el.map.setPointerCapture(id);
    }
    pinch = pinchMetrics();
  });
  el.map.addEventListener("pointermove", (event) => {
    if (!pointers.has(event.pointerId)) return;
    pointers.set(event.pointerId, { x: event.clientX, y: event.clientY });

    if (pointers.size >= 2) {
      const next = pinchMetrics();
      if (!pinch || !next) {
        pinch = next;
        return;
      }
      if (pinch.dist > 0 && next.dist > 0) {
        // Fingers spreading zooms in; pinching together zooms out. Zoom about
        // the previous midpoint, then follow any movement of that midpoint.
        zoomAt(pinch.dist / next.dist, pinch.x, pinch.y);
        const scale = viewScale();
        state.view.x -= (next.x - pinch.x) / scale;
        state.view.y -= (next.y - pinch.y) / scale;
        applyView();
      }
      pinch = next;
      return;
    }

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
      beginGesture();
      panningCanvas = true;
    }
    const scale = viewScale();
    const oldX = state.view.x, oldY = state.view.y;
    state.view.x = drag.vx - (event.clientX - drag.x) / scale;
    state.view.y = drag.vy - (event.clientY - drag.y) / scale;
    applyView();
    // The bitmap was painted for the old view; move it with the content.
    shiftTrackCanvas((oldX - state.view.x) * scale, (oldY - state.view.y) * scale);
  });
  const endPress = (event) => {
    pointers.delete(event.pointerId);
    // Re-seed the gesture on the next move with whichever pointers remain.
    pinch = null;

    // A finger of a pinch remains: let it take over panning from its current
    // position and the current view. Keeping the original pointerdown values
    // would snap the map back to the pre-pinch view on its next move, whichever
    // of the two fingers happened to lift first.
    if (pointers.size === 1) {
      const [id, p] = pointers.entries().next().value;
      press = { id, x: p.x, y: p.y, vx: state.view.x, vy: state.view.y };
      drag = null;
      panningCanvas = false;
      return;
    }

    if (press && event.pointerId !== press.id) return;
    press = null;
    if (drag) {
      if (el.map.hasPointerCapture(event.pointerId)) {
        el.map.releasePointerCapture(event.pointerId);
      }
      drag = null;
      ignoreClick = true;
    }
    el.map.classList.remove("dragging");
    // Clear click suppression only after the click that follows pointerup.
    if (pointers.size === 0 && ignoreClick) {
      clearTimeout(suppressTimer);
      suppressTimer = setTimeout(() => { ignoreClick = false; }, 0);
    }
    if (pointers.size === 0 && el.map.classList.contains("gesturing")) endGesture();
  };
  el.map.addEventListener("pointerup", endPress);
  el.map.addEventListener("pointercancel", endPress);
  el.map.addEventListener("wheel", (event) => {
    event.preventDefault();
    beginGesture();
    mapGeometry(true);
    zoomAt(event.deltaY > 0 ? 1.18 : 1 / 1.18, event.clientX, event.clientY);
    endGesture();
  }, { passive: false });
  // Interactive map elements stop propagation; a click that reaches here landed
  // on empty map, so clear the current selection.
  el.map.addEventListener("click", () => {
    if (ignoreClick) return;
    deselect();
  });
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
  el.trackPoints.addEventListener("click", (event) => {
    if (!(event.target instanceof Element)) return;
    const circle = event.target.closest(".track-point");
    if (!circle || ignoreClick) return;
    event.stopPropagation();
    selectTrackPoint(Number(circle.getAttribute("data-index")));
  });
  el.focusVessel.addEventListener("click", focusSelectedVessel);
  el.pointPrev.addEventListener("click", () => stepTrackPoint(-1));
  el.pointNext.addEventListener("click", () => stepTrackPoint(1));
  el.pointLatest.addEventListener("click", showLatestPoint);
  window.addEventListener("resize", () => {
    mapGeom = null;
    refreshOverlays();
    fitDetailColumns();
  });

  const tabs = [
    [el.tabVessels, "vessels"],
    [el.tabFlagged, "flagged"],
    [el.tabFlaggedLow, "flagged-low"],
    [el.tabThresholds, "thresholds"],
  ];
  tabs.forEach(([tab, id], index) => {
    tab.addEventListener("click", () => setActiveTab(id));
    tab.addEventListener("keydown", (event) => {
      let next = null;
      if (event.key === "ArrowRight") next = tabs[(index + 1) % tabs.length];
      else if (event.key === "ArrowLeft") next = tabs[(index + tabs.length - 1) % tabs.length];
      else if (event.key === "Home") next = tabs[0];
      else if (event.key === "End") next = tabs[tabs.length - 1];
      if (!next) return;
      event.preventDefault();
      setActiveTab(next[1]);
      next[0].focus();
    });
  });

  el.expandIncidents.addEventListener("click", () => {
    state.incidentsExpanded = !state.incidentsExpanded;
    renderIncidents(state.detail.anomalies || []);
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
      const next = Math.min(1000, Number(el.slider.value) + 10);
      el.slider.value = String(next);
      updateTimeLabel();
      loadVessels().catch((err) => console.error(err));
      if (next >= 1000) stopPlayback();
    }, 400);
  });

  el.latest.addEventListener("click", () => {
    stopPlayback();
    el.slider.value = "1000";
    updateTimeLabel();
    saveState();
    loadVessels().catch((err) => console.error(err));
  });

  // --- filters --------------------------------------------------------------
  function syncMaxAgeSelect() {
    el.filterMaxAge.value = state.filters.maxAgeMin === null
      ? "unlimited" : String(state.filters.maxAgeMin);
  }
  syncMaxAgeSelect();

  async function applyFilters() {
    renderVessels();
    await withMapStatus("Updating map…", () => {
      renderFlagged();
      renderFlaggedList();
    });
  }

  function toggleFilterMenu(open, returnFocus = false) {
    el.filterMenu.hidden = !open;
    el.filterToggle.setAttribute("aria-expanded", String(open));
    if (open) el.filterQuery.focus();
    else if (returnFocus) el.filterToggle.focus();
  }

  el.filterToggle.addEventListener("click", () => {
    toggleFilterMenu(el.filterMenu.hidden);
  });
  el.filterClose.addEventListener("click", () => toggleFilterMenu(false, true));
  el.filterReset.addEventListener("click", () => {
    state.filters = {
      query: "", vesselQuery: "", eventType: "", eventTypeLow: "",
      flag: "", types: [], minSog: null, maxAgeMin: 60, flaggedOnly: false,
    };
    el.filterQuery.value = "";
    el.vesselSearch.value = "";
    el.flaggedType.value = "";
    el.flaggedTypeLow.value = "";
    el.filterSpeed.value = "";
    syncMaxAgeSelect();
    el.filterFlagged.checked = false;
    refreshFilterOptions();
    applyFilters();
  });
  el.filterQuery.addEventListener("input", () => {
    state.filters.query = el.filterQuery.value;
    applyFilters();
  });
  el.vesselSearch.addEventListener("input", () => {
    state.filters.vesselQuery = el.vesselSearch.value;
    renderVesselList();
  });
  el.flaggedType.addEventListener("change", () => {
    state.filters.eventType = el.flaggedType.value;
    renderFlaggedList();
  });
  el.flaggedTypeLow.addEventListener("change", () => {
    state.filters.eventTypeLow = el.flaggedTypeLow.value;
    renderFlaggedList();
  });
  el.filterFlag.addEventListener("change", () => {
    state.filters.flag = el.filterFlag.value;
    applyFilters();
  });
  el.filterTypeList.addEventListener("change", () => {
    state.filters.types = [...el.filterTypeList.querySelectorAll("input:checked")]
      .map((box) => box.value);
    applyFilters();
  });
  el.filterSpeed.addEventListener("input", () => {
    const value = Number(el.filterSpeed.value);
    state.filters.minSog = el.filterSpeed.value === "" || !Number.isFinite(value) ? null : value;
    applyFilters();
  });
  el.filterMaxAge.addEventListener("change", () => {
    const value = el.filterMaxAge.value;
    state.filters.maxAgeMin = value === "unlimited" ? null : Number(value);
    applyFilters();
  });
  el.filterFlagged.addEventListener("change", () => {
    state.filters.flaggedOnly = el.filterFlagged.checked;
    applyFilters();
  });

  // --- about popover --------------------------------------------------------
  function toggleAboutMenu(open, returnFocus = false) {
    el.aboutMenu.hidden = !open;
    el.aboutToggle.setAttribute("aria-expanded", String(open));
    if (open) el.aboutClose.focus();
    else if (returnFocus) el.aboutToggle.focus();
  }

  el.aboutToggle.addEventListener("click", () => toggleAboutMenu(el.aboutMenu.hidden));
  el.aboutClose.addEventListener("click", () => toggleAboutMenu(false, true));

  document.addEventListener("pointerdown", (event) => {
    if (!el.filterMenu.hidden && !el.filterMenu.contains(event.target) && !el.filterToggle.contains(event.target)) {
      toggleFilterMenu(false);
    }
    if (!el.aboutMenu.hidden && !el.aboutMenu.contains(event.target) && !el.aboutToggle.contains(event.target)) {
      toggleAboutMenu(false);
    }
  });
  document.addEventListener("keydown", (event) => {
    if (event.key !== "Escape") return;
    if (!el.aboutMenu.hidden) toggleAboutMenu(false, true);
    else if (!el.filterMenu.hidden) toggleFilterMenu(false, true);
    else deselect();
  });

  // --- live refresh ---------------------------------------------------------
  let refreshing = false;
  let loadedVersion = null;
  async function refreshData(force = false) {
    if (refreshing && !force) return;
    refreshing = true;
    try {
      await loadHealth();
      // Ingest is the only thing that changes live data. While its version is
      // unchanged, the map payloads are byte-for-byte identical, so skip the
      // expensive endpoints entirely (including selected-vessel details).
      const changed = loadedVersion === null || state.dataVersion !== loadedVersion;
      if (force || changed) {
        await Promise.all([loadFlags(), loadVessels()]);
        if (state.selected !== null) await loadSelection(state.selected);
        loadedVersion = state.dataVersion;
      }
    } finally {
      refreshing = false;
    }
  }

  setInterval(() => {
    if (document.visibilityState === "visible") {
      refreshData().catch((err) => console.warn("live refresh failed", err));
    }
  }, LIVE_REFRESH_MS);
  document.addEventListener("visibilitychange", () => {
    if (document.visibilityState === "visible") {
      refreshData().catch((err) => console.warn("live refresh failed", err));
    }
  });

  // --- boot -----------------------------------------------------------------
  restoreState();
  applyView();
  applyMarkerScale();
  drawGrid();
  renderCities();
  Promise.all([
    loadHealth(),
    loadLand("/data/baltic_land.geojson").catch((err) => console.warn("shoreline load failed", err)),
    loadFlags().catch((err) => console.warn("flag load failed", err)),
    loadDetectorCatalog().catch((err) => {
      el.detectorCatalog.textContent = `Threshold load failed: ${err.message}`;
      console.warn("threshold load failed", err);
    }),
  ])
    .then(loadVessels)
    .then(() => {
      loadedVersion = state.dataVersion;
      if (state.selected !== null) {
        selectVessel(state.selected, false).catch((err) => console.warn("restore selection failed", err));
      }
    })
    .catch((err) => {
      el.health.textContent = `Health error: ${err.message}`;
      el.vesselList.innerHTML = `<li>Health error: ${h(err.message)}</li>`;
    });
})();
