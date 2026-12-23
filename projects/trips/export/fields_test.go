package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The open columns have the shape of the first trip's configuration, which
// kept notes and comments beside the text that the site shows.
func TestExportPublishesOnlyReaderFields(t *testing.T) {
	db, bucket := setup(t)
	if _, err := db.Exec(`UPDATE trips.trips SET
days='{"1": {"label": "VAN to KAMLOOPS", "notes": "private note", "Label": "private case"}, "private key": {"label": "private label"}}',
highlights='[{"id": "elk", "type": "private type", "title": "Elk", "day": 2, "image": "img_cover.jpg", "comment": "private comment"}]',
stats='{"coldest_temp": -34, "hotel": "private hotel"}' WHERE slug='yukon';
UPDATE trips.points SET source='private source'`); err != nil {
		t.Fatal(err)
	}
	if err := export(context.Background(), db, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	var trip struct{ Trip json.RawMessage }
	payloads := 0
	for _, name := range files(bucket) {
		if !strings.HasSuffix(name, ".json") {
			continue
		}
		payloads++
		data, err := os.ReadFile(filepath.Join(bucket, name))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "private") {
			t.Errorf("%s holds private text: %s", name, data)
		}
		if strings.HasPrefix(name, "trips/v/trip/") {
			if err = json.Unmarshal(data, &trip); err != nil {
				t.Fatal(err)
			}
		}
	}
	if payloads != 3 {
		t.Fatalf("%d public JSON files, want the manifest, the index and one trip", payloads)
	}
	want := `{"days":{"1":{"label":"VAN to KAMLOOPS"}},"default_image":"img_cover.jpg","default_zoom":null,"highlights":[{"day":2,"id":"elk","image":"img_cover.jpg","title":"Elk"}],"short_title":null,"slug":"yukon","stats":{"coldest_temp":-34},"subtitle":null,"title":"Yukon","tz":"America/Vancouver"}`
	if string(trip.Trip) != want {
		t.Errorf("public trip %s, want %s", trip.Trip, want)
	}
}

func TestPublicTripRefusesWrongTypes(t *testing.T) {
	for _, raw := range []string{
		`{"days": [{"label": "one"}]}`,
		`{"days": {"1": "one"}}`,
		`{"days": {"1": {"label": {"text": "one"}}}}`,
		`{"highlights": [{"day": "2"}]}`,
		`{"stats": {"coldest_temp": "-34"}}`,
	} {
		if public, err := publicTrip(json.RawMessage(raw)); err == nil {
			t.Errorf("%s became %s, want an error", raw, public)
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
