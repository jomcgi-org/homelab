package main

import (
	"encoding/json"
	"strconv"
	"testing"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/stars"
)

// The writer's rows carry the warning region that the connector reads.
func TestResultCarriesWarningRegion(t *testing.T) {
	rows := []result{
		newResult(site{location: location{ID: "glasgow", Lat: 55.861, Lon: -4.251}, Zone: "urban"}),
		newResult(site{location: location{ID: "lerwick", Lat: 60.155, Lon: -1.145}, Zone: "rural"}),
		newResult(site{location: location{ID: "carlisle", Lat: 54.892, Lon: -2.932}, Zone: "rural"}),
	}
	body, err := json.Marshal(map[string]any{"darkness": "none", "sites": rows})
	if err != nil {
		t.Fatal(err)
	}
	ds, err := stars.Parse(body, []byte(`{"sites":[]}`), "test")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"glasgow": "st", "lerwick": "os", "carlisle": ""}
	for _, s := range ds.Sites {
		if s.WarningRegion != want[s.ID] {
			t.Errorf("%s: warning region %q, want %q", s.ID, s.WarningRegion, want[s.ID])
		}
	}
	if len(ds.Sites) != len(want) {
		t.Fatalf("parsed %d sites, want %d", len(ds.Sites), len(want))
	}
}

func TestCampingFields(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Setenv("CAMPING_MEMBERSHIP_ENABLED", strconv.FormatBool(enabled))
		var row map[string]any

		body, err := json.Marshal(newResult(site{location: location{Lat: 56.084, Lon: -4.548}}))
		if err != nil {
			t.Fatal(err)
		}
		if err = json.Unmarshal(body, &row); err != nil {
			t.Fatal(err)
		}

		for key, want := range map[string]string{"camping_zone": "East Loch Lomond", "national_park": "Loch Lomond and The Trossachs"} {
			got, ok := row[key]
			if ok != enabled || enabled && got != want {
				t.Errorf("enabled=%v %s=%v present=%v", enabled, key, got, ok)
			}
		}
	}
}
