// Pure playback helpers shared by the app and its headless regression test.
// The browser drives the clock with requestAnimationFrame; these functions
// keep the arithmetic deterministic so seeks and cache buckets can be tested
// without booting the UI.

// A full replay takes roughly forty seconds, matching the old 100 steps at
// 400 ms while letting the playhead move on every animation frame.
export const PLAYBACK_DURATION_MS = 40_000;
export const SNAPSHOT_STEPS = 200;
// Sub-minute ranges still get SNAPSHOT_STEPS distinct buckets instead of
// collapsing onto the newest fix.
export const MIN_SNAPSHOT_STEP_MS = 1_000;

export function playbackSlider(from, elapsedMs, durationMs = PLAYBACK_DURATION_MS) {
  const start = Number.isFinite(from) ? Math.max(0, Math.min(1000, from)) : 0;
  if (!(durationMs > 0) || !Number.isFinite(elapsedMs)) return start;
  const fraction = Math.max(0, Math.min(1, elapsedMs / durationMs));
  return start + (1000 - start) * fraction;
}

// Snapshot times are quantised relative to the range start so a seek to the
// same moment always produces the same API URL (and therefore a cache hit).
// The step has a one-second floor and scales with the range so long archives
// do not keep one HTTP request per animation frame.
export function replaySnapshotMs(ms, first, last) {
  if (!Number.isFinite(ms) || !Number.isFinite(first) || !Number.isFinite(last) || last <= first) {
    return Number.isFinite(ms) ? ms : 0;
  }
  const clamped = Math.max(first, Math.min(last, ms));
  const rawStep = (last - first) / SNAPSHOT_STEPS;
  const step = Math.max(MIN_SNAPSHOT_STEP_MS, Math.ceil(rawStep / MIN_SNAPSHOT_STEP_MS) * MIN_SNAPSHOT_STEP_MS);
  // Only the exact end maps to `last`; the rest of the final bucket keeps its
  // historical position so a short replay can still show earlier traffic.
  if (clamped >= last) return last;
  return first + Math.floor((clamped - first) / step) * step;
}
