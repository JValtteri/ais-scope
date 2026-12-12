package api

import (
	"bytes"
	"encoding/json"
	"hash/maphash"
	"sync"
	"time"

	"ais-scope/internal/core"
)

// /map/flags is rebuilt on every data version, which on the Pi is every
// poll, but almost all of its findings are the same as in the previous
// build. Encoding them was most of the handler's time (map key sorting and
// re-compacting every evidence blob), so each finding's JSON is kept from
// one build to the next and only new or changed findings are encoded
// (ticket 09). The key holds every input of anomalyJSON, with the evidence
// as a hash, so a finding updated in place, a renamed related vessel or a
// change of first_in_incident is encoded again.

type flagJSONKey struct {
	id, mmsi, related, incident int64
	code, version, summary      string
	relatedName                 string
	started, ended              time.Time
	severity, confidence        float64
	evidenceLen                 int
	evidenceSum                 uint64
	first                       bool
}

// flagJSONCache maps findings to their encoded anomalyJSON. Each build
// starts a new generation holding only what it used, so findings that left
// the payload are dropped and the cache never outgrows one payload.
type flagJSONCache struct {
	mu   sync.Mutex
	seed maphash.Seed
	prev map[flagJSONKey][]byte
}

func newFlagJSONCache() *flagJSONCache {
	return &flagJSONCache{seed: maphash.MakeSeed()}
}

// flagJSONBuild is one /map/flags build's view of the cache.
type flagJSONBuild struct {
	cache *flagJSONCache
	prev  map[flagJSONKey][]byte
	next  map[flagJSONKey][]byte
}

func (c *flagJSONCache) begin() *flagJSONBuild {
	c.mu.Lock()
	prev := c.prev
	c.mu.Unlock()
	return &flagJSONBuild{cache: c, prev: prev, next: make(map[flagJSONKey][]byte, len(prev))}
}

// finish publishes this build's entries for the next build. Concurrent
// builds may overwrite each other; either result is a valid cache.
func (b *flagJSONBuild) finish() {
	b.cache.mu.Lock()
	b.cache.prev = b.next
	b.cache.mu.Unlock()
}

// anomaly returns the encoded anomalyJSON(a, first, relatedName).
func (b *flagJSONBuild) anomaly(a core.Anomaly, first bool, relatedName string) []byte {
	key := flagJSONKey{
		id: a.ID, mmsi: a.MMSI, related: a.RelatedMMSI, incident: a.IncidentID,
		code: a.Code, version: a.DetectorVersion, summary: a.Summary, relatedName: relatedName,
		started: a.StartedAt, ended: a.EndedAt, severity: a.Severity, confidence: a.Confidence,
		evidenceLen: len(a.Evidence), evidenceSum: maphash.Bytes(b.cache.seed, a.Evidence), first: first,
	}
	if raw, ok := b.next[key]; ok {
		return raw
	}
	raw, ok := b.prev[key]
	if !ok {
		var err error
		raw, err = json.Marshal(anomalyJSON(a, first, relatedName))
		if err != nil {
			// Invalid stored evidence: encode the finding without it rather
			// than failing the whole payload.
			a.Evidence = json.RawMessage(`null`)
			raw, _ = json.Marshal(anomalyJSON(a, first, relatedName))
		}
	}
	b.next[key] = raw
	return raw
}

// jsonWriter appends JSON object members in the order given. Callers list
// keys in sorted order, which is how encoding/json writes a map, so the
// payload is byte-for-byte what the map form produced.
type jsonWriter struct {
	buf   *bytes.Buffer
	first bool
}

func (w *jsonWriter) open() { w.buf.WriteByte('{'); w.first = true }

func (w *jsonWriter) close() { w.buf.WriteByte('}') }

func (w *jsonWriter) key(name string) {
	if !w.first {
		w.buf.WriteByte(',')
	}
	w.first = false
	w.buf.WriteByte('"')
	w.buf.WriteString(name)
	w.buf.WriteString(`":`)
}

// value writes v with encoding/json (HTML-escaped, like json.Encoder).
func (w *jsonWriter) value(name string, v any) {
	w.key(name)
	raw, _ := json.Marshal(v)
	w.buf.Write(raw)
}

// array writes already encoded elements as a JSON array.
func (w *jsonWriter) array(name string, items [][]byte) {
	w.key(name)
	w.buf.WriteByte('[')
	for i, raw := range items {
		if i > 0 {
			w.buf.WriteByte(',')
		}
		w.buf.Write(raw)
	}
	w.buf.WriteByte(']')
}

// encodedLen is the bytes of items plus their separators.
func encodedLen(items [][]byte) int {
	n := len(items) + 2
	for _, raw := range items {
		n += len(raw)
	}
	return n
}
