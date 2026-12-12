// Command ais-scope runs the single-source POC: a bounded ingestor, read API,
// and static web UI.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"ais-scope/internal/ais"
	"ais-scope/internal/api"
	"ais-scope/internal/core"
	"ais-scope/internal/detector"
	"ais-scope/internal/ingest"
	"ais-scope/internal/replay"
	"ais-scope/internal/store"
	"ais-scope/internal/traffic"
)

const (
	defaultDB  = "data/ais-scope.db"
	defaultWeb = "web"
	// The land mask is the bundled map coastline minus its lakes.
	defaultLandMask  = "web/data/baltic_land.geojson"
	defaultWaterMask = "web/data/inland_water.geojson"
	defaultCoverage  = "web/data/coverage.geojson"
	defaultAddr      = ":8080"
	// The disk cap matches the RAM budget so a full graceful flush fits.
	defaultMaxMB     = 100
	defaultRAMMB     = 100
	absoluteMaxMB    = 1000
	defaultRetention = 24 * time.Hour
	defaultPoll      = time.Minute
	defaultLookback  = 5 * time.Minute
	userAgent        = "AISScope/0.1 (local development; https://example.invalid/ais-scope)"
)

// defaultMemoryLimit is a soft GC target for a 1 GB Raspberry Pi, so the
// garbage collector works harder before the machine starts swapping.
const defaultMemoryLimit = 300 << 20

// applyDefaultMemoryLimit sets the limit unless GOMEMLIMIT is already set.
func applyDefaultMemoryLimit() bool {
	if _, ok := os.LookupEnv("GOMEMLIMIT"); ok {
		return false
	}
	debug.SetMemoryLimit(defaultMemoryLimit)
	return true
}

func main() {
	applyDefaultMemoryLimit()
	// Use the machine's local clock and identify the zone on every log line.
	log.SetFlags(log.Ldate | log.Ltime)
	log.SetPrefix(strings.TrimSpace(time.Now().Format("MST -07:00")) + " ")
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "serve":
		err = serve(os.Args[2:])
	case "ingest":
		err = ingestOnce(os.Args[2:])
	case "reevaluate":
		err = reevaluate(os.Args[2:])
	case "help", "-h", "--help":
		usage()
		return
	default:
		usage()
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}
	if err != nil {
		log.Fatalf("error: %v", err)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `Usage: ais-scope <command> [options]

Commands:
  serve       Run the API, static UI, and background Digitraffic polling
  ingest      Ingest one snapshot (live, or from recorded fixture files)
  reevaluate  Re-run present detector rules over all stored positions

Run 'ais-scope <command> -h' for command options.`)
}

func serve(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	dbPath := fs.String("db", defaultDB, "SQLite file path")
	webDir := fs.String("web", defaultWeb, "static web directory")
	addr := fs.String("addr", defaultAddr, "listen address")
	maxMB := fs.Int("max-db-mb", defaultMaxMB, "database size cap in MiB (absolute max 1000)")
	maxRAMMB := fs.Int("max-ram-mb", defaultRAMMB, "RAM budget for normal AIS traffic in MiB")
	maxTracks := fs.Int("max-tracks", traffic.DefaultMaxTracks, "maximum live tracks kept in RAM")
	retention := fs.Duration("retention", defaultRetention, "position retention")
	poll := fs.Duration("poll", defaultPoll, "Digitraffic polling interval; 0 disables polling")
	lookback := fs.Duration("lookback", defaultLookback, "source time window per poll")
	landPath, waterPath := landFlags(fs)
	coveragePath := coverageFlag(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	mask := loadLandMask(*landPath, *waterPath)
	coverage, err := loadCoverage(fs, *coveragePath)
	if err != nil {
		return err
	}
	st, err := openStore(*dbPath, *maxMB, *retention)
	if err != nil {
		return err
	}
	defer st.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	buf, err := openTraffic(ctx, st, *maxRAMMB, *maxTracks, mask, coverage)
	if err != nil {
		return err
	}
	// Defers run in reverse order: flush RAM before closing the database, even
	// when the server is stopped with SIGTERM.
	defer func() {
		log.Printf("shutting down: saving live traffic to database")
		if _, err := buf.Flush(context.Background()); err != nil {
			log.Printf("flush live traffic: %v", err)
		}
	}()

	client := ais.NewClient("", userAgent, 20*time.Second)
	ingestor := ingest.New(client, st, ingest.WithLookback(*lookback), ingest.WithTraffic(buf))
	if *poll > 0 {
		go ingestor.RunLoop(ctx, *poll)
		log.Printf("polling Digitraffic every %s (lookback %s)", *poll, *lookback)
	}

	srv := &http.Server{
		Addr:              *addr,
		Handler:           api.New(st, *webDir, api.WithTraffic(buf)).Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() {
		log.Printf("serving %s (db=%s, cap=%d MiB, RAM cap=%d MiB, tracks cap=%d)",
			*addr, *dbPath, *maxMB, *maxRAMMB, *maxTracks)
		errCh <- srv.ListenAndServe()
	}()
	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return srv.Shutdown(shutdownCtx)
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

func ingestOnce(args []string) error {
	fs := flag.NewFlagSet("ingest", flag.ExitOnError)
	dbPath := fs.String("db", defaultDB, "SQLite file path")
	maxMB := fs.Int("max-db-mb", defaultMaxMB, "database size cap in MiB (absolute max 1000)")
	maxRAMMB := fs.Int("max-ram-mb", defaultRAMMB, "RAM budget for normal AIS traffic in MiB")
	maxTracks := fs.Int("max-tracks", traffic.DefaultMaxTracks, "maximum live tracks kept in RAM")
	retention := fs.Duration("retention", defaultRetention, "position retention")
	lookback := fs.Duration("lookback", defaultLookback, "source time window")
	fixtureLocations := fs.String("fixture-locations", "", "recorded Digitraffic locations JSON")
	fixtureVessels := fs.String("fixture-vessels", "", "recorded Digitraffic vessels JSON")
	landPath, waterPath := landFlags(fs)
	coveragePath := coverageFlag(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	coverage, err := loadCoverage(fs, *coveragePath)
	if err != nil {
		return err
	}
	st, err := openStore(*dbPath, *maxMB, *retention)
	if err != nil {
		return err
	}
	defer st.Close()

	buf, err := openTraffic(context.Background(), st, *maxRAMMB, *maxTracks,
		loadLandMask(*landPath, *waterPath), coverage)
	if err != nil {
		return err
	}
	defer func() {
		if _, err := buf.Flush(context.Background()); err != nil {
			log.Printf("flush live traffic: %v", err)
		}
	}()

	now := time.Now().UTC()
	var fixes []core.Fix
	var vessels []core.Vessel
	client := ais.NewClient("", userAgent, 20*time.Second)

	if *fixtureLocations != "" {
		data, err := os.ReadFile(*fixtureLocations)
		if err != nil {
			return err
		}
		stats, fixStats, err := ais.ParseLocations(data, ais.SourceName, now)
		if err != nil {
			return err
		}
		fixes = stats
		log.Printf("fixture locations: %d accepted, %d rejected, %d duplicates",
			fixStats.Accepted, fixStats.Rejected, fixStats.Duplicates)
	} else {
		from := now.Add(-*lookback)
		var stats ais.Stats
		fixes, stats, err = client.FetchLocations(context.Background(), from, now, now)
		if err != nil {
			return err
		}
		log.Printf("live locations: %d accepted, %d rejected, %d duplicates",
			stats.Accepted, stats.Rejected, stats.Duplicates)
	}

	if *fixtureVessels != "" {
		data, err := os.ReadFile(*fixtureVessels)
		if err != nil {
			return err
		}
		vessels, err = ais.ParseVessels(data, ais.SourceName, now)
		if err != nil {
			return err
		}
	} else if *fixtureLocations == "" {
		vessels, err = client.FetchVessels(context.Background(), now)
		if err != nil {
			return err
		}
	}

	ingestor := ingest.New(client, st, ingest.WithLookback(*lookback), ingest.WithTraffic(buf))
	result, err := ingestor.Ingest(context.Background(), fixes, vessels, now)
	if err != nil {
		return err
	}
	// A one-shot ingest has no long-running process to shut down, so persist
	// the RAM view here before reporting the final store statistics.
	if _, err := buf.Flush(context.Background()); err != nil {
		return err
	}
	stats, err := st.Stats(context.Background())
	if err != nil {
		return err
	}
	log.Printf("ingest complete: %d fixes, %d vessels, %d anomalies, %d pruned; db=%d/%d bytes",
		result.Fixes, result.Vessels, result.Anomalies, result.Pruned,
		stats.DBBytes, stats.MaxDBBytes)
	return nil
}

func reevaluate(args []string) error {
	fs := flag.NewFlagSet("reevaluate", flag.ExitOnError)
	dbPath := fs.String("db", defaultDB, "SQLite file path")
	maxMB := fs.Int("max-db-mb", defaultMaxMB, "database size cap in MiB (absolute max 1000)")
	retention := fs.Duration("retention", defaultRetention, "position retention used for the opened store")
	maxFixes := fs.Int("max-fixes", replay.DefaultMaxFixes, "maximum positions to load for re-evaluation")
	dryRun := fs.Bool("dry-run", false, "report what would change without writing")
	reportFormat := fs.String("report", "", `print a per-code and per-pattern report to stdout; "json" is the only format`)
	landPath, waterPath := landFlags(fs)
	coveragePath := coverageFlag(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *reportFormat != "" && *reportFormat != "json" {
		return fmt.Errorf("unknown -report format %q (want json)", *reportFormat)
	}
	coverage, err := loadCoverage(fs, *coveragePath)
	if err != nil {
		return err
	}
	st, err := openStore(*dbPath, *maxMB, *retention)
	if err != nil {
		return err
	}
	defer st.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	log.Printf("re-evaluating incidents in %s with current detector rules", *dbPath)
	opts := replay.Options{MaxFixes: *maxFixes, DryRun: *dryRun, Report: *reportFormat != "",
		LandMask: loadLandMask(*landPath, *waterPath), Coverage: coverage}
	result, err := replay.Run(ctx, st, opts, func(p replay.Progress) {
		fmt.Fprintf(os.Stderr, "\r%s", formatProgress(p))
	})
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return err
	}
	action := "replaced"
	if result.DryRun {
		action = "would replace"
	}
	log.Printf("reevaluation complete: %d vessels, %d positions, %d findings (%d live findings kept) %s %d stored anomalies, %d flag codes updated",
		result.Vessels, result.Fixes, result.Findings, result.Kept, action, result.Replaced, result.FlagCodes)
	if result.Report != nil {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(result.Report); err != nil {
			return fmt.Errorf("write report: %w", err)
		}
	}
	return nil
}

func formatProgress(p replay.Progress) string {
	total := p.Total
	if total <= 0 {
		return "re-evaluating... 0 objects (0%)"
	}
	done := p.Done
	if done < 0 {
		done = 0
	}
	if done > total {
		done = total
	}
	pct := 100 * float64(done) / float64(total)
	eta := "estimating"
	if done > 0 && p.Elapsed > 0 {
		remaining := time.Duration(float64(p.Elapsed) * float64(total-done) / float64(done))
		eta = "ETA " + formatDuration(remaining)
	}
	return fmt.Sprintf("re-evaluating... %d/%d objects (%.1f%%), %s", done, total, pct, eta)
}

func formatDuration(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	d = d.Round(time.Second)
	h := int(d / time.Hour)
	m := int((d % time.Hour) / time.Minute)
	s := int((d % time.Minute) / time.Second)
	if h > 0 {
		return fmt.Sprintf("%dh%02dm%02ds", h, m, s)
	}
	if m > 0 {
		return fmt.Sprintf("%dm%02ds", m, s)
	}
	return fmt.Sprintf("%ds", s)
}

// landFlags registers the land-mask flags shared by serve and reevaluate.
func landFlags(fs *flag.FlagSet) (*string, *string) {
	land := fs.String("land-mask", defaultLandMask, `coastline GeoJSON for the land and interference rules; "" disables them`)
	water := fs.String("water-mask", defaultWaterMask, `inland-water GeoJSON cut out of the land mask; "" for none`)
	return land, water
}

// loadLandMask returns nil, and logs why, when the mask cannot be loaded: the
// land rules then stay quiet instead of judging from no data.
func loadLandMask(landPath, waterPath string) detector.LandMask {
	if landPath == "" {
		return nil
	}
	mask, err := detector.LoadLandMaskFiles(landPath, waterPath)
	if err != nil {
		log.Printf("land mask disabled: %v", err)
		return nil
	}
	log.Printf("land mask %s loaded (%d KiB raster)", landPath, mask.Bytes()>>10)
	return mask
}

// coverageFlag registers the receiver coverage mask flag of the dark-gap rule.
func coverageFlag(fs *flag.FlagSet) *string {
	return fs.String("coverage-mask", defaultCoverage,
		`receiver coverage GeoJSON for the dark-gap rule; "" treats everywhere as covered`)
}

// loadCoverage loads the coverage mask. When the flag was set explicitly and
// the mask cannot be loaded it fails, since the user asked for it. When the
// default file is missing it warns loudly and returns nil: the dark-gap rule
// then treats everywhere as covered, and so cannot suppress gaps in
// reception holes.
func loadCoverage(fs *flag.FlagSet, path string) (detector.CoverageFunc, error) {
	if path == "" {
		return nil, nil
	}
	mask, err := detector.LoadCoverageMaskFile(path)
	if err != nil {
		explicit := false
		fs.Visit(func(f *flag.Flag) {
			if f.Name == "coverage-mask" {
				explicit = true
			}
		})
		if explicit {
			return nil, fmt.Errorf("coverage mask: %w", err)
		}
		log.Printf("WARN: default coverage mask unavailable (%v); the dark-gap rule treats everywhere as covered, so gaps in reception holes may be reported", err)
		return nil, nil
	}
	log.Printf("coverage mask %s loaded (%d KiB)", path, mask.Bytes()>>10)
	return mask.Func(), nil
}

func openTraffic(ctx context.Context, st *store.Store, maxRAMMB, maxTracks int, mask detector.LandMask, coverage detector.CoverageFunc) (*traffic.Buffer, error) {
	if maxRAMMB <= 0 {
		return nil, fmt.Errorf("max-ram-mb must be positive")
	}
	if maxTracks <= 0 {
		return nil, fmt.Errorf("max-tracks must be positive")
	}
	cfg := traffic.DefaultConfig()
	cfg.MaxRAMBytes = int64(maxRAMMB) << 20
	cfg.MaxTracks = maxTracks
	opts := []traffic.Option{}
	if mask != nil {
		opts = append(opts, traffic.WithLandMask(mask))
	}
	if coverage != nil {
		opts = append(opts, traffic.WithCoverage(coverage))
	}
	return traffic.Open(ctx, st, cfg, opts...)
}

func openStore(path string, maxMB int, retention time.Duration) (*store.Store, error) {
	if maxMB <= 0 || maxMB > absoluteMaxMB {
		return nil, fmt.Errorf("max-db-mb must be between 1 and %d", absoluteMaxMB)
	}
	if retention <= 0 {
		return nil, fmt.Errorf("retention must be positive")
	}
	if err := os.MkdirAll(dir(path), 0o755); err != nil {
		return nil, err
	}
	return store.Open(path, int64(maxMB)<<20, retention)
}

func dir(path string) string {
	for i := len(path) - 1; i >= 0; i-- {
		if os.IsPathSeparator(path[i]) {
			return path[:i]
		}
	}
	return "."
}
