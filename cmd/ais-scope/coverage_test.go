package main

import (
	"flag"
	"path/filepath"
	"testing"
)

func TestLoadCoverageFailsForExplicitMissingMask(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "nope.geojson")
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	path := coverageFlag(fs)
	if err := fs.Parse([]string{"-coverage-mask", missing}); err != nil {
		t.Fatal(err)
	}
	if _, err := loadCoverage(fs, *path); err == nil {
		t.Fatal("an explicit -coverage-mask that cannot be loaded must be an error")
	}
}

func TestLoadCoverageToleratesMissingDefault(t *testing.T) {
	t.Chdir(t.TempDir())
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	path := coverageFlag(fs)
	if err := fs.Parse(nil); err != nil {
		t.Fatal(err)
	}
	cov, err := loadCoverage(fs, *path)
	if err != nil || cov != nil {
		t.Fatalf("missing default mask: cov=%v err=%v, want nil, nil", cov != nil, err)
	}
}
