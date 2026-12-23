package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/iotest"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/walks"
)

// failing is a world with the providers of a job. The store refuses one request of the
// job: number step. If it is down, it answers no later request either.
type failing struct {
	*world
	sites      hosts
	down       bool
	step, seen int
	refused    string // the request that failed
}

func (f *failing) RoundTrip(r *http.Request) (*http.Response, error) {
	if f.sites[r.URL.Host] != nil {
		res, err := f.sites.RoundTrip(r)
		if err != nil || res.StatusCode == 0 {
			return nil, errors.New("no connection")
		}
		if res.StatusCode == cut {
			res.StatusCode, res.Body = http.StatusOK, io.NopCloser(io.MultiReader(res.Body, iotest.ErrReader(io.ErrUnexpectedEOF)))
		}
		res.Header.Set("Last-Modified", time.Now().Add(-time.Hour).UTC().Format(http.TimeFormat))
		return res, nil
	}
	if r.URL.Host != "store.example" {
		return f.world.RoundTrip(r)
	}
	f.seen++ // a job makes these requests one at a time
	if f.seen == f.step {
		f.refused = r.Method + " " + r.URL.Path
	}
	switch {
	case f.step > 0 && f.seen >= f.step && f.down:
		return reply(http.StatusServiceUnavailable, ""), nil
	case f.step > 0 && f.seen == f.step:
		return reply(http.StatusForbidden, ""), nil
	}
	res, err := f.world.RoundTrip(r)
	if err == nil {
		res.Header.Set("X-Amz-Meta-Retention-Writer", "1")
	}
	return res, err
}

// live is what the readers of an object get: its body and, for a manifest, each
// payload that it names. Each payload must be whole, and the site leaves out a walk
// whose hours are not a list.
func (w *world) live(t *testing.T, object string) string {
	t.Helper()
	body := string(w.objects[object])
	if object != "/hikes/latest.json" || body == "" {
		return body
	}
	var m manifest
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{m.Walks, m.Hills} {
		payload := w.objects["/hikes/"+name]
		if name != "" && !strings.HasSuffix(name, fmt.Sprintf("-%x.json", sha256.Sum256(payload))) {
			t.Fatalf("the manifest names %s, which is not whole", name)
		}
		body += string(payload)
	}
	if strings.Contains(body, `"hours":null`) {
		t.Fatalf("a walk without a list of hours: %s", body)
	}
	return body
}

func zipped(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for name, body := range files {
		f, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(f, body); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// job is one mode of the command, with the object that its readers load and the
// providers that it asks.
type job struct {
	mode, object string
	sites        hosts
}

// jobs has a job for each mode of the command that a CronJob runs, without transport and
// SEPA.
func jobs(t *testing.T) map[string]job {
	t.Helper()
	host := func(address string) string {
		u, err := url.Parse(address)
		if err != nil {
			t.Fatal(err)
		}
		return u.Host
	}
	file := func(body []byte) site { return func(string) (int, []byte) { return http.StatusOK, body } }
	activities, err := os.ReadFile("testdata/CurrentActivities.csv")
	if err != nil {
		t.Fatal(err)
	}
	dobih := zipped(t, map[string]string{"DoBIH_v18_6.csv": "Number,Name,Country,Classification,Metres,Latitude,Longitude\n278,Ben Nevis,S,M,1344.5,56.79685,-5.00351\n"})
	t.Setenv("HIKES_DOBIH_URL", "https://dobih.example/hillcsv.zip")
	t.Setenv("HIKES_DOBIH_VERSION", "18.6")
	t.Setenv("HIKES_DOBIH_SHA256", fmt.Sprintf("%x", sha256.Sum256(dobih)))
	t.Setenv("SEED_URL", "https://site.example/data/hikes/latest.json")
	t.Setenv("WALKS_AWS_ACCESS_KEY_ID", "fixture")
	t.Setenv("WALKS_AWS_SECRET_ACCESS_KEY", "fixture")
	t.Setenv("WALKS_BUCKET", "hikes")
	pages := siteFixture(2)
	all := map[string]job{}
	for _, j := range []job{
		{"refresh", "/hikes/latest.json", nil},
		{"prune", "/hikes/latest.json", nil},
		{"bootstrap", "/hikes/latest.json", hosts{"site.example": siteCopy(snapshotOf(seedWalk))}},
		{"catalogue", "/hikes/latest.json", hosts{
			"www.walkhighlands.co.uk": func(path string) (int, []byte) {
				return http.StatusOK, []byte(pages("https://www.walkhighlands.co.uk" + path))
			},
			"dobih.example": file(dobih),
		}},
		{"roadworks", "/roadworks/latest.json", hosts{host(srwrDaily): file(zipped(t, map[string]string{"CurrentActivities.csv": string(activities)}))}},
		{"ukv", "/ukv-summits/latest.json", hosts{host(ukvBase): ukvSteps(ukvSite(t, walk{Lat: 56, Lon: -4}, nil), 0, 2, 54)}},
	} {
		all[j.mode] = j
	}
	return all
}

// simulate runs test after a good run of the job, on the next morning. The bootstrap
// gets an empty store instead, because it stops when there is a generation.
func (j job) simulate(t *testing.T, f *failing, test func(t *testing.T)) {
	t.Helper()
	simulate(t, 2, func(t *testing.T, w *world) {
		f.world, f.sites = w, maps.Clone(j.sites)
		http.DefaultTransport = f
		t.Setenv("BUCKET", strings.Split(j.object, "/")[1])
		t.Setenv("HIKES_HILLS_ENABLED", fmt.Sprint(j.mode == "catalogue"))
		time.Sleep(time.Until(time.Date(2026, 12, 21, 0, 40, 0, 0, time.UTC)))
		if j.mode == "bootstrap" {
			clear(w.objects)
		} else {
			t.Setenv("BUCKET", "hikes")
			if err := command([]string{"refresh"}); err != nil {
				t.Fatal(err)
			}
			t.Setenv("BUCKET", strings.Split(j.object, "/")[1])
			if err := command([]string{j.mode}); err != nil {
				t.Fatal(err)
			}
			time.Sleep(10 * time.Hour)
		}
		test(t)
	})
}

// Whatever store request of a job fails, the readers get the last publication, or
// exactly the one of a run without a failure. A run that did not publish gives an
// error, and the next run repairs what it left.
func TestJobsWithAFailureAtEachStep(t *testing.T) {
	for _, j := range jobs(t) {
		for _, down := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, down %t", j.mode, down), func(t *testing.T) {
				var before string
				var outcomes [][2]string // the request that failed, and what the readers get
				for step := 1; step == 1 || outcomes[step-2][0] != ""; step++ {
					f := &failing{down: down}
					j.simulate(t, f, func(t *testing.T) {
						before = f.live(t, j.object)
						f.step, f.seen = step, 0
						err := command([]string{j.mode})
						f.step = 0
						got := f.live(t, j.object)
						outcomes = append(outcomes, [2]string{f.refused, got})
						// The next run completes a cleanup that an outage stops, but a refusal
						// needs a person. A run can publish the walks without a new hill index.
						if (err == nil) != (got != before && (down || f.refused == "" || strings.HasPrefix(f.refused, "PUT /hikes/hills-"))) {
							t.Errorf("%s failed, published: %t, run: %v", f.refused, got != before, err)
						}
						if err := command([]string{j.mode}); err != nil || f.live(t, j.object) == before {
							t.Errorf("the run after a failure of %s: %v", f.refused, err)
						}
					})
				}
				good := outcomes[len(outcomes)-1][1]
				if len(outcomes) == 1 || good == before {
					t.Fatalf("%d failures, and a good run published: %t", len(outcomes)-1, good != before)
				}
				for _, o := range outcomes {
					if o[1] != before && o[1] != good {
						t.Errorf("%s failed, and the readers get\n%s\nwant\n%s\nor\n%s", o[0], o[1], before, good)
					}
				}
			})
		}
	}
}

// cut is the status of a connection that ends in the middle of a good answer.
const cut = -1

// except is a site that gives another answer for the paths that have part.
func except(s site, part string, status int, body []byte) site {
	return func(path string) (int, []byte) {
		if !strings.Contains(path, part) {
			return s(path)
		}
		if status == cut {
			_, whole := s(path)
			return cut, whole[:len(whole)/2]
		}
		return status, body
	}
}

// A provider that fails, or that answers with something else than its data, does
// not change what the readers get, and the run gives an error.
func TestProviderFaultKeepsTheLastPublication(t *testing.T) {
	export := func(name, body string) []byte { return zipped(t, map[string]string{name: body}) }
	page := []byte("<html><p>We are busy. Come back later.</p></html>")
	byMode := jobs(t)
	for _, tc := range []struct {
		mode, path string // the faulty answer is for the paths that have this part
		status     int    // 0 is no connection
		body       []byte
		want       string
	}{
		{"catalogue", "", 0, nil, "no publishable routes fetched"},
		{"catalogue", "", 500, nil, "no publishable routes fetched"},
		{"catalogue", "", 200, page, "no publishable routes fetched"},
		{"catalogue", "/list", 200, page, "no publishable routes fetched"},
		{"catalogue", "/route", 200, page, "skipped more than half of route pages (2 of 2)"},
		{"catalogue", "/route", cut, nil, "skipped more than half of route pages (2 of 2)"},
		{"bootstrap", "", 0, nil, "no connection"},
		{"bootstrap", "/v/", cut, nil, "unexpected EOF"},
		{"bootstrap", "/v/", 200, page, "digest mismatch"},
		{"roadworks", "", 0, nil, "SRWR export request failed"},
		{"roadworks", "", 404, nil, "HTTP 404"},
		{"roadworks", "", cut, nil, "SRWR export read failed"},
		{"roadworks", "", 200, page, "not a zip archive"},
		{"roadworks", "", 200, export("CompletedActivities.csv", "Version\n"), "no CurrentActivities.csv"},
		{"roadworks", "", 200, export("CurrentActivities.csv", ""), "invalid SRWR activity"},
		{"roadworks", "", 200, export("CurrentActivities.csv", "Version\n00\n"), "missing SRWR column"},
		{"ukv", "", 0, nil, "no connection"},
		{"ukv", "", 500, nil, "HTTP 500"},
		{"ukv", "", 404, nil, "no complete UKV run in the past 12 hours"},
		{"ukv", "", 200, page, "not a CDF or HDF5 file"},
		{"ukv", "PT0000H00M-" + ukvOrography, 404, nil, "UKV orography missing"},
		{"ukv", "PT0002H00M-wind_gust", 0, nil, "UKV T+2 wind_gust_at_10m"},
		{"ukv", "PT0002H00M-wind_gust", 500, nil, "HTTP 500"},
		{"ukv", "PT0002H00M-wind_gust", cut, nil, "UKV T+2 wind_gust_at_10m: unexpected EOF"},
		{"ukv", "PT0002H00M-wind_gust", 200, page, "UKV T+2 wind_gust_at_10m"},
	} {
		t.Run(fmt.Sprintf("%s %s %d %s", tc.mode, tc.path, tc.status, tc.want), func(t *testing.T) {
			f := &failing{}
			byMode[tc.mode].simulate(t, f, func(t *testing.T) {
				before := f.live(t, byMode[tc.mode].object)
				for name, s := range f.sites {
					if name != "dobih.example" {
						f.sites[name] = except(s, tc.path, tc.status, tc.body)
					}
				}
				err := command([]string{tc.mode})
				if err == nil || !strings.Contains(err.Error(), tc.want) || f.live(t, byMode[tc.mode].object) != before {
					t.Errorf("run: %v, want %q; published: %t", err, tc.want, f.live(t, byMode[tc.mode].object) != before)
				}
				if tc.mode == "roadworks" && err != nil && strings.Contains(err.Error(), "://") {
					t.Errorf("the error shows an address, which can be signed: %v", err)
				}
			})
		})
	}
}

// The UKV job runs each hour, and a new run of the model comes every three hours. The
// job leaves the snapshot of a run alone, also when the provider then loses that run.
func TestUKVPublishesEachRunOnce(t *testing.T) {
	j, f := jobs(t)["ukv"], &failing{}
	j.simulate(t, f, func(t *testing.T) { // at 10:40, with the run of 09:00
		publish := func() string {
			t.Helper()
			if err := command([]string{"ukv"}); err != nil {
				t.Fatal(err)
			}
			return f.live(t, j.object)
		}
		first := publish()
		if !strings.Contains(first, `"run_at":"2026-12-21T09:00:00Z"`) {
			t.Fatal(first)
		}
		time.Sleep(time.Hour)
		if publish() != first {
			t.Error("the job published one run twice")
		}
		time.Sleep(time.Hour)
		for host, s := range f.sites { // S3 answers 403 for a file that is not there
			f.sites[host] = except(except(s, "/20261221T1200Z/", http.StatusForbidden, nil), "/20261221T0900Z/", http.StatusNotFound, nil)
		}
		if publish() != first {
			t.Error("an older run replaced the last one")
		}
	})
}

// bucketWith has a generation: a manifest and body, the walks that it names.
func bucketWith(bucket string, body []byte) map[string][]byte {
	key := fmt.Sprintf("walks-%x.json", sha256.Sum256(body))
	return map[string][]byte{bucket + "/" + key: body, bucket + "/latest.json": fmt.Appendf(nil, `{"walks":%q}`, key)}
}

// A job that cannot read the last generation gives an error and writes nothing.
func TestUnreadableGenerationStopsEachJob(t *testing.T) {
	const latest, payload = "/hikes/latest.json", "/hikes/walks-0.json"
	for _, j := range jobs(t) {
		if j.mode == "bootstrap" || j.mode == "roadworks" {
			continue // neither reads the walks
		}
		for want, objects := range map[string]map[string][]byte{
			"not found":             {},
			"invalid character":     {latest: []byte("<html>")},
			"object not found":      {latest: []byte(`{"walks":"walks-0.json"}`)},
			"digest mismatch":       {latest: []byte(`{"walks":"walks-0.json"}`), payload: []byte(`{"schema_version":2,"walks":[]}`)},
			"unexpected end":        bucketWith("/hikes", []byte(`{"schema_version":2,`)),
			"unsupported version 1": bucketWith("/hikes", []byte(`{"schema_version":1,"walks":[]}`)),
			"unsupported version 3": bucketWith("/hikes", []byte(`{"schema_version":3,"walks":[]}`)),
		} {
			if len(objects) == 0 && j.mode == "catalogue" {
				continue // it starts from nothing
			}
			f := &failing{}
			j.simulate(t, f, func(t *testing.T) {
				delete(f.objects, latest)
				maps.Copy(f.objects, objects)
				before := maps.Clone(f.objects)
				if err := command([]string{j.mode}); err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("%s: %v, want %q", j.mode, err, want)
				}
				if !maps.EqualFunc(before, f.objects, bytes.Equal) {
					t.Errorf("%s: %s, and the job wrote to the store", j.mode, want)
				}
			})
		}
	}
}

// Two jobs that change the generation can run at the same time. The second one starts
// from what the first one publishes, or it would undo it.
func TestJobsTakeTurns(t *testing.T) {
	store := &bucketStore{objects: bucketWith("hikes", snapshotOf(seedWalk))}
	useWriter(t, store, nil, nil)
	lock, err := os.Open(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	// A shared lock stops only a job that asks for the whole lock.
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_SH); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- run("prune") }()
	select {
	case err := <-done:
		t.Fatalf("the job did not wait: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	store.Lock()
	maps.Copy(store.objects, bucketWith("hikes", snapshotOf(seedWalk, strings.Replace(seedWalk, "kept", "newer", 1))))
	store.Unlock()
	lock.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var m manifest
	if err := json.Unmarshal(store.objects["hikes/latest.json"], &m); err != nil {
		t.Fatal(err)
	}
	if body := store.objects["hikes/"+m.Walks]; !bytes.Contains(body, []byte(`"id":"newer"`)) {
		t.Errorf("the second job published %s", body)
	}
}

// The file has only the whole daylight hours, and the connector reads the values
// that met.no gave, with the wind in km/h. An independent calculation gives
// sunrise at 08:47 UTC and sunset at 15:52 for these starts on 2 January 2000.
func TestPublishedForecast(t *testing.T) {
	names := [6]string{"air_temperature", "precipitation_amount", "wind_speed", "cloud_area_fraction", "fog_area_fraction", "cloud_area_fraction_low"}
	simulate(t, 3, func(t *testing.T, w *world) {
		var mu sync.Mutex
		given := map[string]map[int64][6]float64{} // by the latitude and the hour
		w.met = func(r *http.Request, _ int) (*http.Response, error) {
			if !strings.Contains(r.UserAgent(), "jomcgi.dev") {
				t.Errorf("met.no blocks a client that does not name itself: %q", r.UserAgent())
			}
			lat, lon := r.URL.Query().Get("lat"), r.URL.Query().Get("lon")
			if lon != "-4.0000" {
				t.Errorf("asked for a forecast at longitude %s, and each walk starts at -4", lon)
			}
			seed, err := strconv.ParseUint(strings.Replace(lat, ".", "", 1), 10, 64)
			if err != nil {
				return nil, err
			}
			rng := rand.New(rand.NewPCG(seed, 0))
			hours, series := map[int64][6]float64{}, []string{}
			for _, hour := range []int{1, 8, 9, 11, 12, 14, 15, 23} {
				at := time.Date(2000, 1, 2, hour, 0, 0, 0, time.UTC)
				v := [6]float64{rng.Float64()*30 - 10, rng.Float64() * 9, rng.Float64() * 30, rng.Float64() * 100, rng.Float64() * 100, rng.Float64() * 100}
				series = append(series, fmt.Sprintf(`{"time":%q,"data":{"instant":{"details":{%q:%f,%q:%f,%q:%f,%q:%f,%q:%f}},"next_1_hours":{"details":{%q:%f}}}}`,
					at.Format(time.RFC3339), names[0], v[0], names[2], v[2], names[3], v[3], names[4], v[4], names[5], v[5], names[1], v[1]))
				if hour > 8 && hour < 15 {
					hours[at.Unix()] = v
				}
			}
			mu.Lock()
			defer mu.Unlock()
			given[lat] = hours
			return reply(200, `{"properties":{"timeseries":[`+strings.Join(series, ",")+`]}}`), nil
		}
		if err := run("refresh"); err != nil {
			t.Fatal(err)
		}
		data := w.published(t)
		for i := range data.Walks { // the connector leaves out a walk without a name
			data.Walks[i].Name, data.Walks[i].URL = "Route", "https://www.walkhighlands.co.uk/route.shtml"
			if n := len(data.Walks[i].Hours); n != 4 {
				t.Errorf("walk %d has %d hours, and 4 of the forecast are whole daylight hours", i, n)
			}
		}
		body, err := json.Marshal(data)
		if err != nil {
			t.Fatal(err)
		}
		ds, err := walks.Parse(body, "fixture")
		if err != nil {
			t.Fatal(err)
		}
		for _, walk := range ds.Walks {
			want := given[fmt.Sprintf("%.4f", walk.Lat)]
			if len(walk.Hours) != 4 || len(want) != 4 {
				t.Fatalf("walk %s has %d hours of %d", walk.ID, len(walk.Hours), len(want))
			}
			for _, h := range walk.Hours {
				got, v := [6]float32{h.TempC, h.PrecipMM, h.WindKmh, h.CloudPct, h.FogPct, h.LowCloudPct}, want[h.Unix]
				v[2] *= 3.6
				for k, step := range [6]float64{.1, .1, .01, 1, 1, 1} {
					if diff := math.Abs(float64(got[k]) - v[k]); math.IsNaN(diff) || diff > step/2+1e-4 {
						t.Errorf("walk %s has %s %v at %d, and met.no gave %v", walk.ID, names[k], got[k], h.Unix, v[k])
					}
				}
			}
		}
	})
}
