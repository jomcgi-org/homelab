package main

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/batchatco/go-native-netcdf/netcdf"
	"github.com/batchatco/go-native-netcdf/netcdf/api"
	"github.com/batchatco/go-native-netcdf/netcdf/util"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/summits"
)

// UKV standard grid projection, as the provider files declare it.
var ukvProj = newLAEA(6378137, 6356752.314140356, 54.9, -2.5)

func TestLAEAMatchesEPSGExample(t *testing.T) {
	// EPSG Guidance Note 7-2, ETRS89-LAEA (EPSG:3035) on GRS 1980: 50 N, 5 E
	// is E 3962799.45, N 2999718.85 with false origin 4321000, 3210000.
	p := newLAEA(6378137, 6356752.314140356, 52, 10)
	x, y := p.forward(50, 5)
	if math.Abs(x+4321000-3962799.45) > 0.01 || math.Abs(y+3210000-2999718.85) > 0.01 {
		t.Fatalf("forward = %.2f, %.2f", x+4321000, y+3210000)
	}
	lat, lon := p.inverse(x, y)
	if math.Abs(lat-50) > 1e-8 || math.Abs(lon-5) > 1e-8 {
		t.Fatalf("inverse = %v, %v", lat, lon)
	}
	for _, c := range [][2]float64{{54.9, -2.5}, {60.8127, -0.7508}, {54.6354, -8.5661}} {
		x, y := ukvProj.forward(c[0], c[1])
		lat, lon := ukvProj.inverse(x, y)
		if math.Abs(lat-c[0]) > 1e-8 || math.Abs(lon-c[1]) > 1e-8 {
			t.Fatalf("round trip %v = %v, %v", c, lat, lon)
		}
	}
}

// writeField writes one provider-shaped HDF5 file: the projection variable,
// both axes and one 2-D field.
func writeField(t *testing.T, path, name string, xs, ys []float32, values [][]float32) {
	t.Helper()
	w, err := netcdf.OpenWriter(path, netcdf.KindHDF5)
	if err != nil {
		t.Fatal(err)
	}
	empty, _ := util.NewOrderedMap(nil, nil)
	proj, _ := util.NewOrderedMap(
		[]string{"semi_major_axis", "semi_minor_axis", "latitude_of_projection_origin", "longitude_of_projection_origin", "false_easting", "false_northing"},
		map[string]any{"semi_major_axis": 6378137.0, "semi_minor_axis": 6356752.314140356, "latitude_of_projection_origin": 54.9, "longitude_of_projection_origin": -2.5, "false_easting": 0.0, "false_northing": 0.0},
	)
	for _, v := range []struct {
		name string
		vr   api.Variable
	}{
		{"lambert_azimuthal_equal_area", api.Variable{Values: []int32{0}, Dimensions: []string{"one"}, Attributes: proj}},
		{"projection_x_coordinate", api.Variable{Values: xs, Dimensions: []string{"projection_x_coordinate"}, Attributes: empty}},
		{"projection_y_coordinate", api.Variable{Values: ys, Dimensions: []string{"projection_y_coordinate"}, Attributes: empty}},
		{name, api.Variable{Values: values, Dimensions: []string{"projection_y_coordinate", "projection_x_coordinate"}, Attributes: empty}},
	} {
		if err := w.AddVar(v.name, v.vr); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestBuildSummitsSamplesWalkStarts(t *testing.T) {
	inside := walk{ID: "walk-a", Lat: 57.05, Lon: -4.2}
	x, y := ukvProj.forward(inside.Lat, inside.Lon)
	x0, y0 := float32(math.Round(x/2000)*2000-4000), float32(math.Round(y/2000)*2000-4000)
	var xs, ys []float32
	for k := range 5 {
		xs = append(xs, x0+float32(2000*k))
		ys = append(ys, y0+float32(2000*k))
	}
	grid := func(v float32) [][]float32 {
		g := make([][]float32, 5)
		for j := range g {
			g[j] = []float32{v, v, v, v, v}
		}
		return g
	}
	dir := t.TempDir()
	files := map[string][][]float32{
		ukvOrography:        grid(250),
		"wind_speed_at_10m": grid(5),
		"wind_gust_at_10m":  grid(9.96921e36), // the netCDF default fill
		"height_AGL_at_cloud_base_where_cloud_cover_2p5_oktas": grid(float32(math.NaN())),
		"height_AGL_at_freezing_level":                         grid(300),
	}
	for name, values := range files {
		writeField(t, filepath.Join(dir, name+".nc"), "field", xs, ys, values)
	}
	run := time.Date(2026, 12, 2, 3, 0, 0, 0, time.UTC)
	now := run.Add(4*time.Hour + 30*time.Minute)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// T+10 freezing level is missing; the other steps share one file per field.
		if strings.Contains(r.URL.Path, "PT0010H00M-height_AGL_at_freezing_level") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		for name := range files {
			if strings.HasSuffix(r.URL.Path, "-"+name+".nc") {
				http.ServeFile(w, r, filepath.Join(dir, name+".nc"))
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	src := ukvSource{base: srv.URL + "/", hc: srv.Client(), dir: t.TempDir()}
	walks := []walk{inside, {ID: "walk-outside", Lat: 60.5, Lon: -1.2}}
	if key := ukvKey(ukvBase, run, 0, ukvOrography); key != ukvBase+"20261202T0300Z/20261202T0300Z-PT0000H00M-height_of_orography.nc" {
		t.Fatal(key)
	}
	payload, err := buildSummits(src, walks, run, now)
	if err != nil {
		t.Fatal(err)
	}
	d, err := summits.Parse(payload)
	if err != nil {
		t.Fatal(err)
	}
	if d.Fixture || len(d.Points) != 1 {
		t.Fatalf("points: %+v", d.Points)
	}
	p := d.Points[0]
	if p.ID != "walk-a:start" || p.WalkID != "walk-a" || p.Kind != "walk_start" || p.Lat != inside.Lat || p.Lon != inside.Lon || p.CloudReference != "above_ground" || *p.Orography != 250 || p.Elevation != nil {
		t.Fatalf("point: %+v", p)
	}
	if math.Abs(p.SampleLat-p.Lat) > 0.02 || math.Abs(p.SampleLon-p.Lon) > 0.02 {
		t.Fatalf("sample cell %v, %v", p.SampleLat, p.SampleLon)
	}
	// T+4 (the current hour) through T+54.
	if len(p.Hours) != 51 || !p.Hours[0].ValidAt.Equal(run.Add(4*time.Hour)) || !p.Hours[50].ValidAt.Equal(run.Add(54*time.Hour)) {
		t.Fatalf("hours: %d", len(p.Hours))
	}
	for _, h := range p.Hours {
		if *h.Wind != 18 || h.Gust != nil || h.Cloud != nil {
			t.Fatalf("hour: %+v", h)
		}
		missing := h.ValidAt.Equal(run.Add(10 * time.Hour))
		if missing != (h.Freezing == nil) || (!missing && *h.Freezing != 550) {
			t.Fatalf("freezing level at %v", h.ValidAt)
		}
	}
	var raw map[string]any
	if json.Unmarshal(payload, &raw) != nil || raw["source"] != summits.Source || raw["license_uri"] != summits.License {
		t.Fatal("provenance")
	}
}

func TestLatestRunNeedsEveryFinalFile(t *testing.T) {
	now := time.Date(2026, 12, 2, 10, 20, 0, 0, time.UTC)
	seen := map[string]bool{}
	src := ukvSource{base: ukvBase, head: func(url string) (bool, error) {
		seen[url] = true
		// The 09Z run is not complete; the 06Z run is.
		return strings.Contains(url, "/20261202T0600Z/"), nil
	}}
	run, err := src.latestRun(now)
	if err != nil || !run.Equal(time.Date(2026, 12, 2, 6, 0, 0, 0, time.UTC)) {
		t.Fatal(run, err)
	}
	if !seen[ukvKey(ukvBase, run, 54, "height_AGL_at_freezing_level")] {
		t.Fatal("final freezing-level file not checked")
	}
	src.head = func(string) (bool, error) { return false, nil }
	if _, err := src.latestRun(now); err == nil {
		t.Fatal("accepted no run")
	}
}
