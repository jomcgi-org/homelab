package astro

import (
	"math"
	"testing"
	"time"
)

// Python is projects/monolith/hikes/forecast.py sun_times (tag hub-final) on the same
// inputs; ephem is PyEphem with the -0:50 horizon.
var sunReference = []struct {
	place               string
	lat, lon            float64
	day                 string
	pyRise, pySet       string
	ephemRise, ephemSet string
}{
	{"fortwilliam", 56.82, -5.11, "2026-10-20", "07:04:17", "17:08:14", "07:01", "17:07"},
	{"fortwilliam", 56.82, -5.11, "2026-12-21", "08:56:56", "15:42:09", "08:53", "15:43"},
	{"fortwilliam", 56.82, -5.11, "2026-06-21", "03:28:08", "21:18:26", "03:24", "21:20"},
	{"fortwilliam", 56.82, -5.11, "2026-03-29", "05:59:47", "18:52:49", "05:56", "18:55"},
	{"lerwick", 60.15, -1.15, "2026-10-20", "06:56:59", "16:43:52", "06:54", "16:43"},
	{"lerwick", 60.15, -1.15, "2026-12-21", "09:09:06", "14:58:18", "09:04", "15:00"},
	{"lerwick", 60.15, -1.15, "2026-06-21", "02:39:42", "21:35:12", "02:34", "21:37"},
	{"lerwick", 60.15, -1.15, "2026-03-29", "05:40:31", "18:40:25", "05:36", "18:43"},
	{"dumfries", 55.07, -3.61, "2026-10-20", "06:54:23", "17:06:08", "06:51", "17:05"},
	{"dumfries", 55.07, -3.61, "2026-12-21", "08:39:02", "15:48:03", "08:35", "15:49"},
	{"dumfries", 55.07, -3.61, "2026-06-21", "03:35:35", "20:58:59", "03:31", "21:00"},
	{"dumfries", 55.07, -3.61, "2026-03-29", "05:55:23", "18:45:14", "05:52", "18:47"},
}

func clock(t *testing.T, day, hms, layout string) time.Time {
	t.Helper()
	at, err := time.Parse("2006-01-02 "+layout, day+" "+hms)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

func TestSunTimesMatchHikesAndEphem(t *testing.T) {
	for _, r := range sunReference {
		day := clock(t, r.day, "00:00", "15:04")
		rise, set, ok := SunTimes(day, r.lat, r.lon)
		if !ok {
			t.Fatalf("%s %s: no sunrise", r.place, r.day)
		}
		for _, c := range []struct {
			name      string
			got, want time.Time
			tol       time.Duration
		}{
			{"rise vs hikes", rise, clock(t, r.day, r.pyRise, "15:04:05"), 2 * time.Second},
			{"set vs hikes", set, clock(t, r.day, r.pySet, "15:04:05"), 2 * time.Second},
			{"rise vs ephem", rise, clock(t, r.day, r.ephemRise, "15:04"), 6 * time.Minute},
			{"set vs ephem", set, clock(t, r.day, r.ephemSet, "15:04"), 6 * time.Minute},
		} {
			if d := c.got.Sub(c.want); math.Abs(float64(d)) > float64(c.tol) {
				t.Errorf("%s %s %s: %s, want %s", r.place, r.day, c.name, c.got.Format("15:04:05"), c.want.Format("15:04:05"))
			}
		}
	}
}

func TestSunTimesUnavailable(t *testing.T) {
	for _, tc := range []struct {
		name     string
		month    time.Month
		lat, lon float64
	}{
		{"polar day", time.June, 90, 0},
		{"polar night", time.December, 90, 0},
		{"latitude above north pole", time.March, 91, 0},
		{"latitude below south pole", time.March, -91, 0},
		{"west of antimeridian", time.March, 57, -181},
		{"east of antimeridian", time.March, 57, 181},
		{"missing latitude", time.June, math.NaN(), -3},
		{"missing longitude", time.June, 57, math.NaN()},
		{"infinite latitude", time.June, math.Inf(1), -3},
		{"infinite longitude", time.June, 57, math.Inf(-1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			day := time.Date(2026, tc.month, 21, 0, 0, 0, 0, time.UTC)
			rise, set, ok := SunTimes(day, tc.lat, tc.lon)
			if ok || !rise.IsZero() || !set.IsZero() {
				t.Fatalf("SunTimes returned (%v, %v, %t), want zero times and false", rise, set, ok)
			}
		})
	}
}

func TestSunTimesLerwickDST(t *testing.T) {
	// At 00:30 BST these local dates still belong to the preceding UTC day.
	bst := time.FixedZone("BST", 3600)
	for _, tc := range []struct {
		month    time.Month
		localDay int
		wantDay  string
	}{
		{time.March, 30, "2026-03-29"},
		{time.October, 25, "2026-10-24"},
	} {
		t.Run(tc.wantDay, func(t *testing.T) {
			local := time.Date(2026, tc.month, tc.localDay, 0, 30, 0, 0, bst)
			rise, set, ok := SunTimes(local, 60.15, -1.15)
			if !ok || !rise.Before(set) {
				t.Fatalf("expected ordered sunrise and sunset, got %v, %v (ok=%t)", rise, set, ok)
			}
			for _, event := range []time.Time{rise, set} {
				if event.Location() != time.UTC || event.Format(time.DateOnly) != tc.wantDay {
					t.Errorf("event %v, want UTC date %s", event, tc.wantDay)
				}
			}
		})
	}
}
