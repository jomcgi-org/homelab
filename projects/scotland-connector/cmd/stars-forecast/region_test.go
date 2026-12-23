package main

import (
	"encoding/json"
	"strconv"
	"testing"
	"time"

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

// The connector says that a night never gets dark exactly when this writer can
// list no hour of it.
func TestConnectorKnowsTheNightsWithoutAnHour(t *testing.T) {
	dark := map[bool]int{}
	for lat := 54.6; lat < 61; lat += 0.4 {
		s := site{location: location{Lat: lat, Lon: -8 + lat - 54.6}}
		for day := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC); day.Month() < time.September; day = day.AddDate(0, 0, 1) {
			var series []entry
			for h := 12; h < 36; h++ {
				series = append(series, entry{Time: day.Add(time.Duration(h) * time.Hour).Format(time.RFC3339)})
			}
			listed := false
			for _, h := range score(s, series) {
				listed = listed || h.Sun < stars.TwilightFloor
			}
			if got := stars.GetsDark(stars.NightDay(day.Add(18*time.Hour)), s.Lat, s.Lon); got != listed {
				t.Errorf("%.1f, %.1f on %s: gets dark = %t, but the writer lists an hour = %t", s.Lat, s.Lon, day.Format(time.DateOnly), got, listed)
			}
			dark[listed]++
		}
	}
	if dark[true] < 100 || dark[false] < 100 {
		t.Errorf("too few nights of one kind: %v", dark)
	}
}
