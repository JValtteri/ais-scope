package ais

import (
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"ais-scope/internal/core"
)

// Stats records what happened to a batch of source rows.
type Stats struct {
	Seen       int
	Accepted   int
	Rejected   int
	Duplicates int
}

type locationResponse struct {
	Type            string            `json:"type"`
	DataUpdatedTime string            `json:"dataUpdatedTime"`
	Features        []locationFeature `json:"features"`
}

type locationFeature struct {
	MMSI     int64 `json:"mmsi"`
	Geometry struct {
		Type        string    `json:"type"`
		Coordinates []float64 `json:"coordinates"`
	} `json:"geometry"`
	Properties struct {
		MMSI              int64   `json:"mmsi"`
		SOG               float64 `json:"sog"`
		COG               float64 `json:"cog"`
		NavStatus         int     `json:"navStat"`
		ROT               float64 `json:"rot"`
		PosAccuracy       bool    `json:"posAcc"`
		RAIM              bool    `json:"raim"`
		Heading           float64 `json:"heading"`
		Timestamp         int     `json:"timestamp"`
		TimestampExternal int64   `json:"timestampExternal"`
	} `json:"properties"`
}

type vesselMetadata struct {
	CallSign        string  `json:"callSign"`
	Destination     string  `json:"destination"`
	Draught         float64 `json:"draught"`
	ETA             *int64  `json:"eta"`
	IMO             *int64  `json:"imo"`
	MMSI            int64   `json:"mmsi"`
	Name            string  `json:"name"`
	PosType         *int    `json:"posType"`
	ReferencePointA float64 `json:"referencePointA"`
	ReferencePointB float64 `json:"referencePointB"`
	ReferencePointC float64 `json:"referencePointC"`
	ReferencePointD float64 `json:"referencePointD"`
	ShipType        *int    `json:"shipType"`
	Timestamp       int64   `json:"timestamp"`
}

// midFlag covers the flags most often seen in the POC area. Unknown MIDs are
// reported as "??" rather than guessed.
var midFlag = map[int]string{
	211: "DE", 218: "DK", 219: "DK", 230: "FI", 244: "NL",
	248: "GR", 255: "MT", 257: "NO", 261: "FR", 265: "SE",
	273: "RU", 276: "EE", 305: "PA", 311: "PL", 352: "CN",
	353: "HK", 477: "HK", 636: "SG", 667: "??",
}

// ParseLocations decodes a Digitraffic locations GeoJSON payload and applies
// the shared cleaning rules. receivedAt is injected for deterministic tests.
func ParseLocations(data []byte, source string, receivedAt time.Time) ([]core.Fix, Stats, error) {
	var resp locationResponse
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, Stats{}, fmt.Errorf("decode locations: %w", err)
	}
	if resp.Type != "FeatureCollection" {
		return nil, Stats{}, fmt.Errorf("unexpected GeoJSON type %q", resp.Type)
	}
	fixes, stats := NormalizeLocations(resp.Features, source, receivedAt)
	return fixes, stats, nil
}

// NormalizeLocations converts raw source features into validated, deduplicated
// fixes sorted by (mmsi, event_ts).
func NormalizeLocations(features []locationFeature, source string, receivedAt time.Time) ([]core.Fix, Stats) {
	byKey := make(map[string]core.Fix, len(features))
	stats := Stats{Seen: len(features)}

	for _, f := range features {
		mmsi := f.MMSI
		if mmsi == 0 {
			mmsi = f.Properties.MMSI
		}
		if !core.ValidMMSI(mmsi) || len(f.Geometry.Coordinates) != 2 {
			stats.Rejected++
			continue
		}

		// GeoJSON coordinates are [lon, lat], the opposite of the AIS fields.
		lon, lat := f.Geometry.Coordinates[0], f.Geometry.Coordinates[1]
		if !validCoord(lat, lon) {
			stats.Rejected++
			continue
		}
		// Digitraffic location timestamps are epoch milliseconds; the
		// properties.timestamp field is only the AIS second-of-minute.
		tsMs := f.Properties.TimestampExternal
		if tsMs <= 0 {
			stats.Rejected++
			continue
		}

		fix := core.Fix{
			MMSI:        mmsi,
			EventTS:     time.UnixMilli(tsMs).UTC(),
			ReceivedAt:  receivedAt.UTC(),
			Lat:         lat,
			Lon:         lon,
			SOG:         optionalSpeed(f.Properties.SOG),
			COG:         optionalAngle(f.Properties.COG, 360),
			Heading:     optionalAngle(f.Properties.Heading, 511),
			ROT:         optionalROT(f.Properties.ROT),
			PosAccuracy: f.Properties.PosAccuracy,
			RAIM:        f.Properties.RAIM,
			MsgType:     1, // Digitraffic does not expose the AIS message type here.
			Source:      source,
		}
		if n := f.Properties.NavStatus; n >= 0 && n <= 15 {
			fix.NavStatus = core.Ptr(n)
		}

		key := fmt.Sprintf("%d/%d", fix.MMSI, fix.EventTS.UnixMilli())
		if old, ok := byKey[key]; ok {
			stats.Duplicates++
			// Prefer the fix with a valid position accuracy flag; otherwise
			// keep the first row deterministically.
			if fix.PosAccuracy && !old.PosAccuracy {
				byKey[key] = fix
			}
			continue
		}
		byKey[key] = fix
	}

	out := make([]core.Fix, 0, len(byKey))
	for _, fix := range byKey {
		out = append(out, fix)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].MMSI != out[j].MMSI {
			return out[i].MMSI < out[j].MMSI
		}
		return out[i].EventTS.Before(out[j].EventTS)
	})
	stats.Accepted = len(out)
	return out, stats
}

// ParseVessels decodes the latest Digitraffic vessel metadata snapshot.
func ParseVessels(data []byte, source string, now time.Time) ([]core.Vessel, error) {
	var rows []vesselMetadata
	if err := json.Unmarshal(data, &rows); err != nil {
		return nil, fmt.Errorf("decode vessels: %w", err)
	}

	out := make([]core.Vessel, 0, len(rows))
	for _, row := range rows {
		if !core.ValidMMSI(row.MMSI) {
			continue
		}
		v := core.Vessel{
			MMSI:        row.MMSI,
			Name:        row.Name,
			CallSign:    row.CallSign,
			IMO:         row.IMO,
			ShipType:    row.ShipType,
			Flag:        flagFromMMSI(row.MMSI),
			Destination: row.Destination,
			UpdatedAt:   now.UTC(),
			Source:      source,
		}
		// AIS draught and dimensions are reported in decimetres.
		if row.Draught > 0 {
			v.DraughtM = core.Ptr(row.Draught / 10)
		}
		if row.ReferencePointA+row.ReferencePointB > 0 {
			v.LengthM = core.Ptr((row.ReferencePointA + row.ReferencePointB) / 10)
		}
		if row.ReferencePointC+row.ReferencePointD > 0 {
			v.BeamM = core.Ptr((row.ReferencePointC + row.ReferencePointD) / 10)
		}
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].MMSI < out[j].MMSI })
	return out, nil
}

func flagFromMMSI(mmsi int64) string {
	mid := int(mmsi / 1000000)
	if flag, ok := midFlag[mid]; ok {
		return flag
	}
	return "??"
}

func validCoord(lat, lon float64) bool {
	if lat < -90 || lat > 90 || lon < -180 || lon > 180 {
		return false
	}
	if lat == 0 && lon == 0 {
		return false
	}
	return true
}

func optionalSpeed(v float64) *float64 {
	if v < 0 || v >= 102.3 {
		return nil // 102.3 is the AIS "not available" sentinel.
	}
	return core.Ptr(v)
}

func optionalAngle(v, sentinel float64) *float64 {
	if v < 0 || v >= sentinel {
		return nil
	}
	return core.Ptr(v)
}

func optionalROT(v float64) *float64 {
	if v <= -128 || v >= 128 {
		return nil
	}
	return core.Ptr(v)
}
