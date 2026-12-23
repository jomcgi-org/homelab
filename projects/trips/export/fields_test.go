package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

// The open columns have the shape of the first trip's configuration, which
// kept notes and comments beside the text that the site shows.
func TestExportPublishesOnlyReaderFields(t *testing.T) {
	db, bucket := setup(t)
	if _, err := db.Exec(`UPDATE trips.trips SET short_title='YT', subtitle='One month', default_zoom=5,
days='{"1": {"label": "VAN to KAMLOOPS", "notes": "private note", "Label": "private case"}, "private key": {"label": "private label"}}',
highlights='[{"id": "elk", "type": "private type", "title": "Elk", "day": 2, "image": "img_cover.jpg", "comment": "private comment"}]',
stats='{"coldest_temp": -34, "hotel": "private hotel"}' WHERE slug='yukon';
UPDATE trips.points SET source='private source'`); err != nil {
		t.Fatal(err)
	}
	if err := export(context.Background(), db, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	public := map[string]string{} // The JSON payloads by their kind.
	for _, name := range files(bucket) {
		if !strings.HasSuffix(name, ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(bucket, name))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "private") {
			t.Errorf("%s holds private text: %s", name, data)
		}
		public[filepath.Dir(name)] += string(data)
	}
	if len(public) != 3 {
		t.Fatalf("public JSON %v, want the manifest, the index and one trip", public)
	}
	var index any
	if err := json.Unmarshal([]byte(public["trips/v"]), &index); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"count": 1.0, "trips": []any{map[string]any{"slug": "yukon", "title": "Yukon", "short_title": "YT", "subtitle": "One month", "default_image": "img_cover.jpg"}}}
	if !reflect.DeepEqual(index, want) {
		t.Errorf("public index %v, want %v", index, want)
	}
	trip := `"trip":{"days":{"1":{"label":"VAN to KAMLOOPS"}},"default_image":"img_cover.jpg","default_zoom":5,"highlights":[{"day":2,"id":"elk","image":"img_cover.jpg","title":"Elk"}],"short_title":"YT","slug":"yukon","stats":{"coldest_temp":-34},"subtitle":"One month","title":"Yukon","tz":"America/Vancouver"}}`
	if !strings.HasSuffix(public["trips/v/trip"], trip) {
		t.Errorf("public trip %s, want %s", public["trips/v/trip"], trip)
	}
}

// A field of another type is an error with its place. An absent field is none.
func TestPublicTripTypes(t *testing.T) {
	for raw, place := range map[string]string{
		`{"days": [{"label": "one"}]}`:                   "days",
		`{"days": {"1": "one"}}`:                         "day 1",
		`{"days": {"1": {"label": {"text": "one"}}}}`:    "day 1: label",
		`{"highlights": {"id": "elk"}}`:                  "highlights",
		`{"highlights": [{"title": ["Elk"], "day": 2}]}`: "highlight 0: title",
		`{"highlights": [{"id": "elk"}, {"day": "2"}]}`:  "highlight 1: day",
		`{"stats": "cold"}`:                              "stats",
		`{"stats": {"coldest_temp": "-34"}}`:             "stats: coldest_temp",
	} {
		if public, err := publicTrip(json.RawMessage(raw)); err == nil || !strings.Contains(strings.ToLower(err.Error()), place) {
			t.Errorf("%s became %s (%v), want an error about %s", raw, public, err, place)
		}
	}
	for raw, want := range map[string]string{
		`{}`: `{"days":{},"highlights":[],"stats":{}}`,
		`{"days": null, "highlights": null, "stats": null}`:                                     `{"days":{},"highlights":[],"stats":{}}`,
		`{"days": {"1": null}, "highlights": [{"day": null}], "stats": {"coldest_temp": null}}`: `{"days":{"1":{}},"highlights":[{}],"stats":{}}`,
	} {
		if public, err := publicTrip(json.RawMessage(raw)); err != nil || string(public) != want {
			t.Errorf("%s became %s (%v), want %s", raw, public, err, want)
		}
	}
}

// randomJSON draws names from those that the reader knows, in the right case,
// in another case or with a prefix.
func randomJSON(r *rand.Rand, depth int) any {
	known := []string{"label", "id", "title", "day", "image", "coldest_temp", "1", "days", "stats"}
	switch n := r.IntN(8); {
	case n < 3 && depth > 0:
		fields := map[string]any{}
		for range r.IntN(5) {
			key := known[r.IntN(len(known))]
			switch r.IntN(4) {
			case 0:
				key = "private " + key
			case 1:
				key = strings.ToUpper(key)
			}
			fields[key] = randomJSON(r, depth-1)
		}
		return fields
	case n == 3 && depth > 0:
		return []any{randomJSON(r, depth-1), randomJSON(r, depth-1)}
	case n == 4:
		return r.IntN(100) - 50
	case n == 5:
		return nil
	case n == 6:
		return true
	default:
		return "text"
	}
}

// Whatever the open columns hold, the public trip has only the paths of the
// reader's Trip type, with text and numbers only where that type has them.
func TestPublicTripPaths(t *testing.T) {
	t.Parallel()
	allowed := map[string]*regexp.Regexp{
		"string":                  regexp.MustCompile(`^(days\.[1-9][0-9]*\.label|highlights\[\]\.(id|title|image))$`),
		"float64":                 regexp.MustCompile(`^(highlights\[\]\.day|stats\.coldest_temp)$`),
		"[]interface {}":          regexp.MustCompile(`^highlights$`),
		"map[string]interface {}": regexp.MustCompile(`^(|days(\.[1-9][0-9]*)?|highlights\[\]|stats)$`),
	}
	var check func(path string, value any)
	check = func(path string, value any) {
		if want := allowed[fmt.Sprintf("%T", value)]; want == nil || !want.MatchString(path) {
			t.Errorf("%T at %q", value, path)
		}
		switch value := value.(type) {
		case map[string]any:
			for key, child := range value {
				check(strings.TrimPrefix(path+"."+key, "."), child)
			}
		case []any:
			for _, child := range value {
				check(path+"[]", child)
			}
		}
	}
	r := rand.New(rand.NewPCG(1, 2))
	accepted := 0
	for range 20000 {
		days, highlights := map[string]any{}, []any{}
		for range r.IntN(3) {
			days[fmt.Sprint(r.IntN(15))] = randomJSON(r, 2)
			highlights = append(highlights, randomJSON(r, 2))
		}
		raw, err := json.Marshal(map[string]any{"days": days, "highlights": highlights, "stats": randomJSON(r, 2)})
		if err != nil {
			t.Fatal(err)
		}
		public, err := publicTrip(raw)
		if err != nil {
			continue
		}
		accepted++
		var trip any
		if err = json.Unmarshal(public, &trip); err != nil {
			t.Fatal(err)
		}
		if check("", trip); t.Failed() {
			t.Fatalf("%s became %s", raw, public)
		}
	}
	if accepted < 1000 {
		t.Fatalf("only %d of 20000 trips passed, so the property says little", accepted)
	}
}
