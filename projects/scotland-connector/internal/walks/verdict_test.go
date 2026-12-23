package walks

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/astro"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/verdict"
)

func assessDay(t *testing.T, duration float64, offsets ...int) Assessment {
	t.Helper()
	ds := mustParse(t, snapshot(walkJSON("w", 57, -4, duration, 0, offsets...)))
	w := &ds.Walks[0]
	d := ds.DayFor(w, LocalDay(base), base)
	a := w.Assess(d, ds.HourlyUntil)
	if v := w.Verdict(d); v != a.Verdict {
		t.Errorf("Verdict %s, Assess %s", v, a.Verdict)
	}
	return a
}

func TestVerdicts(t *testing.T) {
	// base is 08:00 BST; the fixture wind is 18 km/h and rain 0.2 mm an hour.
	go4 := assessDay(t, 3, 0, 1, 2, 3)
	if go4.Verdict != verdict.Go || !strings.Contains(go4.Why, "4 good hours 08:00 to 12:00") || !strings.Contains(go4.Why, "0.8 mm of rain") {
		t.Fatalf("go = %+v", go4)
	}
	// A 3 h walk in a 4 h slot ending 12:00 BST: start between 08:00 and 09:00.
	if !go4.StartFrom.Equal(base) || !go4.StartBy.Equal(base.Add(time.Hour)) {
		t.Fatalf("start window %v to %v", go4.StartFrom, go4.StartBy)
	}
	if gap := assessDay(t, 3, 0, 1, 3, 4); gap.Verdict != verdict.Marginal || !strings.Contains(gap.Why, "one wet or windy hour") {
		t.Fatalf("gap = %+v", gap)
	}
	// 9 h needs 7.2 good hours; 6 plus the 2 h shoulder fits, in the dark.
	// It would start before the slot, but the slot starts at the first hour
	// that counts, so it starts then rather than in the past.
	dark := assessDay(t, 9, 0, 1, 2, 3, 4, 5)
	if dark.Verdict != verdict.Marginal || !strings.Contains(dark.Why, "in the dark") || !dark.StartFrom.Equal(base) || !dark.StartBy.Equal(base) {
		t.Fatalf("dark = %+v", dark)
	}
	// 7.5 h needs exactly 6 good hours: six fit in daylight, no dark start.
	if exact := assessDay(t, 7.5, 0, 1, 2, 3, 4, 5); exact.Verdict != verdict.Go {
		t.Fatalf("exact = %+v", exact)
	}
	if short := assessDay(t, 6, 0, 1); short.Verdict != verdict.No || !strings.Contains(short.Why, "longest good spell is 2 h") {
		t.Fatalf("short = %+v", short)
	}
	if none := assessDay(t, 2); none.Verdict != verdict.No || !strings.Contains(none.Why, "No dry, calm daylight hour") {
		t.Fatalf("none = %+v", none)
	}
}

// dayOf is a walk whose hours from base on have this weather: "." good, "f" good
// with the wind at the limit, "d" good with drizzle, "w" good but windy, "r" wet
// and "b" too windy.
func dayOf(t *testing.T, duration float64, weather string) *Dataset {
	t.Helper()
	var hours []string
	for o, c := range weather {
		rain, wind := 0.0, 20
		switch c {
		case 'f':
			wind = windyKmh
		case 'w':
			wind = 60
		case 'd':
			rain = 1
		case 'r':
			rain = 4.7
		case 'b':
			wind = 90
		}
		hours = append(hours, fmt.Sprintf("[%d,9,%g,%d,40,0,20]", base.Add(time.Duration(o)*time.Hour).Unix(), rain, wind))
	}
	return mustParse(t, `{"schema_version":2,"fetched_at":"2026-06-15T06:20:00Z","walks":[`+
		fmt.Sprintf(`{"forecast_fetched_at":"2026-06-15T06:20:00Z","id":"w","name":"W","url":"https://www.walkhighlands.co.uk/w.shtml","lat":57,"lon":-4,"distance_km":20,"ascent_m":900,"duration_h":%g,"hours":[%s]}`, duration, strings.Join(hours, ","))+`]}`)
}

// The longest run can hold a bad hour or a windy one while a shorter run is
// clean. from and by are hours after base, which is 08:00 BST.
func TestACalmSlotComesFirst(t *testing.T) {
	for _, c := range []struct {
		name     string
		duration float64
		weather  string
		want     verdict.Verdict
		from, by float64
		why      string
	}{
		{"clean after the wet hour", 2, "..r...", verdict.Go, 3, 4, "3 good hours 11:00 to 14:00"},
		{"first of two equal ones", 2, "..r..", verdict.Go, 0, 0, "2 good hours 08:00 to 10:00"},
		{"the drier of two equal ones", 2, "ddr..", verdict.Go, 3, 3, "2 good hours 11:00 to 13:00"},
		{"the drier of two equal ones, neither with a bad hour", 2, "ddrr..", verdict.Go, 4, 4, "2 good hours 12:00 to 14:00"},
		{"calm before the wind", 2, "...ww", verdict.Go, 0, 1, "3 good hours 08:00 to 11:00, wind up to 20 km/h"},
		{"wind at the limit", 2, "fffww", verdict.Go, 0, 1, "3 good hours 08:00 to 11:00, wind up to 50 km/h"},
		{"longest of the calm ones", 1, ".r..w...", verdict.Go, 5, 7, "3 good hours 13:00 to 16:00"},
		{"no run holds the walk", 3, "..r..", verdict.Marginal, 0, 2, "Fits with one wet hour mid-walk: 08:00 to 13:00"},
		{"80% of the walk is not all of it", 2.5, "..r..", verdict.Marginal, 0, 2.5, "Fits with one wet hour mid-walk"},
		{"wind in each run", 3, "..w..", verdict.Marginal, 0, 2, "Fits, but windy at the start: 08:00 to 13:00"},
		{"one long clean run", 2, ".....", verdict.Go, 0, 3, "5 good hours 08:00 to 13:00"},
	} {
		t.Run(c.name, func(t *testing.T) {
			ds := dayOf(t, c.duration, c.weather)
			w := &ds.Walks[0]
			d := ds.DayFor(w, LocalDay(base), base)
			a := w.Assess(d, ds.HourlyUntil)
			from, by := base.Add(time.Duration(c.from*float64(time.Hour))), base.Add(time.Duration(c.by*float64(time.Hour)))
			if a.Verdict != c.want || w.Verdict(d) != c.want || !a.StartFrom.Equal(from) || !a.StartBy.Equal(by) || !strings.Contains(a.Why, c.why) {
				t.Fatalf("got %+v, want %s from %v to %v: %s", a, c.want, from, by, c.why)
			}
		})
	}
}

// The 80% rule lets a walk take longer than its slot. The reason names the bad
// hours that it then meets.
func TestBadHoursOutsideTheSlotAreNamed(t *testing.T) {
	for _, c := range []struct {
		name     string
		duration float64
		weather  string
		verdict  verdict.Verdict
		want     string
	}{
		{"before the slot", 5, "r....", verdict.Go, "The 5.0 h walk also meets one bad hour outside the slot (wet, up to 4.7 mm of rain and 20 km/h of wind)."},
		{"both kinds", 10, "br........", verdict.Go, "The 10.0 h walk also meets 2 bad hours outside the slot (windy and wet, up to 4.7 mm of rain and 90 km/h of wind)."},
		{"both kinds in the other order", 10, "rb........", verdict.Go, "2 bad hours outside the slot (wet and windy, up to 4.7 mm of rain and 90 km/h of wind)."},
		{"good hours before the bad ones", 10, "..rr......", verdict.Marginal, "The 10.0 h walk also meets 2 bad hours outside the slot (wet, "},
		{"after a slot that starts the day", 5, "....rr", verdict.Go, "The 5.0 h walk also meets one bad hour outside the slot (wet, "},
		{"in the dark credit", 9, "rr......", verdict.Marginal, "The 9.0 h walk also meets 2 bad hours outside the slot (wet, up to 4.7 mm of rain and 20 km/h of wind)."},
		{"half an hour of it", 4.5, "rr....", verdict.Go, "The 4.5 h walk also meets one bad hour outside the slot (wet, "},
		{"the slot holds the walk", 5, "r.....", verdict.Go, ""},
		{"no forecast before the slot", 5, "....", verdict.Go, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			ds := dayOf(t, c.duration, c.weather)
			w := &ds.Walks[0]
			a := w.Assess(ds.DayFor(w, LocalDay(base), base), ds.HourlyUntil)
			if a.Verdict != c.verdict || !strings.Contains(a.Why, c.want) || strings.Contains(a.Why, "also meets") != (c.want != "") {
				t.Fatalf("got %+v, want %s: %s", a, c.verdict, c.want)
			}
		})
	}
}

// The caller's limits, not the default ones, say which hours are bad.
func TestBadHoursOutsideTheSlotFollowTheLimits(t *testing.T) {
	ds := dayOf(t, 5, "d....")
	w, dry := &ds.Walks[0], 0.0
	a := w.Assess(ds.DayWithin(w, LocalDay(base), base, Limits{MaxPrecipMM: &dry}), ds.HourlyUntil)
	if want := "one bad hour outside the slot (wet, up to 1.0 mm of rain and 20 km/h of wind)."; !strings.Contains(a.Why, want) {
		t.Fatalf("got %+v, want %s", a, want)
	}
}

// Each start of a random day against the slot that the day gets.
func TestTheSlotAgainstEachStart(t *testing.T) {
	random := rand.New(rand.NewPCG(20, 26))
	const quarter = 15 * time.Minute
	calmDays, namedDays := 0, 0
	for range 4000 {
		weather := make([]byte, 1+random.IntN(13))
		for i := range weather {
			weather[i] = "...dwrb"[random.IntN(7)]
		}
		took := time.Duration(1+random.IntN(40)) * quarter
		ds := dayOf(t, took.Hours(), string(weather))
		w := &ds.Walks[0]
		now := base.Add(time.Duration(random.IntN(3)) * time.Hour)
		d := ds.DayFor(w, LocalDay(base), now)
		a := w.Assess(d, ds.HourlyUntil)

		// met is the weather of the hours that a walk from start is out in.
		met := func(start time.Time) (out []byte) {
			for at := start.Truncate(time.Hour); at.Before(start.Add(took)); at = at.Add(time.Hour) {
				if o := int(at.Sub(base) / time.Hour); o < len(weather) {
					out = append(out, weather[o])
				} else {
					out = append(out, '?')
				}
			}
			return out
		}
		calm := func(start time.Time) bool { return strings.Trim(string(met(start)), ".d") == "" }

		longest := d
		n, s, e := longestRun(d.Hours)
		longest.Best, longest.Doable = w.run(d.Hours, n, s, e)
		longest = w.assessSpell(longest)
		want := w.Verdict(longest)
		most, least := 0, 0 // the hours of the longest calm run, and the driest of that length
		for at, run, rain := now, 0, 0; at.Before(base.Add(14 * time.Hour)); at = at.Add(time.Hour) {
			if calm(at) {
				want = verdict.Go
			}
			switch met(at)[0] {
			case 'd':
				rain++
				run++
			case '.':
				run++
			default:
				run, rain = 0, 0
			}
			if run > most || run == most && rain < least {
				most, least = run, rain
			}
		}
		context := fmt.Sprintf("%v walk, %q, from %v: %+v", took, weather, now.Sub(base), a)
		if a.Verdict != want || w.Verdict(d) != want {
			t.Fatalf("want %s: %s", want, context)
		}
		if float64(most) >= took.Hours() {
			calmDays++
			if d.Best.GoodHours != most || d.Best.TotalPrecipMM != float32(least) {
				t.Fatalf("slot of %d h with %g mm, want the longest calm run, %d h with %d mm: %s", d.Best.GoodHours, d.Best.TotalPrecipMM, most, least, context)
			}
			for start := a.StartFrom; !start.After(a.StartBy); start = start.Add(quarter) {
				if !calm(start) {
					t.Fatalf("a start at %v meets %q: %s", start, met(start), context)
				}
			}
		} else if n > 0 && *d.Best != *longest.Best {
			t.Fatalf("slot %+v, want the longest run %+v: %s", d.Best, longest.Best, context)
		}
		if a.StartFrom.IsZero() {
			continue
		}
		bad := 0
		for i, hour := range met(a.StartFrom) {
			at := a.StartFrom.Truncate(time.Hour).Add(time.Duration(i) * time.Hour)
			if (hour == 'r' || hour == 'b') && (at.Before(d.Best.Start) || !at.Before(d.Best.End)) {
				bad++
			}
		}
		if bad > 0 {
			namedDays++
		}
		named := map[int]string{0: "", 1: "one bad hour outside the slot"}[bad]
		if bad > 1 {
			named = fmt.Sprintf("%d bad hours outside the slot", bad)
		}
		if !strings.Contains(a.Why, named) || strings.Contains(a.Why, "outside the slot") != (bad > 0) {
			t.Fatalf("%d bad hours outside the slot: %s", bad, context)
		}
	}
	if calmDays < 500 || namedDays < 100 {
		t.Fatalf("%d calm days and %d with a bad hour outside the slot are too few", calmDays, namedDays)
	}
}

// In November an 8 h slot can fill the day. The 80% rule tolerates hours of
// poor weather, and a 9 or 10 h walk it fits is marginal because it needs the
// dark (An Teallach and Ben Nevis on
// 2026-11-02 were go with a start before sunrise), while a 7 h walk in a
// morning slot fits in daylight by starting at sunrise.
func TestWinterDaylightBoundsTheTolerance(t *testing.T) {
	day := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	lat, lon := 57.8, -5.25
	assess := func(duration float64, from, to int) Assessment {
		t.Helper()
		var hours []string
		for h := from; h < to; h++ {
			hours = append(hours, fmt.Sprintf("[%d,6,0,10,40]", day.Add(time.Duration(h)*time.Hour).Unix()))
		}
		ds := mustParse(t, fmt.Sprintf(`{"schema_version":1,"generated_at":"2026-11-01T06:30:00+00:00","fetched_at":"2026-11-01T06:20:00+00:00","walks":[{"forecast_fetched_at":"2026-11-01T06:20:00Z","id":"w","name":"W","url":"https://www.walkhighlands.co.uk/w.shtml","lat":%g,"lon":%g,"distance_km":20,"ascent_m":1400,"duration_h":%g,"hours":[%s]}]}`,
			lat, lon, duration, strings.Join(hours, ",")))
		w := &ds.Walks[0]
		d := ds.DayFor(w, LocalDay(day), now)
		a := w.Assess(d, ds.HourlyUntil)
		if v := w.Verdict(d); v != a.Verdict {
			t.Errorf("%g h: Verdict %s, Assess %s", duration, v, a.Verdict)
		}
		return a
	}
	rise, set, ok := astro.SunTimes(day, lat, lon)
	if !ok {
		t.Fatal("no sunrise")
	}
	// Good 08:00 to 16:00Z: about 8 h 55 min of daylight in all.
	for _, h := range []float64{9, 10} {
		a := assess(h, 8, 16)
		if a.Verdict != verdict.Marginal || !strings.Contains(a.Why, "in the dark") || !a.StartFrom.Before(rise) {
			t.Errorf("%g h in a full winter day = %+v", h, a)
		}
	}
	// Good 08:00 to 14:00Z: the hour beyond the slot fits after it.
	a := assess(7, 8, 14)
	start := rise.Truncate(time.Minute).Add(time.Minute)
	if a.Verdict != verdict.Go || !a.StartFrom.Equal(start) || !a.StartBy.Equal(start) || a.StartFrom.Add(7*time.Hour).After(set) {
		t.Errorf("7 h in a morning slot = %+v, want go starting %v", a, start)
	}
	// Inside its slot nothing changes: start between 08:00 and 10:00Z.
	if a := assess(6, 8, 16); a.Verdict != verdict.Go || !a.StartFrom.Equal(day.Add(8*time.Hour)) || !a.StartBy.Equal(day.Add(10*time.Hour)) {
		t.Errorf("6 h in an 8 h slot = %+v", a)
	}
}

// A walk that needs the dark can also hold its slot's one bad hour, and the
// why names both: 55N 3W on 2026-10-20 has ten complete daylight hours, and
// a 10.5 h walk fits nine good ones around a gap at 12:00Z.
func TestDarkWhyKeepsTheBadHour(t *testing.T) {
	day := time.Date(2026, 10, 20, 0, 0, 0, 0, time.UTC)
	var hours []string
	for h := 7; h < 17; h++ {
		if h != 12 {
			hours = append(hours, fmt.Sprintf("[%d,9,0,10,40]", day.Add(time.Duration(h)*time.Hour).Unix()))
		}
	}
	ds := mustParse(t, `{"schema_version":1,"generated_at":"2026-10-19T06:30:00+00:00","fetched_at":"2026-10-19T06:20:00+00:00","walks":[{"forecast_fetched_at":"2026-10-19T06:20:00Z","id":"w","name":"W","url":"https://www.walkhighlands.co.uk/w.shtml","lat":55,"lon":-3,"distance_km":30,"ascent_m":1500,"duration_h":10.5,"hours":[`+strings.Join(hours, ",")+`]}]}`)
	w := &ds.Walks[0]
	a := w.Assess(ds.DayFor(w, LocalDay(day), day.Add(-12*time.Hour)), ds.HourlyUntil)
	if a.Verdict != verdict.Marginal || !strings.Contains(a.Why, "in the dark, with one wet or windy hour mid-walk: 9 good hours 08:00 to 18:00") {
		t.Fatalf("dark with a gap = %+v", a)
	}
}

func TestUnknownBeyondTheForecast(t *testing.T) {
	ds := mustParse(t, snapshot(walkJSON("w", 57, -4, 3, 0, 0, 1)))
	// The horizon is 06:20Z on the 17th: the 18th has no forecast.
	w := &ds.Walks[0]
	a := w.Assess(ds.DayFor(w, LocalDay(base)+3, base), ds.HourlyUntil)
	if a.Verdict != verdict.Unknown || !strings.Contains(a.Why, "Beyond the hourly forecast, which reaches Wed 07:20") {
		t.Fatalf("unknown = %+v", a)
	}
}

// Later in the day only the hours not yet begun count, and the start window
// never lies in the past.
func TestAssessLaterToday(t *testing.T) {
	// Good 08:00 to 14:00 BST (offsets 0 to 5) for a 3 h walk.
	ds := mustParse(t, snapshot(walkJSON("w", 57, -4, 3, 0, 0, 1, 2, 3, 4, 5)))
	w := &ds.Walks[0]
	today := LocalDay(base)
	// At 12:55 BST only 13:00 to 14:00 is left: 1 h, short of the 2.4 h needed.
	late := base.Add(4*time.Hour + 55*time.Minute)
	if a := w.Assess(ds.DayFor(w, today, late), ds.HourlyUntil); a.Verdict != verdict.No || !strings.Contains(a.Why, "left today is 1 h") {
		t.Fatalf("late = %+v", a)
	}
	// At 09:10 BST, 10:00 to 14:00 is left: go, starting no earlier than 10:00.
	mid := base.Add(time.Hour + 10*time.Minute)
	a := w.Assess(ds.DayFor(w, today, mid), ds.HourlyUntil)
	if a.Verdict != verdict.Go || !a.StartFrom.Equal(base.Add(2*time.Hour)) || !a.StartBy.Equal(base.Add(3*time.Hour)) {
		t.Fatalf("mid = %+v", a)
	}
	// A long walk that would start before the slot starts at the next top
	// of the hour instead, the same answer all hour.
	long := mustParse(t, snapshot(walkJSON("l", 57, -4, 9, 0, 2, 3, 4, 5, 6, 7)))
	lw := &long.Walks[0]
	a = lw.Assess(long.DayFor(lw, today, mid), long.HourlyUntil)
	if a.Verdict != verdict.Marginal || !a.StartFrom.Equal(base.Add(2*time.Hour)) || a.StartBy.Before(a.StartFrom) {
		t.Fatalf("long = %+v", a)
	}
	if b := lw.Assess(long.DayFor(lw, today, mid.Add(40*time.Minute)), long.HourlyUntil); b != a {
		t.Fatalf("answers within the hour differ: %+v %+v", a, b)
	}
	// After the last good hour, the why says none is left today.
	if a := w.Assess(ds.DayFor(w, today, base.Add(7*time.Hour)), ds.HourlyUntil); a.Verdict != verdict.No || !strings.Contains(a.Why, "left today") {
		t.Fatalf("evening = %+v", a)
	}
}

// Limits narrow the good hours and say so in the why; without them the
// snapshot's own test stands.
func TestLimitsNarrowTheGoodHours(t *testing.T) {
	// The fixture hour has 0.2 mm of rain, 18 km/h of wind and 9.5 C.
	ds := mustParse(t, snapshot(walkJSON("w", 57, -4, 3, 0, 0, 1, 2, 3)))
	w := &ds.Walks[0]
	day := LocalDay(base)
	f := func(v float64) *float64 { return &v }
	if a := w.Assess(ds.DayWithin(w, day, base, Limits{MaxPrecipMM: f(0.2), MaxWindKmh: f(18), MinTempC: f(9.5)}), ds.HourlyUntil); a.Verdict != verdict.Go {
		t.Fatalf("at the limits = %+v", a)
	}
	for name, lim := range map[string]Limits{
		"dry":  {MaxPrecipMM: f(0)},
		"calm": {MaxWindKmh: f(15)},
		"mild": {MinTempC: f(10)},
	} {
		d := ds.DayWithin(w, day, base, lim)
		a := w.Assess(d, ds.HourlyUntil)
		if a.Verdict != verdict.No || d.GoodHours != 0 || a.Why != "No daylight hour within the limits at the start." {
			t.Errorf("%s = %+v", name, a)
		}
	}
	if d := ds.DayWithin(w, day, base, Limits{}); d.Limited || d.GoodHours != 4 {
		t.Fatalf("no limits = %+v", d)
	}
}

// tempWalk is a dry, calm walk whose hours (offsets from base, 07:00Z on
// 15 June, when sunrise is 03:21Z and sunset 21:12Z) carry the given
// temperatures.
func tempWalk(t *testing.T, duration float64, temps map[int]float64) *Dataset {
	t.Helper()
	var hours []string
	for o := -6; o < 18; o++ {
		if c, ok := temps[o]; ok {
			hours = append(hours, fmt.Sprintf("[%d,%g,0,10,20]", base.Add(time.Duration(o)*time.Hour).Unix(), c))
		}
	}
	return mustParse(t, snapshot(fmt.Sprintf(`{"forecast_fetched_at":"2026-06-15T06:20:00Z","id":"w","name":"W","url":"https://www.walkhighlands.co.uk/w.shtml","lat":57,"lon":-4,"distance_km":20,"ascent_m":900,"duration_h":%g,"hours":[%s]}`, duration, strings.Join(hours, ","))))
}

func temps(cold, warm [2]int) map[int]float64 {
	m := map[int]float64{}
	for o := cold[0]; o <= cold[1]; o++ {
		m[o] = 4
	}
	for o := warm[0]; o <= warm[1]; o++ {
		m[o] = 10
	}
	return m
}

// Under limits a long walk's dark credit counts only where the slot meets
// real darkness: the hours beside it are often daylight the person ruled
// out.
func TestLimitsAndTheDarkShoulder(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	warm := Limits{MinTempC: f(5)}
	day := LocalDay(base)
	assess := func(ds *Dataset, now time.Time, lim Limits) Assessment {
		w := &ds.Walks[0]
		return w.Assess(ds.DayWithin(w, day, now, lim), ds.HourlyUntil)
	}
	// An 8 h walk (6.4 h needed) with 5 warm hours between cold daylight:
	// the 2 h credit would cover it, but neither edge is dark.
	ds := tempWalk(t, 8, temps([2]int{0, 11}, [2]int{4, 8}))
	if a := assess(ds, base, warm); a.Verdict != verdict.No || !strings.Contains(a.Why, "within the limits is 5 h") {
		t.Fatalf("both edges daylight = %+v", a)
	}
	if a := assess(ds, base, Limits{}); a.Verdict != verdict.Go {
		t.Fatalf("no limits = %+v", a)
	}
	// An hour that failed the defaults at the edge is no darker: cold from
	// 07:00Z, nothing at 10:00Z, warm 11:00Z to 15:00Z, cold after.
	gap := temps([2]int{0, 11}, [2]int{4, 8})
	delete(gap, 3)
	if a := assess(tempWalk(t, 8, gap), base, warm); a.Verdict != verdict.No {
		t.Fatalf("missing edge hour = %+v", a)
	}
	// The slot runs to 21:00Z, the last full daylight hour: credit is spent after it, so
	// the walk starts with the slot.
	ds = tempWalk(t, 8, temps([2]int{6, 8}, [2]int{9, 14}))
	slotStart := base.Add(9 * time.Hour)
	if a := assess(ds, base, warm); a.Verdict != verdict.Marginal || !strings.Contains(a.Why, "in the dark") || !a.StartFrom.Equal(slotStart) || !a.StartBy.Equal(slotStart) {
		t.Fatalf("dark after = %+v", a)
	}
	// The slot starts at 04:00Z, just after sunrise: the walk starts early,
	// in the dark.
	ds = tempWalk(t, 8, temps([2]int{2, 5}, [2]int{-3, 1}))
	early := base.Add(-5 * time.Hour)
	if a := assess(ds, early, warm); a.Verdict != verdict.Marginal || !a.StartFrom.Before(base.Add(-3*time.Hour)) {
		t.Fatalf("dark before = %+v", a)
	}
	// Later today the hour before the slot is daylight under way, not dark:
	// at 11:30Z with warm hours to 16:00Z and cold after, it does not fit.
	ds = tempWalk(t, 8, temps([2]int{10, 11}, [2]int{0, 9}))
	if a := assess(ds, base.Add(4*time.Hour+30*time.Minute), warm); a.Verdict != verdict.No {
		t.Fatalf("today at the cutoff = %+v", a)
	}
	// A walk of 7 h or less has no dark credit; its 80% rule starts it
	// before the slot as without limits.
	ds = tempWalk(t, 5, temps([2]int{0, 0}, [2]int{1, 4}))
	if a := assess(ds, base, warm); a.Verdict != verdict.Go || !a.StartFrom.Equal(base) {
		t.Fatalf("short walk = %+v", a)
	}
	// Just after dawn today the early dark is past: at 03:40Z, warm 04:00Z
	// to 08:00Z and cold after, the credit has nowhere to go.
	ds = tempWalk(t, 8, temps([2]int{2, 5}, [2]int{-3, 1}))
	if a := assess(ds, base.Add(-3*time.Hour-20*time.Minute), warm); a.Verdict != verdict.No {
		t.Fatalf("after dawn = %+v", a)
	}
	// Limits that turn no hour away change nothing, even where the stricter
	// rule would: good hours 06:00Z, 08:00Z to 12:00Z and 14:00Z.
	ds = tempWalk(t, 8, map[int]float64{-1: 10, 1: 10, 2: 10, 3: 10, 4: 10, 5: 10, 7: 10})
	none := assess(ds, base.Add(-2*time.Hour), Limits{})
	for _, lim := range []Limits{{MaxWindKmh: f(80)}, {MaxPrecipMM: f(2)}, {MinTempC: f(-30)}} {
		if a := assess(ds, base.Add(-2*time.Hour), lim); a != none {
			t.Errorf("default-valued %+v: %+v, want %+v", lim, a, none)
		}
	}
	if none.Verdict != verdict.Marginal {
		t.Fatalf("no limits = %+v", none)
	}
	// A cold hour mid-walk is the slot's one bad hour, and the why says so.
	ds = tempWalk(t, 3, map[int]float64{0: 10, 1: 10, 2: 3, 3: 10})
	if a := assess(ds, base, warm); a.Verdict != verdict.Marginal || !strings.Contains(a.Why, "one cold hour") {
		t.Fatalf("cold gap = %+v", a)
	}
}

// A bad hour turned away for wind but wet too keeps "otherwise dry".
func TestOtherwiseDryWhateverTheGapFailed(t *testing.T) {
	// Good hours dry and calm (10 km/h); 09:00Z is windy (40 km/h) and wet.
	var hours []string
	for o := 0; o < 5; o++ {
		wind, rain := 10, 0.0
		if o == 2 {
			wind, rain = 40, 1.8
		}
		hours = append(hours, fmt.Sprintf("[%d,9.5,%g,%d,40]", base.Add(time.Duration(o)*time.Hour).Unix(), rain, wind))
	}
	ds := mustParse(t, snapshot(`{"forecast_fetched_at":"2026-06-15T06:20:00Z","id":"w","name":"W","url":"https://www.walkhighlands.co.uk/w.shtml","lat":57,"lon":-4,"distance_km":9,"ascent_m":300,"duration_h":4,"hours":[`+strings.Join(hours, ",")+`]}`))
	w := &ds.Walks[0]
	f := func(v float64) *float64 { return &v }
	a := w.Assess(ds.DayWithin(w, LocalDay(base), base, Limits{MaxWindKmh: f(30)}), ds.HourlyUntil)
	if a.Verdict != verdict.Marginal || !strings.Contains(a.Why, "one windy hour") || !strings.Contains(a.Why, "otherwise dry") {
		t.Fatalf("assess = %+v", a)
	}
}

// Synthetic weather sequences, not a reproduction of an unspecified Sunday.
func TestRainFrequencyAdvice(t *testing.T) {
	for _, tc := range []struct {
		name      string
		rain      []float32
		limit     float64
		wet, good int
	}{
		{"dry", []float32{0, 0, 0, 0}, 2, 0, 4},
		{"all wet", []float32{2, 2, 2, 2}, 2, 4, 4},
		{"mixed and threshold", []float32{0, 0.099, 0.1, 0.2}, 2, 2, 4},
		{"custom boundary", []float32{0, 0.1, 0.2, 0.1}, 0.1, 2, 3},
		{"looser boundary", []float32{3, 3, 3, 3}, 3, 4, 4},
		{"tolerated wet gap", []float32{0, 0, 3, 0}, 2, 0, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ds := mustParse(t, snapshot(walkJSON("w", 57, -4, 3, 0, 0, 1, 2, 3)))
			w := &ds.Walks[0]
			for i := range w.Hours {
				w.Hours[i].PrecipMM = tc.rain[i]
			}
			w.good = DefaultTest.filter(w.Hours)
			d := ds.DayWithin(w, LocalDay(base), base, Limits{MaxPrecipMM: &tc.limit})
			a := w.Assess(d, ds.HourlyUntil)
			want := fmt.Sprintf("rain in %d of %d qualifying hours", tc.wet, tc.good)
			if !strings.Contains(a.Why, want) {
				t.Fatalf("want %q: %+v", want, a)
			}
		})
	}
}

func TestCloudAdviceFeasibleClearing(t *testing.T) {
	for _, tc := range []struct {
		name         string
		duration     float64
		unknown, gap bool
		now          time.Time
		prefer       bool
	}{
		{"clearer later", 2, false, false, base, true},
		{"too long to wait", 6, false, false, base, false},
		{"unknown is not clear", 2, true, false, base, false},
		{"gap not a full clear walk", 2, false, true, base, false},
		{"already cleared", 2, false, false, base.Add(3 * time.Hour), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ds := mustParse(t, snapshot(walkJSON("w", 57, -4, tc.duration, 0, 0, 1, 2, 3, 4, 5)))
			w := &ds.Walks[0]
			for i := range w.Hours {
				w.Hours[i].LowCloudPct = 90
				w.Hours[i].FogPct = 60
				if i >= 3 {
					w.Hours[i].LowCloudPct = 10
					w.Hours[i].FogPct = 0
				}
				if tc.unknown {
					w.Hours[i].FogPct = nan
				}
				if tc.gap && i == 3 {
					w.Hours[i].LowCloudPct = 90
					w.Hours[i].FogPct = 60
				}
				if tc.gap && i == 4 {
					w.Hours[i].PrecipMM = 3
				}
			}
			w.good = DefaultTest.filter(w.Hours)
			d := ds.DayFor(w, LocalDay(base), tc.now)
			a := w.Assess(d, ds.HourlyUntil)
			if strings.Contains(a.Why, "Prefer ") != tc.prefer || strings.Contains(a.Why, "cloud base") {
				t.Fatalf("%+v", a)
			}
			if tc.prefer && !strings.Contains(a.Why, "Prefer 11:00") {
				t.Fatal(a.Why)
			}
			if tc.prefer {
				bounded := w.AssessWithin(d, ds.HourlyUntil, a.StartFrom, a.StartFrom)
				if strings.Contains(bounded.Why, "Prefer ") {
					t.Fatal(bounded.Why)
				}
			}
			if tc.unknown && strings.Contains(a.Why, "fog up to") {
				t.Fatal(a.Why)
			}
		})
	}
	// Legacy missing values must not become clear skies.
	a := assessDay(t, 2, 0, 1, 2)
	if strings.Contains(a.Why, "low cloud") || strings.Contains(a.Why, "fog") {
		t.Fatal(a.Why)
	}
}

// Synthetic route profiles: ascent is not summit elevation. Low cloud alone
// must not delay a low-relief walk; local fog can justify waiting there.
func TestCloudTimingRouteProfile(t *testing.T) {
	for _, tc := range []struct {
		name            string
		ascent          int
		length          float64
		fog, unknownLow bool
		want            bool
		reason          string
	}{
		{"urban cloud only", 50, 4, false, false, false, ""},
		{"urban fog", 50, 4, true, false, true, "less fog"},
		{"urban fog unknown cloud", 50, 4, true, true, true, "less fog"},
		{"substantial climb", 990, 12, false, false, true, "less low cloud/fog"},
		{"ascent boundary", 500, 12.5, false, false, true, "less low cloud/fog"},
		{"below ascent boundary", 499, 12, false, false, false, ""},
		{"rolling long route", 600, 20, false, false, false, ""},
		{"unknown length", 600, 0, false, false, false, ""},
		{"hill unknown cloud", 990, 12, true, true, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ds := mustParse(t, snapshot(walkJSON("w", 57, -4, 2, 0, 0, 1, 2, 3, 4, 5)))
			w := &ds.Walks[0]
			w.AscentM = tc.ascent
			w.LengthKm = tc.length
			for i := range w.Hours {
				cover := float32(90)
				if i >= 3 {
					cover = 10
				}
				w.Hours[i].LowCloudPct = cover
				w.Hours[i].FogPct = 0
				if tc.fog {
					w.Hours[i].FogPct = cover
				}
				if tc.unknownLow {
					w.Hours[i].LowCloudPct = nan
				}
			}
			w.good = DefaultTest.filter(w.Hours)
			a := w.Assess(ds.DayFor(w, LocalDay(base), base), ds.HourlyUntil)
			if strings.Contains(a.Why, "Prefer ") != tc.want || tc.want && !strings.Contains(a.Why, tc.reason) {
				t.Fatal(a.Why)
			}
			if a.Verdict != verdict.Go {
				t.Fatal(a)
			}
			if strings.Contains(a.Why, "known)") || len(a.Why) > 340 {
				t.Fatalf("verbose (%d): %s", len(a.Why), a.Why)
			}
		})
	}
}

func TestCloudKnownCountsOnlyForPartialCoverage(t *testing.T) {
	ds := mustParse(t, snapshot(walkJSON("w", 57, -4, 2, 0, 0, 1, 2, 3)))
	w := &ds.Walks[0]
	for i := range w.Hours {
		w.Hours[i].LowCloudPct = 80
		w.Hours[i].FogPct = nan
	}
	w.Hours[0].LowCloudPct = nan
	w.good = DefaultTest.filter(w.Hours)
	a := w.Assess(ds.DayFor(w, LocalDay(base), base), ds.HourlyUntil)
	if !strings.Contains(a.Why, "low cloud up to 80% (3 of 4 qualifying hours known)") || strings.Contains(a.Why, "fog up to") {
		t.Fatal(a.Why)
	}
}
