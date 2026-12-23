package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/stars"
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

type publication struct {
	FetchedAt string `json:"fetched_at"`
	Sites     []result
}

// published reads the sites dataset that the live manifest names.
func (w *world) published(t *testing.T) (p publication) {
	t.Helper()
	var manifest struct{ Files map[string]string }
	if err := json.Unmarshal(w.objects["/public/latest.json"], &manifest); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(w.objects["/public/"+manifest.Files["sites"]], &p); err != nil {
		t.Fatal(err)
	}
	return p
}

// simulate runs test in a bubble that starts at a winter midnight, with n sites
// one hundredth of a degree of latitude apart.
func simulate(t *testing.T, n int, test func(t *testing.T, w *world)) {
	t.Helper()
	for _, name := range []string{"STATE", "PUBLIC"} {
		t.Setenv(name+"_AWS_ENDPOINT_URL", "https://store.example")
		t.Setenv(name+"_AWS_ACCESS_KEY_ID", "fixture")
		t.Setenv(name+"_AWS_SECRET_ACCESS_KEY", "fixture")
		t.Setenv(name+"_BUCKET", strings.ToLower(name))
	}
	synctest.Test(t, func(t *testing.T) {
		grid := make([]site, n)
		for i := range grid {
			grid[i].location = location{ID: strconv.Itoa(i), Lat: 56 + float64(i%100)/100, Lon: -4}
		}
		w := &world{objects: map[string][]byte{"/state/climatology.json": []byte(`[{"site_id":"0"}]`)}, met: clear}
		w.objects["/state/grid.json"], _ = json.Marshal(grid)
		previous := http.DefaultTransport
		defer func() { http.DefaultTransport = previous }()
		http.DefaultTransport = w
		test(t, w)
		// Whatever the provider did, it never saw more starts than the budget.
		for i := providerLimit; i < len(w.asked); i++ {
			if d := w.asked[i].Sub(w.asked[i-providerLimit]); d < time.Second {
				t.Fatalf("requests %d to %d started within %v", i-providerLimit, i, d)
			}
		}
	})
}

func reply(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Status: strconv.Itoa(status) + " " + http.StatusText(status), Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}
}

// steps is a met.no body with hourly steps that start at from.
func steps(from time.Time, n int, details string) string {
	series := make([]string, n)
	for i := range series {
		series[i] = fmt.Sprintf(`{"time":%q,"data":{"instant":{"details":{%s}}}}`, from.Add(time.Duration(i)*time.Hour).Format(time.RFC3339), details)
	}
	return `{"properties":{"timeseries":[` + strings.Join(series, ",") + `]}}`
}

const clearSky = `"cloud_area_fraction":0`

func clear(*http.Request, int) (*http.Response, error) {
	return reply(200, steps(time.Now().UTC().Truncate(time.Hour), 60, clearSky)), nil
}

func at(t *testing.T, stamp string) time.Time {
	t.Helper()
	out, err := time.Parse(time.RFC3339, stamp)
	if err != nil {
		t.Fatal(err)
	}
	return out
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

func TestCommandNeedsOneMode(t *testing.T) {
	for _, args := range [][]string{nil, {"refresh", "places"}} {
		if err := command(args); err == nil || !strings.HasPrefix(err.Error(), "expected grid, ") {
			t.Errorf("%q: %v", args, err)
		}
	}
}

// The sites lose their labels until the places Job has run.
func TestRefreshWithoutPlacesWarns(t *testing.T) {
	t.Setenv("OS_OPEN_NAMES_STATE", "true")
	simulate(t, 1, func(t *testing.T, w *world) {
		var err error
		if lines := warned(func() { err = run(t.Context(), "refresh") }); err != nil || strings.Count(lines, "level=WARN") != 1 || !strings.Contains(lines, "no "+placesKey+" yet") {
			t.Fatalf("%v, and the log agent exports %q", err, lines)
		}
	})
}

// After an outage of most requests, the readers must see old data as old, and
// the Job must fail so that an operator sees the outage.
func TestOutageDoesNotLookFresh(t *testing.T) {
	const sites = 200
	simulate(t, sites, func(t *testing.T, w *world) {
		var err error
		if lines := warned(func() { err = run(t.Context(), "refresh") }); err != nil || lines != "" {
			t.Fatalf("a complete run: %v, and the log agent exports %q", err, lines)
		}
		good := w.published(t)
		for _, working := range []int{sites / 10, sites/2 - 1, sites / 2, sites - 1} {
			time.Sleep(3 * time.Hour)
			start := time.Now().Truncate(time.Second)
			first := len(w.asked)
			w.met = func(r *http.Request, asked int) (*http.Response, error) {
				if asked-first > working {
					return reply(500, ""), nil
				}
				return clear(r, asked)
			}
			var err error
			lines := warned(func() { err = run(t.Context(), "refresh") })
			for _, want := range []string{fmt.Sprintf("fetched forecasts for %d/%d sites", working, sites), "met.no: 500"} {
				if !strings.Contains(lines, want) {
					t.Errorf("%d working: the log agent does not export %q:\n%s", working, want, lines)
				}
			}
			p := w.published(t)
			fresh := 0
			for _, s := range p.Sites {
				if at(t, *s.Fetched).Before(start) {
					if s.Dark == 0 {
						t.Fatalf("%d working: site %s lost its last forecast", working, s.ID)
					}
				} else {
					fresh++
				}
			}
			if fresh != working {
				t.Fatalf("%d fresh sites, want %d", fresh, working)
			}
			most := working >= sites/2
			if looksFresh := !at(t, p.FetchedAt).Before(start); looksFresh != most {
				t.Errorf("%d of %d sites are fresh, and the snapshot dates from %s in a run that began at %s", working, sites, p.FetchedAt, start.Format(time.RFC3339))
			}
			if (err == nil) != most {
				t.Errorf("%d of %d sites are fresh, and the run returned %v", working, sites, err)
			}
		}
		if last := w.published(t); last.FetchedAt == good.FetchedAt {
			t.Error("the snapshot clock never moved")
		}
	})
}

// A site without any forecast has no clear hour, so it looks cloudy. A new grid,
// or a lost cache, must not publish that for most of the map.
func TestNewGridWaitsForHalfOfItsForecasts(t *testing.T) {
	const sites = 201
	for _, working := range []int{10, sites / 2, sites/2 + 1} {
		t.Run(strconv.Itoa(working), func(t *testing.T) {
			simulate(t, sites, func(t *testing.T, w *world) {
				w.met = func(r *http.Request, asked int) (*http.Response, error) {
					if asked > working {
						return reply(500, ""), nil
					}
					return clear(r, asked)
				}
				err := run(t.Context(), "refresh")
				published, want := w.objects["/public/latest.json"] != nil, working > sites/2
				if published != want || (err == nil) != want {
					t.Fatalf("published: %t, run: %v", published, err)
				}
				// The forecasts that did arrive count in the next run.
				time.Sleep(3 * time.Hour)
				w.met = clear
				if err := run(t.Context(), "refresh"); err != nil || len(w.published(t).Sites) != sites {
					t.Fatal("the next run did not publish", err)
				}
			})
		})
	}
}

// A site without a forecast counts as old. Otherwise a snapshot with 90 fresh
// sites and 56 old ones looks fresh, although 111 of its 201 sites are not.
func TestSitesWithoutAForecastAreNotFresh(t *testing.T) {
	const sites = 201
	simulate(t, sites, func(t *testing.T, w *world) {
		for _, working := range []int{sites/2 + 1, 90} {
			start, first := time.Now(), len(w.asked)
			w.met = func(r *http.Request, asked int) (*http.Response, error) {
				if asked-first > working {
					return reply(500, ""), nil
				}
				return clear(r, asked)
			}
			err := run(t.Context(), "refresh")
			most := working > sites/2
			if fresh := !at(t, w.published(t).FetchedAt).Before(start); fresh != most || (err == nil) != most {
				t.Fatalf("%d of %d sites are fresh, looks fresh: %t, run: %v", working, sites, fresh, err)
			}
			time.Sleep(3 * time.Hour)
		}
	})
}

// A response without a usable step says nothing about the weather, so the site
// keeps its last forecast. A response of only daylight says that the coming
// hours hold no darkness.
func TestUnusableSeriesKeepsLastForecast(t *testing.T) {
	midday := time.Date(2000, 1, 1, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		body   func(now time.Time) string
		usable bool
	}{
		{"empty", func(time.Time) string { return steps(midday, 0, clearSky) }, false},
		{"elapsed", func(now time.Time) string { return steps(now.Add(-9*time.Hour), 9, clearSky) }, false},
		{"no cloud", func(now time.Time) string { return steps(now, 60, `"air_temperature":3`) }, false},
		{"bad times", func(now time.Time) string { return strings.ReplaceAll(steps(now, 60, clearSky), "T", " ") }, false},
		{"truncated", func(now time.Time) string { return steps(now, 60, clearSky)[:3000] }, false},
		{"only daylight", func(time.Time) string { return steps(midday, 1, clearSky) }, true},
		{"only dark", func(time.Time) string { return steps(midday.Add(10*time.Hour), 3, clearSky) }, true},
		{"only this hour", func(now time.Time) string { return steps(now.Truncate(time.Hour), 1, clearSky) }, true},
		{"one good step", func(now time.Time) string {
			return strings.Replace(steps(now, 60, `"air_temperature":3`), `"air_temperature":3`, clearSky, 1)
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			simulate(t, 1, func(t *testing.T, w *world) {
				if err := run(t.Context(), "refresh"); err != nil {
					t.Fatal(err)
				}
				before := w.published(t).Sites[0]
				time.Sleep(3 * time.Hour)
				w.met = func(*http.Request, int) (*http.Response, error) {
					return reply(200, tc.body(time.Now().UTC())), nil
				}
				err := run(t.Context(), "refresh")
				after := w.published(t).Sites[0]
				if replaced := *after.Fetched != *before.Fetched; replaced != tc.usable || (err == nil) != tc.usable {
					t.Fatalf("replaced the forecast: %t, run: %v", replaced, err)
				}
				if !tc.usable && after.Dark == 0 {
					t.Fatal("lost the last forecast")
				}
			})
		})
	}
}

// hikes-refresh shares the met.no limit and can start 50 minutes after this
// job. A provider that answers slowly must not hold the job until then, and the
// forecasts that did arrive must reach the readers. A later run must also reach
// the sites that a cut run left out.
func TestSlowProvider(t *testing.T) {
	const sites = 3000
	simulate(t, sites, func(t *testing.T, w *world) {
		if err := run(t.Context(), "refresh"); err != nil {
			t.Fatal(err)
		}
		w.met = func(r *http.Request, asked int) (*http.Response, error) {
			select {
			case <-time.After(29 * time.Second):
				return clear(r, asked)
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
		}
		reached := map[string]bool{}
		for i := range 2 {
			time.Sleep(3 * time.Hour)
			start := time.Now().Truncate(time.Second)
			err := run(t.Context(), "refresh")
			if took := time.Since(start); took > 46*time.Minute {
				t.Fatalf("run %d took %s", i, took)
			}
			if err == nil {
				t.Fatalf("run %d succeeded without most sites", i)
			}
			fresh := 0
			for _, s := range w.published(t).Sites {
				if !at(t, *s.Fetched).Before(start) {
					reached[s.ID] = true
					fresh++
				}
			}
			if fresh < 1000 {
				t.Fatalf("run %d published %d fresh sites", i, fresh)
			}
			if i > 0 && len(reached) == fresh {
				t.Fatalf("run %d reached the same %d sites again", i, fresh)
			}
		}
	})
}

// A client that met.no throttles must stop, or met.no can block it for good.
func TestThrottledProviderGetsAPause(t *testing.T) {
	in := func(d time.Duration) func(time.Time) string {
		return func(now time.Time) string { return now.Add(d).UTC().Format(http.TimeFormat) }
	}
	header := func(value string) func(time.Time) string { return func(time.Time) string { return value } }
	for _, tc := range []struct {
		name       string
		status     int
		retryAfter func(now time.Time) string
		pause      time.Duration
	}{
		{"seconds", 429, header("600"), 10 * time.Minute},
		{"date", 503, in(5 * time.Minute), 5 * time.Minute},
		{"no header", 429, header(""), 30 * time.Second},
		{"unreadable", 503, header("soon"), 30 * time.Second},
		{"no pause", 429, header("0"), 30 * time.Second},
		{"past date", 503, in(-time.Hour), 30 * time.Second},
		{"one server error", 503, header(""), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			simulate(t, 300, func(t *testing.T, w *world) {
				var throttled time.Time
				w.met = func(r *http.Request, asked int) (*http.Response, error) {
					time.Sleep(200 * time.Millisecond)
					if asked != 100 {
						return clear(r, asked)
					}
					throttled = time.Now()
					res := reply(tc.status, "")
					res.Header.Set("Retry-After", tc.retryAfter(throttled))
					return res, nil
				}
				start := time.Now()
				if err := run(t.Context(), "refresh"); err != nil {
					t.Fatal(err)
				}
				if len(w.asked) != 300 {
					t.Fatalf("%d requests, want one for each site", len(w.asked))
				}
				// Each of the 64 shards waits for its last request.
				if took, work := time.Since(start), 20*time.Second+64*200*time.Millisecond; took > work+tc.pause {
					t.Fatalf("%s of requests and a pause of %s took %s", work, tc.pause, took)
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

// Up to 15 requests already run when met.no throttles one, and each can bring a
// pause of its own.
func TestShortPauseKeepsALongOne(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		limit, start := &pacer{}, time.Now()
		limit.pause(10 * time.Minute)
		limit.pause(30 * time.Second)
		if err := limit.wait(t.Context()); err != nil || time.Since(start) != 10*time.Minute {
			t.Fatalf("waited %s: %v", time.Since(start), err)
		}
	})
}

// A pause that outlasts the run ends it. The next run asks again.
func TestLongPauseEndsTheRun(t *testing.T) {
	simulate(t, 300, func(t *testing.T, w *world) {
		w.met = func(r *http.Request, asked int) (*http.Response, error) {
			if asked < 200 {
				return clear(r, asked)
			}
			res := reply(429, "")
			res.Header.Set("Retry-After", "86400")
			return res, nil
		}
		if err := run(t.Context(), "refresh"); err != nil {
			t.Fatal(err)
		}
		if len(w.asked) > 200+maxInFlight {
			t.Fatalf("%d requests, although number 200 asked for a day without any", len(w.asked))
		}
	})
}

// The published label of an hour must follow the elevation itself. A rounded
// -10.04 is no longer below -10, and a rounded -12.04 is no longer below -12.
func TestHourLabelsFollowTheElevation(t *testing.T) {
	const sites, hours = 400, 24
	simulate(t, sites, func(t *testing.T, w *world) {
		rng := rand.New(rand.NewPCG(5, 0))
		start := time.Now().UTC().Truncate(time.Hour)
		grid := make([]site, sites)
		want := map[string]counts{}
		near := 0
		for i := range grid {
			s := location{ID: strconv.Itoa(i), Lat: 55 + 5*rng.Float64(), Lon: -8 + 7*rng.Float64()}
			grid[i].location = s
			var c counts
			for h := range hours {
				sun := stars.SunElevation(start.Add(time.Duration(h)*time.Hour), s.Lat, s.Lon)
				if sun < -10 {
					c.Twilight++
				}
				if sun < -12 {
					c.Dark++
				}
				if (sun < -10 && sun > -10.05) || (sun < -12 && sun > -12.05) {
					near++
				}
			}
			want[s.ID] = c
		}
		if near < 5 {
			t.Fatalf("only %d hours near a threshold", near)
		}
		w.objects["/state/grid.json"], _ = json.Marshal(grid)
		w.met = func(*http.Request, int) (*http.Response, error) {
			return reply(200, steps(start, hours, clearSky)), nil
		}
		if err := run(t.Context(), "refresh"); err != nil {
			t.Fatal(err)
		}
		for _, s := range w.published(t).Sites {
			if s.counts != want[s.ID] {
				t.Errorf("site %s: %+v, want %+v", s.ID, s.counts, want[s.ID])
			}
		}
	})
}
