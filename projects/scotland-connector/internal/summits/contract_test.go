package summits

import (
	"bytes"
	"encoding/json"
	"math"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// read parses body and checks for want, a part of the error. Without want, the
// snapshot must come back as d.
func read(t *testing.T, body []byte, d *Snapshot, want string) {
	t.Helper()
	got, err := Parse(body)
	if want != "" {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("error %v, want %q", err, want)
		}
	} else if err != nil || !reflect.DeepEqual(got, d) {
		t.Errorf("not the same snapshot: %v", err)
	}
}

func marshal(t *testing.T, d *Snapshot) []byte {
	t.Helper()
	body, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// ARCHITECTURE.md states each limit. The writer publishes a value that is on the
// limit, and one refused value refuses the run of every walk.
func TestValueLimits(t *testing.T) {
	for _, tc := range []struct {
		field  string
		lo, hi float64
		set    func(p *Point, v, limit float64)
	}{
		{"latitude", 54, 61, func(p *Point, v, limit float64) { p.Lat, p.SampleLat = v, limit }},
		{"longitude", -9, 0, func(p *Point, v, limit float64) { p.Lon, p.SampleLon = v, limit }},
		{"sample latitude", 54, 61, func(p *Point, v, limit float64) { p.Lat, p.SampleLat = limit, v }},
		{"sample longitude", -9, 0, func(p *Point, v, limit float64) { p.Lon, p.SampleLon = limit, v }},
		{"elevation", -500, 2000, func(p *Point, v, _ float64) { p.Elevation = &v }},
		{"orography", -500, 2000, func(p *Point, v, _ float64) { p.Orography = &v }},
		{"wind", 0, 500, func(p *Point, v, _ float64) { p.Hours[0].Wind = &v }},
		{"gust", 0, 500, func(p *Point, v, _ float64) { p.Hours[0].Gust = &v }},
		{"cloud base", 0, 20000, func(p *Point, v, _ float64) { p.Hours[0].Cloud = &v }},
		{"freezing level", -1000, 20000, func(p *Point, v, _ float64) { p.Hours[0].Freezing = &v }},
	} {
		for limit, away := range map[float64]float64{tc.lo: math.Inf(-1), tc.hi: math.Inf(1)} {
			for v, want := range map[float64]string{limit: "", math.Nextafter(limit, away): "invalid"} {
				t.Run(tc.field+" "+strconv.FormatFloat(v, 'g', -1, 64), func(t *testing.T) {
					d := parsed(t)
					tc.set(&d.Points[0], v, limit)
					read(t, marshal(t, d), d, want)
				})
			}
		}
	}
}

func TestSnapshotLimits(t *testing.T) {
	bst, text := time.FixedZone("BST", 3600), strings.Repeat("x", 300)
	hours := func(d *Snapshot, steps ...int) (out []Hour) {
		for _, step := range steps {
			out = append(out, Hour{ValidAt: d.RunAt.Add(time.Duration(step) * time.Hour), Wind: val(1)})
		}
		return out
	}
	points := func(d *Snapshot, n, each int) (out []Point) {
		for i := range n {
			p := d.Points[0]
			p.ID, p.WalkID = strconv.Itoa(i), strconv.Itoa(i/each)
			out = append(out, p)
		}
		return out
	}
	var whole []int
	for step := range 121 {
		whole = append(whole, step)
	}
	for _, tc := range []struct {
		name   string
		change func(d *Snapshot, p *Point)
		want   string
	}{
		{"walk start", func(d *Snapshot, p *Point) { d.Fixture, p.Kind = false, "walk_start" }, ""},
		{"run off the hour", func(d *Snapshot, _ *Point) { d.RunAt = d.RunAt.Add(-time.Minute) }, "header"},
		{"run in another zone", func(d *Snapshot, _ *Point) { d.RunAt = d.RunAt.In(bst) }, "header"},
		{"generated in another zone", func(d *Snapshot, _ *Point) { d.GeneratedAt = d.GeneratedAt.In(bst) }, "header"},
		{"generated before the run", func(d *Snapshot, _ *Point) { d.GeneratedAt = d.RunAt.Add(-1) }, "header"},
		{"generated with the run", func(d *Snapshot, _ *Point) { d.GeneratedAt = d.RunAt }, ""},
		{"generated off the hour", func(d *Snapshot, _ *Point) { d.GeneratedAt = d.RunAt.Add(1) }, ""},
		{"generated 12 hours later", func(d *Snapshot, _ *Point) { d.GeneratedAt = d.RunAt.Add(12 * time.Hour) }, ""},
		{"generated after that", func(d *Snapshot, _ *Point) { d.GeneratedAt = d.RunAt.Add(12*time.Hour + 1) }, "header"},
		{"bucket URI as the source", func(d *Snapshot, _ *Point) {
			d.Source = (&url.URL{Scheme: "s3", Host: "met-office-atmospheric-model-data", Path: "/uk-deterministic-2km/"}).String()
		}, ""},
		{"another source", func(d *Snapshot, _ *Point) { d.Source += "x" }, "header"},
		{"another adaptation", func(d *Snapshot, _ *Point) { d.Adaptation += "x" }, "header"},
		{"four omissions", func(d *Snapshot, _ *Point) {
			for _, field := range Fields {
				d.Omissions = append(d.Omissions, Omission{field, text})
			}
		}, ""},
		{"no point", func(d *Snapshot, _ *Point) { d.Points = nil }, "header"},
		{"8,192 points", func(d *Snapshot, _ *Point) { d.Points = points(d, 8192, 8) }, ""},
		{"8,193 points", func(d *Snapshot, _ *Point) { d.Points = points(d, 8193, 8) }, "header"},
		{"nine points of a walk", func(d *Snapshot, _ *Point) { d.Points = points(d, 9, 9) }, "per-walk"},
		{"two points with one ID", func(d *Snapshot, p *Point) { d.Points = append(d.Points, *p) }, "point"},
		{"no ID", func(_ *Snapshot, p *Point) { p.ID = "" }, "point"},
		{"no walk", func(_ *Snapshot, p *Point) { p.WalkID = "" }, "point"},
		{"IDs of 200 bytes", func(_ *Snapshot, p *Point) { p.ID, p.WalkID = text[:200], text[:200] }, ""},
		{"ID of 201 bytes", func(_ *Snapshot, p *Point) { p.ID = text[:201] }, "point"},
		{"walk ID of 201 bytes", func(_ *Snapshot, p *Point) { p.WalkID = text[:201] }, "point"},
		{"another kind", func(_ *Snapshot, p *Point) { p.Kind = "peak" }, "point"},
		{"another sampling", func(_ *Snapshot, p *Point) { p.Sampling = "bilinear" }, "point"},
		{"cloud above sea level", func(_ *Snapshot, p *Point) { p.CloudReference = "mean_sea_level" }, ""},
		{"cloud without a reference", func(_ *Snapshot, p *Point) { p.CloudReference = "unknown" }, ""},
		// These two floats are exactly .05 apart.
		{"cell .05 degrees to the east", func(_ *Snapshot, p *Point) { p.Lon, p.SampleLon = -.05, 0 }, ""},
		{"cell further to the east", func(_ *Snapshot, p *Point) { p.Lon, p.SampleLon = -.0501, 0 }, "point"},
		{"cell further to the north", func(_ *Snapshot, p *Point) { p.SampleLat = p.Lat + .0501 }, "point"},
		{"121 hours", func(d *Snapshot, p *Point) { p.Hours = hours(d, whole...) }, ""},
		{"absent hours", func(d *Snapshot, p *Point) { p.Hours = hours(d, 0, 3, 120) }, ""},
		{"hour before the run", func(d *Snapshot, p *Point) { p.Hours = hours(d, -1) }, "hour"},
		{"hour T+121", func(d *Snapshot, p *Point) { p.Hours = hours(d, 121) }, "hour"},
		{"hours out of order", func(d *Snapshot, p *Point) { p.Hours = hours(d, 0, 2, 1) }, "hour"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := parsed(t)
			tc.change(d, &d.Points[0])
			read(t, marshal(t, d), d, tc.want)
		})
	}
}

func TestBrokenBytes(t *testing.T) {
	padded := func(size int) []byte { return append(bytes.Repeat([]byte(" "), size-len(fixture)), fixture...) }
	wind := func(v string) []byte { return bytes.Replace(fixture, []byte("36"), []byte(v), 1) }
	for name, tc := range map[string]struct {
		body []byte
		want string
	}{
		"at the size limit":   {padded(MaxBytes), ""},
		"over the size limit": {padded(MaxBytes + 1), "byte limit"},
		"cut":                 {fixture[:len(fixture)/2], "unexpected end"},
		"text for a number":   {wind(`"36"`), "cannot unmarshal"},
		"infinite number":     {wind("1e999"), "cannot unmarshal"},
	} {
		t.Run(name, func(t *testing.T) { read(t, tc.body, parsed(t), tc.want) })
	}
}

// ask is what a check asks about one walk.
type ask struct {
	walk            string
	lat, lon        float64
	start, end, now time.Time
}

func (q ask) of(d *Snapshot) (Support, string) {
	return d.Assess(q.walk, q.lat, q.lon, q.start, q.end, q.now)
}

// walkStart is a real snapshot, and the question that both its hours answer.
func walkStart(t *testing.T) (*Snapshot, ask) {
	d := parsed(t)
	p := &d.Points[0]
	d.Fixture, p.Kind, p.Hours[1].Wind = false, "walk_start", val(40)
	return d, ask{p.WalkID, p.Lat, p.Lon, p.Hours[0].ValidAt, p.Hours[1].ValidAt.Add(time.Hour), d.GeneratedAt}
}

// An answer must not call old or missing evidence a sample, and must state what
// a sample does not cover.
func TestSupport(t *testing.T) {
	const (
		start     = "walk start only. No summit forecast."
		none      = "UKV sample or elevation unavailable"
		old       = "stale or future-dated"
		synthetic = "Synthetic fixture support; no real summit coverage."
	)
	for _, tc := range []struct {
		name         string
		change       func(d *Snapshot, q *ask)
		status, note string
	}{
		{"walk start", func(*Snapshot, *ask) {}, "sampled", start},
		{"walk start after one of another walk", func(d *Snapshot, _ *ask) {
			other := d.Points[0]
			other.ID, other.WalkID = "other", "wh-ben-nevis"
			d.Points = []Point{other, d.Points[0]}
		}, "sampled", start},
		{"another walk", func(_ *Snapshot, q *ask) { q.walk = "wh-ben-nevis" }, "unavailable", none},
		// The catalogue can move a walk after the writer sampled its old start.
		{"start 11 m to the north", func(_ *Snapshot, q *ask) { q.lat += 1e-4 }, "unavailable", none},
		{"start 6 m to the east", func(_ *Snapshot, q *ask) { q.lon += 1e-4 }, "unavailable", none},
		{"no slot", func(_ *Snapshot, q *ask) { q.start, q.end = time.Time{}, time.Time{} }, "unavailable", none},
		{"slot after the last hour", func(_ *Snapshot, q *ask) { q.start, q.end = q.end, q.end.Add(time.Hour) }, "unavailable", none},
		{"fixture", func(d *Snapshot, _ *ask) { d.Fixture = true }, "sampled", synthetic},
		{"fixture of another walk", func(d *Snapshot, q *ask) { d.Fixture, q.walk = true, "wh-ben-nevis" }, "unavailable", synthetic},
		{"run 12 hours old", func(d *Snapshot, q *ask) { d.GeneratedAt, q.now = d.RunAt, d.RunAt.Add(12*time.Hour) }, "sampled", start},
		{"run over 12 hours old", func(d *Snapshot, q *ask) { q.now = d.RunAt.Add(12*time.Hour + 1) }, "stale", old},
		{"generated later than now", func(d *Snapshot, q *ask) { q.now = d.GeneratedAt.Add(-1) }, "stale", old},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, q := walkStart(t)
			tc.change(d, &q)
			out, hazard := q.of(d)
			if out.Status != tc.status || !strings.Contains(out.Note, tc.note) || hazard != "" {
				t.Fatalf("%+v, hazard %q", out, hazard)
			}
			var points []Point
			if tc.status == "sampled" {
				points = d.Points[len(d.Points)-1:]
				if out.RunAt == nil || !out.RunAt.Equal(d.RunAt) {
					t.Errorf("run %v, want %s", out.RunAt, d.RunAt)
				}
			}
			if !reflect.DeepEqual(out.Points, points) {
				t.Errorf("points %+v, want %+v", out.Points, points)
			}
		})
	}
}

// Forecast hours outside the slot of the walk do not support it. Requests share
// one snapshot, so an answer must also leave it as it is.
func TestSlot(t *testing.T) {
	d, q := walkStart(t)
	first, hours := q.start, slices.Clone(d.Points[0].Hours)
	for _, tc := range []struct {
		start, end time.Duration
		want       []Hour
	}{
		{0, 2 * time.Hour, hours},
		{0, time.Hour + 1, hours},
		{1, 2 * time.Hour, hours[1:]},
		{0, time.Hour, hours[:1]},
		{1, time.Hour, nil},
		{-time.Hour, 0, nil},
	} {
		q.start, q.end = first.Add(tc.start), first.Add(tc.end)
		var got []Hour
		out, _ := q.of(d)
		for _, p := range out.Points {
			got = append(got, p.Hours...)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("from %s to %s: %d hours, want %d", tc.start, tc.end, len(got), len(tc.want))
		}
	}
	if !slices.Equal(d.Points[0].Hours, hours) {
		t.Error("the answers changed the snapshot")
	}
}

// Only a summit of known elevation can be in cloud or above the freezing level.
// The reason names the point and the hour (method.md).
func TestHazards(t *testing.T) {
	const (
		at       = "UKV sample synthetic-summit at 2026-10-20T08:00:00Z: summit "
		cloud    = at + "in cloud"
		freezing = at + "above freezing level"
	)
	for _, tc := range []struct {
		name, kind, reference                 string
		elevation, orography, cloud, freezing *float64
		want                                  string
	}{
		{"at the cloud base above ground", "summit", "above_ground", val(700), val(500), val(200), nil, cloud},
		{"under the cloud base above ground", "summit", "above_ground", val(699), val(500), val(200), nil, ""},
		{"ground of unknown height", "summit", "above_ground", val(2000), nil, val(200), nil, ""},
		{"at the cloud base above sea level", "summit", "mean_sea_level", val(700), val(500), val(700), nil, cloud},
		{"under the cloud base above sea level", "summit", "mean_sea_level", val(699), nil, val(700), nil, ""},
		{"cloud base without a reference", "summit", "unknown", val(2000), val(500), val(0), nil, ""},
		{"at the freezing level", "summit", "above_ground", val(750), val(500), nil, val(750), ""},
		{"above the freezing level", "summit", "above_ground", val(751), val(500), nil, val(750), freezing},
		{"both", "summit", "above_ground", val(751), val(500), val(200), val(750), cloud + "; " + freezing},
		{"elevation unknown", "summit", "above_ground", nil, val(500), val(0), val(0), ""},
		{"walk start", "walk_start", "above_ground", val(2000), val(500), val(0), val(0), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, q := walkStart(t)
			p := &d.Points[0]
			p.Kind, p.CloudReference, p.Elevation, p.Orography = tc.kind, tc.reference, tc.elevation, tc.orography
			p.Hours[0].Cloud, p.Hours[0].Freezing = tc.cloud, tc.freezing
			if _, got := q.of(d); got != tc.want {
				t.Errorf("%q, want %q", got, tc.want)
			}
		})
	}
}
