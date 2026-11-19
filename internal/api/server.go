// Package api exposes the bounded read API used by the POC web UI.
package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"ais-scope/internal/ais"
	"ais-scope/internal/core"
	"ais-scope/internal/store"
)

const (
	DefaultBBox   = "8.5,52.5,31.0,66.5"
	Attribution   = "AIS data: Fintraffic / Digitraffic, CC BY 4.0"
	maxLimit      = 5000
	maxFlagMMSIs  = 100
	flagTrackRows = 500
)

type Server struct {
	store  *store.Store
	webDir string
	now    func() time.Time
}

func New(st *store.Store, webDir string) *Server {
	return &Server{store: st, webDir: webDir, now: time.Now}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/health", s.health)
	mux.HandleFunc("GET /api/v1/vessels", s.vessels)
	mux.HandleFunc("GET /api/v1/vessels/{mmsi}", s.vessel)
	mux.HandleFunc("GET /api/v1/vessels/{mmsi}/track", s.track)
	mux.HandleFunc("GET /api/v1/anomalies", s.anomalies)
	mux.HandleFunc("GET /api/v1/map/flags", s.flags)
	mux.HandleFunc("POST /api/v1/flags/{mmsi}/review", s.markReviewed)
	mux.HandleFunc("GET /api/v1/admin/settings", s.getAdminSettings)
	mux.HandleFunc("PUT /api/v1/admin/settings", s.putAdminSettings)
	mux.HandleFunc("POST /api/v1/admin/db/prune", s.adminPrune)
	mux.HandleFunc("POST /api/v1/admin/db/clear", s.adminClear)
	if s.webDir != "" {
		mux.Handle("/", http.FileServer(http.Dir(s.webDir)))
	}
	return mux
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	stats, err := s.store.Stats(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	ingest, err := s.store.IngestState(ctx, ais.SourceName)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":      "ok",
		"source":      ais.SourceName,
		"attribution": Attribution,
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
			"first_fix":               nullTime(stats.FirstFix),
			"last_fix":                nullTime(stats.LastFix),
		},
		"caveat": "Coverage is limited to the Digitraffic Finnish AIS network. A missing report is not proof that a vessel switched off AIS.",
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
	rows, err := s.store.Latest(r.Context(), bbox, at, limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	items := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		items = append(items, vesselPositionJSON(row))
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
	v, fix, err := s.store.Vessel(r.Context(), mmsi)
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
	fixes, err := s.store.Fixes(r.Context(), mmsi, from, to, limit)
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
	rows, err := s.store.Anomalies(r.Context(), from, to, limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	items := make([]map[string]any, 0, len(rows))
	for _, a := range rows {
		items = append(items, anomalyJSON(a))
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

	anomalies, err := s.store.Anomalies(ctx, from, to, maxLimit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	byMMSI := make(map[int64][]core.Anomaly)
	order := make([]int64, 0)
	for _, a := range anomalies {
		if _, ok := byMMSI[a.MMSI]; !ok {
			order = append(order, a.MMSI)
		}
		byMMSI[a.MMSI] = append(byMMSI[a.MMSI], a)
	}
	if len(order) > limit {
		order = order[:limit]
	}

	items := make([]map[string]any, 0, len(order))
	pendingTotal := 0
	for _, mmsi := range order {
		vessel, _, err := s.store.Vessel(ctx, mmsi)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		fixes, err := s.store.Fixes(ctx, mmsi, from, to, flagTrackRows)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		points := make([][]any, 0, len(fixes))
		for _, f := range fixes {
			points = append(points, []any{round7(f.Lon), round7(f.Lat), f.EventTS.UnixMilli()})
		}
		flags := make([]map[string]any, 0, len(byMMSI[mmsi]))
		maxSeverity := 0.0
		pendingCount := 0
		for _, a := range byMMSI[mmsi] {
			flags = append(flags, anomalyJSON(a))
			if a.ReviewedAt.IsZero() {
				pendingCount++
			}
			if a.Severity > maxSeverity {
				maxSeverity = a.Severity
			}
		}
		country := core.CountryFromMMSI(mmsi)
		name := ""
		if vessel != nil {
			name = vessel.Name
		}
		pendingTotal += pendingCount
		items = append(items, map[string]any{
			"mmsi": mmsi, "name": name, "flag": country.ISO2,
			"flag_emoji": country.Emoji(), "country_name": country.Name,
			"ship_type":    vesselShipType(vessel),
			"max_severity": maxSeverity, "anomalies": flags, "points": points,
			"reviewed": pendingCount == 0, "pending_count": pendingCount,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"count": len(items), "pending_count": pendingTotal,
		"items": items, "attribution": Attribution,
		"caveat": "Review flags are evidence for human review, not a determination of wrongdoing or contact.",
	})
}

// markReviewed flips every finding for a vessel to the given review state.
// Omitting the body marks it reviewed; a new anomaly will start pending again.
func (s *Server) markReviewed(w http.ResponseWriter, r *http.Request) {
	mmsi, err := strconv.ParseInt(r.PathValue("mmsi"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("invalid mmsi"))
		return
	}
	var body struct {
		Reviewed *bool `json:"reviewed"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	reviewed := true
	if body.Reviewed != nil {
		reviewed = *body.Reviewed
	}
	updated, err := s.store.SetAnomaliesReviewed(r.Context(), mmsi, reviewed)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"mmsi": mmsi, "reviewed": reviewed, "updated": updated,
	})
}

func (s *Server) getAdminSettings(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.store.Settings(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	stats, err := s.store.Stats(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	payload := adminSettingsJSON(cfg)
	payload["db_bytes"] = stats.DBBytes
	writeJSON(w, http.StatusOK, payload)
}

func (s *Server) putAdminSettings(w http.ResponseWriter, r *http.Request) {
	var body struct {
		MaxDBMB                 float64 `json:"max_db_mb"`
		UnflaggedRetentionHours float64 `json:"unflagged_retention_hours"`
		FlaggedRetentionHours   float64 `json:"flagged_retention_hours"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if body.MaxDBMB <= 0 || body.MaxDBMB > 1000 {
		writeError(w, http.StatusBadRequest, fmt.Errorf("max_db_mb must be between 1 and 1000"))
		return
	}
	if body.UnflaggedRetentionHours <= 0 || body.FlaggedRetentionHours <= 0 {
		writeError(w, http.StatusBadRequest, fmt.Errorf("retention hours must be positive"))
		return
	}
	cfg := store.Settings{
		MaxDBBytes:         int64(body.MaxDBMB * float64(1<<20)),
		UnflaggedRetention: time.Duration(body.UnflaggedRetentionHours * float64(time.Hour)),
		FlaggedRetention:   time.Duration(body.FlaggedRetentionHours * float64(time.Hour)),
	}
	saved, err := s.store.UpdateSettings(r.Context(), cfg)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, adminSettingsJSON(saved))
}

func (s *Server) adminPrune(w http.ResponseWriter, r *http.Request) {
	removed, err := s.store.Prune(r.Context(), s.now())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"removed_positions": removed})
}

func (s *Server) adminClear(w http.ResponseWriter, r *http.Request) {
	result, err := s.store.Clear(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"positions": result.Positions, "vessels": result.Vessels, "anomalies": result.Anomalies,
	})
}

func adminSettingsJSON(cfg store.Settings) map[string]any {
	return map[string]any{
		"max_db_bytes":              cfg.MaxDBBytes,
		"max_db_mb":                 float64(cfg.MaxDBBytes) / float64(1<<20),
		"unflagged_retention_hours": cfg.UnflaggedRetention.Hours(),
		"flagged_retention_hours":   cfg.FlaggedRetention.Hours(),
	}
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(dst); err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("invalid JSON body: %w", err)
	}
	return nil
}

func anomalyJSON(a core.Anomaly) map[string]any {
	reviewed := !a.ReviewedAt.IsZero()
	return map[string]any{
		"mmsi":             a.MMSI,
		"code":             a.Code,
		"detector_version": a.DetectorVersion,
		"started_at":       a.StartedAt,
		"ended_at":         a.EndedAt,
		"severity":         a.Severity,
		"confidence":       a.Confidence,
		"summary":          a.Summary,
		"evidence":         json.RawMessage(a.Evidence),
		"reviewed":         reviewed,
		"reviewed_at":      nullTime(a.ReviewedAt),
		"caveat":           "Flagged for review from AIS positions only. Not a determination of wrongdoing or contact.",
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

func vesselPositionJSON(row core.VesselPosition) map[string]any {
	country := core.CountryFromMMSI(row.Fix.MMSI)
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
		"stale_s":           int(time.Since(row.Fix.EventTS).Seconds()),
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
