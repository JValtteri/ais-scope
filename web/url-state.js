// Shareable view state in location.hash:
//   #t=2026-03-01T12:00:00.000Z&mmsi=230123000&lat=59.5&lon=24.8&z=3.2
// t is the playhead (ISO 8601, or epoch milliseconds when parsing), mmsi the
// selected vessel, lat/lon the map centre in degrees and z the zoom factor
// (1 = whole map). Every key is optional; unknown keys and bad values are
// ignored so an old or hand-edited link never breaks the page.

export function parseHash(hash) {
  const out = { t: null, mmsi: null, view: null };
  const params = new URLSearchParams(String(hash || "").replace(/^#/, ""));
  const rawT = params.get("t");
  if (rawT) {
    const ms = /^\d{9,}$/.test(rawT) ? Number(rawT) : Date.parse(rawT);
    if (Number.isFinite(ms)) out.t = ms;
  }
  const rawMmsi = params.get("mmsi");
  if (rawMmsi && /^\d{1,9}$/.test(rawMmsi)) out.mmsi = Number(rawMmsi);
  const num = (key) => (params.has(key) && params.get(key) !== "" ? Number(params.get(key)) : NaN);
  const lat = num("lat");
  const lon = num("lon");
  const z = num("z");
  if (Math.abs(lat) <= 90 && Math.abs(lon) <= 180 && z > 0 && Number.isFinite(z)) {
    out.view = { lat, lon, zoom: z };
  }
  return out;
}

// t is epoch ms or null (latest, omitted); view is {lat, lon, zoom} or null.
export function formatHash({ t = null, mmsi = null, view = null } = {}) {
  const parts = [];
  if (Number.isFinite(t)) parts.push(`t=${new Date(t).toISOString()}`);
  if (Number.isFinite(mmsi)) parts.push(`mmsi=${mmsi}`);
  if (view && Number.isFinite(view.lat) && Number.isFinite(view.lon) && Number.isFinite(view.zoom)) {
    parts.push(`lat=${view.lat.toFixed(4)}`, `lon=${view.lon.toFixed(4)}`, `z=${view.zoom.toFixed(2)}`);
  }
  return parts.length ? `#${parts.join("&")}` : "";
}
