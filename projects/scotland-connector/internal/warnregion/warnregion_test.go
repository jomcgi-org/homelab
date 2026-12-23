package warnregion

import (
	"fmt"
	"math"
	"math/rand/v2"
	"strings"
	"testing"
)

func TestLookupPlaces(t *testing.T) {
	for _, tc := range []struct {
		name     string
		lat, lon float64
		want     string
	}{
		{"Lerwick", 60.155, -1.145, "os"},
		{"Kirkwall", 58.981, -2.960, "os"},
		{"Stornoway", 58.209, -6.388, "he"},
		{"Hirta, St Kilda", 57.812, -8.580, "he"},
		{"Fort William", 56.819, -5.105, "he"},
		{"Aviemore", 57.195, -3.825, "he"},
		{"Braemar", 57.006, -3.398, "gr"},
		{"Elgin", 57.649, -3.318, "gr"},
		{"Glasgow", 55.861, -4.251, "st"},
		{"Oban", 56.415, -5.471, "st"},
		{"Arran, Goatfell", 55.626, -5.192, "st"},
		{"Ben Lawers", 56.545, -4.221, "ta"},
		{"St Andrews", 56.340, -2.796, "ta"},
		{"Edinburgh", 55.953, -3.189, "dg"},
		{"The Merrick", 55.139, -4.468, "dg"},
		{"Offshore of Mull of Galloway", 54.630, -4.857, "dg"},
		{"Aberdeen", 57.149, -2.099, "gr"},
		{"Forfar", 56.644, -2.888, "ta"},
		{"Alloa", 56.116, -3.793, "ta"},
		{"Dundee", 56.462, -2.970, "ta"},
		{"Falkirk", 56.002, -3.784, "ta"},
		{"Callander", 56.244, -4.215, "ta"},
		{"Kilmarnock", 55.611, -4.496, "st"},
		{"Kirkintilloch", 55.939, -4.155, "st"},
		{"Newton Mearns", 55.773, -4.333, "st"},
		{"Greenock", 55.948, -4.764, "st"},
		{"Motherwell", 55.789, -3.991, "st"},
		{"Paisley", 55.846, -4.423, "st"},
		{"Ayr", 55.463, -4.629, "st"},
		{"Lanark", 55.673, -3.777, "st"},
		{"Dumbarton", 55.944, -4.570, "st"},
		{"Haddington", 55.956, -2.778, "dg"},
		{"Dalkeith", 55.893, -3.067, "dg"},
		{"Peebles", 55.651, -3.189, "dg"},
		{"Livingston", 55.883, -3.516, "dg"},
		{"Carlisle", 54.892, -2.932, ""},
		{"London", 51.507, -0.128, ""},
		{"Mid North Sea", 57.0, 1.0, ""},
	} {
		if got := Lookup(tc.lat, tc.lon); got != tc.want {
			t.Errorf("%s (%v, %v): got %q, want %q", tc.name, tc.lat, tc.lon, got, tc.want)
		}
	}
}

func TestTableCoversEveryCouncil(t *testing.T) {
	table, err := load()
	if err != nil {
		t.Fatal(err)
	}
	if len(table.Councils) != len(Regions) {
		t.Fatalf("table has %d councils, mapping has %d", len(table.Councils), len(Regions))
	}
	seen := map[string]bool{}
	for _, c := range table.Councils {
		seen[c.Region] = true
		if len(c.polygons) == 0 {
			t.Errorf("council %s has no polygons", c.Code)
		}
	}
	for _, r := range []string{"os", "he", "gr", "st", "ta", "dg"} {
		if !seen[r] {
			t.Errorf("no council maps to region %s", r)
		}
	}
	if !strings.Contains(Source(), "Open Government Licence v3.0") || !strings.Contains(Source(), "Boundary-Line") {
		t.Errorf("source lacks the OGL attribution: %q", Source())
	}
}

func TestParseRefusals(t *testing.T) {
	const (
		ring     = `[0,0,10,0,10,10]`
		councils = `[{"code":"S12000017","name":"Highland","polygons":[[` + ring + `]]}]`
		good     = `{"source":"x","scale":10,"councils":` + councils + `}`
	)
	if _, err := Parse([]byte(good)); err != nil {
		t.Fatal(err)
	}
	for _, r := range []struct{ name, old, new, want string }{
		{"not JSON", `{"source"`, `{source`, "invalid character"},
		{"no source", `"x"`, `""`, "need source, scale and councils"},
		{"no scale", `"scale":10,`, ``, "need source, scale and councils"},
		{"negative scale", `"scale":10`, `"scale":-10`, "need source, scale and councils"},
		{"no councils", councils, `[]`, "need source, scale and councils"},
		{"unknown council", "S12000017", "S12999999", `council S12999999 "Highland" has no warning region`},
		{"council code in small letters", "S12000017", "s12000017", "has no warning region"},
		{"ring of two points", ring, `[0,0,10,0]`, "council S12000017 has a bad ring"},
		{"empty ring", ring, `[]`, "council S12000017 has a bad ring"},
		{"longitude without a latitude", ring, `[0,0,10,0,10,10,0]`, "council S12000017 has a bad ring"},
	} {
		body := strings.Replace(good, r.old, r.new, 1)
		if _, err := Parse([]byte(body)); err == nil || !strings.Contains(err.Error(), r.want) {
			t.Errorf("%s: %v, want %q", r.name, err, r.want)
		}
	}
}

// square is a table with one council for each west side: a square of one degree
// from 57 to 58 degrees north.
func square(t *testing.T, west ...float64) *Table {
	t.Helper()
	codes := []string{"S12000017", "S12000034"} // Highland, Aberdeenshire
	var councils []string
	for i, w := range west {
		councils = append(councils, fmt.Sprintf(`{"code":%q,"name":"","polygons":[[[%d,570000,%d,570000,%d,580000,%d,580000]]]}`,
			codes[i], int(w*1e4), int((w+1)*1e4), int((w+1)*1e4), int(w*1e4)))
	}
	table, err := Parse([]byte(`{"source":"x","scale":10000,"councils":[` + strings.Join(councils, ",") + `]}`))
	if err != nil {
		t.Fatal(err)
	}
	return table
}

// TestFindReachesThreeKilometres walks away from each side and each corner of a
// square council. A kilometre is 1/111.3 degree of latitude here.
func TestFindReachesThreeKilometres(t *testing.T) {
	table := square(t, -5)
	for _, r := range []struct {
		name             string
		lat, lon         float64
		north, east, far float64 // the direction, and the distance that is still inside
	}{
		{"north", 58, -4.5, 1, 0, 3},
		{"south", 57, -4.5, -1, 0, 3},
		{"east", 57.5, -4, 0, 1, 3},
		{"west", 57.5, -5, 0, -1, 3},
		{"north-east", 58, -4, 1, 1, 3 / math.Sqrt2},
		{"north-west", 58, -5, 1, -1, 3 / math.Sqrt2},
		{"south-east", 57, -4, -1, 1, 3 / math.Sqrt2},
		{"south-west", 57, -5, -1, -1, 3 / math.Sqrt2},
	} {
		at := func(km float64) *Council {
			lat := r.lat + r.north*km/111.3
			return table.Find(lat, r.lon+r.east*km/(111.3*math.Cos(lat*math.Pi/180)))
		}
		for km := 0.1; km < r.far*0.98; km += 0.1 {
			if at(km) == nil {
				t.Errorf("%s: nothing %.1f km away", r.name, km)
			}
		}
		for km := r.far * 1.02; km < 20; km += 0.1 {
			if c := at(km); c != nil {
				t.Errorf("%s: %s %.1f km away", r.name, c.Code, km)
			}
		}
	}
}

// TestFindTakesTheNearestCouncil puts a strait of 4 km between two councils.
func TestFindTakesTheNearestCouncil(t *testing.T) {
	const lat, west = 57.5, -5.0
	perKm := 1 / (111.3 * math.Cos(lat*math.Pi/180))
	strait := math.Round(4*perKm*1e4) / 1e4
	table := square(t, west, west+1+strait)
	reversed := &Table{Councils: []Council{table.Councils[1], table.Councils[0]}}
	for km, want := range map[float64]string{0.5: "he", 1.8: "he", 2.2: "gr", 3.5: "gr"} {
		for _, table := range []*Table{table, reversed} {
			if c := table.Find(lat, west+1+km*perKm); c == nil || c.Region != want {
				t.Errorf("%.1f km into the strait: %v, want %s", km, c, want)
			}
		}
	}
}

// TestRingDistance compares the distance to a ring with the nearest of a thousand
// points on each side. The rings are from 100 m to 100 km wide.
func TestRingDistance(t *testing.T) {
	const kx, ky, steps = 60, 110, 1000
	rng := rand.New(rand.NewPCG(3, 4))
	for range 500 {
		width := math.Pow(10, 3*rng.Float64()-1)
		at := func(scale float64) (x, y float64) {
			return scale * width * rng.Float64(), scale * width * rng.Float64()
		}
		var ring, km []float64
		for range 3 + rng.IntN(4) {
			x, y := at(1)
			ring, km = append(ring, x/kx, y/ky), append(km, x, y)
		}
		px, py := at(2)
		want, side := math.Inf(1), 0.0
		for i := range len(km) / 2 {
			j := (i + 1) % (len(km) / 2)
			dx, dy := km[2*j]-km[2*i], km[2*j+1]-km[2*i+1]
			side = max(side, math.Hypot(dx, dy))
			for k := range steps + 1 {
				u := float64(k) / steps
				want = min(want, math.Hypot(km[2*i]+u*dx-px, km[2*i+1]+u*dy-py))
			}
		}
		if got := ringDistance(ring, py/ky, px/kx, kx, ky); got > want+1e-9 || got < want-side/steps {
			t.Fatalf("the ring %v is %.4f km from %.4f, %.4f, want %.4f", km, got, px, py, want)
		}
	}
}

// TestContainsCountsCrossings compares contains with a second count over random
// polygons. Their corners and the points lie on one small grid, so many points
// share a latitude or a longitude with a corner. The second count goes along a
// line that no other grid point is on. A random ring can cross itself: both
// counts call a point inside when the line leaves through an odd number of sides.
func TestContainsCountsCrossings(t *testing.T) {
	type point struct{ x, y int }
	turn := func(a, b, c point) int { return (b.x-a.x)*(c.y-a.y) - (b.y-a.y)*(c.x-a.x) }
	rng := rand.New(rand.NewPCG(1, 2))
	inside, outside := 0, 0
	for range 20000 {
		rings := make([][]point, 1+rng.IntN(2))
		flat := make([][]float64, len(rings))
		for i := range rings {
			for range 3 + rng.IntN(5) {
				p := point{rng.IntN(7), rng.IntN(7)}
				rings[i] = append(rings[i], p)
				flat[i] = append(flat[i], float64(p.x), float64(p.y))
			}
		}
		at := point{rng.IntN(7), rng.IntN(7)}
		far := point{at.x + 1009, at.y + 2003}
		want, edge := false, false
		for _, ring := range rings {
			for i, a := range ring {
				b := ring[(i+1)%len(ring)]
				if turn(a, b, at) == 0 && min(a.x, b.x) <= at.x && at.x <= max(a.x, b.x) && min(a.y, b.y) <= at.y && at.y <= max(a.y, b.y) {
					edge = true
				}
				if turn(at, far, a) > 0 != (turn(at, far, b) > 0) && turn(a, b, at) > 0 != (turn(a, b, far) > 0) {
					want = !want
				}
			}
		}
		if edge {
			continue // a point on the border belongs to either side
		}
		if got := contains(flat, float64(at.y), float64(at.x)); got != want {
			t.Fatalf("contains(%v, %v) = %t, want %t", rings, at, got, want)
		}
		if want {
			inside++
		} else {
			outside++
		}
	}
	if inside < 1000 || outside < 1000 {
		t.Fatalf("%d points inside and %d outside", inside, outside)
	}
}

func TestHoleExcludesPoint(t *testing.T) {
	body := `{"source":"x","scale":1,"councils":[{"code":"S12000017","name":"Highland","polygons":[[[0,0,10,0,10,10,0,10],[4,4,6,4,6,6,4,6]]]}]}`
	table, err := Parse([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	if c := table.Find(1, 1); c == nil || c.Region != "he" {
		t.Fatalf("point inside the exterior: got %v", c)
	}
	// The hole centre is more than MaxDistanceKm from every ring.
	if c := table.Find(5, 5); c != nil {
		t.Fatalf("point in the hole: got %s", c.Code)
	}
}
