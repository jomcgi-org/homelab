package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// route is one crawled page. Its ID is the ID of its start point, as page sets it.
func route(url string, lat, lon float64) walk {
	w := walk{URL: url, Name: url, Lat: lat, Lon: lon, Distance: 5, Ascent: 100, Duration: 2}
	w.ID = startID(w)
	return w
}

func withForecast(w walk, fetched time.Time) walk {
	temp := w.Lat
	w.Fetched, w.Hours = &fetched, [][7]*float64{{&temp}}
	return w
}

func urlsAndIDs(walks []walk) map[string][]string {
	got := map[string][]string{}
	for _, w := range walks {
		got[w.URL] = append(got[w.URL], w.ID)
	}
	return got
}

// The published IDs come from this scheme. Another format gives each walk a new
// ID, and the snapshot of the summit forecasts then has no walk that matches.
func TestPublishedID(t *testing.T) {
	w := walk{URL: "https://www.walkhighlands.co.uk/lochlomond/ben-lomond.shtml", Lat: 56.1525, Lon: -4.6431}
	if got := startID(w); got != "9b63e239-91f0-5695-8320-58cf5eda64d6" {
		t.Fatalf("Ben Lomond has ID %s", got)
	}
	moved := w
	moved.Lat = 56.1526
	if sharedStartID(w) == startID(w) || sharedStartID(w) == sharedStartID(moved) {
		t.Fatal("the ID of a shared start does not name both the point and the route")
	}
}

func TestMergeRouteIdentity(t *testing.T) {
	fetched := time.Date(2026, 12, 9, 23, 40, 0, 0, time.UTC)
	const park, layby = 56.6029, 56.6069
	short, long := route("short", park, -4), route("long", park, -4)
	shared := sharedStartID(long)
	for _, tc := range []struct {
		name   string
		before []walk
		crawl  crawl
		want   map[string][]string
	}{
		{
			"two routes from one car park both stay, and the known one keeps its ID",
			[]walk{short},
			crawl{routes: []walk{long, short}},
			map[string][]string{"short": {short.ID}, "long": {shared}},
		},
		{
			"a route that moved leaves its old position",
			[]walk{route("short", layby, -4)},
			crawl{routes: []walk{short}},
			map[string][]string{"short": {short.ID}},
		},
		{
			"a route in the snapshot twice stays once, at its present position",
			[]walk{route("short", layby, -4), short},
			crawl{routes: []walk{short}},
			map[string][]string{"short": {short.ID}},
		},
		{
			"a route whose page failed keeps its ID when another route starts there",
			[]walk{short},
			crawl{routes: []walk{long}, listed: map[string]bool{"short": true, "long": true}},
			map[string][]string{"short": {short.ID}, "long": {shared}},
		},
		{
			"a page with a new address replaces the old one",
			[]walk{short},
			crawl{routes: []walk{long}, listed: map[string]bool{"long": true}},
			map[string][]string{"long": {short.ID}},
		},
		{
			"an incomplete list removes nothing",
			[]walk{short},
			crawl{routes: []walk{long}},
			map[string][]string{"short": {short.ID}, "long": {shared}},
		},
		{
			"a route that the site no longer lists stays",
			[]walk{short},
			crawl{routes: []walk{route("other", 58, -5)}, listed: map[string]bool{"other": true}},
			map[string][]string{"short": {short.ID}, "other": {route("other", 58, -5).ID}},
		},
		{
			"a new route takes the point that another route left",
			[]walk{short},
			crawl{routes: []walk{long, route("short", layby, -4)}},
			map[string][]string{"short": {route("short", layby, -4).ID}, "long": {long.ID}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := snapshot{}
			for _, w := range tc.before {
				data.Walks = append(data.Walks, withForecast(w, fetched))
			}
			merge(&data, tc.crawl)
			if got := urlsAndIDs(data.Walks); !maps.EqualFunc(got, tc.want, slices.Equal) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

// TestMergeProperties follows a site through random months. Routes appear, move,
// change address and go away, pages fail, and routes share start points.
func TestMergeProperties(t *testing.T) {
	log.SetOutput(io.Discard)
	defer log.SetOutput(os.Stderr)
	for seed := range uint64(500) {
		rng := rand.New(rand.NewPCG(seed, 1))
		point := func() (float64, float64) { return 56 + float64(rng.IntN(4)), -4 }
		clock := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		var data snapshot
		// The first snapshot has the old scheme's faults: one route at two points.
		for i := range rng.IntN(5) {
			lat, lon := point()
			w := route(fmt.Sprintf("r%d", rng.IntN(3)), lat, lon)
			if rng.IntN(2) == 0 {
				w.SummitNames = &[]string{"Peak of " + w.URL}
			}
			if !slices.ContainsFunc(data.Walks, func(o walk) bool { return o.ID == w.ID }) {
				data.Walks = append(data.Walks, withForecast(w, clock.Add(time.Duration(i)*time.Hour)))
			}
		}
		site := map[string]walk{}
		for month := range 6 {
			for range 1 + rng.IntN(4) {
				url := fmt.Sprintf("r%d", rng.IntN(7))
				if rng.IntN(4) == 0 {
					delete(site, url)
					continue
				}
				lat, lon := point()
				site[url] = route(url, lat, lon)
			}
			listed := map[string]bool{}
			var pages []walk
			for url, w := range site {
				listed[url] = true
				if rng.IntN(3) > 0 {
					pages = append(pages, w)
				}
			}
			if rng.IntN(3) == 0 {
				listed = nil
			}
			before := slices.Clone(data.Walks)
			merge(&data, crawl{routes: pages, listed: listed})
			check(t, seed, month, before, data.Walks, pages, listed)

			again := snapshot{Walks: slices.Clone(before)}
			rng.Shuffle(len(again.Walks), func(i, j int) { again.Walks[i], again.Walks[j] = again.Walks[j], again.Walks[i] })
			rng.Shuffle(len(pages), func(i, j int) { pages[i], pages[j] = pages[j], pages[i] })
			merge(&again, crawl{routes: pages, listed: listed})
			if !reflect.DeepEqual(byID(again.Walks), byID(data.Walks)) {
				t.Fatalf("seed %d month %d: the order of the walks or the pages changed the result", seed, month)
			}
			merge(&again, crawl{routes: pages, listed: listed})
			if !reflect.DeepEqual(byID(again.Walks), byID(data.Walks)) {
				t.Fatalf("seed %d month %d: a second merge of one crawl changed the result", seed, month)
			}

			clock = clock.AddDate(0, 1, 0)
			for i := range data.Walks {
				if rng.IntN(4) > 0 {
					data.Walks[i] = withForecast(data.Walks[i], clock)
				}
			}
		}
	}
}

func byID(walks []walk) map[string]walk {
	m := map[string]walk{}
	for _, w := range walks {
		m[w.ID] = w
	}
	return m
}

func check(t *testing.T, seed uint64, month int, before, after, pages []walk, listed map[string]bool) {
	t.Helper()
	fail := func(format string, args ...any) {
		t.Helper()
		t.Fatalf("seed %d month %d: %s\nbefore %v\npages %v\nlisted %v\nafter %v", seed, month, fmt.Sprintf(format, args...), urlsAndIDs(before), urlsAndIDs(pages), listed, urlsAndIDs(after))
	}
	if len(byID(after)) != len(after) {
		fail("two walks have one ID")
	}
	crawled := map[string]walk{}
	for _, w := range pages {
		crawled[w.URL] = w
	}
	count := map[string]int{}
	for _, w := range after {
		count[w.URL]++
		p, ok := crawled[w.URL]
		if !ok {
			continue
		}
		if start(w) != start(p) {
			fail("%s is not at its crawled start", w.URL)
		}
		if w.ID != startID(w) && w.ID != sharedStartID(w) {
			fail("%s has an ID from neither scheme", w.URL)
		}
		// These pages have no summit list, so a route keeps its own names.
		named := slices.ContainsFunc(before, func(o walk) bool { return o.URL == w.URL && o.SummitNames != nil })
		if named != (w.SummitNames != nil) || named && (*w.SummitNames)[0] != "Peak of "+w.URL {
			fail("%s has the summit names %v", w.URL, w.SummitNames)
		}
		var latest *time.Time
		for _, o := range before {
			if start(o) == start(w) && o.Fetched != nil && (latest == nil || o.Fetched.After(*latest)) {
				latest = o.Fetched
			}
		}
		if !reflect.DeepEqual(w.Fetched, latest) {
			fail("%s has the forecast of %v, want %v", w.URL, w.Fetched, latest)
		}
	}
	for url := range crawled {
		if count[url] != 1 {
			fail("%s is there %d times", url, count[url])
		}
	}
	now := byID(after)
	for _, o := range before {
		p, read := crawled[o.URL]
		same, there := now[o.ID]
		if read {
			if start(p) == start(o) && (!there || same.URL != o.URL) {
				fail("%s did not move but lost its ID", o.URL)
			}
			continue
		}
		if there && same.URL == o.URL {
			if !reflect.DeepEqual(same, o) {
				fail("%s changed without a page", o.URL)
			}
			continue
		}
		replaced := slices.ContainsFunc(pages, func(p walk) bool { return start(p) == start(o) })
		if listed == nil || listed[o.URL] || !replaced {
			fail("%s went away", o.URL)
		}
	}
}

// Two routes from one car park get the same forecast. The writer drops the
// hours that passed in place, so each route needs its own list.
func TestRoutesFromOneStartKeepTheirForecast(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Hour)
	first, second := route("first", 57, -5), route("second", 57, -5)
	known := first
	known.Fetched = &now
	for i := range 4 {
		at, temp := float64(now.Add(time.Duration(i-1)*time.Hour).Unix()), float64(i+1)
		known.Hours = append(known.Hours, [7]*float64{&at, &temp})
	}
	data := snapshot{Walks: []walk{known}}
	merge(&data, crawl{routes: []walk{first, second}})
	var body bytes.Buffer
	if err := encode(&body, data, now); err != nil {
		t.Fatal(err)
	}
	var got snapshot
	if err := json.Unmarshal(body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Walks) != 2 {
		t.Fatalf("got %d walks", len(got.Walks))
	}
	for _, w := range got.Walks {
		var temps []float64
		for _, h := range w.Hours {
			temps = append(temps, *h[1])
		}
		if !slices.Equal(temps, []float64{2, 3, 4}) {
			t.Errorf("%s has the temperatures %v, want 2 3 4", w.URL, temps)
		}
	}
}

func siteFixture(routes int) func(string) string {
	return func(address string) string {
		switch address {
		case "https://www.walkhighlands.co.uk/":
			return `<div id="choosearea" class="cell"><a href="/area">Area</a></div>`
		case "https://www.walkhighlands.co.uk/area":
			return `<div id="arealist" class="cell"><a href="/list">List</a></div>`
		case "https://www.walkhighlands.co.uk/list":
			var body strings.Builder
			body.WriteString(`<table class="walktable table1">`)
			for i := range routes {
				fmt.Fprintf(&body, `<tr><td><a href="/route%d">Route</a></td></tr>`, i)
			}
			return body.String() + "</table>"
		}
		return strings.Replace(routeFixture, `href="/route"`, `href="`+address+`"`, 1)
	}
}

func TestCrawlKeepsRoutesFromOneStart(t *testing.T) {
	body := siteFixture(3)
	got, err := crawlCatalogue(func(address string, consume func(io.Reader) error) error {
		return consume(strings.NewReader(body(address)))
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.routes) != 3 || len(got.listed) != 3 {
		t.Fatalf("got %d routes and %d listed, want 3 and 3", len(got.routes), len(got.listed))
	}
	var data snapshot
	merge(&data, got)
	if len(byID(data.Walks)) != 3 {
		t.Fatalf("three routes from one car park became %v", urlsAndIDs(data.Walks))
	}
}

func TestCrawlKnowsAnIncompleteList(t *testing.T) {
	body := siteFixture(3)
	for _, tc := range []struct {
		failing, page string
		wantListed    bool
	}{
		{"/list", "", false},
		{"/list", "<p>A new layout, so the crawl finds no link.</p>", false},
		{"/route1", "", true},
	} {
		// A second list keeps the crawl going when the first one fails.
		got, err := crawlCatalogue(func(address string, consume func(io.Reader) error) error {
			page := body(address)
			switch {
			case address == "https://www.walkhighlands.co.uk/area":
				page = `<div id="arealist" class="cell"><a href="/list">List</a><a href="/list2">List 2</a></div>`
			case strings.HasSuffix(address, "/list2"):
				page = body("https://www.walkhighlands.co.uk/list")
			}
			if strings.HasSuffix(address, tc.failing) {
				if tc.page == "" {
					return httpStatus(http.StatusBadGateway)
				}
				page = tc.page
			}
			return consume(strings.NewReader(page))
		}, 0)
		if err != nil {
			t.Fatal(err)
		}
		if (got.listed != nil) != tc.wantListed {
			t.Errorf("%s failed: listed %v, want complete %v", tc.failing, got.listed, tc.wantListed)
		}
		if tc.wantListed && !got.listed["https://www.walkhighlands.co.uk"+tc.failing] {
			t.Errorf("a route whose page failed is not in the list: %v", got.listed)
		}
	}
}

func TestCrawlListsTheCanonicalURLOfAnIncompletePage(t *testing.T) {
	body := siteFixture(3)
	const canonical = "https://www.walkhighlands.co.uk/route-one"
	got, err := crawlCatalogue(func(address string, consume func(io.Reader) error) error {
		page := body(address)
		if strings.HasSuffix(address, "/route1") {
			page = `<link rel="canonical" href="` + canonical + `"><h1 class="wtitle">No facts</h1>`
		}
		return consume(strings.NewReader(page))
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.routes) != 2 || !got.listed[canonical] {
		t.Fatalf("got %d routes, listed %v", len(got.routes), got.listed)
	}
}

// A list can link the old address of a page after the page has a new one.
func TestCrawlFollowsAPageToItsNewAddress(t *testing.T) {
	body := siteFixture(3)
	const old, moved = "https://www.walkhighlands.co.uk/route1", "https://www.walkhighlands.co.uk/route-one"
	pages := func(canonical string) crawl {
		got, err := crawlCatalogue(func(address string, consume func(io.Reader) error) error {
			return consume(strings.NewReader(strings.Replace(body(address), `rel="canonical" href="`+old+`"`, `rel="canonical" href="`+canonical+`"`, 1)))
		}, 0)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	var data snapshot
	merge(&data, pages(old))
	merge(&data, pages(moved))
	got := urlsAndIDs(data.Walks)
	if len(data.Walks) != 3 || len(got[old]) != 0 || len(got[moved]) != 1 {
		t.Fatalf("the snapshot has %v", got)
	}
}

func TestCrawlStopsWhenRefused(t *testing.T) {
	const routes, served = 40, 25
	for _, tc := range []struct {
		status int
		stop   bool
	}{
		{http.StatusForbidden, true},
		{http.StatusTooManyRequests, true},
		{http.StatusNotFound, false},
		{http.StatusBadGateway, false},
	} {
		body := siteFixture(routes)
		requests := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if requests++; requests > 3+served {
				w.WriteHeader(tc.status)
				return
			}
			io.WriteString(w, body("https://www.walkhighlands.co.uk"+r.URL.Path))
		}))
		_, err := crawlCatalogue(func(address string, consume func(io.Reader) error) error {
			return fetch(srv.URL+strings.TrimPrefix(address, "https://www.walkhighlands.co.uk"), consume)
		}, 0)
		srv.Close()
		if (err != nil) != tc.stop {
			t.Errorf("HTTP %d: error %v, want a stop %v", tc.status, err, tc.stop)
		}
		want := 3 + routes
		if tc.stop {
			want = 3 + served + 5
			if !errors.Is(err, httpStatus(tc.status)) {
				t.Errorf("HTTP %d: error %v does not name the status", tc.status, err)
			}
		}
		if requests != want {
			t.Errorf("HTTP %d: %d requests, want %d", tc.status, requests, want)
		}
	}
}

// A rate limit of 100 delays ends during the waits after the first refusals.
func TestCrawlOutlastsARateLimit(t *testing.T) {
	const delay = time.Millisecond
	body, requests := siteFixture(20), 0
	var until time.Time
	got, err := crawlCatalogue(func(address string, consume func(io.Reader) error) error {
		if requests++; requests == 10 {
			until = time.Now().Add(100 * delay)
		}
		if time.Now().Before(until) {
			return httpStatus(http.StatusTooManyRequests)
		}
		return consume(strings.NewReader(body(address)))
	}, delay)
	if err != nil {
		t.Fatal(err)
	}
	if requests != 23 || len(got.routes) < 23-3-refusalLimit {
		t.Fatalf("%d requests gave %d routes", requests, len(got.routes))
	}
}

func TestScatteredRefusalsDoNotStopTheCrawl(t *testing.T) {
	body, page := siteFixture(40), 0
	got, err := crawlCatalogue(func(address string, consume func(io.Reader) error) error {
		if page++; page > 3 && page%refusalLimit != 0 && page%2 == 0 {
			return httpStatus(http.StatusForbidden)
		}
		return consume(strings.NewReader(body(address)))
	}, 0)
	if err != nil || len(got.routes) < 20 {
		t.Fatalf("got %d routes, error %v", len(got.routes), err)
	}
}

func TestRouteHours(t *testing.T) {
	for text, want := range map[string]float64{
		"3 - 3½ hours":        3.5,
		"3 to 3.5 hours":      3.5,
		"45 minutes":          0.75,
		"1 hour 30 minutes":   1.5,
		"1 day":               8,
		"2 days":              48, // two days with a night, so no single day holds it
		"1½ days":             36,
		"6 - 8 hours / 1 day": 8,
		"":                    0,
	} {
		if got := hours(text); got != want {
			t.Errorf("hours(%q) = %v, want %v", text, got, want)
		}
	}
}

func TestRouteDistance(t *testing.T) {
	for text, want := range map[string]float64{
		"10½km (6½ miles)":        10.5,
		"10½ km":                  10.5,
		"¾ km":                    0.75,
		"11.75km\u00a0(7¼ miles)": 11.75,
		"9km":                     9,
	} {
		_, got, err := page(strings.NewReader(strings.Replace(routeFixture, "5 km", text, 1)), nil, 3)
		if err != nil || got.Distance != want {
			t.Errorf("%q gives %v km and error %v, want %v km", text, got.Distance, err, want)
		}
	}
}
