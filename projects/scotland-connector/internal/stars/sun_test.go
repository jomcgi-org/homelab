package stars

import (
	"math"
	"testing"
	"time"
)

// The altitudes are from JPL Horizons (DE441, read on 2026-12-23): the centre
// of the sun, without an atmosphere. Below the horizon the NOAA position adds
// refraction, 20.772 arc seconds over the tangent of the depth. The limit of
// 0.006 degrees holds the parallax of the sun, 0.0024 degrees, which the NOAA
// position leaves out. Most rows are near the depths that the writer compares
// with, 10 and 12 degrees.
func TestSunElevationMatchesHorizons(t *testing.T) {
	aviemore, lerwick, stornoway := [2]float64{57.19, -3.83}, [2]float64{60.15, -1.15}, [2]float64{58.21, -6.39}
	for _, tc := range []struct {
		at                  string
		place               [2]float64
		airless, refraction float64
	}{
		{"2031-08-24T20:23:00Z", stornoway, -5.0286, 0.0656},
		{"2028-06-16T02:04:00Z", stornoway, -5.9338, 0.0555},
		{"2027-05-03T03:26:00Z", aviemore, -6.9211, 0.0475},
		{"2030-02-10T17:47:00Z", lerwick, -8.3663, 0.0392},
		{"2030-05-20T00:07:00Z", lerwick, -9.8998, 0.0331},
		{"2029-08-29T20:55:00Z", stornoway, -10.4436, 0.0313},
		{"2031-02-25T06:13:00Z", stornoway, -11.1418, 0.0293},
		{"2028-03-08T19:20:00Z", lerwick, -11.8821, 0.0274},
		{"2028-05-09T22:46:00Z", aviemore, -13.0133, 0.0250},
		{"2028-11-11T17:59:00Z", stornoway, -13.6028, 0.0238},
		{"2026-10-28T18:12:00Z", lerwick, -14.4445, 0.0224},
		{"2026-10-10T04:48:00Z", stornoway, -16.6927, 0.0192},
		{"2031-11-01T18:45:00Z", lerwick, -19.6362, 0.0162},
		{"2027-09-11T22:20:00Z", stornoway, -22.8146, 0.0137},
		{"2031-02-22T03:57:00Z", lerwick, -25.9595, 0.0119},
		{"2031-12-12T20:43:00Z", aviemore, -39.7875, 0.0069},
		{"2026-01-08T23:55:00Z", aviemore, -54.5916, 0.0041},
	} {
		at, err := time.Parse(time.RFC3339, tc.at)
		if err != nil {
			t.Fatal(err)
		}
		got, want := SunElevation(at, tc.place[0], tc.place[1]), tc.airless+tc.refraction
		if off := math.Abs(got - want); off > 0.006 || math.IsNaN(off) {
			t.Errorf("%s at %v: %.4f degrees, want %.4f", tc.at, tc.place, got, want)
		}
	}
}

// An hour at sunrise or sunset must not read as dark. The tangent of a depth
// near zero makes a refraction of many degrees, but in ten seconds the sun moves
// less than one.
func TestSunElevationIsSteadyAtTheHorizon(t *testing.T) {
	for _, date := range []time.Time{
		time.Date(2026, 3, 20, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 6, 21, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC),
	} {
		last := SunElevation(date, 57.19, -3.83)
		for at := date; at.Before(date.AddDate(0, 0, 1)); at = at.Add(10 * time.Second) {
			now := SunElevation(at, 57.19, -3.83)
			if step := math.Abs(now - last); step > 1 || math.IsNaN(step) {
				t.Fatalf("at %s the sun goes from %.2f to %.2f degrees", at, last, now)
			}
			last = now
		}
	}
}

// Invariant: from 08:00 to 16:00 on the London clock, no hour is dark enough to
// list at the outermost sites of the grid. So a forecast that reaches 08:00
// covers the whole night, and from 09:00 "tonight" is the coming evening.
func TestNoHourOfTheDayIsListed(t *testing.T) {
	for date := time.Date(2026, 1, 1, 0, 0, 0, 0, london); date.Year() == 2026; date = date.AddDate(0, 0, 1) {
		for hour := 8; hour <= 16; hour++ {
			at := time.Date(2026, date.Month(), date.Day(), hour, 0, 0, 0, london)
			for _, site := range [][2]float64{
				{60.81, -0.77}, {57.45, -1.81}, {55.48, -2.21}, {54.65, -4.90}, // to the east and the south
				{56.95, -7.53}, {57.60, -7.53}, {58.17, -7.09}, {58.51, -5.07}, {60.13, -2.08}, // to the west
			} {
				if sun := SunElevation(at, site[0], site[1]); sun < TwilightFloor {
					t.Fatalf("at %v the sun is at %.1f degrees at %s", site, sun, at)
				}
			}
		}
	}
}
