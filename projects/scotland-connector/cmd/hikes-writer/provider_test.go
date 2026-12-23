package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// world answers every request of the refresh job without a socket, so a
// synctest bubble can run hours of it. met plays met.no, and the buckets are
// in memory.
type world struct {
	mu      sync.Mutex
	objects map[string][]byte
	asked   []time.Time // when each met.no request started
	met     func(r *http.Request, asked int) (*http.Response, error)
}

func (w *world) RoundTrip(r *http.Request) (*http.Response, error) {
	w.mu.Lock()
	if r.URL.Host == "api.met.no" {
		w.asked = append(w.asked, time.Now())
		asked := len(w.asked)
		w.mu.Unlock()
		return w.met(r, asked)
	}
	defer w.mu.Unlock()
	out := httptest.NewRecorder()
	switch {
	case r.Method == http.MethodPut:
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		w.objects[r.URL.Path] = body
	case r.URL.Query().Get("list-type") == "2":
		fmt.Fprint(out, "<ListBucketResult/>")
	case w.objects[r.URL.Path] == nil:
		out.WriteHeader(http.StatusNotFound)
	default:
		out.Header().Set("ETag", `"fixture"`)
		_, _ = out.Write(w.objects[r.URL.Path])
	}
	return out.Result(), nil
}

// published reads the walks that the live manifest names.
func (w *world) published(t *testing.T) (data snapshot) {
	t.Helper()
	var m manifest
	if err := json.Unmarshal(w.objects["/hikes/latest.json"], &m); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(w.objects["/hikes/"+m.Walks], &data); err != nil {
		t.Fatal(err)
	}
	return data
}

// simulate runs test in a bubble that starts at a winter midnight, with a
// published snapshot of n walks that have no forecast yet.
func simulate(t *testing.T, n int, test func(t *testing.T, w *world)) {
	t.Helper()
	for name, value := range map[string]string{
		"AWS_ENDPOINT_URL": "https://store.example", "AWS_ACCESS_KEY_ID": "fixture", "AWS_SECRET_ACCESS_KEY": "fixture", "BUCKET": "hikes",
		"STATE_AWS_ACCESS_KEY_ID": "fixture", "STATE_AWS_SECRET_ACCESS_KEY": "fixture", "STATE_BUCKET": "hikes-state",
	} {
		t.Setenv(name, value)
	}
	lock := lockPath
	lockPath = t.TempDir()
	defer func() { lockPath = lock }()
	synctest.Test(t, func(t *testing.T) {
		data := snapshot{Version: 2, Walks: make([]walk, n)}
		for i := range data.Walks {
			data.Walks[i] = walk{ID: strconv.Itoa(i), Lat: 56 + float64(i%100)/100, Lon: -4, Duration: 2}
		}
		var body bytes.Buffer
		if err := encode(&body, data, time.Now()); err != nil {
			t.Fatal(err)
		}
		key := fmt.Sprintf("walks-%x.json", sha256.Sum256(body.Bytes()))
		w := &world{met: good, objects: map[string][]byte{
			"/hikes/" + key:      body.Bytes(),
			"/hikes/latest.json": fmt.Appendf(nil, `{"walks":%q}`, key),
		}}
		previous := http.DefaultTransport
		defer func() { http.DefaultTransport = previous }()
		http.DefaultTransport = w
		test(t, w)
		// met.no allows 20 requests in a second, whatever its answers were.
		for i := 20; i < len(w.asked); i++ {
			if d := w.asked[i].Sub(w.asked[i-20]); d < time.Second {
				t.Fatalf("requests %d to %d started within %v", i-20, i, d)
			}
		}
	})
}

func reply(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}
}

const nextHour = `"next_1_hours":{"details":{"precipitation_amount":0.2}}`

// steps is a met.no body with hourly steps that start at from.
func steps(from time.Time, n int, next string) string {
	series := make([]string, n)
	for i := range series {
		series[i] = fmt.Sprintf(`{"time":%q,"data":{"instant":{"details":{"air_temperature":3,"wind_speed":4}},%s}}`, from.Add(time.Duration(i)*time.Hour).Format(time.RFC3339), next)
	}
	return `{"properties":{"timeseries":[` + strings.Join(series, ",") + `]}}`
}

func good(*http.Request, int) (*http.Response, error) {
	return reply(200, steps(time.Now().UTC().Truncate(time.Hour), 60, nextHour)), nil
}

// warned returns the lines of a run that the log agent exports.
func warned(run func()) string {
	var out bytes.Buffer
	previous := slog.Default()
	defer func() {
		slog.SetDefault(previous)
		log.SetOutput(os.Stderr)
		log.SetFlags(log.LstdFlags)
	}()
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, &slog.HandlerOptions{Level: slog.LevelWarn})))
	run()
	return out.String()
}

// A walk without an answer keeps its last forecast and the date of that
// forecast. A run that leaves most walks behind must fail, so that an operator
// sees the outage. The page measures each walk against fetched_at, so that is
// always the newest forecast.
func TestRefreshOutage(t *testing.T) {
	const walks = 200
	simulate(t, walks, func(t *testing.T, w *world) {
		if err := run("refresh"); err != nil {
			t.Fatal(err)
		}
		for _, working := range []int{0, 1, walks/2 - 1, walks / 2, walks} {
			time.Sleep(2 * time.Hour)
			start, first := time.Now(), len(w.asked)
			w.met = func(r *http.Request, asked int) (*http.Response, error) {
				if asked-first > working {
					return reply(500, ""), nil
				}
				return good(r, asked)
			}
			var err error
			line := warned(func() { err = run("refresh") })
			if n := len(w.asked) - first; n != 2*walks-working {
				t.Errorf("%d working: %d requests, want a second one for each walk that failed", working, n)
			}
			want := ""
			if working < walks {
				want = fmt.Sprintf("level=WARN msg=\"fetched forecasts for %d/%d walks\" err=\"HTTP 500\"\n", working, walks)
			}
			if _, got, _ := strings.Cut(line, " "); got != want {
				t.Errorf("%d working: the log agent exports %q, want %q", working, got, want)
			}
			data := w.published(t)
			fresh, newest := 0, time.Time{}
			for _, walk := range data.Walks {
				if len(walk.Hours) == 0 {
					t.Fatalf("%d working: walk %s lost its last forecast", working, walk.ID)
				}
				if !walk.Fetched.Before(start) {
					fresh++
				}
				if walk.Fetched.After(newest) {
					newest = *walk.Fetched
				}
			}
			if fresh != working {
				t.Errorf("%d fresh walks, want %d", fresh, working)
			}
			if data.Fetched == nil || !data.Fetched.Equal(newest) {
				t.Errorf("%d working: fetched_at is %s, and the newest walk has %s", working, data.Fetched, newest)
			}
			if (err == nil) != (working >= walks/2) {
				t.Errorf("%d of %d walks are fresh, and the run returned %v", working, walks, err)
			}
		}
	})
}

// The warning names a fault of a walk that is still missing, not one that the
// second pass repaired. When the budget ends the second pass, the first has the
// cause.
func TestRefreshWarningNamesTheCause(t *testing.T) {
	broken := func(r *http.Request) bool { return r.URL.Query().Get("lat") == "56.0700" }
	for want, met := range map[string]func(r *http.Request, asked int) (*http.Response, error){
		"no usable hour": func(r *http.Request, asked int) (*http.Response, error) {
			if broken(r) {
				return reply(200, steps(time.Now().UTC(), 1, `"next_6_hours":{}`)), nil
			}
			if asked <= 30 {
				return reply(500, ""), nil
			}
			return good(r, asked)
		},
		"HTTP 429": func(r *http.Request, asked int) (*http.Response, error) {
			if asked <= 60 {
				return good(r, asked)
			}
			res := reply(429, "")
			res.Header.Set("Retry-After", "3600")
			return res, nil
		},
	} {
		simulate(t, 100, func(t *testing.T, w *world) {
			w.met = met
			var err error
			if line := warned(func() { err = run("refresh") }); err != nil || !strings.Contains(line, want) {
				t.Errorf("%v, and the log agent exports %q, want %q", err, line, want)
			}
		})
	}
}

// A response without a usable hour says nothing about the weather, so the walk
// keeps its last forecast. A response of only darkness says that the coming
// hours hold no daylight.
func TestUnusableSeriesKeepsLastForecast(t *testing.T) {
	midnight := time.Date(2000, 1, 2, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		body   func(now time.Time) string
		usable bool
	}{
		{"empty", func(time.Time) string { return steps(midnight, 0, nextHour) }, false},
		{"elapsed", func(now time.Time) string { return steps(now.Add(-9*time.Hour), 9, nextHour) }, false},
		{"far future", func(now time.Time) string { return steps(now.AddDate(0, 0, 8), 60, nextHour) }, false},
		{"no hourly steps", func(now time.Time) string { return steps(now, 60, `"next_6_hours":{}`) }, false},
		{"truncated", func(now time.Time) string { return steps(now, 60, nextHour)[:3000] }, false},
		{"only dark", func(time.Time) string { return steps(midnight, 3, nextHour) }, true},
		{"only daylight", func(time.Time) string { return steps(midnight.Add(12*time.Hour), 1, nextHour) }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			simulate(t, 2, func(t *testing.T, w *world) {
				if err := run("refresh"); err != nil {
					t.Fatal(err)
				}
				before := w.published(t).Walks[0]
				time.Sleep(2 * time.Hour)
				w.met = func(r *http.Request, asked int) (*http.Response, error) {
					if r.URL.Query().Get("lat") == "56.0000" {
						return reply(200, tc.body(time.Now().UTC())), nil
					}
					return good(r, asked)
				}
				if err := run("refresh"); err != nil {
					t.Fatal(err)
				}
				after := w.published(t).Walks[0]
				if replaced := !after.Fetched.Equal(*before.Fetched); replaced != tc.usable {
					t.Fatalf("replaced the forecast: %t", replaced)
				}
				if !tc.usable && len(after.Hours) != len(before.Hours) {
					t.Fatalf("%d of the last %d hours are left", len(after.Hours), len(before.Hours))
				}
			})
		})
	}
}

// A Stars refresh can start ten minutes after this job, and both share the
// request limit of met.no. A provider that answers slowly must not hold the job
// until then, and the forecasts that did arrive must reach the readers. A later
// run must also reach the walks that a cut run left out.
func TestSlowProvider(t *testing.T) {
	simulate(t, 1700, func(t *testing.T, w *world) {
		w.met = func(r *http.Request, asked int) (*http.Response, error) {
			time.Sleep(29 * time.Second)
			return good(r, asked)
		}
		reached := map[string]bool{}
		for i := range 2 {
			time.Sleep(2 * time.Hour)
			start := time.Now()
			err := run("refresh")
			if took := time.Since(start); took > 9*time.Minute {
				t.Fatalf("run %d took %s", i, took)
			}
			if err == nil {
				t.Fatalf("run %d succeeded without most walks", i)
			}
			fresh := 0
			for _, walk := range w.published(t).Walks {
				if walk.Fetched != nil && !walk.Fetched.Before(start) {
					reached[walk.ID] = true
					fresh++
				}
			}
			if fresh < 100 {
				t.Fatalf("run %d published %d fresh walks", i, fresh)
			}
			if i > 0 && len(reached) == fresh {
				t.Fatalf("run %d reached the same %d walks again", i, fresh)
			}
		}
	})
}

// A client that met.no throttles must stop, or met.no can block it for good.
func TestThrottledProviderGetsAPause(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     int
		retryAfter func(now time.Time) string
		pause      time.Duration
	}{
		{"seconds", 429, func(time.Time) string { return "120" }, 2 * time.Minute},
		{"date", 503, func(now time.Time) string { return now.Add(5 * time.Minute).UTC().Format(http.TimeFormat) }, 5 * time.Minute},
		{"no header", 429, func(time.Time) string { return "" }, 30 * time.Second},
		{"unreadable", 503, func(time.Time) string { return "soon" }, 30 * time.Second},
		{"no pause", 429, func(time.Time) string { return "0" }, 0},
		{"a date that is over", 503, func(now time.Time) string { return now.Add(-time.Hour).UTC().Format(http.TimeFormat) }, 0},
		{"one server error", 503, func(time.Time) string { return "" }, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			simulate(t, 300, func(t *testing.T, w *world) {
				var throttled time.Time
				w.met = func(r *http.Request, asked int) (*http.Response, error) {
					time.Sleep(200 * time.Millisecond)
					if asked != 100 {
						return good(r, asked)
					}
					throttled = time.Now()
					res := reply(tc.status, "")
					res.Header.Set("Retry-After", tc.retryAfter(throttled))
					return res, nil
				}
				start := time.Now()
				if err := run("refresh"); err != nil {
					t.Fatal(err)
				}
				if len(w.asked) != 301 {
					t.Fatalf("%d requests, want one for each walk and a second for the one that failed", len(w.asked))
				}
				if took := time.Since(start); took > 20*time.Second+tc.pause {
					t.Fatalf("20 seconds of requests and a pause of %s took %s", tc.pause, took)
				}
				for i, start := range w.asked {
					// The date form has a resolution of one second.
					if wait := start.Sub(throttled); wait > 0 && wait < tc.pause-time.Second {
						t.Fatalf("request %d started %s after the throttle", i, wait)
					}
				}
			})
		})
	}
}

// Some requests are open when met.no asks for a pause, and their answers can ask for
// others. The longest pause holds.
func TestLongestPauseHolds(t *testing.T) {
	simulate(t, 300, func(t *testing.T, w *world) {
		var throttled time.Time
		w.met = func(r *http.Request, asked int) (*http.Response, error) {
			time.Sleep(200 * time.Millisecond)
			header := map[int]string{100: "1", 101: "240", 102: "2"}[asked]
			if header == "" {
				return good(r, asked)
			}
			if asked == 101 {
				throttled = time.Now()
			}
			res := reply(429, "")
			res.Header.Set("Retry-After", header)
			return res, nil
		}
		if err := run("refresh"); err != nil {
			t.Fatal(err)
		}
		for i, start := range w.asked {
			if wait := start.Sub(throttled); wait > 0 && wait < 4*time.Minute {
				t.Fatalf("request %d started %s after the throttle", i, wait)
			}
		}
	})
}

// A fault of some minutes must not cost the Job: the next one comes two hours
// later, and a failed Job pages after one hour. The Job has one retry, and it
// ends after ten minutes.
func TestShortFault(t *testing.T) {
	for _, fault := range []time.Duration{55 * time.Second, 2 * time.Minute, 5 * time.Minute} {
		simulate(t, 1662, func(t *testing.T, w *world) {
			start := time.Now()
			w.met = func(r *http.Request, asked int) (*http.Response, error) {
				time.Sleep(200 * time.Millisecond)
				if time.Since(start) < fault {
					return reply(503, ""), nil
				}
				return good(r, asked)
			}
			err := run("refresh")
			if err != nil && fault > 2*time.Minute {
				time.Sleep(10 * time.Second) // Kubernetes waits before the retry
				err = run("refresh")
			}
			if err != nil {
				t.Fatalf("a fault of %s: %v", fault, err)
			}
			if took := time.Since(start); took > 9*time.Minute {
				t.Fatalf("a fault of %s: the Job took %s", fault, took)
			}
			fresh := 0
			for _, walk := range w.published(t).Walks {
				if walk.Fetched != nil {
					fresh++
				}
			}
			t.Logf("a fault of %s: %d of 1662 walks in %s", fault, fresh, time.Since(start))
		})
	}
}

// A pause that is longer than the run ends the requests of the run.
func TestPauseLongerThanTheRun(t *testing.T) {
	for _, header := range []string{"600", "65535", "65536", "86400"} {
		simulate(t, 300, func(t *testing.T, w *world) {
			w.met = func(*http.Request, int) (*http.Response, error) {
				time.Sleep(200 * time.Millisecond)
				res := reply(429, "")
				res.Header.Set("Retry-After", header)
				return res, nil
			}
			if err := run("refresh"); err == nil || len(w.asked) > 8 {
				t.Fatalf("Retry-After %s: %d requests, error %v", header, len(w.asked), err)
			}
		})
	}
}

// A prune drops the hours that are over and keeps the rest of the generation. It asks
// met.no for nothing, so it has no fresh walk and must not fail.
func TestPrune(t *testing.T) {
	simulate(t, 3, func(t *testing.T, w *world) {
		var m manifest
		if err := json.Unmarshal(w.objects["/hikes/latest.json"], &m); err != nil {
			t.Fatal(err)
		}
		w.objects["/hikes/latest.json"] = fmt.Appendf(nil, `{"walks":%q,"hills":"hills-1.json"}`, m.Walks)
		if err := run("refresh"); err != nil {
			t.Fatal(err)
		}
		want := w.published(t)
		dropped := 0
		for range 40 {
			time.Sleep(30 * time.Minute)
			if err := run("prune"); err != nil {
				t.Fatal(err)
			}
			for i, walk := range want.Walks {
				left := [][7]*float64{}
				for _, h := range walk.Hours {
					if end := time.Unix(int64(*h[0]), 0).Add(time.Hour); end.After(time.Now()) {
						left = append(left, h)
					}
				}
				dropped += len(walk.Hours) - len(left)
				want.Walks[i].Hours = left
			}
			got := w.published(t)
			if want.Generated = got.Generated; !reflect.DeepEqual(got, want) {
				t.Fatalf("at %s the prune published %+v, want %+v", time.Now(), got, want)
			}
		}
		if dropped == 0 || len(want.Walks[0].Hours) == 0 {
			t.Fatalf("dropped %d hours, and %d are left", dropped, len(want.Walks[0].Hours))
		}
		if latest := string(w.objects["/hikes/latest.json"]); !strings.Contains(latest, `"hills":"hills-1.json"`) {
			t.Errorf("the manifest lost the hill index: %s", latest)
		}
		if len(w.asked) != 3 {
			t.Fatalf("%d requests", len(w.asked))
		}
	})
}
