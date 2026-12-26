package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/summits"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/walks"
)

// Each file has the right digest, so the seed must check the contents too.
func TestHikesSeedPayload(t *testing.T) {
	const walkJSON = `{"id":"track","name":"Track","url":"https://www.walkhighlands.co.uk/track.shtml","lat":57,"lon":-4,"duration_h":2,"hours":[]}`
	const prefix = `{"schema_version":2,"walks":[`
	for _, tc := range []struct {
		name, body string
		valid      bool
	}{
		{"valid", prefix + walkJSON + `]}`, true},
		{"empty body", "", false},
		{"empty walks", prefix + `]}`, false},
		{"truncated after a walk", prefix + walkJSON, false},
		{"wrong hours type", prefix + walkJSON + `,{"hours":"unknown"}]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sum := sha256.Sum256([]byte(tc.body))
			path := fmt.Sprintf("data/hikes/v/walks-%x.json", sum[:6])
			files := fstest.MapFS{
				"data/hikes/latest.json": {Data: fmt.Appendf(nil, `{"files":{"walks":"/%s"}}`, path)},
				path:                     {Data: []byte(tc.body)},
			}
			data, err := seed(&http.Client{Transport: http.NewFileTransportFS(files)}, "https://site.example/data/hikes/latest.json")
			if (err == nil) != tc.valid {
				t.Fatalf("valid = %t, want %t, error %v", err == nil, tc.valid, err)
			}
			if tc.valid && (len(data.Walks) != 1 || data.Walks[0].ID != "track") {
				t.Fatalf("seeded walks: %+v", data.Walks)
			}
		})
	}
}

func TestHikesForecastRejectsPartialUpdates(t *testing.T) {
	now := time.Date(2026, 6, 20, 10, 0, 0, 0, time.UTC)
	const data = `"data":{"instant":{"details":{"air_temperature":9,"wind_speed":4}},"next_1_hours":{"details":{"precipitation_amount":2}}}`
	const hour = `{"time":"2026-06-20T12:00:00Z",` + data + `}`
	const prefix = `{"properties":{"timeseries":[`
	w := walk{Lat: 57, Lon: -4}
	if err := forecast(strings.NewReader(prefix+hour+`]}}`), &w, now); err != nil || len(w.Hours) != 1 {
		t.Fatalf("expected one usable hour, got %d, error %v", len(w.Hours), err)
	}
	for _, tc := range []struct{ name, body string }{
		{"empty body", ""},
		{"empty series", prefix + `]}}`},
		{"truncated after a usable hour", prefix + hour + ","},
		{"missing timestamp after a usable hour", prefix + hour + `,{` + data + `}]}}`},
		{"invalid timestamp", prefix + hour + `,{"time":"noon",` + data + `}]}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			last := now.Add(-time.Hour)
			w := walk{Lat: 57, Lon: -4, Fetched: new(last), Hours: [][7]*float64{{new(float64(now.Unix())), new(8.5)}}}
			if err := forecast(strings.NewReader(tc.body), &w, now); err == nil {
				t.Fatal("accepted a broken forecast")
			}
			want := [][7]*float64{{new(float64(now.Unix())), new(8.5)}}
			if w.Fetched == nil || !w.Fetched.Equal(last) || !reflect.DeepEqual(w.Hours, want) {
				t.Fatalf("replaced last forecast: fetched %v, hours %v", w.Fetched, w.Hours)
			}
		})
	}
}

const hillHeader = "Number,Name,Country,Classification,Metres,Latitude,Longitude\n"

func TestHikesHillClassesAndBounds(t *testing.T) {
	const rows = `4,Border,ES,"Hu, G ,D",660,54.5,-9
3,Corbett,S,C,800,57,-4
2,Top,S,"MT,Sim",930,57,-4
1,Munro,S,M,1000,61,-0.5
5,Other,S,"Ma,CT,GT,DD",700,57,-4
6,Outside,E,M,1000,55,-3
`
	body, err := hillIndex(strings.NewReader(hillHeader+rows), "18.6")
	if err != nil {
		t.Fatal(err)
	}
	var got walks.HillDataset
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	want := []walks.Hill{
		{Number: 1, Name: "Munro", Classes: []string{"Munro"}, HeightM: 1000, Lat: 61, Lon: -0.5},
		{Number: 2, Name: "Top", Classes: []string{"Munro Top"}, HeightM: 930, Lat: 57, Lon: -4},
		{Number: 3, Name: "Corbett", Classes: []string{"Corbett"}, HeightM: 800, Lat: 57, Lon: -4},
		{Number: 4, Name: "Border", Classes: []string{"Graham", "Donald"}, HeightM: 660, Lat: 54.5, Lon: -9},
	}
	if !reflect.DeepEqual(got.Hills, want) {
		t.Fatalf("indexed hills %+v, want %+v", got.Hills, want)
	}
}

func TestHikesRejectsInvalidHillIndex(t *testing.T) {
	const good = hillHeader + "1,First,S,M,1000,57,-4\n"
	for _, tc := range []struct{ name, csv string }{
		{"empty", ""},
		{"header only", hillHeader},
		{"no Scottish classes", hillHeader + "1,Other,S,Ma,750,57,-4"},
		{"short row", good + "2,Second,S,M,950,57"},
		{"invalid number", good + "x,Second,S,M,950,57,-4"},
		{"duplicate number", good + "1,Second,S,M,950,57,-4"},
		{"south", good + "2,Second,S,M,950,54.49999,-4"},
		{"north", good + "2,Second,S,M,950,61.00001,-4"},
		{"west", good + "2,Second,S,M,950,57,-9.00001"},
		{"east", good + "2,Second,S,M,950,57,-0.49999"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := hillIndex(strings.NewReader(tc.csv), "18.6"); err == nil {
				t.Fatal("accepted an empty or corrupt hill index")
			}
		})
	}
}

func TestHikesSummitCoordinates(t *testing.T) {
	run := time.Date(2026, 6, 20, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name                           string
		lat, lon, sampleLat, sampleLon float64
		valid                          bool
	}{
		{"southwest corner", 54, -9, 54, -9, true},
		{"northeast corner", 61, 0, 61, 0, true},
		{"south of area", 53.99999, -4, 54, -4, false},
		{"north of area", 61.00001, -4, 61, -4, false},
		{"west of area", 57, -9.00001, 57, -9, false},
		{"east of area", 57, 0.00001, 57, 0, false},
		{"sample outside latitude", 54, -4, 53.99999, -4, false},
		{"sample outside longitude", 57, 0, 57, 0.00001, false},
		{"sample at limit", 57, 0, 57, -0.05, true},
		{"sample too far west", 57, 0, 57, -0.05001, false},
		{"sample too far north", 57, -4, 57.05001, -4, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, err := json.Marshal(summits.Snapshot{
				SchemaVersion: 1, Fixture: true, RunAt: run, GeneratedAt: run,
				Source: summits.Source, LicenseURI: summits.License, Adaptation: summits.Adaptation,
				Points: []summits.Point{{
					ID: "top", WalkID: "route", Kind: "summit", Sampling: "nearest_grid_point",
					CloudReference: "unknown", Lat: tc.lat, Lon: tc.lon,
					SampleLat: tc.sampleLat, SampleLon: tc.sampleLon,
				}},
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := summits.Parse(body); (err == nil) != tc.valid {
				t.Fatalf("valid = %t, want %t, error %v", err == nil, tc.valid, err)
			}
		})
	}
}

func TestHikesCatalogueReplay(t *testing.T) {
	t.Setenv("HIKES_HILLS_ENABLED", "true")
	t.Setenv("CAMPING_MEMBERSHIP_ENABLED", "false")
	now := time.Date(2026, 6, 20, 12, 30, 0, 0, time.UTC)
	fetched := now.Add(-2 * time.Hour)
	routePage := func(name string) walk {
		t.Helper()
		html := fmt.Sprintf(`<link rel="canonical" href="https://www.walkhighlands.co.uk/%s.shtml">
<h1 class="wtitle">%s</h1><a href="https://www.google.com/maps/search/56.1525,-4.6431/">Map</a>
<div id="col"><dl><dt>Distance</dt><dd>12 km</dd><dt>Time</dt><dd>6 hours</dd>
<dt>Ascent</dt><dd>950 m</dd></dl><h2>Summits Climbed</h2><div><a href="/munros/ben-lomond">Ben Lomond</a></div></div>`, name, name)
		_, w, err := page(strings.NewReader(html), nil, 3)
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	track, ridge := routePage("main"), routePage("ridge")
	previous := track
	previous.Fetched = &fetched
	noon := float64(time.Date(2026, 6, 20, 12, 0, 0, 0, time.UTC).Unix())
	previous.Hours = [][7]*float64{{new(noon - 3600)}, {}, {&noon, new(9.5)}}
	generate := func(data snapshot, pages ...walk) []byte {
		t.Helper()
		merge(&data, crawl{routes: pages})
		var buf bytes.Buffer
		if err := encode(&buf, data, now); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	first := generate(snapshot{Fetched: &fetched, Walks: []walk{previous}}, ridge, track)
	var published snapshot
	if err := json.Unmarshal(first, &published); err != nil {
		t.Fatal(err)
	}
	if published.Version != 2 || !published.Generated.Equal(now) || published.Fetched == nil ||
		!published.Fetched.Equal(fetched) || len(published.Walks) != 2 {
		t.Fatalf("unexpected snapshot: %s", first)
	}
	// The route with the shared ID sorts first. The original keeps the start ID.
	for i, want := range []struct{ url, id string }{
		{ridge.URL, "4007aed8-b612-52d1-a508-4de9d938ca10"},
		{track.URL, "9b63e239-91f0-5695-8320-58cf5eda64d6"},
	} {
		w := published.Walks[i]
		if w.URL != want.url || w.ID != want.id || w.Fetched == nil || !w.Fetched.Equal(fetched) ||
			!reflect.DeepEqual(w.Hours, [][7]*float64{{&noon, new(9.5)}}) ||
			!reflect.DeepEqual(w.SummitNames, &[]string{"Ben Lomond"}) {
			t.Fatalf("unexpected route %d: %s", i, first)
		}
	}
	if again := generate(published, track, ridge); !bytes.Equal(first, again) {
		t.Fatalf("replaying the catalogue changed the snapshot:\n%s\n%s", first, again)
	}
}
