package stars

import (
	"fmt"
	"strings"
	"testing"
	"time"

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
		{"short", NightWindow{ClearDark: 1, ClearTwilight: 1, MoonlessDark: 1, Hours: []Hour{hour}}, night, verdict.Marginal, "Only 1 clear dark hour from"},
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
	if a := ds.AssessNight(&Site{ForecastFetchedAt: ds.HourlyUntil.Add(-48 * time.Hour)}, &NightWindow{}, night+3, early, &Climate{Month: 10, ClearDark: 30, Dark: 120}); !strings.Contains(a.Why, "In October about 25% of dark hours here are clear") {
		t.Errorf("beyond the forecast quotes the climate: %q", a.Why)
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
	late := time.Date(2026, 10, 20, 23, 30, 0, 0, time.UTC)
	if a := ds.AssessNight(&Site{ForecastFetchedAt: ds.HourlyUntil.Add(-48 * time.Hour)}, &NightWindow{}, night, late, nil); a.Verdict != verdict.No || !strings.HasPrefix(a.Why, "No clear hour left tonight.") {
		t.Errorf("night in progress: %s %q", a.Verdict, a.Why)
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
// cloud. The same places are dark, and so cloudy, in September.
func TestNightThatNeverGetsDarkIsNotCalledCloudy(t *testing.T) {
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
	} {
		day, err := time.Parse(time.DateOnly, tc.date)
		if err != nil {
			t.Fatal(err)
		}
		ds := &Dataset{HourlyUntil: day.Add(48 * time.Hour)}
		site := &Site{ForecastFetchedAt: day, Lat: tc.lat, Lon: tc.lon}
		for _, hour := range []int{12, 23} {
			a := ds.AssessNight(site, &NightWindow{}, NightDay(day.Add(18*time.Hour)), day.Add(time.Duration(hour)*time.Hour), nil)
			if cloudy := strings.Contains(a.Why, "Cloudy all night") || strings.Contains(a.Why, "No clear hour left"); a.Verdict != verdict.No || cloudy != tc.dark {
				t.Errorf("%s on %s at %d:00: %s %q", tc.place, tc.date, hour, a.Verdict, a.Why)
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
		ds.HourlyUntil = now.Add(24 * time.Hour)
		a = ds.AssessNight(site, &NightWindow{}, night, now, nil)
		if a.Verdict != verdict.Unknown || !strings.Contains(a.Why, "Moon illumination") {
			t.Fatalf("partial: %+v", a)
		}
		ds.HourlyUntil = now
		if a = ds.AssessNight(site, &NightWindow{}, night, now, nil); a.Verdict != verdict.Unknown {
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
