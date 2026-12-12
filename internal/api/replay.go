package api

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"ais-scope/internal/core"
	"ais-scope/internal/traffic"
)

const (
	// maxReplayFrames caps the frames in one /replay/frames response. The UI
	// asks for 20 at a time, so a 40 s playback of 200 buckets is ~11 requests.
	maxReplayFrames = 32
	// minFrameStepMS matches the UI's one-second snapshot floor.
	minFrameStepMS = 1000
	// maxMetaMMSIs caps one /replay/vessels request.
	maxMetaMMSIs = 1000
)

// maxFrameEntries caps vessel entries over all frames of one response (about
// 45 bytes each before gzip, so ~1.8 MB worst case). A response that would
// exceed it is cut after the last whole frame that fits. A variable so tests
// can lower it.
var maxFrameEntries = 40_000

// replayFrames serves replay playback in batches:
//
//	GET /api/v1/replay/frames?from=RFC3339&to=RFC3339&step=MS[&bbox=][&limit=]
//
// Frame times are from, from+step, ... up to to; when to is not on that grid
// it is added as the final frame, so the last batch can end exactly at the
// newest stored fix. Each frame holds, in column arrays sorted by MMSI, the
// fixes /api/v1/vessels?t=<frame time> would return: mmsi, lon, lat (5
// decimals), cog, sog, heading (1 decimal or null) and age (whole seconds
// between the fix and the frame time). Metadata is not repeated; clients
// fetch it once per vessel from /api/v1/replay/vessels. When the request asks
// for more than maxReplayFrames frames or maxFrameEntries entries, the
// response is cut after a whole frame, "truncated" is true and "next" is the
// time of the first frame left out.
//
// With delta=1 ("delta": true in the response) the first frame is whole and
// every later frame lists only vessels that are new or whose fix changed
// since the previous frame, plus "drop": the MMSIs of the previous frame that
// are gone. A vessel not listed keeps its previous values and its age grows
// with the frame time. "entries" counts the entries sent. Most vessels keep
// the same recorded fix for several frames, so this sends a fraction of the
// entries (ticket 09).
func (s *Server) replayFrames(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	bbox, err := parseBBox(q.Get("bbox"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if q.Get("from") == "" || q.Get("to") == "" || q.Get("step") == "" {
		writeError(w, http.StatusBadRequest, fmt.Errorf("from, to and step are required"))
		return
	}
	from, err := parseTime(q.Get("from"), time.Time{})
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	to, err := parseTime(q.Get("to"), time.Time{})
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	step, err := strconv.ParseInt(q.Get("step"), 10, 64)
	if err != nil || step < minFrameStepMS {
		writeError(w, http.StatusBadRequest, fmt.Errorf("step must be an integer number of milliseconds >= %d", minFrameStepMS))
		return
	}
	if to.Before(from) {
		writeError(w, http.StatusBadRequest, fmt.Errorf("to must not be before from"))
		return
	}
	limit, err := parseLimit(q.Get("limit"), 1000)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}

	delta := q.Get("delta") == "1"

	times, next := frameTimes(from.UnixMilli(), to.UnixMilli(), step)
	ats := make([]time.Time, len(times))
	for i, ms := range times {
		ats[i] = time.UnixMilli(ms).UTC()
	}
	frames, err := s.frameEntries(r.Context(), bbox, ats, limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	// What each frame sends: everything, or in delta mode the changes
	// against the previous frame.
	sent := make([][]traffic.FrameEntry, len(frames))
	drops := make([][]int64, len(frames))
	for i, entries := range frames {
		sent[i] = entries
		if delta && i > 0 {
			sent[i], drops[i] = frameDelta(frames[i-1], entries)
		}
	}
	entries := 0
	for i := range frames {
		if i > 0 && entries+len(sent[i]) > maxFrameEntries {
			next = times[i]
			frames, times = frames[:i], times[:i]
			break
		}
		entries += len(sent[i])
	}

	var buf bytes.Buffer
	buf.Grow(64 + entries*48)
	buf.WriteString(`{"from":`)
	writeMS(&buf, from.UnixMilli())
	buf.WriteString(`,"to":`)
	writeMS(&buf, to.UnixMilli())
	fmt.Fprintf(&buf, `,"step_ms":%d,"count":%d,"entries":%d,"truncated":%t,"delta":%t,"next":`, step, len(frames), entries, next != 0, delta)
	if next != 0 {
		writeMS(&buf, next)
	} else {
		buf.WriteString("null")
	}
	buf.WriteString(`,"columns":["mmsi","lon","lat","cog","sog","heading","age"],"frames":[`)
	for i := range frames {
		if i > 0 {
			buf.WriteByte(',')
		}
		writeFrame(&buf, times[i], sent[i], drops[i], delta && i > 0)
	}
	buf.WriteString(`],"attribution":`)
	buf.WriteString(strconv.Quote(Attribution))
	buf.WriteString("}\n")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf.Bytes())
}

// frameDelta compares two frames sorted by MMSI: the entries of cur that are
// new or changed, and the MMSIs of prev that cur no longer holds.
func frameDelta(prev, cur []traffic.FrameEntry) (changed []traffic.FrameEntry, dropped []int64) {
	changed = make([]traffic.FrameEntry, 0, len(cur)/2)
	i, j := 0, 0
	for i < len(prev) || j < len(cur) {
		switch {
		case j == len(cur) || (i < len(prev) && prev[i].MMSI < cur[j].MMSI):
			dropped = append(dropped, prev[i].MMSI)
			i++
		case i == len(prev) || cur[j].MMSI < prev[i].MMSI:
			changed = append(changed, cur[j])
			j++
		default:
			if prev[i] != cur[j] {
				changed = append(changed, cur[j])
			}
			i++
			j++
		}
	}
	return changed, dropped
}

// frameTimes lists the frame times for [from, to] at step, capped at
// maxReplayFrames. next is the first time left out, or 0.
func frameTimes(from, to, step int64) (times []int64, next int64) {
	n := (to-from)/step + 1
	onGrid := (to-from)%step == 0
	total := n
	if !onGrid {
		total++
	}
	count := total
	if count > maxReplayFrames {
		count = maxReplayFrames
	}
	times = make([]int64, 0, count)
	for i := int64(0); i < count; i++ {
		if i < n {
			times = append(times, from+i*step)
		} else {
			times = append(times, to)
		}
	}
	if count < total {
		if count < n {
			next = from + count*step
		} else {
			next = to
		}
	}
	return times, next
}

func writeMS(buf *bytes.Buffer, ms int64) {
	buf.WriteByte('"')
	buf.WriteString(time.UnixMilli(ms).UTC().Format("2006-01-02T15:04:05.000Z07:00"))
	buf.WriteByte('"')
}

// writeFrame encodes one frame's entries as column arrays sorted by MMSI,
// which keeps consecutive frames similar and lets gzip remove most of the
// repetition. Values are written from the index's fixed-point integers:
// coordinates rounded to 5 decimals, motion to tenths. A delta frame also
// carries "drop".
func writeFrame(buf *bytes.Buffer, at int64, entries []traffic.FrameEntry, drops []int64, delta bool) {
	b := buf.AvailableBuffer()
	b = append(b, `{"t":`...)
	b = strconv.AppendInt(b, at, 10)
	column := func(name string, fn func([]byte, traffic.FrameEntry) []byte) {
		b = append(b, `,"`...)
		b = append(b, name...)
		b = append(b, `":[`...)
		for i, e := range entries {
			if i > 0 {
				b = append(b, ',')
			}
			b = fn(b, e)
		}
		b = append(b, ']')
	}
	column("mmsi", func(b []byte, e traffic.FrameEntry) []byte { return strconv.AppendInt(b, e.MMSI, 10) })
	column("lon", func(b []byte, e traffic.FrameEntry) []byte { return appendCoord5(b, e.Lon) })
	column("lat", func(b []byte, e traffic.FrameEntry) []byte { return appendCoord5(b, e.Lat) })
	column("cog", func(b []byte, e traffic.FrameEntry) []byte { return appendTenths(b, e.COG) })
	column("sog", func(b []byte, e traffic.FrameEntry) []byte { return appendTenths(b, e.SOG) })
	column("heading", func(b []byte, e traffic.FrameEntry) []byte { return appendTenths(b, e.Heading) })
	column("age", func(b []byte, e traffic.FrameEntry) []byte {
		age := (at - e.TS) / 1000
		if age < 0 {
			age = 0
		}
		return strconv.AppendInt(b, age, 10)
	})
	if delta {
		b = append(b, `,"drop":[`...)
		for i, m := range drops {
			if i > 0 {
				b = append(b, ',')
			}
			b = strconv.AppendInt(b, m, 10)
		}
		b = append(b, ']')
	}
	b = append(b, '}')
	buf.Write(b)
}

// appendCoord5 writes a 1e-7 degree coordinate rounded to 5 decimals,
// without trailing zeros ("60.1", "-0.00001", "24").
func appendCoord5(b []byte, v int32) []byte {
	n := int64(v)
	neg := n < 0
	if neg {
		n = -n
	}
	q := (n + 50) / 100 // 1e-5 units, half away from zero
	if neg && q != 0 {
		b = append(b, '-')
	}
	b = strconv.AppendInt(b, q/100000, 10)
	frac := q % 100000
	if frac == 0 {
		return b
	}
	var d [5]byte
	for i := 4; i >= 0; i-- {
		d[i] = byte('0' + frac%10)
		frac /= 10
	}
	end := 5
	for d[end-1] == '0' {
		end--
	}
	b = append(b, '.')
	return append(b, d[:end]...)
}

// appendTenths writes a value in tenths ("12.3", "-0.5", "7"), or null.
func appendTenths(b []byte, v int16) []byte {
	if v == traffic.CompactUnknown {
		return append(b, "null"...)
	}
	n := int(v)
	if n < 0 {
		b = append(b, '-')
		n = -n
	}
	b = strconv.AppendInt(b, int64(n/10), 10)
	if n%10 != 0 {
		b = append(b, '.', byte('0'+n%10))
	}
	return b
}

// replayVessels returns playback metadata for a list of vessels:
//
//	GET /api/v1/replay/vessels?mmsi=1,2,3
//
// Each item has the metadata fields of an /api/v1/vessels item (no position).
// Every requested MMSI gets an item, with country fields derived from the
// MMSI when no metadata is stored, so the client can cache misses too.
func (s *Server) replayVessels(w http.ResponseWriter, r *http.Request) {
	raw := strings.TrimSpace(r.URL.Query().Get("mmsi"))
	if raw == "" {
		writeError(w, http.StatusBadRequest, fmt.Errorf("mmsi is required"))
		return
	}
	parts := strings.Split(raw, ",")
	if len(parts) > maxMetaMMSIs {
		writeError(w, http.StatusBadRequest, fmt.Errorf("at most %d mmsi values per request", maxMetaMMSIs))
		return
	}
	ids := make([]int64, 0, len(parts))
	seen := make(map[int64]bool, len(parts))
	for _, part := range parts {
		id, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64)
		if err != nil || id <= 0 {
			writeError(w, http.StatusBadRequest, fmt.Errorf("invalid mmsi %q", part))
			return
		}
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	meta, err := s.vesselMeta(r.Context(), ids)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	items := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		v, ok := meta[id]
		if !ok {
			v = core.Vessel{MMSI: id}
		}
		country := core.CountryFromMMSI(id)
		items = append(items, map[string]any{
			"mmsi":            id,
			"name":            v.Name,
			"flag":            country.ISO2,
			"flag_emoji":      country.Emoji(),
			"country_name":    country.Name,
			"ship_type":       v.ShipType,
			"ship_type_label": core.ShipTypeLabel(v.ShipType),
			"ship_type_group": core.ShipTypeGroup(v.ShipType),
			"length_m":        v.LengthM,
			"source":          v.Source,
			"known":           ok,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"count": len(items), "items": items, "attribution": Attribution})
}

func (s *Server) frameEntries(ctx context.Context, bbox core.BBox, ats []time.Time, limit int) ([][]traffic.FrameEntry, error) {
	if s.traffic != nil {
		return s.traffic.FrameEntries(ctx, bbox, ats, limit)
	}
	out := make([][]traffic.FrameEntry, len(ats))
	for i, at := range ats {
		rows, err := s.store.Latest(ctx, bbox, at, limit)
		if err != nil {
			return nil, err
		}
		entries := make([]traffic.FrameEntry, len(rows))
		for j, row := range rows {
			c := traffic.CompactFromFix(row.Fix)
			entries[j] = traffic.FrameEntry{MMSI: row.Fix.MMSI, TS: c.TS, Lat: c.Lat, Lon: c.Lon,
				SOG: c.SOG, COG: c.COG, Heading: c.Heading}
		}
		sort.Slice(entries, func(a, b int) bool { return entries[a].MMSI < entries[b].MMSI })
		out[i] = entries
	}
	return out, nil
}

func (s *Server) vesselMeta(ctx context.Context, ids []int64) (map[int64]core.Vessel, error) {
	if s.traffic != nil {
		return s.traffic.VesselMeta(ctx, ids)
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	return s.store.VesselsByMMSI(ctx, args)
}
