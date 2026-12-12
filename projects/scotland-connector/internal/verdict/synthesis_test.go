package verdict_test

import (
	"fmt"
	"testing"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/connector"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/fixture"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/stars"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/verdict"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/walks"
)

func TestWalkForecastCoverage(t *testing.T) {
	var walk walks.Walk
	for _, tc := range []struct {
		name string
		day  walks.Day
		want verdict.Verdict
	}{
		{"no coverage", walks.Day{Coverage: walks.CoverageNone}, verdict.Unknown},
		{"partial coverage without a fit", walks.Day{Coverage: walks.CoveragePartial, GoodHours: 1}, verdict.Unknown},
		{"full coverage without a fit", walks.Day{Coverage: walks.CoverageFull, Decided: true, GoodHours: 1}, verdict.No},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := walk.Verdict(tc.day); got != tc.want {
				t.Errorf("Verdict(%+v) = %q, want %q", tc.day, got, tc.want)
			}
		})
	}
}

func TestCheckNightTiedVerdicts(t *testing.T) {
	// Both sites have one clear dark hour. At the same location the shortlist
	// orders them by ID. The later hour is after moonset.
	const early = "2026-10-19T20:00:00Z"
	const late = "2026-10-20T03:00:00Z"
	for _, tc := range []struct{ name, secondHour, wantSite string }{
		{"equal score retains first site", early, "a"},
		{"higher score selects second site", late, "b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const site = `{"id":"%s","lat":57.3,"lon":-3.7,"lp_zone":"rural","forecast_fetched_at":"2026-10-19T14:05:00Z","best_hours":[{"time":"%s","dark":true,"cloud_area_fraction":0}]}`
			body := `{"fetched_at":"2026-10-19T14:05:00Z","sites":[` + fmt.Sprintf(site, "a", early) + "," + fmt.Sprintf(site, "b", tc.secondHour) + "]}"
			ds, err := stars.Parse([]byte(body), []byte(`{"sites":[]}`), "test")
			if err != nil {
				t.Fatal(err)
			}
			svc := fixture.Service(false)
			svc.Data = fixture.Source{DS: ds}
			lat, lon := 57.3, -3.7
			env, err := svc.Check(connector.CheckParams{Items: []connector.CheckItem{{Activity: "stargaze", Date: "2026-10-19", Lat: &lat, Lon: &lon}}})
			if err != nil {
				t.Fatal(err)
			}
			item := env.Data.(connector.CheckResult).Items[0]
			if item.Verdict != verdict.Marginal || item.Night == nil || item.Night.SiteID != tc.wantSite {
				t.Fatalf("got verdict %q and night %+v, want marginal at %s", item.Verdict, item.Night, tc.wantSite)
			}
		})
	}
}
