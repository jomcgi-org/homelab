package walks

import (
	"encoding/json"
	"slices"
	"testing"
)

// The writer publishes a checked index of hills. One wrong record means that the
// object is not that index, so ParseHills refuses all of it.
func TestParseHillsRefusesAWrongIndex(t *testing.T) {
	hill := func(change func(*Hill)) func(*HillDataset) {
		return func(d *HillDataset) { change(&d.Hills[1]) }
	}
	at := func(lat, lon, height float64) func(*HillDataset) {
		return hill(func(h *Hill) { h.Lat, h.Lon, h.HeightM = lat, lon, height })
	}
	many := func(n int) func(*HillDataset) {
		return func(d *HillDataset) {
			d.Hills = slices.Repeat(d.Hills[:1], n)
			for i := range d.Hills {
				d.Hills[i].Number = i + 1
			}
		}
	}
	for _, c := range []struct {
		name   string
		change func(*HillDataset)
		ok     bool
	}{
		{"the index", func(*HillDataset) {}, true},
		{"each class", hill(func(h *Hill) { h.Classes = slices.Clone(HillClasses) }), true},
		{"the south-west corner", at(54.5, -9, 0.1), true},
		{"the north-east corner", at(61, -0.5, 1999.9), true},
		{"the most hills", many(30000), true},

		{"another schema", func(d *HillDataset) { d.SchemaVersion = 0 }, false},
		{"no hills", many(0), false},
		{"too many hills", many(30001), false},
		{"another database", func(d *HillDataset) { d.Source.Name = "Hills" }, false},
		{"another version", func(d *HillDataset) {
			d.Source.Version, d.Source.Attribution = "18.5", "The Database of British and Irish Hills v18.5"
		}, false},
		{"another attribution", func(d *HillDataset) { d.Source.Attribution = "DoBIH" }, false},
		{"another licence", func(d *HillDataset) { d.Source.License = "https://creativecommons.org/licenses/by/3.0/" }, false},
		{"another address", func(d *HillDataset) { d.Source.URL = "https://example.com/" }, false},
		{"changes that are not named", func(d *HillDataset) { d.Source.Modifications = "" }, false},
		{"no number", hill(func(h *Hill) { h.Number = 0 }), false},
		{"one number twice", hill(func(h *Hill) { h.Number = 1 }), false},
		{"no name", hill(func(h *Hill) { h.Name = "" }), false},
		{"a name without a letter", hill(func(h *Hill) { h.Name = "[-]" }), false},
		{"no class", hill(func(h *Hill) { h.Classes = nil }), false},
		{"an unknown class", hill(func(h *Hill) { h.Classes = []string{"Munro", "Marilyn"} }), false},
		{"one class twice", hill(func(h *Hill) { h.Classes = []string{"Munro", "Munro"} }), false},
		{"too far south", at(54.4, -4, 900), false},
		{"too far north", at(61.1, -4, 900), false},
		{"too far west", at(57, -9.1, 900), false},
		{"too far east", at(57, -0.4, 900), false},
		{"no height", at(57, -4, 0), false},
		{"too high", at(57, -4, 2000), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := hillFixture()
			c.change(d)
			body, err := json.Marshal(d)
			if err != nil {
				t.Fatal(err)
			}
			got, err := ParseHills(body, "h1")
			if (err == nil) != c.ok || (got != nil) != c.ok {
				t.Fatalf("got %v, %v", got != nil, err)
			}
			if c.ok && (got.Version != "h1" || len(got.Hills) != len(d.Hills)) {
				t.Fatalf("version %q, %d hills of %d", got.Version, len(got.Hills), len(d.Hills))
			}
		})
	}
	if _, err := ParseHills([]byte(`{"schema_version":1`), "h1"); err == nil {
		t.Fatal("half an object is an index")
	}
}
