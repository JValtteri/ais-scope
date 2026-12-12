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

// The bucket width for a range: SNAPSHOT_STEPS buckets, rounded up to whole
// seconds. Batched playback frames (replay-frames.js) use the same grid.
export function snapshotStepMs(first, last) {
  const rawStep = (last - first) / SNAPSHOT_STEPS;
  return Math.max(MIN_SNAPSHOT_STEP_MS, Math.ceil(rawStep / MIN_SNAPSHOT_STEP_MS) * MIN_SNAPSHOT_STEP_MS);
}

export const MIN_PLAYBACK_SPEED = 0.25;
export const MAX_PLAYBACK_SPEED = 8;

// A playback clock over the slider's 0..1000 range. At speed 1 the part of
// the range ahead of the start position plays in durationMs, as
// playbackSlider does. setSpeed() keeps the current position and changes the
// rate from then on, so a speed selector never makes the playhead jump.
// Callers pass their own monotonic time (performance.now()) so the clock is
// deterministic under test.
//
//   const clock = createPlaybackClock();
//   clock.play(sliderValue, now); clock.value(now); clock.setSpeed(2, now);
//   clock.pause(now); clock.resume(now); clock.playing; clock.speed; clock.done(now)
export function createPlaybackClock({ durationMs = PLAYBACK_DURATION_MS, speed = 1 } = {}) {
  let playing = false;
  let anchorValue = 0;
  let anchorAt = 0;
  // Slider units per millisecond at speed 1, fixed when play() starts.
  let baseRate = 0;
  let currentSpeed = clampSpeed(speed);

  function valueAt(now) {
    if (!playing) return anchorValue;
    const elapsed = Math.max(0, now - anchorAt);
    return Math.min(1000, anchorValue + elapsed * baseRate * currentSpeed);
  }

  return {
    get playing() { return playing; },
    get speed() { return currentSpeed; },
    play(from, now) {
      anchorValue = Number.isFinite(from) ? Math.max(0, Math.min(1000, from)) : 0;
      anchorAt = now;
      baseRate = durationMs > 0 ? (1000 - anchorValue) / durationMs : Infinity;
      if (!Number.isFinite(baseRate)) baseRate = Number.MAX_VALUE;
      playing = true;
    },
    // pause() and resume() keep the rate, so playback can wait for data
    // (buffering) and continue at the same pace. play() starts afresh.
    pause(now) {
      anchorValue = valueAt(now);
      anchorAt = now;
      playing = false;
    },
    resume(now) {
      if (playing) return;
      anchorAt = now;
      playing = true;
    },
    setSpeed(next, now) {
      anchorValue = valueAt(now);
      anchorAt = now;
      currentSpeed = clampSpeed(next);
      return currentSpeed;
    },
    value: valueAt,
    done(now) { return valueAt(now) >= 1000; },
  };
}

function clampSpeed(speed) {
  const s = Number(speed);
  if (!Number.isFinite(s) || s <= 0) return 1;
  return Math.max(MIN_PLAYBACK_SPEED, Math.min(MAX_PLAYBACK_SPEED, s));
}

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
  const step = snapshotStepMs(first, last);
  // Only the exact end maps to `last`; the rest of the final bucket keeps its
  // historical position so a short replay can still show earlier traffic.
  if (clamped >= last) return last;
  return first + Math.floor((clamped - first) / step) * step;
}
