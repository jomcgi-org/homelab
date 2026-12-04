package main

import (
	"bytes"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/walks"
)

// encode derives each walk's warning region from its start, replaces a stale
// region from a seed or an earlier generation, and credits Boundary-Line.
func TestEncodeAssignsWarningRegion(t *testing.T) {
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	data := snapshot{Walks: []walk{
		{ID: "a", Name: "Ben Nevis", URL: "https://www.walkhighlands.co.uk/a.shtml", Duration: 5, Distance: 10, Ascent: 900, Lat: 56.80, Lon: -5.07, WarningRegion: "dg"},
		{ID: "b", Name: "Lochnagar", URL: "https://www.walkhighlands.co.uk/b.shtml", Duration: 5, Distance: 10, Ascent: 900, Lat: 56.96, Lon: -3.25},
		{ID: "c", Name: "Goatfell", URL: "https://www.walkhighlands.co.uk/c.shtml", Duration: 5, Distance: 10, Ascent: 900, Lat: 55.60, Lon: -5.17},
		{ID: "d", Name: "Pentlands", URL: "https://www.walkhighlands.co.uk/d.shtml", Duration: 5, Distance: 10, Ascent: 900, Lat: 55.87, Lon: -3.27},
		{ID: "e", Name: "Ben Lomond", URL: "https://www.walkhighlands.co.uk/e.shtml", Duration: 5, Distance: 10, Ascent: 900, Lat: 56.17, Lon: -4.63},
		{ID: "f", Name: "Over the border", URL: "https://www.walkhighlands.co.uk/f.shtml", Duration: 5, Distance: 10, Ascent: 900, Lat: 54.89, Lon: -2.93, WarningRegion: "dg"},
	}}
	var payload bytes.Buffer
	if err := encode(&payload, data, now); err != nil {
		t.Fatal(err)
	}
	ds, err := walks.Parse(payload.Bytes(), "fixture")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"a": "he", "b": "gr", "c": "st", "d": "dg", "e": "ta", "f": ""}
	for _, w := range ds.Walks {
		if w.WarningRegion != want[w.ID] {
			t.Errorf("%s: warning region %q, want %q", w.ID, w.WarningRegion, want[w.ID])
		}
	}
	var top struct {
		Source string `json:"warning_region_source"`
	}
	if err := json.Unmarshal(payload.Bytes(), &top); err != nil || top.Source == "" {
		t.Fatalf("no warning_region_source: %v", err)
	}
}

func TestCampingFields(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Setenv("CAMPING_MEMBERSHIP_ENABLED", strconv.FormatBool(enabled))
		var row map[string]any

		var buf bytes.Buffer
		if err := encode(&buf, snapshot{Walks: []walk{{Lat: 56.084, Lon: -4.548}}}, time.Now()); err != nil {
			t.Fatal(err)
		}
		var doc struct{ Walks []map[string]any }
		if err := json.Unmarshal(buf.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
		row = doc.Walks[0]

		for key, want := range map[string]string{"camping_zone": "East Loch Lomond", "national_park": "Loch Lomond and The Trossachs"} {
			got, ok := row[key]
			if ok != enabled || enabled && got != want {
				t.Errorf("enabled=%v %s=%v present=%v", enabled, key, got, ok)
			}
		}
	}
}
