package ais

import (
	"os"
	"testing"
	"time"

	"ais-scope/internal/core"
)

func TestParseLocationsRecordedFixture(t *testing.T) {
	data, err := os.ReadFile("../../testdata/digitraffic_locations.json")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 19, 17, 15, 0, 0, time.UTC)
	fixes, stats, err := ParseLocations(data, SourceName, now)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Seen != 30 || len(fixes) != 30 || stats.Rejected != 0 {
		t.Fatalf("stats = %+v, fixes = %d", stats, len(fixes))
	}
	var first core.Fix
	for _, f := range fixes {
		if f.MMSI == 273123220 {
			first = f
			break
		}
	}
	if first.MMSI == 0 || first.Source != SourceName {
		t.Fatalf("fixture vessel 273123220 missing: %+v", first)
	}
	if first.Lon < 8.5 || first.Lon > 31 || first.Lat < 52.5 || first.Lat > 66.5 {
		t.Fatalf("GeoJSON coordinates were not decoded as [lon, lat]: %+v", first)
	}
	if !first.EventTS.Equal(time.UnixMilli(1795041513702)) {
		t.Fatalf("event time = %s, want receiver timestampExternal", first.EventTS)
	}
	if !first.ReceivedAt.Equal(now) {
		t.Fatalf("received_at = %s, want injected clock", first.ReceivedAt)
	}
	for i := 1; i < len(fixes); i++ {
		prev, cur := fixes[i-1], fixes[i]
		if cur.MMSI < prev.MMSI || (cur.MMSI == prev.MMSI && cur.EventTS.Before(prev.EventTS)) {
			t.Fatalf("fixes are not sorted by (mmsi, event_ts) at index %d", i)
		}
	}
}

func TestNormalizeLocationsRejectsSentinelsAndPrefersAccuracy(t *testing.T) {
	now := time.Unix(1795000000, 0).UTC()
	base := func(mmsi int64, lon, lat float64, tsMs int64) locationFeature {
		f := locationFeature{MMSI: mmsi}
		f.Geometry.Type = "Point"
		f.Geometry.Coordinates = []float64{lon, lat}
		f.Properties.MMSI = mmsi
		f.Properties.TimestampExternal = tsMs
		f.Properties.Timestamp = 42 // second-of-minute only; must be ignored
		f.Properties.SOG = 12
		f.Properties.COG = 90
		f.Properties.Heading = 90
		return f
	}

	features := []locationFeature{
		base(0, 0, 0, 1000),            // missing MMSI + null island
		base(100, 20, 60, 1000),        // invalid MMSI
		base(230123456, 0, 0, 1000),    // null island
		base(230123456, 200, 60, 1000), // invalid longitude
		base(230123456, 20, 60, 0),     // missing timestamp
		base(230123456, 20, 60, 1000),
	}
	features[5].Properties.PosAccuracy = false
	features[5].Properties.Heading = 511
	features[5].Properties.ROT = -128
	features[5].Properties.SOG = 102.3
	dup := base(230123456, 20.0001, 60.0001, 1000)
	dup.Properties.PosAccuracy = true
	dup.Properties.SOG = 102.3
	dup.Properties.Heading = 511
	dup.Properties.ROT = -128
	features = append(features, dup)
	late := base(230123456, 20.1, 60.1, 2000)
	features = append(features, late)

	fixes, stats := NormalizeLocations(features, "test", now)
	if stats.Seen != 8 || stats.Rejected != 5 || stats.Duplicates != 1 || len(fixes) != 2 {
		t.Fatalf("stats = %+v, fixes = %d", stats, len(fixes))
	}
	if fixes[0].Lon != 20.0001 || fixes[0].Lat != 60.0001 {
		t.Fatalf("accuracy-preferring dedupe failed: %+v", fixes[0])
	}
	if fixes[0].SOG != nil || fixes[0].Heading != nil || fixes[0].ROT != nil {
		t.Fatalf("AIS sentinels were not nulled: %+v", fixes[0])
	}
	if fixes[0].EventTS != time.UnixMilli(1000).UTC() {
		t.Fatalf("unexpected event time: %s", fixes[0].EventTS)
	}
}

func TestParseVesselsFixtureAndMID(t *testing.T) {
	data, err := os.ReadFile("../../testdata/digitraffic_vessels.json")
	if err != nil {
		t.Fatal(err)
	}
	vessels, err := ParseVessels(data, SourceName, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if len(vessels) != 40 {
		t.Fatalf("got %d vessels, want 40", len(vessels))
	}
	// The recorded snapshot: KATJA (IMO 9454838) is a 115 m x 14 m cargo
	// ship with 6.6 m draught (A=101 B=14 C=8 D=6 draught=66).
	for _, v := range vessels {
		if v.MMSI == 304134000 {
			if deref(v.LengthM) != 115 || deref(v.BeamM) != 14 || deref(v.DraughtM) != 6.6 {
				t.Fatalf("KATJA dimensions: length %v beam %v draught %v", deref(v.LengthM), deref(v.BeamM), deref(v.DraughtM))
			}
		}
	}
	foundFI := false
	for _, v := range vessels {
		if v.MMSI/1000000 == 230 {
			foundFI = true
			if v.Flag != "FI" {
				t.Fatalf("Finnish MID mapped to %q", v.Flag)
			}
		}
	}
	if !foundFI {
		t.Fatal("fixture should contain at least one Finnish MMSI")
	}

	// AIS draught is in decimetres, the reference points in metres.
	synthetic := []byte(`[{"mmsi":230123456,"name":"TEST","referencePointA":100,"referencePointB":80,"referencePointC":20,"referencePointD":10,"draught":65,"timestamp":1}]`)
	parsed, err := ParseVessels(synthetic, SourceName, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	v := parsed[0]
	if v.LengthM == nil || *v.LengthM != 180 || v.BeamM == nil || *v.BeamM != 30 || v.DraughtM == nil || *v.DraughtM != 6.5 {
		t.Fatalf("unit conversion failed: length %v beam %v draught %v", deref(v.LengthM), deref(v.BeamM), deref(v.DraughtM))
	}
}

func deref(p *float64) float64 {
	if p == nil {
		return -1
	}
	return *p
}
