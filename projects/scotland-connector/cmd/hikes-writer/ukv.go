package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"math"
	"net/http"
	"os"
	"sort"
	"time"

	"github.com/batchatco/go-native-netcdf/netcdf"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/r2"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/summits"
)

// The Met Office UK deterministic 2 km open data on AWS (CC BY-SA 4.0). It
// needs no credential.
const (
	ukvBase    = "https://met-office-atmospheric-model-data.s3.amazonaws.com/uk-deterministic-2km/"
	ukvHorizon = 54 // hours; every 3-hourly run reaches T+54
	ukvMaxFile = 16 << 20
)

// ukvFields maps each snapshot field to the provider file name, in the order
// of summits.Fields.
var ukvFields = []string{"wind_speed_at_10m", "wind_gust_at_10m", "height_AGL_at_cloud_base_where_cloud_cover_2p5_oktas", "height_AGL_at_freezing_level"}

// Limits of the field check in fault.
const (
	ukvMinPairs = 1000 // neighbour pairs on each axis before the step test applies
	ukvMaxSkew  = 2    // largest ratio of the mean step along one axis to the other
)

const ukvOrography = "height_of_orography"

func ukvKey(base string, run time.Time, step int, field string) string {
	valid := run.Add(time.Duration(step) * time.Hour)
	return fmt.Sprintf("%s%s/%s-PT%04dH00M-%s.nc", base, run.Format("20060102T1504Z"), valid.Format("20060102T1504Z"), step, field)
}

// laea is the Lambert azimuthal equal-area projection on an ellipsoid
// (Snyder 1987, pp. 187-190; EPSG method 9820).
type laea struct {
	a, e2, e, qp, rq, d, sinB0, cosB0, lat0, lon0 float64
}

func newLAEA(a, b, lat0, lon0 float64) laea {
	p := laea{a: a, e2: (a*a - b*b) / (a * a), lat0: lat0, lon0: lon0 * math.Pi / 180}
	p.e = math.Sqrt(p.e2)
	p.qp = p.q(math.Pi / 2)
	p.rq = a * math.Sqrt(p.qp/2)
	phi0 := lat0 * math.Pi / 180
	b0 := math.Asin(p.q(phi0) / p.qp)
	p.sinB0, p.cosB0 = math.Sin(b0), math.Cos(b0)
	p.d = a * math.Cos(phi0) / (math.Sqrt(1-p.e2*math.Sin(phi0)*math.Sin(phi0)) * p.rq * p.cosB0)
	return p
}

func (p laea) q(phi float64) float64 {
	s := math.Sin(phi)
	return (1 - p.e2) * (s/(1-p.e2*s*s) - math.Log((1-p.e*s)/(1+p.e*s))/(2*p.e))
}

func (p laea) forward(lat, lon float64) (x, y float64) {
	beta := math.Asin(p.q(lat*math.Pi/180) / p.qp)
	dl := lon*math.Pi/180 - p.lon0
	b := p.rq * math.Sqrt(2/(1+p.sinB0*math.Sin(beta)+p.cosB0*math.Cos(beta)*math.Cos(dl)))
	return b * p.d * math.Cos(beta) * math.Sin(dl), b / p.d * (p.cosB0*math.Sin(beta) - p.sinB0*math.Cos(beta)*math.Cos(dl))
}

func (p laea) inverse(x, y float64) (lat, lon float64) {
	rho := math.Hypot(x/p.d, p.d*y)
	if rho == 0 {
		return p.lat0, p.lon0 * 180 / math.Pi
	}
	c := 2 * math.Asin(rho/(2*p.rq))
	beta := math.Asin(math.Cos(c)*p.sinB0 + p.d*y*math.Sin(c)*p.cosB0/rho)
	lam := p.lon0 + math.Atan2(x*math.Sin(c), p.d*rho*p.cosB0*math.Cos(c)-p.d*p.d*y*p.sinB0*math.Sin(c))
	e2, e4, e6 := p.e2, p.e2*p.e2, p.e2*p.e2*p.e2
	phi := beta + (e2/3+31*e4/180+517*e6/5040)*math.Sin(2*beta) + (23*e4/360+251*e6/3780)*math.Sin(4*beta) + (761*e6/45360)*math.Sin(6*beta)
	return phi * 180 / math.Pi, lam * 180 / math.Pi
}

// ukvGrid is one decoded field on the UKV standard grid.
type ukvGrid struct {
	x, y   []float32
	values [][]float32
	proj   laea
}

// decodeUKV reads the single 2-D data variable of one provider file.
func decodeUKV(path string) (*ukvGrid, error) {
	nc, err := netcdf.Open(path)
	if err != nil {
		return nil, err
	}
	defer nc.Close()
	g := &ukvGrid{}
	for _, name := range nc.ListVariables() {
		v, err := nc.GetVariable(name)
		if err != nil {
			return nil, err
		}
		switch name {
		case "projection_x_coordinate":
			g.x, _ = v.Values.([]float32)
		case "projection_y_coordinate":
			g.y, _ = v.Values.([]float32)
		case "lambert_azimuthal_equal_area":
			attr := map[string]float64{}
			for _, k := range []string{"semi_major_axis", "semi_minor_axis", "latitude_of_projection_origin", "longitude_of_projection_origin", "false_easting", "false_northing"} {
				raw, ok := v.Attributes.Get(k)
				f, isFloat := raw.(float64)
				if !ok || !isFloat {
					return nil, fmt.Errorf("UKV projection: %s missing", k)
				}
				attr[k] = f
			}
			if attr["false_easting"] != 0 || attr["false_northing"] != 0 {
				return nil, errors.New("UKV projection: false origin")
			}
			g.proj = newLAEA(attr["semi_major_axis"], attr["semi_minor_axis"], attr["latitude_of_projection_origin"], attr["longitude_of_projection_origin"])
		default:
			if values, ok := v.Values.([][]float32); ok && len(v.Dimensions) == 2 && v.Dimensions[0] == "projection_y_coordinate" && v.Dimensions[1] == "projection_x_coordinate" {
				if g.values != nil {
					return nil, errors.New("UKV file has more than one field")
				}
				g.values = values
			}
		}
	}
	if len(g.x) < 2 || len(g.y) < 2 || g.values == nil || g.proj.a == 0 || len(g.values) != len(g.y) || len(g.values[0]) != len(g.x) {
		return nil, errors.New("UKV file is not a standard-grid field")
	}
	return g, nil
}

// cell is the nearest grid cell to a projected point, or false outside the
// grid. The grid is regular.
func (g *ukvGrid) cell(x, y float64) (int, int, bool) {
	dx := float64(g.x[1] - g.x[0])
	dy := float64(g.y[1] - g.y[0])
	i := int(math.Round((x - float64(g.x[0])) / dx))
	j := int(math.Round((y - float64(g.y[0])) / dy))
	return i, j, i >= 0 && j >= 0 && i < len(g.x) && j < len(g.y)
}

func (g *ukvGrid) sameGrid(o *ukvGrid) bool {
	return len(g.x) == len(o.x) && len(g.y) == len(o.y) && g.x[0] == o.x[0] && g.y[0] == o.y[0] && g.x[1] == o.x[1] && g.y[1] == o.y[1] && g.proj == o.proj
}

// finite is false for NaN, an infinity and the netCDF default fill (9.97e36).
func finite(v float32) bool {
	return math.Abs(float64(v)) <= 1e30
}

// fault names what makes a decoded field unfit to publish, or "" for a sound
// field. A decode that loses the chunk layout (HOME-1194) leaves two marks.
// Chunk padding lands in the grid, so fill values stand where the model has
// ground. Rows no longer follow each other, so the field changes much more
// along one axis than along the other. In the run of 2026-12-02 15:00Z the
// two mean steps of each sound field were within 12% of each other; in the
// two fields with lost layout they differed by factors of 4.4 and 7.3. ref
// is the orography; nil checks the orography itself.
func (g *ukvGrid) fault(ref *ukvGrid) string {
	var fill, nx, ny int
	var dx, dy float64
	for j, row := range g.values {
		for i, v := range row {
			if !finite(v) {
				if !math.IsNaN(float64(v)) && (ref == nil || finite(ref.values[j][i])) {
					fill++
				}
				continue
			}
			if i > 0 && finite(row[i-1]) {
				dx += math.Abs(float64(v) - float64(row[i-1]))
				nx++
			}
			if j > 0 && finite(g.values[j-1][i]) {
				dy += math.Abs(float64(v) - float64(g.values[j-1][i]))
				ny++
			}
		}
	}
	if fill > 0 {
		return fmt.Sprintf("%d fill cells where the model has ground", fill)
	}
	if nx < ukvMinPairs || ny < ukvMinPairs {
		return ""
	}
	dx, dy = dx/float64(nx), dy/float64(ny)
	if dx > ukvMaxSkew*dy || dy > ukvMaxSkew*dx {
		return fmt.Sprintf("rows are not smooth: mean step %.3g along x, %.3g along y", dx, dy)
	}
	return ""
}

// field is the place of field k of summits.Fields in one hour.
func field(h *summits.Hour, k int) **float64 {
	return [...]**float64{&h.Wind, &h.Gust, &h.Cloud, &h.Freezing}[k]
}

// value is one finite cell value inside [lo, hi], else nil. The provider
// marks missing cells with NaN.
func value(v float32, scale, offset, lo, hi float64, digits int) *float64 {
	f := float64(v)
	if !finite(v) {
		return nil
	}
	p := math.Pow(10, float64(digits))
	f = math.Round((f*scale+offset)*p) / p
	if f < lo || f > hi {
		return nil
	}
	return &f
}

type ukvSample struct {
	point summits.Point
	i, j  int
}

type ukvSource struct {
	base string
	hc   *http.Client
	head func(url string) (bool, error)
	dir  string
}

// fetch downloads one provider file to a temporary file and decodes it. A
// missing file returns nil without error. S3 answers 403 for a missing key
// to a client without list rights.
func (s ukvSource) fetch(url string) (*ukvGrid, error) {
	res, err := s.hc.Get(url)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound, http.StatusForbidden:
		return nil, nil
	default:
		return nil, fmt.Errorf("GET %s: HTTP %d", url, res.StatusCode)
	}
	f, err := os.CreateTemp(s.dir, "ukv-*.nc")
	if err != nil {
		return nil, err
	}
	defer os.Remove(f.Name())
	n, err := io.Copy(f, io.LimitReader(res.Body, ukvMaxFile+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return nil, err
	}
	if n > ukvMaxFile {
		return nil, fmt.Errorf("GET %s: more than %d bytes", url, ukvMaxFile)
	}
	return decodeUKV(f.Name())
}

// latestRun is the newest 3-hourly run of the past 12 hours whose T+54
// files are all present.
func (s ukvSource) latestRun(now time.Time) (time.Time, error) {
	for run := now.Truncate(3 * time.Hour); now.Sub(run) <= 12*time.Hour; run = run.Add(-3 * time.Hour) {
		complete := true
		for _, field := range append([]string{ukvOrography}, ukvFields...) {
			ok, err := s.head(ukvKey(s.base, run, ukvHorizon, field))
			if err != nil {
				return time.Time{}, err
			}
			if !ok {
				complete = false
				break
			}
		}
		if complete {
			return run, nil
		}
	}
	return time.Time{}, errors.New("no complete UKV run in the past 12 hours")
}

// buildSummits samples one UKV run at each walk start. Real points are walk
// starts only; no summit coverage is claimed. A field that fails a check in
// one hour is null in every hour of the run, and the snapshot records why.
func buildSummits(src ukvSource, walks []walk, run, now time.Time) ([]byte, error) {
	orography, err := src.fetch(ukvKey(src.base, run, 0, ukvOrography))
	if err != nil {
		return nil, err
	}
	if orography == nil {
		return nil, errors.New("UKV orography missing")
	}
	if why := orography.fault(nil); why != "" {
		return nil, fmt.Errorf("UKV orography: %s", why)
	}
	var samples []ukvSample
	for _, w := range walks {
		x, y := orography.proj.forward(w.Lat, w.Lon)
		i, j, ok := orography.cell(x, y)
		if !ok {
			continue
		}
		lat, lon := orography.proj.inverse(float64(orography.x[i]), float64(orography.y[j]))
		p := summits.Point{
			ID: w.ID + ":start", WalkID: w.ID, Kind: "walk_start", Lat: w.Lat, Lon: w.Lon,
			SampleLat: math.Round(lat*1e5) / 1e5, SampleLon: math.Round(lon*1e5) / 1e5,
			Sampling: "nearest_grid_point", CloudReference: "above_ground",
			Orography: value(orography.values[j][i], 1, 0, -500, 2000, 0),
		}
		if p.Lat < 54 || p.Lat > 61 || p.Lon < -9 || p.Lon > 0 || math.Abs(p.Lat-p.SampleLat) > .05 || math.Abs(p.Lon-p.SampleLon) > .05 {
			continue
		}
		samples = append(samples, ukvSample{point: p, i: i, j: j})
	}
	if len(samples) == 0 {
		return nil, errors.New("no walk start inside the UKV grid")
	}
	sort.Slice(samples, func(a, b int) bool { return samples[a].point.ID < samples[b].point.ID })
	if len(samples) > 8192 {
		samples = samples[:8192]
	}
	first := 0
	if elapsed := now.Truncate(time.Hour).Sub(run); elapsed > 0 {
		first = int(elapsed / time.Hour)
	}
	// dropped holds, for each field, the first fault found in the run.
	dropped := make([]string, len(ukvFields))
	drop := func(k int, valid time.Time, why string) {
		if dropped[k] == "" {
			dropped[k] = fmt.Sprintf("%s at %s", why, valid.Format(time.RFC3339))
			slog.Warn(fmt.Sprintf("ukv: run %s omits %s: %s", run.Format(time.RFC3339), summits.Fields[k], dropped[k]))
		}
	}
	for step := first; step <= ukvHorizon; step++ {
		valid := run.Add(time.Duration(step) * time.Hour)
		grids := make([]*ukvGrid, len(ukvFields))
		present := false
		for k, name := range ukvFields {
			var g *ukvGrid
			if g, err = src.fetch(ukvKey(src.base, run, step, name)); err != nil {
				return nil, fmt.Errorf("UKV T+%d %s: %w", step, name, err)
			}
			if g == nil {
				continue
			}
			if !g.sameGrid(orography) {
				return nil, fmt.Errorf("UKV T+%d %s: grid differs from orography", step, name)
			}
			present = true
			if why := g.fault(orography); why != "" {
				drop(k, valid, why)
				continue
			}
			grids[k] = g
		}
		if !present {
			continue
		}
		// Gust is the peak of the hour, so a sound gust is not below the
		// mean wind. The check cannot tell which of the two is wrong.
		if grids[0] != nil && grids[1] != nil {
			pairs, below := 0, 0
			for _, s := range samples {
				wind, gust := grids[0].values[s.j][s.i], grids[1].values[s.j][s.i]
				if finite(wind) && finite(gust) {
					pairs++
					if gust < wind {
						below++
					}
				}
			}
			if 2*below > pairs {
				why := fmt.Sprintf("gust below wind at %d of %d sampled points", below, pairs)
				drop(0, valid, why)
				drop(1, valid, why)
			}
		}
		for n := range samples {
			s := &samples[n]
			at := func(k int) float32 {
				if grids[k] == nil {
					return float32(math.NaN())
				}
				return grids[k].values[s.j][s.i]
			}
			h := summits.Hour{
				ValidAt: valid,
				Wind:    value(at(0), 3.6, 0, 0, 500, 1),
				Gust:    value(at(1), 3.6, 0, 0, 500, 1),
				Cloud:   value(at(2), 1, 0, 0, 20000, 0),
			}
			// The provider gives freezing level above ground; the snapshot
			// carries it above mean sea level, on the same model surface.
			if s.point.Orography != nil {
				h.Freezing = value(at(3), 1, *s.point.Orography, -1000, 20000, 0)
			}
			s.point.Hours = append(s.point.Hours, h)
		}
	}
	var omissions []summits.Omission
	for k, why := range dropped {
		if why != "" {
			omissions = append(omissions, summits.Omission{Field: summits.Fields[k], Reason: why})
		}
	}
	points := make([]summits.Point, len(samples))
	values := 0
	for n, s := range samples {
		points[n] = s.point
		if points[n].Hours == nil {
			points[n].Hours = []summits.Hour{}
		}
		for h := range points[n].Hours {
			for k, why := range dropped {
				if v := field(&points[n].Hours[h], k); why != "" {
					*v = nil
				} else if *v != nil {
					values++
				}
			}
		}
	}
	if values == 0 {
		return nil, errors.New("UKV run has no sound value at a walk start, so the last snapshot stays")
	}
	payload, err := json.Marshal(summits.Snapshot{
		SchemaVersion: 1, GeneratedAt: now, RunAt: run, Source: summits.Source,
		LicenseURI: summits.License, Adaptation: summits.Adaptation, Omissions: omissions, Points: points,
	})
	if err != nil {
		return nil, err
	}
	// The connector's own contract check, before publication.
	if _, err := summits.Parse(payload); err != nil {
		return nil, err
	}
	return payload, nil
}

// readWalks returns the current Hikes generation from Garage.
func readWalks(ctx context.Context, c *r2.Client, bucket string) ([]walk, error) {
	obj, err := c.Get(ctx, bucket, "latest.json", "", 4096)
	if err != nil {
		return nil, err
	}
	var m manifest
	if err = json.Unmarshal(obj.Body, &m); err != nil {
		return nil, err
	}
	payload, err := c.Get(ctx, bucket, m.Walks, "", 128<<20)
	if err != nil {
		return nil, err
	}
	if m.Walks != fmt.Sprintf("walks-%x.json", sha256.Sum256(payload.Body)) {
		return nil, errors.New("snapshot digest mismatch")
	}
	var data snapshot
	if err = json.Unmarshal(payload.Body, &data); err != nil {
		return nil, err
	}
	if data.Version != 2 {
		return nil, fmt.Errorf("unsupported version %d", data.Version)
	}
	return data.Walks, nil
}

// ukv publishes sampled UKV fields at each walk start as latest.json in the
// Garage bucket BUCKET. It reads the walk starts from WALKS_BUCKET. The
// factory-public release mirrors BUCKET to R2 factory-public/ukv-summits/.
func ukv() error {
	ctx := context.Background()
	endpoint, region := os.Getenv("AWS_ENDPOINT_URL"), os.Getenv("AWS_REGION")
	out, err := r2.New(endpoint, region, r2.Credentials{AccessKeyID: os.Getenv("AWS_ACCESS_KEY_ID"), SecretAccessKey: os.Getenv("AWS_SECRET_ACCESS_KEY")}, nil)
	if err != nil {
		return err
	}
	in, err := r2.New(endpoint, region, r2.Credentials{AccessKeyID: os.Getenv("WALKS_AWS_ACCESS_KEY_ID"), SecretAccessKey: os.Getenv("WALKS_AWS_SECRET_ACCESS_KEY")}, nil)
	if err != nil {
		return err
	}
	bucket := os.Getenv("BUCKET")
	hc := &http.Client{Timeout: 2 * time.Minute}
	src := ukvSource{base: ukvBase, hc: hc, dir: os.TempDir(), head: func(url string) (bool, error) {
		res, err := hc.Head(url)
		if err != nil {
			return false, err
		}
		res.Body.Close()
		switch res.StatusCode {
		case http.StatusOK:
			return true, nil
		case http.StatusNotFound, http.StatusForbidden:
			// S3 answers 403 for a missing key without list rights.
			return false, nil
		}
		return false, fmt.Errorf("HEAD %s: HTTP %d", url, res.StatusCode)
	}}
	now := time.Now().UTC()
	run, err := src.latestRun(now)
	if err != nil {
		return err
	}
	if prev, err := out.Get(ctx, bucket, "latest.json", "", summits.MaxBytes); err == nil {
		var old struct {
			RunAt time.Time `json:"run_at"`
		}
		if json.Unmarshal(prev.Body, &old) == nil && !run.After(old.RunAt) {
			log.Printf("ukv: run %s already published", run.Format(time.RFC3339))
			return nil
		}
	} else if !errors.Is(err, r2.ErrNotFound) {
		return err
	}
	walks, err := readWalks(ctx, in, os.Getenv("WALKS_BUCKET"))
	if err != nil {
		return err
	}
	payload, err := buildSummits(src, walks, run, now)
	if err != nil {
		return err
	}
	if err := out.Put(ctx, bucket, "latest.json", payload, "public, max-age=60"); err != nil {
		return err
	}
	log.Printf("ukv: published run %s, %d bytes", run.Format(time.RFC3339), len(payload))
	return nil
}
