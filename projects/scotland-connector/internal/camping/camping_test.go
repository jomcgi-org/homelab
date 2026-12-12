package camping

import (
	"math"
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
