package traffic

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"ais-scope/internal/core"
	"ais-scope/internal/store"
)

var testStart = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

type stubDetector struct {
	flagFor map[float64]string
}

func (d *stubDetector) Evaluate(fixes []core.Fix) []core.Anomaly {
	if len(fixes) == 0 {
		return nil
	}
	last := fixes[len(fixes)-1]
	code := d.flagFor[last.Lat]
	if code == "" {
		return nil
	}
	return []core.Anomaly{{
		MMSI:            last.MMSI,
		Code:            code,
		DetectorVersion: "stub-v1",
		StartedAt:       fixes[len(fixes)-2].EventTS,
		EndedAt:         last.EventTS,
		Severity:        0.7,
		Confidence:      0.9,
		Summary:         code + " triggered",
		Evidence:        []byte(`{"detector":"stub"}`),
	}}
}

func testFix(lat float64, at time.Time) core.Fix {
	return core.Fix{
		MMSI: 230000001, EventTS: at, ReceivedAt: at.Add(time.Second),
		Lat: lat, Lon: 24 + lat/1000, PosAccuracy: true, MsgType: 1, Source: "test",
	}
}

func newTestBuffer(t *testing.T, cfg Config, detector Detector) (*Buffer, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "traffic.db"), 100<<20, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if cfg.MaxRAMBytes <= 0 {
		cfg.MaxRAMBytes = 1 << 20
	}
	return New(st, cfg, WithDetector(detector)), st
}

func TestVersionIncrementsPerSnapshot(t *testing.T) {
	ctx := context.Background()
	b, _ := newTestBuffer(t, Config{NormalInterval: 10 * time.Minute, FlagInterval: 5 * time.Minute}, &stubDetector{})
	if got := b.Version(); got != 0 {
		t.Fatalf("initial version = %d, want 0", got)
	}
	if _, err := b.Ingest(ctx, []core.Fix{testFix(60, testStart)}, nil, testStart.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := b.Version(); got != 1 {
		t.Fatalf("version after ingest = %d, want 1", got)
	}
}

func TestFixesReturnsNewestBoundedTail(t *testing.T) {
	ctx := context.Background()
	b, st := newTestBuffer(t, Config{NormalInterval: 10 * time.Minute, FlagInterval: 5 * time.Minute}, &stubDetector{})
	fixes := make([]core.Fix, 10)
	for i := range fixes {
		fixes[i] = testFix(60, testStart.Add(time.Duration(i)*time.Minute))
	}
	if _, err := st.UpsertFixes(ctx, fixes); err != nil {
		t.Fatal(err)
	}
	got, err := b.Fixes(ctx, 230000001, time.Time{}, time.Time{}, 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || !got[0].EventTS.Equal(testStart.Add(7*time.Minute)) ||
		!got[2].EventTS.Equal(testStart.Add(9*time.Minute)) {
		t.Fatalf("newest tail = %+v", got)
	}
}

func TestAnomaliesReturnsNewestBoundedSet(t *testing.T) {
	ctx := context.Background()
	b, st := newTestBuffer(t, Config{NormalInterval: 10 * time.Minute, FlagInterval: 5 * time.Minute}, &stubDetector{})
	codes := []string{"A", "B", "C", "D"}
	for i, code := range codes {
		start := testStart.Add(time.Duration(i) * time.Minute)
		anomaly := core.Anomaly{
			MMSI: 230000001, Code: code, DetectorVersion: "stub-v1",
			StartedAt: start, EndedAt: start.Add(time.Second),
			Severity: 0.5, Confidence: 0.9, Summary: code,
			Evidence: json.RawMessage(`{}`),
		}
		if _, err := st.UpsertAnomalies(ctx, []core.Anomaly{anomaly}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := b.Anomalies(ctx, time.Time{}, time.Time{}, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Code != "D" || got[1].Code != "C" {
		t.Fatalf("newest anomalies = %+v", got)
	}
}

func diskFixCount(t *testing.T, st *store.Store, mmsi int64) int {
	t.Helper()
	fixes, err := st.Fixes(context.Background(), mmsi, time.Time{}, time.Time{}, 10000)
	if err != nil {
		t.Fatal(err)
	}
	return len(fixes)
}

func TestNormalTrafficStaysInRAMUntilFlush(t *testing.T) {
	ctx := context.Background()
	b, st := newTestBuffer(t, Config{NormalInterval: 10 * time.Minute, FlagInterval: 5 * time.Minute}, &stubDetector{})
	fixes := make([]core.Fix, 0, 31)
	for i := 0; i <= 30; i++ {
		fixes = append(fixes, testFix(60, testStart.Add(time.Duration(i)*time.Minute)))
	}
	result, err := b.Ingest(ctx, fixes, nil, testStart.Add(31*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if result.RAMFixes != 4 {
		t.Fatalf("RAM fixes = %d, want 4 (one per 10 minutes)", result.RAMFixes)
	}
	if result.PersistedFixes != 0 {
		t.Fatalf("normal traffic persisted %d fixes before shutdown", result.PersistedFixes)
	}
	if got := diskFixCount(t, st, 230000001); got != 0 {
		t.Fatalf("disk fixes before flush = %d, want 0", got)
	}
	live, err := b.Fixes(ctx, 230000001, time.Time{}, time.Time{}, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if len(live) != 4 {
		t.Fatalf("live track points = %d, want 4 (10-minute samples + newest)", len(live))
	}
	if got := live[len(live)-1].EventTS; !got.Equal(testStart.Add(30 * time.Minute)) {
		t.Fatalf("newest fix = %v, want %v", got, testStart.Add(30*time.Minute))
	}
	written, err := b.Flush(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if written != 4 {
		t.Fatalf("flushed fixes = %d, want 4", written)
	}
	if got := diskFixCount(t, st, 230000001); got != 4 {
		t.Fatalf("disk fixes after flush = %d, want 4", got)
	}
}

func TestFlaggedTrafficUsesFiveMinuteResolution(t *testing.T) {
	ctx := context.Background()
	det := &stubDetector{flagFor: map[float64]string{61: "FLAG_A", 62: "FLAG_B"}}
	b, st := newTestBuffer(t, Config{NormalInterval: 10 * time.Minute, FlagInterval: 5 * time.Minute}, det)
	fixes := []core.Fix{
		testFix(60, testStart),
		testFix(61, testStart.Add(10*time.Second)),               // first flag: save
		testFix(61, testStart.Add(20*time.Second)),               // same flag < 5 min: RAM only
		testFix(62, testStart.Add(30*time.Second)),               // different flag: save
		testFix(62, testStart.Add(40*time.Second)),               // same flag < 5 min: RAM only
		testFix(62, testStart.Add(5*time.Minute+50*time.Second)), // same flag >= 5 min: save
	}
	result, err := b.Ingest(ctx, fixes, nil, testStart.Add(10*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	// t0 is promoted to disk with the first flag, then three flagged fixes are
	// stored immediately. The two throttled fixes stay pending in RAM.
	if result.PersistedFixes != 4 {
		t.Fatalf("persisted fixes = %d, want 4", result.PersistedFixes)
	}
	if result.PendingAnomalies != 2 {
		t.Fatalf("pending anomalies = %d, want 2", result.PendingAnomalies)
	}
	if got := diskFixCount(t, st, 230000001); got != 4 {
		t.Fatalf("disk fixes = %d, want 4", got)
	}
	anomalies, err := b.Anomalies(ctx, time.Time{}, time.Time{}, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(anomalies) != 5 {
		t.Fatalf("merged anomalies = %d, want 5", len(anomalies))
	}
	// A restart gets the pending flags and their incident IDs from the flush.
	if _, err := b.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	reloaded, err := Open(ctx, st, Config{NormalInterval: 10 * time.Minute, FlagInterval: 5 * time.Minute}, WithDetector(det))
	if err != nil {
		t.Fatal(err)
	}
	after, err := reloaded.Anomalies(ctx, time.Time{}, time.Time{}, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != 5 {
		t.Fatalf("anomalies after reload = %d, want 5", len(after))
	}
}

func TestIncidentBoundaries(t *testing.T) {
	ctx := context.Background()
	det := &stubDetector{flagFor: map[float64]string{61: "FLAG_A", 62: "FLAG_B"}}
	b, _ := newTestBuffer(t, Config{}, det)
	fixes := []core.Fix{
		testFix(60, testStart),
		testFix(61, testStart.Add(time.Minute)),   // incident 1
		testFix(61, testStart.Add(2*time.Minute)), // incident 1 (same flag)
		testFix(60, testStart.Add(7*time.Minute)), // clean stored at 5-min resolution: ends incident
		testFix(61, testStart.Add(8*time.Minute)), // incident 2
		testFix(62, testStart.Add(9*time.Minute)), // incident 3 (different flag)
	}
	if _, err := b.Ingest(ctx, fixes, nil, testStart.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	anomalies, err := b.Anomalies(ctx, time.Time{}, time.Time{}, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(anomalies) != 4 {
		t.Fatalf("anomalies = %d, want 4", len(anomalies))
	}
	counts := map[int64]int{}
	for _, a := range anomalies {
		counts[a.IncidentID]++
	}
	if len(counts) != 3 || counts[0] != 0 {
		t.Fatalf("incident counts = %v, want three non-zero incidents", counts)
	}
}

func TestShortCleanGapStaysInOneIncident(t *testing.T) {
	ctx := context.Background()
	det := &stubDetector{flagFor: map[float64]string{61: "FLAG_A"}}
	b, st := newTestBuffer(t, Config{FlagInterval: 5 * time.Minute}, det)
	fixes := []core.Fix{
		testFix(60, testStart),                     // normal RAM fix, promoted later
		testFix(61, testStart.Add(time.Minute)),    // first flag: save, incident 1
		testFix(60, testStart.Add(2*time.Minute)),  // clean < 5 min: RAM only
		testFix(61, testStart.Add(3*time.Minute)),  // same flag < 5 min: RAM only, incident 1
		testFix(61, testStart.Add(7*time.Minute)),  // same flag >= 5 min: save, incident 1
		testFix(60, testStart.Add(8*time.Minute)),  // clean < 5 min: RAM only
		testFix(60, testStart.Add(12*time.Minute)), // clean >= 5 min: save, incident 1 ends
		testFix(61, testStart.Add(13*time.Minute)), // flag after stored clean: save, incident 2
	}
	if _, err := b.Ingest(ctx, fixes, nil, testStart.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	anomalies, err := b.Anomalies(ctx, time.Time{}, time.Time{}, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(anomalies) != 4 {
		t.Fatalf("anomalies = %d, want 4", len(anomalies))
	}
	counts := map[int64]int{}
	for _, a := range anomalies {
		counts[a.IncidentID]++
	}
	if len(counts) != 2 || !((counts[1] == 3 && counts[2] == 1) || (counts[1] == 1 && counts[2] == 3)) {
		t.Fatalf("incident counts = %v, want one incident with 3 flags and one with 1", counts)
	}
	if got := diskFixCount(t, st, 230000001); got != 5 {
		t.Fatalf("disk fixes = %d, want 5 (promoted history, two flags, one stored clean, one new flag)", got)
	}
}

func TestTeleportAndSimultaneousCooldown(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name string
		lat  float64
		code string
	}{
		{"teleport", 61, "TELEPORT"},
		{"simultaneous positions", 62, "MMSI_SIMULTANEOUS_POSITIONS"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			det := &stubDetector{flagFor: map[float64]string{tc.lat: tc.code}}
			b, _ := newTestBuffer(t, Config{
				NormalInterval:  10 * time.Minute,
				FlagInterval:    5 * time.Minute,
				AnomalyCooldown: 60 * time.Minute,
			}, det)

			fixes := []core.Fix{
				testFix(60, testStart),
				testFix(tc.lat, testStart.Add(1*time.Minute)), // first finding
				testFix(tc.lat, testStart.Add(2*time.Minute)), // suppressed
				testFix(tc.lat, testStart.Add(4*time.Minute)), // suppressed
			}
			// Stored clean fixes give the vessel a full quiet period.
			for minute := 8; minute <= 68; minute += 5 {
				fixes = append(fixes, testFix(60, testStart.Add(time.Duration(minute)*time.Minute)))
			}
			fixes = append(fixes, testFix(tc.lat, testStart.Add(69*time.Minute))) // quiet again

			if _, err := b.Ingest(ctx, fixes, nil, testStart.Add(70*time.Minute)); err != nil {
				t.Fatal(err)
			}
			anomalies, err := b.Anomalies(ctx, time.Time{}, time.Time{}, 100)
			if err != nil {
				t.Fatal(err)
			}
			if len(anomalies) != 2 {
				t.Fatalf("emitted anomalies = %d, want 2: %+v", len(anomalies), anomalies)
			}
			for _, a := range anomalies {
				if a.Code != tc.code {
					t.Fatalf("code = %s, want %s", a.Code, tc.code)
				}
			}
			if !anomalies[0].StartedAt.Equal(testStart.Add(68 * time.Minute)) {
				t.Fatalf("last finding started at %v, want %v",
					anomalies[0].StartedAt, testStart.Add(68*time.Minute))
			}
		})
	}
}

func TestAnomalyCooldownIsSharedBetweenFamilies(t *testing.T) {
	ctx := context.Background()
	det := &stubDetector{flagFor: map[float64]string{
		61: "TELEPORT",
		62: "MMSI_SIMULTANEOUS_POSITIONS",
	}}
	b, _ := newTestBuffer(t, Config{AnomalyCooldown: 60 * time.Minute}, det)
	fixes := []core.Fix{
		testFix(60, testStart),
		testFix(61, testStart.Add(time.Minute)),
		testFix(62, testStart.Add(2*time.Minute)),
	}
	if _, err := b.Ingest(ctx, fixes, nil, testStart.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	anomalies, err := b.Anomalies(ctx, time.Time{}, time.Time{}, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(anomalies) != 1 || anomalies[0].Code != "TELEPORT" {
		t.Fatalf("anomalies = %+v, want only the first teleport", anomalies)
	}
}

func TestSimultaneousJumpsAreOneInterferenceZone(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "traffic.db"), 100<<20, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	b := New(st, DefaultConfig())

	fixes := []core.Fix{}
	for i, mmsi := range []int64{230000001, 230000002, 230000003} {
		base := testStart.Add(time.Duration(i) * time.Second)
		from := testFix(60, base)
		from.MMSI = mmsi
		from.SOG = core.Ptr(12.0)
		to := testFix(60.1, base.Add(10*time.Second))
		to.MMSI = mmsi
		to.SOG = core.Ptr(12.0)
		fixes = append(fixes, from, to)
	}
	if _, err := b.Ingest(ctx, fixes, nil, testStart.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	anomalies, err := b.Anomalies(ctx, time.Time{}, time.Time{}, 100)
	if err != nil {
		t.Fatal(err)
	}
	codes := map[string]bool{}
	for _, a := range anomalies {
		codes[a.Code] = true
	}
	// Three vessels jumping to one point at once is GNSS interference: the
	// jumps' far ends are spoofed, so neither the teleport rule nor the
	// batch's correlated-jump rule sees them, and the point becomes one
	// regional zone finding (plan step 6).
	if !codes["INTERFERENCE_ZONE"] || codes["TELEPORT"] || codes["CORRELATED_POSITION_JUMPS"] {
		t.Fatalf("detector codes = %v, want only the interference zone", codes)
	}
}

func TestRAMBudgetKeepsNewestPosition(t *testing.T) {
	ctx := context.Background()
	const n = 600
	fixes := make([]core.Fix, 0, n)
	for i := 0; i < n; i++ {
		fixes = append(fixes, testFix(60, testStart.Add(time.Duration(i)*time.Minute)))
	}
	// 600 history fixes need ~43 KiB, the newest fix and replay index about
	// 22 KiB, so the budget forces the history to lose its oldest fixes. The
	// high-resolution ring counts towards the budget but is never evicted,
	// so the budget leaves room for it on top.
	ring := newHires()
	for _, f := range fixes {
		ring.add(f, true)
	}
	cfg := Config{MaxRAMBytes: 48<<10 + ring.bytes, NormalInterval: time.Minute, FlagInterval: 5 * time.Minute}
	b, _ := newTestBuffer(t, cfg, &stubDetector{})
	if _, err := b.Ingest(ctx, fixes, nil, testStart.Add(n*time.Minute)); err != nil {
		t.Fatal(err)
	}
	stats, err := b.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if stats.RAMBytes > cfg.MaxRAMBytes {
		t.Fatalf("RAM bytes %d exceed cap %d (%+v)", stats.RAMBytes, cfg.MaxRAMBytes, stats)
	}
	if stats.RAMPositions <= 1 || stats.RAMPositions >= n {
		t.Fatalf("RAM positions = %d, want some but not all of %d history fixes", stats.RAMPositions, n)
	}
	live, err := b.Fixes(ctx, 230000001, time.Time{}, time.Time{}, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if len(live) == 0 || !live[len(live)-1].EventTS.Equal(testStart.Add((n-1)*time.Minute)) {
		t.Fatalf("newest position was evicted: %v", live)
	}
	if len(live) >= n {
		t.Fatalf("Fixes returned %d fixes; the budget should have evicted some", len(live))
	}
}

func trackFix(mmsi int64, at time.Time) core.Fix {
	f := testFix(60, at)
	f.MMSI = mmsi
	f.Lon = 24 + float64(mmsi-230000000)/1000
	return f
}

func TestTrackLimitEvictsOldestUnflaggedTrack(t *testing.T) {
	ctx := context.Background()
	b, _ := newTestBuffer(t, Config{MaxTracks: 2}, &stubDetector{})
	fixes := []core.Fix{
		trackFix(230000001, testStart),
		trackFix(230000002, testStart.Add(time.Minute)),
		trackFix(230000003, testStart.Add(2*time.Minute)),
	}
	if _, err := b.Ingest(ctx, fixes, nil, testStart.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	stats, err := b.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Tracks != 2 || stats.MaxTracks != 2 {
		t.Fatalf("tracks = %+v, want 2 of 2", stats)
	}
	if _, ok := b.latest[230000001]; ok {
		t.Fatal("oldest track was not evicted")
	}
	live, err := b.Latest(ctx, core.BBox{MinLon: 24, MinLat: 59, MaxLon: 25, MaxLat: 61}, testStart.Add(time.Hour), 10)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[int64]bool{}
	for _, row := range live {
		seen[row.Fix.MMSI] = true
	}
	if len(seen) != 2 || !seen[230000002] || !seen[230000003] {
		t.Fatalf("live MMSIs = %v, want the two newest tracks", seen)
	}
}

func TestTrackLimitKeepsFlaggedTrack(t *testing.T) {
	ctx := context.Background()
	det := &stubDetector{flagFor: map[float64]string{61: "FLAG_A"}}
	b, _ := newTestBuffer(t, Config{MaxTracks: 1}, det)
	flagged := trackFix(230000001, testStart.Add(time.Second))
	flagged.Lat = 61
	fixes := []core.Fix{
		trackFix(230000001, testStart),
		flagged,
		trackFix(230000002, testStart.Add(time.Minute)),
		trackFix(230000003, testStart.Add(2*time.Minute)),
	}
	if _, err := b.Ingest(ctx, fixes, nil, testStart.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	stats, err := b.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Tracks != 1 {
		t.Fatalf("tracks = %+v, want 1", stats)
	}
	if _, ok := b.latest[230000001]; !ok {
		t.Fatal("flagged track was evicted")
	}
}
