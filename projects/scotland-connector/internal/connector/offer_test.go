package connector_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/connector"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/fixture"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/verdict"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/walks"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/warnings"
)

// offerWalk is a walk with a fresh forecast from 03:00 UTC: r is a wet hour, and b
// a windy one.
func offerWalk(day time.Time, fetched, id, region, weather string, duration float64) string {
	var hours []string
	for i, c := range weather {
		rain, wind := 0.0, 20
		switch c {
		case 'r':
			rain = 4.7
		case 'b':
			wind = 90
		}
		hours = append(hours, fmt.Sprintf("[%d,9,%g,%d,40,0,20]", day.Add(time.Duration(3+i)*time.Hour).Unix(), rain, wind))
	}
	return fmt.Sprintf(`{"forecast_fetched_at":%q,"id":%q,"name":"W","url":"https://example.test/w","warning_region":%q,"lat":57.19,"lon":-3.83,"distance_km":7,"ascent_m":100,"duration_h":%g,"hours":[%s]}`, fetched, id, region, duration, strings.Join(hours, ","))
}

// offerWarning reads a severity with its first and last hour in UTC. The feed has
// local time, one hour later in summer.
func offerWarning(t *testing.T, day time.Time, warning string) warnings.Item {
	t.Helper()
	var severity string
	var from, until int
	if _, err := fmt.Sscan(warning, &severity, &from, &until); err != nil {
		t.Fatal(err)
	}
	local := func(h int) string {
		return day.Add(time.Duration(h+1) * time.Hour).Format("1504 Mon 02 Jan")
	}
	item := warningSnapshot(severity).Regions[2].Items[0]
	item.Description = item.Title + ": Moray valid from " + local(from) + " to " + local(until)
	item.Link = strings.Replace(item.Link, "2026-10-19", day.Format(time.DateOnly), 1)
	return item
}

// A slot that a warning covers, or that the buses miss, must not rule out a day
// that has another one. The reason names each warning that limited the slot or
// moved it. Times are UTC, and the daylight holds the hours from 04:00 to 21:00.
func TestOfferedSlot(t *testing.T) {
	const date = "2027-06-15"
	day, _ := time.Parse(time.DateOnly, date)
	now := day.Add(-6 * time.Hour)
	for _, tc := range []struct {
		name, weather   string   // each hour from 03:00: r is wet, b is windy
		warnings        []string // severity, first hour and last hour
		duration        float64
		arrive, depart  string // the buses, in local time
		metres          float64
		answer, byBuses string
	}{
		{
			"amber over the longest calm run", ".....b....bb.......",
			[]string{"Amber 14 21"},
			1.25,
			"07:11:10", "21:11:00", 604, "go 04:00 to 08:00, Amber", "go 09:00 to 13:00, Amber",
		},
		{
			"yellow over the longest calm run", "..........r........",
			[]string{"Yellow 8 10"},
			0.75,
			"05:00:00", "23:00:00", 0, "go 14:00 to 21:00, Yellow", "go 14:00 to 21:00, Yellow",
		},
		{
			"yellow over the longest calm run and amber over the next", "......r....r.......",
			[]string{"Amber 5 6", "Yellow 17 18"},
			1.5,
			"05:00:00", "23:00:00", 0, "go 10:00 to 14:00, Yellow", "go 10:00 to 14:00, Yellow",
		},
		{
			"amber over the longest calm run and yellow over the next", "r.......rr.....rrrr",
			[]string{"Amber 4 10", "Yellow 12 18"},
			2,
			"05:00:00", "23:00:00", 0, "marginal 13:00 to 18:00, Yellow, Amber", "marginal 13:00 to 18:00, Yellow, Amber",
		},
		{
			"amber inside a yellow for the whole day", "r.......rr.....rrrr",
			[]string{"Amber 4 10", "Yellow 0 23"},
			2,
			"05:00:00", "23:00:00", 0, "marginal 13:00 to 18:00, Yellow, Amber", "marginal 13:00 to 18:00, Yellow, Amber",
		},
		{
			"amber over the longest calm run and a warning that cannot be read", "r.......rr.....rrrr",
			[]string{"Amber 4 10", "Purple 12 18"},
			2,
			"05:00:00", "23:00:00", 0, "unknown, Amber", "unknown, Amber",
		},
		{
			"yellow over the longest calm run and amber over the other", "............r......",
			[]string{"Yellow 5 12", "Amber 17 20"},
			2,
			"05:00:00", "23:00:00", 0, "marginal 04:00 to 15:00, Yellow", "marginal 04:00 to 15:00, Yellow",
		},
		{
			"amber over the only calm run", ".............r..r..",
			[]string{"Amber 1 11"},
			2.5,
			"05:00:00", "23:00:00", 0, "marginal 17:00 to 21:00, Amber", "marginal 17:00 to 21:00, Amber",
		},
		{
			"amber all day", "b..r..b..r..b..r..b",
			[]string{"Amber 0 23"},
			2.5,
			"05:00:00", "23:00:00", 0, "no, Amber", "no, Amber",
		},
		{
			"yellow all day", ".....b....bb.......",
			[]string{"Yellow 0 23"},
			1.25,
			"07:11:10", "21:11:00", 604, "marginal 15:00 to 21:00, Yellow", "marginal 15:00 to 21:00, Yellow",
		},
		{
			"a warning that cannot be read", "...................",
			[]string{"Purple 0 23"},
			2.5,
			"05:00:00", "23:00:00", 0, "unknown", "unknown",
		},
		{
			"amber after the last bus", "...................",
			[]string{"Amber 19 23"},
			0.25,
			"05:49:26", "19:57:00", 452, "no, Amber", "go 04:00 to 21:00",
		},
		{
			"the last bus leaves soon after the longest run starts", ".....rrr...rrr.....", nil, 1,
			"08:05:25", "19:10:00", 438, "go 04:00 to 08:00", "go 11:00 to 14:00",
		},
		{
			"the last bus leaves before the calm run ends", "r....r.............", nil, 9.5,
			"08:56:07", "19:06:00", 519, "go 09:00 to 21:00", "marginal 04:00 to 21:00",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fetched := now.Add(-time.Hour).Format(time.RFC3339)
			wet := strings.Repeat("r", len(tc.weather))
			ds, err := walks.Parse(fmt.Appendf(nil, `{"schema_version":2,"fetched_at":%q,"walks":[%s,%s]}`, fetched, offerWalk(day, fetched, "w", "gr", tc.weather, tc.duration), offerWalk(day, fetched, "wet", "gr", wet, tc.duration)), "w")
			if err != nil {
				t.Fatal(err)
			}
			snap := warningSnapshot("")
			for _, warning := range tc.warnings {
				snap.Regions[2].Items = append(snap.Regions[2].Items, offerWarning(t, day, warning))
			}
			snap.CreatedAt = now
			for i := range snap.Regions {
				snap.Regions[i].CheckedAt = now
			}
			svc := fixture.Service(true)
			svc.Now = func() time.Time { return now }
			svc.Walks = fixture.WalkSource{DS: ds}
			svc.WarningsData = warningSource{snap}
			svc.AccessData = func() *walks.AccessSnapshot {
				return &walks.AccessSnapshot{Version: 2, Generated: now, Walks: map[string]walks.BusStop{
					"w": {ID: "stop", Distance: tc.metres, Days: map[string]walks.BusDay{date: {Arrival: tc.arrive, Departure: tc.depart, Routes: []string{"1"}}}},
				}}
			}
			// The first line of a reason is the weather of one slot, and a warning
			// takes three.
			say := func(o connector.WalkOption) string {
				out := string(o.Verdict)
				if o.Slot != nil {
					out += " " + o.Slot.Start[11:16] + " to " + o.Slot.End[11:16]
				}
				lines := strings.Split(o.Why, "\n")
				if n := strings.Count(lines[0], " qualifying hours"); n != 1 {
					out += fmt.Sprintf(", %d slots", n)
				}
				for i := 1; i < len(lines); i += 3 {
					severity, _, _ := strings.Cut(lines[i], " warning of wind")
					out += ", " + severity
				}
				return out
			}

			e, err := svc.Check(connector.CheckParams{Items: []connector.CheckItem{{Activity: "walk", Date: date, WalkID: "w"}, {Activity: "walk", Date: date, WalkID: "wet"}}})
			if err != nil {
				t.Fatal(err)
			}
			items := e.Data.(connector.CheckResult).Items
			if got := say(items[0].Walk.WalkOption); got != tc.answer {
				t.Errorf("check: %s, want %s", got, tc.answer)
			}
			offered := strings.Contains(tc.answer, " to ")
			if near := items[1].NearbyWalks; len(near) == 1 != offered || offered && say(near[0]) != tc.answer {
				t.Errorf("near a walk in the rain: %+v, want %s", near, tc.answer)
			}
			for carFree, want := range map[bool]string{false: tc.answer, true: tc.byBuses} {
				date := date
				e, err := svc.Plan(connector.PlanParams{Lat: f(57.19), Lon: f(-3.83), From: &date, To: &date, Activities: []string{"walk"}, CarFree: carFree})
				if err != nil {
					t.Fatal(err)
				}
				d := e.Data.(connector.PlanResult).Days[0]
				note := connector.WalkOption{Verdict: verdict.No, Why: d.WalkNote}
				if strings.Contains(d.WalkNote, " warnings unknown") {
					note.Verdict = verdict.Unknown
				}
				got := say(append(d.Walks, note)[0])
				if got != want {
					t.Errorf("plan with car_free %v: %s, want %s", carFree, got, want)
				}
			}
		})
	}
}

// The longest slot of a day can lie under a warning. A plan ranks each walk by the
// slot that it offers.
func TestPlanRanksTheOfferedSlots(t *testing.T) {
	day, now := time.Date(2027, 6, 15, 0, 0, 0, 0, time.UTC), time.Date(2027, 6, 14, 18, 0, 0, 0, time.UTC)
	fetched := now.Add(-time.Hour).Format(time.RFC3339)
	ds, err := walks.Parse(fmt.Appendf(nil, `{"schema_version":2,"fetched_at":%q,"walks":[%s,%s]}`, fetched,
		offerWalk(day, fetched, "long but under a warning", "gr", ".........rr....rrrr", 2),
		offerWalk(day, fetched, "short", "os", "rrrrrrrrrrr......rr", 2)), "w")
	if err != nil {
		t.Fatal(err)
	}
	snap := warningSnapshot("")
	snap.CreatedAt = now
	for i := range snap.Regions {
		snap.Regions[i].CheckedAt = now
	}
	svc := fixture.Service(true)
	svc.Now = func() time.Time { return now }
	svc.Walks = fixture.WalkSource{DS: ds}
	svc.WarningsData = warningSource{snap}
	first := func() string {
		date := day.Format(time.DateOnly)
		e, err := svc.Plan(connector.PlanParams{Lat: f(57.19), Lon: f(-3.83), From: &date, To: &date, Activities: []string{"walk"}})
		if err != nil {
			t.Fatal(err)
		}
		options := e.Data.(connector.PlanResult).Days[0].Walks
		if len(options) != 2 || options[0].Verdict != verdict.Go || options[1].Verdict != verdict.Go {
			t.Fatalf("%+v", options)
		}
		return options[0].WalkID
	}
	if got := first(); got != "long but under a warning" {
		t.Errorf("without a warning the first walk is %s", got)
	}
	snap.Regions[2].Items = append(snap.Regions[2].Items, offerWarning(t, day, "Amber 5 10"))
	if got := first(); got != "short" {
		t.Errorf("with a warning the first walk is %s", got)
	}
}
