package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"slices"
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

// ukvFile is one provider-shaped HDF5 file: the projection variable, both axes and one
// 2-D field. A change can put a fault in it.
func ukvFile(t *testing.T, xs, ys []float32, values [][]float32, changes ...func(vars map[string]api.Variable)) []byte {
	t.Helper()
	vars := map[string]api.Variable{
		"lambert_azimuthal_equal_area": {Values: []int32{0}, Dimensions: []string{"one"}, Attributes: ukvProjection(nil)},
		"projection_x_coordinate":      {Values: xs, Dimensions: []string{"projection_x_coordinate"}},
		"projection_y_coordinate":      {Values: ys, Dimensions: []string{"projection_y_coordinate"}},
		"field":                        {Values: values, Dimensions: []string{"projection_y_coordinate", "projection_x_coordinate"}},
	}
	for _, change := range changes {
		change(vars)
	}
	path := filepath.Join(t.TempDir(), "field.nc")
	w, err := netcdf.OpenWriter(path, netcdf.KindHDF5)
	if err != nil {
		t.Fatal(err)
	}
	for name, v := range vars {
		if v.Attributes == nil {
			v.Attributes, _ = util.NewOrderedMap(nil, nil)
		}
		if err := w.AddVar(name, v); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// ukvProjection has the attributes of the projection with some changes. A change to nil
// leaves the attribute out.
func ukvProjection(changes map[string]any) api.AttributeMap {
	attributes := map[string]any{"semi_major_axis": 6378137.0, "semi_minor_axis": 6356752.314140356, "latitude_of_projection_origin": 54.9, "longitude_of_projection_origin": -2.5, "false_easting": 0.0, "false_northing": 0.0}
	maps.Copy(attributes, changes)
	maps.DeleteFunc(attributes, func(_ string, value any) bool { return value == nil })
	m, _ := util.NewOrderedMap(slices.Collect(maps.Keys(attributes)), attributes)
	return m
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

// ukvSite answers with one 5 x 5 file per field around the start of w, the same
// file for every step. A key of the form "PT0010H00M-<field>" replaces one step; a
// nil grid there makes that file missing. Unlisted fields default to sound
// values: orography 250 m, wind 5 m/s, gust 9 m/s, no cloud, freezing level
// 300 m above ground.
func ukvSite(t *testing.T, w walk, fields map[string][][]float32) site {
	t.Helper()
	xs, ys := ukvAxes(w)
	grids := map[string][][]float32{
		ukvOrography:        flat(250),
		"wind_speed_at_10m": flat(5),
		"wind_gust_at_10m":  flat(9),
		"height_AGL_at_cloud_base_where_cloud_cover_2p5_oktas": flat(float32(math.NaN())),
		"height_AGL_at_freezing_level":                         flat(300),
	}
	maps.Copy(grids, fields)
	files := map[string][]byte{}
	for name, values := range grids {
		if files[name] = nil; values != nil {
			files[name] = ukvFile(t, xs, ys, values)
		}
	}
	return ukvFiles(files)
}

// ukvAxes are the axes of a grid of 5 x 5 cells with the start of w in the middle one.
func ukvAxes(w walk) (xs, ys []float32) {
	x, y := ukvProj.forward(w.Lat, w.Lon)
	for k := range 5 {
		xs = append(xs, float32(math.Round(x/2000)*2000)+float32(2000*(k-2)))
		ys = append(ys, float32(math.Round(y/2000)*2000)+float32(2000*(k-2)))
	}
	return xs, ys
}

// ukvFiles answers with the files of ukvSite.
func ukvFiles(files map[string][]byte) site {
	return func(path string) (int, []byte) {
		_, key, _ := strings.Cut(strings.TrimSuffix(path, ".nc"), "Z-") // "PT0010H00M-<field>"
		_, name, _ := strings.Cut(key, "-")
		body, step := files[key]
		switch {
		case step && body == nil:
			return http.StatusForbidden, nil
		case step:
			return http.StatusOK, body
		case files[name] != nil:
			return http.StatusOK, files[name]
		}
		return http.StatusNotFound, nil
	}
}

// serveUKV is a source with the files of ukvSite around ukvTestWalk.
func serveUKV(t *testing.T, fields map[string][][]float32) ukvSource {
	t.Helper()
	return ukvFrom(t, ukvSite(t, ukvTestWalk, fields))
}

// ukvSteps has the files of a few steps of s. The job leaves out the hours of the others,
// so a test that needs one hour decodes one.
func ukvSteps(s site, steps ...int) site {
	return func(path string) (int, []byte) {
		if !slices.ContainsFunc(steps, func(step int) bool { return strings.Contains(path, fmt.Sprintf("-PT%04dH00M-", step)) }) {
			return http.StatusNotFound, nil
		}
		return s(path)
	}
}

func ukvFrom(t *testing.T, s site) ukvSource {
	t.Helper()
	return ukvSource{base: "https://ukv.example/", hc: &http.Client{Transport: hosts{"ukv.example": s}}, dir: t.TempDir()}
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
	// A file name has the time of its values too.
	if key := ukvKey(ukvBase, run, 34, "wind_speed_at_10m"); key != ukvBase+"20261202T0300Z/20261203T1300Z-PT0034H00M-wind_speed_at_10m.nc" {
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

// Each walk start gets the values of the cell that holds it, whatever the direction of
// the axes. A start outside the grid gets no point.
func TestSummitsSampleTheNearestCell(t *testing.T) {
	const columns, rows = 9, 7
	sampled, outside := 0, 0
	for seed := range uint64(12) {
		rng := rand.New(rand.NewPCG(seed, 0))
		x, y := ukvProj.forward(55+5*rng.Float64(), -7+5*rng.Float64())
		axis := func(from float64, n int) (out []float32) {
			step := []int{2000, -2000}[rng.IntN(2)]
			for k := range n {
				out = append(out, float32(math.Round(from)+float64(step*k)))
			}
			return out
		}
		xs, ys := axis(x, columns), axis(y, rows)
		// The value of a field in cell n is first + n*step.
		field := func(first, step float32) []byte {
			grid := make([][]float32, rows)
			for n := range rows * columns {
				grid[n/columns] = append(grid[n/columns], first+step*float32(n))
			}
			return ukvFile(t, xs, ys, grid)
		}
		src := ukvFrom(t, ukvFiles(map[string][]byte{
			ukvOrography:                   field(10, 1),
			"PT0012H00M-wind_speed_at_10m": field(1, .5),
			"PT0012H00M-wind_gust_at_10m":  field(40, .5),
			"PT0012H00M-height_AGL_at_cloud_base_where_cloud_cover_2p5_oktas": field(100, 100),
			"PT0012H00M-height_AGL_at_freezing_level":                         field(1000, 1),
		}))
		var walks []walk
		cells := map[string]int{}
		for k := range 40 {
			w := walk{ID: fmt.Sprint(k)}
			x, y := float64(xs[0]+xs[columns-1])/2+20000*(rng.Float64()-.5), float64(ys[0]+ys[rows-1])/2+16000*(rng.Float64()-.5)
			w.Lat, w.Lon = ukvProj.inverse(x, y)
			walks = append(walks, w)
			for n := range rows * columns {
				if math.Abs(x-float64(xs[n%columns])) < 1000 && math.Abs(y-float64(ys[n/columns])) < 1000 {
					cells[w.ID] = n
				}
			}
		}
		payload, err := buildSummits(src, walks, ukvTestRun, ukvTestRun.Add(12*time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		d, err := summits.Parse(payload)
		if err != nil {
			t.Fatal(err)
		}
		if len(d.Points) != len(cells) {
			t.Fatalf("seed %d: %d points for %d walks inside the grid", seed, len(d.Points), len(cells))
		}
		sampled, outside = sampled+len(cells), outside+len(walks)-len(cells)
		for _, p := range d.Points {
			n, ok := cells[p.WalkID]
			if !ok || len(p.Hours) != 1 || !p.Hours[0].ValidAt.Equal(ukvTestRun.Add(12*time.Hour)) {
				t.Fatalf("seed %d: %+v, inside the grid: %t", seed, p, ok)
			}
			if x, y := ukvProj.forward(p.SampleLat, p.SampleLon); math.Hypot(x-float64(xs[n%columns]), y-float64(ys[n/columns])) > 2 {
				t.Errorf("seed %d: the sample point of walk %s is not cell %d: %+v", seed, p.WalkID, n, p)
			}
			h, v := p.Hours[0], float64(n)
			for name, values := range map[string][2]float64{
				"orography": {*p.Orography, 10 + v}, "wind": {*h.Wind, 3.6 * (1 + v/2)}, "gust": {*h.Gust, 3.6 * (40 + v/2)},
				"cloud base": {*h.Cloud, 100 + 100*v}, "freezing level": {*h.Freezing, 1010 + 2*v},
			} {
				if math.Abs(values[0]-values[1]) > 1e-6 {
					t.Errorf("seed %d, cell %d: %s %v, want %v", seed, n, name, values[0], values[1])
				}
			}
		}
	}
	if sampled < 100 || outside < 30 {
		t.Fatalf("%d walks inside the grids and %d outside", sampled, outside)
	}
}

// A value outside the limits of the connector is null. The connector refuses a whole
// snapshot for such a value, so one cell must not stop the run.
func TestUKVLimits(t *testing.T) {
	const cloud, freezing = "height_AGL_at_cloud_base_where_cloud_cover_2p5_oktas", "height_AGL_at_freezing_level"
	null := math.NaN()
	for _, tc := range []struct {
		field string
		cell  float32
		want  float64
	}{
		{"wind_speed_at_10m", 0, 0},
		{"wind_speed_at_10m", -0.1, null},
		{"wind_gust_at_10m", 138.88, 500},
		{"wind_gust_at_10m", 139, null},
		{cloud, 0, 0},
		{cloud, -1, null},
		{cloud, 20000, 20000},
		{cloud, 20001, null},
		// The ground is at 250 m.
		{freezing, -1250, -1000},
		{freezing, -1251, null},
		{freezing, 19750, 20000},
		{freezing, 19751, null},
		{freezing, float32(null), null},
		{ukvOrography, -500, -500},
		{ukvOrography, -501, null},
		{ukvOrography, 2000, 2000},
		{ukvOrography, 2001, null},
		{ukvOrography, float32(null), null},
	} {
		src := ukvFrom(t, ukvSteps(ukvSite(t, ukvTestWalk, map[string][][]float32{tc.field: flat(tc.cell)}), 0, 54))
		payload, err := buildSummits(src, []walk{ukvTestWalk}, ukvTestRun, ukvTestRun.Add(12*time.Hour))
		if err != nil {
			t.Errorf("%s %v: %v", tc.field, tc.cell, err)
			continue
		}
		d, err := summits.Parse(payload)
		if err != nil {
			t.Fatal(err)
		}
		p := d.Points[0]
		h := p.Hours[0]
		got := map[string]*float64{"wind_speed_at_10m": h.Wind, "wind_gust_at_10m": h.Gust, cloud: h.Cloud, freezing: h.Freezing, ukvOrography: p.Orography}[tc.field]
		if (got == nil) != math.IsNaN(tc.want) || got != nil && *got != tc.want {
			t.Errorf("%s %v: published %v, want %v", tc.field, tc.cell, got, tc.want)
		}
		// The provider gives the freezing level above the ground of the model.
		if p.Orography == nil && h.Freezing != nil {
			t.Errorf("%s %v: a freezing level of %v without a ground level", tc.field, tc.cell, *h.Freezing)
		}
	}
}

// A file that is not a field on the grid of the orography stops the run. Its values
// would be those of another place.
func TestFaultyUKVFileStopsTheRun(t *testing.T) {
	const projection, field = "lambert_azimuthal_equal_area", "field"
	xs, ys := ukvAxes(ukvTestWalk)
	moved := func(axis []float32, by, stretch float32) (out []float32) {
		for _, v := range axis {
			out = append(out, axis[0]+by+(v-axis[0])*stretch)
		}
		return out
	}
	narrow := flat(5)
	for j := range narrow {
		narrow[j] = narrow[j][:4]
	}
	column := [][]float32{{5}, {5}, {5}, {5}, {5}}
	declare := func(changes map[string]any) func(map[string]api.Variable) {
		return func(vars map[string]api.Variable) {
			v := vars[projection]
			v.Attributes = ukvProjection(changes)
			vars[projection] = v
		}
	}
	sound := ukvSteps(ukvSite(t, ukvTestWalk, nil), 0, 54)
	for name, tc := range map[string]struct {
		file []byte
		want string
	}{
		"cells to the east":      {ukvFile(t, moved(xs, 2000, 1), ys, flat(5)), "grid differs from orography"},
		"cells to the north":     {ukvFile(t, xs, moved(ys, 2000, 1), flat(5)), "grid differs from orography"},
		"wide cells":             {ukvFile(t, moved(xs, 0, 2), ys, flat(5)), "grid differs from orography"},
		"high cells":             {ukvFile(t, xs, moved(ys, 0, 2), flat(5)), "grid differs from orography"},
		"a column less":          {ukvFile(t, xs[:4], ys, narrow), "grid differs from orography"},
		"a row less":             {ukvFile(t, xs, ys[:4], flat(5)[:4]), "grid differs from orography"},
		"another centre":         {ukvFile(t, xs, ys, flat(5), declare(map[string]any{"latitude_of_projection_origin": 55.0})), "grid differs from orography"},
		"a false easting":        {ukvFile(t, xs, ys, flat(5), declare(map[string]any{"false_easting": 400000.0})), "false origin"},
		"a false northing":       {ukvFile(t, xs, ys, flat(5), declare(map[string]any{"false_northing": -100000.0})), "false origin"},
		"no axis length":         {ukvFile(t, xs, ys, flat(5), declare(map[string]any{"semi_major_axis": nil})), "semi_major_axis missing"},
		"an axis length as text": {ukvFile(t, xs, ys, flat(5), declare(map[string]any{"semi_minor_axis": "6356752"})), "semi_minor_axis missing"},
		"no projection":          {ukvFile(t, xs, ys, flat(5), func(vars map[string]api.Variable) { delete(vars, projection) }), "not a standard-grid field"},
		"no field":               {ukvFile(t, xs, ys, flat(5), func(vars map[string]api.Variable) { delete(vars, field) }), "not a standard-grid field"},
		"two fields":             {ukvFile(t, xs, ys, flat(5), func(vars map[string]api.Variable) { vars["other"] = vars[field] }), "more than one field"},
		"rows as columns": {ukvFile(t, xs, ys, flat(5), func(vars map[string]api.Variable) {
			v := vars[field]
			v.Dimensions = []string{"projection_x_coordinate", "projection_y_coordinate"}
			vars[field] = v
		}), "not a standard-grid field"},
		"one column":   {ukvFile(t, xs[:1], ys, column), "not a standard-grid field"},
		"one row":      {ukvFile(t, xs, ys[:1], flat(5)[:1]), "not a standard-grid field"},
		"no NetCDF":    {[]byte("<html>"), "not a CDF or HDF5 file"},
		"a large file": {make([]byte, ukvMaxFile+1), "more than 16777216 bytes"},
	} {
		src := ukvFrom(t, except(sound, "PT0054H00M-wind_speed_at_10m", http.StatusOK, tc.file))
		if _, err := buildSummits(src, []walk{ukvTestWalk}, ukvTestRun, ukvTestRun.Add(12*time.Hour)); err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "T+54 wind_speed_at_10m") {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
	// Without a field in any hour there is nothing to publish.
	src := ukvFrom(t, ukvSteps(sound, 0))
	if payload, err := buildSummits(src, []walk{ukvTestWalk}, ukvTestRun, ukvTestRun.Add(12*time.Hour)); err == nil {
		t.Errorf("a run with only the orography gives %s", payload)
	}
}

// The limits of the checks in the README: the mean steps of a sound field differ by a
// factor of at most two, and a gust is below the wind at no more than half of the points.
func TestUKVCheckLimits(t *testing.T) {
	for _, tc := range []struct {
		rows, columns int
		stepX, stepY  float64
		sound         bool
	}{
		{40, 26, 3, 6, true},
		{40, 26, 6, 3, true},
		{40, 26, 3, 6.03, false},
		{40, 26, 6.03, 3, false},
		{37, 28, 3, 27, true}, // 999 pairs along x say too little
		{28, 37, 27, 3, true},
	} {
		g := &ukvGrid{values: make([][]float32, tc.rows)}
		for j := range g.values {
			for i := range tc.columns {
				g.values[j] = append(g.values[j], float32(tc.stepX*float64(i)+tc.stepY*float64(j)))
			}
		}
		if why := g.fault(nil); (why == "") != tc.sound {
			t.Errorf("%+v: %q", tc, why)
		}
	}
	xs, ys := ukvAxes(ukvTestWalk)
	var walks []walk
	for i := range 4 {
		w := walk{ID: fmt.Sprint(i)}
		w.Lat, w.Lon = ukvProj.inverse(float64(xs[i]), float64(ys[0]))
		walks = append(walks, w)
	}
	nan := float32(math.NaN())
	for _, tc := range []struct {
		gusts []float32 // the wind is 5 m/s
		sound bool
	}{
		{[]float32{4, 4, 5, 9, 9}, true},
		{[]float32{4, 4, 4, 9, 9}, false},
		{[]float32{4, 9, nan, nan, 9}, true},
		{[]float32{4, 4, 9, nan, 9}, false},
	} {
		grid := flat(9)
		grid[0] = tc.gusts
		src := ukvFrom(t, ukvSteps(ukvSite(t, ukvTestWalk, map[string][][]float32{"wind_gust_at_10m": grid}), 0, 54))
		payload, err := buildSummits(src, walks, ukvTestRun, ukvTestRun.Add(12*time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		d, err := summits.Parse(payload)
		if err != nil || len(d.Points) != len(walks) {
			t.Fatalf("%d points, error %v", len(d.Points), err)
		}
		if (len(d.Omissions) == 0) != tc.sound {
			t.Errorf("gusts of %v: omissions %+v", tc.gusts, d.Omissions)
		}
	}
}

// The connector refuses a run that is older than 12 hours. A run without one of its last
// files is not complete, and a later step of it would be missing.
func TestLatestCompleteRun(t *testing.T) {
	run := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	for age, want := range map[time.Duration]bool{0: true, 3*time.Hour + time.Minute: true, 12 * time.Hour: true, 12*time.Hour + time.Second: false} {
		src := ukvSource{base: ukvBase, head: func(url string) (bool, error) { return strings.Contains(url, "/20261202T0000Z/"), nil }}
		if got, err := src.latestRun(run.Add(age)); (err == nil) != want || want && !got.Equal(run) {
			t.Errorf("a run that is %s old: %v, error %v", age, got, err)
		}
	}
	for _, field := range append([]string{ukvOrography}, ukvFields...) {
		src := ukvSource{base: ukvBase, head: func(url string) (bool, error) { return url != ukvKey(ukvBase, run, 54, field), nil }}
		if got, err := src.latestRun(run.Add(time.Hour)); err != nil || !got.Equal(run.Add(-3*time.Hour)) {
			t.Errorf("without the last %s: run %v, error %v", field, got, err)
		}
	}
}
