// Ordering and the optional small-craft filter for the sidebar vessel list.

export const VESSEL_SORTS = ["last-seen", "speed", "name"];
export const DEFAULT_VESSEL_SORT = "last-seen";

export function normalizeVesselSort(value) {
  return VESSEL_SORTS.includes(value) ? value : DEFAULT_VESSEL_SORT;
}

function lastSeenMs(v) {
  const ts = Date.parse(v?.last_seen);
  if (Number.isFinite(ts)) return ts;
  // Older payloads only carry staleness; smaller is more recent.
  const stale = Number(v?.stale_s);
  return Number.isFinite(stale) ? -stale * 1000 : -Infinity;
}

function speedOf(v) {
  const sog = Number(v?.sog_kn);
  return v?.sog_kn != null && Number.isFinite(sog) ? sog : -Infinity;
}

const collator = new Intl.Collator(undefined, { sensitivity: "base", numeric: true });

function nameOf(v) {
  return String(v?.name || "").trim();
}

// Unnamed vessels sort after named ones; MMSI breaks every tie so the order
// is stable across refreshes.
function byName(a, b) {
  const na = nameOf(a);
  const nb = nameOf(b);
  if (!na !== !nb) return na ? -1 : 1;
  return collator.compare(na, nb);
}

const COMPARATORS = {
  "last-seen": (a, b) => lastSeenMs(b) - lastSeenMs(a) || speedOf(b) - speedOf(a),
  speed: (a, b) => speedOf(b) - speedOf(a) || lastSeenMs(b) - lastSeenMs(a),
  name: byName,
};

export function compareVessels(sort) {
  const cmp = COMPARATORS[normalizeVesselSort(sort)];
  return (a, b) => cmp(a, b) || (Number(a?.mmsi) || 0) - (Number(b?.mmsi) || 0);
}

// Returns a sorted copy.
export function sortVessels(vessels, sort) {
  return [...(vessels || [])].sort(compareVessels(sort));
}

// "Stationary small craft": below 0.5 kn and of a type group that is usually
// small (pilot boats and other service craft are "other", plus tugs, leisure
// and fishing boats). These are the moored workboats that fill the top of the
// list. Length is deliberately not used: length_m in the reference data is
// (A + B) / 10, so a 120 m cargo ship reads as 12 m. Unknown types and
// unknown speeds stay visible.
export const STATIONARY_MAX_SOG_KN = 0.5;
const SMALL_TYPE_GROUPS = new Set(["tug", "leisure", "fishing", "other"]);

export function isStationarySmallCraft(v) {
  const sog = Number(v?.sog_kn);
  if (v?.sog_kn == null || !Number.isFinite(sog) || sog >= STATIONARY_MAX_SOG_KN) return false;
  return SMALL_TYPE_GROUPS.has(v?.ship_type_group);
}
