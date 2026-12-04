package camping

import "testing"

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
