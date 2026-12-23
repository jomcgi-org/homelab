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

const ukvFill = 9.96921e36 // the netCDF default fill

var (
	ukvTestWalk = walk{ID: "walk-a", Lat: 57.05, Lon: -4.2}
	ukvTestRun  = time.Date(2026, 12, 2, 3, 0, 0, 0, time.UTC)
)

// flat is a 5 x 5 grid of one value.
func flat(v float32) [][]float32 {
	g := make([][]float32, 5)
	for j := range g {
		g[j] = []float32{v, v, v, v, v}
	}
	return g
}

// serveUKV serves one 5 x 5 file per field around ukvTestWalk, the same file
// for every step. A key of the form "PT0010H00M-<field>" replaces one step; a
// nil grid there makes that file missing. Unlisted fields default to sound
// values: orography 250 m, wind 5 m/s, gust 9 m/s, no cloud, freezing level
// 300 m above ground.
func serveUKV(t *testing.T, fields map[string][][]float32) ukvSource {
	t.Helper()
	x, y := ukvProj.forward(ukvTestWalk.Lat, ukvTestWalk.Lon)
	x0, y0 := float32(math.Round(x/2000)*2000-4000), float32(math.Round(y/2000)*2000-4000)
	var xs, ys []float32
	for k := range 5 {
		xs = append(xs, x0+float32(2000*k))
		ys = append(ys, y0+float32(2000*k))
	}
	files := map[string][][]float32{
		ukvOrography:        flat(250),
		"wind_speed_at_10m": flat(5),
		"wind_gust_at_10m":  flat(9),
		"height_AGL_at_cloud_base_where_cloud_cover_2p5_oktas": flat(float32(math.NaN())),
		"height_AGL_at_freezing_level":                         flat(300),
	}
	for name, values := range fields {
		files[name] = values
	}
	dir := t.TempDir()
	for name, values := range files {
		if values != nil {
			writeField(t, filepath.Join(dir, name+".nc"), "field", xs, ys, values)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, key, _ := strings.Cut(r.URL.Path, "Z-") // "PT0010H00M-<field>.nc"
		key = strings.TrimSuffix(key, ".nc")
		_, name, _ := strings.Cut(key, "-")
		values, step := files[key]
		switch {
		case step && values == nil:
			w.WriteHeader(http.StatusForbidden)
		case step:
			http.ServeFile(w, r, filepath.Join(dir, key+".nc"))
		case files[name] != nil:
			http.ServeFile(w, r, filepath.Join(dir, name+".nc"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return ukvSource{base: srv.URL + "/", hc: srv.Client(), dir: t.TempDir()}
}

func TestBuildSummitsSamplesWalkStarts(t *testing.T) {
	inside := ukvTestWalk
	run := ukvTestRun
	now := run.Add(4*time.Hour + 30*time.Minute)
	// T+10 freezing level is missing; the other steps share one file per field.
	src := serveUKV(t, map[string][][]float32{"PT0010H00M-height_AGL_at_freezing_level": nil})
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
	if d.Fixture || len(d.Points) != 1 || len(d.Omissions) != 0 {
		t.Fatalf("points: %+v, omissions: %+v", d.Points, d.Omissions)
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
		if *h.Wind != 18 || *h.Gust != 32.4 || h.Cloud != nil {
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
	if _, ok := raw["omissions"]; ok {
		t.Fatal("omissions in a sound snapshot")
	}
}

// A field that fails a check in one hour is null in every hour of the run,
// and the snapshot says why. The other fields keep their values.
func TestBuildSummitsOmitsFaultyFields(t *testing.T) {
	block := flat(5)
	block[0][0], block[0][1] = ukvFill, ukvFill // not the sampled cell
	both := "gust below wind at 1 of 1 sampled points"
	for _, tc := range []struct {
		name    string
		fields  map[string][][]float32
		omitted map[string]string // field to a part of its reason
	}{
		{
			"fill block in the wind of one hour",
			map[string][][]float32{"PT0010H00M-wind_speed_at_10m": block},
			map[string]string{"wind_kmh": "2 fill cells where the model has ground at 2026-12-02T13:00:00Z"},
		},
		{
			"gust all fill",
			map[string][][]float32{"wind_gust_at_10m": flat(ukvFill)},
			map[string]string{"gust_kmh": "25 fill cells where the model has ground at 2026-12-02T07:00:00Z"},
		},
		{
			"gust below wind",
			map[string][][]float32{"wind_gust_at_10m": flat(4)},
			map[string]string{"wind_kmh": both + " at 2026-12-02T07:00:00Z", "gust_kmh": both},
		},
		{
			"gust below wind in one hour",
			map[string][][]float32{"PT0054H00M-wind_speed_at_10m": flat(12)},
			map[string]string{"wind_kmh": both + " at 2026-12-04T09:00:00Z", "gust_kmh": both},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var payload []byte
			var err error
			lines := warned(func() {
				payload, err = buildSummits(serveUKV(t, tc.fields), []walk{ukvTestWalk}, ukvTestRun, ukvTestRun.Add(4*time.Hour))
			})
			if err != nil {
				t.Fatal(err)
			}
			for field := range tc.omitted {
				if strings.Count(lines, " omits "+field+": ") != 1 {
					t.Errorf("the log agent does not export the omission of %s once: %q", field, lines)
				}
			}
			d, err := summits.Parse(payload)
			if err != nil {
				t.Fatal(err)
			}
			if len(d.Omissions) != len(tc.omitted) {
				t.Fatalf("omissions: %+v", d.Omissions)
			}
			for _, o := range d.Omissions {
				if part, ok := tc.omitted[o.Field]; !ok || !strings.Contains(o.Reason, part) {
					t.Fatalf("omission: %+v", o)
				}
			}
			_, noWind := tc.omitted["wind_kmh"]
			_, noGust := tc.omitted["gust_kmh"]
			hours := d.Points[0].Hours
			if len(hours) != 51 {
				t.Fatalf("hours: %d", len(hours))
			}
			for _, h := range hours {
				if noWind != (h.Wind == nil) || noGust != (h.Gust == nil) || h.Freezing == nil || *h.Freezing != 550 {
					t.Fatalf("hour: %+v", h)
				}
			}
		})
	}
	// A faulty orography stops the run: every sample depends on it.
	src := serveUKV(t, map[string][][]float32{ukvOrography: block})
	if _, err := buildSummits(src, []walk{ukvTestWalk}, ukvTestRun, ukvTestRun); err == nil || !strings.Contains(err.Error(), "fill cells") {
		t.Fatal("published on a faulty orography:", err)
	}
}

// One sound field is worth a publication. A run without one must not replace the last
// snapshot, whose values are of use for 12 hours.
func TestUKVRunNeedsAValue(t *testing.T) {
	cells := [4]float32{5, 9, 100, 300} // in the order of ukvFields
	faulty, empty := flat(5), flat(float32(math.NaN()))
	faulty[0][0] = ukvFill // not the sampled cell
	// The run has the files of T+12 and T+54. In the other fields they are:
	for name, others := range map[string][2][][]float32{"faulty at T+54": {flat(5), faulty}, "empty": {empty, empty}} {
		for sound := range len(cells) + 1 { // the last is no field
			files := map[string][][]float32{}
			for k, field := range ukvFields {
				grids := others
				if k == sound {
					grids = [2][][]float32{flat(cells[k]), nil} // one value in the run
				}
				for step := 12; step <= ukvHorizon; step++ {
					_, key, _ := strings.Cut(ukvKey("", ukvTestRun, step, field), "Z-")
					files[strings.TrimSuffix(key, ".nc")] = map[int][][]float32{12: grids[0], ukvHorizon: grids[1]}[step]
				}
			}
			payload, err := buildSummits(serveUKV(t, files), []walk{ukvTestWalk}, ukvTestRun, ukvTestRun.Add(12*time.Hour))
			if sound == len(cells) {
				if err == nil {
					t.Errorf("each field is %s: published %s", name, payload)
				}
				continue
			}
			if err != nil {
				t.Errorf("only %s is sound, the others are %s: %v", ukvFields[sound], name, err)
				continue
			}
			d, err := summits.Parse(payload)
			if err != nil {
				t.Fatal(err)
			}
			h := d.Points[0].Hours[0]
			for k, value := range []*float64{h.Wind, h.Gust, h.Cloud, h.Freezing} {
				if (value != nil) != (k == sound) {
					t.Errorf("only %s is sound, the others are %s: published %s", ukvFields[sound], name, payload)
				}
			}
		}
	}
}

// smooth is a field with the same mean step along both axes.
func smooth(ny, nx int) [][]float32 {
	g := make([][]float32, ny)
	for j := range g {
		g[j] = make([]float32, nx)
		for i := range g[j] {
			g[j][i] = float32((i-nx/2)*(i-nx/2)+(j-ny/2)*(j-ny/2)) / 64
		}
	}
	return g
}

// lostLayout is what a decode gives when it loses the chunk layout: the
// chunks in storage order, padding included, read as one row-major stream
// and cut to the grid size.
func lostLayout(values [][]float32, chunk int, pad float32) [][]float32 {
	ny, nx := len(values), len(values[0])
	var stream []float32
	for cj := 0; cj < ny; cj += chunk {
		for ci := 0; ci < nx; ci += chunk {
			for j := cj; j < cj+chunk; j++ {
				for i := ci; i < ci+chunk; i++ {
					if j < ny && i < nx {
						stream = append(stream, values[j][i])
					} else {
						stream = append(stream, pad)
					}
				}
			}
		}
	}
	out := make([][]float32, ny)
	for j := range out {
		out[j] = stream[j*nx : (j+1)*nx]
	}
	return out
}

func TestFaultFindsLostLayout(t *testing.T) {
	sound := &ukvGrid{values: smooth(100, 100)}
	if why := sound.fault(sound); why != "" {
		t.Fatal("sound field:", why)
	}
	// The provider pads wind chunks with the default fill and cloud-base
	// chunks with NaN.
	filled := &ukvGrid{values: lostLayout(sound.values, 32, ukvFill)}
	if why := filled.fault(sound); !strings.Contains(why, "fill cells where the model has ground") {
		t.Fatal("fill padding:", why)
	}
	nan := &ukvGrid{values: lostLayout(sound.values, 32, float32(math.NaN()))}
	if why := nan.fault(sound); !strings.Contains(why, "rows are not smooth") {
		t.Fatal("NaN padding:", why)
	}
	if why := nan.fault(nil); !strings.Contains(why, "rows are not smooth") {
		t.Fatal("orography check:", why)
	}
	// Missing cells are not a fault: NaN anywhere, and fill where the
	// orography is missing too.
	gaps := &ukvGrid{values: smooth(100, 100)}
	sea := &ukvGrid{values: smooth(100, 100)}
	gaps.values[3][4], gaps.values[5][6] = float32(math.NaN()), ukvFill
	sea.values[5][6] = float32(math.NaN())
	if why := gaps.fault(sea); why != "" {
		t.Fatal("missing cells:", why)
	}
	if why := gaps.fault(sound); !strings.Contains(why, "1 fill cells") {
		t.Fatal("fill on ground:", why)
	}
}

// testdata/ukv_wind_layout.nc has the layout of a provider
// wind_speed_at_10m file: one float32 field in deflated chunks that do not
// divide the grid (16 x 16 on 40 x 50), and an object header that holds the
// Datatype message after the Data Layout message. netCDF4-python 1.7.1
// (HDF5 1.14.2) wrote the file. A script then moved the Datatype message and
// set the header checksum again. netCDF-C 4.10.1 reads the result as written.
// Cell (j, i) holds ((i-25)^2 + (j-20)^2) / 64.
//
// The pinned go-native-netcdf drops the chunk layout for this header order
// and returns 1,977 wrong cells of 2,000 (HOME-1194).
// bazel/patches/go_native_netcdf_chunk_layout.patch corrects it; this test
// fails without the patch.
func TestDecodeUKVProviderLayout(t *testing.T) {
	g, err := decodeUKV("testdata/ukv_wind_layout.nc")
	if err != nil {
		t.Fatal(err)
	}
	if len(g.y) != 40 || len(g.x) != 50 || g.x[0] != -150000 || g.y[1] != 202000 {
		t.Fatalf("grid: %d x %d", len(g.y), len(g.x))
	}
	wrong := 0
	for j, row := range g.values {
		for i, v := range row {
			if v != float32((i-25)*(i-25)+(j-20)*(j-20))/64 {
				wrong++
			}
		}
	}
	if wrong != 0 {
		t.Fatalf("%d of 2000 cells are wrong: the decode lost the chunk layout", wrong)
	}
	if why := g.fault(nil); why != "" {
		t.Fatal(why)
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
