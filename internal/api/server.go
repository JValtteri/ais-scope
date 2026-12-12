// Package api exposes the bounded read API used by the POC web UI.
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"ais-scope/internal/ais"
	"ais-scope/internal/core"
	"ais-scope/internal/detector"
	"ais-scope/internal/store"
	"ais-scope/internal/traffic"
)

const (
	DefaultBBox   = "8.5,52.5,31.0,66.5"
	Attribution   = "AIS data: Fintraffic / Digitraffic, CC BY 4.0"
	maxLimit      = 5000
	maxFlagMMSIs  = 100
	flagTrackRows = 500
)

var (
	errTooManyRequests = errors.New("too many requests")
	errServerBusy      = errors.New("server busy, retry shortly")
)

type Server struct {
	store   *store.Store
	traffic *traffic.Buffer
	webDir  string
	now     func() time.Time
	version func() uint64
	rate    *rateLimiter
	heavy   chan struct{}
	cache   *responseCache

	healthCache healthCache
	flagJSON    *flagJSONCache
}

type Option func(*Server)

// WithTraffic makes the API serve the in-memory live view on top of disk.
func WithTraffic(b *traffic.Buffer) Option {
	return func(s *Server) {
		s.traffic = b
		s.version = b.Version
	}
}

// WithVersion supplies a data-version signal used for cache keys, ETags and
// the health field clients use to skip unchanged polls. Without it the cache
// relies on its short TTL alone (store-only test servers use this path).
func WithVersion(fn func() uint64) Option {
	return func(s *Server) {
		if fn != nil {
			s.version = fn
		}
	}
}

func New(st *store.Store, webDir string, opts ...Option) *Server {
	s := &Server{
		store:   st,
		webDir:  webDir,
		now:     time.Now,
		version: func() uint64 { return 0 },
		rate:    newRateLimiter(),
		heavy:   make(chan struct{}, maxConcurrentHeavy),
		cache:   newResponseCache(),

		flagJSON: newFlagJSONCache(),
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/health", s.cachedHealth)
	mux.HandleFunc("GET /api/v1/detectors", s.cached(s.detectors))
	mux.HandleFunc("GET /api/v1/vessels", s.cached(s.heavyOnly(s.vessels)))
	mux.HandleFunc("GET /api/v1/vessels/{mmsi}", s.cached(s.vessel))
	mux.HandleFunc("GET /api/v1/vessels/{mmsi}/track", s.cached(s.heavyOnly(s.track)))
	mux.HandleFunc("GET /api/v1/anomalies", s.cached(s.heavyOnly(s.anomalies)))
	mux.HandleFunc("GET /api/v1/map/flags", s.cached(s.heavyOnly(s.flags)))
	mux.HandleFunc("GET /api/v1/replay/frames", s.cached(s.heavyOnly(s.replayFrames)))
	mux.HandleFunc("GET /api/v1/replay/vessels", s.cached(s.heavyOnly(s.replayVessels)))
	if s.webDir != "" {
		mux.Handle("/", http.FileServer(http.Dir(s.webDir)))
	}
	return s.withRateLimit(mux)
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	stats, err := s.store.Stats(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	live, err := s.trafficStats(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if !live.FirstFix.IsZero() {
		stats.FirstFix = live.FirstFix
	}
	if !live.LastFix.IsZero() {
		stats.LastFix = live.LastFix
	}
	ingest, err := s.store.IngestState(ctx, ais.SourceName)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	share := 0.0
	if stats.Positions > 0 {
		share = min(1, float64(stats.FlaggedPositions)/float64(stats.Positions))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":       "ok",
		"source":       ais.SourceName,
		"attribution":  Attribution,
		"data_version": s.version(),
		"ingest": map[string]any{
			"last_success_at": ingest.LastSuccessAt,
			"last_error":      ingest.LastError,
			"snapshots":       ingest.Snapshots,
			"rows_total":      ingest.RowsTotal,
		},
		"store": map[string]any{
			"positions":               stats.Positions,
			"vessels":                 stats.Vessels,
			"anomalies":               stats.Anomalies,
			"db_bytes":                stats.DBBytes,
			"max_db_bytes":            stats.MaxDBBytes,
			"retention_hours":         stats.RetentionH,
			"flagged_retention_hours": stats.FlaggedRetentionH,
			// Flagged counts and the horizon are as of the last prune. The
			// byte figure assumes flagged rows are average-sized.
			"flagged_positions":       stats.FlaggedPositions,
			"flagged_position_share":  share,
			"flagged_db_bytes_est":    int64(share * float64(stats.DBBytes)),
			"unflagged_horizon_hours": stats.UnflaggedHorizonH,
			"first_fix":               nullTime(stats.FirstFix),
			"last_fix":                nullTime(stats.LastFix),
		},
		"ram": map[string]any{
			"bytes":             live.RAMBytes,
			"max_bytes":         live.MaxRAMBytes,
			"positions":         live.RAMPositions,
			"tracks":            live.Tracks,
			"max_tracks":        live.MaxTracks,
			"pending_flags":     live.PendingAnomalies,
			"normal_interval_s": int(traffic.DefaultNormalInterval.Seconds()),
			"flag_interval_s":   int(traffic.DefaultFlagInterval.Seconds()),
		},
		"caveat": "Coverage is limited to the Digitraffic Finnish AIS network. A missing report is not proof that a vessel switched off AIS.",
	})
}

func (s *Server) detectors(w http.ResponseWriter, r *http.Request) {
	items := detector.Catalog()
	active := []string{}
	for _, item := range items {
		if item.Status == "active" {
			active = append(active, item.ID)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"count":          len(items),
		"items":          items,
		"active":         active,
		"severity_bands": detector.SeverityBands(),
		"note":           "Per-vessel detectors run on live tracks; cross-vessel detectors require a fleet window and are available through the detector API.",
	})
}

func (s *Server) vessels(w http.ResponseWriter, r *http.Request) {
	bbox, err := parseBBox(r.URL.Query().Get("bbox"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	at, err := parseTime(r.URL.Query().Get("t"), s.now())
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	limit, err := parseLimit(r.URL.Query().Get("limit"), 1000)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	rows, err := s.latest(r.Context(), bbox, at, limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	items := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		items = append(items, vesselPositionJSON(row, at))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"at": at, "count": len(items), "items": items, "attribution": Attribution,
	})
}

func (s *Server) vessel(w http.ResponseWriter, r *http.Request) {
	mmsi, err := strconv.ParseInt(r.PathValue("mmsi"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("invalid mmsi"))
		return
	}
	v, fix, err := s.vesselInfo(r.Context(), mmsi)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if v == nil && fix == nil {
		writeError(w, http.StatusNotFound, fmt.Errorf("vessel %d not found", mmsi))
		return
	}
	if v == nil {
		v = &core.Vessel{MMSI: mmsi, Flag: "??"}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"vessel":      vesselJSON(*v),
		"fix":         fixJSON(fix),
		"attribution": Attribution,
	})
}

func (s *Server) track(w http.ResponseWriter, r *http.Request) {
	mmsi, err := strconv.ParseInt(r.PathValue("mmsi"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("invalid mmsi"))
		return
	}
	from, err := parseTime(r.URL.Query().Get("from"), time.Time{})
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	to, err := parseTime(r.URL.Query().Get("to"), time.Time{})
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	limit, err := parseLimit(r.URL.Query().Get("limit"), 5000)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	fixes, err := s.trackFixes(r.Context(), mmsi, from, to, limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	points := make([][]any, 0, len(fixes))
	for _, f := range fixes {
		points = append(points, []any{
			round7(f.Lon), round7(f.Lat), f.EventTS.UnixMilli(),
			floatOrNil(f.SOG), floatOrNil(f.COG),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"mmsi":        mmsi,
		"from":        timeOrNil(from),
		"to":          timeOrNil(to),
		"count":       len(points),
		"columns":     []string{"lon", "lat", "ts_ms", "sog_kn", "cog_deg"},
		"points":      points,
		"simplified":  false,
		"gaps":        []any{},
		"attribution": Attribution,
	})
}

func (s *Server) anomalies(w http.ResponseWriter, r *http.Request) {
	from, err := parseTime(r.URL.Query().Get("from"), time.Time{})
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	to, err := parseTime(r.URL.Query().Get("to"), time.Time{})
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	limit, err := parseLimit(r.URL.Query().Get("limit"), 500)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	rows, err := s.flagsInWindow(r.Context(), from, to, limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	firsts := firstIncidents(rows)
	names := s.relatedNames(r.Context(), rows)
	items := make([]map[string]any, 0, len(rows))
	for _, a := range rows {
		items = append(items, anomalyJSON(a, firsts[anomalyKey(a)], names[a.RelatedMMSI]))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"count": len(items), "items": items, "attribution": Attribution,
	})
}

// flags returns one compact payload for drawing review flags on the map. It
// groups anomalies by MMSI and includes each vessel's stored track so the UI
// does not need one request per flagged vessel.
func (s *Server) flags(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	from, err := parseTime(r.URL.Query().Get("from"), time.Time{})
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	to, err := parseTime(r.URL.Query().Get("to"), time.Time{})
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	limit, err := parseLimit(r.URL.Query().Get("limit"), maxFlagMMSIs)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if limit > maxFlagMMSIs {
		limit = maxFlagMMSIs
	}

	anomalies, err := s.flagsInWindow(ctx, from, to, maxLimit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	firsts := firstIncidents(anomalies)
	relatedNames := s.relatedNames(ctx, anomalies)
	byMMSI := make(map[int64][]core.Anomaly)
	order := make([]int64, 0)
	regional := make([]map[string]any, 0)
	for _, a := range anomalies {
		if isRegionalZone(a) {
			regional = append(regional, regionalJSON(a))
			continue
		}
		if _, ok := byMMSI[a.MMSI]; !ok {
			order = append(order, a.MMSI)
		}
		byMMSI[a.MMSI] = append(byMMSI[a.MMSI], a)
	}
	if len(order) > limit {
		order = order[:limit]
	}

	vessels, err := s.flagVessels(ctx, order)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	enc := s.flagJSON.begin()
	items := make([][]byte, 0, len(order))
	for _, mmsi := range order {
		vessel := vessels[mmsi]
		fixes, err := s.mapTrack(ctx, mmsi, from, to, flagTrackRows)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		// The map draws flagged tracks at overview scale, so only incident
		// windows are sent at full resolution; /track serves the full track.
		total := len(fixes)
		fixes = simplifyFlagTrack(fixes, incidentWindows(byMMSI[mmsi], flagIncidentWindow), flagTrackToleranceDeg)
		points := make([][]any, 0, len(fixes))
		for _, f := range fixes {
			points = append(points, []any{round7(f.Lon), round7(f.Lat), f.EventTS.UnixMilli()})
		}
		flags := make([][]byte, 0, len(byMMSI[mmsi]))
		firstByIncident := map[string]core.Anomaly{}
		maxSeverity := 0.0
		for _, a := range byMMSI[mmsi] {
			flags = append(flags, enc.anomaly(a, firsts[anomalyKey(a)], relatedNames[a.RelatedMMSI]))
			key := incidentKey(a)
			current, ok := firstByIncident[key]
			if !ok || a.StartedAt.Before(current.StartedAt) ||
				(a.StartedAt.Equal(current.StartedAt) && a.EndedAt.Before(current.EndedAt)) {
				firstByIncident[key] = a
			}
			if a.Severity > maxSeverity {
				maxSeverity = a.Severity
			}
		}
		// Every flagged point stays in "anomalies" for map highlighting;
		// "incidents" is the de-duplicated list shown to the reviewer.
		incidents := make([]core.Anomaly, 0, len(firstByIncident))
		for _, a := range firstByIncident {
			incidents = append(incidents, a)
		}
		// Fully ordered, so an unchanged data set gives the same bytes (and
		// ETag) on every rebuild.
		sort.Slice(incidents, func(i, j int) bool {
			a, b := incidents[i], incidents[j]
			switch {
			case !a.StartedAt.Equal(b.StartedAt):
				return a.StartedAt.After(b.StartedAt)
			case a.Code != b.Code:
				return a.Code < b.Code
			case !a.EndedAt.Equal(b.EndedAt):
				return a.EndedAt.Before(b.EndedAt)
			}
			return incidentKey(a) < incidentKey(b)
		})
		incidentJSON := make([][]byte, 0, len(incidents))
		for _, a := range incidents {
			incidentJSON = append(incidentJSON, enc.anomaly(a, true, relatedNames[a.RelatedMMSI]))
		}
		country := core.CountryFromMMSI(mmsi)
		name := ""
		if vessel != nil {
			name = vessel.Name
		}
		// Keys in sorted order: the bytes match encoding a map.
		var item bytes.Buffer
		item.Grow(256 + 40*len(points) + encodedLen(flags) + encodedLen(incidentJSON))
		jw := jsonWriter{buf: &item}
		jw.open()
		jw.array("anomalies", flags)
		jw.value("country_name", country.Name)
		jw.value("flag", country.ISO2)
		jw.value("flag_emoji", country.Emoji())
		jw.value("incident_count", len(incidentJSON))
		jw.array("incidents", incidentJSON)
		jw.value("max_severity", maxSeverity)
		jw.value("mmsi", mmsi)
		jw.value("name", name)
		jw.value("points", points)
		jw.value("points_total", total)
		jw.value("ship_type", vesselShipType(vessel))
		jw.close()
		items = append(items, item.Bytes())
	}
	enc.finish()
	regionalJSON := make([][]byte, 0, len(regional))
	for _, z := range regional {
		raw, err := json.Marshal(z)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		regionalJSON = append(regionalJSON, raw)
	}
	var out bytes.Buffer
	out.Grow(512 + encodedLen(items) + encodedLen(regionalJSON))
	jw := jsonWriter{buf: &out}
	jw.open()
	jw.value("attribution", Attribution)
	jw.value("caveat", "Review flags are evidence for human review, not a determination of wrongdoing or contact.")
	jw.value("count", len(items))
	jw.array("items", items)
	jw.array("regional", regionalJSON)
	jw.close()
	out.WriteByte('\n')
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(out.Bytes())
}

// isRegionalZone reports a finding about an area rather than a vessel: an
// INTERFERENCE_ZONE stored under MMSI 0. It has no track, so /map/flags sends
// it in "regional" instead of as a vessel item.
func isRegionalZone(a core.Anomaly) bool {
	return a.MMSI == 0 && a.Code == "INTERFERENCE_ZONE"
}

// regionalJSON flattens a zone finding for the map: centre, radius, vessel
// count and time span, plus the evidence for the detail view.
func regionalJSON(a core.Anomaly) map[string]any {
	var ev struct {
		ZoneID      int64   `json:"zone_id"`
		Lat         float64 `json:"lat"`
		Lon         float64 `json:"lon"`
		RadiusM     float64 `json:"radius_m"`
		VesselCount int     `json:"vessel_count"`
		JumpEnds    int     `json:"jump_ends"`
		Inland      bool    `json:"inland"`
	}
	_ = json.Unmarshal(a.Evidence, &ev)
	return map[string]any{
		"code": a.Code, "detector_version": a.DetectorVersion,
		"zone_id": ev.ZoneID, "lat": ev.Lat, "lon": ev.Lon, "radius_m": ev.RadiusM,
		"vessel_count": ev.VesselCount, "jump_ends": ev.JumpEnds, "inland": ev.Inland,
		"started_at": a.StartedAt, "ended_at": a.EndedAt,
		"severity": a.Severity, "confidence": a.Confidence, "summary": a.Summary,
		"evidence": json.RawMessage(a.Evidence),
		"caveat":   "Possible GNSS interference or spoofing area; not a determination about any individual ship.",
	}
}

// --- live view helpers ------------------------------------------------------
// Each helper falls back to disk when no traffic buffer is attached, which
// keeps the handlers usable in tests that seed the store directly.

func (s *Server) trafficStats(ctx context.Context) (traffic.Stats, error) {
	if s.traffic != nil {
		return s.traffic.Stats(ctx)
	}
	stats, err := s.store.Stats(ctx)
	if err != nil {
		return traffic.Stats{}, err
	}
	return traffic.Stats{FirstFix: stats.FirstFix, LastFix: stats.LastFix}, nil
}

func (s *Server) latest(ctx context.Context, bbox core.BBox, at time.Time, limit int) ([]core.VesselPosition, error) {
	if s.traffic != nil {
		return s.traffic.Latest(ctx, bbox, at, limit)
	}
	return s.store.Latest(ctx, bbox, at, limit)
}

func (s *Server) vesselInfo(ctx context.Context, mmsi int64) (*core.Vessel, *core.Fix, error) {
	if s.traffic != nil {
		return s.traffic.Vessel(ctx, mmsi)
	}
	return s.store.Vessel(ctx, mmsi)
}

func (s *Server) trackFixes(ctx context.Context, mmsi int64, from, to time.Time, limit int) ([]core.Fix, error) {
	if s.traffic != nil {
		return s.traffic.Fixes(ctx, mmsi, from, to, limit)
	}
	return s.store.Fixes(ctx, mmsi, from, to, limit)
}

// mapTrack reads a /map/flags track: from the replay index when a traffic
// buffer is attached (no SQLite query), otherwise from the store.
func (s *Server) mapTrack(ctx context.Context, mmsi int64, from, to time.Time, limit int) ([]core.Fix, error) {
	if s.traffic != nil {
		return s.traffic.MapTrack(ctx, mmsi, from, to, limit)
	}
	return s.store.Fixes(ctx, mmsi, from, to, limit)
}

// flagVessels returns metadata for the flagged vessels in one batch: from
// the traffic buffer's metadata cache when attached, otherwise one store
// lookup per vessel. A vessel without metadata maps to nil, which renders the
// same as an empty record.
func (s *Server) flagVessels(ctx context.Context, ids []int64) (map[int64]*core.Vessel, error) {
	out := make(map[int64]*core.Vessel, len(ids))
	if s.traffic != nil {
		meta, err := s.traffic.VesselMeta(ctx, ids)
		if err != nil {
			return nil, err
		}
		for id, v := range meta {
			v := v
			out[id] = &v
		}
		return out, nil
	}
	for _, id := range ids {
		v, _, err := s.store.Vessel(ctx, id)
		if err != nil {
			return nil, err
		}
		out[id] = v
	}
	return out, nil
}

func (s *Server) flagsInWindow(ctx context.Context, from, to time.Time, limit int) ([]core.Anomaly, error) {
	if s.traffic != nil {
		return s.traffic.Anomalies(ctx, from, to, limit)
	}
	return s.store.Anomalies(ctx, from, to, limit)
}

func incidentKey(a core.Anomaly) string {
	if a.IncidentID > 0 {
		return fmt.Sprintf("i-%d", a.IncidentID)
	}
	// Legacy rows have no incident id; treat each as its own incident.
	return fmt.Sprintf("legacy-%d-%s-%d-%d", a.MMSI, a.Code, a.StartedAt.UnixMilli(), a.EndedAt.UnixMilli())
}

// findingKey uniquely identifies one finding, including repeated findings in
// the same incident.
type findingKey struct {
	mmsi           int64
	code, version  string
	started, ended int64
}

func anomalyKey(a core.Anomaly) findingKey {
	return findingKey{a.MMSI, a.Code, a.DetectorVersion, a.StartedAt.UnixMilli(), a.EndedAt.UnixMilli()}
}

// firstIncidents marks the earliest finding of each incident. Only those are
// listed in the UI; every finding is still drawn on the map.
func firstIncidents(anomalies []core.Anomaly) map[findingKey]bool {
	out := map[findingKey]bool{}
	first := map[string]core.Anomaly{}
	for _, a := range anomalies {
		key := incidentKey(a)
		current, ok := first[key]
		if !ok || a.StartedAt.Before(current.StartedAt) ||
			(a.StartedAt.Equal(current.StartedAt) && a.EndedAt.Before(current.EndedAt)) {
			first[key] = a
		}
	}
	for _, a := range first {
		out[anomalyKey(a)] = true
	}
	return out
}

// relatedNames resolves the other vessel in pair findings (collisions and
// identity conflicts). Names are looked up at read time so a rename is visible
// and older rows without a stored name still show one when metadata exists.
func (s *Server) relatedNames(ctx context.Context, anomalies []core.Anomaly) map[int64]string {
	names := map[int64]string{}
	ids := make([]int64, 0)
	for _, a := range anomalies {
		if a.RelatedMMSI == 0 {
			continue
		}
		if _, ok := names[a.RelatedMMSI]; ok {
			continue
		}
		names[a.RelatedMMSI] = ""
		ids = append(ids, a.RelatedMMSI)
	}
	vessels, err := s.flagVessels(ctx, ids)
	if err != nil {
		return names
	}
	for id, v := range vessels {
		if v != nil {
			names[id] = strings.TrimSpace(v.Name)
		}
	}
	return names
}

func anomalyJSON(a core.Anomaly, first bool, relatedName string) map[string]any {
	return map[string]any{
		"mmsi":              a.MMSI,
		"related_mmsi":      a.RelatedMMSI,
		"related_name":      relatedName,
		"code":              a.Code,
		"detector_version":  a.DetectorVersion,
		"started_at":        a.StartedAt,
		"ended_at":          a.EndedAt,
		"severity":          a.Severity,
		"confidence":        a.Confidence,
		"significance":      math.Round(detector.Significance(a)*1000) / 1000,
		"summary":           a.Summary,
		"evidence":          json.RawMessage(a.Evidence),
		"incident_id":       a.IncidentID,
		"incident_key":      incidentKey(a),
		"first_in_incident": first,
		"caveat":            "Flagged for review from AIS positions only. Not a determination of wrongdoing or contact.",
	}
}

func vesselShipType(v *core.Vessel) map[string]any {
	if v == nil {
		return map[string]any{"code": nil, "label": "Not reported", "group": "unknown"}
	}
	return map[string]any{
		"code": v.ShipType, "label": core.ShipTypeLabel(v.ShipType),
		"group": core.ShipTypeGroup(v.ShipType),
	}
}

func vesselPositionJSON(row core.VesselPosition, at time.Time) map[string]any {
	country := core.CountryFromMMSI(row.Fix.MMSI)
	staleS := int(at.Sub(row.Fix.EventTS).Seconds())
	if staleS < 0 {
		staleS = 0
	}
	return map[string]any{
		"mmsi":              row.Fix.MMSI,
		"name":              row.Vessel.Name,
		"flag":              country.ISO2,
		"flag_emoji":        country.Emoji(),
		"country_name":      country.Name,
		"ship_type":         row.Vessel.ShipType,
		"ship_type_label":   core.ShipTypeLabel(row.Vessel.ShipType),
		"ship_type_group":   core.ShipTypeGroup(row.Vessel.ShipType),
		"length_m":          row.Vessel.LengthM,
		"lat":               round7(row.Fix.Lat),
		"lon":               round7(row.Fix.Lon),
		"sog_kn":            floatOrNil(row.Fix.SOG),
		"cog_deg":           floatOrNil(row.Fix.COG),
		"heading_deg":       floatOrNil(row.Fix.Heading),
		"last_seen":         row.Fix.EventTS,
		"stale_s":           staleS,
		"position_accuracy": row.Fix.PosAccuracy,
		"source":            row.Fix.Source,
	}
}

func vesselJSON(v core.Vessel) map[string]any {
	country := core.CountryFromMMSI(v.MMSI)
	return map[string]any{
		"mmsi": v.MMSI, "name": v.Name, "call_sign": v.CallSign, "imo": v.IMO,
		"ship_type": v.ShipType, "ship_type_label": core.ShipTypeLabel(v.ShipType),
		"ship_type_group": core.ShipTypeGroup(v.ShipType),
		"flag":            country.ISO2, "flag_emoji": country.Emoji(),
		"country_name": country.Name, "length_m": v.LengthM,
		"beam_m": v.BeamM, "draught_m": v.DraughtM,
		"destination": v.Destination, "updated_at": v.UpdatedAt, "source": v.Source,
	}
}

func fixJSON(f *core.Fix) any {
	if f == nil {
		return nil
	}
	return map[string]any{
		"lat": round7(f.Lat), "lon": round7(f.Lon), "event_ts": f.EventTS,
		"received_at": f.ReceivedAt, "sog_kn": floatOrNil(f.SOG),
		"cog_deg": floatOrNil(f.COG), "heading_deg": floatOrNil(f.Heading),
		"nav_status": intOrNil(f.NavStatus), "pos_accuracy": f.PosAccuracy,
		"raim": f.RAIM, "source": f.Source,
	}
}

func parseBBox(raw string) (core.BBox, error) {
	if raw == "" {
		raw = DefaultBBox
	}
	parts := strings.Split(raw, ",")
	if len(parts) != 4 {
		return core.BBox{}, fmt.Errorf("bbox must be minLon,minLat,maxLon,maxLat")
	}
	values := make([]float64, 4)
	for i, part := range parts {
		v, err := strconv.ParseFloat(strings.TrimSpace(part), 64)
		if err != nil {
			return core.BBox{}, fmt.Errorf("invalid bbox value %q", part)
		}
		values[i] = v
	}
	bbox := core.BBox{MinLon: values[0], MinLat: values[1], MaxLon: values[2], MaxLat: values[3]}
	if !bbox.Valid() {
		return core.BBox{}, fmt.Errorf("bbox out of range or not ordered")
	}
	return bbox, nil
}

func parseTime(raw string, fallback time.Time) (time.Time, error) {
	if raw == "" {
		return fallback, nil
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, fmt.Errorf("time must be RFC3339: %w", err)
	}
	return t.UTC(), nil
}

func parseLimit(raw string, fallback int) (int, error) {
	if raw == "" {
		return fallback, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("limit must be a positive integer")
	}
	if n > maxLimit {
		n = maxLimit
	}
	return n, nil
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

func round7(v float64) float64 {
	return float64(int64(v*1e7)) / 1e7
}

func floatOrNil(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}

func intOrNil(p *int) any {
	if p == nil {
		return nil
	}
	return *p
}

func timeOrNil(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t
}

func nullTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t
}
