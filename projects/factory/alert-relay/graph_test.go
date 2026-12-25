package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// The window of each test graph is 06:00 to 12:00 UTC.
var windowEnd = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

type testSeries struct {
	labels map[string]string
	// value gives the sample of each minute. NaN gives none.
	value func(minute float64) float64
}

// graphOf sends an alert through the query and the drawing.
func graphOf(t *testing.T, a alert, lines ...testSeries) []byte {
	t.Helper()
	type row struct {
		Metric map[string]string `json:"metric"`
		Values [][2]any          `json:"values"`
	}
	var rows []row
	for _, l := range lines {
		r := row{Metric: l.labels}
		for m := range 361 {
			if v := l.value(float64(m)); !math.IsNaN(v) {
				r.Values = append(r.Values, [2]any{windowEnd.Unix() - 21600 + int64(m)*60, fmt.Sprint(v)})
			}
		}
		rows = append(rows, r)
	}
	prom := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"resultType": "matrix", "result": rows}})
	}))
	defer prom.Close()
	got, err := (&relay{client: prom.Client(), prometheus: prom.URL}).graph(context.Background(), a, windowEnd)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func pod(name string) map[string]string {
	return map[string]string{"namespace": "factory", "pod": name}
}

func thresholdGraph(t *testing.T) []byte {
	return graphOf(t, alert{
		Labels:      map[string]string{"alertname": "VolumeAlmostFull", "namespace": "factory", "pod": "store-0"},
		Annotations: map[string]string{"graph_title": "Used space of the volume", "graph_unit": "%", "threshold": "85"},
		StartsAt:    windowEnd.Add(-50 * time.Minute),
	}, testSeries{pod("store-0"), func(m float64) float64 { return 61 + m/12 + 2*math.Sin(m/25) }})
}

func fiveGraph(t *testing.T) []byte {
	var lines []testSeries
	for i, name := range []string{"api-0", "api-1", "api-2", "api-3", "api-4"} {
		lines = append(lines, testSeries{pod(name), func(m float64) float64 {
			v := 0.21 + 0.06*float64(i) + 0.03*math.Sin(m/20+float64(i))
			if name == "api-2" {
				v += 1.4 / (1 + math.Exp((290-m)/9))
			}
			return v
		}})
	}
	return graphOf(t, alert{
		Labels:      map[string]string{"alertname": "SlowRequests", "namespace": "factory", "pod": "api-2"},
		Annotations: map[string]string{"graph_title": "Latency p95 of the API", "graph_unit": "s", "threshold": "1"},
		StartsAt:    windowEnd.Add(-60 * time.Minute),
	}, lines...)
}

// No annotation names the graph, and no label of the alert picks a series.
func threeGraph(t *testing.T) []byte {
	return graphOf(t, alert{
		Labels:   map[string]string{"alertname": "QueueGrows"},
		StartsAt: windowEnd.Add(-3 * time.Hour),
	},
		testSeries{map[string]string{"queue": "retry"}, func(m float64) float64 { return 3000 + 900*math.Sin(m/40) }},
		testSeries{map[string]string{"queue": "author"}, func(m float64) float64 { return 2000 + 51*m }},
		testSeries{map[string]string{"queue": "review"}, func(m float64) float64 { return 9000 - 12*m + 400*math.Sin(m/15) }})
}

// The series ends early, and its last value is close to the threshold.
func longGraph(t *testing.T) []byte {
	labels := map[string]string{"container": "factory-discord-bridge", "namespace": "factory", "pod": "factory-discord-bridge-0"}
	return graphOf(t, alert{
		Labels: labels,
		Annotations: map[string]string{
			"graph_title": "Memory of the container as a part of its limit, without the page cache",
			"graph_unit":  "%", "threshold": "90",
		},
		StartsAt: windowEnd.Add(-40 * time.Minute),
	}, testSeries{labels, func(m float64) float64 {
		if m > 325 {
			return math.NaN()
		}
		return 52 + m/8.3 + 1.5*math.Sin(m/8)
	}})
}

func decode(t *testing.T, raw []byte) image.Image {
	t.Helper()
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	return img
}

func TestGraphGolden(t *testing.T) {
	for name, draw := range map[string]func(*testing.T) []byte{
		"threshold": thresholdGraph, "five": fiveGraph, "three": threeGraph, "long": longGraph,
	} {
		t.Run(name, func(t *testing.T) {
			got, file := draw(t), "testdata/"+name+".png"
			if os.Getenv("UPDATE_GOLDEN") == "1" {
				if err := os.WriteFile(file, got, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(decode(t, want), decode(t, got)) {
				t.Fatalf("graph differs from %s. The new image as base64:\n%s", file, base64.StdEncoding.EncodeToString(got))
			}
		})
	}
}

// find gives each place where the image has the text in this colour, with each
// unit as 2 by 2 pixels.
func find(img image.Image, text string, c color.RGBA) (places []image.Point) {
	size := img.Bounds().Size()
	inked := make([]bool, size.X*size.Y)
	for i := range inked {
		inked[i] = color.RGBAModel.Convert(img.At(i%size.X, i/size.X)) == c
	}
	at := func(x0, y0 int) bool {
		for i, r := range text {
			for y := range 26 {
				for x := range 12 {
					want := glyphs[int(r-32)*13+y/2]&(128>>(x/2)) != 0
					if inked[(y0+y)*size.X+x0+12*i+x] != want {
						return false
					}
				}
			}
		}
		return true
	}
	for y := range size.Y - 25 {
		for x := range size.X - 12*len(text) + 1 {
			if at(x, y) {
				places = append(places, image.Pt(x, y))
			}
		}
	}
	return places
}

func TestGraphSaysWhatItShows(t *testing.T) {
	p, err := parseRoles(rolesJSON)
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		raw       []byte
		ink, ink2 []string
	}{
		"the unit is on each value": {
			thresholdGraph(t),
			[]string{"Used space of the volume", "start", "92.93 %", "namespace=factory, pod=store-0"},
			[]string{"6 h, UTC", "92.93 %", "61 %", "threshold 85 %", "06:00", "08:00", "10:00", "12:00"},
		},
		"the key names the series of the alert": {
			fiveGraph(t), []string{"namespace=factory, pod=api-2", "and 4 other series"}, []string{"threshold 1 s"},
		},
		"no annotation": {
			threeGraph(t), []string{"QueueGrows", "20,360", "queue=author", "queue=retry", "queue=review"}, []string{"20,360", "2,000"},
		},
		"long text ends in the image": {
			longGraph(t),
			[]string{"Memory of the container as a part of its limit, w...", "container=factory-discord-bridge, namespace=factory, po..."},
			[]string{"6 h, UTC", "threshold 90 %"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			img := decode(t, tc.raw)
			for _, text := range tc.ink {
				if len(find(img, text, p.ink)) != 1 {
					t.Errorf("%q is not in the image in ink", text)
				}
			}
			for _, text := range tc.ink2 {
				if len(find(img, text, p.ink2)) != 1 {
					t.Errorf("%q is not in the image in the second ink", text)
				}
			}
			for y := range img.Bounds().Dy() {
				for x := range 2 * margin {
					if r, g, b, _ := img.At(759-x, y).RGBA(); min(r, g, b) != 0xffff {
						t.Fatalf("the right margin is not empty at %d, %d", 759-x, y)
					}
				}
			}
		})
	}
}

// The label of the threshold takes the end of its line that no series and no
// start line crosses.
func TestThresholdLabelIsFree(t *testing.T) {
	p, err := parseRoles(rolesJSON)
	if err != nil {
		t.Fatal(err)
	}
	limit := func(value func(float64) float64, started time.Duration) []byte {
		return graphOf(t, alert{
			Annotations: map[string]string{"graph_unit": "%", "threshold": "90"}, StartsAt: windowEnd.Add(-started),
		}, testSeries{pod("store-0"), value})
	}
	steady := func(v float64) func(float64) float64 { return func(float64) float64 { return v } }
	until := func(end float64, value func(float64) float64) func(float64) float64 {
		return func(m float64) float64 {
			if m > end {
				return math.NaN()
			}
			return value(m)
		}
	}
	for name, tc := range map[string]struct {
		raw   []byte
		text  string
		right bool
		now   string
	}{
		"threshold":             {thresholdGraph(t), "threshold 85 %", false, "92.93 %"},
		"five":                  {fiveGraph(t), "threshold 1 s", false, "1.757 s"},
		"long":                  {longGraph(t), "threshold 90 %", false, "91.48 %"},
		"no line at either end": {limit(steady(40), 3*time.Hour), "threshold 90 %", false, "40 %"},
		"a series falls through the threshold": {
			limit(func(m float64) float64 { return 91 - m*m/2800 }, 6*time.Hour), "threshold 90 %", true, "44.71 %",
		},
		"the start line is at the left end": {limit(steady(40), 5*time.Hour), "threshold 90 %", true, "40 %"},
		// The last value would stand on the label.
		"the series ends before the left label": {limit(until(1, func(m float64) float64 { return 40 + 51*m }), 3*time.Hour), "threshold 90 %", false, "91 %"},
		"the series ends before the right label": {
			limit(until(240, func(m float64) float64 { return 91 - 50*math.Sin(m*math.Pi/240) }), 5*time.Hour),
			"threshold 90 %", true, "91 %",
		},
	} {
		t.Run(name, func(t *testing.T) {
			img := decode(t, tc.raw)
			places := find(img, tc.text, p.ink2)
			if len(places) != 1 {
				t.Fatalf("%q is in the image %d times", tc.text, len(places))
			}
			if right := places[0].X > img.Bounds().Dx()/2; right != tc.right {
				t.Errorf("the label is at the right end: %t, want %t", right, tc.right)
			}
			if len(find(img, tc.now, p.ink)) != 1 {
				t.Errorf("the last value %q cannot be read", tc.now)
			}
			// The box has a white edge of one unit.
			box := image.Rect(-2, -2, 12*len(tc.text)+2, 28).Add(places[0])
			for y := box.Min.Y; y < box.Max.Y; y++ {
				for x := box.Min.X; x < box.Max.X; x++ {
					c := color.RGBAModel.Convert(img.At(x, y)).(color.RGBA)
					if slices.Contains([]color.RGBA{p.ink, p.focal, p.comparison, p.third, p.context}, c) {
						t.Fatalf("a line crosses the label at %d, %d", x, y)
					}
				}
			}
		})
	}
}

func TestFocalFirst(t *testing.T) {
	named := func(name string, labels map[string]string) series { return series{name: name, labels: labels} }
	lines := []series{
		named("c", map[string]string{"pod": "x", "ns": "factory"}),
		named("b", map[string]string{"pod": "y", "ns": "factory"}),
		named("a", map[string]string{"pod": "y", "ns": "other"}),
	}
	for _, tc := range []struct {
		alert map[string]string
		want  string
	}{
		{map[string]string{"pod": "x", "ns": "factory"}, "cab"},
		{map[string]string{"pod": "y", "ns": "factory"}, "bac"},
		{map[string]string{"ns": "factory"}, "bac"}, // a tie of b and c
		{nil, "abc"},
	} {
		var got string
		for _, s := range focalFirst(lines, tc.alert) {
			got += s.name
		}
		if got != tc.want {
			t.Errorf("%v: got %s, want %s", tc.alert, got, tc.want)
		}
	}
}

func TestNumber(t *testing.T) {
	for v, want := range map[float64]string{
		0: "0", 90: "90", 0.123456: "0.1235", 1.7568: "1.757", 999: "999", -999: "-999", 999.96: "1,000",
		2000: "2,000", 20360: "20,360", 123456: "123,500", 999900: "999,900", -1234.5: "-1,234", 0.00001234: "0.00001234", 999999: "1e+06", 1234567: "1.235e+06",
	} {
		if got := number(v); got != want {
			t.Errorf("%v: got %s, want %s", v, got, want)
		}
	}
}

// Extreme values and long units must not stop the graph of an alert.
func TestGraphAlwaysDraws(t *testing.T) {
	unit := strings.Repeat("requests ", 20)
	for _, values := range [][2]float64{{0, 0}, {-math.MaxFloat64, math.MaxFloat64}, {1e-300, 2e-300}} {
		for _, limit := range []string{"", "no number", "NaN", "0", "1e300"} {
			graphOf(t, alert{Annotations: map[string]string{"graph_unit": unit, "threshold": limit}, StartsAt: windowEnd},
				testSeries{nil, func(m float64) float64 { return values[int(m)%2] }},
				testSeries{pod("late"), func(m float64) float64 {
					if m < 360 {
						return math.NaN()
					}
					return values[1]
				}})
		}
	}
}

func TestRolesMatchTheDesignSystem(t *testing.T) {
	want, err := os.ReadFile("../../shared/design-system/tokens/survey/tokens.flat.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(want, rolesJSON) {
		t.Fatal("roles.json differs from projects/shared/design-system/tokens/survey/tokens.flat.json. Copy that file over it.")
	}
}

func TestRolesHaveColours(t *testing.T) {
	if _, err := parseRoles(rolesJSON); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"ink", "ink2", "hairline", "context", "focal", "comparison", "third"} {
		for _, bad := range []any{nil, "", "red", "14181f", "#fff", "#14181g", "#14181f00"} {
			var roles map[string]any
			if err := json.Unmarshal(rolesJSON, &roles); err != nil {
				t.Fatal(err)
			}
			if bad == nil {
				delete(roles, name)
			} else {
				roles[name] = map[string]any{"light": bad}
			}
			raw, err := json.Marshal(roles)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := parseRoles(raw); err == nil || !strings.Contains(err.Error(), "role "+name+" ") {
				t.Errorf("%s as %v: got error %v", name, bad, err)
			}
		}
	}
}
