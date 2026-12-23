package r2

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

var errLost = errors.New("connection lost")

type stored struct{ body, marker string }

// store is an in-memory S3 endpoint. It lists in key order with a key cursor,
// and it can lose a request before or after the request takes effect.
type store struct {
	buckets map[string]map[string]stored
	page    int
	lose    func() (before, after bool)
	changed func(request string)
}

func (s *store) RoundTrip(r *http.Request) (*http.Response, error) {
	before, after := s.lose()
	if before {
		return nil, errLost
	}
	w := httptest.NewRecorder()
	bucket, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	objects := s.buckets[bucket]
	switch {
	case r.Method == http.MethodPut:
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		objects[key] = stored{string(body), r.Header.Get(retentionHeader)}
		s.changed("PUT " + key)
	case r.Method == http.MethodDelete:
		delete(objects, key)
		s.changed("DELETE " + key)
	case r.URL.Query().Get("list-type") == "2":
		var out struct {
			XMLName               xml.Name `xml:"ListBucketResult"`
			Contents              []struct{ Key string }
			IsTruncated           bool
			NextContinuationToken string
		}
		for _, k := range slices.Sorted(maps.Keys(objects)) {
			if k <= r.URL.Query().Get("continuation-token") {
				continue
			}
			if len(out.Contents) == s.page {
				out.IsTruncated, out.NextContinuationToken = true, out.Contents[s.page-1].Key
				break
			}
			out.Contents = append(out.Contents, struct{ Key string }{k})
		}
		if err := xml.NewEncoder(w).Encode(out); err != nil {
			return nil, err
		}
	default:
		if o, ok := objects[key]; ok {
			w.Header().Set("ETag", `"etag"`)
			w.Header().Set(retentionHeader, o.marker)
			_, _ = io.WriteString(w, o.body)
		} else {
			w.WriteHeader(http.StatusNotFound)
		}
	}
	if after {
		return nil, errLost
	}
	return w.Result(), nil
}

// The content-named payload families of the Hikes and Stars writers.
var families = []string{"walks", "hills", "stars/sites", "stars/map", "stars/history-map", "stars/connector-sites"}

func payload(family string, content int) string {
	return fmt.Sprintf("%s-%064x.json", family, content)
}

// Two rules hold after each request that changes the store, so also when the
// writer dies there:
//
//  1. The live manifest names no missing payload.
//  2. A payload that a live manifest named in the past 24 hours still exists.
//
// S3 refuses a clock that is more than 15 minutes out, so the clocks of two
// runs can shorten the 24 hours by at most 30 minutes.
//
// Once the writer works again, every superseded payload goes and every foreign
// object stays.
func TestPublicationSchedules(t *testing.T) {
	const (
		skew   = 15 * time.Minute
		window = 24*time.Hour - 2*skew
	)
	ctx := context.Background()
	for seed := range uint64(300) {
		rng := rand.New(rand.NewPCG(seed, 0))
		now, clock := time.Date(2026, 12, 23, 6, 0, 0, 0, time.UTC), time.Duration(0)
		public := map[string]stored{}
		foreign := []string{"public-transport.json", "walks-1.json", "other/" + payload("walks", 1), payload("walks", 1) + ".tmp"}
		for _, key := range foreign {
			public[key] = stored{}
		}
		live, left := []string{}, map[string]time.Time{}
		check := func(after string) {
			t.Helper()
			for _, key := range slices.Concat(live, foreign) {
				if _, ok := public[key]; !ok {
					t.Fatalf("seed %d, after %s: missing %s", seed, after, key)
				}
			}
			for key, at := range left {
				if _, ok := public[key]; !ok && now.Sub(at) <= window {
					t.Fatalf("seed %d, after %s: %s went %s after a live manifest named it", seed, after, key, now.Sub(at))
				}
			}
		}
		requests := 0 // until the store loses one
		s := &store{buckets: map[string]map[string]stored{"public": public, "private": {}}, page: 1 + rng.IntN(7)}
		s.lose = func() (before, after bool) {
			now = now.Add(time.Duration(rng.IntN(10)) * time.Second)
			requests--
			return requests == 0 && seed%2 == 0, requests == 0 && seed%2 == 1
		}
		s.changed = func(request string) {
			if request == "PUT latest.json" {
				for _, key := range live {
					left[key] = now
				}
				var files map[string]string
				if err := json.Unmarshal([]byte(public["latest.json"].body), &files); err != nil {
					t.Fatal(err)
				}
				live = slices.Collect(maps.Values(files))
			}
			check(request)
		}
		c, err := New("https://store.example", "auto", Credentials{"key", "secret"}, &http.Client{Transport: s})
		if err != nil {
			t.Fatal(err)
		}
		c.now = func() time.Time { return now.Add(clock) }
		files := map[string]string{}
		publish := func(retention bool) error {
			for _, key := range files {
				if err := c.Put(ctx, "public", key, nil, ""); err != nil {
					return err
				}
			}
			manifest, err := json.Marshal(files)
			if err != nil {
				return err
			}
			if !retention { // a writer that was rolled back
				return c.Put(ctx, "public", "latest.json", manifest, "")
			}
			return c.PublishLatest(ctx, "public", c, "private", manifest)
		}
		published := slices.Clone(families)
		rng.Shuffle(len(published), func(i, j int) { published[i], published[j] = published[j], published[i] })
		published = published[:1+rng.IntN(len(published))]
		for range 25 {
			now = now.Add([]time.Duration{time.Minute, time.Hour, 6 * time.Hour, 23 * time.Hour, 25 * time.Hour}[rng.IntN(5)])
			clock = time.Duration(rng.Int64N(int64(2*skew))) - skew
			for _, family := range published {
				if files[family] == "" || rng.IntN(2) == 0 {
					files[family] = payload(family, rng.IntN(3)) // often one that was live before
				}
			}
			requests = 1 + rng.IntN(25)
			if err := publish(rng.IntN(5) > 0); err != nil && !errors.Is(err, errLost) {
				t.Fatalf("seed %d: %v", seed, err)
			}
		}
		requests, clock = 0, 0
		for range 3 {
			if err := publish(true); err != nil {
				t.Fatalf("seed %d: %v", seed, err)
			}
			now = now.Add(25 * time.Hour)
		}
		want := slices.Sorted(slices.Values(slices.Concat(live, foreign, []string{"latest.json"})))
		if got := slices.Sorted(maps.Keys(public)); !slices.Equal(got, want) {
			t.Fatalf("seed %d: the store holds\n%s\nwant\n%s", seed, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
}
