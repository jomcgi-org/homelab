package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/stars"
)

// failing is a world that refuses one request of a job: number step of the requests
// that match accepts, or of all except those to met.no. If it is down, it answers no
// later request either.
type failing struct {
	*world
	match      func(r *http.Request) bool
	down       bool
	step, seen int
	refused    string // the request that failed
}

func (f *failing) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host == "api.met.no" || f.match != nil && !f.match(r) {
		return f.world.RoundTrip(r)
	}
	f.seen++ // a job makes these requests one at a time
	if f.seen == f.step {
		f.refused = r.Method + " " + r.URL.Path
	}
	switch {
	case f.down && f.seen >= f.step:
		return reply(http.StatusServiceUnavailable, ""), nil
	case f.seen == f.step:
		return reply(http.StatusForbidden, ""), nil
	}
	return f.world.RoundTrip(r)
}

// run runs a job in the failing world.
func (f *failing) run(t *testing.T, mode string) error {
	http.DefaultTransport = f
	defer func() { http.DefaultTransport = f.world }()
	return run(t.Context(), mode)
}

// failEachRequest repeats test in a new world: first the first request of a job
// fails, then the second one, and so on, until the job ends before the failure.
func failEachRequest(t *testing.T, sites int, kind failing, test func(t *testing.T, w *world, f *failing)) {
	t.Helper()
	for kind.step = 1; ; kind.step++ {
		f := kind
		simulate(t, sites, func(t *testing.T, w *world) {
			f.world = w
			test(t, w, &f)
		})
		if f.refused == "" {
			return
		}
	}
}

// payload is a published dataset. The map and the history leave out most fields.
type payload struct {
	FetchedAt   string `json:"fetched_at"`
	PlaceSource string `json:"nearby_place_source"`
	Darkness    string
	Count       int
	Sites       []connectorSite
}

// generation reads the datasets that the live manifest names. Each must have the
// digest in its name, and all of them must come from one run.
func (w *world) generation(t *testing.T) map[string]payload {
	t.Helper()
	var manifest struct{ Files map[string]string }
	if err := json.Unmarshal(w.objects["/public/latest.json"], &manifest); err != nil {
		t.Fatal(err)
	}
	out := map[string]payload{}
	for name, key := range manifest.Files {
		var p payload
		body := w.objects["/public/"+key]
		if err := json.Unmarshal(body, &p); err != nil || !strings.HasSuffix(key, fmt.Sprintf("-%x.json", sha256.Sum256(body))) {
			t.Fatalf("the manifest names %s, which is not whole: %v", key, err)
		}
		out[name] = p
	}
	for name, p := range out {
		if name != "historyMap" && p.FetchedAt != out["sites"].FetchedAt {
			t.Fatalf("the manifest names the sites of %s and the %s of %s", out["sites"].FetchedAt, name, p.FetchedAt)
		}
	}
	return out
}

// Whatever request of a refresh fails, the manifest names whole datasets of one run
// with each site once. A site that met.no does not answer for keeps the hours and the
// fetch time of its last forecast.
func TestRefreshWithAFailureAtEachStep(t *testing.T) {
	t.Setenv("STARS_PUBLISH_CONNECTOR_SITES", "true")
	t.Setenv("OS_OPEN_NAMES_STATE", "true")
	for _, down := range []bool{false, true} {
		failures := map[bool]int{} // by whether the readers got the new generation
		failEachRequest(t, 3, failing{down: down}, func(t *testing.T, w *world, f *failing) {
			w.objects["/state/open-names/places.json"] = []byte(`[]`)
			w.objects["/state/climatology.json"] = []byte(`[{"site_id":"0","month":1,"dark_hours":9},{"site_id":"1","month":1,"dark_hours":9},{"site_id":"2","month":1,"dark_hours":9}]`)
			start, round := time.Now().UTC(), 0
			w.met = func(r *http.Request, _ int) (*http.Response, error) {
				if round > 0 && r.URL.Query().Get("lat") == "56.01" {
					return reply(500, ""), nil // site 1 has a forecast of round 0 only
				}
				// The first step has elapsed, and the cloud names the round.
				return reply(200, steps(time.Now().UTC().Truncate(time.Hour).Add(-time.Hour), 24, fmt.Sprintf(`"cloud_area_fraction":%d`, round))), nil
			}
			// check reads what the run of round published left for the readers.
			check := func(published int) {
				t.Helper()
				generation := w.generation(t)
				if len(generation) != 4 {
					t.Fatalf("%s failed, round %d: the manifest names %d datasets", f.refused, round, len(generation))
				}
				for name, p := range generation {
					seen := map[string]int{}
					for _, s := range p.Sites {
						seen[s.ID]++
						want := published
						if s.ID == "1" {
							want = 0
						}
						for _, h := range s.Best {
							s.Hours = append(s.Hours, stars.CompactHour{Unix: at(t, h.Time).Unix(), Cloud: h.Cloud})
						}
						for _, h := range s.Hours {
							if h.Cloud != float64(want) || h.Unix < start.Add(time.Duration(published)*3*time.Hour).Unix() {
								t.Fatalf("%s failed, round %d: %s shows %+v at site %s, want a coming hour of round %d", f.refused, round, name, h, s.ID, want)
							}
						}
						if name != "sites" && name != "connectorSites" {
							continue
						}
						if age := at(t, *s.Fetched).Sub(start); len(s.Hours) == 0 || age.Truncate(3*time.Hour) != time.Duration(want)*3*time.Hour {
							t.Fatalf("%s failed, round %d: %s shows %d hours of %s after the start at site %s, want round %d", f.refused, round, name, len(s.Hours), age, s.ID, want)
						}
					}
					if len(seen) != 3 || seen["0"]*seen["1"]*seen["2"] != 1 {
						t.Fatalf("%s failed, round %d: %s holds the sites %v", f.refused, round, name, seen)
					}
				}
			}

			if err := run(t.Context(), "refresh"); err != nil {
				t.Fatal(err)
			}
			check(0)

			time.Sleep(3 * time.Hour)
			round = 1
			live := string(w.objects["/public/latest.json"])
			err := f.run(t, "refresh")
			published := string(w.objects["/public/latest.json"]) != live
			if published {
				check(1)
			} else {
				check(0)
			}
			// The next run completes a cleanup that an outage stops, but a refusal needs
			// a person.
			if (err == nil) != (published && (down || f.refused == "")) {
				t.Fatalf("%s failed, published: %t, run: %v", f.refused, published, err)
			}
			if f.refused != "" {
				failures[published]++
			}

			time.Sleep(3 * time.Hour)
			round = 2
			if err := run(t.Context(), "refresh"); err != nil {
				t.Fatalf("the run after a failure of %s: %v", f.refused, err)
			}
			check(2)
		})
		if failures[false] == 0 || failures[true] == 0 {
			t.Fatalf("no failure before the publication, or none after it: %v", failures)
		}
	}
}

// Each hour that elapses gets into the archive once and keeps its first record,
// whatever request for the archive or write of a forecast fails.
func TestArchiveWithAFailureAtEachStep(t *testing.T) {
	t.Setenv("STARS_ARCHIVE_ELAPSED", "true")
	match := func(r *http.Request) bool {
		return strings.HasPrefix(r.URL.Path, "/state/archive/") || r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/state/forecast/")
	}
	failEachRequest(t, 1, failing{match: match}, func(t *testing.T, w *world, f *failing) {
		// The answer of the second run also holds two hours from before the first one.
		start, from, round := time.Now().UTC(), []int{0, -2, 6}, 0
		w.met = func(*http.Request, int) (*http.Response, error) {
			return reply(200, steps(start.Add(time.Duration(from[round])*time.Hour), 24, fmt.Sprintf(`"cloud_area_fraction":%d`, round))), nil
		}
		if err := run(t.Context(), "refresh"); err != nil {
			t.Fatal(err)
		}
		time.Sleep(3 * time.Hour)
		round = 1
		// A run that gives no error has published.
		if err := f.run(t, "refresh"); (err == nil) != (f.refused == "") || err == nil && at(t, w.published(t).FetchedAt).Before(start.Add(3*time.Hour)) {
			t.Fatalf("%s failed, run: %v, and the snapshot is of %s", f.refused, err, w.published(t).FetchedAt)
		}
		// The run stopped before the answer with the two hours was in the store.
		withoutThem := len(w.asked) == 1 || strings.HasPrefix(f.refused, "PUT /state/forecast/")
		time.Sleep(3 * time.Hour)
		round = 2
		if err := run(t.Context(), "refresh"); err != nil {
			t.Fatalf("the run after a failure of %s: %v", f.refused, err)
		}
		records := 0
		for key := range w.objects {
			if strings.HasPrefix(key, "/state/archive/") {
				records++
			}
		}
		for h := -2; h < 6; h++ { // all of them are in one winter night
			hour := start.Add(time.Duration(h) * time.Hour)
			body := w.objects["/state/archive/"+hour.Format("2006-01-02/")+base64.RawURLEncoding.EncodeToString([]byte("0"))+hour.Format("/150405.json")]
			if body == nil && h < 0 && withoutThem {
				continue
			}
			// The cloud names the run, which is from before the hour if there was one.
			var row archivedHour
			if err := json.Unmarshal(body, &row); err != nil || h >= 0 && int(row.Cloud)*3 > h {
				t.Fatalf("%s failed, and the record of %s is %s", f.refused, hour, body)
			}
			records--
		}
		if records != 0 {
			t.Fatalf("%s failed, and the archive has %d hours that did not elapse", f.refused, records)
		}
	})
}

// The job does not download an archive again when the source record names it. So the
// record must not name the archive on offer before its places are in the store.
func TestPlacesJobWithAFailureAtEachStep(t *testing.T) {
	t.Setenv("OS_OPEN_NAMES_LISTING", "https://os.example/listing")
	failEachRequest(t, 1, failing{}, func(t *testing.T, w *world, f *failing) {
		offer := func(name string) (sum string) {
			archive, d := openNamesZip(t, map[string]string{"Data/NN00.csv": openNamesRow(name, "populatedPlace", "Scotland", 216666, 771288)})
			w.objects["/names.zip"] = []byte(archive)
			w.objects["/listing"], _ = json.Marshal([]openNamesDownload{*d})
			return d.MD5
		}
		stored := func() (name, sum string) {
			var places []place
			var source struct{ MD5 string }
			if json.Unmarshal(w.objects["/state/open-names/places.json"], &places) != nil || len(places) != 1 || json.Unmarshal(w.objects["/state/open-names/source.json"], &source) != nil {
				t.Fatalf("%s failed, and the store holds %v of %v", f.refused, places, source)
			}
			return places[0].Name, source.MD5
		}

		offer("Oban")
		if err := run(t.Context(), "places"); err != nil {
			t.Fatal(err)
		}
		sum := offer("Wick")
		err := f.run(t, "places")
		if name, source := stored(); (err == nil) != (f.refused == "") || source == sum && name != "Wick" {
			t.Fatalf("%s failed, run: %v, and the store holds the places of %s", f.refused, err, name)
		}
		if err := run(t.Context(), "places"); err != nil {
			t.Fatalf("the run after a failure of %s: %v", f.refused, err)
		}
		if name, source := stored(); name != "Wick" || source != sum {
			t.Fatalf("the run after a failure of %s left the places of %s", f.refused, name)
		}
		delete(w.objects, "/names.zip")
		if err := run(t.Context(), "places"); err != nil {
			t.Fatalf("the job downloaded the same archive again: %v", err)
		}
	})
}

// An import replaces each input that its mode names with the whole of its source. A
// failure or an empty source keeps the last input, and the error says which it was.
func TestImportWithAFailureAtEachStep(t *testing.T) {
	t.Setenv("SOURCE_AWS_ENDPOINT_URL", "https://store.example")
	t.Setenv("SOURCE_AWS_ACCESS_KEY_ID", "fixture")
	t.Setenv("SOURCE_AWS_SECRET_ACCESS_KEY", "fixture")
	t.Setenv("SOURCE_BUCKET", "source")
	for mode, names := range map[string][]string{"grid": {"grid"}, "climatology": {"climatology"}, "inputs": {"grid", "climatology"}} {
		failEachRequest(t, 1, failing{}, func(t *testing.T, w *world, f *failing) {
			grid, climatology := string(w.objects["/state/grid.json"]), string(w.objects["/state/climatology.json"])
			w.objects["/source/grid.json"] = []byte(`[{"id":"new"}]`)
			w.objects["/source/climatology.json"] = []byte(`[{"site_id":"new"}]`)
			if err := f.run(t, mode); (err == nil) != (f.refused == "") || err != nil && !strings.Contains(err.Error(), "403") {
				t.Fatalf("mode %s: %s failed, run: %v", mode, f.refused, err)
			}
			for name, last := range map[string]string{"grid": grid, "climatology": climatology} {
				got, imports := string(w.objects["/state/"+name+".json"]), slices.Contains(names, name)
				kept, replaced := got == last, got == string(w.objects["/source/"+name+".json"])
				if !kept && !replaced || replaced && !imports || imports && f.refused == "" && !replaced {
					t.Fatalf("mode %s: %s failed, and the %s is %s", mode, f.refused, name, got)
				}
			}
			for _, name := range names {
				last := string(w.objects["/state/"+name+".json"])
				w.objects["/source/"+name+".json"] = []byte(`[]`)
				if err := run(t.Context(), mode); err == nil || err.Error() != "empty "+name+" input" || string(w.objects["/state/"+name+".json"]) != last {
					t.Fatalf("mode %s with an empty %s: %v", mode, name, err)
				}
				w.objects["/source/"+name+".json"] = []byte(`[{}]`)
			}
		})
	}
}
