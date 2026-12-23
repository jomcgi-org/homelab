package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

// bucketStore is an S3 endpoint that holds its objects in memory.
type bucketStore struct {
	sync.Mutex
	objects map[string][]byte
}

func (s *bucketStore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.Lock()
	defer s.Unlock()
	path := strings.TrimPrefix(r.URL.Path, "/")
	switch {
	case r.Method == http.MethodPut:
		s.objects[path], _ = io.ReadAll(r.Body)
	case r.Method == http.MethodGet && r.URL.Query().Has("list-type"):
		type object struct{ Key string }
		var list struct {
			XMLName  xml.Name `xml:"ListBucketResult"`
			Contents []object
		}
		for key := range s.objects {
			if name, ok := strings.CutPrefix(key, path); ok {
				list.Contents = append(list.Contents, object{name})
			}
		}
		xml.NewEncoder(w).Encode(list)
	case r.Method == http.MethodGet && s.objects[path] != nil:
		w.Header().Set("ETag", fmt.Sprintf(`"%x"`, sha256.Sum256(s.objects[path])))
		w.Write(s.objects[path])
	default:
		http.NotFound(w, r)
	}
}

// site answers one host of a test client.
type site func(path string) (int, []byte)

type hosts map[string]site

func (h hosts) RoundTrip(r *http.Request) (*http.Response, error) {
	answer, ok := h[r.URL.Host]
	if !ok {
		return nil, fmt.Errorf("unexpected host %s", r.URL.Host)
	}
	status, body := answer(r.URL.Path)
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(body)), Request: r}, nil
}

// useWriter points run at a store and at the three public sites. dobih is the
// archive that the chart pins.
func useWriter(t *testing.T, store http.Handler, dobih []byte, answers hosts) {
	t.Helper()
	srv := httptest.NewServer(store)
	t.Cleanup(srv.Close)
	for name, value := range map[string]string{
		"AWS_ENDPOINT_URL": srv.URL, "AWS_ACCESS_KEY_ID": "id", "AWS_SECRET_ACCESS_KEY": "key", "BUCKET": "hikes",
		"STATE_AWS_ACCESS_KEY_ID": "id", "STATE_AWS_SECRET_ACCESS_KEY": "key", "STATE_BUCKET": "hikes-state",
		"SEED_URL": "https://site.example/data/hikes/latest.json", "HIKES_HILLS_ENABLED": "true",
		"HIKES_DOBIH_URL": "https://dobih.example/hillcsv.zip", "HIKES_DOBIH_VERSION": "18.6",
		"HIKES_DOBIH_SHA256": fmt.Sprintf("%x", sha256.Sum256(dobih)),
	} {
		t.Setenv(name, value)
	}
	savedClient, savedLock, savedDelay := client, lockPath, pageDelay
	t.Cleanup(func() { client, lockPath, pageDelay = savedClient, savedLock, savedDelay })
	client, lockPath, pageDelay = &http.Client{Transport: answers}, t.TempDir(), 0
}

const seedWalk = `{"id":"kept","name":"Ben Nevis","url":"https://www.walkhighlands.co.uk/fortwilliam/bennevis.shtml","lat":56.8,"lon":-5.07,"distance_km":17,"ascent_m":1352,"duration_h":8,"forecast_fetched_at":"2026-12-23T07:00:00Z","hours":[[4102444800,1,2,3,4,5,6]]}`

func snapshotOf(walks ...string) []byte {
	return []byte(`{"schema_version":2,"generated_at":"2026-12-23T07:00:00Z","fetched_at":"2026-12-23T07:00:00Z","walks":[` + strings.Join(walks, ",") + `]}`)
}

// siteCopy is the jomcgi.dev copy of one snapshot.
func siteCopy(body []byte) site {
	path := fmt.Sprintf("/data/hikes/v/walks-%x.json", sha256.Sum256(body))
	path = path[:len("/data/hikes/v/walks-")+12] + ".json"
	return func(asked string) (int, []byte) {
		if asked == path {
			return http.StatusOK, body
		}
		return http.StatusOK, []byte(`{"files":{"walks":"` + path + `"}}`)
	}
}

func refuse(string) (int, []byte) { return http.StatusForbidden, nil }

// The hook restores a lost bucket from the seed and adds a missing hill index.
// It never reads WalkHighlands, which refused the writer on 2026-12-23. DoBIH
// puts a new release at the same URL, so a changed archive must not stop it.
func TestGenerations(t *testing.T) {
	var archive bytes.Buffer
	zw := zip.NewWriter(&archive)
	f, err := zw.Create("DoBIH_v18_6.csv")
	if err != nil {
		t.Fatal(err)
	}
	io.WriteString(f, "Number,Name,Country,Classification,Metres,Latitude,Longitude\n278,Ben Nevis,S,M,1344.5,56.79685,-5.00351\n")
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	pages := map[string]string{
		"/":                `<div id="choosearea"><p class="cell"><a href="/area/">Area</a></p></div>`,
		"/area/":           `<div id="arealist"><p class="cell"><a href="/area/part.shtml">Part</a></p></div>`,
		"/area/part.shtml": `<table class="walktable table1"><tr><td><a href="/area/new.shtml">New</a></td></tr></table>`,
		"/area/new.shtml":  strings.Replace(routeFixture, `href="/route"`, `href="https://www.walkhighlands.co.uk/area/new.shtml"`, 1),
	}
	open := func(path string) (int, []byte) { return http.StatusOK, []byte(pages[path]) }
	pinned := func(string) (int, []byte) { return http.StatusOK, archive.Bytes() }
	released := func(string) (int, []byte) { return http.StatusOK, []byte("another archive") }

	// The stored generation has one walk more than the seed.
	stored := snapshotOf(seedWalk, strings.NewReplacer(`"kept"`, `"newer"`, "bennevis", "newer").Replace(seedWalk))
	storedKey := fmt.Sprintf("walks-%x.json", sha256.Sum256(stored))
	generation := func(hills string) map[string][]byte {
		return map[string][]byte{
			"hikes/" + storedKey: stored,
			"hikes/latest.json":  []byte(`{"walks":"` + storedKey + `"` + hills + `}`),
			"hikes/hills-1.json": []byte("{}"),
		}
	}
	lost, unindexed, indexed := map[string][]byte{}, generation(""), generation(`,"hills":"hills-1.json"`)

	const (
		none = iota
		last
		fresh
	)
	for _, tc := range []struct {
		name, mode    string
		walkhighlands site
		dobih         site
		bucket        map[string][]byte
		ids           string // of the published walks, or "" for an error
		hills         int
	}{
		{"the seed restores a lost bucket", "bootstrap", nil, pinned, lost, "kept", fresh},
		{"a changed archive does not stop the restore", "bootstrap", nil, released, lost, "kept", none},
		{"a generation gets its hill index", "bootstrap", nil, pinned, unindexed, "kept newer", fresh},
		{"a changed archive does not stop a sync", "bootstrap", nil, released, unindexed, "kept newer", none},
		{"a complete generation stays", "bootstrap", nil, nil, indexed, "kept newer", last},
		{"the monthly catalogue adds a route", "catalogue", open, pinned, indexed, "kept new newer", fresh},
		{"the monthly catalogue starts from nothing", "catalogue", open, pinned, lost, "new", fresh},
		{"the monthly catalogue keeps the last hill index", "catalogue", open, released, indexed, "kept new newer", last},
		{"the monthly catalogue reports a refusal", "catalogue", refuse, pinned, indexed, "", last},
		{"the monthly catalogue reports a missing hill index", "catalogue", open, released, unindexed, "", none},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &bucketStore{objects: maps.Clone(tc.bucket)}
			before := string(store.objects["hikes/latest.json"])
			answers := hosts{"site.example": siteCopy(snapshotOf(seedWalk))}
			if tc.walkhighlands != nil {
				answers["www.walkhighlands.co.uk"] = tc.walkhighlands
			}
			if tc.dobih != nil {
				answers["dobih.example"] = tc.dobih
			}
			// A request to a host without an answer is an error.
			asked := map[string]bool{}
			for host, answer := range answers {
				answers[host] = func(path string) (int, []byte) {
					asked[host] = true
					return answer(path)
				}
			}
			useWriter(t, store, archive.Bytes(), answers)

			var err error
			lines := warned(func() { err = run(tc.mode) })
			kept := tc.ids != "" && tc.dobih != nil && tc.hills != fresh
			if strings.Contains(lines, `msg="no new hill index"`) != kept {
				t.Errorf("the log agent exports %q", lines)
			}
			if tc.ids == "" {
				if err == nil || string(store.objects["hikes/latest.json"]) != before {
					t.Fatalf("error %v, manifest %s; want an error and the last manifest", err, store.objects["hikes/latest.json"])
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if want := tc.mode == "bootstrap" && before == ""; asked["site.example"] != want {
				t.Errorf("asked for the seed: %v, want %v", !want, want)
			}
			var m manifest
			if err := json.Unmarshal(store.objects["hikes/latest.json"], &m); err != nil {
				t.Fatal(err)
			}
			var data snapshot
			if err := json.Unmarshal(store.objects["hikes/"+m.Walks], &data); err != nil {
				t.Fatal(err)
			}
			var ids []string
			for _, w := range data.Walks {
				if w.URL == "https://www.walkhighlands.co.uk/area/new.shtml" {
					ids = append(ids, "new")
					continue
				}
				ids = append(ids, w.ID)
				if len(w.Hours) != 1 || w.Fetched == nil {
					t.Errorf("walk %s lost its forecast: %+v", w.ID, w)
				}
			}
			slices.Sort(ids)
			if got := strings.Join(ids, " "); got != tc.ids {
				t.Errorf("published walks %q, want %q", got, tc.ids)
			}
			hills := fresh
			switch {
			case m.Hills == "":
				hills = none
			case m.Hills == "hills-1.json":
				hills = last
			case store.objects["hikes/"+m.Hills] == nil:
				t.Errorf("the manifest names %s, which is not in the bucket", m.Hills)
			}
			if hills != tc.hills {
				t.Errorf("hill index %q, want kind %d", m.Hills, tc.hills)
			}
			if tc.mode == "bootstrap" && before != "" && m.Hills == "hills-1.json" && string(store.objects["hikes/latest.json"]) != before {
				t.Errorf("the hook replaced a complete generation with %s", store.objects["hikes/latest.json"])
			}
		})
	}
}

// Only an empty bucket gets the seed. After an error from the store, the seed
// could replace a newer generation.
func TestStoreErrorDoesNotSeed(t *testing.T) {
	const latest = `{"walks":"walks-1.json"}`
	for reads := range 2 {
		store := &bucketStore{objects: map[string][]byte{"hikes/latest.json": []byte(latest)}}
		seeds := 0
		useWriter(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet && r.URL.Path == "/hikes/latest.json" {
				if reads--; reads < 0 {
					w.WriteHeader(http.StatusForbidden)
					return
				}
			}
			store.ServeHTTP(w, r)
		}), nil, hosts{"dobih.example": refuse, "site.example": func(path string) (int, []byte) {
			seeds++
			return siteCopy(snapshotOf(seedWalk))(path)
		}})
		if err := run("bootstrap"); err == nil || seeds != 0 || string(store.objects["hikes/latest.json"]) != latest {
			t.Errorf("error %v, %d seed reads, manifest %s", err, seeds, store.objects["hikes/latest.json"])
		}
	}
}

func TestSeedFailurePublishesNothing(t *testing.T) {
	for name, answer := range map[string]site{
		"no copy":  func(string) (int, []byte) { return http.StatusNotFound, nil },
		"no walks": siteCopy(snapshotOf()),
	} {
		store := &bucketStore{objects: map[string][]byte{}}
		useWriter(t, store, nil, hosts{"dobih.example": refuse, "site.example": answer})
		if err := run("bootstrap"); err == nil || len(store.objects) != 0 {
			t.Errorf("%s: error %v, %d objects", name, err, len(store.objects))
		}
	}
}
