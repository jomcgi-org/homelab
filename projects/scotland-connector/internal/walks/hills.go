package walks

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
)

const (
	HillLicense   = "https://creativecommons.org/licenses/by/4.0/"
	HillSourceURL = "https://www.hill-bagging.co.uk/dobih/"
	// CC BY asks for the changes to the data: the writer filters it, and the
	// connector matches it.
	HillModifications = "Filtered to Scottish hill classes and matched to the names of walks and their summits."
)

var HillClasses = []string{"Munro", "Munro Top", "Corbett", "Graham", "Donald"}

type HillSource struct {
	Name          string `json:"name"`
	Version       string `json:"version"`
	Attribution   string `json:"attribution"`
	URL           string `json:"url"`
	License       string `json:"license"`
	Modifications string `json:"modifications"`
}

type Hill struct {
	Number  int      `json:"number"`
	Name    string   `json:"name"`
	Classes []string `json:"classes"`
	Lat     float64  `json:"lat"`
	Lon     float64  `json:"lon"`
	HeightM float64  `json:"height_m"`
}

// HillMatch repeats a multi-class hill once per class, preserving the API's
// singular class field without discarding overlapping classifications.
type HillMatch struct {
	Name    string  `json:"name"`
	Class   string  `json:"class"`
	HeightM float64 `json:"height_m"`
}

type HillDataset struct {
	SchemaVersion int        `json:"schema_version"`
	Source        HillSource `json:"source"`
	Hills         []Hill     `json:"hills"`
	Version       string     `json:"-"`
}

func ParseHills(body []byte, version string) (*HillDataset, error) {
	var d HillDataset
	if err := json.Unmarshal(body, &d); err != nil {
		return nil, err
	}
	if d.SchemaVersion != 1 || len(d.Hills) == 0 || len(d.Hills) > 30000 ||
		d.Source.Name != "DoBIH" || d.Source.Version != "18.6" || d.Source.Attribution != "The Database of British and Irish Hills v"+d.Source.Version ||
		d.Source.License != HillLicense || d.Source.URL != HillSourceURL || d.Source.Modifications == "" {
		return nil, fmt.Errorf("hills: invalid schema or missing source provenance")
	}
	seen := map[int]bool{}
	for _, h := range d.Hills {
		if seen[h.Number] || h.Number <= 0 || Normalize(h.Name) == "" || len(h.Classes) == 0 ||
			!(h.Lat >= 54.5 && h.Lat <= 61 && h.Lon >= -9 && h.Lon <= -0.5 && h.HeightM > 0 && h.HeightM < 2000) {
			return nil, fmt.Errorf("hills: invalid or duplicate hill")
		}
		seen[h.Number] = true
		classes := map[string]bool{}
		for _, c := range h.Classes {
			if !ValidHillClass(c) || classes[c] {
				return nil, fmt.Errorf("hills: invalid class")
			}
			classes[c] = true
		}
	}
	d.Version = version
	return &d, nil
}

func ValidHillClass(c string) bool {
	for _, allowed := range HillClasses {
		if c == allowed {
			return true
		}
	}
	return false
}

// nameKind says how a name relates to a hill. A lower kind wins.
type nameKind int

const (
	fullName   nameKind = iota // "An Teallach - Sgurr Fiona", or "Blaven"
	massifName                 // "An Teallach"
	summitName                 // "Sgurr Fiona"
	nameKinds
)

type hillName struct {
	key  string
	kind nameKind
}

var bracketed = regexp.MustCompile(`\[[^\]]*\]`)

// hillNames lists the names of a hill. Each part of "massif - summit" is a
// name, and so is each alias in brackets.
func hillNames(name string) []hillName {
	var names []hillName
	add := func(kind nameKind, aliases ...string) {
		for _, alias := range aliases {
			key := Normalize(alias)
			if key != "" && !slices.ContainsFunc(names, func(n hillName) bool { return n.key == key }) {
				names = append(names, hillName{key, kind})
			}
		}
	}
	aliases := func(part string) []string {
		return strings.FieldsFunc(part, func(r rune) bool { return r == '[' || r == ']' })
	}
	add(fullName, name, bracketed.ReplaceAllString(name, " "))
	if massif, summit, ok := strings.Cut(name, " - "); ok {
		add(massifName, aliases(massif)...)
		add(summitName, aliases(summit)...)
	} else {
		add(fullName, aliases(name)...)
	}
	return names
}

// HillNameKeys returns each normalized name that a hill_name filter can use.
func HillNameKeys(name string) []string {
	var keys []string
	for _, n := range hillNames(name) {
		keys = append(keys, n.key)
	}
	return keys
}

// lenited is a consonant that Gaelic softens with an h. Two sources can spell
// one name with and without it: "Meall Bhuidhe" is DoBIH's "Meall Buidhe".
var lenited = regexp.MustCompile(`([bcdfgmpst])h`)

// HillKey is the form in which two hill names are compared.
func HillKey(name string) string { return lenited.ReplaceAllString(Normalize(name), "$1") }

// hillIndex finds hills by the HillKey of each of their names.
type hillIndex map[string][]indexedHill

type indexedHill struct {
	Hill
	kind nameKind
}

func (d *HillDataset) nameIndex() hillIndex {
	index := hillIndex{}
	for _, h := range d.Hills {
		for _, n := range hillNames(h.Name) {
			key := HillKey(n.key)
			if !slices.ContainsFunc(index[key], func(x indexedHill) bool { return x.Number == h.Number }) {
				index[key] = append(index[key], indexedHill{h, n.kind})
			}
		}
	}
	return index
}

// meant is the hills that a name means on a walk. Only hills in reach of its
// start count. A massif means each of its summits. Otherwise two hills with
// one name leave no match.
func (x hillIndex) meant(key string, w *Walk) []Hill {
	var found [nameKinds][]Hill
	for _, h := range x[key] {
		if w.DistanceKm(h.Lat, h.Lon) <= math.Min(25, w.LengthKm/2) {
			found[h.kind] = append(found[h.kind], h.Hill)
		}
	}
	for kind, hills := range found {
		if len(hills) == 1 || nameKind(kind) == massifName && len(hills) > 1 {
			return hills
		}
		if len(hills) > 1 {
			return nil
		}
	}
	return nil
}

// within lists the hill names that a walk's name holds. The longest name takes
// its words first, also when its hill is out of reach: "Sgorr nam Fiannaidh"
// does not also mean a hill named "Sgorr".
func (x hillIndex) within(name string) []string {
	var keys []string
	words := strings.Fields(HillKey(name))
	for n := len(words); n > 0; n-- {
		for i := 0; i+n <= len(words); i++ {
			key := strings.Join(words[i:i+n], " ")
			if len(x[key]) > 0 {
				keys = append(keys, key)
				clear(words[i : i+n]) // no name has an empty word
			}
		}
	}
	return keys
}

// highestStartM is above each place in Scotland where a walk can start: the
// highest public road reaches 670 m.
const highestStartM = 700

// inaccessiblePinnacle is the one Munro that needs a rock climb. A walk that
// has it in its name goes to its foot.
const inaccessiblePinnacle = 1240

func (d *HillDataset) Match(w *Walk) ([]HillMatch, bool) {
	return matchHills(w, d.nameIndex())
}

// matchHills joins a walk to the hills that it climbs. The summit list of the
// walk's page decides. A walk without that list is matched by its own name,
// and the second result is true: the match is inferred.
func matchHills(w *Walk, index hillIndex) ([]HillMatch, bool) {
	var matches []Hill
	seen := map[int]bool{}
	add := func(hills []Hill) {
		for _, h := range hills {
			if !seen[h.Number] {
				matches = append(matches, h)
				seen[h.Number] = true
			}
		}
	}
	for _, name := range w.SummitNames {
		add(index.meant(HillKey(name), w))
	}
	if w.SummitNames == nil {
		for _, key := range index.within(w.Name) {
			// A path below a hill can have its name too.
			add(slices.DeleteFunc(index.meant(key, w), func(h Hill) bool {
				return h.Number == inaccessiblePinnacle || float64(w.AscentM) < h.HeightM-highestStartM
			}))
		}
	}
	var out []HillMatch
	for _, h := range matches {
		for _, c := range h.Classes {
			out = append(out, HillMatch{h.Name, c, h.HeightM})
		}
	}
	return out, w.SummitNames == nil && len(out) > 0
}

// spoken has the words that people also type for the first word of a hill name.
var spoken = strings.NewReplacer(" beinn ", " ben ", " bein ", " ben ", " mt ", " mount ")

// HillNamed returns the HillKey of the hill name that a person means, or nothing.
// A leading "the" does not count. Spaces do not count either, unless a name has the
// same ones: "Cairngorm" is Cairn Gorm, and "Ben Vane" and "Benvane" are two hills.
// Last, "Ben" can mean "Beinn".
func (d *Dataset) HillNamed(typed string) string {
	typed = HillKey(typed)
	article := HillKey("the") + " "
	bare := func(key string) string { return strings.TrimPrefix(key, article) }
	// Without its space, the h of "Croft Head" is after a t, so it goes too.
	joined := func(key string) string {
		return lenited.ReplaceAllString(strings.ReplaceAll(bare(key), " ", ""), "$1")
	}
	english := func(key string) string { return joined(spoken.Replace(" " + bare(key) + " ")) }
	for _, form := range []func(key string) string{bare, joined, english} {
		found, want := "", form(typed)
		for key := range d.hillNames {
			if form(key) == want && (found == "" || key < found) {
				found = key
			}
		}
		if found != "" {
			return found
		}
	}
	return ""
}

// WithHills leaves the shared snapshot immutable. No hill source means the
// old dataset, including its version and answer shape, is used unchanged.
func (d *Dataset) WithHills(h *HillDataset) *Dataset {
	if h == nil {
		return d
	}
	out := *d
	out.Walks = append([]Walk(nil), d.Walks...)
	out.HillSource = &h.Source
	out.Version = d.Version + "|hills:" + h.Version
	out.hillNames = h.nameIndex()
	for i := range out.Walks {
		w := &out.Walks[i]
		w.Hills, w.HillsInferred = matchHills(w, out.hillNames)
		out.HillsInferred = out.HillsInferred || w.SummitNames == nil
	}
	return &out
}
