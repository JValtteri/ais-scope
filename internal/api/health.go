package api

import (
	"bytes"
	"net/http"
	"sync"
	"time"
)

// healthTTL matches the UI's /health poll interval: every open tab polls
// every five seconds, so one build serves them all.
const healthTTL = 5 * time.Second

// healthCache holds the last /health body. It is rebuilt when the data
// version changes, so a new ingest snapshot shows up on the next poll, and at
// least every healthTTL so the database size and source error stay current.
type healthCache struct {
	mu      sync.Mutex
	version uint64
	header  http.Header
	body    []byte
	expires time.Time
}

func (s *Server) cachedHealth(w http.ResponseWriter, r *http.Request) {
	now := time.Now()
	version := s.version()
	c := &s.healthCache
	// Holding the lock while building coalesces concurrent polls into one
	// build; the build itself is cheap (counters and two index seeks).
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.body != nil && c.version == version && now.Before(c.expires) {
		markFree(r)
		writeCaptured(w, http.StatusOK, c.header, c.body)
		return
	}
	capture := &captureWriter{header: make(http.Header)}
	s.health(capture, r)
	if capture.status == http.StatusOK {
		c.version = version
		c.header = capture.header.Clone()
		c.body = bytes.Clone(capture.body.Bytes())
		c.expires = now.Add(healthTTL)
	}
	writeCaptured(w, capture.status, capture.header, capture.body.Bytes())
}
