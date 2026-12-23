package connector

import (
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/verdict"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/walks"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/warnings"
)

func TestWarningIntervalsIncludeDSTAndLongWalks(t *testing.T) {
	for _, tc := range []struct {
		date  string
		night bool
		hours int
	}{
		{"2026-03-29", false, 23},
		{"2026-10-25", false, 25},
		{"2026-03-28", true, 23},
		{"2026-10-24", true, 25},
	} {
		d, _ := time.Parse("2006-01-02", tc.date)
		day := int32(d.Unix() / 86400)
		from, to := warningBounds(day, tc.night)
		if to.Sub(from) != time.Duration(tc.hours)*time.Hour {
			t.Fatal(tc, from, to)
		}
	}
	now := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	snap := &warnings.Snapshot{Version: 1, CreatedAt: now}
	for _, code := range warnings.Regions {
		snap.Regions = append(snap.Regions, warnings.Region{Code: code, Complete: true, CheckedAt: now, Items: []warnings.Item{}})
	}
	title := "Amber warning of wind affecting Grampian"
	snap.Regions[2].Items = []warnings.Item{{Title: title, Description: title + ": Moray valid from 0300 Sun 25 Oct to 0400 Sun 25 Oct", Link: warnings.OfficialURL + "#?date=2026-10-25&id=synthetic"}}
	screen := &warningScreen{snapshot: snap, now: now}
	day := int32(now.Unix() / 86400)
	v, _ := screen.apply("gr", day, false, verdict.Go, "")
	if v != verdict.Go {
		t.Fatal("warning outside normal walking date", v)
	}
	start := time.Date(2026, 10, 24, 8, 0, 0, 0, time.UTC)
	v, why := screen.walk(day, &walks.Walk{WarningRegion: "gr", DurationH: 24}, walks.Assessment{Verdict: verdict.Go, StartFrom: start, StartBy: start})
	if v != verdict.No {
		t.Fatal("overnight walk escaped next-day warning", v, why)
	}
	v, _ = screen.apply("gr", day, true, verdict.Go, "")
	if v != verdict.No {
		t.Fatal("overnight night missed warning")
	}
}

func TestActiveWarningReasonAndCoverage(t *testing.T) {
	now := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	for _, severity := range []string{"Yellow", "Amber"} {
		title := severity + " warning of wind affecting Grampian"
		item := warnings.Item{Title: title, Description: title + ": Moray valid from 0300 Sun 25 Oct to 0400 Sun 25 Oct", Link: warnings.OfficialURL + "#?date=2026-10-25&id=synthetic"}
		snap := &warnings.Snapshot{Version: 1, CreatedAt: now}
		for _, code := range warnings.Regions {
			region := warnings.Region{Code: code, Complete: true, CheckedAt: now}
			if code == "gr" {
				region.Items = []warnings.Item{item}
			}
			snap.Regions = append(snap.Regions, region)
		}
		screen := &warningScreen{snapshot: snap, now: now}
		for _, initial := range []verdict.Verdict{verdict.Go, verdict.Marginal, verdict.No} {
			got, why := screen.assess("gr", now, now.Add(24*time.Hour), initial, "weather")
			want := verdict.No
			if severity == "Yellow" && initial != verdict.No {
				want = verdict.Marginal
			}
			reason := "weather"
			if initial != want {
				reason += "\n" + item.Title + "\n" + item.Description + "\n" + item.Link
			}
			if got != want || why != reason {
				t.Fatalf("%s on %v: got %v %q", severity, initial, got, why)
			}
		}
		var m Meta
		screen.annotate(&m)
		if len(m.Notes) != 1 || m.Notes[0] != warnings.CoverageNote {
			t.Fatal(severity, m.Notes)
		}
	}
}

// A note on the coverage comes before the warnings, and each warning has three
// lines.
func TestAddWarnings(t *testing.T) {
	const note, amber, yellow = " Coverage unknown.", "\nAmber\nuntil 1255\nlink 1", "\nYellow\nuntil 2000\nlink 2"
	for _, tc := range []struct{ why, text, want string }{
		{"Dry.", "", "Dry."},
		{"Dry.", note, "Dry." + note},
		{"Dry.", note + amber + yellow, "Dry." + note + amber + yellow},
		{"Dry." + note + yellow, note + amber + yellow, "Dry." + note + yellow + amber},
	} {
		if got := addWarnings(tc.why, tc.text); got != tc.want {
			t.Errorf("%q with %q is %q", tc.why, tc.text, got)
		}
	}
}
