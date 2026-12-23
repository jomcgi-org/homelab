package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/r2"
)

const walksV1 = `{"schema_version":1,"fetched_at":"2026-10-20T12:20:00+00:00","walks":[{"forecast_fetched_at":"2026-10-20T12:20:00Z","id":"a","name":"A","url":"https://www.walkhighlands.co.uk/a.shtml","lat":57,"lon":-4,"distance_km":5,"ascent_m":200,"duration_h":2,"hours":[]}]}`

func TestWalkStoreKeepsLastGoodSnapshot(t *testing.T) {
	f := &fakeR2{calls: map[string]int{}, objects: map[string]r2.Object{
		"walks.json": {Body: []byte(walksV1), ETag: `"w1"`},
	}}
	s := NewWalks("stars", "walks.json", time.Minute, f, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ctx := context.Background()
	if s.Current() != nil {
		t.Fatal("loaded before refresh")
	}
	if err := s.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	first := s.Current()
	if first == nil || len(first.Walks) != 1 || first.Version != `"w1"` {
		t.Fatalf("first = %+v", first)
	}
	// Unchanged: a 304 keeps the same dataset.
	if err := s.Refresh(ctx); err != nil || s.Current() != first {
		t.Fatalf("304 refresh err=%v swapped=%v", err, s.Current() != first)
	}
	// A broken upload is refused and the previous copy keeps serving.
	f.objects["walks.json"] = r2.Object{Body: []byte(`{"schema_version":1,"walks":[]}`), ETag: `"w2"`}
	if err := s.Refresh(ctx); err == nil || s.Current() != first {
		t.Fatalf("bad upload err=%v swapped=%v", err, s.Current() != first)
	}
	// An R2 outage keeps it too.
	f.objects["walks.json"] = r2.Object{Body: []byte(strings.Replace(walksV1, "2026-10-20T12:20:00Z", "invalid", 1)), ETag: `"w3"`}
	if err := s.Refresh(ctx); err == nil || s.Current() != first {
		t.Fatalf("bad entity timestamp err=%v swapped=%v", err, s.Current() != first)
	}
	f.fail = fmt.Errorf("%w: stars/walks.json", r2.ErrNotFound)
	if err := s.Refresh(ctx); !errors.Is(err, r2.ErrNotFound) || s.Current() != first {
		t.Fatalf("outage err=%v", err)
	}
}

func TestWalkManifestResolvesPayloadUnderItsPrefix(t *testing.T) {
	name := fmt.Sprintf("walks-%x.json", sha256.Sum256([]byte(walksV1)))
	f := &fakeR2{calls: map[string]int{}, tags: map[string]string{}, buckets: map[string]string{}, objects: map[string]r2.Object{
		"hikes/latest.json": {Body: []byte(fmt.Sprintf(`{"walks":%q}`, name)), ETag: "m1"},
		"hikes/" + name:     {Body: []byte(walksV1), ETag: "w1"},
		// A hub object at the bucket root must never be read in manifest mode.
		name: {Body: []byte(`{"schema_version":1,"walks":[]}`), ETag: "root"},
	}}
	s := NewWalksManifest("factory-public", "hikes/latest.json", true, time.Minute, f, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ctx := context.Background()
	if err := s.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	first := s.Current()
	if first == nil || len(first.Walks) != 1 || first.Version != "w1" {
		t.Fatalf("first = %+v", first)
	}
	if f.calls[name] != 0 || f.buckets["hikes/"+name] != "factory-public" || f.buckets["hikes/latest.json"] != "factory-public" {
		t.Fatalf("calls = %v buckets = %v", f.calls, f.buckets)
	}
	// An unchanged manifest is one conditional GET and no payload read.
	if err := s.Refresh(ctx); err != nil || s.Current() != first {
		t.Fatalf("304 refresh err=%v swapped=%v", err, s.Current() != first)
	}
	if f.tags["hikes/latest.json"] != "m1" || f.calls["hikes/"+name] != 1 {
		t.Fatalf("tags = %v calls = %v", f.tags, f.calls)
	}
	// A manifest that names a missing generation keeps the current one.
	next := fmt.Sprintf("walks-%064d.json", 0)
	f.objects["hikes/latest.json"] = r2.Object{Body: []byte(fmt.Sprintf(`{"walks":%q}`, next)), ETag: "m2"}
	if err := s.Refresh(ctx); !errors.Is(err, r2.ErrNotFound) || s.Current() != first || s.tag != "m1" {
		t.Fatalf("incomplete generation err=%v swapped=%v tag=%s", err, s.Current() != first, s.tag)
	}
	// A payload that does not match its digest is refused.
	f.objects["hikes/"+next] = r2.Object{Body: []byte(walksV1), ETag: "w2"}
	if err := s.Refresh(ctx); err == nil || !strings.Contains(err.Error(), "digest mismatch") || s.Current() != first {
		t.Fatalf("digest mismatch err=%v swapped=%v", err, s.Current() != first)
	}
	// A key that leaves the prefix is refused before any read.
	for _, bad := range []string{"../" + name, "hikes/" + name, "stars/" + name, ""} {
		f.objects["hikes/latest.json"] = r2.Object{Body: []byte(fmt.Sprintf(`{"walks":%q}`, bad)), ETag: "m3" + bad}
		if err := s.Refresh(ctx); err == nil || !strings.Contains(err.Error(), "invalid walk manifest key") || s.Current() != first {
			t.Fatalf("key %q err=%v", bad, err)
		}
	}
}

const hillsV1 = `{"schema_version":1,"source":{"name":"DoBIH","version":"18.6","attribution":"The Database of British and Irish Hills v18.6","url":"https://www.hill-bagging.co.uk/dobih/","license":"https://creativecommons.org/licenses/by/4.0/","modifications":"Filtered and joined to walks."},"hills":[{"number":1347,"name":"Ben Nevis","classes":["Munro"],"height_m":1345,"lat":56.79685,"lon":-5.00351}]}`

func TestManifestJoinsSummits(t *testing.T) {
	route := strings.NewReplacer(`"name":"A"`, `"name":"Mountain Track","summit_names":["Ben Nevis"]`, `"lat":57,"lon":-4`, `"lat":56.8,"lon":-5.01`).Replace(walksV1)
	wk := fmt.Sprintf("walks-%x.json", sha256.Sum256([]byte(route)))
	hk := fmt.Sprintf("hills-%x.json", sha256.Sum256([]byte(hillsV1)))
	f := &fakeR2{calls: map[string]int{}, objects: map[string]r2.Object{
		"hikes/latest.json": {Body: []byte(fmt.Sprintf(`{"walks":%q,"hills":%q}`, wk, hk)), ETag: "manifest"},
		"hikes/" + wk:       {Body: []byte(route), ETag: "walks"},
		"hikes/" + hk:       {Body: []byte(hillsV1), ETag: "hills"},
	}}
	disabled := NewWalksManifest("factory-public", "hikes/latest.json", false, time.Minute, f, slog.Default())
	if err := disabled.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if disabled.Current().HillSource != nil || f.calls["hikes/"+hk] != 0 {
		t.Fatal("disabled reader loaded hill index")
	}
	s := NewWalksManifest("factory-public", "hikes/latest.json", true, time.Minute, f, slog.Default())
	if err := s.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	ds := s.Current()
	w := ds.Walks[0]
	if ds.HillSource == nil || ds.HillSource.Version != "18.6" || len(w.Hills) != 1 || w.Hills[0].Name != "Ben Nevis" || w.Hills[0].Class != "Munro" || w.Hills[0].HeightM != 1345 {
		t.Fatalf("unexpected joined walk %+v", w)
	}
}

// A hill index that the connector cannot use must not stop the forecast.
func TestRefusedHillIndexKeepsTheForecast(t *testing.T) {
	f := &fakeR2{calls: map[string]int{}, tags: map[string]string{}, objects: map[string]r2.Object{}}
	publish := func(hour, hills string) (key string) {
		walks := strings.ReplaceAll(walksV1, "2026-10-20T12:20", "2026-10-20T"+hour+":20")
		wk, hk := fmt.Sprintf("walks-%x.json", sha256.Sum256([]byte(walks))), fmt.Sprintf("hills-%x.json", sha256.Sum256([]byte(hills)))
		f.objects["hikes/latest.json"] = r2.Object{Body: fmt.Appendf(nil, `{"walks":%q,"hills":%q}`, wk, hk), ETag: hour}
		f.objects["hikes/"+wk] = r2.Object{Body: []byte(walks), ETag: hour}
		f.objects["hikes/"+hk] = r2.Object{Body: []byte(hills), ETag: hour}
		return "hikes/" + hk
	}
	store := func() *WalkStore {
		return NewWalksManifest("factory-public", "hikes/latest.json", true, time.Minute, f, slog.New(slog.DiscardHandler))
	}
	running := store()
	publish("12", hillsV1)
	if err := running.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	nextRelease := strings.ReplaceAll(hillsV1, "18.6", "18.7")
	for _, tc := range []struct {
		hour, cause string
		spoil       func(index string)
	}{
		{"14", "missing source provenance", func(string) {}},
		{"16", "not found", func(index string) { delete(f.objects, index) }},
		{"18", "digest mismatch", func(index string) { f.objects[index] = r2.Object{Body: []byte(hillsV1)} }},
		{"19", "invalid manifest key", func(index string) {
			m := f.objects["hikes/latest.json"]
			m.Body = bytes.ReplaceAll(m.Body, []byte(path.Base(index)), []byte("hills-v2.json"))
			f.objects["hikes/latest.json"] = m
		}},
	} {
		tc.spoil(publish(tc.hour, nextRelease))
		for name, s := range map[string]*WalkStore{"running": running, "new": store()} {
			// The next refresh asks for the index again.
			for range 2 {
				if err := s.Refresh(t.Context()); err == nil || !strings.Contains(err.Error(), tc.cause) {
					t.Errorf("a %s pod, want %q: %v", name, tc.cause, err)
				}
			}
			if got := s.Current(); got == nil || got.FetchedAt.Format("15") != tc.hour || (got.HillSource != nil) != (s == running) {
				t.Errorf("a %s pod with %q serves %+v", name, tc.cause, got)
			}
		}
	}
	publish("20", hillsV1)
	for range 2 {
		if err := running.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if tag := f.tags["hikes/latest.json"]; tag != "20" {
		t.Errorf("a refresh after the good index has the tag %q", tag)
	}
}

// A manifest that names no hill index does not stop the forecast. A running pod
// keeps its last index and a new one has none, so a warning must say why.
func TestManifestWithoutHillIndex(t *testing.T) {
	walkKey, hillKey := fmt.Sprintf("walks-%x.json", sha256.Sum256([]byte(walksV1))), fmt.Sprintf("hills-%x.json", sha256.Sum256([]byte(hillsV1)))
	f := &fakeR2{calls: map[string]int{}, objects: map[string]r2.Object{
		"hikes/latest.json": {Body: fmt.Appendf(nil, `{"walks":%q,"hills":%q}`, walkKey, hillKey), ETag: "both"},
		"hikes/" + walkKey:  {Body: []byte(walksV1)},
		"hikes/" + hillKey:  {Body: []byte(hillsV1)},
	}}
	var log bytes.Buffer
	store := func(hills bool) *WalkStore {
		return NewWalksManifest("factory-public", "hikes/latest.json", hills, time.Minute, f, slog.New(slog.NewTextHandler(&log, nil)))
	}
	running := store(true)
	if err := running.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.objects["hikes/latest.json"] = r2.Object{Body: fmt.Appendf(nil, `{"walks":%q}`, walkKey), ETag: "walks"}
	for name, tc := range map[string]struct {
		s        *WalkStore
		hills    bool
		warnings int
	}{"a running pod": {running, true, 1}, "a new pod": {store(true), false, 1}, "the filters are off": {store(false), false, 0}} {
		log.Reset()
		if err := tc.s.Refresh(t.Context()); err != nil || tc.s.Current() == nil {
			t.Errorf("%s: %v, walks %+v", name, err, tc.s.Current())
			continue
		}
		if got := tc.s.Current().HillSource != nil; got != tc.hills || strings.Count(log.String(), "level=WARN") != tc.warnings {
			t.Errorf("%s: hills %v, want %v and %d warnings in %s", name, got, tc.hills, tc.warnings, &log)
		}
	}
}

func TestAccessStoreCoversItsDates(t *testing.T) {
	const body = `{"schema_version":3,"generated_at":"2020-01-31T23:30:00-02:00","dates":["2020-02-01","2020-02-02"],"walks":{}}`
	get := &fakeR2{calls: map[string]int{}, objects: map[string]r2.Object{"access": {Body: []byte(body), ETag: "empty"}}}
	s := NewAccess("stars", "access", time.Minute, get, slog.Default())
	if s.Current().Covers("2020-02-01", time.Now()) {
		t.Fatal("a store without a snapshot covers a date")
	}
	if err := s.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	current := s.Current()
	if current == nil || current.Walks == nil || len(current.Walks) != 0 {
		t.Fatalf("expected loaded empty walk map, got %+v", current)
	}
	generated := time.Date(2020, 2, 1, 1, 30, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, date string
		now        time.Time
		want       bool
	}{
		{"before generation", "2020-02-01", generated.Add(-time.Nanosecond), false},
		{"date before the timetable", "2020-01-31", generated, false},
		{"first date", "2020-02-01", generated, true},
		{"last date", "2020-02-02", generated.AddDate(0, 0, 1), true},
		{"date after the timetable", "2020-02-03", generated, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := current.Covers(tc.date, tc.now); got != tc.want {
				t.Errorf("Covers(%q, %v) = %v, want %v", tc.date, tc.now, got, tc.want)
			}
		})
	}
}

func TestAccessStoreReplacement(t *testing.T) {
	const body = `{"schema_version":3,"generated_at":"2020-02-01T00:00:00Z","dates":["2020-02-01"],"stops":[{"name":"first"},{"name":"home"}],
		"walks":{"a":[{"days":[0],"from":[{"stop":1,"leave":"07:00:00"}],"services":["1"],"arrive":"08:00:00","stop":0,"depart":"18:00:00","depart_stop":0}]}}`
	for _, tc := range []struct {
		name, body string
	}{
		{"older by one nanosecond", strings.Replace(body, "2020-02-01T00:00:00Z", "2020-01-31T23:59:59.999999999Z", 1)},
		{"null map", `{"schema_version":3,"generated_at":"2020-02-01T00:00:00Z","walks":null}`},
		{"missing clock", `{"schema_version":3,"walks":{}}`},
		{"invalid JSON", "{"},
		// walks.AccessSnapshot.Covers would answer unknown for either of these.
		{"unsupported version", strings.Replace(body, `"schema_version":3`, `"schema_version":2`, 1)},
		{"missing version", strings.Replace(body, `"schema_version":3,`, "", 1)},
		// A plan would read a date or a stop that is not there.
		{"no origin", strings.Replace(body, `{"stop":1,"leave":"07:00:00"}`, "", 1)},
		{"unknown origin", strings.Replace(body, `{"stop":1`, `{"stop":2`, 1)},
		{"negative origin", strings.Replace(body, `{"stop":1`, `{"stop":-1`, 1)},
		{"unknown stop at the walk", strings.Replace(body, `"stop":0,"depart"`, `"stop":2,"depart"`, 1)},
		{"unknown stop for the way back", strings.Replace(body, `"depart_stop":0`, `"depart_stop":2`, 1)},
		{"no time at the origin", strings.Replace(body, `"leave":"07:00:00"`, `"leave":""`, 1)},
		{"no first bus", strings.Replace(body, `"arrive":"08:00:00"`, `"arrive":""`, 1)},
		{"no last bus", strings.Replace(body, `"depart":"18:00:00"`, `"depart":""`, 1)},
		{"no service", strings.Replace(body, `"services":["1"]`, `"services":[]`, 1)},
		{"unknown date", strings.Replace(body, `"days":[0]`, `"days":[0,1]`, 1)},
		{"negative date", strings.Replace(body, `"days":[0]`, `"days":[-1]`, 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			get := &fakeR2{calls: map[string]int{}, tags: map[string]string{}, objects: map[string]r2.Object{"access": {Body: []byte(body), ETag: "v1"}}}
			s := NewAccess("stars", "access", time.Minute, get, slog.Default())
			ctx := context.Background()
			if err := s.Refresh(ctx); err != nil {
				t.Fatal(err)
			}
			first := s.Current()
			get.objects["access"] = r2.Object{Body: []byte(tc.body), ETag: "v2"}
			if err := s.Refresh(ctx); err == nil || s.Current() != first {
				t.Fatalf("invalid replacement: err=%v, current=%+v", err, s.Current())
			}
			// A corrected replacement with the same generation clock and walk ID is valid.
			get.objects["access"] = r2.Object{Body: []byte(strings.Replace(body, "first", "second", 1)), ETag: "v2"}
			if err := s.Refresh(ctx); err != nil {
				t.Fatal(err)
			}
			current := s.Current()
			if get.tags["access"] != "v1" || current == nil || len(current.Walks["a"]) != 1 || current.Stops[0].Name != "second" {
				t.Fatalf("retry tag=%q, current=%+v", get.tags["access"], current)
			}
			if err := s.Refresh(ctx); err != nil || get.tags["access"] != "v2" || s.Current() != current {
				t.Fatalf("repeated refresh: err=%v, tag=%q, current=%+v", err, get.tags["access"], s.Current())
			}
		})
	}
}
