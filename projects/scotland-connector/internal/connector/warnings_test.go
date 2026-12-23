package connector_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/stars"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/connector"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/fixture"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/verdict"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/walks"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/warnings"
)

type warningSource struct{ snapshot *warnings.Snapshot }

func (w warningSource) Current() *warnings.Snapshot { return w.snapshot }
func warningSnapshot(severity string) *warnings.Snapshot {
	s := &warnings.Snapshot{Version: 1, CreatedAt: fixture.Now}
	for _, code := range warnings.Regions {
		s.Regions = append(s.Regions, warnings.Region{Code: code, Complete: true, CheckedAt: fixture.Now, Items: []warnings.Item{}})
	}
	if severity != "" {
		title := severity + " warning of wind affecting Grampian"
		s.Regions[2].Items = []warnings.Item{{Title: title, Description: title + ": Moray valid from 1600 Mon 19 Oct to 2300 Fri 23 Oct", Link: warnings.OfficialURL + "#?date=2026-10-19&id=synthetic"}}
	}
	return s
}

func TestWarningsAllSharedSurfacesAndAlternatives(t *testing.T) {
	for _, severity := range []string{"", "Yellow", "Amber", "Red", "unresolved"} {
		t.Run(severity, func(t *testing.T) {
			svc := fixture.Service(true)
			svc.WarningsData = warningSource{warningSnapshot(severity)}
			lat, lon := 57.3, -3.7
			from, to := "2026-10-19", "2026-10-20"
			e, err := svc.Plan(connector.PlanParams{Lat: &lat, Lon: &lon, From: &from, To: &to})
			if err != nil {
				t.Fatal(err)
			}
			if !e.NoStore {
				t.Fatal("cached warning response")
			}
			if severity != "unresolved" {
				assertCoverageNote(t, e)
			}
			p := e.Data.(connector.PlanResult)
			walkCount := 0
			for _, d := range p.Days {
				for _, w := range d.Walks {
					walkCount++
					assertWarningVerdict(t, severity, w.Verdict, w.Why)
				}
				for _, n := range d.Stargazing {
					assertWarningVerdict(t, severity, n.Verdict, n.Why)
				}
			}
			if (severity == "" || severity == "Yellow") && walkCount == 0 {
				t.Fatal("no exercised plan walk")
			}
			if severity == "Amber" || severity == "Red" || severity == "unresolved" {
				for _, d := range p.Days {
					if len(d.Walks) > 0 || len(d.Stargazing) > 0 {
						t.Fatal("unsafe ranked option escaped")
					}
				}
			}
			e, err = svc.Check(connector.CheckParams{Items: []connector.CheckItem{{Activity: "walk", Date: to, WalkID: "wh-meall-a-bhuachaille"}, {Activity: "walk", Date: to, WalkID: "wh-cairn-gorm"}, {Activity: "stargaze", Date: from, Lat: &lat, Lon: &lon}}})
			if err != nil {
				t.Fatal(err)
			}
			if severity != "unresolved" {
				assertCoverageNote(t, e)
			}
			for _, r := range e.Data.(connector.CheckResult).Items {
				if r.Error != "" {
					t.Fatal(r.Error)
				}
				assertWarningVerdict(t, severity, r.Verdict, r.Why)
				for _, w := range r.NearbyWalks {
					assertWarningVerdict(t, severity, w.Verdict, w.Why)
				}
				for _, n := range r.NearbyNights {
					assertWarningVerdict(t, severity, n.Verdict, n.Why)
				}
				for _, d := range r.OtherDays {
					assertWarningVerdict(t, severity, d.Verdict, d.Why)
				}
			}
			e, err = svc.Light(fixture.LightParams())
			if err != nil {
				t.Fatal(err)
			}
			if severity != "unresolved" {
				assertCoverageNote(t, e)
			}
			for _, n := range e.Data.(connector.LightResult).Nights {
				if n.Night < from {
					continue
				}
				assertWarningVerdict(t, severity, n.Verdict, n.Why)
			}
			if !e.NoStore {
				t.Fatal("cached light")
			}
			found, regions := false, false
			for _, s := range e.Meta.Sources {
				if s.Name == "Met Office" && s.URL == warnings.TermsURL {
					found = true
				}
				regions = regions || s.Name == "OS Boundary-Line"
			}
			if !found || !regions {
				t.Fatal(e.Meta)
			}
		})
	}
}

func assertCoverageNote(t *testing.T, e *connector.Envelope) {
	t.Helper()
	body, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(body), warnings.CoverageNote) != 1 || !strings.Contains(strings.Join(e.Meta.Notes, "\n"), warnings.CoverageNote) {
		t.Fatal("expected one coverage note in metadata")
	}
}

func assertWarningVerdict(t *testing.T, severity string, v verdict.Verdict, why string) {
	t.Helper()
	if strings.Contains(why, warnings.CoverageNote) {
		t.Fatal("repeated coverage note", why)
	}
	if severity == "Yellow" && v == verdict.Go {
		t.Fatal("yellow go", why)
	}
	if (severity == "Amber" || severity == "Red" || severity == "unresolved") && (v == verdict.Go || v == verdict.Marginal) {
		t.Fatal("unsafe", v, why)
	}
	if strings.Contains(why, "warning of wind") {
		i := warningSnapshot(severity).Regions[2].Items[0]
		if !strings.Contains(why, i.Title+"\n"+i.Description+"\n"+i.Link) {
			t.Fatal("lost verbatim content", why)
		}
	}
}

func TestWarningAgeUsesRequestClockWithinHour(t *testing.T) {
	svc := fixture.Service(true)
	snap := warningSnapshot("")
	svc.WarningsData = warningSource{snap}
	lat, lon := 57.3, -3.7
	p := connector.CheckParams{Items: []connector.CheckItem{{Activity: "walk", Date: "2026-10-20", WalkID: "wh-meall-a-bhuachaille"}, {Activity: "stargaze", Date: "2026-10-19", Lat: &lat, Lon: &lon}}}
	a, _ := svc.Check(p)
	svc.Now = func() time.Time { return fixture.Now.Add(5*time.Minute + time.Nanosecond) }
	b, _ := svc.Check(p)
	if a.Meta.AsOf != b.Meta.AsOf {
		t.Fatal("test needs same forecast hour")
	}
	if b.Data.(connector.CheckResult).Items[0].Verdict != verdict.Unknown {
		t.Fatal("source age used top of hour")
	}
	for _, item := range b.Data.(connector.CheckResult).Items {
		if !strings.Contains(item.Why, "Met Office warnings unknown: missing, stale or unresolved regional coverage.") {
			t.Fatal(item.Why)
		}
	}
	// Warning integration must leave the astronomical windows and cloud support alone.
	light, _ := svc.Light(fixture.LightParams())
	svc.WarningsData = nil
	plain, _ := svc.Light(fixture.LightParams())
	x, _ := json.Marshal(light.Data.(connector.LightResult).Days)
	y, _ := json.Marshal(plain.Data.(connector.LightResult).Days)
	if string(x) != string(y) {
		t.Fatal("warnings changed geometry or cloud support")
	}
}

func TestOtherDatesKeepSelectedSiteRegion(t *testing.T) {
	// The neighbour has more clear hours on the alternative night.
	sites := strings.Replace(fixture.Sites, `"warning_region":"gr","lat":57.10,"lon":-3.90`, `"warning_region":"he","lat":57.301,"lon":-3.70`, 1)
	sites = strings.Replace(sites, `{"time":"2026-10-19T23:00:00+00:00","cloud_area_fraction":8.0,"dark":true}`, `{"time":"2026-10-20T21:00:00Z","dark":true},{"time":"2026-10-20T22:00:00Z","dark":true},{"time":"2026-10-20T23:00:00Z","dark":true}`, 1)
	sites = strings.Replace(sites, `"clear_twilight_hours":30`, `"clear_twilight_hours":3`, 1)
	ds, err := stars.Parse([]byte(sites), []byte(fixture.History), "fixture")
	if err != nil {
		t.Fatal(err)
	}
	svc := fixture.Service(true)
	svc.Data = fixture.Source{DS: ds}
	snap := warningSnapshot("Amber")
	item := &snap.Regions[2].Items[0]
	item.Description = strings.Replace(item.Description, "1600 Mon 19", "1600 Tue 20", 1)
	svc.WarningsData = warningSource{snap}
	lat, lon := 57.30, -3.70
	e, err := svc.Check(connector.CheckParams{Items: []connector.CheckItem{{Activity: "stargaze", Date: "2026-10-19", Lat: &lat, Lon: &lon}}})
	if err != nil {
		t.Fatal(err)
	}
	result := e.Data.(connector.CheckResult).Items[0]
	if result.Night == nil || result.Night.SiteID != "scotland-0001" {
		t.Fatal(result)
	}
	for _, day := range result.OtherDays {
		if day.Date == "2026-10-20" {
			t.Fatal("neighbour supplied an alternative for the warned site", day)
		}
	}
}

func TestEmptyPlanExplainsWarningExclusion(t *testing.T) {
	svc := fixture.Service(true)
	ds := fixture.WalkDataset()
	ds.Walks[0], ds.Walks[1] = ds.Walks[1], ds.Walks[0]
	ds.Walks[0].WarningRegion = "he"
	svc.Walks = fixture.WalkSource{DS: ds}
	snap := warningSnapshot("Amber")
	svc.WarningsData = warningSource{snap}
	lat, lon, date := 57.17, -3.67, "2026-10-20"
	e, err := svc.Plan(connector.PlanParams{Lat: &lat, Lon: &lon, From: &date, To: &date, Activities: []string{"walk"}})
	if err != nil {
		t.Fatal(err)
	}
	day := e.Data.(connector.PlanResult).Days[0]
	item := snap.Regions[2].Items[0]
	if len(day.Walks) != 0 || !strings.Contains(day.WalkNote, item.Description) || !strings.Contains(day.WalkNote, item.Link) {
		t.Fatal(day)
	}
}

// When the weather alone rules out every walk, the note speaks for them all,
// as it does without a warnings feed. A day that the forecast does not decide
// yet is not bad weather, and its note keeps the warning.
func TestEmptyPlanSpeaksForEveryWalk(t *testing.T) {
	const (
		none      = "None of the 2 walks starting within 30 km fits the weather."
		undecided = "Walk weather uncertain. No long enough slot in the available hours."
		gap       = " Met Office warnings unknown: missing, stale or unresolved regional coverage. See " + warnings.OfficialURL + "."
	)
	fixtureDay := func(*walks.Dataset) {}
	// The hourly forecast ends in the morning, after two good hours.
	shortForecast := func(ds *walks.Dataset) {
		ds.HourlyUntil = time.Date(2026, 10, 20, 10, 0, 0, 0, time.UTC)
	}
	for _, c := range []struct {
		name, date string
		now        time.Time
		change     func(*walks.Dataset)
		filter     connector.WalkFilter
		limits     connector.WeatherLimits
		want       string
	}{
		{name: "bad weather", date: "2026-10-19", change: fixtureDay, want: none},
		{name: "limits", date: "2026-10-19", change: fixtureDay, limits: connector.WeatherLimits{MaxWindKmh: f(20)}, want: "None of the 2 walks starting within 30 km fits the weather within the limits."},
		{name: "filters", date: "2026-10-19", change: fixtureDay, filter: connector.WalkFilter{MaxDurationH: f(4)}, want: "None of the 1 walks starting within 30 km that match the filters fits the weather."},
		{name: "good hours over", date: "2026-10-20", now: time.Date(2026, 10, 20, 15, 10, 0, 0, time.UTC), change: fixtureDay, want: "None of the 2 walks starting within 30 km fits the weather in the daylight left today."},
		// Only the first walk had an hour within these limits.
		{name: "limits, good hours over", date: "2026-10-20", now: time.Date(2026, 10, 20, 15, 10, 0, 0, time.UTC), change: fixtureDay, limits: connector.WeatherLimits{MaxWindKmh: f(30)}, want: "None of the 2 walks starting within 30 km fits the weather within the limits in the daylight left today."},
		{name: "forecast ends", date: "2026-10-20", change: shortForecast, want: undecided},
	} {
		if c.now.IsZero() {
			c.now = fixture.Now
		}
		for _, feed := range []string{"off", "", "Yellow", "Amber", "Red", "unresolved", "missing"} {
			svc := fixture.Service(true)
			svc.Now = func() time.Time { return c.now }
			ds := fixture.WalkDataset()
			c.change(ds)
			svc.Walks = fixture.WalkSource{DS: ds}
			want := c.want
			switch feed {
			case "off":
			case "missing":
				svc.WarningsData = warningSource{}
				want += gap
			default:
				snap := warningSnapshot(feed)
				snap.CreatedAt = c.now
				for i := range snap.Regions {
					snap.Regions[i].CheckedAt = c.now
				}
				svc.WarningsData = warningSource{snap}
				switch {
				case feed == "unresolved":
					want += gap
				case c.want == undecided && (feed == "Amber" || feed == "Red"):
					item := snap.Regions[2].Items[0]
					want += "\n" + item.Title + "\n" + item.Description + "\n" + item.Link
				}
			}
			e, err := svc.Plan(connector.PlanParams{Lat: f(57.19), Lon: f(-3.83), From: s(c.date), To: s(c.date), Activities: []string{"walk"}, WalkFilter: c.filter, WeatherLimits: c.limits})
			if err != nil {
				t.Fatal(err)
			}
			if day := e.Data.(connector.PlanResult).Days[0]; len(day.Walks) != 0 || day.WalkNote != want {
				t.Errorf("%s, feed %q: %d walks, note %q, want %q", c.name, feed, len(day.Walks), day.WalkNote, want)
			}
		}
	}
}

// The nearest undecided walk can be in a region without the warning. In a car-free plan
// the walk that the warning covers can start at the point or have a bus.
func TestEmptyPlanKeepsTheWarningOfAnotherRegion(t *testing.T) {
	const date = "2026-10-20"
	for first := range 2 {
		for _, byBus := range [][]int{nil, {}, {0}, {1}, {0, 1}} {
			svc := fixture.Service(true)
			ds := fixture.WalkDataset()
			ds.HourlyUntil = time.Date(2026, 10, 20, 10, 0, 0, 0, time.UTC)
			ds.Walks[first].WarningRegion = "he"
			access := buses("", 57.4, -3.83, date, "08:00:00", "21:30:00", 0)
			for i := range ds.Walks {
				w := &ds.Walks[i]
				if slices.Contains(byBus, i) {
					w.Lat, w.Lon = 57.4, -3.83
					access.Walks[w.ID] = access.Walks[""]
				} else if byBus != nil {
					w.Lat, w.Lon = 57.19, -3.83
				}
			}
			svc.Walks = fixture.WalkSource{DS: ds}
			svc.AccessData = func() *walks.AccessSnapshot { return access }
			snap := warningSnapshot("Amber")
			svc.WarningsData = warningSource{snap}
			e, err := svc.Plan(connector.PlanParams{Lat: f(57.19), Lon: f(-3.83), From: s(date), To: s(date), Activities: []string{"walk"}, CarFree: byBus != nil})
			if err != nil {
				t.Fatal(err)
			}
			if day := e.Data.(connector.PlanResult).Days[0]; len(day.Walks) != 0 || !strings.Contains(day.WalkNote, snap.Regions[2].Items[0].Description) {
				t.Errorf("walk %d outside the warning, by bus %v: %d walks, note %q", first, byBus, len(day.Walks), day.WalkNote)
			}
		}
	}
}
