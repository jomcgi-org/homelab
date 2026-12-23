package walks

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/astro"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/verdict"
)

// base is 08:00 BST on 15 June 2026, the hikes router tests' UNIT_BASE day.
var base = time.Date(2026, 6, 15, 7, 0, 0, 0, time.UTC)

func hoursAt(offsets ...int) []Hour {
	out := make([]Hour, len(offsets))
	for i, o := range offsets {
		at := base.Add(time.Duration(o) * time.Hour)
		out[i] = Hour{Unix: at.Unix(), Day: LocalDay(at)}
	}
	return out
}

// The same cases as TestLongestGoodRun in projects/monolith/hikes/router_test.py (tag hub-final).
func TestLongestRunMatchesHikes(t *testing.T) {
	for _, c := range []struct {
		offsets []int
		want    int
		start   int
		end     int
	}{
		{nil, 0, 0, 0},
		{[]int{0}, 1, 0, 0},
		{[]int{0, 1, 2, 3}, 4, 0, 3},
		{[]int{0, 1, 3, 4}, 4, 0, 3},
		{[]int{0, 2, 4}, 2, 0, 1},
		{[]int{0, 1, 4, 5}, 2, 0, 1},
		{[]int{0, 1, 3, 4, 7, 8}, 4, 0, 3},
		{[]int{0, 2, 3, 5, 6, 7}, 5, 1, 5},
		{[]int{0, 2, 3, 5, 6, 8, 9, 10}, 5, 3, 7},
		{[]int{0, 2, 5, 6, 8, 9, 10}, 5, 2, 6},
		{[]int{0, 1, 2, 4, 5, 7}, 5, 0, 4},
		{[]int{0, 2, 3, 5, 6}, 4, 1, 4},
		{[]int{0, 1, 3, 4, 6, 7}, 4, 0, 3},
	} {
		if got, s, e := longestRun(hoursAt(c.offsets...)); got != c.want || s != c.start || e != c.end {
			t.Errorf("longestRun(%v) = (%d, %d, %d), want (%d, %d, %d)", c.offsets, got, s, e, c.want, c.start, c.end)
		}
	}
}

// The same cases as TestDoableDays in projects/monolith/hikes/router_test.py (tag hub-final).
func TestDoableMatchesHikes(t *testing.T) {
	for _, c := range []struct {
		offsets  []int
		duration float64
		want     bool
	}{
		{[]int{0, 1, 2, 3, 4}, 5.5, true},
		{[]int{0, 1, 2, 3}, 5.5, false},
		{[]int{0, 1, 2, 3}, 5.0, true},
		{[]int{0, 2, 3, 5, 6, 7}, 5.0, true},
		{[]int{0, 1, 2, 4, 5}, 5.5, true},
		{[]int{0, 1, 2, 3, 4, 5}, 10.0, true},
		{[]int{0, 1, 2, 3, 4}, 10.0, false},
		{[]int{0, 1, 2, 3, 4}, 7.0, false},
		{nil, 3.0, false},
	} {
		ds := mustParse(t, snapshot(walkJSON("w", 57, -4, c.duration, 0, c.offsets...)))
		w := &ds.Walks[0]
		if got := w.day(LocalDay(base), w.Hours).Doable; got != c.want {
			t.Errorf("doable(%v, %.1f h) = %v, want %v", c.offsets, c.duration, got, c.want)
		}
	}
}

func TestBestRunBoundsTheSlot(t *testing.T) {
	ds := mustParse(t, snapshot(walkJSON("w", 57, -4, 3, 0, 0, 1, 4, 5, 6)))
	w := &ds.Walks[0]
	d := w.day(LocalDay(base), w.Hours)
	if d.Best == nil || d.Best.GoodHours != 3 || !d.Best.Start.Equal(base.Add(4*time.Hour)) || !d.Best.End.Equal(base.Add(7*time.Hour)) {
		t.Fatalf("best = %+v", d.Best)
	}
}

func TestSlidingRunAssessment(t *testing.T) {
	body := strings.Replace(walkJSON("w", 57, -4, 5, 0, 0, 2, 3, 5, 6, 7, 24), "9.5,0.2,18,40", "9.5,0.2,49,40", 1)
	ds := mustParse(t, snapshot(body))
	w := &ds.Walks[0]
	// The excluded first hour must not leak into the selected slot's weather.
	d := ds.DayFor(w, LocalDay(base), base.Add(-time.Hour))
	if d.Coverage != CoverageFull || !d.Decided || !d.Doable || d.Best == nil {
		t.Fatalf("day = %+v", d)
	}
	b := d.Best
	if b.GoodHours != 5 || !b.Start.Equal(base.Add(2*time.Hour)) || !b.End.Equal(base.Add(8*time.Hour)) || b.MaxWindKmh != 18 || b.TotalPrecipMM != 1 {
		t.Fatalf("best = %+v", b)
	}
	a := w.Assess(d, ds.HourlyUntil)
	// The tolerated bad hour still makes the existing verdict marginal, not go.
	if a.Verdict != verdict.Marginal || w.Verdict(d) != a.Verdict || !a.StartFrom.Equal(b.Start) || !a.StartBy.Equal(base.Add(3*time.Hour)) {
		t.Fatalf("assessment = %+v", a)
	}
}

func walkJSON(id string, lat, lon, duration float64, ascent int, offsets ...int) string {
	hours := make([]string, len(offsets))
	for i, o := range offsets {
		hours[i] = fmt.Sprintf("[%d,9.5,0.2,18,40]", base.Add(time.Duration(o)*time.Hour).Unix())
	}
	return fmt.Sprintf(`{"forecast_fetched_at":"2026-06-15T06:20:00Z","id":%q,"name":"Walk %s","url":"https://www.walkhighlands.co.uk/x/%s.shtml","lat":%g,"lon":%g,"distance_km":9.1,"ascent_m":%d,"duration_h":%g,"hours":[%s]}`,
		id, id, id, lat, lon, ascent, duration, strings.Join(hours, ","))
}

func snapshot(walks ...string) string {
	return `{"schema_version":1,"generated_at":"2026-06-15T06:30:00+00:00","fetched_at":"2026-06-15T06:20:00+00:00","walks":[` + strings.Join(walks, ",") + `]}`
}

func mustParse(t *testing.T, body string) *Dataset {
	t.Helper()
	ds, err := Parse([]byte(body), `"w1"`)
	if err != nil {
		t.Fatal(err)
	}
	return ds
}

func TestEntityFreshnessFromSnapshot(t *testing.T) {
	// Builder-shaped v2 rows, including successful empty and legacy entities.
	row := func(id, field, hours string) string {
		return fmt.Sprintf(`{"id":%q,"name":%q,"url":"https://www.walkhighlands.co.uk/w.shtml","lat":57,"lon":-4,"distance_km":5,"ascent_m":200,"duration_h":1,%s"hours":[%s]}`, id, id, field, hours)
	}
	rows := []string{
		row("fresh", `"forecast_fetched_at":"2026-10-24T01:00:00+01:00",`, ""),
		row("stale", `"forecast_fetched_at":"2026-10-23T00:00:00Z",`, ""),
		row("legacy", "", ""), row("null", `"forecast_fetched_at":null,`, ""),
		// A late observed hour extends the dataset, never this entity's cap.
		row("late", `"forecast_fetched_at":"2026-10-23T00:00:00Z",`, fmt.Sprintf("[%d,10,0,10,20,0,0]", time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC).Unix())),
	}
	ds := mustParse(t, `{"schema_version":2,"fetched_at":"2026-10-24T00:00:00Z","walks":[`+strings.Join(rows, ",")+`]}`)
	now := time.Date(2026, 10, 24, 0, 0, 0, 0, time.UTC)
	day := LocalDay(now) + 1 // UK clock falls back on this date.
	wind := 30.0
	for i, want := range []verdict.Verdict{verdict.No, verdict.Unknown, verdict.Unknown, verdict.Unknown, verdict.Unknown} {
		w := &ds.Walks[i]
		d := ds.DayWithin(w, day, now, Limits{MaxWindKmh: &wind})
		a := w.Assess(d, ds.HourlyUntil)
		if a.Verdict != want || strings.Contains(a.Why, "0001") {
			t.Fatalf("%s: %+v %+v", w.ID, d, a)
		}
	}
	fresh := &ds.Walks[0]
	if got := fresh.Horizon(ds.HourlyUntil); !got.Equal(now.Add(48 * time.Hour)) {
		t.Fatal(got)
	}
	// Exact daylight-end boundary is full; an instant earlier is partial.
	end := localHour(day, daylightEndHour)
	for _, tc := range []struct {
		until time.Time
		want  Coverage
	}{
		{end, CoverageFull},
		{end.Add(-time.Nanosecond), CoveragePartial},
		{localHour(day, daylightStartHour), CoverageNone},
	} {
		ds.HourlyUntil = tc.until // Coverage follows the current dataset/entity horizon.
		if got := ds.DayFor(fresh, day, now).Coverage; got != tc.want {
			t.Fatalf("until %v: %s want %s", tc.until, got, tc.want)
		}
	}
	// Late rows cannot turn an expired entity into a positive assessment.
	late := &ds.Walks[4]
	if d := ds.DayFor(late, day+1, now); d.Doable || d.GoodHours != 0 || d.Coverage != CoverageNone {
		t.Fatal(d)
	}
	bad := strings.ReplaceAll(snapshot(walkJSON("bad", 57, -4, 1, 0)), `"2026-06-15T06:20:00Z"`, `"yesterday"`)
	if _, err := Parse([]byte(bad), "bad"); err == nil {
		t.Fatal("malformed entity timestamp accepted")
	}
}

func TestFetchedAtIsTheTimeThatHalfOfTheWalksReach(t *testing.T) {
	newest := time.Date(2026, 6, 15, 6, 20, 0, 0, time.UTC)
	older, oldest := newest.Add(-2*time.Hour), newest.Add(-40*time.Hour)
	var none time.Time
	for name, tc := range map[string]struct {
		fetched []time.Time
		want    time.Time
	}{
		"one walk":                    {[]time.Time{newest}, newest},
		"all from one run":            {[]time.Time{newest, newest, newest}, newest},
		"one new walk in three":       {[]time.Time{newest, oldest, oldest}, oldest},
		"half of the walks are new":   {[]time.Time{oldest, newest, oldest, newest}, newest},
		"one new walk short of half":  {[]time.Time{newest, oldest, newest, oldest, oldest}, oldest},
		"three runs":                  {[]time.Time{newest, oldest, older}, older},
		"half have no forecast":       {[]time.Time{none, newest, none, newest}, newest},
		"most walks have no forecast": {[]time.Time{none, newest, none}, none},
	} {
		rows := make([]string, len(tc.fetched))
		for i, at := range tc.fetched {
			stamp := "null"
			if !at.IsZero() {
				stamp = strconv.Quote(at.Format(time.RFC3339))
			}
			rows[i] = strings.Replace(walkJSON(fmt.Sprint(i), 57, -4, 3, 0), `"2026-06-15T06:20:00Z"`, stamp, 1)
		}
		ds := mustParse(t, snapshot(rows...))
		if !ds.FetchedAt.Equal(tc.want) {
			t.Errorf("%s: fetched at %v, want %v", name, ds.FetchedAt, tc.want)
		}
		if want := newest.Add(minHourlyHorizon); !ds.HourlyUntil.Equal(want) {
			t.Errorf("%s: hourly until %v, want the newest fetch plus the horizon, %v", name, ds.HourlyUntil, want)
		}
	}
}

func TestEntity48HourBoundaryWithObservedTail(t *testing.T) {
	fetched := time.Date(2026, 10, 23, 13, 0, 0, 0, time.UTC)
	until := fetched.Add(48 * time.Hour)
	body := fmt.Sprintf(`{"schema_version":2,"fetched_at":"2026-10-24T13:00:00Z","walks":[{"id":"a","name":"A","url":"https://www.walkhighlands.co.uk/a.shtml","lat":57,"lon":-4,"duration_h":1,"forecast_fetched_at":%q,"hours":[[%d,10,0,10,20,0,0],[%d,10,0,10,20,0,0]]}]}`, fetched.Format(time.RFC3339), until.Add(-time.Hour).Unix(), until.Unix())
	ds := mustParse(t, body)
	w := &ds.Walks[0]
	d := ds.DayFor(w, LocalDay(until), fetched)
	if d.Coverage != CoveragePartial || d.GoodHours != 1 || d.Best == nil || !d.Best.End.Equal(until) {
		t.Fatal(d)
	}
}

func TestParseRejectsBadSnapshots(t *testing.T) {
	for name, body := range map[string]string{
		"not json":       `{`,
		"future schema":  `{"schema_version":3,"walks":[` + walkJSON("a", 57, -4, 3, 0) + `]}`,
		"v1 row as v2":   `{"schema_version":2,"walks":[` + walkJSON("a", 57, -4, 3, 0, 0) + `]}`,
		"v2 row as v1":   `{"schema_version":1,"walks":[{"forecast_fetched_at":"2026-06-15T06:20:00Z","id":"a","name":"A","url":"u","duration_h":3,"hours":[[1781506800,9,0,10,20,0,10]]}]}`,
		"no walks":       `{"schema_version":1,"walks":[]}`,
		"missing url":    `{"schema_version":1,"walks":[{"forecast_fetched_at":"2026-06-15T06:20:00Z","id":"a","name":"A","duration_h":3}]}`,
		"bad fetched_at": `{"schema_version":1,"fetched_at":"yesterday","walks":[` + walkJSON("a", 57, -4, 3, 0) + `]}`,
	} {
		if _, err := Parse([]byte(body), "v"); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
	ds := mustParse(t, snapshot(walkJSON("a", 57, -4, 3, 0)))
	if !ds.FetchedAt.Equal(time.Date(2026, 6, 15, 6, 20, 0, 0, time.UTC)) {
		t.Fatalf("fetched_at = %v", ds.FetchedAt)
	}
}

func TestDayForDropsElapsedHours(t *testing.T) {
	// Now is 10:30 BST on day one; base is 08:00 BST. Offsets 0 and 1 have
	// elapsed and the hour under way (10:00, offset 2) is not a full hour
	// left, so the day starts at 11:00.
	now := base.Add(2*time.Hour + 30*time.Minute)
	ds := mustParse(t, snapshot(
		// Doable today (4 good hours left for a 4 h walk) and tomorrow.
		walkJSON("both", 57.00, -4.00, 4, 600, 0, 1, 2, 3, 4, 5, 6, 24, 25, 26, 27),
		// Today's good hours have all elapsed: not doable.
		walkJSON("elapsed", 57.02, -4.00, 2, 100, 0, 1),
	))
	today := LocalDay(now)
	d := ds.DayFor(ds.ByID("both"), today, now)
	if d.GoodHours != 4 || !d.Doable || !d.Started || d.Hours[0].Unix != base.Add(3*time.Hour).Unix() {
		t.Fatalf("today = %+v", d)
	}
	if d := ds.DayFor(ds.ByID("both"), today+1, now); !d.Doable || d.GoodHours != 4 {
		t.Fatalf("tomorrow = %+v", d)
	}
	if d := ds.DayFor(ds.ByID("elapsed"), today, now); d.Doable || d.GoodHours != 0 || d.Best != nil {
		t.Fatalf("elapsed = %+v", d)
	}
	if ds.ByID("nope") != nil {
		t.Fatal("ByID found a missing walk")
	}
	if km := ds.ByID("elapsed").DistanceKm(57, -4); km < 2.1 || km > 2.3 {
		t.Fatalf("distance = %v", km)
	}
}

// dayName formats a LocalDay as YYYY-MM-DD.
func dayName(day int32) string {
	return time.Unix(int64(day)*86400, 0).UTC().Format("2006-01-02")
}

func TestLocalDayUsesUKCivilDate(t *testing.T) {
	// 23:30 UTC on 15 June is 00:30 BST on 16 June.
	if got := dayName(LocalDay(time.Date(2026, 6, 15, 23, 30, 0, 0, time.UTC))); got != "2026-06-16" {
		t.Fatalf("got %s", got)
	}
	// In winter UTC and UK time agree.
	if got := dayName(LocalDay(time.Date(2026, 12, 15, 23, 30, 0, 0, time.UTC))); got != "2026-12-15" {
		t.Fatalf("got %s", got)
	}
}

func TestParseSkipsBadRowsButKeepsTheRest(t *testing.T) {
	// The prod seed holds a 0 h walk; it must not take out every other walk.
	ds := mustParse(t, snapshot(walkJSON("good", 57, -4, 3, 0), walkJSON("zero", 57, -4, 0, 0)))
	if len(ds.Walks) != 1 || ds.Walks[0].ID != "good" || ds.Skipped != 1 {
		t.Fatalf("walks %d skipped %d", len(ds.Walks), ds.Skipped)
	}
}

func TestCoverageFollowsTheHourlyHorizon(t *testing.T) {
	// fetched_at 06:20Z on 15 June, so the hourly horizon is 06:20Z on the
	// 17th (07:20 BST): the 15th and 16th are full, the 17th partial, the
	// 18th has no forecast.
	ds := mustParse(t, snapshot(walkJSON("w", 57, -4, 3, 0, 0, 1)))
	if want := time.Date(2026, 6, 17, 6, 20, 0, 0, time.UTC); !ds.HourlyUntil.Equal(want) {
		t.Fatalf("horizon %v", ds.HourlyUntil)
	}
	first := LocalDay(base)
	for i, want := range []Coverage{CoverageFull, CoverageFull, CoveragePartial, CoverageNone} {
		if got := ds.DayWithin(&ds.Walks[0], first+int32(i), base, Limits{}).Coverage; got != want {
			t.Errorf("day %d coverage %s, want %s", i, got, want)
		}
	}
	// A later hour in the snapshot extends the horizon past the 48 h floor.
	ds = mustParse(t, snapshot(walkJSON("w", 57, -4, 3, 0, 60)))
	if want := base.Add(61 * time.Hour); !ds.HourlyUntil.Equal(want) {
		t.Fatalf("horizon %v, want %v", ds.HourlyUntil, want)
	}
}

func TestDaysBeyondTheForecastAreUndecided(t *testing.T) {
	// A 3 h walk, good on day one only. Day three is partial with no slot
	// yet, so it is undecided rather than "not doable".
	ds := mustParse(t, snapshot(walkJSON("w", 57, -4, 3, 0, 0, 1, 2, 3)))
	days := make([]Day, 3)
	for i := range days {
		days[i] = ds.DayFor(&ds.Walks[0], LocalDay(base)+int32(i), base)
	}
	if !days[0].Decided || !days[0].Doable || days[0].Coverage != CoverageFull {
		t.Fatalf("day 1 = %+v", days[0])
	}
	if !days[1].Decided || days[1].Doable {
		t.Fatalf("day 2, fully forecast and empty, is decided not doable: %+v", days[1])
	}
	if days[2].Coverage != CoveragePartial || days[2].Decided {
		t.Fatalf("day 3 = %+v", days[2])
	}
}

func TestNameMatching(t *testing.T) {
	ds := mustParse(t, snapshot(
		strings.Replace(walkJSON("bn", 56.79, -5.0, 8, 1350, 0, 1, 2), `"Walk bn"`, `"Ben Nevis by the Mountain Path"`, 1),
		strings.Replace(walkJSON("cmd", 56.80, -4.99, 10, 1500, 0, 1, 2), `"Walk cmd"`, `"Carn Mor Dearg Arête and Ben Nevis"`, 1),
		strings.Replace(walkJSON("dd", 56.78, -5.07, 3.5, 314, 0, 1, 2, 3), `"Walk dd"`, `"Dùn Deardail fort, Glen Nevis"`, 1),
		strings.Replace(walkJSON("sc", 56.9, -5.3, 5, 800), `"Walk sc"`, `"Stob Coire a'Chearcaill"`, 1),
		strings.Replace(walkJSON("sch", 57, -4, 3, 0), `"Walk sch"`, `"Schiehallion"`, 1),
		strings.Replace(walkJSON("gf", 57, -4, 3, 0), `"Walk gf"`, `"Glenashdale Falls & Giant’s Graves"`, 1),
		strings.Replace(walkJSON("st", 57, -4, 3, 0), `"Walk st"`, `"The Storr, via the Old Man"`, 1),
		strings.Replace(walkJSON("so", 58.2, -5.4, 3, 0), `"Walk so"`, `"The Old Man of Stoer and the point"`, 1),
		strings.Replace(walkJSON("go", 55.6, -5.2, 7, 850), `"Walk go"`, `"Goatfell, from Corrie"`, 1),
		strings.Replace(walkJSON("gb", 55.6, -5.1, 7, 850), `"Walk gb"`, `"A' Chir and Goatfell"`, 1),
	))
	for _, c := range []struct {
		query string
		want  string
	}{
		{"Ben Nevis", "bn,cmd"}, // the name that starts with the query first
		{"nevis", "dd,bn,cmd"},  // a word prefix anywhere; then shorter names
		{"dun deardail", "dd"},  // accents fold
		{"Carn Mor Dearg Arete", "cmd"},
		{"stob coire a chearcaill", "sc"}, // apostrophes separate words
		{"a'chearcaill", "sc"},            // with or without a space after
		{"Dun Deardail", "dd"},
		{"ben lomond", ""},
		{"Schiehallion walk", "sch"},
		{"Glenashdale Falls and Giants Graves", "gf"},
		{"giants grav", "gf"},
		{"giants giant graves", ""}, // one word of the name for each query word
		{"Old Man of Storr", "st"},
		{"Old Man of Stoer", "so"},
		{"goatfell", "go,gb"},  // the longer name starts with the query
		{"Goat Fell", "gb,go"}, // the same letters with other spaces
		{"Dundeardail", "dd"},
		{"Nevisby the", "bn"},
		{"ardail fort", ""}, // but only whole words of the name
		{"dundear", ""},
		{"ben nevs", "bn,cmd"},
		{"Ben Nevis Nevise", ""},
		{"ben nevxx", ""},
		{"bin nevis", ""},
	} {
		var ids []string
		for _, w := range ds.Named(Normalize(c.query)) {
			ids = append(ids, w.ID)
		}
		if strings.Join(ids, ",") != c.want {
			t.Errorf("%q matched %v, want %s", c.query, ids, c.want)
		}
	}
}

func TestNormalizeFoldsDecomposedAccents(t *testing.T) {
	// "Dùn" with a combining grave accent (U+0300) rather than a precomposed ù.
	if got := Normalize("Du\u0300n Deardail’s fort"); got != "dun deardail s fort" {
		t.Fatalf("got %q", got)
	}
}

func TestSlotStats(t *testing.T) {
	ds := mustParse(t, snapshot(walkJSON("w", 57, -4, 3, 0, 24, 25, 26, 27)))
	tomorrow := LocalDay(base) + 1
	best := ds.DayFor(&ds.Walks[0], tomorrow, base)
	if best.Day != tomorrow || !best.Doable || best.Best.GoodHours != 4 || best.Best.MaxWindKmh != 18 || best.Best.MinTempC != 9.5 ||
		best.Best.TotalPrecipMM < 0.79 || best.Best.TotalPrecipMM > 0.81 {
		t.Fatalf("best = %+v", best.Best)
	}
}

// A version 2 snapshot holds every daylight hour with fog and low cloud; the
// default test keeps the hikes app's good hours, and limits can loosen it as
// well as tighten it.
func TestParseV2AndTheDefaultTest(t *testing.T) {
	hour := func(o int, rain, wind float64, fog string) string {
		return fmt.Sprintf("[%d,9.5,%g,%g,40,%s,30]", base.Add(time.Duration(o)*time.Hour).Unix(), rain, wind, fog)
	}
	body := `{"schema_version":2,"generated_at":"2026-06-15T06:30:00+00:00","fetched_at":"2026-06-15T06:20:00+00:00","walks":[` +
		`{"forecast_fetched_at":"2026-06-15T06:20:00Z","id":"w","name":"W","url":"https://www.walkhighlands.co.uk/w.shtml","lat":57,"lon":-4,"distance_km":9,"ascent_m":400,"duration_h":3,"hours":[` +
		strings.Join([]string{hour(0, 0, 15, "null"), hour(1, 3.5, 15, "5"), hour(2, 0.2, 20, "0"), hour(3, 0, 90, "0"), hour(4, 0, 15, "0")}, ",") + `]}]}`
	ds := mustParse(t, body)
	if !ds.Complete {
		t.Fatal("a v2 snapshot is not complete")
	}
	h := ds.Walks[0].Hours
	if len(h) != 5 || Known(h[0].FogPct) || h[1].FogPct != 5 || h[0].LowCloudPct != 30 {
		t.Fatalf("hours = %+v", h)
	}
	w := &ds.Walks[0]
	day := LocalDay(base)
	// The default test drops the 3.5 mm hour and the 90 km/h one.
	d := ds.DayFor(w, day, base)
	if d.GoodHours != 3 || d.Limited || len(d.All) != 5 {
		t.Fatalf("default day = %+v", d)
	}
	if fails := DefaultTest.Fails(h[1]); len(fails) != 1 || fails[0] != "rain" {
		t.Fatalf("fails = %v", fails)
	}
	f := func(v float64) *float64 { return &v }
	// Loosened to 4 mm, the wet hour counts: the slot runs 07:00Z to 12:00Z
	// with the windy hour as its one bad hour.
	// Loosening rules no hour out, so the day is not "limited".
	if d := ds.DayWithin(w, day, base, Limits{MaxPrecipMM: f(4)}); d.GoodHours != 4 || d.Limited || d.Best.GoodHours != 4 || len(d.GapFails) != 1 || d.GapFails[0] != "wind" {
		t.Fatalf("loosened = %+v %+v", d, d.Best)
	}
	if !(Limits{MaxWindKmh: f(90)}).NeedsComplete() || (Limits{MaxPrecipMM: f(1)}).NeedsComplete() {
		t.Fatal("NeedsComplete")
	}
	// A row of another width, such as the 11-field draft of version 2, is
	// the wrong schema and rejects the snapshot.
	wide := strings.Replace(body, hour(4, 0, 15, "0"), fmt.Sprintf("[%d,9.5,0,15,40,30,0,10,0,0,30]", base.Add(4*time.Hour).Unix()), 1)
	if _, err := Parse([]byte(wide), "x"); err == nil || !strings.Contains(err.Error(), "want 7") {
		t.Fatalf("an 11-field row parsed: %v", err)
	}
}

// An hour row without a time, a temperature, rain or wind is skipped and
// counted; the rest of the walk and the snapshot stand.
func TestParseSkipsAnIncompleteHour(t *testing.T) {
	ds := mustParse(t, `{"schema_version":1,"walks":[{"forecast_fetched_at":"2026-06-15T06:20:00Z","id":"a","name":"A","url":"u","duration_h":3,"hours":[
		[null,9,0,10,20],[1781506800,9,0,10,20],[1781510400,null,0,10,20],[1781514000,9,null,10,20],[1781517600,9,0,null,20],[1781521200,9,0,10,null]]}]}`)
	if h := ds.Walks[0].Hours; ds.SkippedHours != 4 || len(h) != 2 || h[1].Unix != 1781521200 || h[1].CloudPct != 50 {
		t.Fatalf("skipped %d, hours %+v", ds.SkippedHours, h)
	}
	// The live snapshot is version 2. A temperature, rain or wind of 0 is a value.
	if ds := mustParse(t, `{"schema_version":2,"walks":[{"id":"a","name":"A","url":"u","duration_h":3,"hours":[[1781506800,null,0,10,20,1,2],[1781510400,0,0,0,20,null,null]]}]}`); ds.SkippedHours != 1 || len(ds.Walks[0].Hours) != 1 {
		t.Fatalf("skipped %d, hours %+v", ds.SkippedHours, ds.Walks[0].Hours)
	}
	// They do not extend the forecast either.
	if ds := mustParse(t, `{"schema_version":1,"walks":[{"id":"a","name":"A","url":"u","duration_h":3,"hours":[[1781506800,9,0,10,20],[1781510400,9,0,null,20]]}]}`); ds.HourlyUntil.Unix() != 1781510400 {
		t.Fatalf("the forecast reaches %s", ds.HourlyUntil)
	}
}

// v2Day builds a version 2 walk whose hours (offsets from base) carry the
// given rain, every other hour of the day absent.
func v2Day(t *testing.T, duration float64, rain map[int]float64) *Dataset {
	t.Helper()
	var hours []string
	for o := -6; o < 18; o++ {
		if r, ok := rain[o]; ok {
			hours = append(hours, fmt.Sprintf("[%d,9.5,%g,10,40,null,30]", base.Add(time.Duration(o)*time.Hour).Unix(), r))
		}
	}
	return mustParse(t, `{"schema_version":2,"fetched_at":"2026-06-15T06:20:00+00:00","walks":[`+
		fmt.Sprintf(`{"forecast_fetched_at":"2026-06-15T06:20:00Z","id":"w","name":"W","url":"https://www.walkhighlands.co.uk/w.shtml","lat":57,"lon":-4,"distance_km":20,"ascent_m":900,"duration_h":%g,"hours":[%s]}`, duration, strings.Join(hours, ","))+`]}`)
}

// Loosening adds good hours and rules none out, so it cannot take away the
// dark credit the default rule grants.
func TestLooseningKeepsTheDarkCredit(t *testing.T) {
	// A 10 h walk: wet (5 mm) 03:00Z to 20:00Z except dry 09:00Z to 14:00Z,
	// and 3 mm at 19:00Z, which a 4 mm limit lets in far from the slot.
	rain := map[int]float64{}
	for o := -4; o <= 13; o++ {
		rain[o] = 5
	}
	for o := 2; o <= 7; o++ {
		rain[o] = 0
	}
	rain[12] = 3
	ds := v2Day(t, 10, rain)
	w := &ds.Walks[0]
	day := LocalDay(base)
	f := func(v float64) *float64 { return &v }
	def := w.Assess(ds.DayFor(w, day, base.Add(-5*time.Hour)), ds.HourlyUntil)
	loose := w.Assess(ds.DayWithin(w, day, base.Add(-5*time.Hour), Limits{MaxPrecipMM: f(4)}), ds.HourlyUntil)
	if def.Verdict != verdict.Marginal || loose != def {
		t.Fatalf("default %+v, loosened %+v", def, loose)
	}
}

// Asked later today with loosened limits, "left today" follows the caller's
// good hours: 07:00Z (3 mm) was good under 4 mm and has passed.
func TestLeftTodayFollowsTheCallersHours(t *testing.T) {
	ds := v2Day(t, 3, map[int]float64{0: 3, 1: 5})
	w := &ds.Walks[0]
	f := func(v float64) *float64 { return &v }
	a := w.Assess(ds.DayWithin(w, LocalDay(base), base.Add(30*time.Minute), Limits{MaxPrecipMM: f(4)}), ds.HourlyUntil)
	if a.Verdict != verdict.No || !strings.Contains(a.Why, "left today") || !strings.Contains(a.Why, "within the limits") {
		t.Fatalf("assess = %+v", a)
	}
}

// Same whole-hour daylight rule as TestWholeDaylightHours in hikes/forecast_test.py.
// Both old and complete snapshots must reject a final fractional daylight hour.
func TestWholeDaylightHoursMatchHikes(t *testing.T) {
	for _, date := range []string{"2026-10-22", "2026-10-24", "2026-10-25", "2026-10-26", "2026-06-15"} {
		for _, schema := range []int{1, 2} {
			for _, duration := range []float64{4, 4.25} {
				t.Run(fmt.Sprintf("%s/v%d/%.2f", date, schema, duration), func(t *testing.T) {
					day, _ := time.Parse("2006-01-02", date)
					rise, set, _ := astro.SunTimes(day, 56.82, -5.1)
					var rows []string
					for hour := 0; hour < 24; hour++ {
						at := day.Add(time.Duration(hour) * time.Hour)
						if at.Before(rise) || at.After(set) {
							continue
						}
						extra := ""
						if schema == 2 {
							extra = ",0,20"
						}
						rows = append(rows, fmt.Sprintf("[%d,10,0,10,20%s]", at.Unix(), extra))
					}
					ds := mustParse(t, fmt.Sprintf(`{"schema_version":%d,"fetched_at":%q,"walks":[{"forecast_fetched_at":%q,"id":"cow","name":"Cow Hill","url":"https://www.walkhighlands.co.uk/cow.shtml","lat":56.82,"lon":-5.1,"duration_h":%g,"hours":[%s]}]}`, schema, day.Format(time.RFC3339), day.Format(time.RFC3339), duration, strings.Join(rows, ",")))
					w := &ds.Walks[0]
					if len(w.Hours) == 0 {
						t.Fatal("no daylight hours")
					}
					for _, h := range w.Hours {
						at := time.Unix(h.Unix, 0)
						if at.Before(rise) || at.Add(time.Hour).After(set) {
							t.Fatalf("non-daylight hour retained: %v", at)
						}
					}
					rain, wind := 4.0, 90.0
					for _, lim := range []Limits{{}, {MaxPrecipMM: &rain, MaxWindKmh: &wind}} {
						d := ds.DayWithin(w, LocalDay(day), day, lim)
						a := w.Assess(d, ds.HourlyUntil)
						wantEnd := set.Truncate(time.Hour)
						wantStart := wantEnd.Add(-time.Duration(duration * float64(time.Hour)))
						if a.Verdict != verdict.Go || !d.Best.End.Equal(wantEnd) || !a.StartBy.Equal(wantStart) {
							t.Fatalf("day=%+v assessment=%+v want end %v latest %v", d, a, wantEnd, wantStart)
						}
						if a.StartBy.Add(time.Duration(duration * float64(time.Hour))).After(set) {
							t.Fatal("latest start finishes after sunset")
						}
					}
				})
			}
		}
	}
}

func TestTodayCutoffCannotMoveFinishPastDaylightSlot(t *testing.T) {
	day := time.Date(2026, 10, 22, 0, 0, 0, 0, time.UTC)
	var rows []string
	for hour := 8; hour <= 17; hour++ {
		rows = append(rows, fmt.Sprintf("[%d,10,0,10,20]", day.Add(time.Duration(hour)*time.Hour).Unix()))
	}
	for _, c := range []struct {
		duration     float64
		hour, minute int
		want         verdict.Verdict
	}{
		{4, 13, 0, verdict.Go}, {4, 13, 1, verdict.No}, {5, 12, 0, verdict.Go}, {5, 13, 0, verdict.No}, {4.25, 12, 0, verdict.Go}, {4.25, 13, 0, verdict.No},
	} {
		t.Run(fmt.Sprintf("%.2f/%02d:%02d", c.duration, c.hour, c.minute), func(t *testing.T) {
			ds := mustParse(t, fmt.Sprintf(`{"schema_version":1,"fetched_at":%q,"walks":[{"forecast_fetched_at":%q,"id":"cow","name":"Cow Hill","url":"https://www.walkhighlands.co.uk/cow.shtml","lat":56.82,"lon":-5.1,"duration_h":%g,"hours":[%s]}]}`, day.Format(time.RFC3339), day.Format(time.RFC3339), c.duration, strings.Join(rows, ",")))
			w := &ds.Walks[0]
			now := day.Add(time.Duration(c.hour)*time.Hour + time.Duration(c.minute)*time.Minute)
			d := ds.DayFor(w, LocalDay(day), now)
			a := w.Assess(d, ds.HourlyUntil)
			if a.Verdict != c.want {
				t.Fatalf("got %+v want %v", a, c.want)
			}
			if a.Verdict == verdict.Go && (a.StartBy.Before(now) || a.StartBy.Add(time.Duration(c.duration*float64(time.Hour))).After(d.Best.End)) {
				t.Fatalf("invalid start window: %+v", a)
			}
		})
	}
}

func TestDoableMatchesHikesAtFractionalSunset(t *testing.T) {
	day := time.Date(2026, 10, 22, 0, 0, 0, 0, time.UTC)
	var rows []string
	for hour := 13; hour <= 17; hour++ {
		rows = append(rows, fmt.Sprintf("[%d,10,0,0,20]", day.Add(time.Duration(hour)*time.Hour).Unix()))
	}
	for _, c := range []struct {
		duration float64
		want     bool
	}{{4, true}, {5, true}, {5.5, false}} {
		ds := mustParse(t, fmt.Sprintf(`{"schema_version":1,"fetched_at":%q,"walks":[{"forecast_fetched_at":%q,"id":"cow","name":"Cow Hill","url":"https://www.walkhighlands.co.uk/cow.shtml","lat":56.82,"lon":-5.1,"duration_h":%g,"hours":[%s]}]}`, day.Format(time.RFC3339), day.Format(time.RFC3339), c.duration, strings.Join(rows, ",")))
		d := ds.DayFor(&ds.Walks[0], LocalDay(day), day)
		if d.GoodHours != 4 || d.Doable != c.want {
			t.Fatalf("duration %g: %+v", c.duration, d)
		}
	}
}

// named is a dataset of walks with these names and nothing else of interest.
func named(t *testing.T, names ...string) *Dataset {
	t.Helper()
	rows := make([]string, len(names))
	for i, name := range names {
		id := fmt.Sprintf("w%02d", i)
		quoted, err := json.Marshal(name)
		if err != nil {
			t.Fatal(err)
		}
		rows[i] = strings.Replace(walkJSON(id, 57, -4, 3, 0), `"Walk `+id+`"`, string(quoted), 1)
	}
	return mustParse(t, snapshot(rows...))
}

var realNames = []string{
	"The Old Man of Stoer and the point", "The Storr - ascent", "Storr to Portree coast", "The Old Man of Hoy from Rackwick",
	"Ben Nevis by the Mountain Path", "The North Face of Ben Nevis & Allt a' Mhuilinn", "Arthur's Seat and Holyrood Park",
	"Old Town, Edinburgh", "Braid Hills, Edinburgh", "Buachaille Etive Mòr", "Schiehallion", "Stac Pollaidh ridge and circuit",
	"Goatfell, from Corrie", "Goatfell, from Brodick Castle", "Glenashdale Falls & Giant’s Graves", "Bidean nam Bian",
	"Fairy Pools and Coire na Creiche", "Sgùrr nan Gillean", "Falls of Glomach", "Ben Ledi", "Ben Lomond",
	"The Brack and Cnoc Còinnich", "Beinn Stacath", "Loch an Eilein", "Neist Point lighthouse",
}

// The Old Man of Storr is on Skye and the Old Man of Stoer 100 km away in
// Assynt. One letter differs, so a correction would check the wrong walk.
func TestAWordOfAnotherWalkIsNotCorrected(t *testing.T) {
	ds := named(t, realNames...)
	if hits := ds.Named(Normalize("Old Man of Storr")); len(hits) != 0 {
		t.Fatalf("matched %q", hits[0].Name)
	}
	if got := ds.Suggestions(Normalize("Old Man of Storr")); !slices.Contains(got, "The Storr - ascent") || got[0] != "The Old Man of Stoer and the point" {
		t.Fatalf("suggested %q", got)
	}
	// A filter that leaves only the Old Man of Stoer does not change that.
	filtered := *ds
	filtered.Walks = ds.Walks[:1]
	if hits := filtered.Named(Normalize("Old Man of Storr")); len(hits) != 0 {
		t.Fatalf("filtered snapshot matched %q", hits[0].Name)
	}
}

// One mistake in a long word finds the walk and reports the word. When another
// walk has the wrong word too, the answer may be another walk that has each
// word, or else the suggestions name the walk. No hit ever lacks a query word
// without saying so.
func TestOneWrongLetterIsReported(t *testing.T) {
	ds := named(t, realNames...)
	rng := rand.New(rand.NewPCG(1532, 1239))
	letter := func() string { return string(rune('a' + rng.IntN(26))) }
	corrected, refused := 0, 0
	for i := range ds.Walks {
		w := &ds.Walks[i]
		words := significant(w.nameTokens, true)
		for k, word := range words {
			for range 40 {
				at := rng.IntN(len(word))
				mistakes := []string{
					word[:at] + letter() + word[at+1:],
					word[:at] + letter() + word[at:],
					word[:at] + word[at+1:],
				}
				if at > 0 {
					mistakes = append(mistakes, word[:at-1]+word[at:at+1]+word[at-1:at]+word[at+1:])
				}
				wrong := mistakes[rng.IntN(len(mistakes))]
				query := append(slices.Clone(words), "")[:len(words)]
				query[k] = wrong
				hits := ds.Named(strings.Join(query, " "))
				found := false
				for _, h := range hits {
					found = found || h.Walk == w
					if h.Read != "" {
						corrected++
						if h.Misspelt != wrong || ds.known(wrong) || distance(wrong, h.Read) != 1 || !slices.Contains(h.relaxedTokens, h.Read) {
							t.Fatalf("%q read %q as %q for %q", query, h.Misspelt, h.Read, h.Name)
						}
						continue
					}
					for _, q := range query {
						if !slices.ContainsFunc(slices.Concat(h.nameTokens, h.relaxedTokens), func(n string) bool { return strings.HasPrefix(n, q) }) {
							t.Fatalf("%q matched %q, which has no %q, without a correction", query, h.Name, q)
						}
					}
				}
				if len(word) >= 5 && !ds.known(wrong) && !found {
					t.Fatalf("%q did not find %q", query, w.Name)
				}
				if len(word) >= 5 && len(hits) == 0 {
					refused++
					if got := ds.Suggestions(strings.Join(query, " ")); !slices.Contains(got, w.Name) {
						t.Fatalf("%q suggested %q, not %q", query, got, w.Name)
					}
				}
			}
		}
	}
	if corrected < 500 || refused < 5 {
		t.Fatalf("only %d corrections and %d refusals were tested", corrected, refused)
	}
}

// Every word of up to four letters from "abc" against every other.
func TestDistanceOfOneEdit(t *testing.T) {
	words := []string{""}
	for i := 0; len(words[i]) < 4; i++ {
		words = append(words, words[i]+"a", words[i]+"b", words[i]+"c")
	}
	for _, a := range words {
		near := map[string]bool{}
		for i := range len(a) + 1 {
			for _, letter := range []string{"a", "b", "c"} {
				near[a[:i]+letter+a[i:]] = true
				if i < len(a) {
					near[a[:i]+letter+a[i+1:]] = true
				}
			}
			if i < len(a) {
				near[a[:i]+a[i+1:]] = true
			}
			if i+1 < len(a) {
				near[a[:i]+a[i+1:i+2]+a[i:i+1]+a[i+2:]] = true
			}
		}
		for _, b := range words {
			want := 2
			if a == b {
				want = 0
			} else if near[b] {
				want = 1
			}
			if got := distance(a, b); min(got, 2) != want {
				t.Fatalf("distance(%q, %q) = %d, want %d", a, b, got, want)
			}
		}
	}
}

func TestSuggestions(t *testing.T) {
	names := slices.Clone(realNames)
	for i := range 21 {
		names = append(names, fmt.Sprintf("Beinn %c%c", 'a'+i, 'a'+i))
	}
	names = append(names, "Falls of Bruar", "Falls of Bruar", "Falls of Shin", "Falls of Foyers")
	names = append(names, "Beinn an Lochain", "An Lochan Uaine", "Lochan Mor", "Lochan Fada", "Beinn Mhoir", "Cnoc Mhor", "Allt Mhor", "Druim Mhor")
	ds := named(t, names...)
	for _, c := range []struct {
		query string
		want  []string
	}{
		// Words that are not in the name do not hide the walk.
		{"Arthur's Seat Edinburgh", []string{"Arthur's Seat and Holyrood Park", "Old Town, Edinburgh", "Braid Hills, Edinburgh"}},
		{"Ben Nevis mountain track", []string{"Ben Nevis by the Mountain Path", "The North Face of Ben Nevis & Allt a' Mhuilinn", "The Brack and Cnoc Còinnich"}},
		// A word that is only near counts for less than a shared one.
		{"Nevis track", []string{"Ben Nevis by the Mountain Path", "The North Face of Ben Nevis & Allt a' Mhuilinn", "The Brack and Cnoc Còinnich"}},
		// At most a quarter of the letters differ.
		{"Schiehalian", []string{"Schiehallion"}},
		{"edi", []string{"Old Town, Edinburgh", "Braid Hills, Edinburgh", "Ben Ledi"}},
		// The word itself before a longer one, then shorter names. One name
		// is listed once.
		{"Stac Polly", []string{"Stac Pollaidh ridge and circuit", "Beinn Stacath"}},
		{"Falls", []string{"Falls of Shin", "Falls of Bruar", "Falls of Foyers"}},
		{"giant pool", []string{"Glenashdale Falls & Giant’s Graves", "Fairy Pools and Coire na Creiche"}},
		// Another walk has the misspelt word: the name one edit away is first.
		{"Beinn an Lochan", []string{"Beinn an Lochain", "An Lochan Uaine", "Lochan Mor"}},
		{"Beinn Mhor", []string{"Beinn Mhoir", "Cnoc Mhor", "Allt Mhor"}},
		// Nothing useful: no shared word, or only one that many names have.
		{"The Cobbler", nil},
		{"Beinn Alligin", nil},
		{"the walk from", nil},
	} {
		if got := ds.Suggestions(Normalize(c.query)); !slices.Equal(got, c.want) {
			t.Errorf("%q suggested %q, want %q", c.query, got, c.want)
		}
	}
}
