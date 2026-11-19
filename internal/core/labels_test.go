package core_test

import (
	"testing"

	"ais-scope/internal/core"
)

func TestShipTypeLabel(t *testing.T) {
	t.Parallel()
	cases := []struct {
		code *int
		want string
	}{
		{nil, "Not reported"},
		{core.Ptr(0), "Not available"},
		{core.Ptr(30), "Fishing"},
		{core.Ptr(52), "Tug"},
		{core.Ptr(70), "Cargo ship"},
		{core.Ptr(73), "Cargo ship, hazard C"},
		{core.Ptr(80), "Tanker"},
		{core.Ptr(90), "Other type"},
		{core.Ptr(5), "Reserved"},
		{core.Ptr(150), "Reserved for regional use"},
		{core.Ptr(220), "Reserved for future use"},
		{core.Ptr(300), "Unknown"},
	}
	for _, tc := range cases {
		if got := core.ShipTypeLabel(tc.code); got != tc.want {
			t.Errorf("ShipTypeLabel(%v) = %q, want %q", tc.code, got, tc.want)
		}
	}
}

func TestShipTypeGroup(t *testing.T) {
	t.Parallel()
	cases := []struct {
		code int
		want string
	}{
		{30, "fishing"}, {52, "tug"}, {35, "military"},
		{37, "leisure"}, {60, "passenger"}, {73, "cargo"},
		{81, "tanker"}, {90, "other"}, {200, "unknown"},
	}
	for _, tc := range cases {
		if got := core.ShipTypeGroup(core.Ptr(tc.code)); got != tc.want {
			t.Errorf("ShipTypeGroup(%d) = %q, want %q", tc.code, got, tc.want)
		}
	}
	if got := core.ShipTypeGroup(nil); got != "unknown" {
		t.Errorf("nil group = %q", got)
	}
}

func TestCountryFromMMSI(t *testing.T) {
	t.Parallel()
	cases := []struct {
		mmsi  int64
		iso2  string
		name  string
		emoji string
	}{
		{230123456, "FI", "Finland", "🇫🇮"},
		{211123456, "DE", "Germany", "🇩🇪"},
		{273123456, "RU", "Russia", "🇷🇺"},
		{477123456, "HK", "Hong Kong", "🇭🇰"},
		{265123456, "SE", "Sweden", "🇸🇪"},
		{999123456, "??", "Unknown", "🏳"},
	}
	for _, tc := range cases {
		c := core.CountryFromMMSI(tc.mmsi)
		if c.ISO2 != tc.iso2 || c.Name != tc.name || c.Emoji() != tc.emoji {
			t.Errorf("CountryFromMMSI(%d) = %+v (%s), want %s/%s %s",
				tc.mmsi, c, c.Emoji(), tc.iso2, tc.name, tc.emoji)
		}
	}
}
