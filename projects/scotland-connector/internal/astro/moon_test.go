package astro

import (
	"math"
	"testing"
	"time"
)

var places = map[string][2]float64{
	"aviemore": {57.19, -3.83}, "lerwick": {60.15, -1.15}, "stornoway": {58.21, -6.39},
}

// TestPositionsMatchHorizons bounds the largest and the root mean square error
// of each series. The second bound also fails on a term with a wrong sign that
// is too small to pass the first one.
func TestPositionsMatchHorizons(t *testing.T) {
	type errors struct{ max, squares float64 }
	var moon, sun, lit, phase errors
	add := func(e *errors, d float64) {
		e.max, e.squares = math.Max(e.max, math.Abs(d)), e.squares+d*d
	}
	for _, r := range horizons {
		at, err := time.Parse("2006-01-02T15:04Z", r.at)
		if err != nil {
			t.Fatal(err)
		}
		p, ok := places[r.place]
		if !ok {
			t.Fatalf("no place %q", r.place)
		}
		add(&moon, MoonAltitude(at, p[0], p[1])-r.moon)
		add(&sun, SunElevation(at, p[0], p[1])-r.sun)
		add(&lit, MoonIllumination(at)-r.lit)
		add(&phase, math.Remainder(MoonAt(at).Phase()-r.phase, 1))
	}
	for _, c := range []struct {
		name     string
		got      errors
		max, rms float64
	}{
		{"moon altitude in degrees", moon, 0.32, 0.075},
		{"sun altitude in degrees", sun, 0.02, 0.006},
		{"lit fraction", lit, 0.002, 0.0007},
		{"cycle fraction", phase, 0.0012, 0.0005},
	} {
		// The bounds are negated, so that NaN fails them.
		if rms := math.Sqrt(c.got.squares / float64(len(horizons))); !(c.got.max <= c.max) || !(rms <= c.rms) {
			t.Errorf("%s: largest error %.5f, want at most %g; root mean square %.5f, want at most %g", c.name, c.got.max, c.max, rms, c.rms)
		}
	}
}

func TestMoonAltitudeWithoutIlluminationMatchesFullPath(t *testing.T) {
	for _, r := range horizons {
		at, _ := time.Parse("2006-01-02T15:04Z", r.at)
		p := places[r.place]
		if got, want := MoonAltitude(at, p[0], p[1]), MoonAt(at).Altitude(p[0], p[1]); got != want {
			t.Fatalf("optimized altitude %g != full path %g", got, want)
		}
	}
}

// TestGalacticCentreAltitude starts from the sidereal time that Meeus works out
// in example 12.a: 13h 10m 46.3668s at Greenwich, at midnight UT on 10 April
// 1987.
func TestGalacticCentreAltitude(t *testing.T) {
	midnight := time.Date(1987, 4, 10, 0, 0, 0, 0, time.UTC)
	const meridian = 266.25 - (13+10/60.+46.3668/3600)*15 // where the centre culminates
	for _, r := range []struct {
		name          string
		lat, lon, alt float64
	}{
		{"highest in Galloway", 54.95, meridian, 90 - 29 - 54.95},
		{"highest in Shetland", 60.15, meridian, 90 - 29 - 60.15},
		{"overhead", -29, meridian, 90},
		{"lowest", 57, meridian + 180, 57 - 29 - 90},
		{"six hours west", 57, meridian + 90, math.Asin(math.Sin(57*rad)*math.Sin(-29*rad)) / rad},
		{"six hours east", 57, meridian - 90, math.Asin(math.Sin(57*rad)*math.Sin(-29*rad)) / rad},
		{"on the equator", 0, meridian + 60, math.Asin(math.Cos(29*rad)/2) / rad},
	} {
		if got := GalacticCentreAltitude(midnight, r.lat, r.lon); !(math.Abs(got-r.alt) < 0.001) {
			t.Errorf("%s: altitude %.4f, want %.4f", r.name, got, r.alt)
		}
	}
}
