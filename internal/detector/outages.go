package detector

import (
	"sort"
	"time"
)

// Ingest outages (finding B8).
//
// When the server restarts or the upstream feed stops, every vessel goes
// quiet at once. Those gaps are ours, not the vessels', so the dark-gap rule
// ignores any gap that overlaps a known outage. Live, traffic.Buffer records
// an outage whenever two successful polls are far apart (a restart included);
// reevaluate infers them from the stored fix times (IngestOutagesFromTimes).

// OutageFunc reports whether the ingest was down at some time in [from, to].
type OutageFunc func(from, to time.Time) bool

const (
	// OutageMinGap is the shortest ingest silence counted as an outage.
	OutageMinGap = 10 * time.Minute
	// outageQuietFraction: a minute with fewer fixes than this share of the
	// median minute counts as quiet, so a few late stragglers inside an
	// outage do not split it.
	outageQuietFraction = 0.1
	// outageKeep bounds the live list; older outages cannot touch a gap the
	// live window still holds.
	outageKeep = 7 * 24 * time.Hour
)

// IngestOutages is a list of intervals in which the ingest was down. It is
// not safe for concurrent use; the owner guards it.
type IngestOutages struct {
	spans [][2]time.Time
}

func NewIngestOutages() *IngestOutages { return &IngestOutages{} }

// Add records an outage from from to to.
func (o *IngestOutages) Add(from, to time.Time) {
	if !to.After(from) {
		return
	}
	o.spans = append(o.spans, [2]time.Time{from, to})
	if newest := o.spans[len(o.spans)-1][1]; len(o.spans) > 1 {
		cut := 0
		for cut < len(o.spans) && o.spans[cut][1].Before(newest.Add(-outageKeep)) {
			cut++
		}
		o.spans = o.spans[cut:]
	}
}

// Overlaps reports whether any outage intersects [from, to].
func (o *IngestOutages) Overlaps(from, to time.Time) bool {
	if o == nil {
		return false
	}
	for _, s := range o.spans {
		if s[0].Before(to) && s[1].After(from) {
			return true
		}
	}
	return false
}

// Len is the number of outages recorded.
func (o *IngestOutages) Len() int {
	if o == nil {
		return 0
	}
	return len(o.spans)
}

// Func returns Overlaps as an OutageFunc; a nil list gives a nil func.
func (o *IngestOutages) Func() OutageFunc {
	if o == nil {
		return nil
	}
	return o.Overlaps
}

// IngestOutagesFromTimes infers outages from the times of every stored fix
// of every vessel: runs of at least OutageMinGap quiet minutes, where a
// quiet minute has under a tenth of the fixes of the median minute that
// had any. Only use it on fleet-wide data; a single vessel's track is all
// "outage" while it is dark.
func IngestOutagesFromTimes(times []time.Time) *IngestOutages {
	o := NewIngestOutages()
	if len(times) == 0 {
		return o
	}
	minutes := make([]int64, len(times))
	for i, t := range times {
		minutes[i] = t.Unix() / 60
	}
	sort.Slice(minutes, func(i, j int) bool { return minutes[i] < minutes[j] })
	first, last := minutes[0], minutes[len(minutes)-1]
	counts := make([]int, last-first+1)
	for _, m := range minutes {
		counts[m-first]++
	}
	// The median of the minutes that had traffic: a long hole would make
	// the median of all minutes zero.
	sorted := []int{}
	for _, c := range counts {
		if c > 0 {
			sorted = append(sorted, c)
		}
	}
	sort.Ints(sorted)
	quiet := float64(sorted[len(sorted)/2]) * outageQuietFraction
	minRun := int(OutageMinGap / time.Minute)
	run := 0
	for i := 0; i <= len(counts); i++ {
		if i < len(counts) && float64(counts[i]) < quiet {
			run++
			continue
		}
		if run >= minRun {
			from := time.Unix((first+int64(i-run))*60, 0).UTC()
			o.Add(from, from.Add(time.Duration(run)*time.Minute))
		}
		run = 0
	}
	return o
}
