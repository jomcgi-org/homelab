package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/stars"
)

// answer is what met.no last said about a site: the cloud of each hour from start,
// and a negative number for a step without cloud.
type answer struct {
	start time.Time
	cloud []float64
}

func (a answer) time(step int) time.Time { return a.start.Add(time.Duration(step) * time.Hour) }

// expected makes the rows of a snapshot from the answers alone. A listed hour has not
// elapsed, its cloud is under 10%, and its sun is under -10 degrees. Under -12 degrees
// it is dark. More dark hours come first, then more hours, then the order of the grid.
func expected(grid []site, answers []answer, now time.Time) (rows []connectorSite, darkness string) {
	lowest := 0.0 // sun of all sites and coming hours
	for i, s := range grid {
		row := connectorSite{result: result{site: s}}
		row.site.Zone = cmp.Or(s.Zone, "unknown")
		for step, cloud := range answers[i].cloud {
			at := answers[i].time(step)
			sun := stars.SunElevation(at, s.Lat, s.Lon)
			if at.Before(now.Truncate(time.Hour)) || sun >= -10 {
				continue
			}
			lowest = min(lowest, sun)
			if cloud < 0 || cloud >= 10 {
				continue
			}
			row.Twilight++
			if sun < -12 {
				row.Dark++
			}
			row.Hours = append(row.Hours, stars.CompactHour{Unix: at.Unix(), Cloud: cloud, Dark: sun < -12})
		}
		rows = append(rows, row)
	}
	slices.SortStableFunc(rows, func(a, b connectorSite) int { return cmp.Or(b.Dark-a.Dark, b.Twilight-a.Twilight) })
	switch {
	case lowest < -12:
		return rows, "astronomical"
	case lowest < -10:
		return rows, "twilight"
	}
	return rows, "none"
}

// Two runs over a random grid publish what the last answer for each site says, also
// when up to half of the sites get no answer in a run.
func TestSnapshotFollowsFromTheAnswers(t *testing.T) {
	t.Setenv("STARS_PUBLISH_CONNECTOR_SITES", "true")
	labels := map[string]bool{}
	for seed := range uint64(20) {
		rng := rand.New(rand.NewPCG(seed, 0))
		simulate(t, 1, func(t *testing.T, w *world) {
			// Winter, both equinoxes, and midsummer anywhere from the south to the north.
			day := []int{0, 80, 160 + rng.IntN(30), 265}[seed%4]
			time.Sleep(time.Duration(day*24*60+rng.IntN(24*60)) * time.Minute)
			south := 54.7 + 5*rng.Float64()
			grid := make([]site, 2+rng.IntN(30))
			for i := range grid {
				grid[i] = site{location{ID: fmt.Sprint("site-", i), Lat: south + rng.Float64(), Lon: -7 + 5*rng.Float64()}, rng.IntN(1000), []string{"", "rural", "excellent"}[rng.IntN(3)]}
			}
			w.objects["/state/grid.json"], _ = json.Marshal(grid)

			answers, silent := make([]answer, len(grid)), []int{}
			w.met = func(r *http.Request, _ int) (*http.Response, error) {
				q := r.URL.Query()
				i := slices.IndexFunc(grid, func(s site) bool { return q.Get("lat") == fmt.Sprint(s.Lat) && q.Get("lon") == fmt.Sprint(s.Lon) })
				if i < 0 || r.URL.Path != "/weatherapi/locationforecast/2.0/complete" || q.Get("altitude") != fmt.Sprint(grid[i].Altitude) || !strings.Contains(r.UserAgent(), "jomcgi.dev") {
					return nil, fmt.Errorf("no site has %v, or %q names no contact", q, r.UserAgent())
				}
				if slices.Contains(silent, i) {
					return reply(500, ""), nil
				}
				var series []string
				for step, cloud := range answers[i].cloud {
					details := fmt.Sprintf(`"cloud_area_fraction":%g`, cloud)
					if cloud < 0 {
						details = `"air_temperature":3`
					}
					series = append(series, fmt.Sprintf(`{"time":%q,"data":{"instant":{"details":{%s}}}}`, answers[i].time(step).Format(time.RFC3339), details))
				}
				slices.Reverse(series)
				return reply(200, `{"properties":{"timeseries":[`+strings.Join(series, ",")+`]}}`), nil
			}

			for range 2 {
				time.Sleep(5 * time.Hour)
				now := time.Now().UTC()
				silent = rng.Perm(len(grid))[:rng.IntN(len(grid)/2+1)]
				for i := range grid {
					if !slices.Contains(silent, i) {
						// The first hour has elapsed. The next one always has a cloud, so that
						// the answer is usable.
						answers[i] = answer{now.Truncate(time.Hour).Add(-time.Hour), []float64{0, 0}}
						for range 58 {
							answers[i].cloud = append(answers[i].cloud, []float64{0, 9.9, 10, 50, -1}[rng.IntN(5)])
						}
					}
				}
				if err := run(t.Context(), "refresh"); err != nil {
					t.Fatalf("seed %d: %v", seed, err)
				}
				want, darkness := expected(grid, answers, now)
				labels[darkness] = true

				generation := w.generation(t)
				for _, name := range []string{"sites", "connectorSites", "map"} {
					p := generation[name]
					if p.Count != len(grid) || p.Darkness != darkness || len(p.Sites) != len(grid) {
						t.Fatalf("seed %d: %s counts %d sites, holds %d and says %q, want %d and %q", seed, name, p.Count, len(p.Sites), p.Darkness, len(grid), darkness)
					}
					for i, got := range p.Sites {
						if got.ID != want[i].ID || got.counts != want[i].counts {
							t.Fatalf("seed %d: site %d of %s is %s with %+v, want %s with %+v", seed, i, name, got.ID, got.counts, want[i].ID, want[i].counts)
						}
						if name == "map" {
							continue
						}
						hours := want[i].Hours
						if name == "sites" {
							hours = hours[:min(25, len(hours))]
							for _, h := range got.Best {
								got.Hours = append(got.Hours, stars.CompactHour{Unix: at(t, h.Time).Unix(), Cloud: h.Cloud, Dark: h.Dark})
							}
						}
						if !slices.Equal(got.Hours, hours) || got.site.Zone != want[i].site.Zone {
							t.Fatalf("seed %d: %s has %s in zone %q with %v, want zone %q with %v", seed, name, got.ID, got.site.Zone, got.Hours, want[i].site.Zone, hours)
						}
					}
				}
			}
		})
	}
	if len(labels) != 3 {
		t.Errorf("the runs cover only %v", labels)
	}
}

// Each dataset has the position of a site. The two datasets of sites also have its
// label, its warning region and its camping zone.
func TestDatasetsKeepTheFactsOfASite(t *testing.T) {
	for _, name := range []string{"STARS_PUBLISH_CONNECTOR_SITES", "OS_OPEN_NAMES_STATE", "CAMPING_MEMBERSHIP_ENABLED"} {
		t.Setenv(name, "true")
	}
	simulate(t, 1, func(t *testing.T, w *world) {
		s := site{location{ID: "a", Lat: 56.084, Lon: -4.548}, 100, "rural"}
		w.objects["/state/grid.json"], _ = json.Marshal([]site{s})
		w.objects["/state/climatology.json"] = []byte(`[{"site_id":"a","month":1,"dark_hours":9}]`)
		w.objects["/state/"+placesKey] = []byte(`[{"name":"North","lat":56.128,"lon":-4.548}]`) // 4.9 km away
		if err := run(t.Context(), "refresh"); err != nil {
			t.Fatal(err)
		}
		for name, p := range w.generation(t) {
			got := p.Sites[0]
			if got.location != s.location {
				t.Errorf("%s has the site at %+v", name, got.location)
			}
			if name != "sites" && name != "connectorSites" {
				continue
			}
			if got.NearbyPlace != "North" || got.WarningRegion != "ta" || got.Membership == nil || got.Membership.Zone == nil {
				t.Errorf("%s has the label %q, the region %q and the camping zone %+v", name, got.NearbyPlace, got.WarningRegion, got.Membership)
			}
		}
	})
}

// The history sums the months of each site, leaves out a site without a dark hour,
// and starts with the site that has the most clear hours.
func TestHistory(t *testing.T) {
	var grid []site
	for _, id := range []string{"cloudy", "tie", "not dark", "same tie", "clear"} {
		grid = append(grid, site{location: location{ID: id}})
	}
	got := history(grid, []month{ // site, month, dark hours, clear ones
		{"cloudy", 1, 1, 0},
		{"tie", 12, 9, 4},
		{"not dark", 6, 0, 0},
		{"same tie", 1, 8, 1},
		{"same tie", 2, 7, 3},
		{"clear", 10, 20, 5},
		{"clear", 10, 20, 5}, // a second record of the month
		{"clear", 0, 9, 9},   // no such month
		{"clear", 13, 9, 9},
		{"no such site", 1, 9, 9},
	})
	want := []historySite{
		{location: location{ID: "clear"}, Clear: [12]int{9: 10}, Dark: [12]int{9: 40}},
		{location: location{ID: "tie"}, Clear: [12]int{11: 4}, Dark: [12]int{11: 9}},
		{location: location{ID: "same tie"}, Clear: [12]int{1, 3}, Dark: [12]int{8, 7}},
		{location: location{ID: "cloudy"}, Dark: [12]int{1}},
	}
	if !slices.Equal(got, want) {
		t.Errorf("%+v, want %+v", got, want)
	}
}

// A fetch time has microseconds, and none at a whole second, as in the Python writer
// before this one.
func TestFetchTimeFormat(t *testing.T) {
	for wait, want := range map[time.Duration]string{0: "2000-01-01T00:00:00+00:00", 1500 * time.Microsecond: "2000-01-01T00:00:00.001500+00:00"} {
		simulate(t, 1, func(t *testing.T, w *world) {
			w.met = func(r *http.Request, asked int) (*http.Response, error) {
				time.Sleep(wait)
				return clear(r, asked)
			}
			if err := run(t.Context(), "refresh"); err != nil {
				t.Fatal(err)
			}
			if p := w.published(t); *p.Sites[0].Fetched != want || p.FetchedAt != want {
				t.Errorf("the site says %s and the snapshot %s, want %s", *p.Sites[0].Fetched, p.FetchedAt, want)
			}
		})
	}
}

// Without an answer that it can read in full, a site keeps its last forecast, and the
// other sites do not wait for it.
func TestBrokenAnswerKeepsLastForecast(t *testing.T) {
	for name, broken := range map[string]func(*http.Request) (*http.Response, error){
		"no connection": func(*http.Request) (*http.Response, error) { return nil, errors.New("no route") },
		"no end":        func(r *http.Request) (*http.Response, error) { <-r.Context().Done(); return nil, r.Context().Err() },
		"a time that is a number": func(*http.Request) (*http.Response, error) {
			body := steps(time.Now().UTC(), 24, clearSky)
			return reply(200, strings.Replace(body, "[", `[{"time":5},`, 1)), nil
		},
	} {
		simulate(t, 3, func(t *testing.T, w *world) {
			if err := run(t.Context(), "refresh"); err != nil {
				t.Fatal(err)
			}
			time.Sleep(3 * time.Hour)
			start := time.Now().Truncate(time.Second)
			w.met = func(r *http.Request, asked int) (*http.Response, error) {
				if r.URL.Query().Get("lat") == "56.01" {
					return broken(r)
				}
				return clear(r, asked)
			}
			if err := run(t.Context(), "refresh"); err != nil || time.Since(start) > time.Minute {
				t.Fatalf("%s: the run took %s: %v", name, time.Since(start), err)
			}
			for _, s := range w.published(t).Sites {
				if fresh := !at(t, *s.Fetched).Before(start); fresh != (s.ID != "1") || s.Dark == 0 {
					t.Errorf("%s: site %s is fresh: %t, with %d dark hours", name, s.ID, fresh, s.Dark)
				}
			}
		})
	}
}

// A job says which setting or input is missing or broken. It then asks met.no for
// nothing and keeps the last generation.
func TestJobsNeedTheirInputs(t *testing.T) {
	const grid, climatology = "/state/grid.json", "/state/climatology.json"
	for name, tc := range map[string]struct{ mode, unset, key, body, want string }{
		"unknown mode":          {mode: "refrsh", want: `unknown mode "refrsh"`},
		"no key for the state":  {mode: "refresh", unset: "STATE_AWS_ACCESS_KEY_ID", want: "access key id"},
		"no key for the site":   {mode: "refresh", unset: "PUBLIC_AWS_ACCESS_KEY_ID", want: "access key id"},
		"no endpoint of inputs": {mode: "inputs", want: "endpoint"},
		"no grid":               {mode: "refresh", key: grid, want: "not found"},
		"no climatology":        {mode: "refresh", key: climatology, want: "not found"},
		"empty grid":            {mode: "refresh", key: grid, body: `[]`, want: "empty Stars inputs"},
		"empty climatology":     {mode: "refresh", key: climatology, body: `[]`, want: "empty Stars inputs"},
		"site without an id":    {mode: "refresh", key: grid, body: `[{"lat":56,"lon":-4}]`, want: "missing or duplicate grid id"},
		"two sites with one id": {mode: "refresh", key: grid, body: `[{"id":"0"},{"id":"1"},{"id":"0"}]`, want: "missing or duplicate grid id"},
		"grid cut short":        {mode: "refresh", key: grid, body: `[{"id":"0"}`, want: "unexpected end"},
		"climatology cut short": {mode: "refresh", key: climatology, body: `[{"site_id":"0"}`, want: "unexpected end"},
	} {
		simulate(t, 1, func(t *testing.T, w *world) {
			if err := run(t.Context(), "refresh"); err != nil {
				t.Fatal(err)
			}
			live, asked := string(w.objects["/public/latest.json"]), len(w.asked)
			if delete(w.objects, tc.key); tc.body != "" {
				w.objects[tc.key] = []byte(tc.body)
			}
			if tc.unset != "" {
				t.Setenv(tc.unset, "")
			}
			if err := run(t.Context(), tc.mode); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("%s: %v, want %q", name, err, tc.want)
			}
			if string(w.objects["/public/latest.json"]) != live || len(w.asked) != asked {
				t.Errorf("%s: %d requests to met.no, and the manifest is %s", name, len(w.asked)-asked, w.objects["/public/latest.json"])
			}
		})
	}
}
