package api

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"ais-scope/internal/core"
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

	times, next := frameTimes(from.UnixMilli(), to.UnixMilli(), step)
	ats := make([]time.Time, len(times))
	for i, ms := range times {
		ats[i] = time.UnixMilli(ms).UTC()
	}
	frames, err := s.frameFixes(r.Context(), bbox, ats, limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	entries := 0
	for i, fixes := range frames {
		if i > 0 && entries+len(fixes) > maxFrameEntries {
			next = times[i]
			frames, times = frames[:i], times[:i]
			break
		}
		entries += len(fixes)
	}

	var buf bytes.Buffer
	buf.Grow(64 + entries*48)
	buf.WriteString(`{"from":`)
	writeMS(&buf, from.UnixMilli())
	buf.WriteString(`,"to":`)
	writeMS(&buf, to.UnixMilli())
	fmt.Fprintf(&buf, `,"step_ms":%d,"count":%d,"entries":%d,"truncated":%t,"next":`, step, len(frames), entries, next != 0)
	if next != 0 {
		writeMS(&buf, next)
	} else {
		buf.WriteString("null")
	}
	buf.WriteString(`,"columns":["mmsi","lon","lat","cog","sog","heading","age"],"frames":[`)
	for i, fixes := range frames {
		if i > 0 {
			buf.WriteByte(',')
		}
		writeFrame(&buf, times[i], fixes)
	}
	buf.WriteString(`],"attribution":`)
	buf.WriteString(strconv.Quote(Attribution))
	buf.WriteString("}\n")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf.Bytes())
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

// writeFrame encodes one frame's fixes as column arrays sorted by MMSI, which
// keeps consecutive frames similar and lets gzip remove most of the repetition.
func writeFrame(buf *bytes.Buffer, at int64, fixes []core.Fix) {
	sorted := make([]core.Fix, len(fixes))
	copy(sorted, fixes)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].MMSI < sorted[j].MMSI })
	b := buf.AvailableBuffer()
	b = append(b, `{"t":`...)
	b = strconv.AppendInt(b, at, 10)
	column := func(name string, fn func([]byte, core.Fix) []byte) {
		b = append(b, `,"`...)
		b = append(b, name...)
		b = append(b, `":[`...)
		for i, f := range sorted {
			if i > 0 {
				b = append(b, ',')
			}
			b = fn(b, f)
		}
		b = append(b, ']')
	}
	column("mmsi", func(b []byte, f core.Fix) []byte { return strconv.AppendInt(b, f.MMSI, 10) })
	column("lon", func(b []byte, f core.Fix) []byte { return appendRounded(b, f.Lon, 1e5) })
	column("lat", func(b []byte, f core.Fix) []byte { return appendRounded(b, f.Lat, 1e5) })
	column("cog", func(b []byte, f core.Fix) []byte { return appendTenths(b, f.COG) })
	column("sog", func(b []byte, f core.Fix) []byte { return appendTenths(b, f.SOG) })
	column("heading", func(b []byte, f core.Fix) []byte { return appendTenths(b, f.Heading) })
	column("age", func(b []byte, f core.Fix) []byte {
		age := (at - f.EventTS.UnixMilli()) / 1000
		if age < 0 {
			age = 0
		}
		return strconv.AppendInt(b, age, 10)
	})
	b = append(b, '}')
	buf.Write(b)
}

func appendRounded(b []byte, v, scale float64) []byte {
	return strconv.AppendFloat(b, math.Round(v*scale)/scale, 'f', -1, 64)
}

func appendTenths(b []byte, v *float64) []byte {
	if v == nil || math.IsNaN(*v) || math.IsInf(*v, 0) {
		return append(b, "null"...)
	}
	return appendRounded(b, *v, 10)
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

func (s *Server) frameFixes(ctx context.Context, bbox core.BBox, ats []time.Time, limit int) ([][]core.Fix, error) {
	if s.traffic != nil {
		return s.traffic.Frames(ctx, bbox, ats, limit)
	}
	out := make([][]core.Fix, len(ats))
	for i, at := range ats {
		rows, err := s.store.Latest(ctx, bbox, at, limit)
		if err != nil {
			return nil, err
		}
		out[i] = make([]core.Fix, len(rows))
		for j, row := range rows {
			out[i][j] = row.Fix
		}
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
