package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/connector"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/r2"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/verdict"
)

type fakeR2 struct {
	objects map[string]r2.Object
	calls   map[string]int
	fail    error
	tags    map[string]string
	buckets map[string]string
}

func (f *fakeR2) Get(_ context.Context, bucket, key, ifNoneMatch string, limit int64) (r2.Object, error) {
	f.calls[key]++
	wantLimit := int64(maxSnapshotBytes)
	if key == "stars-forecast/latest.json" || key == "hikes/latest.json" {
		wantLimit = maxManifestBytes
	}
	if limit != wantLimit {
		return r2.Object{}, fmt.Errorf("unexpected read limit %d", limit)
	}
	if f.tags != nil {
		f.tags[key] = ifNoneMatch
	}
	if f.buckets != nil {
		f.buckets[key] = bucket
	}
	if f.fail != nil {
		return r2.Object{}, f.fail
	}
	o, ok := f.objects[key]
	if !ok {
		return r2.Object{}, r2.ErrNotFound
	}
	if ifNoneMatch != "" && ifNoneMatch == o.ETag {
		return r2.Object{ETag: o.ETag, NotModified: true}, nil
	}
	return o, nil
}

const history = `{"sites":[]}`

func TestManifestRefreshKeepsLastVerifiedGeneration(t *testing.T) {
	const manifestKey = "stars-forecast/latest.json"
	const prefix = "stars-forecast/"
	ctx := context.Background()
	f := &fakeR2{calls: map[string]int{}, tags: map[string]string{}, buckets: map[string]string{}, objects: map[string]r2.Object{}}
	s := New(Config{Bucket: "factory-public", ManifestKey: manifestKey}, f, slog.New(slog.NewTextHandler(io.Discard, nil)))
	objectKey := func(name string, body []byte) string {
		return fmt.Sprintf("stars/%s-%x.json", name, sha256.Sum256(body))
	}
	setIndex := func(sites, hist, tag string) {
		f.objects[manifestKey] = r2.Object{
			Body: []byte(fmt.Sprintf(`{"files":{"sites":%q,"historyMap":%q}}`, sites, hist)),
			ETag: tag,
		}
	}
	sitesKey := objectKey("sites", producerSnapshot)
	historyBody := []byte(history)
	historyKey := objectKey("history-map", historyBody)
	f.objects[prefix+sitesKey] = r2.Object{Body: producerSnapshot, ETag: "sites"}
	setIndex(sitesKey, historyKey, "first")

	if err := s.Refresh(ctx); !errors.Is(err, r2.ErrNotFound) || s.Current() != nil || !s.LastChecked().IsZero() {
		t.Fatalf("incomplete first generation: %v", err)
	}
	f.objects[prefix+historyKey] = r2.Object{Body: historyBody, ETag: "history"}
	if err := s.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	first, checked := s.Current(), s.LastChecked()
	if first == nil || len(first.Sites) != 4 || first.Version != "first" || f.tags[manifestKey] != "" {
		t.Fatal("verified generation did not load", first)
	}
	for _, key := range []string{manifestKey, prefix + sitesKey, prefix + historyKey} {
		if f.buckets[key] != "factory-public" {
			t.Fatalf("wrong source for %s: %s", key, f.buckets[key])
		}
	}

	setIndex("../"+sitesKey, historyKey, "bad-path")
	if err := s.Refresh(ctx); err == nil || s.Current() != first || f.calls[prefix+"../"+sitesKey] != 0 {
		t.Fatal("invalid object path was accepted", err)
	}
	setIndex(sitesKey, historyKey, "second")
	f.objects[prefix+historyKey] = r2.Object{Body: []byte(`{"sites":[{}]}`), ETag: "corrupt"}
	if err := s.Refresh(ctx); err == nil || s.Current() != first || s.LastChecked() != checked {
		t.Fatal("corrupt generation replaced a good one", err)
	}
	f.objects[prefix+historyKey] = r2.Object{Body: historyBody, ETag: "history"}
	if err := s.Refresh(ctx); err != nil || s.Current() == first || s.Current().Version != "second" || f.tags[manifestKey] != "first" {
		t.Fatal("retry did not load the repaired generation", err)
	}
	loaded := s.Current()
	reads := f.calls[prefix+sitesKey] + f.calls[prefix+historyKey]
	if err := s.Refresh(ctx); err != nil || s.Current() != loaded || f.tags[manifestKey] != "second" ||
		f.calls[prefix+sitesKey]+f.calls[prefix+historyKey] != reads {
		t.Fatal("unchanged manifest read the immutable objects again", err)
	}
}

// stalled holds each read of one snapshot family until the caller gives up.
type stalled struct {
	*fakeR2
	family string
}

func (f stalled) Get(ctx context.Context, bucket, key, ifNoneMatch string, limit int64) (r2.Object, error) {
	if strings.Contains(key, f.family) {
		<-ctx.Done()
		return r2.Object{}, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return r2.Object{}, err
	}
	return f.fakeR2.Get(ctx, bucket, key, ifNoneMatch, limit)
}

// The full snapshot is optional. A store that cannot serve it must leave time
// for the capped one, or a new pod never becomes ready.
func TestStalledConnectorSnapshotLeavesTimeForTheCappedOne(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const prefix = "stars-forecast/"
		sites := fmt.Sprintf("stars/sites-%x.json", sha256.Sum256(producerSnapshot))
		historyMap := fmt.Sprintf("stars/history-map-%x.json", sha256.Sum256([]byte(history)))
		f := &fakeR2{calls: map[string]int{}, objects: map[string]r2.Object{
			prefix + "latest.json": {Body: fmt.Appendf(nil, `{"files":{"connectorSites":"stars/connector-sites-%064x.json","sites":%q,"historyMap":%q}}`, 1, sites, historyMap), ETag: "first"},
			prefix + sites:         {Body: producerSnapshot, ETag: "sites"},
			prefix + historyMap:    {Body: []byte(history), ETag: "history"},
		}}
		s := New(Config{Bucket: "factory-public", ManifestKey: prefix + "latest.json"}, stalled{f, "connector-sites"}, slog.New(slog.DiscardHandler))
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second) // the first load of the connector
		defer cancel()
		if err := s.Refresh(ctx); err != nil || s.Current() == nil || len(s.Current().Sites) != 4 {
			t.Fatal("the capped snapshot did not load", err)
		}
		if s.manifestTag != "" {
			t.Fatal("the next poll does not try the full snapshot again")
		}
	})
}

// A generation names its full snapshot by digest. One that the connector cannot
// use stays so, and a read costs up to 64 MiB. One that did not arrive can
// arrive a minute later. The capped snapshot serves in both cases.
func TestFullSnapshotIsReadAgainOnlyWhenThatHelps(t *testing.T) {
	const prefix, manifest = "stars-forecast/", "stars-forecast/latest.json"
	f := &fakeR2{calls: map[string]int{}, tags: map[string]string{}, objects: map[string]r2.Object{}}
	name := func(family string, body []byte) string {
		return fmt.Sprintf("stars/%s-%x.json", family, sha256.Sum256(body))
	}
	put := func(family string, body []byte) string {
		key := name(family, body)
		f.objects[prefix+key] = r2.Object{Body: body, ETag: key}
		return key
	}
	capped := bytes.Replace(producerSnapshot, []byte(`"clear_twilight_hours": 55`), []byte(`"clear_twilight_hours": 56`), 1)
	sites, historyMap := put("sites", capped), put("history-map", []byte(history))
	var log bytes.Buffer
	s := New(Config{Bucket: "factory-public", ManifestKey: manifest}, f, slog.New(slog.NewTextHandler(&log, nil)))
	publish := func(full string) {
		f.objects[manifest] = r2.Object{Body: fmt.Appendf(nil, `{"files":{"connectorSites":%q,"sites":%q,"historyMap":%q}}`, full, sites, historyMap), ETag: "of " + full}
	}
	poll := func(full string, wantCapped bool, wantReads, wantWarnings int) {
		t.Helper()
		log.Reset()
		if err := s.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := s.Current().Sites[0].Truncated(); got != wantCapped {
			t.Errorf("%s: capped %t, want %t", full, got, wantCapped)
		}
		if got := f.calls[prefix+full]; got != wantReads {
			t.Errorf("%s: %d reads, want %d", full, got, wantReads)
		}
		if got := strings.Count(log.String(), "loading capped stars snapshot"); got != wantWarnings {
			t.Errorf("%s: %d warnings, want %d: %s", full, got, wantWarnings, &log)
		}
	}
	twice := strings.Replace(string(producerSnapshot), "2026-10-19T17:00:00", "2026-10-19T16:00:00", 1)
	for _, unusable := range []string{`{`, `{"sites":[]}`, string(capped), twice} {
		full := put("connector-sites", []byte(unusable))
		publish(full)
		poll(full, true, 1, 1)
		poll(full, true, 1, 0)
		if f.tags[manifest] != "of "+full {
			t.Errorf("the second poll asked for a change since %q", f.tags[manifest])
		}
	}

	late := name("connector-sites", producerSnapshot)
	publish(late)
	f.objects[prefix+late] = r2.Object{Body: producerSnapshot[1:], ETag: late} // cut on its way
	poll(late, true, 1, 1)
	delete(f.objects, prefix+late)
	poll(late, true, 2, 1)
	put("connector-sites", producerSnapshot)
	poll(late, false, 3, 0)
	poll(late, false, 3, 0)
}

// Regenerated and byte-checked by stars/router_test.py using the real producer.
//
//go:embed testdata/connector-sites.json
var producerSnapshot []byte

func snapshotStore(body []byte) (*Store, *fakeR2) {
	f := &fakeR2{calls: map[string]int{}, tags: map[string]string{}, objects: map[string]r2.Object{
		"connector-sites.json": {Body: body, ETag: `"s1"`},
		"history-map.json":     {Body: []byte(history), ETag: `"h1"`},
	}}
	return New(Config{Bucket: "stars", SitesKey: "connector-sites.json", HistoryKey: "history-map.json"}, f, slog.New(slog.NewTextHandler(io.Discard, nil))), f
}

func TestProducerBytesThroughStoreAndSevenDayPlanCheck(t *testing.T) {
	// Match the producer's compact bytes after CI formats the shared fixture.
	// Python compares this canonical form byte-for-byte with materialization.
	var compact bytes.Buffer
	if err := json.Compact(&compact, producerSnapshot); err != nil {
		t.Fatal(err)
	}
	s, f := snapshotStore(compact.Bytes())
	if err := s.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.calls["sites.json"] != 0 || f.calls["connector-sites.json"] != 1 {
		t.Fatal(f.calls)
	}
	ds := s.Current()
	if len(ds.Sites) != 4 || len(ds.Sites[0].Hours) <= 25 || ds.Sites[0].Truncated() {
		t.Fatalf("uncapped site: %+v", ds.Sites)
	}
	lat, lon := 57.3, -3.7
	from, to := "2026-10-19", "2026-10-25"
	now := time.Date(2026, 10, 19, 10, 0, 0, 0, time.UTC)
	svc := &connector.Service{Data: s, Now: func() time.Time { return now }}
	env, err := svc.Plan(connector.PlanParams{Lat: &lat, Lon: &lon, From: &from, To: &to, Activities: []string{"stargaze"}})
	if err != nil {
		t.Fatal(err)
	}
	days := env.Data.(connector.PlanResult).Days
	if len(days) != 7 {
		t.Fatal(days)
	}
	// Night two lies beyond the old 25-entry cap. Both dark and twilight
	// counts survive parsing, while coverage is still only the first 48h.
	if len(days[1].Stargazing) == 0 || days[1].Stargazing[0].ClearDark != 14 {
		t.Fatalf("later night: %+v", days[1])
	}
	for i, day := range days {
		date := day.Date
		checked, err := svc.Check(connector.CheckParams{Items: []connector.CheckItem{{Activity: "stargaze", Date: date, Lat: &lat, Lon: &lon}}})
		if err != nil {
			t.Fatal(err)
		}
		item := checked.Data.(connector.CheckResult).Items[0]
		if i == 1 && (item.Night == nil || item.Night.ClearDark != 14) {
			t.Fatalf("later check: %+v", item)
		}
		if i >= 2 {
			if item.Verdict != verdict.Unknown || len(day.Stargazing) != 0 || day.StarNote == "" {
				t.Fatalf("beyond entity horizon: %+v / %+v", item, day)
			}
		}
	}
	// The same producer shape also contains successful-empty, stale and
	// missing entity metadata. Exercise each in isolation, through the store.
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(producerSnapshot, &doc); err != nil {
		t.Fatal(err)
	}
	var sites []json.RawMessage
	if err := json.Unmarshal(doc["sites"], &sites); err != nil {
		t.Fatal(err)
	}
	for i := 1; i < len(sites); i++ {
		doc["sites"], _ = json.Marshal([]json.RawMessage{sites[i]})
		body, _ := json.Marshal(doc)
		single, _ := snapshotStore(body)
		if err := single.Refresh(context.Background()); err != nil {
			t.Fatal(err)
		}
		svc.Data = single
		for offset := 0; offset < 7; offset++ {
			date := now.AddDate(0, 0, offset).Format("2006-01-02")
			e, err := svc.Check(connector.CheckParams{Items: []connector.CheckItem{{Activity: "stargaze", Date: date, Lat: &lat, Lon: &lon}}})
			if err != nil {
				t.Fatal(err)
			}
			got := e.Data.(connector.CheckResult).Items[0]
			want := verdict.Unknown
			if i == 1 && offset < 2 {
				want = verdict.No
			}
			if got.Verdict != want {
				t.Fatalf("entity %d day %d: %+v", i, offset, got)
			}
		}
		e, err := svc.Plan(connector.PlanParams{Lat: &lat, Lon: &lon, From: &from, To: &to, Activities: []string{"stargaze"}})
		if err != nil {
			t.Fatal(err)
		}
		for offset, day := range e.Data.(connector.PlanResult).Days {
			if offset >= 2 || i > 1 {
				if len(day.Stargazing) != 0 || day.StarNote == "" {
					t.Fatalf("empty/stale plan %d: %+v", i, day)
				}
			}
		}
	}
}

func TestSelectedSnapshotFailuresRetainBodiesTagsVersionAndRecover(t *testing.T) {
	for _, bad := range []string{`{"sites":[`, `{"sites":[{"id":""}]}`, `{"sites":[{"id":"a","lat":91}]}`, `{"sites":[{"id":"a","forecast_fetched_at":"bad"}]}`} {
		t.Run(bad, func(t *testing.T) {
			s, f := snapshotStore([]byte(bad))
			ctx := context.Background()
			if err := s.Refresh(ctx); err == nil || s.Current() != nil || s.sitesTag != "" || s.sitesBody != nil {
				t.Fatal("bad initial load accepted")
			}
			f.fail = errors.New("selected object unavailable")
			if err := s.Refresh(ctx); err == nil || s.Current() != nil {
				t.Fatal("unavailable initial load")
			}
			f.fail = nil
			f.objects["connector-sites.json"] = r2.Object{Body: producerSnapshot, ETag: `"s1"`}
			if err := s.Refresh(ctx); err != nil {
				t.Fatal(err)
			}
			first := s.Current()
			body := string(s.sitesBody)
			f.objects["connector-sites.json"] = r2.Object{Body: []byte(bad), ETag: `"bad"`}
			if err := s.Refresh(ctx); err == nil || s.Current() != first || s.sitesTag != `"s1"` || string(s.sitesBody) != body || s.historyTag != `"h1"` {
				t.Fatal("failed refresh changed cached pair")
			}
			if f.tags["connector-sites.json"] != `"s1"` {
				t.Fatal(f.tags)
			}
			f.fail = errors.New("outage")
			if err := s.Refresh(ctx); err == nil || s.Current() != first {
				t.Fatal("outage discarded last good")
			}
			f.fail = nil
			f.objects["connector-sites.json"] = r2.Object{Body: producerSnapshot, ETag: `"s2"`}
			if err := s.Refresh(ctx); err != nil || s.Current().Version != `"s2"|"h1"` {
				t.Fatalf("recovery %v", err)
			}
			recovered := s.Current()
			if err := s.Refresh(ctx); err != nil || s.Current() != recovered || f.tags["connector-sites.json"] != `"s2"` {
				t.Fatal("conditional recovery", err)
			}
		})
	}
}

func TestAllEmptySelectedRefreshIsSuccessfulAndRecovers(t *testing.T) {
	s, f := snapshotStore(producerSnapshot)
	ctx := context.Background()
	if err := s.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	f.objects["connector-sites.json"] = r2.Object{Body: []byte(`{"sites":[],"count":0,"total_sites":0,"darkness":"none","fetched_at":"2026-10-19T09:00:00Z"}`), ETag: `"empty"`}
	if err := s.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if got := s.Current(); len(got.Sites) != 0 || got.Version != `"empty"|"h1"` || got.FetchedAt.Hour() != 9 {
		t.Fatalf("empty success: %+v", got)
	}
	f.objects["connector-sites.json"] = r2.Object{Body: producerSnapshot, ETag: `"recovered"`}
	if err := s.Refresh(ctx); err != nil || len(s.Current().Sites) != 4 {
		t.Fatal("recovery", err)
	}
}

func TestRefreshSwapsOnlyOnGoodChange(t *testing.T) {
	f := &fakeR2{calls: map[string]int{}, objects: map[string]r2.Object{
		"sites.json":       {Body: []byte(`{"darkness":"astronomical","sites":[{"id":"a","lat":57,"lon":-4}]}`), ETag: `"s1"`},
		"history-map.json": {Body: []byte(history), ETag: `"h1"`},
	}}
	s := New(Config{Bucket: "stars", SitesKey: "sites.json", HistoryKey: "history-map.json"}, f, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ctx := context.Background()

	if s.Current() != nil {
		t.Fatal("dataset before first load")
	}
	if err := s.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	first := s.Current()
	if first == nil || first.Version != `"s1"|"h1"` || len(first.Sites) != 1 {
		t.Fatalf("first load = %+v", first)
	}

	// Unchanged: the same pointer stays live.
	if err := s.Refresh(ctx); err != nil || s.Current() != first {
		t.Fatalf("unchanged refresh swapped dataset (err %v)", err)
	}

	// A broken upload keeps the previous dataset.
	f.objects["sites.json"] = r2.Object{Body: []byte(`{"sites":[`), ETag: `"s2"`}
	if err := s.Refresh(ctx); err == nil || s.Current() != first {
		t.Fatal("broken snapshot replaced the good one")
	}

	// A good change to one object re-parses against the cached other.
	f.objects["sites.json"] = r2.Object{Body: []byte(`{"sites":[{"id":"a","lat":57,"lon":-4,"forecast_fetched_at":"invalid"}]}`), ETag: `"bad-time"`}
	if err := s.Refresh(ctx); err == nil || s.Current() != first {
		t.Fatal("malformed entity timestamp replaced the good snapshot")
	}
	f.objects["sites.json"] = r2.Object{Body: []byte(`{"sites":[{"id":"a","lat":57,"lon":-4},{"id":"b","lat":58,"lon":-4}]}`), ETag: `"s3"`}
	if err := s.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if got := s.Current(); got == first || len(got.Sites) != 2 || got.Version != `"s3"|"h1"` {
		t.Fatalf("changed load = %+v", got)
	}

	// An R2 outage keeps serving.
	f.fail = errors.New("r2 down")
	if err := s.Refresh(ctx); err == nil || s.Current() == nil {
		t.Fatal("outage dropped the dataset")
	}
}
