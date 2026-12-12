import { MapRenderer } from "./renderer.js";
import {
  DARK_GAP_CODES, INCIDENT_WINDOW_MS, classifiedTrackRuns,
  incidentTrackWindows, sectionKindAt,
} from "./track-sections.js";
import {
  clusterEvents, hourTickTimes, niceTickStep, spansMultipleDays, tickLabel,
} from "./timeline.js";
import {
  groupByFamily, groupIncidents, isHighPriorityIncident, leadIncident, rankFlagged,
} from "./incident-priority.js";
import {
  DEFAULT_VESSEL_SORT, isStationarySmallCraft, normalizeVesselSort, sortVessels,
} from "./vessel-order.js";
import { createPlaybackClock, replaySnapshotMs } from "./replay-clock.js";
import { createBatchPrefetcher, createSnapshotLoader, isAbortError } from "./vessel-loader.js";
import {
  FrameStore, batchCount, batchIndexFor, batchRequest, decodeFrames, frameGrid,
  interpolateFrames, interpolationGapMs,
} from "./replay-frames.js";
import { cachedProjection } from "./geometry-cache.js";
import { projectZones, zonesAt } from "./map-clarity.js";
import { formatHash, parseHash } from "./url-state.js";
import {
  createLoadTracker, describeThrottle, formatLoadingText,
} from "./loading-status.js";

(() => {
  "use strict";

  // The east edge now includes Karelian AIS traffic and the whole of Lake Onega.
  const BBOX = { minLon: 8.5, minLat: 52.5, maxLon: 36.5, maxLat: 66.5 };
  // Small offline place-name set for orientation; no external map dependency.
  // Level 0 always shows; level 1/2 appear as the user zooms into a harbour.
  const CITIES = [
    ["Stockholm", 59.33, 18.07], ["Gothenburg", 57.71, 11.97], ["Helsinki", 60.17, 24.94],
    ["Turku", 60.45, 22.27], ["Tallinn", 59.44, 24.75], ["Riga", 56.95, 24.11],
    ["Vilnius", 54.69, 25.28], ["Gdańsk", 54.35, 18.65], ["Szczecin", 53.43, 14.55],
    ["Copenhagen", 55.68, 12.57], ["Klaipėda", 55.71, 21.14], ["Kaliningrad", 54.71, 20.51],
    ["Oulu", 65.01, 25.47], ["Luleå", 65.58, 22.15], ["Visby", 57.64, 18.30],
    ["St Petersburg", 59.93, 30.34], ["Vyborg", 60.71, 28.75], ["Petrozavodsk", 61.79, 34.35],
    ["Mariehamn", 60.10, 19.95],
    ["Hanko", 59.82, 22.95, 1], ["Kotka", 60.47, 26.95, 1], ["Hamina", 60.57, 27.19, 1],
    ["Loviisa", 60.37, 26.35, 1], ["Porvoo", 60.40, 25.67, 1], ["Rauma", 61.14, 21.50, 1],
    ["Pori", 61.49, 21.80, 1], ["Vaasa", 63.09, 21.61, 1], ["Kokkola", 63.84, 23.13, 1],
    ["Kemi", 65.73, 24.56, 1], ["Tornio", 65.85, 24.15, 1], ["Pärnu", 58.39, 24.50, 1],
    ["Ventspils", 57.39, 21.87, 1], ["Liepāja", 56.53, 21.02, 1], ["Gdynia", 54.52, 18.53, 1],
    ["Rostock", 54.09, 12.14, 1], ["Kiel", 54.32, 10.14, 1], ["Lübeck", 53.87, 10.69, 1],
    ["Aarhus", 56.16, 10.20, 1], ["Kalmar", 56.66, 16.36, 1], ["Karlskrona", 56.16, 15.59, 1],
    ["Norrköping", 58.59, 16.19, 1], ["Gävle", 60.67, 17.14, 1], ["Sundsvall", 62.39, 17.31, 1],
    ["Umeå", 63.83, 20.26, 1], ["Primorsk", 60.36, 28.62, 1], ["Kronstadt", 59.99, 29.77, 1],
    ["Sortavala", 61.71, 30.30, 1], ["Joensuu", 62.60, 29.76, 1], ["Savonlinna", 61.86, 28.85, 1],
    ["Kuopio", 62.89, 27.68, 1], ["Lahti", 60.98, 25.66, 1], ["Tampere", 61.50, 23.76, 1],
    ["Jyväskylä", 62.24, 25.73, 1],
    ["Paldiski", 59.35, 24.05, 2], ["Haapsalu", 58.95, 23.54, 2], ["Narva-Jõesuu", 59.47, 28.05, 2],
    ["Sillamäe", 59.40, 27.78, 2], ["Salacgrīva", 57.75, 24.35, 2], ["Świnoujście", 53.91, 14.27, 2],
    ["Kołobrzeg", 54.18, 15.58, 2], ["Elbląg", 54.15, 19.44, 2], ["Sassnitz", 54.51, 13.72, 2],
    ["Stralsund", 54.31, 13.08, 2], ["Helsingborg", 56.04, 12.62, 2], ["Malmö", 55.60, 13.00, 2],
    ["Halmstad", 56.67, 12.86, 2], ["Ystad", 55.43, 13.82, 2], ["Trelleborg", 55.37, 13.15, 2],
    ["Oxelösund", 58.67, 17.05, 2], ["Nyköping", 58.75, 17.01, 2], ["Piteå", 65.32, 21.49, 2],
    ["Skellefteå", 64.75, 20.95, 2], ["Kajaani", 64.23, 27.73, 2], ["Iisalmi", 63.56, 27.18, 2],
    ["Mikkeli", 61.69, 27.27, 2], ["Lappeenranta", 61.06, 28.19, 2], ["Imatra", 61.17, 28.77, 2],
    ["Kondopoga", 62.20, 34.28, 2], ["Medvezhyegorsk", 62.97, 34.46, 2],
    ["Belomorsk", 64.52, 34.77, 2], ["Kem", 64.96, 34.59, 2],
  ];
  // Inland water labels; the geometry itself is loaded from local GeoJSON.
  const WATER_LABELS = [
    ["Lake Ladoga", 31.5, 60.9], ["Lake Onega", 34.8, 61.9], ["Lake Saimaa", 28.5, 62.1],
    ["Päijänne", 25.7, 61.6], ["Oulujärvi", 27.5, 64.3], ["Pielinen", 29.6, 63.1],
    ["Lake Peipus", 27.4, 58.6], ["Vänern", 13.2, 58.9], ["Mälaren", 17.0, 59.5],
    ["Vuoksi", 29.5, 60.8, 1], ["Saimaa Canal", 28.4, 60.8, 1], ["Neva", 30.4, 59.9, 1],
    ["Svir", 32.8, 60.6, 1],
  ];
  const W = 800;
  const H = 600;
  // Manual zoom can go roughly ten 1.3x button steps closer than the old floor.
  const MIN_VIEW_W = 5 / Math.pow(1.3, 20);
  // Auto-fitting a track keeps a little context instead of zooming to the manual limit.
  const TRACK_FIT_MIN_W = 20;
  // Review clicks keep the current zoom. Only a whole-map view is tightened to
  // a review-scale width, and it never goes below this legibility floor.
  const INCIDENT_MIN_VIEW_W = 8;
  const INCIDENT_MAX_VIEW_W = W * 0.5;
  // A vessel marker is stale once its last fix is older than twenty minutes.
  const STALE_SECONDS = 20 * 60;
  const LIVE_REFRESH_MS = 5000;
  const SHIP_TYPES = [
    ["cargo", "Cargo"], ["tanker", "Tanker"], ["passenger", "Passenger"],
    ["fishing", "Fishing"], ["tug", "Tug"], ["military", "Military"],
    ["leisure", "Leisure"], ["other", "Other"], ["unknown", "Unknown"],
  ];
  const STATE_KEY = "ais-scope.view.v1";
  const REVIEW_KEY = "ais-scope.review.v1";
  const LEGEND_KEY = "ais-scope.legend.v1";
  // Incident cards are collapsed by default so a vessel with a long review
  // history does not push the track lists off the bottom of the sidebar.
  const INCIDENT_PREVIEW = 3;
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
    freshness: document.getElementById("freshness"),
    freshnessText: document.getElementById("freshness-text"),
    sidebar: document.getElementById("sidebar"),
    sheetToggle: document.getElementById("sheet-toggle"),
    loadStatus: document.getElementById("load-status"),
    loadStatusText: document.getElementById("load-status-text"),
    throttleStatus: document.getElementById("throttle-status"),
    throttleStatusText: document.getElementById("throttle-status-text"),
    mapStage: document.getElementById("map-stage"),
    map: document.getElementById("map"),
    basemapCanvas: document.getElementById("basemap-canvas"),
    featureCanvas: document.getElementById("feature-canvas"),
    mapTooltip: document.getElementById("map-tooltip"),
    mapStatus: document.getElementById("map-status"),
    slider: document.getElementById("time-slider"),
    timeLabel: document.getElementById("time-label"),
    timeTicks: document.getElementById("time-ticks"),
    play: document.getElementById("play"),
    playSpeed: document.getElementById("play-speed"),
    latest: document.getElementById("live"),
    zoomIn: document.getElementById("zoom-in"),
    zoomOut: document.getElementById("zoom-out"),
    resetView: document.getElementById("reset-view"),
    legendToggle: document.getElementById("legend-toggle"),
    legendItems: document.getElementById("legend-items"),
    vesselCount: document.getElementById("vessel-count"),
    vesselList: document.getElementById("vessel-list"),
    vesselSearch: document.getElementById("vessel-search"),
    vesselSort: document.getElementById("vessel-sort"),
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
    filterSmallCraft: document.getElementById("filter-small-craft"),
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
    // MMSI-0 INTERFERENCE_ZONE findings from /map/flags "regional".
    regional: [],
    catalog: null,
    // Bumped by the server on each ingest snapshot; unchanged data needs no
    // re-fetch of the expensive map endpoints.
    dataVersion: null,
    highlighted: null,
    activeTab: "vessels",
    vesselSort: DEFAULT_VESSEL_SORT,
    // Replay speed; one of the #play-speed options.
    playSpeed: 1,
    incidentsExpanded: false,
    filters: {
      query: "", vesselQuery: "", eventType: "", eventTypeLow: "",
      flag: "", types: [], minSog: null, maxAgeMin: 60, flaggedOnly: false,
      hideSmallCraft: false,
    },
    playback: null,
    debounce: null,
    viewDebounce: null,
  };
  // Invalidates in-flight detail requests when the selection changes or clears.
  let selectionToken = 0;

  // One status line covers every asynchronous data path: boot, live refresh,
  // replay seeks and selection. Instant rendering hints stay local to the map.
  const loadStatus = createLoadTracker({
    onChange: (snapshot) => {
      renderLoadStatus(snapshot);
      // Empty lists would otherwise claim there is no data while the first
      // response is still on its way.
      if (!state.vessels.length) renderVesselList();
      if (!state.flagged.length) renderFlaggedList();
    },
  });

  // One renderer owns every visible map pixel. Pointer handlers only translate
  // or zoom the view; all scene geometry is rebuilt from state in syncScene().
  const renderer = new MapRenderer({
    stage: el.mapStage,
    map: el.map,
    basemapCanvas: el.basemapCanvas,
    featureCanvas: el.featureCanvas,
    tooltip: el.mapTooltip,
  });
  // Basemap data is loaded asynchronously, so keep the static pieces here until
  // the shoreline and inland-water GeoJSON arrive.
  let landPaths = [];
  let waterPaths = [];
  let waterwayPaths = [];
  const cityPoints = CITIES.map(([label, lat, lon, level = 0]) => (
    { ...project(lon, lat), label, level }));
  const waterLabels = WATER_LABELS.map(([label, lat, lon, level = 0]) => (
    { ...project(lon, lat), label, level }));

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
  // The legend covers a large part of a phone-sized map, so it starts collapsed
  // under 700 px until the user opens it; after that their choice is kept.
  function setLegendOpen(open) {
    el.legendItems.hidden = !open;
    el.legendToggle.setAttribute("aria-expanded", String(open));
    el.legendToggle.title = open ? "Hide map legend" : "Show map legend";
  }

  function restoreLegend() {
    let saved = null;
    try {
      saved = localStorage.getItem(LEGEND_KEY);
    } catch (err) {
      console.warn("could not restore legend state", err);
    }
    const open = saved === "open" || (saved !== "closed" &&
      !window.matchMedia("(max-width: 699px)").matches);
    setLegendOpen(open);
  }

  el.legendToggle.addEventListener("click", () => {
    const open = el.legendItems.hidden;
    setLegendOpen(open);
    try {
      localStorage.setItem(LEGEND_KEY, open ? "open" : "closed");
    } catch (err) {
      console.warn("could not save legend state", err);
    }
  });

  function restoreState() {
    try {
      const saved = JSON.parse(localStorage.getItem(STATE_KEY) || "{}");
      if (Array.isArray(saved.view) && saved.view.length === 4 && saved.view.every(Number.isFinite)) {
        const [x, y, w, h] = saved.view;
        if (w > 0 && h > 0) state.view = { x, y, w, h };
      }
      if (Number.isFinite(saved.selected)) state.selected = saved.selected;
      state.vesselSort = normalizeVesselSort(saved.vesselSort);
      if (Number.isFinite(saved.slider)) {
        el.slider.value = String(Math.max(0, Math.min(1000, saved.slider)));
      }
      showPlaybackSpeed(saved.speed);
    } catch (err) {
      console.warn("could not restore map state", err);
    }
    // A shared link wins over the locally saved view.
    const shared = parseHash(location.hash);
    if (shared.view) state.view = viewFromHash(shared.view);
    if (shared.mmsi !== null) state.selected = shared.mmsi;
    if (shared.speed !== null) showPlaybackSpeed(shared.speed);
    state.sharedTime = shared.t;
    clampView();
  }

  // The map view a hash {lat, lon, zoom} centre describes.
  function viewFromHash(view) {
    const w = Math.min(W * 2, W / view.zoom);
    const c = project(view.lon, view.lat);
    return { x: c.x - w / 2, y: c.y - w * (H / W) / 2, w, h: w * (H / W) };
  }

  // Shows speed in the selector and remembers it, if it is one of the
  // selector's options; other speeds are ignored. The playback clock takes
  // state.playSpeed when it is created and on every change.
  function showPlaybackSpeed(speed) {
    const value = String(Number(speed));
    if (![...el.playSpeed.options].some((o) => o.value === value)) return false;
    el.playSpeed.value = value;
    state.playSpeed = Number(value);
    return true;
  }

  // --- shareable URL hash -----------------------------------------------------
  // location.hash mirrors playhead, selection and map view (see url-state.js).
  // It is rewritten with replaceState, at most twice a second, and only once
  // the boot sequence has applied the hash it was loaded with.
  const HASH_INTERVAL_MS = 500;
  let hashReady = false;
  let hashTimer = 0;
  let hashWrittenAt = -Infinity;

  function currentHash() {
    const v = state.view;
    const cx = v.x + v.w / 2;
    const cy = v.y + v.h / 2;
    const t = Number(el.slider.value) >= 1000 && !state.playback ? null : Date.parse(selectedTime());
    return formatHash({
      t: Number.isFinite(t) ? t : null,
      mmsi: state.selected,
      speed: state.playSpeed,
      view: {
        lon: BBOX.minLon + (cx / W) * (BBOX.maxLon - BBOX.minLon),
        lat: BBOX.maxLat - (cy / H) * (BBOX.maxLat - BBOX.minLat),
        zoom: W / v.w,
      },
    });
  }

  function writeHash() {
    hashTimer = 0;
    hashWrittenAt = performance.now();
    const hash = currentHash();
    if (hash !== location.hash) {
      try {
        history.replaceState(null, "", `${location.pathname}${location.search}${hash}`);
      } catch (err) {
        console.warn("could not update URL hash", err);
      }
    }
  }

  function scheduleHash() {
    if (!hashReady || hashTimer) return;
    const wait = Math.max(0, HASH_INTERVAL_MS - (performance.now() - hashWrittenAt));
    hashTimer = setTimeout(writeHash, wait);
  }

  // Moves the slider to a hash time once the stored range is known.
  function applySharedTime() {
    const t = state.sharedTime;
    state.sharedTime = null;
    const { first, last } = state.range;
    if (t !== null && first && last && last > first) {
      setSliderValue(((t - first) / (last - first)) * 1000);
    }
    hashReady = true;
    writeHash();
  }

  // A hash edited by hand (or by back/forward) is applied in place, without
  // a reload. writeHash uses replaceState, which fires no hashchange, so this
  // only sees outside edits. A missing key means its default: no selection,
  // the latest data, 1x speed; a missing view keeps the current one.
  window.addEventListener("hashchange", () => {
    if (!hashReady) return;
    const shared = parseHash(location.hash);
    if (shared.view) {
      state.view = viewFromHash(shared.view);
      applyView();
    }
    const speed = shared.speed ?? 1;
    if (speed !== state.playSpeed && showPlaybackSpeed(speed)) setPlaybackSpeed(speed);
    if (shared.mmsi === null) {
      deselect();
    } else if (shared.mmsi !== state.selected) {
      selectVessel(shared.mmsi, false).catch((err) => console.warn("hash selection failed", err));
    }
    const { first, last } = state.range;
    const value = shared.t === null ? 1000
      : first && last && last > first ? ((shared.t - first) / (last - first)) * 1000 : null;
    if (value !== null && Math.round(Math.max(0, Math.min(1000, value))) !== Number(el.slider.value)) {
      stopPlayback();
      setSliderValue(value);
      loadVessels().catch(reportVesselError);
    }
    scheduleHash();
  });

  function saveState() {
    scheduleHash();
    try {
      localStorage.setItem(STATE_KEY, JSON.stringify({
        view: [state.view.x, state.view.y, state.view.w, state.view.h],
        selected: state.selected,
        slider: Number(el.slider.value),
        vesselSort: state.vesselSort,
        speed: state.playSpeed,
      }));
    } catch (err) {
      console.warn("could not save map state", err);
    }
  }

  // --- geometry and view ----------------------------------------------------
  function project(lon, lat) {
    return {
      x: ((lon - BBOX.minLon) / (BBOX.maxLon - BBOX.minLon)) * W,
      y: ((BBOX.maxLat - lat) / (BBOX.maxLat - BBOX.minLat)) * H,
    };
  }

  // Stable reference so MapRenderer can tell vessel refreshes from changes to
  // the static projection/base layer.
  const mapGrid = { W, H, project };

  function clampView() {
    const v = state.view;
    v.w = Math.max(MIN_VIEW_W, Math.min(W * 2, v.w));
    v.h = v.w * (H / W);
    v.x = Math.max(-40, Math.min(W - v.w + 40, v.x));
    v.y = Math.max(-40, Math.min(H - v.h + 40, v.y));
  }

  function viewScale() {
    return renderer.transform().scale || 1;
  }

  // applyView is called from every gesture. The renderer coalesces the draw
  // into one animation frame, so pointer moves never create layout work.
  function applyView() {
    clampView();
    clearTimeout(state.viewDebounce);
    state.viewDebounce = setTimeout(saveState, 200);
    renderer.setView(state.view);
  }

  function refreshOverlays() {
    renderer.render();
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

  function renderLoadStatus(snapshot) {
    if (!el.loadStatus || !el.throttleStatus) return;
    el.loadStatus.hidden = !snapshot.shown;
    el.loadStatus.classList.toggle("ready", snapshot.mode === "ready");
    if (snapshot.shown) {
      el.loadStatusText.textContent = snapshot.mode === "ready"
        ? "Initial view ready"
        : formatLoadingText(snapshot.labels);
    }
    el.throttleStatus.hidden = !snapshot.throttle;
    if (snapshot.throttle) {
      el.throttleStatusText.textContent = describeThrottle(snapshot.throttle);
      el.throttleStatus.title =
        `HTTP ${snapshot.throttle.status} · Retry-After ${snapshot.throttle.retryAfter}s`;
    }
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
  // Let the badge paint before the synchronous scene build starts; otherwise the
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

  function zoomAt(factor, clientX, clientY) {
    const v = state.view;
    const anchor = clientX === undefined
      ? { x: v.x + v.w / 2, y: v.y + v.h / 2 }
      : renderer.clientToView(clientX, clientY);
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

  // Fit the whole selected track. This is an explicit action (the "Fit track"
  // button); ordinary clicks only centre on what was clicked so the zoom level
  // never jumps unpredictably.
  function fitTrack() {
    if (!state.track.length) return;
    const points = [];
    for (const p of state.track) {
      const q = project(Number(p[0]), Number(p[1]));
      if (Number.isFinite(q.x) && Number.isFinite(q.y)) points.push(q);
    }
    if (!points.length) return;
    let minX = Infinity, minY = Infinity, maxX = -Infinity, maxY = -Infinity;
    for (const p of points) {
      minX = Math.min(minX, p.x); maxX = Math.max(maxX, p.x);
      minY = Math.min(minY, p.y); maxY = Math.max(maxY, p.y);
    }
    const padX = Math.max((maxX - minX) * 0.08, W * 0.01);
    const padY = Math.max((maxY - minY) * 0.08, H * 0.01);
    const fitW = Math.max(TRACK_FIT_MIN_W, Math.min(W,
      Math.max(maxX - minX + 2 * padX, (maxY - minY + 2 * padY) * W / H)));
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

  // Pan to a point without changing the current zoom level.
  function centerOn(p) {
    if (!p || !Number.isFinite(p.x) || !Number.isFinite(p.y)) return;
    const v = state.view;
    v.x = p.x - v.w / 2;
    v.y = p.y - v.h / 2;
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
    loadVessels().catch(reportVesselError);
  }

  // Clicking an incident centres the triggering fix (or the midpoint of a close
  // approach) and keeps the current zoom. Only a whole-map view is tightened to
  // a review-scale width; incidents never zoom to the manual floor.
  function focusIncident(anomaly) {
    seekToIncident(anomaly);
    const pts = anomalyPoints(anomaly);
    const center = anomaly?.code === "SUSPECTED_COLLISION"
      ? collisionCenter(anomaly, pts?.to) : pts?.to;
    if (!center) {
      const last = state.track[state.track.length - 1];
      if (last) centerOn(project(Number(last[0]), Number(last[1])));
      return;
    }
    const width = Math.max(INCIDENT_MIN_VIEW_W,
      Math.min(state.view.w, INCIDENT_MAX_VIEW_W));
    focusProjected(center, width);
  }

  // For a close approach, centre between the two vessels. More zoom than this
  // is rarely useful, and a test that tries to clear every nearby ship used to
  // produce an unusable near-point zoom.
  function collisionCenter(anomaly, trigger) {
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
    if (pa && pb) {
      const a = project(Number(pa[2]), Number(pa[1]));
      const b = project(Number(pb[2]), Number(pb[1]));
      if (Number.isFinite(a.x) && Number.isFinite(a.y) &&
          Number.isFinite(b.x) && Number.isFinite(b.y)) {
        return { x: (a.x + b.x) / 2, y: (a.y + b.y) / 2 };
      }
    }
    return trigger || null;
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

  // --- text helpers ---------------------------------------------------------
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

  // Track a named wait around one logical operation. Ref counting means
  // playback can replace a snapshot without clearing another caller's badge.
  async function withLoad(key, label, work) {
    loadStatus.start(key, label);
    try {
      return await (typeof work === "function" ? work() : work);
    } finally {
      loadStatus.finish(key);
    }
  }

  async function api(path, options = {}) {
    const { attempt = 0, signal } = options;
    // Let the browser use ETag revalidation instead of forcing a full download.
    const resp = await fetch(path, { headers: { Accept: "application/json" }, signal });
    const throttled = resp.status === 429 || resp.status === 503;
    const retryAfterHeader = Number(resp.headers.get("Retry-After"));
    const hasRetryAfter = Number.isFinite(retryAfterHeader) && retryAfterHeader > 0;
    const retryAfter = hasRetryAfter ? retryAfterHeader : 1;
    if (throttled && attempt < 2) {
      // Retries are invisible in the network tab of a busy user; say why the
      // view is taking longer than usual while the backoff runs.
      loadStatus.noteThrottle({
        status: resp.status, attempt: attempt + 1, totalAttempts: 3,
        retrying: true, retryAfter,
      });
      const delay = Math.min(2000, hasRetryAfter ? retryAfter * 1000 : 500);
      await new Promise((resolve, reject) => {
        const timer = setTimeout(resolve, delay);
        if (signal) {
          signal.addEventListener("abort", () => {
            clearTimeout(timer);
            reject(signal.reason || new DOMException("Aborted", "AbortError"));
          }, { once: true });
        }
      });
      return api(path, { ...options, attempt: attempt + 1 });
    }
    if (throttled) {
      loadStatus.noteThrottle({
        status: resp.status, attempt: 3, totalAttempts: 3,
        retrying: false, retryAfter,
      });
    }
    if (!resp.ok) {
      let detail = "";
      try { detail = (await resp.json()).error || ""; } catch (err) { /* non-JSON error */ }
      throw new Error(`${path}: ${resp.status}${detail ? ` — ${detail}` : ""}`);
    }
    return resp.json();
  }

  // Coalesce identical static-payload requests (flags, health, catalog).
  // Vessel snapshots use the aborting loader below instead.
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
    return withLoad("thresholds", "thresholds", async () => {
      const data = await api("/api/v1/detectors");
      state.catalog = data;
      el.detectorCatalog.classList.remove("catalog-loading");
      renderCatalog(data);
    });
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
  // Shorelines become Path2D objects once and are reused by every frame. The
  // renderer scales them into screen space, so zooming never rebuilds geometry.
  function ringPath(ring) {
    if (!ring || ring.length < 2) return null;
    const path = new Path2D();
    ring.forEach((point, i) => {
      const p = project(Number(point[0]), Number(point[1]));
      if (!Number.isFinite(p.x) || !Number.isFinite(p.y)) return;
      if (i === 0) path.moveTo(p.x, p.y);
      else path.lineTo(p.x, p.y);
    });
    path.closePath();
    return path;
  }

  function linePath(line) {
    if (!line || line.length < 2) return null;
    const path = new Path2D();
    line.forEach((point, i) => {
      const p = project(Number(point[0]), Number(point[1]));
      if (!Number.isFinite(p.x) || !Number.isFinite(p.y)) return;
      if (i === 0) path.moveTo(p.x, p.y);
      else path.lineTo(p.x, p.y);
    });
    return path;
  }

  function geometryPaths(geojson) {
    const polygons = [];
    const lines = [];
    for (const feature of geojson.features || []) {
      const geom = feature.geometry || {};
      if (geom.type === "Polygon") polygons.push(...geom.coordinates);
      else if (geom.type === "MultiPolygon") polygons.push(...geom.coordinates.flat());
      else if (geom.type === "LineString") lines.push(geom.coordinates);
      else if (geom.type === "MultiLineString") lines.push(...geom.coordinates);
    }
    return {
      polygons: polygons.map(ringPath).filter(Boolean),
      lines: lines.map(linePath).filter(Boolean),
    };
  }

  async function loadLand(path) {
    return withLoad("basemap", "basemap", async () => {
      landPaths = geometryPaths(await api(path)).polygons;
      syncScene();
    });
  }

  async function loadWater(path) {
    return withLoad("basemap", "basemap", async () => {
      const paths = geometryPaths(await api(path));
      waterPaths = paths.polygons;
      waterwayPaths = paths.lines;
      syncScene();
    });
  }

  function renderCities() {
    syncScene();
  }

  // --- data loading ---------------------------------------------------------
  async function loadHealth() {
    const health = await api("/api/v1/health");
    el.health.classList.remove("loading");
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
    // Storage telemetry lives in the ⓘ popover; the header shows freshness only.
    el.health.innerHTML =
      `<div>${h(s.positions)} stored · ` +
      `${h(r.positions || 0)} in RAM · ${h(s.vessels)} vessels · ${h(s.anomalies)} flags</div>` +
      `<div>Last ingest ${h(fmtTime(health.ingest.last_success_at))}${sourceError}</div>` +
      `<span class="usage-meter" title="Database ${pct.toFixed(0)}% of limit">` +
      `<span class="meter-label">DB</span>` +
      `<span class="db-meter"><span class="db-bar ${barClass}" style="width:${pct.toFixed(1)}%"></span></span>` +
      `<span class="meter-value">${mb.toFixed(1)}/${cap.toFixed(0)} MiB</span></span>` +
      `<span class="usage-meter" title="RAM buffer ${ramPct.toFixed(0)}% of limit">` +
      `<span class="meter-label">RAM</span>` +
      `<span class="db-meter"><span class="ram-bar ${ramClass}" style="width:${ramPct.toFixed(1)}%"></span></span>` +
      `<span class="meter-value">${ramMB.toFixed(1)}/${ramCap.toFixed(0)} MiB</span></span>`;
    updateFreshness(health.ingest.last_success_at, health.ingest.last_error);
    state.range.first = s.first_fix ? Date.parse(s.first_fix) : null;
    state.range.last = s.last_fix ? Date.parse(s.last_fix) : null;
    updateTimeLabel();
    renderTimeTicks();
    return health;
  }

  // Header freshness dot: how long ago the last successful ingest ran.
  function updateFreshness(lastSuccess, lastError) {
    const ts = lastSuccess ? Date.parse(lastSuccess) : NaN;
    const minutes = Number.isFinite(ts) ? Math.max(0, (Date.now() - ts) / 60000) : null;
    let level = "stale";
    let text = "No ingest yet";
    if (minutes !== null) {
      level = minutes <= 5 ? "fresh" : minutes <= 30 ? "lagging" : "stale";
      text = minutes < 1 ? "Live" : minutes < 90 ? `${Math.round(minutes)} min old`
        : minutes < 48 * 60 ? `${Math.round(minutes / 60)} h old` : `${Math.round(minutes / 1440)} d old`;
    }
    if (lastError) {
      level = "error";
      text = `${text} · source error`;
    }
    el.freshness.className = `freshness ${level}`;
    el.freshnessText.textContent = text;
    el.freshness.title = minutes === null
      ? "No successful ingest recorded"
      : `Last ingest ${fmtTime(lastSuccess)}${lastError ? ` — source error: ${lastError}` : ""}`;
  }

  function selectedTime() {
    const { first, last } = state.range;
    if (!first || !last) return null;
    // During playback the clock's fractional position is the playhead; the
    // slider only has 1,000 integer steps.
    const frac = (state.playback ? state.playback.value : Number(el.slider.value)) / 1000;
    return new Date(first + (last - first) * frac).toISOString();
  }

  function playheadMs() {
    const t = selectedTime();
    if (t) return Date.parse(t);
    return Date.now();
  }

  // One canonical request key shared by playback comparison and the loader.
  function vesselSnapshotKey() {
    const t = selectedTime();
    if (!t) return null;
    return new Date(replaySnapshotMs(Date.parse(t), state.range.first, state.range.last)).toISOString();
  }

  function updateTimeLabel() {
    scheduleHash();
    const historical = Number(el.slider.value) < 1000;
    el.timeLabel.textContent = `t = ${fmtTime(selectedTime())}`;
    el.timeLabel.classList.toggle("past", historical);
    el.timeLabel.title = historical
      ? "Replay position is earlier than the latest stored data" : "Latest stored data";
  }

  function fmtClock(value) {
    const p = localParts(LOCAL_CLOCK, value);
    return p ? `${Number(p.hour)}:${p.minute}` : "—";
  }

  function fmtTick(value, multiDay, todayParts) {
    const clock = fmtClock(value);
    return tickLabel(clock, localParts(LOCAL_DATETIME, value), multiDay, todayParts);
  }

  function renderTimeTicks() {
    el.timeTicks.replaceChildren();
    const { first, last } = state.range;
    if (!first || !last || last <= first) return;
    const span = last - first;
    const width = el.timeTicks.clientWidth || el.slider.clientWidth || 300;
    const step = niceTickStep(span, width);
    const multiDay = spansMultipleDays(first, last);
    const todayParts = localParts(LOCAL_DATETIME, Date.now());
    for (const ts of hourTickTimes(first, last, step)) {
      const pct = ((ts - first) / span) * 100;
      const tick = document.createElement("span");
      tick.className = "time-tick";
      if (pct < 4) tick.classList.add("edge-start");
      else if (pct > 96) tick.classList.add("edge-end");
      tick.style.left = `${pct}%`;
      tick.textContent = fmtTick(ts, multiDay, todayParts);
      tick.title = fmtTime(ts, false);
      el.timeTicks.append(tick);
    }
    // Keep one red marker per screen-space slot. The pure clustering rules live
    // in timeline.js so the headless test can pin the spacing behaviour.
    const events = [];
    for (const item of state.flagged) {
      for (const flag of incidentsOf(item)) {
        events.push({
          ts: Date.parse(flag.started_at),
          item,
          severity: Number(flag.severity ?? item.max_severity ?? 0),
        });
      }
    }
    for (const { ts, item, count } of clusterEvents(events, first, last, width)) {
      const tick = document.createElement("span");
      tick.className = "time-event";
      tick.style.left = `${((ts - first) / span) * 100}%`;
      tick.title = `${fmtTime(ts, false)} · MMSI ${item.mmsi}` +
        (count > 1 ? ` · +${count - 1} nearby` : "");
      el.timeTicks.append(tick);
    }
  }

  const vesselLoader = createSnapshotLoader(async (key, signal) => {
    const query = new URLSearchParams({
      bbox: `${BBOX.minLon},${BBOX.minLat},${BBOX.maxLon},${BBOX.maxLat}`,
      t: key,
      limit: "1000",
    });
    return api(`/api/v1/vessels?${query}`, { signal });
  }, (data) => {
    state.vessels = data.items || [];
    rememberVesselMeta(state.vessels);
    refreshFilterOptions();
    renderVessels();
  });

  function reportVesselError(err) {
    if (!isAbortError(err)) console.error(err);
  }

  function loadVessels() {
    // Playback draws from prefetched frames; a live refresh or a stray seek
    // must not overwrite them with a single snapshot.
    if (state.playback) return Promise.resolve();
    const key = vesselSnapshotKey();
    if (!key) {
      vesselLoader.reset();
      state.vessels = [];
      renderVessels();
      return Promise.resolve();
    }
    return withLoad("ships", "ships", () => vesselLoader.request(key));
  }

  async function loadFlags() {
    return withLoad("incidents", "incidents", async () => {
      const data = await apiOnce("/api/v1/map/flags?limit=100");
      for (const item of data.items || []) {
        if (item.anomalies && item.anomalies.length) item.incidents = groupIncidents(item.anomalies);
      }
      state.flagged = applyReviewStateToFlags(data).items || [];
      state.regional = Array.isArray(data.regional) ? data.regional : [];
      await withMapStatus("Rendering flagged tracks…", () => {
        renderFlagged();
        renderFlaggedList();
        renderTimeTicks();
        refreshFilterOptions();
      });
    });
  }

  // --- rendering ------------------------------------------------------------
  function flaggedMMSIs() {
    return new Set(state.flagged.map((item) => item.mmsi));
  }

  // The API still sends every flag point for map highlighting, but the review
  // list and timeline show one entry per incident, led by its most important
  // code (loadFlags regroups item.incidents from item.anomalies).
  function incidentsOf(item) {
    if (item.incidents && item.incidents.length) return item.incidents;
    return groupIncidents(item.anomalies);
  }

  function incidentCodesOf(a) {
    return [a?.code, ...(a?.related_codes || [])].filter(Boolean);
  }

  // Secondary codes of one incident, shown as small chips after its title.
  function relatedCodeChips(a) {
    return (a?.related_codes || [])
      .map((code) => ` <span class="code-chip">${h(code)}</span>`).join("");
  }

  function incidentCodes(items) {
    const codes = new Set();
    for (const item of items) {
      for (const a of incidentsOf(item)) {
        for (const code of incidentCodesOf(a)) codes.add(code);
      }
    }
    return [...codes].sort();
  }

  function hasIncidentCode(item, code) {
    return !code || incidentsOf(item).some((a) => incidentCodesOf(a).includes(code));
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
    return groupIncidents(anomalies)
      .sort((a, b) => incidentTime(b) - incidentTime(a));
  }

  // Keep only the parts of a flagged vessel's track that fall inside incident
  // windows, split by the one section style that wins at each fix. Points stay
  // raw [lon, lat, unix_ms] until the scene builder projects them.
  function incidentTrackSegments(item) {
    const windows = incidentTrackWindows(
      incidentsOf(item), Boolean(item?.reviewed), INCIDENT_WINDOW_MS);
    return classifiedTrackRuns(item?.points || [], windows);
  }

  // A short signature is enough to know whether a cached projection is still
  // valid: raw fix arrays are replaced on load, and review changes are the only
  // mutation that can alter section classification in place. Marker evidence
  // and filter metadata are included as well so an in-place data update cannot
  // leave stale flagged geometry behind.
  function anomalySignature(a) {
    const ev = a?.evidence || {};
    return [
      a?.incident_key || "", a?.code || "", a?.summary || "",
      a?.started_at || "", a?.ended_at || "", Boolean(a?.reviewed),
      ev.from_lat ?? "", ev.from_lon ?? "", ev.to_lat ?? "", ev.to_lon ?? "",
    ].join(":");
  }

  function incidentSignature(item) {
    const incidents = incidentsOf(item);
    const anomalies = item?.anomalies || [];
    return [
      item?.mmsi, item?.name || "", item?.flag || "", item?.ship_type?.group || "",
      Boolean(item?.reviewed), incidents.length,
      ...incidents.map(anomalySignature),
      `all:${anomalies.length}`, ...anomalies.map(anomalySignature),
    ].join("|");
  }

  function projectRaw(raw) {
    const p = project(Number(raw[0]), Number(raw[1]));
    return Number.isFinite(p.x) && Number.isFinite(p.y) ? p : null;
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
      // dark_gap-v0.3 judges a reachability corridor; older findings carry
      // the dead-reckoned projection error.
      const judged = ev.deviation === "off_corridor"
        ? `${fmtNum(ev.off_corridor_km, 1)} km off route corridor`
        : ev.deviation === "late"
          ? `late: route takes ${fmtNum(Number(ev.transit_s) / 60, 0)} min`
          : ev.deviation === "unreachable"
            ? `beyond ${fmtNum(ev.v_max_kn, 0)} kn limit`
            : `${fmtNum(ev.projection_error_km, 1)} km off projection`;
      return `${when} · gap ${gap} min · ` +
        `Δcourse ${signed(d.course, 0)}° · ` +
        `Δspeed ${signed(d.speed, 1)} kn (${fmtNum(d.sog, 1)}→${fmtNum(d.implied, 1)} kn) · ` +
        `${judged} · ${h(a.detector_version)}`;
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
      if (f.hideSmallCraft && v.mmsi !== state.selected && isStationarySmallCraft(v)) return false;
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

  // Hover text is derived only when the pointer actually rests on a feature.
  // Building these strings for all 5,000 track fixes and 1,000 vessels on every
  // playback refresh was the largest avoidable cost in the old scene sync.
  function sceneLabel(pick) {
    if (!pick) return null;
    if (pick.kind === "vessel") {
      return `${pick.flag_emoji || "🏳"} ${pick.name || "Unknown"} (${pick.mmsi}) · ` +
        `${pick.ship_type_label || "Not reported"} · ${fmtNum(pick.sog_kn)} kn`;
    }
    if (pick.kind === "point") {
      const raw = state.track[pick.index];
      if (!raw) return null;
      return `${fmtTime(Number(raw[2]), false)} · ${fmtNum(raw[3])} kn · click for details`;
    }
    if (pick.kind === "incident") {
      return `${pick.code} · ${pick.summary || "incident"} · MMSI ${pick.mmsi}`;
    }
    if (pick.kind === "flagged") {
      const item = state.flagged.find((v) => v.mmsi === pick.mmsi);
      return `${item?.flag_emoji || "🏳"} ${item?.name || pick.mmsi} · flagged track`;
    }
    if (pick.kind === "track") return "Selected AIS track · click to fit";
    return pick.label || null;
  }

  // Rebuild the renderer's scene from application state. This is the only
  // bridge between the data model and the canvas; no SVG nodes are created.
  function syncScene() {
    const flaggedItems = filteredFlagged();
    const selectedFlagged = flaggedItems.find((item) => item.mmsi === state.selected);
    const windows = selectedFlagged
      ? incidentTrackWindows(
        incidentsOf(selectedFlagged), Boolean(selectedFlagged.reviewed), INCIDENT_WINDOW_MS)
      : [];

    const trackKey = selectedFlagged
      ? `track:${incidentSignature(selectedFlagged)}` : "track:none";
    const track = cachedProjection(state.track, trackKey, () => {
      const projected = [];
      for (let index = 0; index < state.track.length; index++) {
        const raw = state.track[index];
        const p = projectRaw(raw);
        if (!p) continue;
        projected.push({
          ...p, index,
          section: sectionKindAt(Number(raw[2]), windows),
        });
      }
      return projected;
    });

    const vessels = filteredVessels().map((v) => {
      const p = project(Number(v.lon), Number(v.lat));
      return {
        ...v, ...p, kind: "vessel",
        // The renderer's sprite atlas expects these normalised names.
        type: v.ship_type_group || "unknown",
        heading: v.cog_deg ?? 0,
        stale: v.stale_s > STALE_SECONDS,
      };
    });

    // Flagged geometry changes with the data set, filters, review decisions or
    // selection, but not with each vessel refresh. Keep one array for all of
    // those refreshes so the renderer does not rebuild its line index.
    const flagFilterKey = [
      state.filters.query, state.filters.flag, state.filters.types.join(","),
    ].join("|");
    const flaggedSceneKey = [
      state.selected, flagFilterKey, ...flaggedItems.map(incidentSignature),
    ].join(";");
    const { flaggedTracks, incidents } = cachedProjection(
      state.flagged, `flagged-scene:${flaggedSceneKey}`, () => {
        const tracks = [];
        const markers = [];
        for (const item of flaggedItems) {
          const runs = cachedProjection(item?.points || [], `flagged:${incidentSignature(item)}`, () =>
            incidentTrackSegments(item)
              .map((run) => ({
                section: run.kind,
                points: run.points.map(projectRaw).filter(Boolean),
              }))
              .filter((run) => run.points.length >= 2));
          for (const run of runs) {
            tracks.push({
              kind: "flagged", mmsi: item.mmsi, points: run.points, section: run.section,
              selected: item.mmsi === state.selected,
            });
          }
          for (const anomaly of item.anomalies || []) {
            const pts = anomalyPoints(anomaly);
            if (!pts) continue;
            markers.push({
              ...anomaly, ...pts.to, kind: "incident", mmsi: item.mmsi,
              from: pts.from, to: pts.to,
              reviewed: Boolean(anomaly.reviewed),
              selected: item.mmsi === state.selected,
            });
          }
        }
        return { flaggedTracks: tracks, incidents: markers };
      });

    // One projected array per response, so the renderer's jump layout is
    // only rebuilt when the zones change. Every zone hides the jump markers
    // stacked on it; only zones active at the replay time (padded by the
    // incident window) are drawn. The live view draws them all.
    const zones = cachedProjection(state.regional, "zones", () =>
      projectZones(state.regional, project));
    const replayT = state.playback || Number(el.slider.value) < 1000 ? Date.parse(selectedTime()) : null;
    const active = zonesAt(zones, replayT, INCIDENT_WINDOW_MS);
    // Same array while the active set is unchanged, so playback frames do
    // not rebuild the renderer's pick index for it.
    const visibleZones = active === zones ? zones : cachedProjection(zones,
      `zones-at:${active.map((z) => zones.indexOf(z)).join(",")}`, () => active);

    let highlight = null;
    const highlightPts = state.highlighted ? anomalyPoints(state.highlighted) : null;
    if (highlightPts) {
      highlight = { ...highlightPts };
    }

    renderer.setScene({
      ...renderer.scene,
      grid: mapGrid,
      land: landPaths,
      water: waterPaths,
      waterways: waterwayPaths,
      cities: cityPoints,
      waterLabels,
      labelFor: sceneLabel,
      vessels,
      flaggedTracks,
      incidents,
      zones,
      visibleZones,
      track,
      current: track.length ? track[track.length - 1] : null,
      trackStale: selectedTrackStale(),
      selected: state.selected,
      selectedPoint: state.selectedPoint === null
        ? (state.track.length ? state.track.length - 1 : null)
        : state.selectedPoint,
      highlight,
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

  // Sidebar rows are keyed by MMSI. A replay refresh changes speeds, staleness
  // and ordering, but most vessels keep the same row; rebuilding 1,000 <li>
  // elements and their listeners on every tick was pure churn.
  const vesselRows = new Map();

  function renderVessels() {
    renderVesselList();
    syncScene();
  }

  function vesselRowContent(v) {
    return `<span class="sog">${fmtNum(v.sog_kn)} kn</span>` +
      `<span class="flag">${h(v.flag_emoji)}</span> ` +
      `<strong>${h(v.name || "(unnamed)")}</strong> ` +
      `<span class="mmsi">${h(v.mmsi)} · ${h(v.country_name || v.flag)}</span><br>` +
      `<span class="type">${h(v.ship_type_label)}</span>`;
  }

  // The sidebar list is separate from the marker layer so a zoom (which only
  // changes marker sizes) never has to rebuild hundreds of list rows. The list
  // search is deliberately local to the list; map markers follow the Filters
  // menu query instead.
  function renderVesselList(vessels = filteredVessels()) {
    const query = state.filters.vesselQuery.trim().toLowerCase();
    const shown = sortVessels(query
      ? vessels.filter((v) => `${v.name || ""} ${v.mmsi}`.toLowerCase().includes(query))
      : vessels, state.vesselSort);
    const loading = loadStatus.isPending("ships") && !state.vessels.length;
    el.vesselCount.textContent = loading ? "…" : String(shown.length);
    el.vesselCount.title = loading
      ? "Loading ships…"
      : query
        ? `${shown.length} of ${vessels.length} vessels in the list`
        : `${vessels.length} of ${state.vessels.length} vessels shown`;
    el.vesselList.setAttribute("aria-busy", String(loading));

    if (!shown.length) {
      const empty = document.createElement("li");
      if (loading) {
        empty.className = "list-loading";
        empty.innerHTML = `<span class="spinner" aria-hidden="true"></span> Loading ships…`;
      } else {
        empty.innerHTML = query
          ? "No vessels match the vessel search."
          : "No vessels match the current filters. Run <code>go run ./cmd/ais-scope ingest</code> or reset filters.";
      }
      el.vesselList.replaceChildren(empty);
      vesselRows.clear();
      return;
    }

    const wanted = new Set(shown.map((v) => v.mmsi));
    for (const [mmsi, row] of vesselRows) {
      if (!wanted.has(mmsi)) {
        row.li.remove();
        vesselRows.delete(mmsi);
      }
    }
    for (const child of [...el.vesselList.children]) {
      if (!vesselRows.has(Number(child.dataset.mmsi))) child.remove();
    }

    for (let index = 0; index < shown.length; index++) {
      const v = shown[index];
      let row = vesselRows.get(v.mmsi);
      if (!row) {
        const li = document.createElement("li");
        li.tabIndex = 0;
        li.dataset.mmsi = String(v.mmsi);
        row = { li, mmsi: v.mmsi, html: "" };
        const choose = () => {
          const vessel = state.vessels.find((item) => item.mmsi === row.mmsi);
          if (!vessel) return;
          if (row.mmsi === state.selected && state.track.length) {
            const last = state.track[state.track.length - 1];
            centerOn(project(Number(last[0]), Number(last[1])));
          } else {
            const anchor = project(Number(vessel.lon), Number(vessel.lat));
            selectVessel(row.mmsi, true, anchor);
          }
        };
        li.addEventListener("click", choose);
        li.addEventListener("keydown", (event) => {
          if (event.key === "Enter" || event.key === " ") {
            event.preventDefault();
            choose();
          }
        });
        vesselRows.set(row.mmsi, row);
      }
      const html = vesselRowContent(v);
      if (row.html !== html) {
        row.li.innerHTML = html;
        row.html = html;
      }
      row.li.classList.toggle("selected", v.mmsi === state.selected);
      const current = el.vesselList.children[index];
      if (current !== row.li) el.vesselList.insertBefore(row.li, current || null);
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
    syncScene();
  }

  // The scene is derived directly from state, so changing the selection only
  // needs one rebuild instead of mutating hundreds of DOM nodes.
  function updateFlaggedSelection() {
    syncScene();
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
  // type dropdown so a reviewer can narrow the two lists independently. Both
  // lists are ranked by significance (or severity) and recency; the lower one
  // is also grouped by detector family (incident-priority.js).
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
      flagged: rankFlagged(
        groups.flagged.filter((item) => hasIncidentCode(item, state.filters.eventType)), incidentsOf),
      "flagged-low": rankFlagged(
        groups["flagged-low"].filter((item) => hasIncidentCode(item, state.filters.eventTypeLow)), incidentsOf),
    };
    const loading = loadStatus.isPending("incidents") && !state.flagged.length;
    for (const [tab, countEl] of [["flagged", el.flaggedCount], ["flagged-low", el.flaggedCountLow]]) {
      const pending = shown[tab].filter((item) => !item.reviewed).length;
      countEl.textContent = loading ? "…" : String(pending);
      countEl.parentElement.classList.toggle("empty", !loading && pending === 0);
    }
    el.flaggedList.setAttribute("aria-busy", String(loading));
    el.flaggedListLow.setAttribute("aria-busy", String(loading));
    renderFlaggedPanel(el.flaggedList, shown.flagged, "high");
    renderFlaggedPanel(el.flaggedListLow, shown["flagged-low"], "lower", true);
  }

  function renderFlaggedPanel(list, items, priority, byFamily = false) {
    list.replaceChildren();
    if (!items.length) {
      const empty = document.createElement("li");
      if (loadStatus.isPending("incidents") && !state.flagged.length) {
        empty.className = "list-loading";
        empty.innerHTML = `<span class="spinner" aria-hidden="true"></span> Loading incidents…`;
      } else {
        empty.textContent = state.flagged.length
          ? `No ${priority}-priority flagged tracks match the current filters.`
          : "No flagged tracks in the stored window.";
      }
      list.append(empty);
      return;
    }
    const sections = byFamily ? groupByFamily(items, incidentsOf) : [{ items }];
    for (const section of sections) {
      if (section.label) {
        const head = document.createElement("li");
        head.className = "list-group-head";
        const pending = section.items.filter((item) => !item.reviewed).length;
        head.innerHTML = `${h(section.label)} <span class="count">${section.items.length}</span>` +
          (pending !== section.items.length ? ` <span class="muted">${pending} pending</span>` : "");
        list.append(head);
      }
      for (const item of section.items) list.append(flaggedRow(item));
    }
  }

  function flaggedRow(item) {
    const incidents = incidentsOf(item);
    const lead = leadIncident(incidents);
    const significance = Number.isFinite(lead?.significance) ? lead.significance : null;
    const li = document.createElement("li");
    li.tabIndex = 0;
    li.className = `${item.reviewed ? "reviewed" : "pending"}${item.mmsi === state.selected ? " selected" : ""}`;
    li.innerHTML =
      (significance !== null
        ? `<span class="severity">sig ${h(significance)}</span> · `
        : `<span class="severity">sev ${h(item.max_severity ?? "—")}</span> · `) +
      (item.reviewed
        ? `<span class="reviewed-label">✓ reviewed</span>`
        : `<span class="severity">pending review</span>`) + `<br>` +
      `<span class="flag">${h(item.flag_emoji)}</span> ` +
      `<strong>${h(item.name || "(unnamed)")}</strong><br>` +
      `<span class="mmsi">${h(item.mmsi)} · ${h(item.country_name || item.flag)}</span><br>` +
      `<span class="flags">${incidents.length} incident(s) · top ` +
      `<span class="incident-type">${h(lead?.code || "—")}</span>${relatedCodeChips(lead)} · ` +
      `${h(fmtTime(lead?.ended_at || lead?.started_at))}</span>`;
    const choose = () => {
      if (item.mmsi === state.selected && state.track.length) {
        if (lead) {
          state.highlighted = { ...lead, mmsi: item.mmsi };
          renderTrack();
          focusIncident(lead);
        } else {
          fitTrack();
        }
        return;
      }
      selectFlagged(item, lead).catch((err) => console.warn("flagged track selection failed", err));
    };
    li.addEventListener("click", choose);
    li.addEventListener("keydown", (event) => {
      if (event.key === "Enter" || event.key === " ") {
        event.preventDefault();
        choose();
      }
    });
    return li;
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
    try {
      markReviewed(state.selected);
    } catch (err) {
      console.warn("dismiss failed", err);
    }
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
    return withLoad("detail", "vessel detail", async () => {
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
    });
  }

  // The explicit "Fit track" action changes zoom; ordinary selections do not.
  function focusSelectedVessel() {
    if (state.selected === null) return;
    if (state.track.length) fitTrack();
    else if (state.detail.fix) {
      centerOn(project(Number(state.detail.fix.lon), Number(state.detail.fix.lat)));
    }
  }

  // Show the panel immediately on a click; on a slow server the old behaviour
  // left no visible response until every detail request had finished.
  function showDetailLoading(mmsi) {
    el.detail.hidden = false;
    el.detailFields.innerHTML =
      `<div class="detail-loading"><span class="spinner" aria-hidden="true"></span>` +
      `Loading detail, track and incidents for MMSI ${h(mmsi)}…</div>`;
    el.anomalyList.innerHTML =
      `<li class="list-loading"><span class="spinner" aria-hidden="true"></span>` +
      `Loading incidents…</li>`;
    el.dismissIncidents.hidden = true;
    el.expandIncidents.hidden = true;
    el.pointControls.hidden = true;
    el.pastWarning.hidden = true;
  }

  async function selectVessel(mmsi, focus = true, anchor = null) {
    const token = ++selectionToken;
    state.selected = mmsi;
    state.selectedPoint = null;
    state.highlighted = null;
    saveState();
    renderVessels();
    updateFlaggedSelection();
    renderFlaggedList();
    showDetailLoading(mmsi);
    try {
      const detail = await loadSelection(mmsi, token);
      if (!detail || token !== selectionToken || state.selected !== mmsi) return null;
      if (focus) {
        // Keep the current zoom and centre on the thing the user clicked. Most
        // confusion came from auto-fitting a long track after a point click.
        const last = state.track[state.track.length - 1];
        const point = anchor || (last
          ? project(Number(last[0]), Number(last[1]))
          : detail.fix ? project(Number(detail.fix.lon), Number(detail.fix.lat)) : null);
        centerOn(point);
      }
      return detail;
    } catch (err) {
      if (token !== selectionToken) return null;
      el.detail.hidden = false;
      state.selectedPoint = null;
      el.pointControls.hidden = true;
      el.pastWarning.hidden = true;
      el.detailFields.innerHTML = `<dl><dt>Error</dt><dd>${h(err.message)}</dd></dl>`;
      el.anomalyList.replaceChildren();
      el.expandIncidents.hidden = true;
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
      if (isPhoneLayout()) setSheetOpen(true);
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
        `<span class="code">${h(a.code)}</span>${relatedCodeChips(a)} · severity ${h(a.severity)} · confidence ${h(a.confidence)}` +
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
    syncScene();
  }

  // --- interaction ----------------------------------------------------------
  let press = null;
  let drag = null;
  let ignoreClick = false;
  let suppressTimer = null;
  const DRAG_THRESHOLD = 4;
  const pointers = new Map();
  let pinch = null;
  let hoverFrame = 0;
  let hoverPoint = null;

  function queueHover(clientX, clientY) {
    hoverPoint = { clientX, clientY };
    if (hoverFrame) return;
    hoverFrame = requestAnimationFrame(() => {
      hoverFrame = 0;
      if (!hoverPoint) return;
      renderer.refreshGeometry();
      renderer.setHover(renderer.pick(hoverPoint.clientX, hoverPoint.clientY),
        hoverPoint.clientX, hoverPoint.clientY);
    });
  }

  function cancelHover() {
    hoverPoint = null;
    if (hoverFrame) cancelAnimationFrame(hoverFrame);
    hoverFrame = 0;
    renderer.hideTooltip();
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

  // Synthetic events and older mobile browsers do not always expose an active
  // pointer for capture. Capture is only a robustness aid; pan/pinch must keep
  // working even when it is unavailable.
  function capturePointer(id) {
    if (el.map.hasPointerCapture(id)) return;
    try {
      el.map.setPointerCapture(id);
    } catch (err) {
      console.debug("pointer capture unavailable", err);
    }
  }

  // Every canvas feature carries the data needed to handle its own click. The
  // renderer only answers "what is here?"; application state decides what the
  // click means, so focus behaviour is consistent with sidebar clicks.
  function handleMapPick(pick) {
    if (ignoreClick || !pick) {
      deselect();
      return;
    }
    if (pick.kind === "point") {
      selectTrackPoint(pick.index);
      centerOn(pick.point);
      return;
    }
    if (pick.kind === "cluster") {
      // Zoom onto the grouped markers; the cluster splits at the new level.
      const b = pick.bounds;
      const spread = Math.max(b.maxX - b.minX, (b.maxY - b.minY) * W / H) * 1.6;
      focusProjected(pick, Math.min(state.view.w / 2.5, Math.max(spread, MIN_VIEW_W)));
      return;
    }
    if (pick.kind === "zone") {
      // A zone has no vessel to select; zoom in on it instead.
      focusProjected(pick, INCIDENT_MIN_VIEW_W);
      return;
    }
    if (pick.kind === "incident") {
      selectVessel(pick.mmsi, false).then((detail) => {
        if (!detail) return;
        state.highlighted = pick;
        renderTrack();
        focusIncident(pick);
      }).catch((err) => console.warn("incident selection failed", err));
      return;
    }
    if (pick.kind === "vessel") {
      if (pick.mmsi === state.selected && state.track.length) centerOn(pick);
      else selectVessel(pick.mmsi, true, pick);
      return;
    }
    if (pick.kind === "flagged") {
      selectVessel(pick.mmsi, true, pick.clickPoint).catch((err) =>
        console.warn("flagged track selection failed", err));
      return;
    }
    if (pick.kind === "track") {
      fitTrack();
    }
  }

  el.map.addEventListener("pointerdown", (event) => {
    if (event.pointerType === "mouse" && event.button !== 0) return;
    cancelHover();
    renderer.refreshGeometry();
    pointers.set(event.pointerId, { x: event.clientX, y: event.clientY });
    if (pointers.size === 1) {
      press = {
        id: event.pointerId,
        x: event.clientX, y: event.clientY,
        vx: state.view.x, vy: state.view.y,
      };
      return;
    }
    drag = null;
    ignoreClick = true;
    clearTimeout(suppressTimer);
    for (const id of pointers.keys()) capturePointer(id);
    pinch = pinchMetrics();
  });

  el.map.addEventListener("pointermove", (event) => {
    if (!pointers.has(event.pointerId)) {
      queueHover(event.clientX, event.clientY);
      return;
    }
    pointers.set(event.pointerId, { x: event.clientX, y: event.clientY });
    cancelHover();

    if (pointers.size >= 2) {
      const next = pinchMetrics();
      if (!pinch || !next) {
        pinch = next;
        return;
      }
      if (pinch.dist > 0 && next.dist > 0) {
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
      drag = { x: press.x, y: press.y, vx: press.vx, vy: press.vy };
      capturePointer(event.pointerId);
      el.map.classList.add("dragging");
    }
    const scale = viewScale();
    state.view.x = drag.vx - (event.clientX - drag.x) / scale;
    state.view.y = drag.vy - (event.clientY - drag.y) / scale;
    applyView();
  });

  const endPress = (event) => {
    pointers.delete(event.pointerId);
    pinch = null;
    if (pointers.size === 1) {
      const [id, p] = pointers.entries().next().value;
      press = { id, x: p.x, y: p.y, vx: state.view.x, vy: state.view.y };
      drag = null;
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
    if (pointers.size === 0 && ignoreClick) {
      clearTimeout(suppressTimer);
      suppressTimer = setTimeout(() => { ignoreClick = false; }, 0);
    }
  };
  el.map.addEventListener("pointerup", endPress);
  el.map.addEventListener("pointercancel", endPress);
  el.map.addEventListener("pointerleave", cancelHover);
  el.map.addEventListener("wheel", (event) => {
    event.preventDefault();
    cancelHover();
    renderer.refreshGeometry();
    zoomAt(event.deltaY > 0 ? 1.18 : 1 / 1.18, event.clientX, event.clientY);
  }, { passive: false });

  el.map.addEventListener("click", (event) => {
    if (ignoreClick) return;
    renderer.refreshGeometry();
    handleMapPick(renderer.pick(event.clientX, event.clientY));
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
  el.focusVessel.addEventListener("click", () => {
    focusSelectedVessel();
    // On phones the sheet covers the map; drop it so the fitted track shows.
    if (isPhoneLayout()) setSheetOpen(false);
  });
  el.pointPrev.addEventListener("click", () => stepTrackPoint(-1));
  el.pointNext.addEventListener("click", () => stepTrackPoint(1));
  el.pointLatest.addEventListener("click", showLatestPoint);
  window.addEventListener("resize", () => {
    renderer.resize();
    refreshOverlays();
    fitDetailColumns();
    renderTimeTicks();
  });
  // The mobile layout scrolls the page; pointer coordinates are viewport
  // coordinates, so the cached map rectangle must follow the scroll position.
  window.addEventListener("scroll", () => {
    renderer.refreshGeometry();
    cancelHover();
  }, { passive: true });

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
    clearTimeout(state.debounce);
    state.debounce = setTimeout(() => {
      loadVessels().catch(reportVesselError);
    }, 120);
  });

  function setSliderValue(value) {
    const next = Math.max(0, Math.min(1000, Math.round(value)));
    el.slider.value = String(next);
    updateTimeLabel();
    return next;
  }

  // --- batched playback ----------------------------------------------------
  // Playback fetches /api/v1/replay/frames in batches (replay-frames.js) ahead
  // of the playhead and interpolates between frames on every animation frame.
  // Vessel metadata is fetched once per MMSI and kept across playbacks. Seeks
  // while paused still use the single-snapshot loader above.
  const playbackClock = createPlaybackClock({ speed: state.playSpeed });
  const frameStore = new FrameStore();
  const vesselMeta = new Map();
  const metaPending = new Set();
  const META_CHUNK = 500;
  // Batches to keep loaded beyond the one under the playhead. One batch is
  // ~4 s of playback at 1x, so two cover a slow Pi response even at 4x.
  const PREFETCH_AHEAD = 2;
  const LIST_REFRESH_MS = 500;
  let playbackGrid = null;
  let framesChanged = false;

  const META_FIELDS = [
    "name", "flag", "flag_emoji", "country_name", "ship_type", "ship_type_label",
    "ship_type_group", "length_m", "source",
  ];

  function rememberVesselMeta(items) {
    for (const item of items || []) {
      const meta = {};
      for (const key of META_FIELDS) meta[key] = item[key];
      vesselMeta.set(item.mmsi, meta);
    }
  }

  function placeholderMeta() {
    return {
      name: "", flag: "??", flag_emoji: "🏳", country_name: "", ship_type: null,
      ship_type_label: "Not reported", ship_type_group: "unknown", length_m: null, source: "",
    };
  }

  function requestMeta(frames) {
    const missing = [];
    for (const frame of frames) {
      for (const mmsi of frame.mmsi) {
        if (!vesselMeta.has(mmsi) && !metaPending.has(mmsi)) {
          metaPending.add(mmsi);
          missing.push(mmsi);
        }
      }
    }
    for (let i = 0; i < missing.length; i += META_CHUNK) {
      const chunk = missing.slice(i, i + META_CHUNK);
      api(`/api/v1/replay/vessels?mmsi=${chunk.join(",")}`)
        .then((data) => {
          rememberVesselMeta(data.items);
          framesChanged = true;
        })
        .catch((err) => console.warn("vessel metadata failed", err))
        .finally(() => { for (const mmsi of chunk) metaPending.delete(mmsi); });
    }
  }

  const framePrefetcher = createBatchPrefetcher((index, signal) => {
    const req = batchRequest(playbackGrid, index);
    const query = new URLSearchParams({
      bbox: `${BBOX.minLon},${BBOX.minLat},${BBOX.maxLon},${BBOX.maxLat}`,
      from: new Date(req.from).toISOString(),
      to: new Date(req.to).toISOString(),
      step: String(req.step),
      limit: "1000",
      // Changed vessels only after each batch's first frame (decodeFrames).
      delta: "1",
    });
    return api(`/api/v1/replay/frames?${query}`, { signal });
  }, (index, data) => {
    const frames = decodeFrames(data);
    frameStore.add(frames);
    requestMeta(frames);
    framesChanged = true;
  });

  // Keeps frames from earlier playbacks while the stored range is unchanged,
  // so replaying the same span costs no requests.
  function preparePlaybackGrid() {
    const grid = frameGrid(state.range.first, state.range.last);
    if (!grid || !playbackGrid || grid.first !== playbackGrid.first || grid.last !== playbackGrid.last) {
      framePrefetcher.reset();
      frameStore.clear();
    }
    playbackGrid = grid;
    return grid;
  }

  function playbackVessels(t) {
    const pair = frameStore.bracket(t, playbackGrid);
    if (!pair) return null;
    const positions = interpolateFrames(pair.a, pair.b, t, interpolationGapMs(playbackGrid));
    return positions.map((p) => ({ ...(vesselMeta.get(p.mmsi) || placeholderMeta()), ...p }));
  }

  function setBuffering(playback, waiting, now) {
    if (playback.buffering === waiting) return;
    playback.buffering = waiting;
    if (waiting) {
      playbackClock.pause(now);
      loadStatus.start("ships", "ships");
    } else {
      playbackClock.resume(now);
      loadStatus.finish("ships");
    }
  }

  function stopPlayback() {
    const playback = state.playback;
    if (playback) {
      cancelAnimationFrame(playback.frame);
      if (playback.buffering) loadStatus.finish("ships");
      playbackClock.pause(performance.now());
    }
    state.playback = null;
    el.play.textContent = "Play";
    el.play.setAttribute("aria-label", "Play replay");
    saveState();
  }

  // Playback speed (the clock allows 0.25x-8x). It keeps the playhead where
  // it is and changes the pace from now on.
  function setPlaybackSpeed(speed) {
    const next = playbackClock.setSpeed(speed, performance.now());
    state.playSpeed = next;
    saveState();
    return next;
  }
  el.playSpeed.addEventListener("change", () => {
    el.playSpeed.value = String(setPlaybackSpeed(Number(el.playSpeed.value)));
  });
  window.aisScopePlayback = { setSpeed: setPlaybackSpeed, get speed() { return playbackClock.speed; } };

  function playbackStep(now) {
    const playback = state.playback;
    if (!playback) return;
    const grid = playbackGrid;
    const value = playbackClock.value(now);
    playback.value = value;
    setSliderValue(value);
    const t = grid.first + (grid.last - grid.first) * (value / 1000);
    const b = batchIndexFor(grid, t);
    const wanted = [];
    for (let i = b; i <= b + PREFETCH_AHEAD && i < batchCount(grid); i++) wanted.push(i);
    framePrefetcher.ensure(wanted);

    const vessels = playbackVessels(t);
    setBuffering(playback, !vessels, now);
    if (vessels) {
      state.vessels = vessels;
      if (framesChanged) {
        framesChanged = false;
        refreshFilterOptions();
      }
      if (now - playback.listAt >= LIST_REFRESH_MS) {
        playback.listAt = now;
        renderVesselList();
      }
      syncScene();
    }
    if (value >= 1000 && vessels) {
      stopPlayback();
      // Hand over to the authoritative snapshot at the end of the range.
      loadVessels().catch(reportVesselError);
      return;
    }
    playback.frame = requestAnimationFrame(playbackStep);
  }

  el.play.addEventListener("click", () => {
    if (state.playback) {
      stopPlayback();
      return;
    }
    if (!state.range.first || !state.range.last) return;
    const grid = preparePlaybackGrid();
    if (!grid) return;
    clearTimeout(state.debounce);
    vesselLoader.reset();
    if (Number(el.slider.value) >= 1000) setSliderValue(0);
    const from = Number(el.slider.value);
    const now = performance.now();
    playbackClock.play(from, now);
    state.playback = { value: from, frame: 0, buffering: false, listAt: -Infinity };
    el.play.textContent = "Pause";
    el.play.setAttribute("aria-label", "Pause replay");
    state.playback.frame = requestAnimationFrame(playbackStep);
  });

  el.latest.addEventListener("click", () => {
    stopPlayback();
    el.slider.value = "1000";
    updateTimeLabel();
    saveState();
    loadVessels().catch(reportVesselError);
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
      hideSmallCraft: false,
    };
    el.filterQuery.value = "";
    el.vesselSearch.value = "";
    el.flaggedType.value = "";
    el.flaggedTypeLow.value = "";
    el.filterSpeed.value = "";
    syncMaxAgeSelect();
    el.filterFlagged.checked = false;
    el.filterSmallCraft.checked = false;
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
  el.filterSmallCraft.addEventListener("change", () => {
    state.filters.hideSmallCraft = el.filterSmallCraft.checked;
    applyFilters();
  });
  el.vesselSort.addEventListener("change", () => {
    state.vesselSort = normalizeVesselSort(el.vesselSort.value);
    saveState();
    renderVesselList();
  });

  // --- phone bottom sheet ---------------------------------------------------
  // Under 700 px the sidebar is a bottom sheet over the map (styles.css). It
  // peeks with its first row visible and opens on demand or on a selection.
  const phoneQuery = window.matchMedia("(max-width: 699px)");
  function isPhoneLayout() {
    return phoneQuery.matches;
  }

  function setSheetOpen(open) {
    el.sidebar.classList.toggle("sheet-open", open);
    el.sheetToggle.setAttribute("aria-expanded", String(open));
    el.sheetToggle.textContent = open ? "Show map" : "Show list";
    if (!open) el.sidebar.scrollTop = 0;
  }

  el.sheetToggle.addEventListener("click", () =>
    setSheetOpen(!el.sidebar.classList.contains("sheet-open")));
  // A tap anywhere on the peeking sheet opens it, so the visible tab row works.
  el.sidebar.addEventListener("click", (event) => {
    if (!isPhoneLayout() || el.sidebar.classList.contains("sheet-open")) return;
    if (el.sheetToggle.contains(event.target)) return;
    setSheetOpen(true);
  });
  // Keyboard users tabbing past the toggle land in content the closed sheet
  // clips; open it so the focused control is visible.
  el.sidebar.addEventListener("focusin", (event) => {
    if (!isPhoneLayout() || el.sidebar.classList.contains("sheet-open")) return;
    if (el.sheetToggle.contains(event.target)) return;
    setSheetOpen(true);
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
    else if (isPhoneLayout() && el.sidebar.classList.contains("sheet-open")) {
      setSheetOpen(false);
      el.sheetToggle.focus();
    } else deselect();
  });

  // --- live refresh ---------------------------------------------------------
  let refreshing = false;
  let loadedVersion = null;
  function reportRefreshError(err) {
    if (!isAbortError(err)) console.warn("live refresh failed", err);
  }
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
      refreshData().catch(reportRefreshError);
    }
  }, LIVE_REFRESH_MS);
  document.addEventListener("visibilitychange", () => {
    if (document.visibilityState !== "visible") {
      // Avoid accumulating playback work in a hidden tab; the rAF clock would
      // be throttled, but the playhead would jump on return.
      clearTimeout(state.debounce);
      if (state.playback) stopPlayback();
      return;
    }
    refreshData().catch(reportRefreshError);
  });

  // --- boot -----------------------------------------------------------------
  restoreState();
  el.vesselSort.value = state.vesselSort;
  restoreLegend();
  updateTimeLabel();
  applyView();
  renderCities();
  Promise.all([
    withLoad("health", "health", () => loadHealth()),
    loadLand("/data/baltic_land.geojson").catch((err) => console.warn("shoreline load failed", err)),
    loadWater("/data/inland_water.geojson").catch((err) => console.warn("inland water load failed", err)),
    loadFlags().catch((err) => console.warn("flag load failed", err)),
    loadDetectorCatalog().catch((err) => {
      el.detectorCatalog.classList.remove("catalog-loading");
      el.detectorCatalog.textContent = `Threshold load failed: ${err.message}`;
      console.warn("threshold load failed", err);
    }),
  ])
    .then(() => {
      applySharedTime();
      return loadVessels();
    })
    .then(async () => {
      loadedVersion = state.dataVersion;
      if (state.selected !== null) {
        await selectVessel(state.selected, false)
          .catch((err) => console.warn("restore selection failed", err));
      }
      loadStatus.ready();
    })
    .catch((err) => {
      el.health.textContent = `Health error: ${err.message}`;
      el.freshness.className = "freshness error";
      el.freshnessText.textContent = "Health error";
      el.vesselList.innerHTML = `<li>Health error: ${h(err.message)}</li>`;
    });
})();
