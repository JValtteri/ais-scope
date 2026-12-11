package api

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	cachedTTL       = 15 * time.Second
	maxCacheEntries = 256
	gzipMinBytes    = 512
)

type cacheEntry struct {
	status  int
	header  http.Header
	body    []byte
	etag    string
	expires time.Time
}

// responseCache shares computed JSON between clients and across a client's
// repeated polls. Entries are keyed by request URI and data version, so a new
// ingest snapshot misses naturally; the TTL is a backstop for store-only
// servers that have no version signal.
type responseCache struct {
	mu      sync.Mutex
	entries map[string]cacheEntry
}

func newResponseCache() *responseCache {
	return &responseCache{entries: make(map[string]cacheEntry)}
}

func (c *responseCache) get(key string, now time.Time) (cacheEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok || !now.Before(entry.expires) {
		if ok {
			delete(c.entries, key)
		}
		return cacheEntry{}, false
	}
	return entry, true
}

func (c *responseCache) put(key string, entry cacheEntry, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.entries) >= maxCacheEntries {
		for k, old := range c.entries {
			if !now.Before(old.expires) {
				delete(c.entries, k)
			}
		}
		if len(c.entries) >= maxCacheEntries {
			c.entries = make(map[string]cacheEntry)
		}
	}
	c.entries[key] = entry
}

// captureWriter collects a handler's response so it can be reused. Handlers
// write complete JSON payloads in one go; there is no streaming or flushing
// inside a cached route.
type captureWriter struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (w *captureWriter) Header() http.Header { return w.header }

func (w *captureWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
}

func (w *captureWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.body.Write(p)
}

func (s *Server) cached(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		now := time.Now()
		encoding := "identity"
		if acceptsGzip(r) {
			encoding = "gzip"
		}
		key := r.URL.RequestURI() + "|v=" + strconv.FormatUint(s.version(), 10) + "|enc=" + encoding
		entry, hit := s.cache.get(key, now)
		if hit {
			markFree(r)
			if etagMatches(r.Header.Get("If-None-Match"), entry.etag) {
				w.Header().Set("ETag", entry.etag)
				w.Header().Set("Cache-Control", "private, max-age=0, must-revalidate")
				w.WriteHeader(http.StatusNotModified)
				return
			}
			writeCaptured(w, entry.status, entry.header, entry.body)
			return
		}

		capture := &captureWriter{header: make(http.Header)}
		next(capture, r)
		if capture.status == 0 {
			capture.status = http.StatusOK
		}
		if capture.status != http.StatusOK {
			copyHeaders(w.Header(), capture.header)
			w.WriteHeader(capture.status)
			_, _ = w.Write(capture.body.Bytes())
			return
		}

		payload := capture.body.Bytes()
		header := capture.header.Clone()
		// Cache the compressed bytes too: re-gzipping a multi-megabyte flag
		// payload on every poll is expensive on a small ARM core. BestSpeed
		// is ~5x faster than the default level for ~10 % more bytes, which is
		// the right trade on a Pi serving a LAN (replay frames, map flags).
		if acceptsGzip(r) && len(payload) >= gzipMinBytes {
			var buf bytes.Buffer
			gz, _ := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
			if _, err := gz.Write(payload); err == nil {
				if err := gz.Close(); err == nil {
					payload = buf.Bytes()
					header.Set("Content-Encoding", "gzip")
					header.Add("Vary", "Accept-Encoding")
				}
			}
		}
		sum := sha256.Sum256(payload)
		entry = cacheEntry{
			status:  capture.status,
			header:  header,
			body:    bytes.Clone(payload),
			etag:    `"` + hex.EncodeToString(sum[:8]) + `"`,
			expires: now.Add(cachedTTL),
		}
		entry.header.Set("ETag", entry.etag)
		entry.header.Set("Cache-Control", "private, max-age=0, must-revalidate")
		s.cache.put(key, entry, now)
		writeCaptured(w, entry.status, entry.header, entry.body)
	}
}

func acceptsGzip(r *http.Request) bool {
	return strings.Contains(r.Header.Get("Accept-Encoding"), "gzip")
}

func etagMatches(header, etag string) bool {
	if header == "" || etag == "" {
		return false
	}
	for _, candidate := range strings.Split(header, ",") {
		candidate = strings.TrimSpace(candidate)
		if candidate == etag || candidate == "*" {
			return true
		}
	}
	return false
}

func copyHeaders(dst, src http.Header) {
	for key, values := range src {
		dst[key] = append([]string(nil), values...)
	}
}

func writeCaptured(w http.ResponseWriter, status int, header http.Header, body []byte) {
	copyHeaders(w.Header(), header)
	w.WriteHeader(status)
	_, _ = w.Write(body)
}
