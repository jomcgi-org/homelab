package r2

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"
)

var errLost = errors.New("connection lost")

type stored struct{ body, marker string }

// fault is what goes wrong with one request.
type fault struct {
	status      int    // refuse it with this status
	body        string // answer it with this content
	lost        bool   // lose it before it takes effect
	applied     bool   // lose the response after it takes effect
	interrupted bool   // cut the response body
}

// store is an in-memory S3 endpoint. It lists in key order with a key cursor.
type store struct {
	buckets map[string]map[string]stored
	page    int
	request func(*http.Request)
	fault   func(request string) fault
	changed func(request string)
}

func newStore(page int) *store {
	return &store{
		buckets: map[string]map[string]stored{"public": {}, "private": {}},
		page:    page,
		request: func(*http.Request) {},
		fault:   func(string) fault { return fault{} },
		changed: func(string) {},
	}
}

func (s *store) client(t *testing.T) *Client {
	t.Helper()
	c, err := New("https://store.example", "auto", Credentials{"key", "secret"}, &http.Client{Transport: s})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (s *store) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	bucket, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	request := r.Method + " " + key
	if r.URL.Query().Get("list-type") == "2" {
		request = "LIST"
	}
	var body []byte
	if r.Body != nil {
		var err error
		if body, err = io.ReadAll(r.Body); err != nil {
			return nil, err
		}
		if fmt.Sprintf("%x", sha256.Sum256(body)) != r.Header.Get("X-Amz-Content-Sha256") {
			return nil, errors.New("the body does not match its digest")
		}
		if r.ContentLength != int64(len(body)) {
			w.WriteHeader(http.StatusLengthRequired)
			return w.Result(), nil
		}
	}
	s.request(r)
	f := s.fault(request)
	if f.lost {
		return nil, errLost
	}
	if f.status != 0 || f.body != "" {
		w.WriteHeader(cmp.Or(f.status, http.StatusOK))
		_, _ = io.WriteString(w, f.body)
		return w.Result(), nil
	}
	objects := s.buckets[bucket]
	switch r.Method {
	case http.MethodPut:
		_, exists := objects[key]
		if exists && r.Header.Get("If-None-Match") == "*" {
			w.WriteHeader(http.StatusPreconditionFailed)
			break
		}
		objects[key] = stored{string(body), r.Header.Get(retentionHeader)}
		s.changed(request)
	case http.MethodDelete:
		delete(objects, key)
		s.changed(request)
	case http.MethodGet:
		if request == "LIST" {
			s.list(w, objects, r.URL.Query().Get("continuation-token"))
		} else if o, ok := objects[key]; ok {
			w.Header().Set("ETag", `"etag"`)
			w.Header().Set(retentionHeader, o.marker)
			_, _ = io.WriteString(w, o.body)
		} else {
			w.WriteHeader(http.StatusNotFound)
		}
	}
	if f.applied {
		return nil, errLost
	}
	res := w.Result()
	if f.interrupted {
		half := io.LimitReader(res.Body, int64(w.Body.Len()/2))
		res.Body = io.NopCloser(io.MultiReader(half, iotest.ErrReader(errLost)))
	}
	return res, nil
}

func (s *store) list(w io.Writer, objects map[string]stored, after string) {
	var out struct {
		XMLName               xml.Name `xml:"ListBucketResult"`
		Contents              []struct{ Key string }
		IsTruncated           bool
		NextContinuationToken string
	}
	for _, k := range slices.Sorted(maps.Keys(objects)) {
		if k <= after {
			continue
		}
		if len(out.Contents) == s.page {
			out.IsTruncated, out.NextContinuationToken = true, out.Contents[s.page-1].Key
			break
		}
		out.Contents = append(out.Contents, struct{ Key string }{k})
	}
	_ = xml.NewEncoder(w).Encode(out)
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
// The clock of a run is at most 15 minutes out here, so two runs can shorten the
// 24 hours by 30 minutes. Garage accepts a clock that is out by up to a day, so
// the second rule needs nodes that keep time.
//
// Once the writer works again, every superseded payload goes and every foreign
// object stays.
func TestPublicationSchedules(t *testing.T) {
	const (
		skew   = 15 * time.Minute
		window = 24*time.Hour - 2*skew
	)
	schedule := func(t *testing.T, seed uint64) {
		ctx := t.Context()
		rng := rand.New(rand.NewPCG(seed, 0))
		s := newStore(1 + rng.IntN(7))
		public := s.buckets["public"]
		foreign := []string{"public-transport.json", "walks-1.json", payload("stars/other", 1), "other/" + payload("walks", 1), payload("walks", 1) + ".tmp"}
		for _, key := range foreign {
			public[key] = stored{}
		}
		// Hikes names its payloads in root fields, and Stars nests them.
		files := map[string]string{}
		var manifest any = files
		if seed%4 < 2 {
			manifest = map[string]any{"schema_version": 1, "files": files}
		}
		live, left := []string{}, map[string]time.Time{}
		s.changed = func(request string) {
			if request == "PUT latest.json" {
				for _, key := range live {
					left[key] = time.Now()
				}
				live = slices.Collect(maps.Values(files))
			}
			for _, key := range slices.Concat(live, foreign) {
				if _, ok := public[key]; !ok {
					t.Fatalf("seed %d, after %s: missing %s", seed, request, key)
				}
			}
			for key, at := range left {
				if _, ok := public[key]; !ok && time.Since(at) <= window {
					t.Fatalf("seed %d, after %s: %s went %s after a live manifest named it", seed, request, key, time.Since(at))
				}
			}
		}
		// The store fails some requests in a row. A long failure outlasts every
		// retry, so the writer dies at that request.
		first, last, count, applied := 0, 0, 0, seed%2 == 0
		s.fault = func(string) fault {
			time.Sleep(time.Duration(rng.IntN(10)) * time.Second)
			count++
			if count < first || count >= last {
				return fault{}
			}
			applies := applied && count == first
			return fault{lost: !applies, applied: applies}
		}
		c := s.client(t)
		clock := time.Duration(0)
		c.now = func() time.Time { return time.Now().Add(clock) }
		publish := func(retention bool) error {
			for _, key := range files {
				if err := c.Put(ctx, "public", key, nil, ""); err != nil {
					return err
				}
			}
			body, err := json.Marshal(manifest)
			if err != nil {
				return err
			}
			if !retention { // a writer that was rolled back
				return c.Put(ctx, "public", "latest.json", body, "")
			}
			return c.PublishLatest(ctx, "public", c, "private", body)
		}
		published := slices.Clone(families)
		rng.Shuffle(len(published), func(i, j int) { published[i], published[j] = published[j], published[i] })
		published = published[:1+rng.IntN(len(published))]
		for range 25 {
			time.Sleep([]time.Duration{time.Minute, time.Hour, 6 * time.Hour, 23 * time.Hour, 25 * time.Hour}[rng.IntN(5)])
			clock = time.Duration(rng.Int64N(int64(2*skew))) - skew
			for _, family := range published {
				if files[family] == "" || rng.IntN(2) == 0 {
					files[family] = payload(family, rng.IntN(3)) // often one that was live before
				}
			}
			count, first = 0, 1+rng.IntN(20)
			last = first + []int{0, 1, 3, 1000}[rng.IntN(4)]
			if err := publish(rng.IntN(5) > 0); err != nil && !errors.Is(err, errLost) {
				t.Fatalf("seed %d: %v", seed, err)
			}
		}
		first, last, clock = 0, 0, 0
		for range 3 {
			if err := publish(true); err != nil {
				t.Fatalf("seed %d: %v", seed, err)
			}
			time.Sleep(25 * time.Hour)
		}
		want := slices.Sorted(slices.Values(slices.Concat(live, foreign, []string{"latest.json"})))
		if got := slices.Sorted(maps.Keys(public)); !slices.Equal(got, want) {
			t.Fatalf("seed %d: the store holds\n%s\nwant\n%s", seed, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
	synctest.Test(t, func(t *testing.T) {
		for seed := range uint64(100) {
			schedule(t, seed)
		}
	})
}

// Cleanup is not worth a generation. A store that cannot list or delete, or a
// ledger that nobody can read, must not hold a new forecast back. The ledger
// write is different: an old timer on a payload that returns would delete it
// while it is live. A failure that does not pass with time fails the run after
// the publication. Without that, only a log line shows a bucket that never
// shrinks.
func TestCleanupFailureKeepsTheGeneration(t *testing.T) {
	lost, refused := fault{lost: true}, fault{status: http.StatusForbidden}
	page := func(token string) fault {
		return fault{body: "<ListBucketResult><IsTruncated>true</IsTruncated>" + token + "</ListBucketResult>"}
	}
	var logged bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() {
		slog.SetDefault(previous)
		log.SetOutput(os.Stderr)
	})
	for _, tc := range []struct {
		name, request string
		fault         fault
		ledger        string
		published, ok bool
	}{
		{"delete lost", "DELETE", lost, "", true, true},
		{"delete refused", "DELETE", refused, "", true, false},
		{"list lost", "LIST", lost, "", true, true},
		{"list refused", "LIST", refused, "", true, false},
		{"list is another document", "LIST", fault{body: "<html></html>"}, "", true, false},
		{"list has no next page", "LIST", page(""), "", true, false},
		{"list repeats a page", "LIST", page("<NextContinuationToken>a</NextContinuationToken>"), "", true, false},
		{"ledger read lost", "GET retention.json", lost, "", true, true},
		{"ledger read refused", "GET retention.json", refused, "", true, false},
		{"ledger content", "", fault{}, "{", true, false},
		{"ledger missing", "GET retention.json", fault{status: http.StatusNotFound}, "", true, true},
		{"ledger write lost", "PUT retention.json", lost, "", false, false},
		{"ledger write refused", "PUT retention.json", refused, "", false, false},
		{"manifest write lost", "PUT latest.json", lost, "", false, false},
		{"manifest write refused", "PUT latest.json", refused, "", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newStore(1000)
				c := s.client(t)
				public, private := s.buckets["public"], s.buckets["private"]
				publish := func(content int) error {
					key := payload("walks", content)
					public[key] = stored{}
					manifest := fmt.Appendf(nil, `{"walks":%q}`, key)
					return c.PublishLatest(t.Context(), "public", c, "private", manifest)
				}
				for content := range 10 {
					if err := publish(content); err != nil {
						t.Fatal(err)
					}
				}
				time.Sleep(25 * time.Hour)
				if tc.ledger != "" {
					private["retention.json"] = stored{body: tc.ledger}
				}
				requests := 0
				s.fault = func(request string) fault {
					if requests++; requests > 1000 {
						t.Fatal("the publication does not end")
					}
					if tc.request != "" && strings.HasPrefix(request, tc.request) {
						return tc.fault
					}
					return fault{}
				}
				logged.Reset()
				start := time.Now()
				err := publish(10)
				if got := strings.Contains(public["latest.json"].body, payload("walks", 10)); got != tc.published || (err == nil) != tc.ok {
					t.Fatalf("published %t, error %v", got, err)
				}
				// Nothing else shows a cleanup that waits for the next run.
				if warned := strings.Contains(logged.String(), "cleanup continues in the next run"); warned != (tc.fault.lost && tc.ok) {
					t.Fatalf("the log says %q", logged.String())
				}
				// A dead store must not hold the writer once for each payload.
				if took := time.Since(start); took > 10*time.Minute {
					t.Fatalf("the publication took %s", took)
				}
				s.fault = func(string) fault { return fault{} }
				for range 3 {
					time.Sleep(25 * time.Hour)
					if err := publish(11); err != nil {
						t.Fatal(err)
					}
				}
				if len(public) != 2 {
					t.Fatalf("the next runs left %d objects, want a payload and its manifest", len(public))
				}
				// A timer that outlives its payload would stay in the ledger for good.
				if ledger := private["retention.json"].body; ledger != "{}" {
					t.Fatalf("the next runs left the timers %s", ledger)
				}
			})
		})
	}
}

// No connector can read a cut manifest, and the public bucket must not hold the
// ledger. Nothing changes in the store then.
func TestRefusedPublication(t *testing.T) {
	good := fmt.Sprintf(`{"walks":%q}`, payload("walks", 1))
	cut := strings.TrimSuffix(good, "}")
	for _, tc := range []struct{ name, next, ledger string }{
		{"no ledger", good, ""},
		{"a public ledger", good, "public"},
		{"an empty manifest", "", "private"},
		{"a cut manifest", cut, "private"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newStore(1000)
			public, private := s.buckets["public"], s.buckets["private"]
			public["latest.json"] = stored{good, "1"}
			before, c := maps.Clone(public), s.client(t)
			if err := c.PublishLatest(t.Context(), "public", c, tc.ledger, []byte(tc.next)); err == nil {
				t.Error("no error")
			}
			if !maps.Equal(public, before) || len(private) != 0 {
				t.Errorf("the store holds %v and %v", public, private)
			}
		})
	}
}

// A store that refuses or drops a request for a short time must not cost the
// writer its run. A refusal that another attempt cannot repair returns at once.
func TestRetry(t *testing.T) {
	calls := map[string]func(ctx context.Context, c *Client) error{
		"get": func(ctx context.Context, c *Client) error {
			obj, err := c.Get(ctx, "public", "present", "", 100)
			if err == nil && string(obj.Body) != "body" {
				err = fmt.Errorf("read %q", obj.Body)
			}
			return err
		},
		"put":    func(ctx context.Context, c *Client) error { return c.Put(ctx, "public", "new", []byte("body"), "") },
		"create": func(ctx context.Context, c *Client) error { return c.PutParquet(ctx, "public", "new", []byte("body")) },
		"list": func(ctx context.Context, c *Client) error {
			return c.retire(ctx, "public", nil, map[string]time.Time{})
		},
		"delete": func(ctx context.Context, c *Client) error {
			_, err := c.retentionRequest(ctx, http.MethodDelete, "public", "present", nil)
			return err
		},
	}
	for name, call := range calls {
		for _, tc := range []struct {
			name             string
			fault            fault
			failures         int
			ok               bool
			fewest, attempts int
			within           time.Duration
		}{
			{name: "works", ok: true, attempts: 1},
			{name: "unavailable", fault: fault{status: 503}, failures: 4, ok: true, attempts: 5, within: 23 * time.Second},
			{name: "broken", fault: fault{status: 500}, failures: 1, ok: true, attempts: 2, within: 2 * time.Second},
			{name: "throttled", fault: fault{status: 429}, failures: 1, ok: true, attempts: 2, within: 2 * time.Second},
			{name: "lost request", fault: fault{lost: true}, failures: 2, ok: true, attempts: 3, within: 5 * time.Second},
			{name: "lost response", fault: fault{applied: true}, failures: 1, ok: true, attempts: 2, within: 2 * time.Second},
			{name: "cut response", fault: fault{interrupted: true}, failures: 1, ok: true, attempts: 2, within: 2 * time.Second},
			{name: "forbidden", fault: fault{status: 403}, failures: 1, attempts: 1},
			{name: "absent", fault: fault{status: 404}, failures: 1, attempts: 1},
			{name: "down", fault: fault{status: 503}, failures: 1e6, fewest: 8, attempts: 25, within: retryFor + 30*time.Second},
		} {
			t.Run(name+"/"+tc.name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					s := newStore(1000)
					s.buckets["public"]["present"] = stored{body: "body"}
					attempts := 0
					s.fault = func(string) fault {
						attempts++
						if attempts > tc.failures {
							return fault{}
						}
						return tc.fault
					}
					start := time.Now()
					err := call(t.Context(), s.client(t))
					if (err == nil) != tc.ok {
						t.Fatalf("after %d attempts: %v", attempts, err)
					}
					// Only a response with content can end too early.
					fewest := cmp.Or(tc.fewest, tc.attempts)
					if tc.fault.interrupted && name != "get" && name != "list" {
						fewest = 1
					}
					if took := time.Since(start); took > tc.within || attempts < fewest || attempts > tc.attempts {
						t.Fatalf("%d attempts in %s, want %d to %d within %s", attempts, took, fewest, tc.attempts, tc.within)
					}
					if tc.ok && (name == "put" || name == "create") && s.buckets["public"]["new"].body != "body" {
						t.Fatalf("stored %q", s.buckets["public"]["new"].body)
					}
				})
			})
		}
		t.Run(name+"/caller gives up", func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newStore(1000)
				s.fault = func(string) fault { return fault{status: 503} }
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				defer cancel()
				start := time.Now()
				if err := call(ctx, s.client(t)); err == nil || time.Since(start) != 10*time.Second {
					t.Fatalf("returned after %s: %v", time.Since(start), err)
				}
			})
		})
	}
}

type silent struct{}

func (silent) RoundTrip(r *http.Request) (*http.Response, error) {
	<-r.Context().Done()
	return nil, r.Context().Err()
}

// A store that takes a request and never answers must not hold a writer. Most
// writers pass no HTTP client, so the client that New makes needs the limit.
func TestSilentStore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, err := New("https://store.example", "auto", Credentials{"key", "secret"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		c.http.Transport = silent{}
		start := time.Now()
		if _, err := c.Get(t.Context(), "public", "latest.json", "", 1); err == nil || time.Since(start) > retryFor+time.Minute {
			t.Fatalf("returned after %s: %v", time.Since(start), err)
		}
	})
}
