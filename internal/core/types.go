// Package core contains source-independent domain values. It must not import
// HTTP clients, database drivers, or source adapters.
package core

import (
	"encoding/json"
	"time"
)

// Fix is one observed AIS position. Missing AIS values are represented as nil
// pointers so that "not available" is never confused with zero.
type Fix struct {
	MMSI        int64
	EventTS     time.Time
	ReceivedAt  time.Time
	Lat         float64
	Lon         float64
	SOG         *float64
	COG         *float64
	Heading     *float64
	ROT         *float64
	NavStatus   *int
	PosAccuracy bool
	RAIM        bool
	MsgType     int
	Source      string
	// FlagCode is the sorted set of detector codes this fix triggered. The
	// traffic layer sets it before persistence; an empty value means the fix
	// was clean. Storing it with the fix lets a restarted server rebuild its
	// incident state from disk.
	FlagCode string
}

// Vessel is the latest known static metadata for an MMSI.
type Vessel struct {
	MMSI        int64
	Name        string
	CallSign    string
	IMO         *int64
	ShipType    *int
	Flag        string
	LengthM     *float64
	BeamM       *float64
	DraughtM    *float64
	Destination string
	UpdatedAt   time.Time
	Source      string
}

// VesselPosition joins the latest observed fix with vessel metadata.
type VesselPosition struct {
	Vessel Vessel
	Fix    Fix
}

// Anomaly is a versioned, explainable detector result. Evidence is stored as
// raw JSON so the API can return the exact numbers used by the detector.
type Anomaly struct {
	ID              int64
	MMSI            int64
	Code            string
	DetectorVersion string
	StartedAt       time.Time
	EndedAt         time.Time
	Severity        float64
	Confidence      float64
	Summary         string
	Evidence        json.RawMessage
	// IncidentID groups consecutive findings with the same code that were not
	// separated by a clean fix. The UI lists only the first finding per
	// incident but still highlights every flagged point on the map.
	IncidentID int64
	// RelatedMMSI is set for pair events (identity conflicts, correlated
	// jumps, suspected collisions). The lower MMSI stays in MMSI so the pair
	// has a stable, symmetric identity.
	RelatedMMSI int64
}

// BBox is [minLon, minLat, maxLon, maxLat].
type BBox struct {
	MinLon float64
	MinLat float64
	MaxLon float64
	MaxLat float64
}

// Valid reports whether the box is ordered and inside geographic bounds.
func (b BBox) Valid() bool {
	return b.MinLon >= -180 && b.MaxLon <= 180 &&
		b.MinLat >= -90 && b.MaxLat <= 90 &&
		b.MinLon < b.MaxLon && b.MinLat < b.MaxLat
}

// Ptr is a convenience helper for optional AIS fields in tests and adapters.
func Ptr[T any](v T) *T { return &v }

// ValidMMSI rejects the sentinel values that appear in AIS feeds.
func ValidMMSI(mmsi int64) bool {
	if mmsi < 100000000 || mmsi > 999999999 {
		return false
	}
	switch mmsi {
	case 111111111, 123456789, 999999999:
		return false
	}
	return true
}
