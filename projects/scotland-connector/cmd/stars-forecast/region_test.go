package main

import (
	"encoding/json"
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
