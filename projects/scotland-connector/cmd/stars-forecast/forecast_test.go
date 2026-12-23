package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/connector"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/stars"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/store"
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

	// Winter midnight is below nautical darkness at both sites.
	at := time.Date(time.Now().Year()+1, 1, 1, 0, 0, 0, 0, time.UTC)
	oldTime := at.Add(48 * time.Hour).Format(time.RFC3339)
	objects := map[string][]byte{
		"/source/grid.json":        []byte(`[{"id":"a","lat":56,"lon":-4},{"id":"b","lat":57,"lon":-4}]`),
		"/source/climatology.json": []byte(`[{"site_id":"a","month":2,"dark_hours":7,"clear_dark_hours":3}]`),
	}
	j := sha256.Sum256([]byte("b"))[0] % shards
	var nights []hour
	for n := 0; n < 4; n++ {
		for h := 0; h < 10; h++ {
			nights = append(nights, hour{at.Add(time.Duration(24*n+h) * time.Hour), 2, -20})
		}
	}
	objects["/state/"+shardKey(int(j))], _ = json.Marshal(map[string]forecast{"b": {oldTime, nights}})
	var writes []string
	var failPrefix string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.URL.Path
		if r.URL.Query().Get("list-type") == "2" {
			fmt.Fprint(w, "<ListBucketResult>")
			for object := range objects {
				if name, ok := strings.CutPrefix(object, key); ok {
					fmt.Fprintf(w, "<Contents><Key>%s</Key></Contents>", name)
				}
			}
			fmt.Fprint(w, "</ListBucketResult>")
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
				http.Error(w, "fixture upload failure", http.StatusForbidden)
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
	t.Setenv("STARS_PUBLISH_CONNECTOR_SITES", "true")
	if err := run(ctx, "refresh"); err != nil {
		t.Fatal(err)
	}
	// Only the private ledger can follow the manifest.
	published := slices.Index(writes, "/public/latest.json")
	if published < 0 || slices.ContainsFunc(writes[published+1:], func(key string) bool { return strings.HasPrefix(key, "/public/") }) {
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
		want := 1
		if s.ID == "b" {
			want = 40
		}
		if s.Dark != want || s.Twilight != want || len(s.Best) != min(want, 25) || s.Fetched == nil {
			t.Fatal(s)
		}
		if (s.ID == "b") != (*s.Fetched == oldTime) {
			t.Fatal(s)
		}
	}
	// Normalize the two clock-dependent values before comparing the legacy bytes.
	body := string(objects["/public/"+manifest.Files["sites"]])
	body = strings.ReplaceAll(body, *public.Sites[1].Fetched, "FETCH")
	body = strings.ReplaceAll(body, at.Format("2006")+"-01-", "YEAR-01-")
	if digest := fmt.Sprintf("%x", sha256.Sum256([]byte(body))); digest != "1d5736ff304a1829e9ffe812b6f43ee17b899922aa3760197e91a1b2a4ea4f01" {
		t.Fatalf("public fixture digest %s", digest)
	}
	var full struct{ Sites []connectorSite }
	read("connectorSites", &full)
	if len(full.Sites[0].Hours) != 40 || full.Sites[0].Hours[39].Unix != nights[39].Time.Unix() {
		t.Fatal("lost later nights")
	}
	publicBucket, err := connect("PUBLIC_")
	if err != nil {
		t.Fatal(err)
	}
	load := func() *store.Store {
		t.Helper()
		st := store.New(store.Config{Bucket: publicBucket.name, ManifestKey: "latest.json"}, publicBucket, slog.Default())
		if err := st.Refresh(ctx); err != nil {
			t.Fatal(err)
		}
		return st
	}
	st := load()
	if site := st.Current().Sites[0]; site.Truncated() || len(site.Hours) != 40 {
		t.Fatal(site)
	}
	now := at.Add(48 * time.Hour)
	svc := connector.Service{Data: st, Now: func() time.Time { return now }}
	lat, lon := 57.0, -4.0
	date := now.Format(time.DateOnly)
	plan, err := svc.Plan(connector.PlanParams{Lat: &lat, Lon: &lon, From: &date, To: &date, Activities: []string{"stargaze"}})
	if err != nil {
		t.Fatal(err)
	}
	options := plan.Data.(connector.PlanResult).Days[0].Stargazing
	if len(options) == 0 || options[0].ClearDark != 10 {
		t.Fatalf("later plan: %+v", options)
	}
	check, err := svc.Check(connector.CheckParams{Items: []connector.CheckItem{{Activity: "stargaze", Lat: &lat, Lon: &lon, Date: date}}})
	if err != nil {
		t.Fatal(err)
	}
	night := check.Data.(connector.CheckResult).Items[0].Night
	if night == nil || night.ClearDark != 10 {
		t.Fatalf("later check: %+v", night)
	}
	original := objects["/public/latest.json"]
	originalKey := manifest.Files["connectorSites"]
	for _, bad := range [][]byte{nil, []byte("{"), []byte("{}")} {
		key := fmt.Sprintf("stars/connector-sites-%x.json", sha256.Sum256(bad))
		if bad != nil {
			objects["/public/"+key] = bad
		}
		manifest.Files["connectorSites"] = key
		objects["/public/latest.json"], _ = json.Marshal(map[string]any{"files": manifest.Files})
		if site := load().Current().Sites[0]; !site.Truncated() || len(site.Hours) != 25 {
			t.Fatal(site)
		}
	}
	objects["/public/latest.json"], _ = json.Marshal(map[string]any{"files": map[string]any{
		"connectorSites": 42, "sites": manifest.Files["sites"], "historyMap": manifest.Files["historyMap"],
	}})
	if site := load().Current().Sites[0]; !site.Truncated() || len(site.Hours) != 25 {
		t.Fatal(site)
	}
	manifest.Files["connectorSites"] = originalKey
	objects["/public/latest.json"] = original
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
	for _, dataset := range []string{"connector-sites", "map", "history-map"} {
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
	if len(manifest.Files) != 4 {
		t.Fatalf("retry published unexpected files: %v", manifest.Files)
	}
	for _, key := range []string{"sites", "map", "historyMap"} {
		read(key, new(json.RawMessage))
	}
	t.Setenv("STARS_PUBLISH_CONNECTOR_SITES", "")
	writes = nil
	if err := run(ctx, "refresh"); err != nil {
		t.Fatal(err)
	}
	manifest.Files = nil
	if err := json.Unmarshal(objects[latest], &manifest); err != nil {
		t.Fatal(err)
	}
	if _, ok := manifest.Files["connectorSites"]; ok || slices.ContainsFunc(writes, func(key string) bool {
		return strings.HasPrefix(key, "/public/stars/connector-sites-")
	}) {
		t.Fatal("default refresh published connector snapshot")
	}
	if site := load().Current().Sites[0]; !site.Truncated() || len(site.Hours) != 25 {
		t.Fatal(site)
	}
	// Compare the default-off shard with the pre-archive prune result.
	shard := "/state/" + shardKey(int(j))
	retained := objects[shard]
	elapsed := time.Date(2020, 2, 1, 23, 0, 0, 0, time.UTC)
	fixture, err := json.Marshal(map[string]forecast{"b": {oldTime, append([]hour{{elapsed, 11, -14}, {elapsed.Add(time.Hour), 8, -17}}, nights...)}})
	if err != nil {
		t.Fatal(err)
	}
	objects[shard] = fixture
	superseded := string(objects[latest])
	if err := run(ctx, "refresh"); err != nil || string(objects[shard]) != string(retained) {
		t.Fatal("default-off shard bytes changed", err)
	}
	// Retention knows the payload families by name, so a family that it does not
	// know would stay in the public bucket forever.
	var retiring map[string]time.Time
	if err := json.Unmarshal(objects["/state/retention.json"], &retiring); err != nil {
		t.Fatal(err)
	}
	for key := range objects {
		name, public := strings.CutPrefix(key, "/public/stars/")
		if public && !strings.Contains(superseded+string(objects[latest]), name) && retiring["stars/"+name].IsZero() {
			t.Errorf("%s never retires", key)
		}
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

// The two objects of one generation differ only in the length of their hour
// lists. A step that the provider sends twice is one hour in both.
func TestFullObjectAgreesWithThePublicOne(t *testing.T) {
	t.Setenv("STARS_PUBLISH_CONNECTOR_SITES", "true")
	simulate(t, 40, func(t *testing.T, w *world) {
		// At this time of the year a night has whole hours at each side that are
		// dark enough to list and not yet dark.
		time.Sleep(time.Until(at(t, "2027-01-27T12:50:00Z")))
		start := time.Now().UTC().Truncate(time.Hour)
		w.met = func(_ *http.Request, asked int) (*http.Response, error) {
			rng := rand.New(rand.NewPCG(uint64(asked), 5))
			series := make([]string, 90)
			for h := range series {
				series[h] = fmt.Sprintf(`{"time":%q,"data":{"instant":{"details":{"cloud_area_fraction":%.1f}}}}`,
					start.Add(time.Duration(h)*time.Hour).Format(time.RFC3339), 12*rng.Float64())
			}
			series = append(series, series[:12]...)
			return reply(200, `{"properties":{"timeseries":[`+strings.Join(series, ",")+`]}}`), nil
		}
		if err := run(t.Context(), "refresh"); err != nil {
			t.Fatal(err)
		}
		var manifest struct{ Files map[string]string }
		if err := json.Unmarshal(w.objects["/public/latest.json"], &manifest); err != nil {
			t.Fatal(err)
		}
		object := func(name string) []byte { return w.objects["/public/"+manifest.Files[name]] }
		read := func(name string) []stars.Site {
			ds, err := stars.Parse(object(name), object("historyMap"), "")
			if err != nil {
				t.Fatal(err)
			}
			return ds.Sites
		}
		public, full := read("sites"), read("connectorSites")
		cut, twilight := 0, 0
		for i, all := range full {
			short, dark := public[i], 0
			for _, h := range all.Hours {
				if h.Dark {
					dark++
				}
			}
			if len(all.Hours) != all.ClearTwilight || dark != all.ClearDark {
				t.Fatalf("site %s lists %d hours, %d of them dark, and counts %d and %d", all.ID, len(all.Hours), dark, all.ClearTwilight, all.ClearDark)
			}
			if len(short.Hours) != min(25, len(all.Hours)) || !reflect.DeepEqual(short.Hours, all.Hours[:len(short.Hours)]) {
				t.Fatalf("site %s: the public list is not the start of the full one", all.ID)
			}
			cut += len(all.Hours) - len(short.Hours)
			twilight += all.ClearTwilight - all.ClearDark
			all.Hours, short.Hours = nil, nil
			if !reflect.DeepEqual(all, short) {
				t.Fatalf("one site is %+v and %+v", all, short)
			}
		}
		if cut == 0 || twilight == 0 {
			t.Fatalf("%d hours are cut, and %d are not dark", cut, twilight)
		}
		// The connector does not read the list of the web card.
		if strings.Contains(string(object("connectorSites")), "cloud_area_fraction") {
			t.Fatal("the full object holds the public list too")
		}
	})
}

func TestConnectorGridSize(t *testing.T) {
	// 14,000 sites, all 88 upcoming samples in the grid profile clear.
	hours := make([]stars.CompactHour, 88)
	for i := range hours {
		hours[i] = stars.CompactHour{Unix: 1792400400 + int64(i)*3600, Cloud: 9.9, Dark: true}
	}
	rows := make([]connectorSite, 14000)
	for i := range rows {
		row := result{site: site{location: location{ID: fmt.Sprintf("scotland-%05d", i), Lat: 56.12345, Lon: -4.56789}}, WarningRegion: "Highlands & Eilean Siar", NearbyPlace: "Fort William", counts: counts{88, 88}}
		rows[i] = connectorSite{row, hours}
	}
	body, err := json.Marshal(map[string]any{"sites": rows, "count": len(rows), "total_sites": len(rows), "darkness": "astronomical", "fetched_at": "2026-10-19T00:00:00Z"})
	if err != nil {
		t.Fatal(err)
	}
	if size := len(body) + len(rows); size > 64<<20 {
		t.Fatalf("grid snapshot with encoder newlines: %d bytes", size)
	}
}

// The connector reads at most 64 MiB of an object, so a larger one must stop the
// run before its upload.
func TestFullObjectHasALimit(t *testing.T) {
	if _, err := dataset(t.Context(), bucket{}, "connector-sites", nil, []string{strings.Repeat("a", 64<<20)}); err == nil || !strings.Contains(err.Error(), "64 MiB") {
		t.Fatal(err)
	}
}
