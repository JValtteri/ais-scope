package detector

import (
	"reflect"
	"testing"
)

func TestCatalogCoversAllDocumentedCategories(t *testing.T) {
	items := Catalog()
	want := []string{
		TeleportDetector, InterferenceDetector, "dark_gap", "speed_change", AnchorDropDetector, "sideslip",
		"motion_inconsistent", "land", "identity",
		"suspected_collision", EncounterDetector,
	}
	got := make([]string, 0, len(items))
	for _, item := range items {
		got = append(got, item.ID)
		if len(item.Codes) == 0 || len(item.Thresholds) == 0 {
			t.Errorf("category %s is missing codes or thresholds", item.ID)
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("categories = %v, want %v", got, want)
	}

	if items[0].Status != "active" {
		t.Fatalf("teleport status = %s, want active", items[0].Status)
	}
	cfg := DefaultTeleportConfig()
	if value := items[0].Thresholds[0].Value; value != "≥ 1000 m" {
		t.Errorf("distance threshold = %q, want %q", value, "≥ 1000 m")
	}
	if value := items[0].Thresholds[1].Value; value != "≥ 200 kn" {
		t.Errorf("speed threshold = %q, want %q", value, "≥ 200 kn")
	}
	if cfg.MinDistanceM != 1000 || cfg.MinImpliedSpeedKn != 200 {
		t.Fatalf("teleport config changed: %+v", cfg)
	}
	for _, item := range items[1:] {
		if item.Status != "active" {
			t.Errorf("category %s status = %s, want active", item.ID, item.Status)
		}
	}
}

func TestCatalogListsInterferenceCodes(t *testing.T) {
	for _, item := range Catalog() {
		if item.ID != InterferenceDetector {
			continue
		}
		want := []string{"INTERFERENCE_EPISODE", "INTERFERENCE_ZONE"}
		if !reflect.DeepEqual(item.Codes, want) {
			t.Fatalf("interference codes = %v, want %v", item.Codes, want)
		}
		return
	}
	t.Fatal("no interference category")
}

func TestSeverityBands(t *testing.T) {
	bands := SeverityBands()
	if len(bands) != 5 || bands[0].Label != "Info" || bands[4].Label != "Critical" {
		t.Fatalf("bands = %+v", bands)
	}
}
