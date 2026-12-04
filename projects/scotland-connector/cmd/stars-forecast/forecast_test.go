package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func winterInput() (site, []entry) {
	s := site{location: location{Lat: 56.25, Lon: -4.5}}
	entries := make([]entry, 72)
	start := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	for i := range entries {
		entries[i].Time = start.Add(time.Duration(i) * time.Hour).Format(time.RFC3339)
		cloud := float64(i % 20)
		entries[i].Data.Instant.Details.Cloud = &cloud
	}
	return s, entries
}

func TestPythonWinterHours(t *testing.T) {
	s, entries := winterInput()
	h := sha256.New()
	for _, hour := range score(s, entries) {
		fmt.Fprintf(h, "%s %.1f %.0f\n", hour.Time.Format(time.RFC3339), hour.Sun, hour.Cloud)
	}
	if got := fmt.Sprintf("%x", h.Sum(nil)); got != "a6fe94ec17e06a6f27b9695fb6deb560970cdd382146643143241f48281bfca8" {
		t.Fatalf("hours differ from Python: %s", got)
	}
}

func BenchmarkWinterBatch(b *testing.B) {
	s, entries := winterInput()
	for n := 0; n < b.N; n++ {
		batch := make([][]hour, 500)
		for i := range batch {
			batch[i] = score(s, entries)
		}
		runtime.KeepAlive(batch)
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestRefreshGeneration(t *testing.T) {
	t.Setenv("STARS_ARCHIVE_ELAPSED", "")
	ctx := context.Background()
	oldTime := "2026-01-01T00:00:00.000000+00:00"
	// Winter midnight is below nautical darkness at both sites.
	at := time.Date(time.Now().Year()+1, 1, 1, 0, 0, 0, 0, time.UTC)
	objects := map[string][]byte{
		"/source/grid.json":        []byte(`[{"id":"a","lat":56,"lon":-4},{"id":"b","lat":57,"lon":-4}]`),
		"/source/climatology.json": []byte(`[{"site_id":"a","month":2,"dark_hours":7,"clear_dark_hours":3}]`),
	}
	j := sha256.Sum256([]byte("b"))[0] % shards
	objects["/state/"+shardKey(int(j))], _ = json.Marshal(map[string]forecast{"b": {oldTime, []hour{{at, 2, -20}}}})
	var writes []string
	var failPrefix string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.URL.Path
		if r.URL.Query().Get("list-type") == "2" {
			fmt.Fprint(w, "<ListBucketResult/>")
			return
		}
		if r.Method == "PUT" {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
			}
			if fmt.Sprintf("%x", sha256.Sum256(body)) != r.Header.Get("X-Amz-Content-Sha256") {
				t.Error("wrong upload digest")
			}
			writes = append(writes, key)
			if failPrefix != "" && strings.HasPrefix(key, failPrefix) {
				http.Error(w, "fixture upload failure", http.StatusInternalServerError)
				return
			}
			objects[key] = body
			return
		}
		data, ok := objects[key]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("ETag", `"fixture"`)
		w.Write(data)
	}))
	defer srv.Close()
	for _, prefix := range []string{"SOURCE_", "STATE_", "PUBLIC_"} {
		t.Setenv(prefix+"AWS_ENDPOINT_URL", srv.URL)
		t.Setenv(prefix+"BUCKET", strings.ToLower(strings.TrimSuffix(prefix, "_")))
		t.Setenv(prefix+"AWS_ACCESS_KEY_ID", "fixture")
		t.Setenv(prefix+"AWS_SECRET_ACCESS_KEY", "fixture")
	}
	// The inputs sync hook imports both before the refresh CronJob syncs.
	if err := run(ctx, "inputs"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"grid", "climatology"} {
		key := "/" + name + ".json"
		if string(objects["/source"+key]) != string(objects["/state"+key]) {
			t.Fatalf("import changed %s", name)
		}
	}
	delete(objects, "/source/climatology.json")
	if err := run(ctx, "climatology"); err == nil {
		t.Fatal("imported a missing climatology")
	}
	allFailed := false
	previous := http.DefaultTransport
	defer func() { http.DefaultTransport = previous }()
	http.DefaultTransport = roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "api.met.no" {
			return previous.RoundTrip(r)
		}
		status := 200
		if allFailed || r.URL.Query().Get("lat") == "57" {
			status = 503
		}
		body := fmt.Sprintf(`{"properties":{"timeseries":[{"time":%q,"data":{"instant":{"details":{"cloud_area_fraction":0}}}}]}}`, at.Format(time.RFC3339))
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
	})
	if err := run(ctx, "refresh"); err != nil {
		t.Fatal(err)
	}
	if writes[len(writes)-1] != "/public/latest.json" {
		t.Fatal(writes)
	}
	var manifest struct{ Files map[string]string }
	if err := json.Unmarshal(objects["/public/latest.json"], &manifest); err != nil {
		t.Fatal(err)
	}
	read := func(k string, out any) {
		t.Helper()
		key := manifest.Files[k]
		data := objects["/public/"+key]
		if !strings.HasSuffix(key, fmt.Sprintf("-%x.json", sha256.Sum256(data))) {
			t.Fatal(key)
		}
		if err := json.Unmarshal(data, out); err != nil {
			t.Fatal(err)
		}
	}
	var public struct {
		Count    int
		Darkness string
		Sites    []result
	}
	read("sites", &public)
	if public.Count != 2 || public.Darkness != "astronomical" || len(public.Sites) != 2 {
		t.Fatal(public)
	}
	for _, s := range public.Sites {
		if s.Dark != 1 || s.Twilight != 1 || len(s.Best) != 1 || s.Fetched == nil {
			t.Fatal(s)
		}
		if (s.ID == "b") != (*s.Fetched == oldTime) {
			t.Fatal(s)
		}
	}
	var compact struct{ Sites []mapSite }
	read("map", &compact)
	if len(compact.Sites) != 2 || compact.Sites[1].Dark != 1 {
		t.Fatal(compact)
	}
	var history struct{ Sites []historySite }
	read("historyMap", &history)
	if len(history.Sites) != 1 || history.Sites[0].Dark[1] != 7 || history.Sites[0].Clear[1] != 3 {
		t.Fatal(history)
	}
	const latest = "/public/latest.json"
	seed := string(objects[latest])
	// Change the provider's response so a successful retry publishes a new generation.
	at = at.Add(time.Hour)
	for _, dataset := range []string{"map", "history-map"} {
		failPrefix = "/public/stars/" + dataset + "-"
		writes = nil
		if err := run(ctx, "refresh"); err == nil {
			t.Fatalf("refresh succeeded despite failed %s upload", dataset)
		}
		if !slices.ContainsFunc(writes, func(key string) bool { return strings.HasPrefix(key, failPrefix) }) {
			t.Fatalf("missing %s upload attempt in %v", dataset, writes)
		}
		if slices.Contains(writes, latest) || string(objects[latest]) != seed {
			t.Fatalf("refresh published after failed %s upload: %v", dataset, writes)
		}
		for _, key := range []string{"sites", "map", "historyMap"} {
			read(key, new(json.RawMessage))
		}
	}
	failPrefix = ""
	if err := run(ctx, "refresh"); err != nil {
		t.Fatal(err)
	}
	if string(objects[latest]) == seed {
		t.Fatal("retry did not publish a new generation")
	}
	manifest.Files = nil
	if err := json.Unmarshal(objects[latest], &manifest); err != nil {
		t.Fatal(err)
	}
	if len(manifest.Files) != 3 {
		t.Fatalf("retry published unexpected files: %v", manifest.Files)
	}
	for _, key := range []string{"sites", "map", "historyMap"} {
		read(key, new(json.RawMessage))
	}
	// Compare the default-off shard with the pre-archive prune result.
	shard := "/state/" + shardKey(int(j))
	retained := objects[shard]
	elapsed := time.Date(2020, 2, 1, 23, 0, 0, 0, time.UTC)
	fixture, err := json.Marshal(map[string]forecast{"b": {oldTime, []hour{{elapsed, 11, -14}, {elapsed.Add(time.Hour), 8, -17}, {at.Add(-time.Hour), 2, -20}}}})
	if err != nil {
		t.Fatal(err)
	}
	objects[shard] = fixture
	if err := run(ctx, "refresh"); err != nil || string(objects[shard]) != string(retained) {
		t.Fatal("default-off shard bytes changed", err)
	}
	for key := range objects {
		if strings.Contains(key, "/archive/") {
			t.Fatal("unexpected archive", key)
		}
	}
	t.Setenv("STARS_ARCHIVE_ELAPSED", "true")
	objects[shard] = fixture
	failPrefix = "/state/archive/2020-02-02/"
	if err := run(ctx, "refresh"); err == nil || string(objects[shard]) != string(fixture) {
		t.Fatal("failed archive lost retry state", err)
	}
	first := "/state/archive/2020-02-01/Yg/230000.json"
	second := failPrefix + "Yg/000000.json"
	failPrefix = ""
	for attempt := range 2 {
		objects[shard] = fixture
		writes = nil
		if err := run(ctx, "refresh"); err != nil || slices.Contains(writes, first) || string(objects[shard]) != string(retained) {
			t.Fatal("retry failed", writes, err)
		}
		for i, key := range []string{first, second} {
			var row archivedHour
			if err := json.Unmarshal(objects[key], &row); err != nil || row.Site != "b" || row.Fetched != oldTime || row.Archived.IsZero() || row.Valid != elapsed.Add(time.Duration(i)*time.Hour) || row.Cloud != float64(11-3*i) || row.Sun != float64(-14-3*i) {
				t.Fatal(key, row, err)
			}
		}
		if attempt == 1 && slices.Contains(writes, second) {
			t.Fatal("replay rewrote", second)
		}
	}
	// Removing b from the grid leaves its persisted shard without current sites.
	objects["/state/grid.json"] = []byte(`[{"id":"a","lat":56,"lon":-4}]`)
	objects[shard] = fixture
	delete(objects, first)
	if err := run(ctx, "refresh"); err != nil {
		t.Fatal(err)
	}
	var removed archivedHour
	if err := json.Unmarshal(objects[first], &removed); err != nil || removed.Site != "b" || !removed.Valid.Equal(elapsed) {
		t.Fatal("missing elapsed hour from empty shard", removed, err)
	}
	failPrefix = ""
	// A total provider outage must keep the last published generation.
	allFailed = true
	writes = nil
	if err := run(ctx, "refresh"); err == nil {
		t.Fatal("expected all fetches to fail")
	}
	for _, key := range writes {
		if strings.HasPrefix(key, "/public/") {
			t.Fatalf("overwrote public object during outage: %s", key)
		}
	}
}
