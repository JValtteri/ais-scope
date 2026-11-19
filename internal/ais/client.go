package ais

import (
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"ais-scope/internal/core"
)

const (
	// SourceName is stored with every row so later sources can be added
	// without changing the schema.
	SourceName = "digitraffic"
	// MaxResponseBytes bounds a single source response. A snapshot is ~40 kB;
	// 20 MB leaves ample headroom without risking the disk budget.
	MaxResponseBytes = 20 << 20
)

// Client reads the public Digitraffic REST snapshot. It is deliberately not
// used in tests: adapter tests use an httptest server instead.
type Client struct {
	baseURL   string
	userAgent string
	http      *http.Client
}

func NewClient(baseURL, userAgent string, timeout time.Duration) *Client {
	if baseURL == "" {
		baseURL = "https://meri.digitraffic.fi"
	}
	if userAgent == "" {
		userAgent = "AISScope/0.1 (local development)"
	}
	return &Client{
		baseURL:   baseURL,
		userAgent: userAgent,
		http:      &http.Client{Timeout: timeout},
	}
}

// FetchLocations returns the latest fix per MMSI with an event timestamp in
// [from, to]. Digitraffic expects epoch milliseconds and requires gzip.
func (c *Client) FetchLocations(ctx context.Context, from, to, receivedAt time.Time) ([]core.Fix, Stats, error) {
	q := url.Values{}
	if !from.IsZero() {
		q.Set("from", strconv.FormatInt(from.UnixMilli(), 10))
	}
	if !to.IsZero() {
		q.Set("to", strconv.FormatInt(to.UnixMilli(), 10))
	}
	data, err := c.get(ctx, "/api/ais/v1/locations", q)
	if err != nil {
		return nil, Stats{}, err
	}
	return ParseLocations(data, SourceName, receivedAt)
}

// FetchVessels returns the latest metadata snapshot, keyed by MMSI in the
// returned structs.
func (c *Client) FetchVessels(ctx context.Context, now time.Time) ([]core.Vessel, error) {
	data, err := c.get(ctx, "/api/ais/v1/vessels", nil)
	if err != nil {
		return nil, err
	}
	return ParseVessels(data, SourceName, now)
}

func (c *Client) get(ctx context.Context, path string, q url.Values) ([]byte, error) {
	u := c.baseURL + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Digitraffic-User", c.userAgent)
	req.Header.Set("User-Agent", c.userAgent)
	// Digitraffic rejects requests that do not advertise gzip support.
	req.Header.Set("Accept-Encoding", "gzip")
	req.Header.Set("Accept", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request %s: %w", path, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		if resp.StatusCode == http.StatusTooManyRequests {
			retryAfter := resp.Header.Get("Retry-After")
			if retryAfter == "" {
				retryAfter = "not provided"
			}
			log.Printf("Digitraffic rate limited %s: HTTP 429, Retry-After: %s", path, retryAfter)
		}
		return nil, fmt.Errorf("source %s returned %s: %s", path, resp.Status, string(body))
	}

	var reader io.Reader = resp.Body
	if resp.Header.Get("Content-Encoding") == "gzip" {
		gz, err := gzip.NewReader(resp.Body)
		if err != nil {
			return nil, fmt.Errorf("gzip response: %w", err)
		}
		defer gz.Close()
		reader = gz
	}
	body, err := io.ReadAll(io.LimitReader(reader, MaxResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}
	if len(body) > MaxResponseBytes {
		return nil, fmt.Errorf("source %s exceeded %d bytes", path, MaxResponseBytes)
	}
	return body, nil
}
