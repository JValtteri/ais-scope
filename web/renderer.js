// Screen-space Canvas2D renderer for the AIS map.
//
// The map is drawn in two layers:
//   * basemap canvas - grid, shoreline and city labels, redrawn only when the
//     view changes;
//   * feature canvas - vessels, incident geometry and the selected track.
//
// Vessel glyphs are rasterised once into a heading/type sprite atlas. Every
// frame is then a small number of drawImage calls instead of thousands of SVG
// nodes with CSS transforms and a style recalculation. Hit testing is done from
// a projected-coordinate spatial grid; the canvases themselves never receive
// pointer events.

import { sectionedTrackRuns } from "./track-sections.js";
import {
  clusterLevel, clusterMarkers, inZone, jumpStub, jumpThreshold, levelScale, splitJumps,
} from "./map-clarity.js";

const SHIP_TYPES = [
  "cargo", "tanker", "passenger", "fishing", "tug",
  "military", "leisure", "other", "unknown",
];
const HEADING_STEPS = 72;
const SHIP_PATH = [[0, -7], [4, 6], [0, 3], [-4, 6]];
const SHIP_SPRITE_CSS = 26;
const GRID_CELL = 8;
// A flagged-track segment longer than this share of the map width is a
// position jump (~40 km on the Baltic grid). Unselected vessels draw it as a
// short stub with an arrowhead; only the selected vessel shows the full line.
const JUMP_MIN_FRACTION = 0.025;
const JUMP_STUB_PX = 16;
const JUMP_HEAD_PX = 6;
// Incident markers closer than this on screen merge into one count badge.
// Past CLUSTER_MAX_ZOOM (map width / view width) every marker is drawn alone,
// so markers that share one position still become individually clickable.
const CLUSTER_PX = 22;
const CLUSTER_MAX_ZOOM = 12;
// Stale vessels and tracks are dimmed, but every type colour stays at >= 3:1
// against water and land (WCAG non-text contrast).
const STALE_VESSEL_ALPHA = 0.65;
// A regional interference zone is about 2 km across, under a pixel at
// overview zoom; it is drawn at least this large so it stays visible.
const ZONE_MIN_PX = 10;

function readPalette() {
  const style = getComputedStyle(document.documentElement);
  const value = (name, fallback) => style.getPropertyValue(name).trim() || fallback;
  const ship = {};
  for (const type of SHIP_TYPES) ship[type] = value(`--type-${type}`, "#8fa8bb");
  return {
    bg: value("--bg", "#0c1520"),
    panel: value("--panel", "#142230"),
    line: value("--line", "#2d4356"),
    text: value("--text", "#e5eef5"),
    muted: value("--muted", "#9bb0c1"),
    accent: value("--accent", "#63c7d6"),
    accentBright: value("--accent-bright", "#9ceaff"),
    warning: value("--warning", "#f2b366"),
    danger: value("--danger", "#ef7d7d"),
    gap: value("--gap-line", "#5a7aff"),
    teleport: value("--teleport-line", "#7d7def"),
    reviewed: "#799a91",
    ship,
    landFill: value("--land-fill", "#17303a"),
    landStroke: value("--land-stroke", "#457785"),
    waterFill: value("--water-fill", "#12364a"),
    waterStroke: value("--water-stroke", "#3f7892"),
    waterLabel: value("--water-label", "#6ea3bd"),
    lowPriority: value("--low-priority", "#7fa8c9"),
    grid: "#213648",
    gridLabel: "#6d879b",
    outline: "#06131b",
    halo: "rgba(6, 19, 27, 0.92)",
  };
}

function clamp(value, min, max) {
  return Math.max(min, Math.min(max, value));
}

function emptyScene() {
  return {
    land: [], water: [], waterways: [], cities: [], waterLabels: [],
    // zones hide the jump markers stacked on them; visibleZones (default:
    // zones) are the ones drawn and picked at the replay time.
    vessels: [], flaggedTracks: [], incidents: [], zones: [], visibleZones: null,
    track: [], current: null, trackStale: false, selected: null,
    selectedPoint: null, highlight: null,
    grid: null,
  };
}

// Liang-Barsky segment clip in screen space. Stops a long track at deep zoom
// from making the canvas engine lay out hundreds of thousands of offscreen
// pixels (especially when a dash pattern is active).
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

function makeMarkerSprite(palette, kind, dpr) {
  const size = 18;
  const canvas = document.createElement("canvas");
  canvas.width = canvas.height = Math.ceil(size * dpr);
  const ctx = canvas.getContext("2d");
  ctx.scale(dpr, dpr);
  const c = size / 2;
  const colors = {
    pending: palette.warning,
    reviewed: palette.reviewed,
    selected: palette.accentBright,
    gap: palette.gap,
    teleport: palette.teleport,
    point: palette.accentBright,
    pointSelected: "#ffffff",
    start: "#7ee0a0",
  };
  ctx.fillStyle = colors[kind] || palette.warning;
  ctx.strokeStyle = palette.outline;
  ctx.lineWidth = 1;
  ctx.beginPath();
  if (kind === "point" || kind === "pointSelected" || kind === "start") {
    const r = kind === "pointSelected" ? 4.2 : kind === "start" ? 3.6 : 3.2;
    ctx.arc(c, c, r, 0, Math.PI * 2);
  } else if (kind === "jumpEnd") {
    // Hollow ring: the destination of a jump drawn as a stub.
    ctx.strokeStyle = palette.teleport;
    ctx.lineWidth = 1.6;
    ctx.arc(c, c, 3.4, 0, Math.PI * 2);
    ctx.fillStyle = palette.outline;
  } else if (kind === "gap" || kind === "teleport") {
    ctx.moveTo(c, c - 5);
    ctx.lineTo(c + 5, c);
    ctx.lineTo(c, c + 5);
    ctx.lineTo(c - 5, c);
    ctx.closePath();
  } else {
    // Pending/reviewed/selected incidents use a dot inside a dark ring, which
    // reads more clearly than a triangle at the 4 px size used at wide zoom.
    ctx.arc(c, c, 3.8, 0, Math.PI * 2);
  }
  ctx.fill();
  ctx.stroke();
  return { canvas, size };
}

export class MapRenderer {
  constructor(options) {
    this.stage = options.stage;
    this.map = options.map;
    this.basemapCanvas = options.basemapCanvas;
    this.featureCanvas = options.featureCanvas;
    this.tooltip = options.tooltip;

    this.palette = readPalette();
    this.scene = emptyScene();
    this.view = { x: 0, y: 0, w: 800, h: 600 };
    this.rect = { left: 0, top: 0, width: 0, height: 0 };
    this.width = 0;
    this.height = 0;
    this.dpr = 1;
    this.frame = 0;
    // The basemap only changes with the view, canvas size, or static geometry.
    // Playback refreshes vessels without touching any of those.
    this.baseKey = null;
    // Drawing hot loops reuse these objects. toScreen() still returns a fresh
    // point for callers that need to retain one.
    this.transformCache = { scale: 1, offX: 0, offY: 0 };
    this.scratch = [{ x: 0, y: 0 }, { x: 0, y: 0 }, { x: 0, y: 0 }];
    this.vesselGrid = new Map();
    this.pointGrid = new Map();
    this.lineGrid = new Map();
    this.pickLines = [];
    this.pointHits = [];
    // Unselected flagged tracks split into ordinary pieces and jump stubs;
    // rebuilt only when the flagged scene changes.
    this.flaggedLayout = { source: null, width: undefined, tracks: [], jumpGroups: [] };
    // Incident clusters for one zoom level; rebuilt on a zoom-level or
    // incident-array change, never on pan or vessel refresh.
    this.clusterCache = { incidents: null, level: NaN, items: [], grid: new Map() };
    this.stub = { x: 0, y: 0, ux: 0, uy: 0, full: false, length: 0 };

    this.baseCtx = this.basemapCanvas.getContext("2d");
    this.ctx = this.featureCanvas.getContext("2d");

    this.buildSprites();
    this.resizeObserver = new ResizeObserver(() => this.resize());
    this.resizeObserver.observe(this.stage);
    this.resize();
  }

  // --- setup ---------------------------------------------------------------

  buildSprites() {
    const dpr = this.dpr || 1;
    const cell = Math.ceil(SHIP_SPRITE_CSS * dpr);
    const atlas = document.createElement("canvas");
    atlas.width = cell * HEADING_STEPS;
    atlas.height = cell * SHIP_TYPES.length;
    const ctx = atlas.getContext("2d");

    for (let typeIndex = 0; typeIndex < SHIP_TYPES.length; typeIndex++) {
      const type = SHIP_TYPES[typeIndex];
      for (let heading = 0; heading < HEADING_STEPS; heading++) {
        ctx.save();
        ctx.translate(heading * cell + cell / 2, typeIndex * cell + cell / 2);
        ctx.rotate((heading * Math.PI * 2) / HEADING_STEPS);
        // The SVG glyph was 1.5x its local path. Bake that into the sprite so a
        // frame is a plain drawImage with no per-ship path or transform.
        ctx.scale(1.5 * dpr, 1.5 * dpr);
        ctx.beginPath();
        ctx.moveTo(SHIP_PATH[0][0], SHIP_PATH[0][1]);
        for (let i = 1; i < SHIP_PATH.length; i++) ctx.lineTo(SHIP_PATH[i][0], SHIP_PATH[i][1]);
        ctx.closePath();
        ctx.fillStyle = this.palette.ship[type] || this.palette.ship.other;
        ctx.strokeStyle = this.palette.outline;
        ctx.lineJoin = "miter";
        ctx.lineWidth = 1 / 1.5;
        ctx.fill();
        ctx.stroke();
        ctx.restore();
      }
    }
    this.shipAtlas = { canvas: atlas, cell, dpr };
    this.sprites = {};
    for (const kind of [
      "pending", "reviewed", "selected", "gap", "teleport",
      "point", "pointSelected", "start", "jumpEnd",
    ]) {
      this.sprites[kind] = makeMarkerSprite(this.palette, kind, dpr);
    }
    this.badgeSprites = new Map();
  }

  // Count badges are rasterised once per (style, label) and reused.
  badgeSprite(markerKind, count) {
    const label = count > 99 ? "99+" : String(count);
    const key = `${markerKind}|${label}`;
    let sprite = this.badgeSprites.get(key);
    if (sprite) return sprite;
    const dpr = this.dpr || 1;
    const size = label.length > 2 ? 30 : 24;
    const canvas = document.createElement("canvas");
    canvas.width = canvas.height = Math.ceil(size * dpr);
    const ctx = canvas.getContext("2d");
    ctx.scale(dpr, dpr);
    const colors = {
      pending: this.palette.warning, reviewed: this.palette.reviewed,
      gap: this.palette.gap, teleport: this.palette.teleport,
    };
    const c = size / 2;
    ctx.beginPath();
    ctx.arc(c, c, c - 1.5, 0, Math.PI * 2);
    ctx.fillStyle = this.palette.outline;
    ctx.fill();
    ctx.lineWidth = 2;
    ctx.strokeStyle = colors[markerKind] || this.palette.warning;
    ctx.stroke();
    ctx.fillStyle = this.palette.text;
    ctx.font = "700 11px system-ui, sans-serif";
    ctx.textAlign = "center";
    ctx.textBaseline = "middle";
    ctx.fillText(label, c, c + 0.5);
    sprite = { canvas, size };
    this.badgeSprites.set(key, sprite);
    return sprite;
  }

  resize() {
    const dpr = clamp(window.devicePixelRatio || 1, 1, 3);
    // The canvases live inside #map's content box. Measuring the stage would
    // include #map's border and shift every pointer coordinate by that border.
    const width = Math.max(1, Math.round(this.map.clientWidth));
    const height = Math.max(1, Math.round(this.map.clientHeight));
    if (width === this.width && height === this.height && dpr === this.dpr) return;
    this.width = width;
    this.height = height;
    this.dpr = dpr;
    for (const canvas of [this.basemapCanvas, this.featureCanvas]) {
      canvas.width = Math.round(width * dpr);
      canvas.height = Math.round(height * dpr);
      canvas.style.width = `${width}px`;
      canvas.style.height = `${height}px`;
    }
    this.refreshGeometry();
    this.buildSprites();
    this.baseKey = null;
    this.render();
  }

  refreshGeometry() {
    // Get this from the canvas itself: absolute canvases are positioned in
    // #map's padding box, and that origin moves when the page scrolls.
    const r = this.featureCanvas.getBoundingClientRect();
    this.rect = { left: r.left, top: r.top, width: r.width, height: r.height };
  }

  setView(view) {
    this.view = { ...view };
    this.render();
  }

  setScene(scene) {
    const previous = this.scene;
    this.scene = scene || emptyScene();
    let staticChanged = !previous || !previous.grid;
    for (const key of ["grid", "land", "water", "waterways", "cities", "waterLabels"]) {
      if (this.scene[key] !== previous?.[key]) staticChanged = true;
    }
    if (staticChanged) this.baseKey = null;
    const pickingChanged = !previous ||
      ["vessels", "incidents", "track", "flaggedTracks", "selected", "zones", "visibleZones"].some(
        (key) => this.scene[key] !== previous[key]);
    if (pickingChanged) this.buildPickIndex();
    this.render();
  }

  // --- coordinate helpers --------------------------------------------------

  // Returns a shared, reused object. Callers must consume it synchronously;
  // setView()/resize() overwrite the same fields on the next frame.
  transform() {
    const v = this.view;
    const t = this.transformCache;
    t.scale = Math.max(this.width / v.w, this.height / v.h) || 1;
    t.offX = (this.width - v.w * t.scale) / 2;
    t.offY = (this.height - v.h * t.scale) / 2;
    return t;
  }

  toScreen(point, t = this.transform(), out) {
    const target = out || {};
    target.x = (point.x - this.view.x) * t.scale + t.offX;
    target.y = (point.y - this.view.y) * t.scale + t.offY;
    return target;
  }

  clientToView(clientX, clientY) {
    const t = this.transform();
    return {
      x: this.view.x + (clientX - this.rect.left - t.offX) / t.scale,
      y: this.view.y + (clientY - this.rect.top - t.offY) / t.scale,
    };
  }

  // --- picking -------------------------------------------------------------

  static cellKey(cx, cy) {
    return `${cx},${cy}`;
  }

  static addToGrid(grid, item) {
    const cx = Math.floor(item.x / GRID_CELL);
    const cy = Math.floor(item.y / GRID_CELL);
    const key = MapRenderer.cellKey(cx, cy);
    let bucket = grid.get(key);
    if (!bucket) {
      bucket = [];
      grid.set(key, bucket);
    }
    bucket.push(item);
  }

  static queryGrid(grid, x, y, radius) {
    const out = [];
    const cx = Math.floor(x / GRID_CELL);
    const cy = Math.floor(y / GRID_CELL);
    const span = Math.max(1, Math.ceil(radius / GRID_CELL));
    for (let ix = cx - span; ix <= cx + span; ix++) {
      for (let iy = cy - span; iy <= cy + span; iy++) {
        const bucket = grid.get(MapRenderer.cellKey(ix, iy));
        if (bucket) out.push(...bucket);
      }
    }
    return out;
  }

  buildPickIndex() {
    this.vesselGrid = new Map();
    this.pointGrid = new Map();
    this.lineGrid = new Map();
    this.pickLines = [];
    this.pointHits = [];
    const scene = this.scene;

    for (const vessel of scene.vessels) {
      if (Number.isFinite(vessel.x) && Number.isFinite(vessel.y)) {
        MapRenderer.addToGrid(this.vesselGrid, vessel);
      }
    }
    // Incident picking goes through the per-zoom cluster grid (incidentItems).
    for (const [position, point] of scene.track.entries()) {
      if (!Number.isFinite(point.x) || !Number.isFinite(point.y)) continue;
      const index = Number.isFinite(point.index) ? point.index : position;
      const hit = { kind: "point", x: point.x, y: point.y, index, point };
      this.pointHits.push(hit);
      MapRenderer.addToGrid(this.pointGrid, hit);
    }
    // Vessel refreshes also rebuild the pick index; the jump split only
    // depends on the flagged tracks, so keep it while that array is the same.
    if (this.flaggedLayout.source !== scene.flaggedTracks ||
        this.flaggedLayout.zones !== scene.zones ||
        this.flaggedLayout.width !== scene.grid?.W) {
      this.flaggedLayout = this.buildFlaggedLayout(scene);
    }
    for (const { track, pieces } of this.flaggedLayout.tracks) {
      const line = {
        kind: "flagged", mmsi: track.mmsi,
        anomaly: track.anomaly, points: track.points,
      };
      this.pickLines.push(line);
      // Index only the drawn pieces: an invisible full-length jump line must
      // not catch hovers across the map.
      for (const points of pieces) this.indexLine(line, points);
    }
    if (scene.track.length >= 2) {
      const line = {
        kind: "track", mmsi: scene.selected, points: scene.track,
      };
      this.pickLines.push(line);
      this.indexLine(line);
    }
  }

  // Lines are rasterised into projected-coordinate cells once per scene. A
  // hover then checks only the segments crossing the cells under the cursor,
  // even when the Baltic scene contains tens of thousands of flagged points.
  indexLine(line, points = line.points) {
    let previous = null;
    for (const point of points) {
      if (!Number.isFinite(point.x) || !Number.isFinite(point.y)) continue;
      if (previous) this.indexSegment({ line, a: previous, b: point });
      previous = point;
    }
  }

  indexSegment(segment) {
    let x = Math.floor(segment.a.x / GRID_CELL);
    let y = Math.floor(segment.a.y / GRID_CELL);
    const endX = Math.floor(segment.b.x / GRID_CELL);
    const endY = Math.floor(segment.b.y / GRID_CELL);
    const dx = Math.abs(endX - x);
    const dy = Math.abs(endY - y);
    const stepX = x < endX ? 1 : -1;
    const stepY = y < endY ? 1 : -1;
    let err = dx - dy;
    // A pathological teleport should never be able to monopolise a frame.
    for (let guard = 0; guard < 4096; guard++) {
      const key = MapRenderer.cellKey(x, y);
      let bucket = this.lineGrid.get(key);
      if (!bucket) {
        bucket = [];
        this.lineGrid.set(key, bucket);
      }
      bucket.push(segment);
      if (x === endX && y === endY) return;
      const twice = 2 * err;
      if (twice > -dy) { err -= dy; x += stepX; }
      if (twice < dx) { err += dx; y += stepY; }
    }
  }

  buildFlaggedLayout(scene) {
    const minLength = (scene.grid?.W || 800) * JUMP_MIN_FRACTION;
    const tracks = [];
    const groups = new Map();
    const zones = scene.zones || [];
    for (const track of scene.flaggedTracks) {
      if (track.points.length < 2) continue;
      const threshold = jumpThreshold(track.section, minLength);
      if (threshold === Infinity) {
        tracks.push({ track, pieces: [track.points] });
        continue;
      }
      const { pieces, jumps } = splitJumps(track.points, threshold);
      tracks.push({ track, pieces });
      if (track.selected || !jumps.length) continue;
      let group = groups.get(track.section);
      if (!group) groups.set(track.section, (group = { section: track.section, jumps: [] }));
      for (const jump of jumps) {
        // The zone circle stands for every jump into or out of it: dozens of
        // rings and stubs stacked on one spoofing sink say nothing more.
        if (zones.length) {
          jump.hideEnd = inZone(zones, jump.b);
          jump.hideStub = inZone(zones, jump.a);
          if (jump.hideEnd && jump.hideStub) continue;
        }
        group.jumps.push(jump);
      }
    }
    return {
      source: scene.flaggedTracks, zones: scene.zones, width: scene.grid?.W,
      tracks, jumpGroups: [...groups.values()],
    };
  }

  incidentItems(t) {
    const cache = this.clusterCache;
    const zoom = (this.scene.grid?.W || 800) / this.view.w;
    const level = zoom >= CLUSTER_MAX_ZOOM ? Infinity : clusterLevel(t.scale);
    if (cache.incidents === this.scene.incidents && cache.level === level) return cache;
    const radius = level === Infinity ? 0 : CLUSTER_PX / levelScale(level);
    cache.items = clusterMarkers(
      this.scene.incidents, radius,
      (incident) => this.incidentSpriteKind(incident),
      (incident) => Boolean(incident.selected));
    cache.grid = new Map();
    for (const item of cache.items) {
      if (item.kind === "cluster") {
        item.label = `${item.count} incidents here · click to zoom in`;
      }
      MapRenderer.addToGrid(cache.grid, item);
    }
    cache.incidents = this.scene.incidents;
    cache.level = level;
    return cache;
  }

  static distanceToSegment(px, py, a, b) {
    const dx = b.x - a.x, dy = b.y - a.y;
    const lengthSq = dx * dx + dy * dy;
    const t = lengthSq === 0 ? 0 : clamp(((px - a.x) * dx + (py - a.y) * dy) / lengthSq, 0, 1);
    return Math.hypot(px - (a.x + t * dx), py - (a.y + t * dy));
  }

  pick(clientX, clientY) {
    if (!this.width || !this.height) return null;
    if (clientX < this.rect.left || clientX > this.rect.left + this.width ||
        clientY < this.rect.top || clientY > this.rect.top + this.height) return null;
    const t = this.transform();
    const viewPoint = this.clientToView(clientX, clientY);
    const sx = clientX - this.rect.left;
    const sy = clientY - this.rect.top;
    const radiusUnits = 14 / t.scale;
    let best = null;
    let bestScore = Infinity;

    const consider = (candidate, radiusPx, bonus) => {
      const screen = this.toScreen(candidate, t);
      const distance = Math.hypot(screen.x - sx, screen.y - sy);
      if (distance > radiusPx) return;
      const score = distance - bonus;
      if (score < bestScore) {
        bestScore = score;
        best = candidate;
      }
    };

    for (const hit of MapRenderer.queryGrid(this.pointGrid, viewPoint.x, viewPoint.y, radiusUnits)) {
      consider(hit, 7, 2);
    }
    for (const zone of this.visibleZones()) {
      consider(zone, Math.max(zone.r * t.scale, ZONE_MIN_PX) + 4, 0);
    }
    const incidentGrid = this.incidentItems(t).grid;
    for (const item of MapRenderer.queryGrid(incidentGrid, viewPoint.x, viewPoint.y, radiusUnits)) {
      consider(item, item.kind === "cluster" ? 14 : 11, 6);
    }
    // A vessel and its newest track point share a location. Give the vessel a
    // stronger preference so clicking the ship fits its track instead of
    // silently selecting a point the user cannot distinguish from it.
    for (const vessel of MapRenderer.queryGrid(this.vesselGrid, viewPoint.x, viewPoint.y, radiusUnits)) {
      consider(vessel, 12, 9);
    }
    if (!best) {
      const seen = new Set();
      for (const segment of MapRenderer.queryGrid(this.lineGrid, viewPoint.x, viewPoint.y, radiusUnits)) {
        if (seen.has(segment)) continue;
        seen.add(segment);
        const a = this.toScreen(segment.a, t);
        const b = this.toScreen(segment.b, t);
        const distance = MapRenderer.distanceToSegment(sx, sy, a, b);
        if (distance <= 8 && distance < bestScore) {
          bestScore = distance;
          best = segment.line;
        }
      }
    }
    if (best) best.clickPoint = viewPoint;
    return best || null;
  }

  setHover(pick, clientX, clientY) {
    this.map.classList.toggle("hit-target", Boolean(pick));
    // Labels are built on demand and memoised on the pick object; scene syncs
    // must not format timestamps for features the user never hovers.
    let label = pick && pick.label;
    if (!label && pick && typeof this.scene?.labelFor === "function") {
      label = this.scene.labelFor(pick);
      pick.label = label;
    }
    if (!label) {
      this.tooltip.hidden = true;
      return;
    }
    this.tooltip.textContent = label;
    this.tooltip.hidden = false;
    // The tooltip is capped by CSS; use that bound instead of reading
    // offsetWidth on every pointer move, which forces a synchronous layout.
    const tipWidth = Math.min(this.width * 0.8, 384);
    const x = clamp(clientX - this.rect.left + 14, 6, Math.max(6, this.width - tipWidth - 6));
    const y = clamp(clientY - this.rect.top + 14, 6, Math.max(6, this.height - 80));
    this.tooltip.style.transform = `translate(${x}px, ${y}px)`;
  }

  hideTooltip() {
    this.tooltip.hidden = true;
    this.map.classList.remove("hit-target");
  }

  // --- drawing -------------------------------------------------------------

  render() {
    if (this.frame) return;
    this.frame = requestAnimationFrame(() => {
      this.frame = 0;
      this.draw();
    });
  }

  draw() {
    if (!this.width || !this.height) return;
    const dpr = this.dpr;
    const t = this.transform();
    const base = this.baseCtx;
    const ctx = this.ctx;

    // Pan changes the basemap even when zoom and canvas size stay the same.
    const nextBaseKey = [
      this.width, this.height, dpr,
      this.view.x, this.view.y, t.scale, t.offX, t.offY,
    ].join("|");
    if (this.baseKey !== nextBaseKey) {
      base.setTransform(dpr, 0, 0, dpr, 0, 0);
      base.clearRect(0, 0, this.width, this.height);
      base.fillStyle = this.palette.bg;
      base.fillRect(0, 0, this.width, this.height);
      this.drawGrid(base, t);
      this.drawLand(base, t);
      this.drawWater(base, t);
      this.drawWaterways(base, t);
      this.drawWaterLabels(base, t);
      this.drawCities(base, t);
      this.baseKey = nextBaseKey;
    }

    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    ctx.clearRect(0, 0, this.width, this.height);
    this.drawZones(ctx, t);
    this.drawFlaggedTracks(ctx, t);
    this.drawSelectedTrack(ctx, t);
    this.drawTrackPoints(ctx, t);
    this.drawIncidents(ctx, t);
    this.drawVessels(ctx, t);
    this.drawSelection(ctx, t);
    this.drawCurrent(ctx, t);
  }

  drawGrid(ctx, t) {
    const { W, H, project } = this.scene.grid || {};
    if (!project) return;
    ctx.save();
    ctx.strokeStyle = this.palette.grid;
    ctx.lineWidth = 1;
    for (let lon = 10; lon <= 35; lon += 5) {
      const p = this.toScreen(project(lon, 52.5), t);
      ctx.beginPath();
      ctx.moveTo(Math.round(p.x) + 0.5, 0);
      ctx.lineTo(Math.round(p.x) + 0.5, this.height);
      ctx.stroke();
    }
    for (let lat = 55; lat <= 65; lat += 5) {
      const p = this.toScreen(project(8.5, lat), t);
      ctx.beginPath();
      ctx.moveTo(0, Math.round(p.y) + 0.5);
      ctx.lineTo(this.width, Math.round(p.y) + 0.5);
      ctx.stroke();
    }
    ctx.font = "10px system-ui, sans-serif";
    ctx.lineWidth = 3;
    ctx.strokeStyle = this.palette.bg;
    ctx.fillStyle = this.palette.gridLabel;
    for (let lon = 10; lon <= 35; lon += 5) {
      const p = this.toScreen(project(lon, 52.5), t);
      if (p.x < -20 || p.x > this.width + 20) continue;
      ctx.strokeText(`${lon}°E`, p.x + 4, 14);
      ctx.fillText(`${lon}°E`, p.x + 4, 14);
    }
    for (let lat = 55; lat <= 65; lat += 5) {
      const p = this.toScreen(project(8.5, lat), t);
      if (p.y < -20 || p.y > this.height + 20) continue;
      ctx.strokeText(`${lat}°N`, 4, p.y - 5);
      ctx.fillText(`${lat}°N`, 4, p.y - 5);
    }
    ctx.restore();
  }

  // Path2D geometry is in projected map coordinates. Apply the same
  // view-origin subtraction as toScreen(); a bare offX/offY translation only
  // aligned the land at view.x === 0 and drifted during pan and zoom.
  applyMapTransform(ctx, t) {
    ctx.translate(t.offX - this.view.x * t.scale, t.offY - this.view.y * t.scale);
    ctx.scale(t.scale, t.scale);
  }

  drawStaticPaths(ctx, t, paths, { fill, stroke, width = 1 }) {
    if (!paths || !paths.length) return;
    ctx.save();
    this.applyMapTransform(ctx, t);
    if (fill) ctx.fillStyle = fill;
    if (stroke) ctx.strokeStyle = stroke;
    ctx.lineWidth = width / t.scale;
    ctx.lineJoin = "round";
    for (const path of paths) {
      if (fill) ctx.fill(path);
      if (stroke) ctx.stroke(path);
    }
    ctx.restore();
  }

  drawLand(ctx, t) {
    this.drawStaticPaths(ctx, t, this.scene.land, {
      fill: this.palette.landFill, stroke: this.palette.landStroke,
    });
  }

  drawWater(ctx, t) {
    // Lakes are painted after land, so holes in the land polygons do not have
    // to match the lake dataset exactly.
    this.drawStaticPaths(ctx, t, this.scene.water, {
      fill: this.palette.waterFill, stroke: this.palette.waterStroke, width: 0.8,
    });
  }

  drawWaterways(ctx, t) {
    this.drawStaticPaths(ctx, t, this.scene.waterways, {
      stroke: this.palette.waterStroke, width: 1.2,
    });
  }

  labelLevel(level, threshold1, threshold2) {
    const zoom = (this.scene.grid?.W || 800) / this.view.w;
    if (level >= 2) return zoom >= threshold2;
    if (level >= 1) return zoom >= threshold1;
    return true;
  }

  drawLabels(ctx, t, labels, { color, font, italic = false, threshold1 = 1.2, threshold2 = 1.8 }) {
    ctx.save();
    ctx.font = `${italic ? "italic " : ""}${font} system-ui, sans-serif`;
    ctx.textBaseline = "alphabetic";
    for (const label of labels) {
      if (!this.labelLevel(label.level || 0, threshold1, threshold2)) continue;
      const p = this.toScreen(label, t);
      if (p.x < -60 || p.y < -20 || p.x > this.width + 60 || p.y > this.height + 20) continue;
      ctx.lineWidth = 3;
      ctx.strokeStyle = this.palette.bg;
      ctx.strokeText(label.label, p.x + 4, p.y - 3);
      ctx.fillStyle = color;
      ctx.fillText(label.label, p.x + 4, p.y - 3);
    }
    ctx.restore();
  }

  drawWaterLabels(ctx, t) {
    this.drawLabels(ctx, t, this.scene.waterLabels || [], {
      color: this.palette.waterLabel, font: "10px", italic: true,
    });
  }

  drawCities(ctx, t) {
    ctx.save();
    ctx.font = "11px system-ui, sans-serif";
    ctx.textBaseline = "alphabetic";
    for (const city of this.scene.cities) {
      if (!this.labelLevel(city.level || 0, 1.2, 1.8)) continue;
      const p = this.toScreen(city, t);
      if (p.x < -60 || p.y < -20 || p.x > this.width + 60 || p.y > this.height + 20) continue;
      ctx.fillStyle = this.palette.gridLabel;
      ctx.beginPath();
      ctx.arc(p.x, p.y, 1.6, 0, Math.PI * 2);
      ctx.fill();
      ctx.lineWidth = 3;
      ctx.strokeStyle = this.palette.bg;
      ctx.strokeText(city.label, p.x + 4, p.y - 3);
      ctx.fillStyle = "#8ea6b8";
      ctx.fillText(city.label, p.x + 4, p.y - 3);
    }
    ctx.restore();
  }

  strokeScreenPolyline(ctx, points, t, { halo, color, width, dash = [], alpha = 1, tolerance = 1.2 }) {
    if (points.length < 2) return;
    const minX = -16, minY = -16, maxX = this.width + 16, maxY = this.height + 16;
    const path = new Path2D();
    const current = this.scratch[0];
    const previous = this.scratch[1];
    const lastAdded = this.scratch[2];
    let hasPrevious = false;
    let hasLastAdded = false;
    for (const point of points) {
      this.toScreen(point, t, current);
      if (!Number.isFinite(current.x) || !Number.isFinite(current.y)) continue;
      if (hasLastAdded &&
          Math.hypot(current.x - lastAdded.x, current.y - lastAdded.y) < tolerance) continue;
      if (hasPrevious) {
        const seg = clipSegment(previous, current, minX, minY, maxX, maxY);
        if (seg) {
          path.moveTo(seg[0].x, seg[0].y);
          path.lineTo(seg[1].x, seg[1].y);
          lastAdded.x = current.x;
          lastAdded.y = current.y;
          hasLastAdded = true;
        }
      }
      previous.x = current.x;
      previous.y = current.y;
      hasPrevious = true;
    }
    ctx.save();
    ctx.globalAlpha = alpha;
    ctx.lineJoin = "round";
    ctx.lineCap = "round";
    if (halo) {
      ctx.strokeStyle = halo;
      ctx.lineWidth = width + 3;
      ctx.setLineDash([]);
      ctx.stroke(path);
    }
    ctx.strokeStyle = color;
    ctx.lineWidth = width;
    if (dash.length) ctx.setLineDash(dash);
    ctx.stroke(path);
    ctx.restore();
  }

  incidentSpriteKind(incident) {
    if (incident.selected) return "selected";
    if (incident.reviewed) return "reviewed";
    if (incident.code === "TELEPORT") return "teleport";
    if (String(incident.code || "").startsWith("GAP_")) return "gap";
    return "pending";
  }

  // Every section gets exactly one style. A selected vessel keeps the incident
  // colour on anomalous runs and uses the solid accent line everywhere else.
  trackStyle(section, selected, stale = false) {
    if (!section) {
      return {
        color: this.palette.accentBright, dash: [], width: 2.6,
        alpha: stale ? STALE_VESSEL_ALPHA : 1,
      };
    }
    const color = section === "teleport" ? this.palette.teleport
      : section === "gap" ? this.palette.gap
        : section === "reviewed" ? this.palette.reviewed : this.palette.danger;
    return {
      color,
      dash: section === "reviewed" ? [6, 4] : [9, 5],
      width: selected ? 2.9 : 2.2,
      alpha: section === "reviewed" ? (selected ? 0.9 : 0.7) : (selected ? 1 : 0.95),
    };
  }

  strokeSection(ctx, points, t, section, selected, stale = false) {
    if (points.length < 2) return;
    const style = this.trackStyle(section, selected, stale);
    this.strokeScreenPolyline(ctx, points, t, {
      halo: this.palette.halo,
      color: style.color,
      width: style.width,
      dash: style.dash,
      alpha: style.alpha,
      tolerance: 1.1,
    });
  }

  drawFlaggedTracks(ctx, t) {
    for (const { track, pieces } of this.flaggedLayout.tracks) {
      // The selected track owns its classified runs; painting its flagged
      // sections here as well would put a second dash under the selected one.
      if (track.selected) continue;
      for (const points of pieces) this.strokeSection(ctx, points, t, track.section, false);
    }
    for (const group of this.flaggedLayout.jumpGroups) this.drawJumpStubs(ctx, t, group);
  }

  // One path per section style: a short solid stub from the jump origin, an
  // arrowhead pointing at the destination, and a ring on the destination.
  drawJumpStubs(ctx, t, group) {
    const style = this.trackStyle(group.section, false);
    const lines = new Path2D();
    const heads = new Path2D();
    const a = this.scratch[0];
    const b = this.scratch[1];
    const stub = this.stub;
    const ends = this.sprites.jumpEnd;
    const w = this.width, h = this.height, m = 24;
    let drawn = 0;
    for (const jump of group.jumps) {
      this.toScreen(jump.a, t, a);
      this.toScreen(jump.b, t, b);
      if (!jump.hideEnd && b.x > -m && b.y > -m && b.x < w + m && b.y < h + m) {
        ctx.drawImage(ends.canvas, b.x - ends.size / 2, b.y - ends.size / 2, ends.size, ends.size);
      }
      if (jump.hideStub || a.x < -m || a.y < -m || a.x > w + m || a.y > h + m) continue;
      if (!jumpStub(a.x, a.y, b.x, b.y, JUMP_STUB_PX, stub)) continue;
      lines.moveTo(a.x, a.y);
      lines.lineTo(stub.x, stub.y);
      const backX = stub.x - stub.ux * JUMP_HEAD_PX;
      const backY = stub.y - stub.uy * JUMP_HEAD_PX;
      const side = JUMP_HEAD_PX * 0.6;
      heads.moveTo(stub.x + stub.ux * 2, stub.y + stub.uy * 2);
      heads.lineTo(backX - stub.uy * side, backY + stub.ux * side);
      heads.lineTo(backX + stub.uy * side, backY - stub.ux * side);
      heads.closePath();
      drawn++;
    }
    if (!drawn) return;
    ctx.save();
    ctx.globalAlpha = style.alpha;
    ctx.lineCap = "round";
    ctx.setLineDash([]);
    ctx.strokeStyle = this.palette.halo;
    ctx.lineWidth = style.width + 3;
    ctx.stroke(lines);
    ctx.lineWidth = 2;
    ctx.stroke(heads);
    ctx.strokeStyle = style.color;
    ctx.lineWidth = style.width;
    ctx.stroke(lines);
    ctx.fillStyle = style.color;
    ctx.fill(heads);
    ctx.restore();
  }

  visibleZones() {
    return this.scene.visibleZones || this.scene.zones || [];
  }

  // Regional interference zones: a translucent circle with its label (vessel
  // count and time span), under the tracks that jump into it.
  drawZones(ctx, t) {
    const zones = this.visibleZones();
    if (!zones || !zones.length) return;
    const p = this.scratch[0];
    ctx.save();
    ctx.font = "600 11px system-ui, sans-serif";
    ctx.textBaseline = "middle";
    for (const zone of zones) {
      this.toScreen(zone, t, p);
      const r = Math.max(zone.r * t.scale, ZONE_MIN_PX);
      if (p.x < -r - 300 || p.y < -r - 20 || p.x > this.width + r || p.y > this.height + r + 20) continue;
      ctx.beginPath();
      ctx.arc(p.x, p.y, r, 0, Math.PI * 2);
      ctx.globalAlpha = 0.18;
      ctx.fillStyle = this.palette.warning;
      ctx.fill();
      ctx.globalAlpha = 1;
      ctx.setLineDash([4, 3]);
      ctx.lineWidth = 1.6;
      ctx.strokeStyle = this.palette.warning;
      ctx.stroke();
      ctx.setLineDash([]);
      const label = zone.label || "";
      if (!label) continue;
      ctx.lineWidth = 3;
      ctx.strokeStyle = this.palette.bg;
      ctx.strokeText(label, p.x + r + 5, p.y);
      ctx.fillStyle = this.palette.text;
      ctx.fillText(label, p.x + r + 5, p.y);
    }
    ctx.restore();
  }

  drawSelectedTrack(ctx, t) {
    const scene = this.scene;
    if (scene.track.length < 2) return;
    // Each inter-fix segment belongs to the section of its destination fix.
    const runs = sectionedTrackRuns(scene.track);
    for (const entry of runs) {
      this.strokeSection(ctx, entry.points, t, entry.section, true, scene.trackStale);
    }
    this.drawTrackArrows(ctx, t, scene.track);
  }

  drawTrackArrows(ctx, t, points) {
    if (points.length < 4) return;
    const stepPx = 90;
    let distance = stepPx;
    let drawn = 0;
    ctx.save();
    ctx.fillStyle = this.palette.accentBright;
    const a = this.scratch[0];
    const b = this.scratch[1];
    for (let i = 1; i < points.length && drawn < 40; i++) {
      this.toScreen(points[i - 1], t, a);
      this.toScreen(points[i], t, b);
      const length = Math.hypot(b.x - a.x, b.y - a.y);
      if (length < 0.001) continue;
      if (distance + length >= stepPx) {
        const f = (stepPx - distance) / length;
        const x = a.x + (b.x - a.x) * f;
        const y = a.y + (b.y - a.y) * f;
        if (x > 0 && x < this.width && y > 0 && y < this.height) {
          const angle = Math.atan2(b.y - a.y, b.x - a.x);
          ctx.save();
          ctx.translate(x, y);
          ctx.rotate(angle);
          ctx.beginPath();
          ctx.moveTo(5, 0);
          ctx.lineTo(-3, -3.2);
          ctx.lineTo(-1.2, 0);
          ctx.lineTo(-3, 3.2);
          ctx.closePath();
          ctx.fill();
          ctx.restore();
          drawn++;
        }
        distance = 0;
      }
      distance += length;
    }
    ctx.restore();
  }

  drawTrackPoints(ctx, t) {
    if (!this.scene.track.length) return;
    const selected = this.scene.selectedPoint;
    const p = this.scratch[0];
    const previous = this.scratch[1];
    let hasPrevious = false;
    for (const hit of this.pointHits) {
      this.toScreen(hit, t, p);
      if (p.x < -8 || p.y < -8 || p.x > this.width + 8 || p.y > this.height + 8) continue;
      if (hasPrevious && Math.hypot(p.x - previous.x, p.y - previous.y) < 3.5) continue;
      previous.x = p.x;
      previous.y = p.y;
      hasPrevious = true;
      // The newest fix is called out by drawCurrent(); a green dot underneath
      // it only adds visual noise.
      const kind = hit.index === selected ? "pointSelected" : "point";
      const sprite = this.sprites[kind];
      ctx.drawImage(sprite.canvas, p.x - sprite.size / 2, p.y - sprite.size / 2, sprite.size, sprite.size);
    }
  }

  drawIncidents(ctx, t) {
    const p = this.scratch[0];
    const { items } = this.incidentItems(t);
    // Clusters first so the selected vessel's own markers stay on top.
    for (const item of items) {
      if (item.kind !== "cluster") continue;
      this.toScreen(item, t, p);
      if (p.x < -20 || p.y < -20 || p.x > this.width + 20 || p.y > this.height + 20) continue;
      const sprite = this.badgeSprite(item.markerKind, item.count);
      ctx.drawImage(sprite.canvas, p.x - sprite.size / 2, p.y - sprite.size / 2, sprite.size, sprite.size);
    }
    for (const incident of items) {
      if (incident.kind === "cluster") continue;
      // Incident evidence lines are part of the classified track sections now.
      // This layer only draws the event marker, so no second dashed line is
      // painted over the selected or unselected track.
      this.toScreen(incident.to || incident, t, p);
      if (p.x < -16 || p.y < -16 || p.x > this.width + 16 || p.y > this.height + 16) continue;
      const kind = this.incidentSpriteKind(incident);
      const sprite = this.sprites[kind];
      const size = incident.selected ? sprite.size * 1.5 : sprite.size;
      ctx.drawImage(sprite.canvas, p.x - size / 2, p.y - size / 2, size, size);
    }
  }

  drawVessels(ctx, t) {
    const atlas = this.shipAtlas;
    const selected = this.scene.selected;
    const p = this.scratch[0];
    for (const vessel of this.scene.vessels) {
      this.toScreen(vessel, t, p);
      if (p.x < -20 || p.y < -20 || p.x > this.width + 20 || p.y > this.height + 20) continue;
      const typeIndex = Math.max(0, SHIP_TYPES.indexOf(vessel.type || "unknown"));
      const heading = clamp(Math.round((vessel.heading || 0) / 5) % HEADING_STEPS, 0, HEADING_STEPS - 1);
      const sx = heading * atlas.cell;
      const sy = typeIndex * atlas.cell;
      if (vessel.mmsi === selected) {
        ctx.beginPath();
        ctx.arc(p.x, p.y, 12, 0, Math.PI * 2);
        ctx.strokeStyle = this.palette.accentBright;
        ctx.lineWidth = 2;
        ctx.stroke();
      }
      ctx.globalAlpha = vessel.stale ? STALE_VESSEL_ALPHA : 1;
      ctx.drawImage(
        atlas.canvas, sx, sy, atlas.cell, atlas.cell,
        p.x - SHIP_SPRITE_CSS / 2, p.y - SHIP_SPRITE_CSS / 2,
        SHIP_SPRITE_CSS, SHIP_SPRITE_CSS,
      );
      ctx.globalAlpha = 1;
    }
  }

  drawSelection(ctx, t) {
    const highlight = this.scene.highlight;
    if (!highlight || !highlight.to) return;
    const p = this.toScreen(highlight.to, t, this.scratch[0]);
    if (p.x < -16 || p.y < -16 || p.x > this.width + 16 || p.y > this.height + 16) return;
    // Ring only. The dashed evidence segment is already drawn by
    // drawSelectedTrack(); drawing a second dashed path over it made the
    // selected finding harder to read instead of highlighting it.
    ctx.beginPath();
    ctx.arc(p.x, p.y, 9, 0, Math.PI * 2);
    ctx.strokeStyle = this.palette.accentBright;
    ctx.lineWidth = 1.5;
    ctx.stroke();
  }

  // The newest fix gets a ring and crosshair so it is obvious which end of a
  // track is current, even when hundreds of historic dots are visible.
  drawCurrent(ctx, t) {
    const point = this.scene.current;
    if (!point || !Number.isFinite(point.x) || !Number.isFinite(point.y)) return;
    const p = this.toScreen(point, t, this.scratch[0]);
    if (p.x < -60 || p.y < -60 || p.x > this.width + 60 || p.y > this.height + 60) return;
    ctx.save();
    ctx.strokeStyle = this.palette.accentBright;
    ctx.lineWidth = 1.5;
    ctx.beginPath();
    ctx.arc(p.x, p.y, 9, 0, Math.PI * 2);
    ctx.stroke();
    ctx.beginPath();
    ctx.moveTo(p.x - 16, p.y);
    ctx.lineTo(p.x - 11, p.y);
    ctx.moveTo(p.x + 11, p.y);
    ctx.lineTo(p.x + 16, p.y);
    ctx.stroke();
    ctx.fillStyle = this.palette.outline;
    ctx.beginPath();
    ctx.arc(p.x, p.y, 4.5, 0, Math.PI * 2);
    ctx.fill();
    ctx.fillStyle = this.palette.accentBright;
    ctx.beginPath();
    ctx.arc(p.x, p.y, 2.5, 0, Math.PI * 2);
    ctx.fill();
    if (this.scene.selected !== null) {
      ctx.font = "600 11px system-ui, sans-serif";
      ctx.lineWidth = 3;
      ctx.strokeStyle = this.palette.bg;
      ctx.strokeText(`MMSI ${this.scene.selected}`, p.x + 13, p.y - 12);
      ctx.fillStyle = this.palette.text;
      ctx.fillText(`MMSI ${this.scene.selected}`, p.x + 13, p.y - 12);
    }
    ctx.restore();
  }
}
