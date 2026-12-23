package stars

import (
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/astro"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/verdict"
)

func TestNightVerdicts(t *testing.T) {
	// The horizon is 20:00Z (21:00 BST) on the 22nd: the nights of the 20th
	// and 21st are full, the 22nd partial and the 23rd beyond.
	ds := &Dataset{HourlyUntil: time.Date(2026, 10, 22, 20, 0, 0, 0, time.UTC)}
	night := NightDay(time.Date(2026, 10, 20, 22, 0, 0, 0, time.UTC))
	hour := Hour{Unix: time.Date(2026, 10, 20, 20, 0, 0, 0, time.UTC).Unix(), Dark: true}
	early := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name  string
		n     NightWindow
		night int32
		want  verdict.Verdict
		why   string
	}{
		{"moonless", NightWindow{ClearDark: 4, ClearTwilight: 4, MoonlessDark: 4, MoonLit: 0.7, Hours: []Hour{hour}}, night, verdict.Go, "4 clear dark hours from 21:00, the moon below the horizon"},
		{"full moon", NightWindow{ClearDark: 5, ClearTwilight: 5, MoonLit: 0.95, Hours: []Hour{hour}}, night, verdict.Marginal, "5 clear dark hours from 21:00, but under a 95% moon"},
		{"short", NightWindow{ClearDark: 1, ClearTwilight: 1, MoonlessDark: 1, MoonLit: 0.7, Hours: []Hour{hour}}, night, verdict.Marginal, "Only 1 clear dark hour from 21:00, the moon below the horizon."},
		{"moon for part of it", NightWindow{ClearDark: 5, ClearTwilight: 5, MoonlessDark: 3, MoonLit: 0.724, Hours: []Hour{hour}}, night, verdict.Go, "5 clear dark hours from 21:00, the 72% moon up for 2 of them."},
		{"three moonlit hours", NightWindow{ClearDark: 3, ClearTwilight: 3, MoonLit: 0.1, Hours: []Hour{hour}}, night, verdict.Marginal, "3 clear dark hours from 21:00, but under a 10% moon."},
		{"thin moon", NightWindow{ClearDark: 2, ClearTwilight: 2, MoonlessDark: 2, MoonLit: 0.09, Hours: []Hour{hour}}, night, verdict.Marginal, "Only 2 clear dark hours from 21:00, no moon to speak of."},
		{"twilight", NightWindow{ClearTwilight: 3, Hours: []Hour{hour}}, night, verdict.Marginal, "only twilight-dark"},
		{"cloudy", NightWindow{}, night, verdict.No, "Cloudy all night"},
		{"partial", NightWindow{}, night + 2, verdict.Unknown, "reaches only Thu 21:00"},
		{"beyond", NightWindow{}, night + 3, verdict.Unknown, "Beyond the hourly forecast"},
	} {
		a := ds.AssessNight(&Site{ForecastFetchedAt: ds.HourlyUntil.Add(-48 * time.Hour)}, &c.n, c.night, early, &Climate{Month: 10, ClearDark: 30, Dark: 120})
		if a.Verdict != c.want || !strings.Contains(a.Why, c.why) {
			t.Errorf("%s: %s %q", c.name, a.Verdict, a.Why)
		}
	}
	// Beyond the forecast, the answer quotes the climate of a month that has dark
	// hours.
	for _, c := range []struct {
		climate Climate
		want    string
	}{
		{Climate{Month: 10, ClearDark: 30, Dark: 120}, " In October about 25% of dark hours here are clear."},
		{Climate{Month: 5, ClearDark: 5, Dark: 9}, " In May about 56% of dark hours here are clear."},
		{Climate{Month: 12, ClearDark: 100, Dark: 200}, " In December about 50% of dark hours here are clear."},
		{Climate{Month: 6, ClearDark: 1, Dark: 1}, " In June about 100% of dark hours here are clear."},
		{Climate{Month: 6}, ""},
	} {
		a := ds.AssessNight(&Site{ForecastFetchedAt: ds.HourlyUntil.Add(-48 * time.Hour)}, &NightWindow{}, night+3, early, &c.climate, NightAssessmentOptions{OmitMoonAdvice: true})
		if want := "Beyond the hourly forecast, which reaches Thu 21:00." + c.want; a.Why != want {
			t.Errorf("%+v: %q, want %q", c.climate, a.Why, want)
		}
	}
}

// A night is known when the forecast reaches from 16:00 to 08:00 on the London
// clock, also in the nights of 28 March and 24 October, when the clocks change.
// Until then, only a go stands.
func TestVerdictWaitsForTheForecast(t *testing.T) {
	skies := []NightWindow{{}, {ClearDark: 2, ClearTwilight: 2, MoonlessDark: 2}, {ClearDark: 3, ClearTwilight: 3, MoonlessDark: 3}}
	const wait = verdict.Unknown
	for _, night := range []struct{ start, end string }{
		{"2026-12-21T16:00:00Z", "2026-12-22T08:00:00Z"},
		{"2026-06-21T15:00:00Z", "2026-06-22T07:00:00Z"},
		{"2026-03-28T16:00:00Z", "2026-03-29T07:00:00Z"},
		{"2026-10-24T15:00:00Z", "2026-10-25T08:00:00Z"},
	} {
		start, _ := time.Parse(time.RFC3339, night.start)
		end, _ := time.Parse(time.RFC3339, night.end)
		for _, tc := range []struct {
			until    time.Time
			coverage Coverage
			want     [3]verdict.Verdict // for no, two and three clear hours
		}{
			{start, CoverageNone, [3]verdict.Verdict{wait, wait, wait}},
			{start.Add(time.Second), CoveragePartial, [3]verdict.Verdict{wait, wait, verdict.Go}},
			{end.Add(-time.Second), CoveragePartial, [3]verdict.Verdict{wait, wait, verdict.Go}},
			{end, CoverageFull, [3]verdict.Verdict{verdict.No, verdict.Marginal, verdict.Go}},
		} {
			ds, site := &Dataset{HourlyUntil: tc.until}, &Site{ForecastFetchedAt: tc.until.Add(-48 * time.Hour), Lat: 55.1, Lon: -4.5}
			for i, n := range skies {
				if a := ds.AssessNight(site, &n, NightDay(start), start, nil); a.Coverage != tc.coverage || a.Verdict != tc.want[i] {
					t.Errorf("forecast until %s, %d clear hours: %s with %s coverage, want %s with %s", tc.until, n.ClearDark, a.Verdict, a.Coverage, tc.want[i], tc.coverage)
				}
			}
		}
	}
}

// The forecast of a site ends 48 hours after its own fetch. This one has no answer
// since a day before the newest site.
func TestSiteWithAnOldForecast(t *testing.T) {
	ds := &Dataset{HourlyUntil: time.Date(2026, 10, 22, 20, 0, 0, 0, time.UTC)}
	site := &Site{ForecastFetchedAt: ds.HourlyUntil.Add(-72 * time.Hour)}
	now := time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC)
	for later, want := range []string{
		"The hourly forecast reaches only Wed 21:00; the rest of the night is not forecast yet.",
		"Beyond the hourly forecast, which reaches Wed 21:00.",
	} {
		a := ds.AssessNight(site, &NightWindow{}, NightDay(now.Add(6*time.Hour))+int32(later), now, nil, NightAssessmentOptions{OmitMoonAdvice: true})
		if a.Verdict != verdict.Unknown || a.Why != want {
			t.Errorf("%d nights later: %s %q, want unknown %q", later, a.Verdict, a.Why, want)
		}
	}
}

// Invariant: one more clear hour, an hour that loses the moon, or a thinner moon
// never lowers the score and never gives a worse verdict.
func TestABetterSkyIsNeverAWorseVerdict(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 0))
	dusk := time.Date(2026, 10, 20, 16, 0, 0, 0, london)
	for range 5000 {
		n := NightWindow{ClearTwilight: rng.IntN(12), MoonLit: rng.Float64()}
		n.ClearDark = rng.IntN(n.ClearTwilight + 1)
		n.MoonlessDark = rng.IntN(n.ClearDark + 1)
		twilight, dark, moonless, thinner := n, n, n, n
		twilight.ClearTwilight++
		dark.ClearDark, dark.ClearTwilight = n.ClearDark+1, n.ClearTwilight+1
		if n.MoonlessDark < n.ClearDark {
			moonless.MoonlessDark++
		}
		thinner.MoonLit *= rng.Float64()

		// The forecast ends before, in or after the night, and the list can be capped.
		ds := &Dataset{HourlyUntil: dusk.Add(time.Duration(rng.IntN(24)-4) * time.Hour)}
		site := &Site{ForecastFetchedAt: ds.HourlyUntil.Add(-48 * time.Hour), ClearTwilight: rng.IntN(2)}
		for name, better := range map[string]NightWindow{"twilight hour": twilight, "dark hour": dark, "moonless hour": moonless, "thinner moon": thinner} {
			before, after := ds.NightVerdict(site, &n, NightDay(dusk)), ds.NightVerdict(site, &better, NightDay(dusk))
			if after.Rank() > before.Rank() || DarkScore(&better) < DarkScore(&n) {
				t.Fatalf("%s: %+v is %s (%.2f), %+v is %s (%.2f)", name, n, before, DarkScore(&n), better, after, DarkScore(&better))
			}
		}
	}
}

func TestHourlyUntilFromSnapshot(t *testing.T) {
	for _, fetched := range []string{`"2026-10-20T14:00:00+00:00"`, `"2026-10-20T13:50:00+00:00"`, "null"} {
		ds, err := Parse([]byte(`{"fetched_at":`+fetched+`,"sites":[{"forecast_fetched_at":"2026-10-20T14:00:00Z","id":"a","lat":57,"lon":-4,"best_hours":[
		  {"time":"2026-10-23T02:00:00+00:00","cloud_area_fraction":1,"dark":true}]},
		  {"forecast_fetched_at":"2026-10-20T13:45:00Z","id":"b","lat":57,"lon":-4.1},{"id":"c","lat":57,"lon":-4.2}]}`), []byte(`{"sites":[]}`), "v")
		if err != nil {
			t.Fatal(err)
		}
		// The stars job keeps MET Norway's 6-hourly tail, so a listed hour past
		// fetch plus 48 h is not hourly forecast and leaves the horizon alone.
		// The snapshot's own time is older than its newest site, and it must not
		// cut the forecast of that site.
		newest := time.Date(2026, 10, 22, 14, 0, 0, 0, time.UTC)
		if !ds.HourlyUntil.Equal(newest) {
			t.Fatalf("snapshot of %s: horizon %v", fetched, ds.HourlyUntil)
		}
		for i, want := range []time.Time{newest, newest.Add(-15 * time.Minute), {}} {
			if got := ds.Sites[i].Horizon(ds.HourlyUntil); !got.Equal(want) {
				t.Errorf("snapshot of %s, site %s: horizon %v, want %v", fetched, ds.Sites[i].ID, got, want)
			}
		}
	}
}

// A site whose hour list the snapshot capped cannot say a later night is
// cloudy: its hours there were dropped, not forecast cloudy.
func TestTruncatedSiteIsUnknownPastItsList(t *testing.T) {
	ds := &Dataset{HourlyUntil: time.Date(2026, 10, 22, 20, 0, 0, 0, time.UTC)}
	night := NightDay(time.Date(2026, 10, 20, 22, 0, 0, 0, time.UTC))
	last := Hour{Unix: time.Date(2026, 10, 20, 23, 0, 0, 0, time.UTC).Unix()}
	early := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	site := &Site{ForecastFetchedAt: ds.HourlyUntil.Add(-48 * time.Hour), ClearTwilight: 40, Hours: []Hour{last}}
	if a := ds.AssessNight(site, &NightWindow{}, night+1, early, nil); a.Verdict != verdict.Unknown || !strings.Contains(a.Why, "only up to Wed 01:00") {
		t.Fatalf("after the list: %s %q", a.Verdict, a.Why)
	}
	// A go stands: the dropped hours could only add to it.
	if a := ds.AssessNight(site, &NightWindow{ClearDark: 4, ClearTwilight: 4, MoonlessDark: 4}, night, early, nil); a.Verdict != verdict.Go {
		t.Fatalf("go on a capped site: %s %q", a.Verdict, a.Why)
	}
	// A whole list is believed.
	if a := ds.AssessNight(&Site{ForecastFetchedAt: ds.HourlyUntil.Add(-48 * time.Hour), ClearTwilight: 1, Hours: []Hour{last}}, &NightWindow{}, night+1, early, nil); a.Verdict != verdict.No {
		t.Fatalf("whole list: %s %q", a.Verdict, a.Why)
	}
}

// The list of a capped site is whole for a night when it reaches 08:00 of the
// next morning.
func TestCappedListAtTheEndOfTheNight(t *testing.T) {
	ds := &Dataset{HourlyUntil: time.Date(2026, 10, 22, 20, 0, 0, 0, time.UTC)}
	night := NightDay(time.Date(2026, 10, 20, 22, 0, 0, 0, time.UTC))
	hour := func(day, hour int) []Hour {
		return []Hour{{Unix: time.Date(2026, 10, day, hour, 0, 0, 0, london).Unix()}}
	}
	for _, tc := range []struct {
		name    string
		listed  []Hour
		counted int
		want    verdict.Verdict
	}{
		{"capped at 07:00", hour(21, 6), 2, verdict.Unknown},
		{"whole until 07:00", hour(21, 6), 1, verdict.No},
		{"capped at 08:00", hour(21, 7), 2, verdict.No},
		{"capped in the next evening", hour(21, 19), 2, verdict.No},
		{"nothing listed", nil, 1, verdict.Unknown},
	} {
		site := &Site{ForecastFetchedAt: ds.HourlyUntil.Add(-48 * time.Hour), ClearTwilight: tc.counted, Hours: tc.listed}
		if got := ds.NightVerdict(site, &NightWindow{}, night); got != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
}

// The why and the clear window name the dark hours, not the twilight
// before them, and a night in progress does not claim "all night".
func TestNightWording(t *testing.T) {
	ds := &Dataset{HourlyUntil: time.Date(2026, 10, 22, 20, 0, 0, 0, time.UTC)}
	night := NightDay(time.Date(2026, 10, 20, 22, 0, 0, 0, time.UTC))
	twilight := Hour{Unix: time.Date(2026, 10, 20, 18, 0, 0, 0, time.UTC).Unix()}
	dark := Hour{Unix: time.Date(2026, 10, 20, 22, 0, 0, 0, time.UTC).Unix(), Dark: true}
	n := NightWindow{ClearDark: 1, ClearTwilight: 2, Hours: []Hour{twilight, dark}}
	a := ds.AssessNight(&Site{ForecastFetchedAt: ds.HourlyUntil.Add(-48 * time.Hour)}, &n, night, time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC), nil)
	if !strings.Contains(a.Why, "from 23:00") {
		t.Errorf("why %q names the twilight hour", a.Why)
	}
	from, _ := n.ClearFrom()
	until, _ := n.ClearUntil()
	if !from.Equal(time.Unix(dark.Unix, 0)) || !until.Equal(time.Unix(dark.Unix+3600, 0)) {
		t.Errorf("clear window %v to %v", from, until)
	}
	tw := NightWindow{ClearTwilight: 1, Hours: []Hour{twilight}}
	if from, ok := tw.ClearFrom(); !ok || !from.Equal(time.Unix(twilight.Unix, 0)) {
		t.Errorf("twilight-only clear_from %v", from)
	}
	for _, late := range []time.Time{time.Date(2026, 10, 20, 20, 0, 0, 0, time.UTC), time.Date(2026, 10, 20, 23, 30, 0, 0, time.UTC)} {
		if a := ds.AssessNight(&Site{ForecastFetchedAt: ds.HourlyUntil.Add(-48 * time.Hour)}, &NightWindow{}, night, late, nil); a.Verdict != verdict.No || !strings.HasPrefix(a.Why, "No clear hour left tonight.") {
			t.Errorf("night in progress at %s: %s %q", late, a.Verdict, a.Why)
		}
	}
}

// At Aviemore the moon is 72% lit and sets soon after midnight UTC on 21
// October. In March it is in the evening sky, 4% lit on the 20th and 10.4% on
// the 21st.
func TestMoonlessHours(t *testing.T) {
	aviemore, lerwick := [2]float64{57.19, -3.83}, [2]float64{60.15, -1.15}
	for _, tc := range []struct {
		name string
		at   string
		site [2]float64
		dark bool
		want bool
	}{
		{"moon is up", "2026-10-21T00:00:00Z", aviemore, true, false},
		{"moon has set an hour later", "2026-10-21T01:00:00Z", aviemore, true, true},
		{"moon has set further north", "2026-10-21T00:00:00Z", lerwick, true, true},
		{"moon has set in twilight", "2026-10-21T01:00:00Z", aviemore, false, false},
		{"thin crescent is up", "2026-03-20T20:00:00Z", aviemore, true, true},
		{"crescent of more than 10% is up", "2026-03-21T20:00:00Z", aviemore, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The other site has its own moon, and one more hour after this one.
			body := fmt.Sprintf(`{"sites":[
			  {"id":"other","lat":54.6,"lon":-8,"best_hours":[{"time":%q,"dark":true},{"time":"2026-12-25T00:00:00Z","dark":true}]},
			  {"id":"site","lat":%f,"lon":%f,"best_hours":[{"time":%q,"dark":%t}]}]}`, tc.at, tc.site[0], tc.site[1], tc.at, tc.dark)
			ds, err := Parse([]byte(body), []byte(`{"sites":[]}`), "v")
			if err != nil {
				t.Fatal(err)
			}
			if got := ds.Sites[1].Hours[0].Moonless; got != tc.want {
				t.Errorf("moonless = %t, want %t", got, tc.want)
			}
		})
	}
}

// The snapshot lists no hour for a night that never gets dark, whatever the
// cloud. The answer is then no, however far the forecast reaches. The same places
// are dark in September, and an empty list is then cloud.
func TestNightThatNeverGetsDark(t *testing.T) {
	for _, tc := range []struct {
		place    string
		lat, lon float64
		date     string
		dark     bool
	}{
		{"Lerwick", 60.15, -1.15, "2026-05-18", true},
		{"Lerwick", 60.15, -1.15, "2026-05-19", false},
		{"Lerwick", 60.15, -1.15, "2026-07-23", false},
		{"Lerwick", 60.15, -1.15, "2026-07-24", true},
		{"Aviemore", 57.19, -3.83, "2026-06-05", true},
		{"Aviemore", 57.19, -3.83, "2026-06-06", false},
		{"Galloway", 55.1, -4.5, "2026-06-21", true}, // 11.4 degrees below at the lowest
		{"Barra", 56.98, -7.5, "2026-07-05", true},   // at 01:00, but not at midnight
	} {
		day, err := time.Parse(time.DateOnly, tc.date)
		if err != nil {
			t.Fatal(err)
		}
		ds := &Dataset{HourlyUntil: day.Add(48 * time.Hour)}
		for forecast, site := range map[string]Site{
			"whole":                 {ForecastFetchedAt: day},
			"until midnight":        {ForecastFetchedAt: day.Add(-24 * time.Hour)},
			"until noon":            {ForecastFetchedAt: day.Add(-36 * time.Hour)},
			"never fetched":         {},
			"without the last hour": {ForecastFetchedAt: day, ClearTwilight: 1},
		} {
			site.Lat, site.Lon = tc.lat, tc.lon
			want, words := verdict.No, []string{"The sky does not get dark this night: the sun stays less than 10 degrees below the horizon. Moon illumination"}
			if tc.dark && forecast == "whole" {
				words = []string{"Cloudy all night.", "No clear hour left tonight."}
			} else if tc.dark {
				want, words = verdict.Unknown, []string{"Beyond the hourly forecast", "The hourly forecast reaches only", "No successful forecast fetch", "The data lists this site's clear hours only up to"}
			}
			for _, hour := range []int{12, 23} {
				a := ds.AssessNight(&site, &NightWindow{}, NightDay(day.Add(18*time.Hour)), day.Add(time.Duration(hour)*time.Hour), nil)
				if a.Verdict != want || !slices.ContainsFunc(words, func(w string) bool { return strings.HasPrefix(a.Why, w) }) {
					t.Errorf("%s on %s at %d:00, forecast %s: %s %q, want %s", tc.place, tc.date, hour, forecast, a.Verdict, a.Why, want)
				}
			}
		}
	}
	// An hour that the snapshot does list counts, whatever the sun of this package
	// says: the writer has seen it.
	listed := NightWindow{ClearTwilight: 1, Hours: []Hour{{Unix: time.Date(2026, 6, 21, 0, 0, 0, 0, time.UTC).Unix()}}}
	ds := &Dataset{HourlyUntil: time.Date(2026, 6, 22, 0, 0, 0, 0, time.UTC)}
	for fetched, want := range map[time.Time]verdict.Verdict{
		ds.HourlyUntil.Add(-48 * time.Hour): verdict.Marginal,
		ds.HourlyUntil.Add(-71 * time.Hour): verdict.Unknown, // the forecast ends at 01:00
	} {
		a := ds.AssessNight(&Site{ForecastFetchedAt: fetched, Lat: 57.19, Lon: -3.83}, &listed, NightDay(ds.HourlyUntil.Add(-30*time.Hour)), ds.HourlyUntil.Add(-36*time.Hour), nil)
		if a.Verdict != want || strings.Contains(a.Why, "does not get dark") {
			t.Errorf("listed hour: %+v, want %s", a, want)
		}
	}
}

// Moonlit clear hours in a bright moon bring a caution, and the options of a
// caller that shows the moon and the horizon itself leave out words only.
func TestAssessmentWords(t *testing.T) {
	start := time.Date(2026, 1, 10, 16, 0, 0, 0, time.UTC)
	const caution = " Bright moonlight limits faint objects; lunar and planetary viewing can still be worthwhile if skies clear."
	moonlit := func(moonless int, lit float64) NightWindow {
		return NightWindow{ClearDark: 4, ClearTwilight: 4, MoonlessDark: moonless, MoonLit: lit}
	}
	for _, tc := range []struct {
		name        string
		reach       time.Duration // of the forecast past 16:00; zero without any fetch
		n           NightWindow
		brief, rest string // the words that stay, and the ones that both options leave out
	}{
		{"80% lit", 24 * time.Hour, moonlit(3, 0.8), "4 clear dark hours, the 80% moon up for 1 of them.", caution},
		{"79% lit", 24 * time.Hour, moonlit(3, 0.79), "4 clear dark hours, the 79% moon up for 1 of them.", ""},
		{"set", 24 * time.Hour, moonlit(4, 0.95), "4 clear dark hours, the moon below the horizon.", ""},
		{"cloudy", 24 * time.Hour, NightWindow{}, "Cloudy all night.", " Moon illumination about "},
		{"only twilight", 24 * time.Hour, NightWindow{ClearTwilight: 2}, "Clear for 2 hours, but only twilight-dark.", " Moon illumination about "},
		{"no fetch", 0, moonlit(4, 0), "No successful forecast fetch is recorded for this site.", ""},
	} {
		site, ds := &Site{Lat: 57, Lon: -4}, &Dataset{HourlyUntil: start.Add(24 * time.Hour)}
		if tc.reach > 0 {
			site.ForecastFetchedAt = start.Add(tc.reach - 48*time.Hour)
		}
		a := ds.AssessNight(site, &tc.n, NightDay(start), start, nil)
		if !strings.HasPrefix(a.Why, tc.brief+tc.rest) || tc.rest == "" && a.Why != tc.brief {
			t.Errorf("%s: %q, want %q", tc.name, a.Why, tc.brief+tc.rest)
		}
		b := ds.AssessNight(site, &tc.n, NightDay(start), start, nil, NightAssessmentOptions{OmitMoonAdvice: true, OmitHourlyUntil: true})
		if b.Why != tc.brief || b.Verdict != a.Verdict || b.Coverage != a.Coverage {
			t.Errorf("%s: with both options %+v, want the words %q of %+v", tc.name, b, tc.brief, a)
		}
	}
	// The horizon is also left out of a night that the forecast does not cover.
	for until, want := range map[time.Time][2]string{
		start:                    {"Beyond the hourly forecast, which reaches Sat 16:00.", "Night weather unknown."},
		start.Add(5 * time.Hour): {"The hourly forecast reaches only Sat 21:00; the rest of the night is not forecast yet.", "Weather uncertain for the rest of the night."},
	} {
		for i, omit := range []bool{false, true} {
			a := (&Dataset{HourlyUntil: until}).AssessNight(&Site{ForecastFetchedAt: until.Add(-48 * time.Hour)}, &NightWindow{}, NightDay(start), start, nil, NightAssessmentOptions{OmitMoonAdvice: true, OmitHourlyUntil: omit})
			if a.Why != want[i] || a.Verdict != verdict.Unknown {
				t.Errorf("forecast until %s, omit %t: %+v, want %q", until, omit, a, want[i])
			}
		}
	}
}

// Synthetic cloudy nights cover winter, both DST changes and summer twilight.
func TestCloudyMoonGeometryIndependentOfForecast(t *testing.T) {
	for _, date := range []string{"2026-01-03", "2026-03-28", "2026-10-24", "2026-06-29"} {
		now, err := time.Parse(time.DateOnly, date)
		if err != nil {
			t.Fatal(err)
		}
		night := NightDay(now.Add(18 * time.Hour))
		ds := &Dataset{HourlyUntil: now.Add(72 * time.Hour)}
		site := &Site{ForecastFetchedAt: now, Lat: 57, Lon: -4}
		a := ds.AssessNight(site, &NightWindow{}, night, now, nil)
		if a.Verdict != verdict.No || !strings.Contains(a.Why, "Moon illumination") || !strings.Contains(a.Why, "The moon is up") || strings.Contains(a.Why, "the moon below the horizon") {
			t.Fatalf("%s: %+v", date, a)
		}
		if date == "2026-10-24" && (!strings.Contains(a.Why, "BST") || !strings.Contains(a.Why, "GMT")) {
			t.Fatal(a.Why)
		}
		if date == "2026-01-03" && !strings.Contains(a.Why, "lunar and planetary") {
			t.Fatal(a.Why)
		}
		undecided := verdict.Unknown
		if date == "2026-06-29" {
			undecided = verdict.No // the sky does not get dark
		}
		ds.HourlyUntil = now.Add(24 * time.Hour)
		a = ds.AssessNight(site, &NightWindow{}, night, now, nil)
		if a.Verdict != undecided || !strings.Contains(a.Why, "Moon illumination") {
			t.Fatalf("partial: %+v", a)
		}
		ds.HourlyUntil = now
		if a = ds.AssessNight(site, &NightWindow{}, night, now, nil); a.Verdict != undecided {
			t.Fatal(a)
		}
	}
}

func TestMoonDurationWording(t *testing.T) {
	for _, tc := range []struct {
		up, total time.Duration
		want      string
	}{
		{0, 14 * time.Hour, "below the horizon"},
		{14 * time.Hour, 14 * time.Hour, "up all night"},
		{800 * time.Minute, 860 * time.Minute, "up almost all night"},
		{9 * time.Hour, 10 * time.Hour, "up almost all night"},
		{530 * time.Minute, 10 * time.Hour, "up for part of the night, about 8.8 of 10.0 h"},
		{6 * time.Hour, 14 * time.Hour, "up for part of the night"},
	} {
		got := moonDuration(tc.up, tc.total, "night")
		if !strings.Contains(got, tc.want) || strings.Contains(got, "samples") || len(got) > 100 {
			t.Fatal(got)
		}
	}
	now := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	night := NightDay(now.Add(6 * time.Hour))
	advice := MoonAdvice(57, -4, night, now)
	if !strings.Contains(advice, "almost all night") || strings.Contains(advice, "samples") || len(advice) > 350 {
		t.Fatal(advice)
	}
	late := now.Add(12 * time.Hour)
	if got := MoonAdvice(57, -4, night, late); !strings.Contains(got, "remaining night") {
		t.Fatal(got)
	}
}

// The advice samples the rest of the night every ten minutes. The oracle takes
// every minute from sunset, or from now, to sunrise.
func TestMoonAdviceCountsTheMoonlitNight(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 0))
	said := map[string]bool{}
	for range 300 {
		date := time.Date(2026, 1, 1+rng.IntN(365), 0, 0, 0, 0, time.UTC)
		lat, lon := 54.7+6*rng.Float64(), -7.5+6*rng.Float64()
		now, period := date.Add(time.Duration(12+rng.IntN(14))*time.Hour), "night"
		_, from, _ := astro.SunTimes(date, lat, lon)
		rise, _, _ := astro.SunTimes(date.AddDate(0, 0, 1), lat, lon)
		if now.After(from) {
			from, period = now, "remaining night"
		}
		up, total := 0., 0.
		for at := from; at.Before(rise); at = at.Add(time.Minute) {
			total++
			if astro.MoonAltitude(at, lat, lon) > 0 {
				up++
			}
		}
		if total < 120 || up > 0 && up < 20 || up < total && total-up < 20 || math.Abs(up/total-0.9) < 0.03 {
			continue // too near a limit of the wording for samples of ten minutes
		}
		want := "The moon is up for part of the " + period + ", about "
		switch {
		case up == 0:
			want = "The moon is expected below the horizon for the " + period + " ("
		case up == total:
			want = "The moon is up all " + period + ", about "
		case up/total > 0.9:
			want = "The moon is up almost all " + period + ", about "
		}
		said[want] = true
		night := int32(date.Unix() / 86400)
		advice, lit := MoonAdvice(lat, lon, night, now), 100*NightMoonLit(night)
		where := fmt.Sprintf("%.1f, %.1f from %s: %q", lat, lon, now, advice)
		if !strings.HasPrefix(advice, fmt.Sprintf("Moon illumination about %.0f%% at local midnight. %s", lit, want)) {
			t.Fatalf("%s, want a %.0f%% moon and %q", where, lit, want)
		}
		if interval := fmt.Sprintf(" (%s to %s).", from.In(london).Format("Mon 15:04 MST"), rise.In(london).Format("Mon 15:04 MST")); !strings.Contains(advice, interval) {
			t.Fatalf("%s, want the interval%s", where, interval)
		}
		if strings.Contains(advice, "Bright moonlight") != (up > 0 && lit >= 80) {
			t.Fatalf("%s, but the moon is %.1f%% lit and up for %.0f minutes", where, lit, up)
		}
		if _, hours, ok := strings.Cut(advice, ", about "); ok {
			var gotUp, gotTotal float64
			if _, err := fmt.Sscanf(hours, "%f of %f h", &gotUp, &gotTotal); err != nil || math.Abs(gotUp-up/60) > 0.25 || math.Abs(gotTotal-total/60) > 0.1 {
				t.Fatalf("%s, want about %.1f of %.1f h", where, up/60, total/60)
			}
		}
	}
	if len(said) != 8 { // four wordings, each for a whole night and for the rest of one
		t.Errorf("the draws reach only %v", said)
	}
}

// The phase of a night is that of the midnight after its evening, in London:
// 23:00 UTC while the clocks are forward.
func TestMoonPhaseIsAtLocalMidnight(t *testing.T) {
	for night, midnight := range map[string]string{
		"2026-12-21": "2026-12-22T00:00:00Z",
		"2026-06-21": "2026-06-21T23:00:00Z",
		"2026-03-28": "2026-03-29T00:00:00Z",
		"2026-03-29": "2026-03-29T23:00:00Z",
		"2026-10-24": "2026-10-24T23:00:00Z",
		"2026-10-25": "2026-10-26T00:00:00Z",
	} {
		date, _ := time.Parse(time.DateOnly, night)
		at, _ := time.Parse(time.RFC3339, midnight)
		if got, want := NightMoonLit(int32(date.Unix()/86400)), astro.MoonIllumination(at); got != want {
			t.Errorf("night of %s: %v lit, want %v of %s", night, got, want, midnight)
		}
	}
}

func TestMoonAdviceAtTheEndOfTheNight(t *testing.T) {
	const night = 20745 // 19 October 2026, with sunrise at 08:00 BST the next day
	sunrise := time.Date(2026, 10, 20, 7, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		now  time.Time
		want string
	}{
		{sunrise.Add(-90 * time.Minute), " for the remaining night ("},
		{sunrise.Add(-30 * time.Minute), "Less than an hour of this night is left."},
		{sunrise.Add(30 * time.Minute), "No sunset-to-sunrise interval remains for this night."},
	} {
		if got := MoonAdvice(57.19, -3.83, night, c.now); !strings.Contains(got, c.want) {
			t.Errorf("at %s: %q, want %q", c.now, got, c.want)
		}
	}
}

// The advice is about Scotland, so the time zone of the host must not change it.
func TestMoonAdviceIgnoresTheHostTimeZone(t *testing.T) {
	host := time.Local
	t.Cleanup(func() { time.Local = host })
	for noon := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC); noon.Year() == 2026; noon = noon.AddDate(0, 0, 1) {
		time.Local = time.UTC
		want := MoonAdvice(57, -4, NightDay(noon), noon)
		if strings.Contains(want, "No sunset") {
			t.Errorf("%s: %q", noon.Format(time.DateOnly), want)
		}
		time.Local = london
		if got := MoonAdvice(57, -4, NightDay(noon), noon); got != want {
			t.Errorf("%s on a host in London: %q, want %q", noon.Format(time.DateOnly), got, want)
		}
	}
}

func TestMoonWeightedScoreBoundary(t *testing.T) {
	now := time.Date(2026, 1, 10, 18, 0, 0, 0, time.UTC)
	site := &Site{ForecastFetchedAt: now}
	ds := &Dataset{HourlyUntil: now.Add(48 * time.Hour)}
	for _, tc := range []struct {
		name       string
		lit, score float64
		want       verdict.Verdict
	}{
		{"new moon", 0, 5, verdict.Go},
		{"above threshold", 0.4375, 3.25, verdict.Go},
		{"at threshold", 0.5, 3, verdict.Go},
		{"below threshold", 0.5625, 2.75, verdict.Marginal},
		{"full moon", 1, 1, verdict.Marginal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// One hour with the moon down and four with the moon up.
			n := NightWindow{ClearDark: 5, ClearTwilight: 5, MoonlessDark: 1, MoonLit: tc.lit}
			if got := DarkScore(&n); got != tc.score {
				t.Errorf("DarkScore = %v, want %v", got, tc.score)
			}
			if got := ds.AssessNight(site, &n, NightDay(now), now, nil).Verdict; got != tc.want {
				t.Errorf("verdict = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestClearWindowBounds(t *testing.T) {
	start := time.Date(2026, 6, 21, 22, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name       string
		dark       []bool
		first, end int
	}{
		{"empty", nil, 0, 0},
		{"twilight across midnight", []bool{false, false, false, false}, 0, 4},
		{"dark bracketed by twilight", []bool{false, true, true, false}, 1, 3},
		{"one hour", []bool{true}, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := NightWindow{ClearTwilight: len(tc.dark)}
			for i, dark := range tc.dark {
				n.Hours = append(n.Hours, Hour{Unix: start.Add(time.Duration(i) * time.Hour).Unix(), Dark: dark})
				if dark {
					n.ClearDark++
				}
			}
			from, hasFrom := n.ClearFrom()
			until, hasUntil := n.ClearUntil()
			if len(tc.dark) == 0 {
				if hasFrom || hasUntil || !from.IsZero() || !until.IsZero() {
					t.Errorf("empty bounds = (%v, %t), (%v, %t)", from, hasFrom, until, hasUntil)
				}
				return
			}
			if !hasFrom || !hasUntil || !from.Equal(start.Add(time.Duration(tc.first)*time.Hour)) || !until.Equal(start.Add(time.Duration(tc.end)*time.Hour)) {
				t.Errorf("clear bounds = (%v, %t), (%v, %t), want hours [%d, %d)", from, hasFrom, until, hasUntil, tc.first, tc.end)
			}
		})
	}
}
