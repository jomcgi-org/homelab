package astro

import (
	"math"
	"math/rand/v2"
	"testing"
	"time"
)

// TestSunTimesMatchTheNavalObservatory compares with the clock times that the US
// Naval Observatory publishes, rounded to the minute: API v4.0.1,
// https://aa.usno.navy.mil/api/rstt/oneday?date=2026-03-29&coords=56.82,-5.11&tz=0
// for each place and date, fetched 2026-12-23.
func TestSunTimesMatchTheNavalObservatory(t *testing.T) {
	for _, r := range []struct {
		place          string
		lat, lon       float64
		day, rise, set string
	}{
		{"fortwilliam", 56.82, -5.11, "2026-03-29", "05:58", "18:53"},
		{"fortwilliam", 56.82, -5.11, "2026-06-21", "03:27", "21:17"},
		{"fortwilliam", 56.82, -5.11, "2026-10-20", "07:04", "17:06"},
		{"fortwilliam", 56.82, -5.11, "2026-12-21", "08:56", "15:41"},
		{"lerwick", 60.15, -1.15, "2026-03-29", "05:39", "18:41"},
		{"lerwick", 60.15, -1.15, "2026-06-21", "02:39", "21:34"},
		{"lerwick", 60.15, -1.15, "2026-10-20", "06:57", "16:41"},
		{"lerwick", 60.15, -1.15, "2026-12-21", "09:08", "14:57"},
		{"dumfries", 55.07, -3.61, "2026-03-29", "05:54", "18:46"},
		{"dumfries", 55.07, -3.61, "2026-06-21", "03:35", "20:58"},
		{"dumfries", 55.07, -3.61, "2026-10-20", "06:54", "17:04"},
		{"dumfries", 55.07, -3.61, "2026-12-21", "08:38", "15:47"},
	} {
		day, err := time.Parse(time.DateOnly, r.day)
		if err != nil {
			t.Fatal(err)
		}
		rise, set, ok := SunTimes(day, r.lat, r.lon)
		if !ok {
			t.Fatalf("%s %s: no sunrise", r.place, r.day)
		}
		for _, c := range []struct {
			event string
			got   time.Time
			want  string
		}{{"rise", rise, r.rise}, {"set", set, r.set}} {
			want, err := time.Parse("2006-01-02 15:04", r.day+" "+c.want)
			if err != nil {
				t.Fatal(err)
			}
			if c.got.Sub(want).Abs() > 33*time.Second {
				t.Errorf("%s %s %s: %s, published %s", r.place, r.day, c.event, c.got.Format(time.TimeOnly), c.want)
			}
		}
	}
}

// TestSunTimesAreTheCrossings: at any Scottish place and date the sun is up from
// SunTimes' rise to its set and at no other time of that day.
func TestSunTimesAreTheCrossings(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	for range 2000 {
		lat, lon := 54.5+rng.Float64()*6.5, -8.7+rng.Float64()*8.1
		day := time.Date(2026, 1, 1+rng.IntN(3653), rng.IntN(24), rng.IntN(60), 0, 0, time.UTC)
		midnight := day.Truncate(24 * time.Hour)
		rise, set, ok := SunTimes(day, lat, lon)
		if !ok || !rise.After(midnight) || !set.Before(midnight.AddDate(0, 0, 1)) {
			t.Fatalf("%s at %.2f, %.2f: %s to %s, %t", day, lat, lon, rise, set, ok)
		}
		// The sun climbs less than 0.0025 degrees a second here.
		for _, at := range []time.Time{rise, set} {
			if got := SunElevation(at, lat, lon); !(math.Abs(got-sunAltitude) < 0.005) {
				t.Fatalf("%.2f, %.2f: the sun is at %.4f degrees at %s", lat, lon, got, at)
			}
		}
		for at := midnight; at.Before(midnight.AddDate(0, 0, 1)); at = at.Add(20 * time.Minute) {
			if min(at.Sub(rise).Abs(), at.Sub(set).Abs()) < time.Minute {
				continue
			}
			if up := SunElevation(at, lat, lon) > sunAltitude; up != (at.After(rise) && at.Before(set)) {
				t.Fatalf("%.2f, %.2f at %s: the sun is up: %t, with a day of %s to %s", lat, lon, at, up, rise, set)
			}
		}
	}
}

func TestSunTimesWithoutARise(t *testing.T) {
	const longyearbyen, east = 78.22, 15.65
	for _, r := range []struct {
		name     string
		day      time.Time
		lat, lon float64
		ok       bool
	}{
		{"polar night", time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC), longyearbyen, east, false},
		{"polar day", time.Date(2026, 6, 21, 0, 0, 0, 0, time.UTC), longyearbyen, east, false},
		{"equinox", time.Date(2026, 3, 20, 0, 0, 0, 0, time.UTC), longyearbyen, east, true},
		{"pole", time.Date(2026, 3, 20, 0, 0, 0, 0, time.UTC), 90, 0, false},
		{"no latitude", time.Date(2026, 3, 20, 0, 0, 0, 0, time.UTC), math.NaN(), 0, false},
		{"no longitude", time.Date(2026, 3, 20, 0, 0, 0, 0, time.UTC), 57, math.NaN(), false},
	} {
		rise, set, ok := SunTimes(r.day, r.lat, r.lon)
		if ok != r.ok || rise.IsZero() == ok || set.IsZero() == ok {
			t.Errorf("%s: %s to %s, %t", r.name, rise, set, ok)
		}
	}
}
