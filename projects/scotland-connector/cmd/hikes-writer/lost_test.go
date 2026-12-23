package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestLostRoutesAreRestoredOnce(t *testing.T) {
	last := time.Date(2026, 12, 23, 7, 40, 0, 0, time.UTC)
	hour := 4102444800.0
	var data snapshot
	want := map[string]walk{}
	for i, w := range lostRoutes {
		if !strings.HasPrefix(w.URL, walkHighlands) || w.Name == "" || w.Lat < 54.6 || w.Lat > 58.7 || w.Lon < -7.6 || w.Lon > -1.7 ||
			w.Distance < 3 || w.Distance > 40 || w.Ascent < 15 || w.Ascent > 1600 || w.Duration < 1.5 || w.Duration > 12 {
			t.Errorf("implausible route: %+v", w)
		}
		want[w.URL] = w
		neighbour := walk{URL: fmt.Sprintf("%sneighbour-%d.shtml", walkHighlands, i), Name: "Neighbour", Lat: w.Lat, Lon: w.Lon, Fetched: &last, Hours: [][7]*float64{{&hour}}}
		neighbour.ID = startID(neighbour)
		want[neighbour.URL] = neighbour
		data.Walks = append(data.Walks, neighbour)
	}
	if len(want) != 2*57 {
		t.Fatalf("%d URLs, want 57 lost routes and their neighbours", len(want))
	}

	restoreLost(&data)
	ids := map[string]bool{}
	for _, w := range data.Walks {
		expected := want[w.URL]
		if w.Name != expected.Name || start(w) != start(expected) || w.Distance != expected.Distance || w.Ascent != expected.Ascent || w.Duration != expected.Duration {
			t.Errorf("got %+v, want %+v", w, expected)
		}
		if w.ID == "" || expected.ID != "" && w.ID != expected.ID || ids[w.ID] {
			t.Errorf("%s has ID %q, want %q or an ID of its own", w.URL, w.ID, expected.ID)
		}
		// The forecast of the neighbour is for the same point.
		if w.Fetched != &last || len(w.Hours) != 1 {
			t.Errorf("%s has no forecast", w.URL)
		}
		ids[w.ID] = true
	}
	if len(data.Walks) != len(want) {
		t.Fatalf("%d walks, want %d", len(data.Walks), len(want))
	}

	// A later catalogue can drop a route. The next refresh must not add it again.
	for i, w := range data.Walks {
		if w.URL == lostRoutes[0].URL {
			data.Walks = append(data.Walks[:i:i], data.Walks[i+1:]...)
			break
		}
	}
	restoreLost(&data)
	if len(data.Walks) != len(want)-1 {
		t.Fatalf("%d walks after a second refresh, want %d", len(data.Walks), len(want)-1)
	}
}

func TestRefreshPublishesLostRoutes(t *testing.T) {
	body := snapshotOf(seedWalk)
	key := fmt.Sprintf("walks-%x.json", sha256.Sum256(body))
	store := &bucketStore{objects: map[string][]byte{"hikes/" + key: body, "hikes/latest.json": []byte(`{"walks":"` + key + `"}`)}}
	noon := time.Now().UTC().Truncate(24 * time.Hour).Add(36 * time.Hour).Format(time.RFC3339)
	useWriter(t, store, nil, hosts{"api.met.no": func(string) (int, []byte) {
		return http.StatusOK, []byte(`{"properties":{"timeseries":[{"time":"` + noon + `","data":{"instant":{"details":{"air_temperature":3,"wind_speed":4}},"next_1_hours":{"details":{"precipitation_amount":0}}}}]}}`)
	}})
	if err := run("refresh"); err != nil {
		t.Fatal(err)
	}
	var m manifest
	var data snapshot
	if err := json.Unmarshal(store.objects["hikes/latest.json"], &m); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(store.objects["hikes/"+m.Walks], &data); err != nil {
		t.Fatal(err)
	}
	if len(data.Walks) != 1+len(lostRoutes) {
		t.Fatalf("%d walks, want %d", len(data.Walks), 1+len(lostRoutes))
	}
	for _, w := range data.Walks {
		if w.Fetched == nil || len(w.Hours) != 1 {
			t.Errorf("%s has no forecast", w.URL)
		}
	}
}
