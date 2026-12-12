// Package scenario expands the synthetic detection fixtures in
// internal/detector/testdata/scenarios into AIS tracks, runs them through the
// detector pipeline, and checks the expected outcome.
//
// A fixture describes each vessel as a start position and a list of legs
// (course, speed, heading offset, dark periods, spoofed positions). The
// expected outcome is a list of requirements, each a count range for a set of
// finding codes. A requirement that the current detectors cannot meet carries
// a "pending" marker naming the plan step that fixes it
// (docs/plans/detect-rule-tuning.md); removing the marker is all it takes to
// make it a hard assertion.
package scenario

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"ais-scope/internal/core"
	"ais-scope/internal/detector"
	"ais-scope/internal/replay"
)

// Fixture is one scenario file.
type Fixture struct {
	Name        string        `json:"name"`
	Kind        string        `json:"kind"` // "priority" or "noise"
	Plan        string        `json:"plan"` // finding or priority it covers
	Description string        `json:"description"`
	Start       time.Time     `json:"start"`
	Vessels     []Vessel      `json:"vessels"`
	Expect      []Requirement `json:"expect"`
	path        string
}

// Vessel is one track in a fixture.
type Vessel struct {
	MMSI     int64    `json:"mmsi"`
	Name     string   `json:"name"`
	ShipType *int     `json:"ship_type"`
	LengthM  *float64 `json:"length_m"`
	Lat      float64  `json:"lat"`
	Lon      float64  `json:"lon"`
	// OffsetMin delays the vessel's first fix relative to the fixture start.
	OffsetMin float64 `json:"offset_min"`
	// StepS is the fix interval. Digitraffic delivers about one fix a minute.
	StepS float64 `json:"step_s"`
	Legs  []Leg   `json:"legs"`
}

// Leg is a stretch of constant (or linearly ramped) motion.
type Leg struct {
	Min float64 `json:"min"`
	// True motion over ground. SOGTo/COGTo ramp linearly over the leg.
	SOG   float64  `json:"sog"`
	SOGTo *float64 `json:"sog_to"`
	COG   *float64 `json:"cog"`
	COGTo *float64 `json:"cog_to"`
	// To moves the vessel in a straight line to this point over the leg,
	// overriding SOG and COG. Typical for dark legs.
	To *Point `json:"to"`
	// Heading is COG + HdgOffset unless Hdg sets it absolutely. HdgOffsetTo
	// and HdgTo ramp it. NoHdg reports no heading at all.
	HdgOffset   float64  `json:"hdg_offset"`
	HdgOffsetTo *float64 `json:"hdg_offset_to"`
	Hdg         *float64 `json:"hdg"`
	HdgTo       *float64 `json:"hdg_to"`
	NoHdg       bool     `json:"no_hdg"`
	// Saw adds a sawtooth to the true and reported SOG.
	Saw *Saw `json:"saw"`
	// Nav sets the reported navigational status from this leg on.
	Nav *int `json:"nav"`
	// Dark legs emit no fixes; the vessel still moves.
	Dark bool `json:"dark"`
	// ReportSOG replaces the reported SOG (a bad or spoofed speed).
	ReportSOG *float64 `json:"report_sog"`
	// Spoof replaces the reported position while the true position moves on.
	Spoof *Spoof `json:"spoof"`
	// StepS overrides the vessel's fix interval for this leg.
	StepS float64 `json:"step_s"`
}

type Point struct {
	Lat float64 `json:"lat"`
	Lon float64 `json:"lon"`
}

type Saw struct {
	AmpKn     float64 `json:"amp_kn"`
	PeriodMin float64 `json:"period_min"`
}

// Spoof reports positions at Lat/Lon, or on a circle of RadiusM around it
// that completes one turn every PeriodMin of wall-clock time. JitterM scatters fixes
// deterministically around the point.
type Spoof struct {
	Lat       float64  `json:"lat"`
	Lon       float64  `json:"lon"`
	RadiusM   float64  `json:"radius_m"`
	PeriodMin float64  `json:"period_min"`
	JitterM   float64  `json:"jitter_m"`
	SOG       *float64 `json:"sog"`
	COG       *float64 `json:"cog"`
}

// Requirement is one expected outcome: the number of findings whose code is
// in Codes (optionally restricted to one MMSI or to evidence values) must lie
// in [Min, Max]. With PerVessel the range applies to every fixture vessel
// separately. Without Min and Max, at least one finding is required.
type Requirement struct {
	ID        string         `json:"id"`
	Why       string         `json:"why"`
	Codes     []string       `json:"codes"`
	MMSI      int64          `json:"mmsi"`
	PerVessel bool           `json:"per_vessel"`
	Evidence  map[string]any `json:"evidence"`
	Min       *int           `json:"min"`
	Max       *int           `json:"max"`
	// Pending maps a mode ("live", "full", or "*" for both) to the reason the
	// current detectors fail, starting with the plan step that fixes it:
	// "step 4: ...".
	Pending map[string]string `json:"pending"`
}

// PriorityMacro in a requirement's codes expands to replay.PriorityCodes.
const PriorityMacro = "@priority"

// Load reads every *.json fixture in dir, sorted by file name.
func Load(dir string) ([]Fixture, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		return nil, err
	}
	sort.Strings(paths)
	out := []Fixture{}
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		var f Fixture
		dec := json.NewDecoder(strings.NewReader(string(data)))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&f); err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		f.path = p
		if err := f.validate(); err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		out = append(out, f)
	}
	return out, nil
}

func (f Fixture) validate() error {
	if f.Name == "" || (f.Kind != "priority" && f.Kind != "noise") {
		return fmt.Errorf("fixture needs a name and kind priority|noise")
	}
	if f.Start.IsZero() || len(f.Vessels) == 0 || len(f.Expect) == 0 {
		return fmt.Errorf("fixture needs start, vessels and expect")
	}
	ids := map[string]bool{}
	for _, r := range f.Expect {
		if r.ID == "" || ids[r.ID] || len(r.Codes) == 0 {
			return fmt.Errorf("requirement %q needs a unique id and codes", r.ID)
		}
		ids[r.ID] = true
		for mode, reason := range r.Pending {
			if mode != "*" && mode != ModeLive && mode != ModeFull {
				return fmt.Errorf("requirement %q: unknown pending mode %q", r.ID, mode)
			}
			if !strings.HasPrefix(reason, "step ") {
				return fmt.Errorf("requirement %q: pending reason must start with \"step N:\"", r.ID)
			}
		}
	}
	for _, v := range f.Vessels {
		if v.MMSI == 0 || len(v.Legs) == 0 {
			return fmt.Errorf("vessel needs mmsi and legs")
		}
		for i, l := range v.Legs {
			if l.Min <= 0 {
				return fmt.Errorf("vessel %d leg %d: min must be positive", v.MMSI, i)
			}
			if l.COG == nil && l.To == nil && l.SOG > 0 {
				return fmt.Errorf("vessel %d leg %d: moving leg needs cog or to", v.MMSI, i)
			}
		}
	}
	return nil
}

// Tracks expands the fixture into time-ordered fixes per MMSI and the vessel
// metadata the batch stage sees.
func (f Fixture) Tracks() (map[int64][]core.Fix, map[int64]core.Vessel) {
	tracks := map[int64][]core.Fix{}
	vessels := map[int64]core.Vessel{}
	for _, v := range f.Vessels {
		tracks[v.MMSI] = v.expand(f.Start)
		vessels[v.MMSI] = core.Vessel{
			MMSI: v.MMSI, Name: v.Name, ShipType: v.ShipType, LengthM: v.LengthM,
			UpdatedAt: f.Start, Source: "scenario",
		}
	}
	return tracks, vessels
}

func (v Vessel) expand(start time.Time) []core.Fix {
	step := v.StepS
	if step <= 0 {
		step = 60
	}
	lat, lon := v.Lat, v.Lon
	t := start.Add(time.Duration(v.OffsetMin * float64(time.Minute)))
	var cog, hdg float64
	nav := -1
	out := []core.Fix{}
	nextFix := t
	jitterSeq := 0
	const dt = time.Second
	for _, l := range v.Legs {
		legStep := step
		if l.StepS > 0 {
			legStep = l.StepS
		}
		dur := time.Duration(l.Min * float64(time.Minute))
		legStart := t
		fromLat, fromLon := lat, lon
		if l.Nav != nil {
			nav = *l.Nav
		}
		// A leg's first fix follows the previous one by its own step, so
		// changing the step between legs does not bunch fixes.
		if !l.Dark && nextFix.Before(legStart) {
			nextFix = legStart
		}
		prevHdg := math.NaN()
		for el := time.Duration(0); el < dur; el += dt {
			frac := float64(el) / float64(dur)
			sog := ramp(l.SOG, l.SOGTo, frac)
			if l.Saw != nil && l.Saw.PeriodMin > 0 {
				phase := math.Mod(el.Minutes(), l.Saw.PeriodMin) / l.Saw.PeriodMin
				sog += l.Saw.AmpKn * (2*phase - 1)
			}
			if l.To != nil {
				cog = core.BearingDeg(lat, lon, l.To.Lat, l.To.Lon)
				remaining := core.DistanceM(fromLat, fromLon, l.To.Lat, l.To.Lon)
				sog = core.Knots(remaining / dur.Seconds())
			} else if l.COG != nil {
				cog = rampAngle(*l.COG, l.COGTo, frac)
			}
			switch {
			case l.Hdg != nil:
				hdg = rampAngle(*l.Hdg, l.HdgTo, frac)
			default:
				hdg = norm360(cog + ramp(l.HdgOffset, l.HdgOffsetTo, frac))
			}
			// Rate of turn follows the heading ramp within the leg; a heading
			// step between legs is a fixture discontinuity, not a turn.
			rot := 0.0
			if !math.IsNaN(prevHdg) {
				rot = core.Wrap180(hdg-prevHdg) * 60 / dt.Seconds()
			}
			prevHdg = hdg
			now := legStart.Add(el)
			if !l.Dark && !now.Before(nextFix) {
				out = append(out, v.fix(now, lat, lon, sog, cog, hdg, rot, nav, l, &jitterSeq))
				nextFix = now.Add(time.Duration(legStep * float64(time.Second)))
			}
			if l.To != nil {
				// Straight-line interpolation is exact regardless of step.
				f := float64(el+dt) / float64(dur)
				lat = fromLat + (l.To.Lat-fromLat)*f
				lon = fromLon + (l.To.Lon-fromLon)*f
			} else if sog > 0 {
				lat, lon = destination(lat, lon, cog, sog*1852/3600*dt.Seconds())
			}
		}
		t = legStart.Add(dur)
		if l.Dark {
			nextFix = t
		}
	}
	return out
}

func (v Vessel) fix(at time.Time, lat, lon, sog, cog, hdg, rot float64, nav int, l Leg, seq *int) core.Fix {
	repLat, repLon, repSOG, repCOG := lat, lon, math.Max(sog, 0), cog
	if l.ReportSOG != nil {
		repSOG = *l.ReportSOG
	}
	if s := l.Spoof; s != nil {
		repLat, repLon = s.Lat, s.Lon
		if s.RadiusM > 0 && s.PeriodMin > 0 {
			// The phase follows wall-clock time, so consecutive spoof legs
			// continue the same circle.
			angle := 360 * math.Mod(float64(at.Unix())/60, s.PeriodMin) / s.PeriodMin
			repLat, repLon = destination(s.Lat, s.Lon, angle, s.RadiusM)
			repCOG = norm360(angle + 90)
		}
		if s.JitterM > 0 {
			*seq++
			// Deterministic scatter: golden-angle spiral.
			angle := math.Mod(float64(*seq)*137.508, 360)
			r := s.JitterM * math.Sqrt(math.Mod(float64(*seq)*0.618034, 1))
			repLat, repLon = destination(repLat, repLon, angle, r)
		}
		if s.SOG != nil {
			repSOG = *s.SOG
		}
		if s.COG != nil {
			repCOG = *s.COG
		}
	}
	f := core.Fix{
		MMSI: v.MMSI, EventTS: at, ReceivedAt: at.Add(2 * time.Second),
		Lat: round6(repLat), Lon: round6(repLon),
		SOG: core.Ptr(math.Round(repSOG*10) / 10), COG: core.Ptr(math.Round(norm360(repCOG)*10) / 10),
		PosAccuracy: true, MsgType: 1, Source: "scenario",
	}
	if !l.NoHdg {
		f.Heading = core.Ptr(math.Round(norm360(hdg)))
		f.ROT = core.Ptr(math.Round(rot*10) / 10)
	}
	if nav >= 0 {
		f.NavStatus = core.Ptr(nav)
	}
	return f
}

func ramp(from float64, to *float64, frac float64) float64 {
	if to == nil {
		return from
	}
	return from + (*to-from)*frac
}

func rampAngle(from float64, to *float64, frac float64) float64 {
	if to == nil {
		return norm360(from)
	}
	return norm360(from + core.Wrap180(*to-from)*frac)
}

func norm360(deg float64) float64 {
	deg = math.Mod(deg, 360)
	if deg < 0 {
		deg += 360
	}
	return deg
}

func round6(v float64) float64 { return math.Round(v*1e6) / 1e6 }

func destination(lat, lon, bearingDeg, distanceM float64) (float64, float64) {
	const r = 6371008.8
	toRad := math.Pi / 180
	d := distanceM / r
	b := bearingDeg * toRad
	la := lat * toRad
	lo := lon * toRad
	la2 := math.Asin(math.Sin(la)*math.Cos(d) + math.Cos(la)*math.Sin(d)*math.Cos(b))
	lo2 := lo + math.Atan2(math.Sin(b)*math.Sin(d)*math.Cos(la), math.Cos(d)-math.Sin(la)*math.Sin(la2))
	return la2 / toRad, core.Wrap180(lo2 / toRad)
}

// Evaluation modes.
const (
	// ModeFull runs the reevaluate pipeline (replay.Evaluate) over the whole
	// full-resolution track: what the detectors can do when given the data.
	ModeFull = "full"
	// ModeLive streams the fixes one poll at a time through one detector Set
	// and Batch over a bounded per-vessel window, the way traffic.Buffer does.
	ModeLive = "live"
)

// Modes lists the evaluation modes in test order.
var Modes = []string{ModeLive, ModeFull}

// LiveWindow is the size of traffic.Buffer's per-vessel high-resolution
// ring, about 3 h of raw fixes.
const LiveWindow = detector.LiveWindowFixes

// Run evaluates the fixture in the given mode, with the bundled land mask
// that production loads (LandMask).
func Run(f Fixture, mode string) []core.Anomaly {
	tracks, vessels := f.Tracks()
	switch mode {
	case ModeLive:
		return RunLive(tracks, vessels, LiveWindow, time.Minute)
	default:
		return replay.EvaluateEnv(tracks, vessels, replay.Env{Land: LandMask(), Coverage: Coverage()})
	}
}

var (
	landOnce sync.Once
	landMask detector.LandMask

	coverageOnce sync.Once
	coverage     detector.CoverageFunc
)

// Coverage is the bundled receiver coverage mask (web/data/coverage.geojson),
// the default `serve` and `reevaluate` load. It is nil if the file is
// missing, which treats everywhere as covered.
func Coverage() detector.CoverageFunc {
	coverageOnce.Do(func() {
		_, file, _, ok := runtime.Caller(0)
		if !ok {
			return
		}
		path := filepath.Join(filepath.Dir(file), "..", "..", "..", "web", "data", "coverage.geojson")
		if mask, err := detector.LoadCoverageMaskFile(path); err == nil {
			coverage = mask.Func()
		}
	})
	return coverage
}

// LandMask is the bundled coastline minus lakes (web/data), the default
// `serve` and `reevaluate` load. It is nil if the files are missing.
func LandMask() detector.LandMask {
	landOnce.Do(func() {
		_, file, _, ok := runtime.Caller(0)
		if !ok {
			return
		}
		data := filepath.Join(filepath.Dir(file), "..", "..", "..", "web", "data")
		mask, err := detector.LoadLandMaskFiles(
			filepath.Join(data, "baltic_land.geojson"), filepath.Join(data, "inland_water.geojson"))
		if err == nil {
			landMask = mask
		}
	})
	return landMask
}
