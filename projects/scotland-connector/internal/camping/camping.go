package camping

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"encoding/json"
	"io"
	"math"
	"os"
	"sync"
)

//go:embed boundaries.json.gz
var data []byte

type Membership struct {
	Zone *string `json:"camping_zone"`
	Park *string `json:"national_park"`
}

type (
	polygon [][][2]float64
	area    struct {
		kind, name               string
		rings                    polygon
		west, south, east, north float64
	}
)

var boundaries = sync.OnceValue(func() []area {
	z, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		panic(err)
	}
	defer z.Close()
	body, err := io.ReadAll(z)
	if err != nil {
		panic(err)
	}
	var doc struct {
		Features []struct {
			Kind, Name string
			Geometry   struct {
				Type        string
				Coordinates json.RawMessage
			}
		}
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		panic(err)
	}
	var areas []area
	for _, f := range doc.Features {
		var polys []polygon
		switch f.Geometry.Type {
		case "Polygon":
			var p polygon
			err = json.Unmarshal(f.Geometry.Coordinates, &p)
			polys = []polygon{p}
		case "MultiPolygon":
			err = json.Unmarshal(f.Geometry.Coordinates, &polys)
		default:
			panic("unsupported camping boundary geometry")
		}
		if err != nil {
			panic(err)
		}
		for _, p := range polys {
			a := area{kind: f.Kind, name: f.Name, rings: p, west: 180, south: 90, east: -180, north: -90}
			for _, v := range p[0] {
				a.west = min(a.west, v[0])
				a.east = max(a.east, v[0])
				a.south = min(a.south, v[1])
				a.north = max(a.north, v[1])
			}
			areas = append(areas, a)
		}
	}
	return areas
})

func (p polygon) covers(x, y float64) bool {
	inside := false
	for _, ring := range p {
		for i := 1; i < len(ring); i++ {
			a, b := ring[i-1], ring[i]
			cross := (x-a[0])*(b[1]-a[1]) - (y-a[1])*(b[0]-a[0])
			if cross == 0 && x >= math.Min(a[0], b[0]) && x <= math.Max(a[0], b[0]) && y >= math.Min(a[1], b[1]) && y <= math.Max(a[1], b[1]) {
				return true
			}
			if (a[1] > y) != (b[1] > y) && (cross < 0) == (b[1] > a[1]) {
				inside = !inside
			}
		}
	}
	return inside
}

func Lookup(lat, lon float64) *Membership {
	if os.Getenv("CAMPING_MEMBERSHIP_ENABLED") != "true" {
		return nil
	}
	m := new(Membership)
	for _, a := range boundaries() {
		if lon < a.west || lon > a.east || lat < a.south || lat > a.north || !a.rings.covers(lon, lat) {
			continue
		}
		if a.kind == "zone" {
			m.Zone = &a.name
		} else {
			m.Park = &a.name
		}
	}
	return m
}
