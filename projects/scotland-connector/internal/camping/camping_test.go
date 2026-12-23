package camping

import (
	"math"
	"math/rand/v2"
	"reflect"
	"testing"
)

func TestZoneWithHole(t *testing.T) {
	zone := polygon{{{0, 0}, {4, 0}, {4, 4}, {0, 4}, {0, 0}}, {{1, 1}, {2, 1}, {2, 2}, {1, 2}, {1, 1}}}
	for _, p := range []struct {
		x, y   float64
		inside bool
	}{{3, 3, true}, {5, 2, false}, {1.5, 1.5, false}, {1, 1.5, true}} {
		if zone.covers(p.x, p.y) != p.inside {
			t.Errorf("covers(%v,%v) want %v", p.x, p.y, p.inside)
		}
	}
}

// TestCoversCountsCrossings compares covers with a second count over random
// polygons. Their corners and the points lie on one small grid, so many points
// are on a border or share a latitude or a longitude with a corner. The second
// count goes along a line that no other grid point is on. A random ring can
// cross itself: both counts call a point inside when the line leaves through an
// odd number of sides.
func TestCoversCountsCrossings(t *testing.T) {
	type point = [2]float64
	turn := func(a, b, c point) float64 { return (b[0]-a[0])*(c[1]-a[1]) - (b[1]-a[1])*(c[0]-a[0]) }
	between := func(a, b, c float64) bool { return min(a, b) <= c && c <= max(a, b) }
	rng := rand.New(rand.NewPCG(1, 2))
	count := map[string]int{}
	for range 20000 {
		rings := make(polygon, 1+rng.IntN(2))
		for i := range rings {
			for range 3 + rng.IntN(5) {
				rings[i] = append(rings[i], point{float64(rng.IntN(7)), float64(rng.IntN(7))})
			}
			rings[i] = append(rings[i], rings[i][0])
		}
		at := point{float64(rng.IntN(7)), float64(rng.IntN(7))}
		far := point{at[0] + 1009, at[1] + 2003}
		inside, border := false, false
		for _, ring := range rings {
			for i, b := range ring[1:] {
				a := ring[i]
				if turn(a, b, at) == 0 && between(a[0], b[0], at[0]) && between(a[1], b[1], at[1]) {
					border = true
				}
				if turn(at, far, a) > 0 != (turn(at, far, b) > 0) && turn(a, b, at) > 0 != (turn(a, b, far) > 0) {
					inside = !inside
				}
			}
		}
		if got, want := rings.covers(at[0], at[1]), inside || border; got != want {
			t.Fatalf("covers(%v, %v) = %t, want %t", rings, at, got, want)
		}
		switch {
		case border:
			count["border"]++
		case inside:
			count["inside"]++
		default:
			count["outside"]++
		}
	}
	for _, kind := range []string{"border", "inside", "outside"} {
		if count[kind] < 1000 {
			t.Fatalf("few points of one kind: %v", count)
		}
	}
}

// TestLookupReachesEveryBorder looks up the outermost corners of each embedded
// area, and the points one step farther out.
func TestLookupReachesEveryBorder(t *testing.T) {
	t.Setenv("CAMPING_MEMBERSHIP_ENABLED", "true")
	const step = 1e-7 // about a centimetre
	name := func(kind string, m *Membership) string {
		if n := map[string]*string{"zone": m.Zone, "park": m.Park}[kind]; n != nil {
			return *n
		}
		return ""
	}
	areas := map[string]int{}
	for _, a := range boundaries() {
		areas[a.kind+" "+a.name]++
		for _, v := range a.rings[0] {
			lon, lat := v[0], v[1]
			for _, out := range []struct {
				outermost bool
				lon, lat  float64
			}{
				{lon == a.west, lon - step, lat},
				{lon == a.east, lon + step, lat},
				{lat == a.south, lon, lat - step},
				{lat == a.north, lon, lat + step},
			} {
				if !out.outermost {
					continue
				}
				if got := name(a.kind, Lookup(lat, lon)); got != a.name {
					t.Errorf("%s %s: its corner %v, %v is in %q", a.kind, a.name, lat, lon, got)
				}
				if a.rings.covers(out.lon, out.lat) {
					t.Errorf("%s %s covers %v, %v outside its corner", a.kind, a.name, out.lat, out.lon)
				}
			}
		}
	}
	want := map[string]int{
		"zone West Loch Lomond": 1, "zone East Loch Lomond": 1, "zone Trossachs West": 2, "zone Trossachs North": 2,
		"park Loch Lomond and The Trossachs": 1, "park Cairngorms": 1,
	}
	if !reflect.DeepEqual(areas, want) {
		t.Errorf("areas %v, want %v", areas, want)
	}
}

func TestLookupEmbeddedBoundaries(t *testing.T) {
	// Westernmost vertices from the embedded Cairngorms polygon and the first
	// Trossachs West multipolygon component exercise the inclusive bounds.
	const cairngormsWest = -4.477366258702425
	park := "Cairngorms"
	trossachs := "Loch Lomond and The Trossachs"
	zone := "Trossachs West"
	for _, tc := range []struct {
		name, enabled string
		lat, lon      float64
		want          *Membership
	}{
		{"disabled at park vertex", "false", 56.99246383874476, cairngormsWest, nil},
		{"park vertex without zone", "true", 56.99246383874476, cairngormsWest, &Membership{Park: &park}},
		{"just west of park", "true", 56.99246383874476, math.Nextafter(cairngormsWest, math.Inf(-1)), &Membership{}},
		{"zone component vertex inside park", "true", 56.1813239885237, -4.48875616103565, &Membership{Zone: &zone, Park: &trossachs}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("CAMPING_MEMBERSHIP_ENABLED", tc.enabled)
			if got := Lookup(tc.lat, tc.lon); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Lookup(%v, %v) = %+v, want %+v", tc.lat, tc.lon, got, tc.want)
			}
		})
	}
}

// TestLookupPlaces uses positions of well-known places.
func TestLookupPlaces(t *testing.T) {
	t.Setenv("CAMPING_MEMBERSHIP_ENABLED", "true")
	const lomond, cairngorms = "Loch Lomond and The Trossachs", "Cairngorms"
	for _, r := range []struct {
		place      string
		lat, lon   float64
		zone, park string
	}{
		{"Balmaha car park", 56.0860, -4.5381, "East Loch Lomond", lomond},
		{"Rowardennan car park", 56.1525, -4.6431, "East Loch Lomond", lomond},
		{"Inveruglas pier", 56.2516, -4.7088, "West Loch Lomond", lomond},
		{"Ledard, Loch Ard", 56.1879, -4.4839, "Trossachs West", lomond},
		{"Ben Ledi car park", 56.2534, -4.2822, "Trossachs North", lomond},
		{"Loch Achray, a hole in the zone", 56.2281, -4.4016, "", lomond},
		{"Loch Earn, a hole in the zone", 56.3902, -4.1841, "", lomond},
		{"Ben Lui summit", 56.3965, -4.8107, "", lomond},
		{"Aviemore", 57.1953, -3.8258, "", cairngorms},
		{"Fort William", 56.8198, -5.1052, "", ""},
		{"London", 51.5074, -0.1278, "", ""},
	} {
		got := Lookup(r.lat, r.lon)
		text := func(s *string) string {
			if s == nil {
				return ""
			}
			return *s
		}
		if text(got.Zone) != r.zone || text(got.Park) != r.park {
			t.Errorf("%s: zone %q, park %q, want %q, %q", r.place, text(got.Zone), text(got.Park), r.zone, r.park)
		}
	}
}
