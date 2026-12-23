package walks

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/verdict"
)

// foggy is a walk whose hours from base on are good and have this fog, in percent.
func foggy(t *testing.T, duration float64, fog ...float64) (*Dataset, *Walk) {
	t.Helper()
	hours := make([]string, len(fog))
	for o, cover := range fog {
		hours[o] = fmt.Sprintf("[%d,9,0,10,40,%g,null]", base.Add(time.Duration(o)*time.Hour).Unix(), cover)
	}
	ds := mustParse(t, `{"schema_version":2,"fetched_at":"2026-06-15T06:20:00Z","walks":[`+
		fmt.Sprintf(`{"forecast_fetched_at":"2026-06-15T06:20:00Z","id":"w","name":"W","url":"https://www.walkhighlands.co.uk/w.shtml","lat":57,"lon":-4,"distance_km":5,"ascent_m":50,"duration_h":%g,"hours":[%s]}`, duration, strings.Join(hours, ","))+`]}`)
	return ds, &ds.Walks[0]
}

// Fog is worth a wait when the first start meets fog of 50% or more on average, and
// a later one meets at least 20 points less. base is 08:00 BST.
func TestWhenFogIsWorthAWait(t *testing.T) {
	for _, c := range []struct {
		name     string
		duration float64
		fog      []float64
		from     time.Duration // the first start after base that the caller allows
		want     string
	}{
		{"half of the sky on average", 2, []float64{100, 0, 0, 0}, 0, "Prefer 09:00 for less fog over the 2.0 h walk; clearing is not guaranteed."},
		{"just under half", 2, []float64{99, 0, 0, 0}, 0, ""},
		{"20 points less", 1, []float64{70, 50, 70}, 0, "Prefer 09:00"},
		{"19 points less", 1, []float64{70, 51, 70}, 0, ""},
		{"the first of the clearest hours", 1, []float64{100, 50, 0, 0}, 0, "Prefer 10:00"},
		{"the last start of the window", 1, []float64{100, 100, 0}, 0, "Prefer 10:00"},
		{"part of an hour counts as one", 1.5, []float64{100, 100, 0, 100, 0, 0}, 0, "Prefer 12:00"},
		{"a window that opens at half past", 1, []float64{0, 100, 0}, 30 * time.Minute, "Prefer 10:00"},
	} {
		t.Run(c.name, func(t *testing.T) {
			ds, w := foggy(t, c.duration, c.fog...)
			d := ds.DayFor(w, LocalDay(base), base)
			a := w.Assess(d, ds.HourlyUntil)
			if c.from > 0 {
				a = w.AssessWithin(d, ds.HourlyUntil, base.Add(c.from), a.StartBy)
			}
			if !strings.Contains(a.Why, c.want) || strings.Contains(a.Why, "Prefer") != (c.want != "") {
				t.Fatalf("%q, want %q", a.Why, c.want)
			}
		})
	}
}

// A start that meets the wet hour inside the slot is never the better one, whatever
// the fog around that hour does.
func TestNoAdviceToWalkInTheWetHour(t *testing.T) {
	for _, c := range []struct {
		name     string
		duration float64
		wind     float32
		fog      []float64
		wet      int
	}{
		{"each start meets it", 3, 10, []float64{100, 100, 0, 0, 0}, 2},
		{"some starts meet it", 2, 60, []float64{100, 100, 100, 0, 100, 100, 100}, 3},
	} {
		t.Run(c.name, func(t *testing.T) {
			ds, w := foggy(t, c.duration, c.fog...)
			for i := range w.Hours {
				w.Hours[i].WindKmh = c.wind
			}
			w.Hours[c.wet].PrecipMM = 5
			w.good = DefaultTest.filter(w.Hours)
			a := w.Assess(ds.DayFor(w, LocalDay(base), base), ds.HourlyUntil)
			if !strings.HasPrefix(a.Why, "Fits with one wet hour mid-walk") || strings.Contains(a.Why, "Prefer") {
				t.Fatal(a.Why)
			}
		})
	}
}

// The cloud in the reason is the slot's. Other good hours of the day can be worse.
func TestCloudOfTheSlotOnly(t *testing.T) {
	ds := mustParse(t, snapshot(walkJSON("w", 57, -4, 2, 0, 0, 3, 4, 5, 6, 9)))
	w := &ds.Walks[0]
	for i := range w.Hours {
		inSlot := i > 0 && i < 5
		w.Hours[i].FogPct = map[bool]float32{true: 10, false: 90}[inSlot]
		if i == 1 {
			w.Hours[i].LowCloudPct = 30
		}
	}
	w.good = DefaultTest.filter(w.Hours)
	a := w.Assess(ds.DayFor(w, LocalDay(base), base), ds.HourlyUntil)
	if want := " At the start point: low cloud up to 30% (1 of 4 qualifying hours known), fog up to 10%."; !strings.HasSuffix(a.Why, want) {
		t.Fatalf("%q, want the end %q", a.Why, want)
	}
	// A windy hour that starts where a calm slot ends is not in it.
	ds = dayOf(t, 4, "....www")
	w = &ds.Walks[0]
	w.Hours[4].FogPct = 90
	w.good = DefaultTest.filter(w.Hours)
	a = w.Assess(ds.DayFor(w, LocalDay(base), base), ds.HourlyUntil)
	if want := " At the start point: low cloud up to 20%, fog up to 0%."; a.Verdict != verdict.Go || !strings.HasSuffix(a.Why, want) {
		t.Fatalf("%s %q, want the end %q", a.Verdict, a.Why, want)
	}
	// One hour is enough to say something.
	ds, w = foggy(t, 1, 30)
	if a, want := w.Assess(ds.DayFor(w, LocalDay(base), base), ds.HourlyUntil), " At the start point: fog up to 30%."; !strings.HasSuffix(a.Why, want) {
		t.Fatalf("%q, want the end %q", a.Why, want)
	}
	// Without a forecast of cloud there is nothing to say.
	if a := assessDay(t, 2, 0, 1, 2); strings.Contains(a.Why, "start point") {
		t.Fatal(a.Why)
	}
}

// The reason has the weather of the good hours, and names what was bad in the
// one bad hour between them.
func TestTheReasonNamesTheBadHour(t *testing.T) {
	const wind = "wind up to 20 km/h"
	for _, c := range []struct {
		name     string
		duration float64
		weather  string
		verdict  verdict.Verdict
		want     string
	}{
		{"one hour", 1, ".", verdict.Go, "1 good hour 08:00 to 09:00, " + wind + ", dry, rain in 0 of 1 "},
		{"wet", 6, "..r...", verdict.Marginal, "Fits with one wet hour mid-walk: 08:00 to 14:00, " + wind + ", otherwise dry, "},
		{"windy", 6, "..b...", verdict.Marginal, "Fits with one windy hour mid-walk: 08:00 to 14:00, " + wind + ", dry, "},
		{"in the later of two runs", 5, ".bb..r..", verdict.Marginal, "Fits with one wet hour mid-walk: 11:00 to 16:00, "},
		{"in the dark", 11, "........", verdict.Marginal, "Fits only by starting or finishing in the dark: 8 good hours 08:00 to 16:00, " + wind + ", dry, "},
		{"in the dark, wet", 11, "...r.....", verdict.Marginal, "in the dark, with one wet hour mid-walk: 8 good hours 08:00 to 17:00, " + wind + ", otherwise dry, "},
		{"in the dark, windy", 11, "...b.....", verdict.Marginal, "in the dark, with one windy hour mid-walk: 8 good hours 08:00 to 17:00, " + wind + ", dry, "},
	} {
		t.Run(c.name, func(t *testing.T) {
			ds := dayOf(t, c.duration, c.weather)
			w := &ds.Walks[0]
			a := w.Assess(ds.DayFor(w, LocalDay(base), base), ds.HourlyUntil)
			if a.Verdict != c.verdict || !strings.Contains(a.Why, c.want) {
				t.Fatalf("got %+v, want %s: %s", a, c.verdict, c.want)
			}
		})
	}
}

// Rain of 0.1 mm is wet, in the sum of the slot and in its bad hour.
func TestTheLeastRainThatIsWet(t *testing.T) {
	ds, dry := dayOf(t, 4, "....."), 0.0
	w := &ds.Walks[0]
	w.Hours[2].PrecipMM = 0.1
	w.good = DefaultTest.filter(w.Hours)
	for _, c := range []struct {
		lim  Limits
		want string
	}{
		{Limits{}, ", 0.1 mm of rain, rain in 1 of 5 qualifying hours"},
		{Limits{MaxPrecipMM: &dry}, "one wet hour mid-walk: 08:00 to 13:00, wind up to 20 km/h, otherwise dry, rain in 0 of 4 qualifying hours"},
	} {
		if a := w.Assess(ds.DayWithin(w, LocalDay(base), base, c.lim), ds.HourlyUntil); !strings.Contains(a.Why, c.want) {
			t.Errorf("%q, want %q", a.Why, c.want)
		}
	}
}

// The last day of a forecast can have good hours, and no slot yet. Then the reason has
// no weather, because the hours to come can change it.
func TestADayThatTheForecastCutsShort(t *testing.T) {
	ds, w := foggy(t, 3, make([]float64, 47)...)
	want := Assessment{Verdict: verdict.Unknown, Why: "The hourly forecast reaches only Wed 07:20, with no slot long enough before then."}
	d := ds.DayFor(w, LocalDay(base)+2, base.Add(45*time.Hour))
	if a := w.Assess(d, ds.HourlyUntil); a != want || d.GoodHours != 2 {
		t.Fatalf("%d good hours, %+v", d.GoodHours, a)
	}
}

func TestAWalkWithoutAForecast(t *testing.T) {
	ds := mustParse(t, strings.Replace(snapshot(walkJSON("w", 57, -4, 2, 0)), `"forecast_fetched_at":"2026-06-15T06:20:00Z",`, "", 1))
	w := &ds.Walks[0]
	want := Assessment{Verdict: verdict.Unknown, Why: "No successful forecast fetch is recorded for this walk."}
	if a := w.Assess(ds.DayFor(w, LocalDay(base), base), ds.HourlyUntil); a != want {
		t.Fatalf("got %+v", a)
	}
}
