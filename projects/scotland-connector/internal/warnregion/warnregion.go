// Package warnregion assigns a Met Office warning region to a point in
// Scotland. It finds the Scottish council area from simplified OS
// Boundary-Line polygons (councils.json) and maps the council to one of the
// six Scottish warning regions. prepare_councils.py makes councils.json.
package warnregion

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"math"
	"sync"
)

//go:embed councils.json
var councilsJSON []byte

// MaxDistanceKm is the largest distance from a council polygon that still
// takes that council. Boundary-Line ends at the coast, and the simplified
// polygons drop small islands, so coastal points can fall just outside.
const MaxDistanceKm = 3.0

// Regions maps each Scottish council area (GSS code) to the Met Office
// warning region that lists it: os Orkney & Shetland, he Highlands & Eilean
// Siar, gr Grampian, st Strathclyde, ta Central, Tayside & Fife and dg SW
// Scotland, Lothian Borders.
var Regions = map[string]string{
	"S12000023": "os", // Orkney Islands
	"S12000027": "os", // Shetland Islands
	"S12000017": "he", // Highland
	"S12000013": "he", // Na h-Eileanan an Iar
	"S12000033": "gr", // Aberdeen City
	"S12000034": "gr", // Aberdeenshire
	"S12000020": "gr", // Moray
	"S12000035": "st", // Argyll and Bute
	"S12000008": "st", // East Ayrshire
	"S12000045": "st", // East Dunbartonshire
	"S12000011": "st", // East Renfrewshire
	"S12000049": "st", // Glasgow City
	"S12000018": "st", // Inverclyde
	"S12000021": "st", // North Ayrshire
	"S12000050": "st", // North Lanarkshire
	"S12000038": "st", // Renfrewshire
	"S12000028": "st", // South Ayrshire
	"S12000029": "st", // South Lanarkshire
	"S12000039": "st", // West Dunbartonshire
	"S12000041": "ta", // Angus
	"S12000005": "ta", // Clackmannanshire
	"S12000042": "ta", // Dundee City
	"S12000014": "ta", // Falkirk
	"S12000047": "ta", // Fife
	"S12000048": "ta", // Perth and Kinross
	"S12000030": "ta", // Stirling
	"S12000036": "dg", // City of Edinburgh
	"S12000006": "dg", // Dumfries and Galloway
	"S12000010": "dg", // East Lothian
	"S12000019": "dg", // Midlothian
	"S12000026": "dg", // Scottish Borders
	"S12000040": "dg", // West Lothian
}

// Council is one council area. Each polygon is an exterior ring and its
// holes; each ring is a flat lon, lat list in degrees.
type Council struct {
	Code     string
	Name     string
	Region   string
	polygons [][][]float64
	box      [4]float64 // min lon, min lat, max lon, max lat
}

// Table is a parsed councils.json.
type Table struct {
	Source   string
	Councils []Council
}

var load = sync.OnceValues(func() (*Table, error) { return Parse(councilsJSON) })

// Parse reads a councils.json body. Every council must have a region.
func Parse(body []byte) (*Table, error) {
	var doc struct {
		Source   string `json:"source"`
		Scale    float64
		Councils []struct {
			Code     string
			Name     string
			Polygons [][][]int64
		}
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, fmt.Errorf("warnregion: %w", err)
	}
	if doc.Scale <= 0 || doc.Source == "" || len(doc.Councils) == 0 {
		return nil, fmt.Errorf("warnregion: need source, scale and councils")
	}
	t := &Table{Source: doc.Source}
	for _, c := range doc.Councils {
		region := Regions[c.Code]
		if region == "" {
			return nil, fmt.Errorf("warnregion: council %s %q has no warning region", c.Code, c.Name)
		}
		out := Council{Code: c.Code, Name: c.Name, Region: region, box: [4]float64{180, 90, -180, -90}}
		for _, p := range c.Polygons {
			var rings [][]float64
			for _, r := range p {
				if len(r) < 6 || len(r)%2 != 0 {
					return nil, fmt.Errorf("warnregion: council %s has a bad ring", c.Code)
				}
				ring := make([]float64, len(r))
				for i, v := range r {
					ring[i] = float64(v) / doc.Scale
				}
				for i := 0; i < len(ring); i += 2 {
					out.box[0] = math.Min(out.box[0], ring[i])
					out.box[1] = math.Min(out.box[1], ring[i+1])
					out.box[2] = math.Max(out.box[2], ring[i])
					out.box[3] = math.Max(out.box[3], ring[i+1])
				}
				rings = append(rings, ring)
			}
			out.polygons = append(out.polygons, rings)
		}
		t.Councils = append(t.Councils, out)
	}
	return t, nil
}

// Source is the attribution for the embedded council polygons.
func Source() string {
	t, err := load()
	if err != nil {
		panic(err)
	}
	return t.Source
}

// Lookup returns the warning region for a WGS84 point, or "" when the point
// is more than MaxDistanceKm from every Scottish council area. The embedded
// table is part of the binary, so a parse error is a build fault.
func Lookup(lat, lon float64) string {
	t, err := load()
	if err != nil {
		panic(err)
	}
	if c := t.Find(lat, lon); c != nil {
		return c.Region
	}
	return ""
}

// Find returns the council that contains the point or, failing that, the
// nearest council within MaxDistanceKm.
func (t *Table) Find(lat, lon float64) *Council {
	for i := range t.Councils {
		c := &t.Councils[i]
		if lon < c.box[0] || lon > c.box[2] || lat < c.box[1] || lat > c.box[3] {
			continue
		}
		for _, p := range c.polygons {
			if contains(p, lat, lon) {
				return c
			}
		}
	}
	// Measure in a local plane: km per degree at the point's latitude.
	kx := 111.32 * math.Cos(lat*math.Pi/180)
	const ky = 110.57
	pad := MaxDistanceKm / ky * 2
	best, nearest := MaxDistanceKm, (*Council)(nil)
	for i := range t.Councils {
		c := &t.Councils[i]
		if lon < c.box[0]-pad*2 || lon > c.box[2]+pad*2 || lat < c.box[1]-pad || lat > c.box[3]+pad {
			continue
		}
		for _, p := range c.polygons {
			for _, r := range p {
				if d := ringDistance(r, lat, lon, kx, ky); d <= best {
					best, nearest = d, c
				}
			}
		}
	}
	return nearest
}

// contains applies the even-odd rule over a polygon's exterior and holes.
func contains(rings [][]float64, lat, lon float64) bool {
	in := false
	for _, r := range rings {
		n := len(r)
		for i, j := 0, n-2; i < n; j, i = i, i+2 {
			xi, yi, xj, yj := r[i], r[i+1], r[j], r[j+1]
			if (yi > lat) != (yj > lat) && lon < (xj-xi)*(lat-yi)/(yj-yi)+xi {
				in = !in
			}
		}
	}
	return in
}

func ringDistance(r []float64, lat, lon, kx, ky float64) float64 {
	best := math.Inf(1)
	n := len(r)
	for i, j := 0, n-2; i < n; j, i = i, i+2 {
		ax, ay := (r[j]-lon)*kx, (r[j+1]-lat)*ky
		bx, by := (r[i]-lon)*kx, (r[i+1]-lat)*ky
		dx, dy := bx-ax, by-ay
		u := 0.0
		if l := dx*dx + dy*dy; l > 0 {
			u = math.Max(0, math.Min(1, -(ax*dx+ay*dy)/l))
		}
		best = math.Min(best, math.Hypot(ax+u*dx, ay+u*dy))
	}
	return best
}
