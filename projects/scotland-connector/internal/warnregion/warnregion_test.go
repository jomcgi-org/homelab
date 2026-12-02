package warnregion

import (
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

func TestParseRejectsUnmappedCouncil(t *testing.T) {
	body := `{"source":"x","scale":10000,"councils":[{"code":"S12999999","name":"Nowhere","polygons":[[[0,0,10,0,10,10]]]}]}`
	if _, err := Parse([]byte(body)); err == nil {
		t.Fatal("want an error for a council without a region")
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
