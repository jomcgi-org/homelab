package walks

import (
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/verdict"
)

// A row without one of the fields that an answer needs is left out and counted.
func TestARowNeedsItsFields(t *testing.T) {
	row := walkJSON("a", 57, -4, 3, 0)
	for _, c := range []struct{ field, old, new string }{
		{"id", `"id":"a"`, `"id":""`},
		{"name", `"name":"Walk a"`, `"name":""`},
		{"url", `"url":"https://www.walkhighlands.co.uk/x/a.shtml"`, `"url":""`},
		{"duration", `"duration_h":3`, `"duration_h":-3`},
	} {
		if strings.Count(row, c.old) != 1 {
			t.Fatalf("%s: the row has changed", c.field)
		}
		ds := mustParse(t, snapshot(strings.Replace(row, c.old, c.new, 1), walkJSON("b", 57, -4, 3, 0)))
		if len(ds.Walks) != 1 || ds.Walks[0].ID != "b" || ds.Skipped != 1 {
			t.Errorf("without %s: %d walks, %d skipped", c.field, len(ds.Walks), ds.Skipped)
		}
	}
}

// A value of another type means another schema, so nothing of the snapshot loads.
func TestParseRefusesAnotherType(t *testing.T) {
	row := walkJSON("a", 57, -4, 3, 0)
	if ds, err := Parse([]byte(snapshot(row, strings.Replace(row, `"lat":57`, `"lat":"57"`, 1))), "w1"); err == nil {
		t.Fatalf("a latitude in quotes loads as %+v", ds.Walks)
	}
}

// The writer reads a missing value as calm, dry, 0 degrees and half cloudy. A null in
// the snapshot means the same, and leaves the fog and the low cloud unknown.
func TestNullValuesOfAnHour(t *testing.T) {
	body := fmt.Sprintf(`{"schema_version":2,"walks":[{"id":"w","name":"W","url":"u","lat":57,"lon":-4,"duration_h":1,"hours":[[%d,null,null,null,null,null,null]]}]}`, base.Unix())
	w := &mustParse(t, body).Walks[0]
	if len(w.Hours) != 1 {
		t.Fatalf("%d hours", len(w.Hours))
	}
	if h := w.Hours[0]; h.TempC != 0 || h.PrecipMM != 0 || h.WindKmh != 0 || h.CloudPct != 50 || Known(h.FogPct) || Known(h.LowCloudPct) {
		t.Fatalf("%+v", h)
	}
}

func TestNormalizeKeepsLettersAndDigits(t *testing.T) {
	const plain = "abcdefghijklmnopqrstuvwxyz 0123456789"
	for _, c := range []struct{ in, want string }{
		{plain, plain},
		{strings.ToUpper(plain), plain},
		// The first and the last of the combining accents, and their neighbours.
		{"àbͯc", "abc"},
		{"a˿bͰc", "a b c"},
		// The neighbours of the letters and digits in ASCII.
		{"a`b{c/d:e@f[g", "a b c d e f g"},
	} {
		if got := Normalize(c.in); got != c.want {
			t.Errorf("Normalize(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// 'S Airde Beinn is a hill on Mull. Its first letter is no possessive.
func TestNamesThatStartWithALoneS(t *testing.T) {
	ds := named(t, "'S Àirde Beinn", "Arthur's Seat and Holyrood Park")
	for query, want := range map[string]string{
		"'S Àirde Beinn": "'S Àirde Beinn",
		"airde beinn":    "'S Àirde Beinn",
		"airdee beinn":   "'S Àirde Beinn", // one letter too many
		"Arthurs Seat":   "Arthur's Seat and Holyrood Park",
		"Arthur's Seat":  "Arthur's Seat and Holyrood Park",
		"":               "",
		"the walk":       "", // linking words are not enough
	} {
		var got []string
		for _, h := range ds.Named(Normalize(query)) {
			got = append(got, h.Name)
		}
		if strings.Join(got, "|") != want {
			t.Errorf("%q found %q, want %q", query, got, want)
		}
	}
}

// Each word of a query takes a word of the name for itself, and a longer word chooses
// first. The linking word at the start of a query takes it past the strict rules.
func TestEachWordTakesOneOfTheName(t *testing.T) {
	ds := named(t, "Ben Bealach", "Ben Vane circuit", "Nevis Gorge")
	for query, want := range map[string]string{
		"via be ben":       "Ben Bealach",
		"the ben vane":     "Ben Vane circuit",
		"the ben ben vane": "",
		"nevis gorg":       "Nevis Gorge",
		"nevs gorge":       "Nevis Gorge",
		"nevis nevs":       "",
	} {
		var got []string
		for _, h := range ds.Named(query) {
			got = append(got, h.Name)
		}
		if strings.Join(got, "|") != want {
			t.Errorf("%q found %q, want %q", query, got, want)
		}
	}
	// Two walks can have one name, and the order of the snapshot does not count.
	row := func(id string) string {
		return strings.Replace(walkJSON(id, 57, -4, 3, 0), `"Walk `+id+`"`, `"Ben Vane"`, 1)
	}
	if hits := mustParse(t, snapshot(row("b"), row("c"), row("a"))).Named("ben vane"); len(hits) != 3 || hits[0].ID != "a" || hits[1].ID != "b" {
		t.Errorf("three walks with one name: %+v", hits)
	}
}

// An hour that passes the test fails nothing, and a limit admits its own value.
func TestFailsAgreesWithGood(t *testing.T) {
	for _, c := range []struct {
		rain, wind float32
		good       bool
	}{{2, 80, true}, {2.01, 80, false}, {2, 80.1, false}} {
		if h := (Hour{PrecipMM: c.rain, WindKmh: c.wind, TempC: -40}); DefaultTest.Good(h) != c.good {
			t.Errorf("%g mm and %g km/h by default: good is %v", c.rain, c.wind, !c.good)
		}
	}
	rain, wind, cold := 1.0, 30.0, -2.0
	for _, test := range []Test{DefaultTest, Limits{MaxPrecipMM: &rain, MaxWindKmh: &wind, MinTempC: &cold}.Test()} {
		for _, r := range []float32{0, 1, 1.1, 2, 2.1} {
			for _, w := range []float32{0, 30, 30.1, 80, 80.1} {
				for _, c := range []float32{-2.1, -2, 9} {
					var want []string
					if r > test.MaxPrecipMM {
						want = append(want, "rain")
					}
					if w > test.MaxWindKmh {
						want = append(want, "wind")
					}
					if c < test.MinTempC {
						want = append(want, "cold")
					}
					h := Hour{PrecipMM: r, WindKmh: w, TempC: c}
					if got := test.Fails(h); !slices.Equal(got, want) || test.Good(h) != (want == nil) {
						t.Fatalf("%+v under %+v fails %v, good is %v, want %v", h, test, got, test.Good(h), want)
					}
				}
			}
		}
	}
}

// Only a limit above the default needs the hours that the default turns away.
func TestLimitsThatNeedEveryHour(t *testing.T) {
	for _, c := range []struct {
		rain, wind float64
		want       bool
	}{{0, 0, false}, {2, 80, false}, {2.1, 80, true}, {2, 81, true}} {
		if got := (Limits{MaxPrecipMM: &c.rain, MaxWindKmh: &c.wind}).NeedsComplete(); got != c.want {
			t.Errorf("%g mm and %g km/h: %v, want %v", c.rain, c.wind, got, c.want)
		}
	}
	if (Limits{}).NeedsComplete() {
		t.Error("no limits need every hour")
	}
}

// DayBetween takes each hour that overlaps the time from earliest to finish.
// base is 08:00 BST, and the walk has good hours from 08:00 to 16:00.
func TestDayBetween(t *testing.T) {
	ds := dayOf(t, 1, "........")
	w := &ds.Walks[0]
	at := func(hours float64) time.Time { return base.Add(time.Duration(hours * float64(time.Hour))) }
	for _, c := range []struct {
		name             string
		now              time.Time
		earliest, finish time.Time
		from, until      int // the first and last hour of the slot, after base
	}{
		{"no window", at(-1), time.Time{}, time.Time{}, 0, 8},
		{"on the hour", at(-1), at(2), at(5), 2, 5},
		{"inside an hour", at(-1), at(2.5), at(4.5), 2, 5},
		{"now is later than the window opens", at(2.5), at(1), at(5), 3, 5},
		{"now is before the window", at(1), at(2), at(5), 2, 5},
		{"only a finish", at(-1), time.Time{}, at(3), 0, 3},
		{"only a start", at(-1), at(6), time.Time{}, 6, 8},
		{"past the last good hour", at(-1), at(6), at(12), 6, 8},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := ds.DayBetween(w, LocalDay(base), c.now, Limits{}, c.earliest, c.finish)
			if d.Best == nil || !d.Best.Start.Equal(at(float64(c.from))) || !d.Best.End.Equal(at(float64(c.until))) || d.GoodHours != c.until-c.from {
				t.Fatalf("best %+v, %d good hours", d.Best, d.GoodHours)
			}
		})
	}
	// The window can be too narrow for the walk, and can lie past the forecast.
	long := dayOf(t, 4, "........")
	if d := long.DayBetween(&long.Walks[0], LocalDay(base), at(-1), Limits{}, at(2), at(5)); d.Doable {
		t.Errorf("4 h fit in 3 h: %+v", d)
	}
	end := LocalDay(base) + 2 // the hourly forecast ends at 07:20 BST on this day
	if d := ds.DayBetween(w, end, at(-1), Limits{}, at(50), at(55)); d.Coverage != CoveragePartial || d.GoodHours != 0 || d.Decided {
		t.Errorf("a window past the forecast: %+v", d)
	}
	// Hours past the horizon of the walk can be in the data. They do not count.
	late := dayOf(t, 1, strings.Repeat(".", 60))
	if d := late.DayBetween(&late.Walks[0], end, at(-1), Limits{}, at(50), at(53)); len(late.Walks[0].Hours) < 45 || d.GoodHours != 0 {
		t.Errorf("hours past the forecast: %+v", d)
	}
}

// Under limits, a long walk that its slot holds needs no dark credit, so it does
// not matter that the hours beside the slot are light.
func TestLimitsLeaveAWalkThatFits(t *testing.T) {
	warm := 5.0
	ds := tempWalk(t, 8, temps([2]int{0, 11}, [2]int{3, 9}))
	w := &ds.Walks[0]
	d := ds.DayWithin(w, LocalDay(base), base, Limits{MinTempC: &warm})
	a := w.Assess(d, ds.HourlyUntil)
	if a.Verdict != verdict.Go || d.DarkLateOnly || !strings.HasPrefix(a.Why, fmt.Sprintf("7 good hours %s to %s, ", local(base.Add(3*time.Hour)), local(base.Add(10*time.Hour)))) {
		t.Fatalf("%+v, dark late only %v", a, d.DarkLateOnly)
	}
}

// Only a walk of more than seven hours gets two hours of dark credit.
func TestTheDarkCreditStartsAboveSevenHours(t *testing.T) {
	for duration, want := range map[float64]verdict.Verdict{7: verdict.No, 7.05: verdict.Marginal} {
		// Four good hours are not 80% of either walk, and six are.
		if a := assessDay(t, duration, 0, 1, 2, 3); a.Verdict != want {
			t.Errorf("%g h: %+v, want %s", duration, a, want)
		}
	}
}

// A forecast to 04:00 UK time has no daylight of the day, and one to 23:00 has
// all of it. 15 June 2026 is in summer time, and 15 December is not.
func TestCoverageOfADay(t *testing.T) {
	for _, c := range []struct {
		day         time.Time
		none, whole int // hours after midnight UTC
	}{
		{time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC), 3, 22},
		{time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC), 4, 23},
	} {
		none, whole := c.day.Add(time.Duration(c.none)*time.Hour), c.day.Add(time.Duration(c.whole)*time.Hour)
		for until, want := range map[time.Time]Coverage{
			none: CoverageNone, none.Add(time.Second): CoveragePartial,
			whole.Add(-time.Second): CoveragePartial, whole: CoverageFull,
		} {
			if got := coverageUntil(LocalDay(c.day.Add(12*time.Hour)), until); got != want {
				t.Errorf("until %v: %s, want %s", until, got, want)
			}
		}
	}
}

// The haversine distance on a sphere is the reference, for points as far apart as
// a plan can look.
func TestDistanceToAStart(t *testing.T) {
	r := rand.New(rand.NewPCG(57, 4))
	rad := func(deg float64) float64 { return deg * math.Pi / 180 }
	for range 2000 {
		lat, lon := 54.6+6*r.Float64(), -7.5+6*r.Float64()
		toLat, toLon := lat+1.8*r.Float64()-0.9, lon+3*r.Float64()-1.5
		ds := mustParse(t, snapshot(walkJSON("w", lat, lon, 2, 0)))
		a := math.Pow(math.Sin(rad(toLat-lat)/2), 2) + math.Cos(rad(lat))*math.Cos(rad(toLat))*math.Pow(math.Sin(rad(toLon-lon)/2), 2)
		want := 2 * 6371 * math.Asin(math.Sqrt(a))
		if got := ds.Walks[0].DistanceKm(toLat, toLon); math.Abs(got-want) > 0.01 {
			t.Fatalf("(%f, %f) to (%f, %f): %f km, want %f", lat, lon, toLat, toLon, got, want)
		}
	}
}
