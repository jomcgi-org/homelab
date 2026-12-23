package walks

import (
	"encoding/json"
	"math"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestHillNameKeys(t *testing.T) {
	for _, tc := range []struct {
		name string
		keys []string
	}{
		{"Ben Nevis", []string{"ben nevis"}},
		{"Ben Nevis [Beinn Nibheis]", []string{"ben nevis beinn nibheis", "ben nevis", "beinn nibheis"}},
		{"Bla Bheinn [Blaven]", []string{"bla bheinn blaven", "bla bheinn", "blaven"}},
		{"Ben Macdui [Beinn Macduibh]", []string{"ben macdui beinn macduibh", "ben macdui", "beinn macduibh"}},
		{"Ben Nevis []", []string{"ben nevis"}},
		{"An Teallach - Sgurr Fiona", []string{"an teallach sgurr fiona", "an teallach", "sgurr fiona"}},
		{"Foinaven [Foinne Bhein] - Ganu Mor", []string{"foinaven foinne bhein ganu mor", "foinaven ganu mor", "foinaven", "foinne bhein", "ganu mor"}},
		{"Quinag - Sail Ghorm [Sail Gorm]", []string{"quinag sail ghorm sail gorm", "quinag sail ghorm", "quinag", "sail ghorm", "sail gorm"}},
	} {
		if got := HillNameKeys(tc.name); !reflect.DeepEqual(got, tc.keys) {
			t.Fatalf("%s: got %v, want %v", tc.name, got, tc.keys)
		}
		d := hillFixture()
		d.Hills = d.Hills[:1]
		d.Hills[0].Name = tc.name
		for _, key := range tc.keys {
			w := &Walk{SummitNames: []string{key}, Lat: 56.79685, Lon: -5.00351, LengthKm: 17}
			if hits, inferred := d.Match(w); len(hits) != 1 || inferred {
				t.Fatalf("%s: %+v, inferred=%v", key, hits, inferred)
			}
		}
	}
}

func hillFixture() *HillDataset {
	return &HillDataset{SchemaVersion: 1, Source: HillSource{Name: "DoBIH", Version: "18.6", Attribution: "The Database of British and Irish Hills v18.6", URL: HillSourceURL, License: HillLicense, Modifications: "Filtered to Scotland; joined to walks."}, Hills: []Hill{
		{Number: 1, Name: "Ben Nevis", Classes: []string{"Munro"}, Lat: 56.79685, Lon: -5.00351, HeightM: 1345},
		{Number: 2, Name: "Unrelated", Classes: []string{"Corbett"}, Lat: 56.8, Lon: -5.04, HeightM: 800},
	}}
}

// Only the h that softens a Gaelic consonant is not part of a name.
func TestHillKeySpellings(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		same bool
	}{
		{"Càrn Eige", "Carn Eighe", true},
		{"Meall Bhuidhe", "Meall Buidhe", true},
		{"Rhinns of Kells", "Rinns of Kells", false},
		{"Ben Hope", "Ben Ope", false},
	} {
		if (HillKey(tc.a) == HillKey(tc.b)) != tc.same {
			t.Errorf("%q and %q: one name is %v", tc.a, tc.b, !tc.same)
		}
	}
}

// Two hills can have names that differ only in a space, so the same spaces come first.
func TestHillNamed(t *testing.T) {
	d := &HillDataset{Version: "h"}
	for i, name := range []string{"Ben Vane", "Benvane", "Cairn Gorm", "The Storr", "Merrick", "Meall Buidhe", "Ben Nevis [Beinn Nibheis]", "An Teallach - Sgurr Fiona", "Croft Head", "Mam Hael", "Ben More", "Beinn Mhor", "Beinn Alligin", "Mount Keen"} {
		d.Hills = append(d.Hills, Hill{Number: i + 1, Name: name})
	}
	walks := (&Dataset{Version: "w"}).WithHills(d)
	for typed, want := range map[string]string{
		"Ben Vane": "Ben Vane", "BENVANE": "Benvane", "The Ben Vane": "Ben Vane", "the benvane": "Benvane",
		"Cairngorm": "Cairn Gorm", "The Cairngorm": "Cairn Gorm", "Storr": "The Storr", "The Merrick": "Merrick", "Meall Bhuidhe": "Meall Buidhe",
		"beinn nibheis": "Beinn Nibheis", "Beinn-Nibeis": "Beinn Nibheis", "An Teallach": "An Teallach", "Sgùrr Fiona": "Sgurr Fiona",
		"Benv ane": "Ben Vane", // near both, so the first by the alphabet
		// Without the space, HillKey takes the h of "Head" for a softened t.
		"Crofthead": "Croft Head", "The Mamhael": "Mam Hael",
		"Ben Alligin": "Beinn Alligin", "Bein Alligin": "Beinn Alligin", "Mt. Keen": "Mount Keen", "Mountkeen": "Mount Keen",
		"Ben More": "Ben More", "Beinn More": "Ben More", "Beinn Mhor": "Beinn Mhor", "Ben Mhor": "Beinn Mhor",
		"Nevis": "", "Ben": "", "Blaven": "", "The": "",
	} {
		key := ""
		if want != "" {
			key = HillKey(want)
		}
		if got := walks.HillNamed(typed); got != key {
			t.Errorf("%q means %q, want %q", typed, got, key)
		}
	}
	if got := (&Dataset{}).HillNamed("Ben Vane"); got != "" {
		t.Errorf("walks without hills know %q", got)
	}
}

func TestHillJoins(t *testing.T) {
	d := hillFixture()
	base := Walk{Name: "Ben Nevis via the mountain track", Lat: 56.8108, Lon: -5.076, LengthKm: 17, AscentM: 1350, DurationH: 9, cosLat: 0.5474}
	for _, tc := range []struct {
		name     string
		names    []string
		ascent   int
		want     int
		inferred bool
	}{
		{"unknown coverage", nil, 1350, 1, true},
		{"explicit", []string{"Ben Nevis", "Ben Nevis"}, 1350, 1, false},
		{"empty list", []string{}, 1350, 0, false},
		{"unresolved explicit", []string{"Unknown"}, 1350, 0, false},
		{"insufficient ascent", nil, 100, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := base
			w.SummitNames = tc.names
			w.AscentM = tc.ascent
			hits, inferred := d.Match(&w)
			if len(hits) != tc.want || inferred != tc.inferred {
				t.Fatalf("%+v inferred=%v", hits, inferred)
			}
			if len(hits) > 0 && (hits[0].Name != "Ben Nevis" || hits[0].HeightM != 1345 || hits[0].Class != "Munro") {
				t.Fatal(hits)
			}
		})
	}
	// A nearby duplicate makes a name ambiguous, even with explicit evidence.
	duplicate := d.Hills[0]
	duplicate.Number = 3
	d.Hills = append(d.Hills, duplicate)
	for _, names := range [][]string{nil, {"Ben Nevis"}} {
		w := base
		w.SummitNames = names
		if hits, inferred := d.Match(&w); len(hits) != 0 || inferred {
			t.Fatalf("ambiguous %+v %v", hits, inferred)
		}
	}
	d.Hills[2].Lat = 59
	base.SummitNames = []string{"Ben Nevis"}
	if hits, _ := d.Match(&base); len(hits) != 1 {
		t.Fatal(hits)
	}
	// Multiple classes survive one explicit summit match.
	d.Hills[0].Classes = []string{"Graham", "Donald"}
	if hits, _ := d.Match(&base); len(hits) != 2 {
		t.Fatal(hits)
	}
}

// A walk without a summit list climbs the hills that its name holds.
func TestHillsFromTheNameOfAWalk(t *testing.T) {
	d := &HillDataset{Version: "h", Hills: []Hill{
		{Number: 1, Name: "An Teallach - Bidein a' Ghlas Thuill", Classes: []string{"Munro"}, Lat: 57.8066, Lon: -5.2525, HeightM: 1062},
		{Number: 2, Name: "An Teallach - Sgurr Fiona", Classes: []string{"Munro"}, Lat: 57.7983, Lon: -5.2567, HeightM: 1059},
		{Number: 3, Name: "Stob Dubh", Classes: []string{"Corbett"}, Lat: 56.6161, Lon: -5.0344, HeightM: 883},
		{Number: 4, Name: "Buachaille Etive Beag - Stob Dubh", Classes: []string{"Munro"}, Lat: 56.6469, Lon: -4.9562, HeightM: 956},
		{Number: 5, Name: "Meall Garbh", Classes: []string{"Munro"}, Lat: 57.80, Lon: -5.30, HeightM: 900},
		{Number: 6, Name: "Meall Garbh", Classes: []string{"Corbett"}, Lat: 57.80, Lon: -5.28, HeightM: 800},
		{Number: 7, Name: "Creag Mhor", Classes: []string{"Munro"}, Lat: 57.80, Lon: -5.27, HeightM: 1047},
		{Number: 8, Name: "Creag Mhor of the North", Classes: []string{"Corbett"}, Lat: 59.00, Lon: -4.00, HeightM: 800},
		{Number: 10, Name: "Beinn Fhada - Meall Garbh", Classes: []string{"Graham"}, Lat: 57.80, Lon: -5.29, HeightM: 700},
		{Number: 9, Name: "Ben Tee [Beinn an t-Sidhein]", Classes: []string{"Graham", "Donald"}, Lat: 57.81, Lon: -5.26, HeightM: 904},
		{Number: 11, Name: "Carn Eighe", Classes: []string{"Munro"}, Lat: 57.80, Lon: -5.25, HeightM: 1183},
		{Number: 1240, Name: "Sgurr Dearg - Inaccessible Pinnacle [In Pinn]", Classes: []string{"Munro"}, Lat: 57.80, Lon: -5.26, HeightM: 986},
	}}
	const bidein, fiona = "An Teallach - Bidein a' Ghlas Thuill", "An Teallach - Sgurr Fiona"
	dundonnell := Walk{Lat: 57.8415, Lon: -5.2103, LengthKm: 19, AscentM: 1370}
	etive := Walk{Lat: 56.6200, Lon: -5.0100, LengthKm: 14, AscentM: 980}
	for _, tc := range []struct {
		name   string
		walk   Walk
		change func(*Walk)
		want   []string
	}{
		{"An Teallach from Dundonnell", dundonnell, nil, []string{bidein, fiona}},
		{"Sgurr Fiona by the corrie", dundonnell, nil, []string{fiona}},
		{"SGÙRR FIONA and Bidein a'Ghlas Thuill", dundonnell, nil, []string{bidein, fiona}},
		{"Loch na Sealga", dundonnell, nil, nil},
		// The two sources differ in an h that softens a consonant.
		{"Càrn Eige and Creagh Mòr", dundonnell, nil, []string{"Carn Eighe", "Creag Mhor"}},
		// The route goes to the foot of the pinnacle. The rest is a rock climb.
		{"Sgurr Dearg and the In Pinn", dundonnell, nil, nil},
		// The hill of that name wins over a summit of a massif.
		{"Stob Dubh, Glen Etive", etive, nil, []string{"Stob Dubh"}},
		{"Buachaille Etive Beag", etive, nil, []string{"Buachaille Etive Beag - Stob Dubh"}},
		{"Meall Garbh", dundonnell, nil, nil}, // two hills of that name, and a summit of a massif
		{"Creag Mhor", dundonnell, nil, []string{"Creag Mhor"}},
		{"Creag Mhor of the North", dundonnell, nil, nil}, // another hill, out of reach
		{"Beinn an t-Sidhein and Creag Mhor", dundonnell, nil, []string{"Ben Tee [Beinn an t-Sidhein]", "Ben Tee [Beinn an t-Sidhein]", "Creag Mhor"}},
		// 1,062 m less 700 m needs 362 m of ascent. Sgurr Fiona needs 359 m.
		{"An Teallach viewpoint", dundonnell, func(w *Walk) { w.AscentM = 362 }, []string{bidein, fiona}},
		{"An Teallach viewpoint", dundonnell, func(w *Walk) { w.AscentM = 361 }, []string{fiona}},
		{"An Teallach viewpoint", dundonnell, func(w *Walk) { w.AscentM = 358 }, nil},
		// Bidein is 4.6 km from the start, and Sgurr Fiona 5.5 km.
		{"An Teallach", dundonnell, func(w *Walk) { w.LengthKm = 10 }, []string{bidein}},
		{"An Teallach", dundonnell, func(w *Walk) { w.LengthKm = 9 }, nil},
		{"An Teallach", dundonnell, func(w *Walk) { w.Lat, w.LengthKm = 57.98, 45 }, []string{bidein, fiona}}, // 19 and 20 km
		{"An Teallach", dundonnell, func(w *Walk) { w.Lat, w.LengthKm = 58.05, 200 }, nil},                    // more than 25 km
		// The list of the page decides, also when it is empty.
		{"An Teallach", dundonnell, func(w *Walk) { w.SummitNames = []string{} }, nil},
		{"An Teallach", dundonnell, func(w *Walk) { w.SummitNames = []string{"Sgurr Fiona", "Sgùrr Fiona"} }, []string{fiona}},
		{"Sgurr Dearg", dundonnell, func(w *Walk) { w.SummitNames = []string{"Inaccessible Pinnacle"} }, []string{"Sgurr Dearg - Inaccessible Pinnacle [In Pinn]"}},
	} {
		w := tc.walk
		w.Name = tc.name
		if tc.change != nil {
			tc.change(&w)
		}
		w.cosLat = math.Cos(w.Lat * math.Pi / 180)
		hits, inferred := d.Match(&w)
		var got []string
		for _, h := range hits {
			got = append(got, h.Name)
		}
		slices.Sort(got)
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s, %g km, %d m: %q, want %q", tc.name, w.LengthKm, w.AscentM, got, tc.want)
		}
		if inferred != (w.SummitNames == nil && len(hits) > 0) {
			t.Errorf("%s: inferred = %v", tc.name, inferred)
		}
	}
}

// The reference splits a name at its longest hill name, first from the left,
// and reads both sides in the same way.
func TestHillNamesInAName(t *testing.T) {
	words := []string{"ben", "mor", "stob"}
	r := rand.New(rand.NewPCG(1, 2))
	some := func(n int) []string {
		out := make([]string, 1+r.IntN(n))
		for i := range out {
			out[i] = words[r.IntN(len(words))]
		}
		return out
	}
	found := 0
	for range 5000 {
		index := hillIndex{}
		for range 1 + r.IntN(5) {
			index[strings.Join(some(3), " ")] = []indexedHill{{}}
		}
		var read func(name []string) []string
		read = func(name []string) []string {
			for n := len(name); n > 0; n-- {
				for i := 0; i+n <= len(name); i++ {
					if key := strings.Join(name[i:i+n], " "); index[key] != nil {
						return append(append(read(name[:i]), key), read(name[i+n:])...)
					}
				}
			}
			return nil
		}
		name := some(7)
		got, want := index.within(strings.Join(name, " ")), read(name)
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Fatalf("%q with %v: %q, want %q", name, index, got, want)
		}
		found += len(got)
	}
	if found < 5000 {
		t.Fatalf("%d names found is too few", found)
	}
}

func TestHillSnapshotValidationAndDisabledCompatibility(t *testing.T) {
	d := hillFixture()
	b, _ := json.Marshal(d)
	if _, err := ParseHills(b, "h1"); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*HillDataset){
		func(d *HillDataset) { d.Source.Version = "" }, func(d *HillDataset) { d.Source.Modifications = "" },
		func(d *HillDataset) { d.SchemaVersion = 2 }, func(d *HillDataset) { d.Hills[0].Lat = 51 },
		func(d *HillDataset) { d.Hills[0].Classes = []string{"Marilyn"} }, func(d *HillDataset) { d.Hills[1].Number = 1 },
	} {
		bad := hillFixture()
		mutate(bad)
		b, _ := json.Marshal(bad)
		if _, err := ParseHills(b, "bad"); err == nil {
			t.Fatal("accepted invalid snapshot")
		}
	}
	walks := &Dataset{Version: "old", Walks: []Walk{{Name: "No hills"}}}
	if walks.WithHills(nil) != walks {
		t.Fatal("disabled path changed")
	}
	joined := walks.WithHills(d)
	if joined == walks || walks.HillSource != nil || joined.Version == walks.Version {
		t.Fatal("shared snapshot mutated")
	}
	if !joined.HillsInferred || joined.Walks[0].HillsInferred {
		t.Fatal("a walk without a summit list and without a match")
	}
	walks.Walks[0].SummitNames = []string{}
	if walks.WithHills(d).HillsInferred {
		t.Fatal("every walk has a summit list")
	}
}
