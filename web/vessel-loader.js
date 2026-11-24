// Serialises vessel-snapshot requests. Playback can ask for a new bucket on
// every frame, but only one HTTP request is useful at a time: older answers
// would paint a stale map. This loader aborts superseded requests, applies only
// the newest snapshot, and gives each caller a promise that settles when its
// own snapshot is applied (or rejects if it was superseded).

export function isAbortError(err) {
  return Boolean(err) && (err.name === "AbortError" || err.code === 20);
}

function abortError(message = "Superseded vessel snapshot") {
  return new DOMException(message, "AbortError");
}

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

export function createSnapshotLoader(fetchSnapshot, applySnapshot, timeoutMs = 15000) {
  let active = null;
  let queued = null;
  let latestKey = null;

  function replaceQueued(key) {
    if (queued && queued.key !== key) {
      queued.reject(abortError());
      queued = null;
    }
    if (!queued) {
      const waiter = deferred();
      queued = { ...waiter, key };
    }
    return queued;
  }

  function start(key, waiter) {
    const controller = new AbortController();
    const timer = timeoutMs > 0
      ? setTimeout(() => controller.abort(abortError("Vessel snapshot timed out")), timeoutMs)
      : null;
    let entry;
    const task = Promise.resolve()
      .then(() => fetchSnapshot(key, controller.signal))
      .then((data) => {
        if (active !== entry || key !== latestKey || controller.signal.aborted) {
          throw abortError();
        }
        applySnapshot(data, key);
        return data;
      })
      .finally(() => {
        if (timer) clearTimeout(timer);
        // Only the current task may hand over to the queued key. An old task
        // settling after A -> B -> A must not resurrect a stale request.
        if (active !== entry) return;
        active = null;
        const next = queued;
        queued = null;
        if (next) start(next.key, next);
      });
    entry = { key, controller, promise: task };
    active = entry;
    // Keep fire-and-forget playback calls from becoming unhandled rejections
    // while still letting explicit callers (refreshData) see failures.
    task.catch(() => {});
    task.then(
      (data) => { if (waiter) waiter.resolve(data); },
      (err) => { if (waiter) waiter.reject(err); },
    );
    return task;
  }

  return {
    request(key) {
      latestKey = key;
      if (active && active.key === key && !active.controller.signal.aborted) {
        return active.promise;
      }
      if (!active) return start(key, null);
      if (active) active.controller.abort();
      return replaceQueued(key).promise;
    },

    reset() {
      latestKey = null;
      if (active) active.controller.abort();
      if (queued) {
        queued.reject(abortError("Vessel snapshot reset"));
        queued = null;
      }
    },
  };
}
