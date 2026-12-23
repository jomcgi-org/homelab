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
	"net/url"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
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
	// The hub wrote a whole number of degrees as 55.0.
	if got := startID(walk{Lat: 55, Lon: -3}); got != "19f62c13-f4c4-524f-ba00-f08f339c919e" {
		t.Fatalf("the start at 55, -3 has ID %s", got)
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
	for link, listed := range map[string]string{`<link rel="canonical" href="` + canonical + `">`: canonical, "": "https://www.walkhighlands.co.uk/route1"} {
		got, err := crawlCatalogue(func(address string, consume func(io.Reader) error) error {
			page := body(address)
			if strings.HasSuffix(address, "/route1") {
				page = link + `<h1 class="wtitle">No facts</h1>`
			}
			return consume(strings.NewReader(page))
		}, 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(got.routes) != 2 || !got.listed[listed] {
			t.Fatalf("got %d routes, listed %v, want %s", len(got.routes), got.listed, listed)
		}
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

// Each level of the crawl follows only the links of its own list, on the same site
// and over HTTPS. The other links lead to search pages, shops and maps.
func TestIndexPageLinks(t *testing.T) {
	base, err := url.Parse("https://www.walkhighlands.co.uk/skye/")
	if err != nil {
		t.Fatal(err)
	}
	const areas, lists, routes = `<div id="choosearea"><p class="cell"><a href="%s">`, `<div id="arealist"><p class="cell"><a href="%s">`, `<table class="walktable table1"><tr> <td> <a href="%s">`
	for _, tc := range []struct {
		level      int
		html, href string
		followed   bool
	}{
		{0, areas, "/arran/", true},
		{0, areas, "/arran/goatfell.shtml", false},
		{0, areas, "/search.php", false},
		{0, areas, "", false},
		{0, `<div id="choosearea"><p><a href="%s">`, "/arran/", false},
		{0, `<div id="news"><p class="cell"><a href="%s">`, "/arran/", false},
		{0, lists, "/arran/", false},
		{1, lists, "/skye/north.shtml", true},
		{1, lists, "/skye/map.php", false},
		{1, `<div id="arealist"><p><a href="%s">`, "/skye/north.shtml", false},
		{1, `<div id="news"><p class="cell"><a href="%s">`, "/skye/north.shtml", false},
		{1, areas, "/skye/north.shtml", false},
		{2, routes, "/skye/quiraing.shtml", true},
		{2, `<table class="walktable table1"><tr><td>Quiraing</td><td><a href="%s">`, "/skye/quiraing.shtml", false},
		{2, `<table class="walktable"><tr><td><a href="%s">`, "/skye/quiraing.shtml", false},
		{2, `<table class="table1"><tr><td><a href="%s">`, "/skye/quiraing.shtml", false},
		{2, routes, "https://www.walkhighlands.co.uk/skye/quiraing.shtml", true},
		{2, routes, "http://www.walkhighlands.co.uk/skye/quiraing.shtml", false},
		{2, routes, "https://shop.walkhighlands.co.uk/skye/quiraing.shtml", false},
		{2, routes, "https://www.walkhighlands.co.uk:port/", false},
	} {
		want := []string{}
		if tc.followed {
			want = append(want, "https://www.walkhighlands.co.uk"+strings.TrimPrefix(tc.href, "https://www.walkhighlands.co.uk"))
		}
		document := fmt.Sprintf(tc.html, tc.href)
		if got, _, err := page(strings.NewReader(document), base, tc.level); err != nil || !slices.Equal(got, want) {
			t.Errorf("level %d follows %q in %s, error %v, want %q", tc.level, got, document, err, want)
		}
	}
	// A list can name the pages relative to its own address.
	if got, _, err := page(strings.NewReader(fmt.Sprintf(routes, "quiraing.shtml")), base, 2); err != nil || !slices.Equal(got, []string{"https://www.walkhighlands.co.uk/skye/quiraing.shtml"}) {
		t.Errorf("a relative link leads to %q, error %v", got, err)
	}
}

// Pages of both layouts with their parts in random order, some of them missing and
// some of them for another purpose. The route has the values that the page was made
// from, or the error names exactly the parts that are not there.
func TestRoutePageParts(t *testing.T) {
	t.Setenv("HIKES_HILLS_ENABLED", "true")
	for seed := range uint64(400) {
		rng := rand.New(rand.NewPCG(seed, 0))
		pick := func(values ...string) string { return values[rng.IntN(len(values))] }
		want := walk{
			Name: "Càrn Mairg & Creag Mhòr", URL: "https://www.walkhighlands.co.uk/perthshire/carn-mairg.shtml",
			Lat: 54 + float64(rng.IntN(700001))/1e5, Lon: -float64(rng.IntN(900001)) / 1e5,
			Distance: float64(1+rng.IntN(160)) / 4, Ascent: rng.IntN(2500), Duration: float64(1+rng.IntN(24)) / 2,
		}
		want.ID = startID(want)
		mixed := strings.TrimPrefix(fmt.Sprint(int(want.Distance))+[]string{"", "¼", "½", "¾"}[int(want.Distance*4)%4], "0")
		distance := pick(fmt.Sprintf("%gkm&nbsp;<wbr>(%.2f miles)", want.Distance, want.Distance/1.609), fmt.Sprintf("%g km", want.Distance), mixed+"km", mixed+" km")
		clock := fmt.Sprintf("%g", want.Duration)
		if half := strings.TrimSuffix(clock, ".5"); half != clock {
			clock = pick(clock, half+"½")
		}
		duration := pick("", "0.25 - ", "15 minutes - ", "¼ to ") + clock + pick(" hours", " hrs", "hours", " Hours", " hours / 3 days", " hours or 3 days")
		ascent := fmt.Sprintf("%d", want.Ascent) + pick("m", " m", " metres (300 feet)")

		// Each part is the field that it gives and its markup. A part without a field is noise.
		current := rng.IntN(2) == 0
		parts := [][2]string{
			{"distance", "<dt>Distance</dt><dd>" + distance + "</dd>"},
			{"time", "<dt>Time</dt><dd>" + duration + "</dd>"},
			{"ascent", "<dt>Ascent</dt><dd>" + ascent + "</dd>"},
			{"", "<dt>Terrain</dt><dd>Bog for 3 km after 2 hours, then a 90 m descent</dd>"},
			{"", "<dt>Distance"},
		}
		title := `<h1 class="wtitle">`
		if current {
			parts = [][2]string{
				{"distance", `<div class="distance"><h2>Distance</h2><div><b>` + distance + "</b></div></div>"},
				{"time", `<div class="time"><h2>Time</h2> <div><b>` + duration + "</b></div></div>"},
				{"ascent", `<div class="ascent"><h2>Ascent</h2><div><b>` + ascent + `</b> (<a href="#profile">Profile</a>)</div></div>`},
				{"", "<h2>Time</h2><div>9 hours to the pub</div>"},
				{"", "<h2>Distance to the bus</h2><div>3 km</div>"},
				{"", `<div class="ascent"><h2>Ascent</h2><p>800 m by the other path</p></div>`},
			}
			title = `<h1 class="hero-title">`
		}
		have := map[string]bool{}
		choose := func(parts [][2]string) string {
			rng.Shuffle(len(parts), func(i, j int) { parts[i], parts[j] = parts[j], parts[i] })
			var out strings.Builder
			for _, part := range parts {
				if rng.IntN(8) > 0 {
					have[part[0]] = true
					out.WriteString(part[1])
				}
			}
			return out.String()
		}
		facts := choose(parts)
		if current {
			facts = `<div class="route-main-col">` + facts + "</div>"
		} else {
			facts = `<dl id="col">` + facts + "</dl>"
		}
		document := choose([][2]string{
			{"name", title + "Càrn Mairg &amp; Creag Mhòr</h1>"},
			{"URL", `<link rel="canonical" href="` + want.URL + `">`},
			{"coordinates", `<a href="https://www.google.com/maps/search/` + strconv.FormatFloat(want.Lat, 'f', -1, 64) + "," + strconv.FormatFloat(want.Lon, 'f', -1, 64) + `/">Open in Google Maps</a>`},
			{"facts", facts},
			{"", `<link rel="alternate" href="https://www.walkhighlands.co.uk/feed">`},
			{"", `<a href="https://www.google.com/maps/dir/55,-3/">Directions</a>`},
			{"", "<h1>Advertisement</h1>"},
			{"", "<dl><dt>Distance</dt><dd>99 km</dd><dt>Time</dt><dd>99 hours</dd><dt>Ascent</dt><dd>99 m</dd></dl>"},
			{"", `<div class="distance"><h2>Distance</h2><div>98 km</div></div><div class="time"><h2>Time</h2><div>98 hours</div></div><div class="ascent"><h2>Ascent</h2><div>98 m</div></div>`},
		})
		var absent missingFields
		for _, field := range []string{"name", "URL", "coordinates", "distance", "ascent", "time"} {
			inFacts := field == "distance" || field == "ascent" || field == "time"
			if !have[field] || inFacts && !have["facts"] {
				absent = append(absent, field)
			}
		}
		_, got, err := page(strings.NewReader(document), nil, 3)
		if len(absent) > 0 {
			if err == nil || err.Error() != absent.Error() {
				t.Fatalf("seed %d: error %v, want %v for\n%s", seed, err, absent, document)
			}
			continue
		}
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("seed %d: error %v\ngot  %+v\nwant %+v\npage %s", seed, err, got, want, document)
		}
	}
	// A connection that ends early can take away a part that no other check misses.
	cut := io.MultiReader(strings.NewReader(routeFixture), iotest.ErrReader(io.ErrUnexpectedEOF))
	if _, got, err := page(cut, nil, 3); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("a page that ends early gives %+v, error %v", got, err)
	}
}

// A walk has the summits that its page lists. A page without a list says nothing, so the
// walk keeps the names that it has. The other hills of a page are not on the route.
func TestSummitLists(t *testing.T) {
	t.Setenv("HIKES_HILLS_ENABLED", "true")
	const a, b = `<a href="/a">A</a>`, `<a href="/b">B</a>`
	none := []string{}
	for block, want := range map[string][]string{
		"<h2>Summits Climbed</h2><div>" + a + ", " + b + "</div>":                                {"A", "B"},
		"<h2>SUMMITS CLIMBED</h2> \n <dl><dt>Munros</dt><dd>" + a + "</dd></dl>":                 {"A"},
		"<h2>Summits Climbed</h2><div>" + a + "<h3>Nearby</h3>" + b + "</div>":                   {"A"},
		`<h2>Summits Climbed</h2><div><a id="x">X</a><a href="/x"><img></a>` + a + "</div>":      {"A"},
		"<dl><dt>Munros</dt><dd>" + b + "</dd></dl><h2>Summits Climbed</h2><div>" + a + "</div>": {"A"},
		"<h2>Summits Climbed</h2><div> None </div>":                                              none,
		"<h2>Summits Climbed</h2><div>See the map.</div>":                                        nil,
		"<h2>Summits Climbed</h2><p>" + a + "</p>":                                               nil,
		"<h2>Summits Climbed</h2>":                                                               nil,
		"<h2>Nearby summits</h2><div>" + a + "</div>":                                            nil,
		"<dl><dt>Munros:</dt><dd>" + a + "</dd><dt>Munro Top</dt><dd>" + b + "</dd></dl>":        {"A", "B"},
		"<dl><dt>Corbett</dt><dd>" + a + "</dd><dt>Grahams</dt><dd>" + b + "</dd></dl>":          {"A", "B"},
		"<dl><dt>Donalds</dt><dd>" + a + "</dd><dt>Summits</dt><dd>" + b + "</dd></dl>":          {"A", "B"},
		"<dl><dt>Munros</dt><dd>None</dd></dl>":                                                  none,
		"<dl><dt>Munros</dt><dd>See the map.</dd></dl>":                                          nil,
		"<dl><dt>Start of the next walk</dt><dd>" + a + "</dd></dl>":                             nil,
		"</div><h2>Summits Climbed</h2><div>" + a + "</div>":                                     nil,
		"</div><dl><dt>Munros</dt><dd>" + a + "</dd></dl>":                                       nil,
	} {
		document := strings.Replace(routeFixture, `<dl id="col">`, `<div id="col"><dl>`, 1) + block
		_, w, err := page(strings.NewReader(document), nil, 3)
		if err != nil || (w.SummitNames == nil) != (want == nil) || want != nil && !slices.Equal(*w.SummitNames, want) {
			t.Errorf("%s: summits %v, error %v, want %v", block, w.SummitNames, err, want)
		}
	}
}

// Two lists can name one route, and the site must not get a second request for it.
func TestCrawlReadsEachPageOnce(t *testing.T) {
	body, asked := siteFixture(3), map[string]int{}
	got, err := crawlCatalogue(func(address string, consume func(io.Reader) error) error {
		asked[address]++
		page := body(address)
		switch strings.TrimPrefix(address, "https://www.walkhighlands.co.uk") {
		case "/area":
			page = `<div id="arealist" class="cell"><a href="/list">List</a><a href="/list2">List 2</a><a href="/list">List</a></div>`
		case "/list2":
			page = body("https://www.walkhighlands.co.uk/list")
		}
		return consume(strings.NewReader(page))
	}, 0)
	if err != nil || len(got.routes) != 3 {
		t.Fatalf("%d routes, error %v", len(got.routes), err)
	}
	for address, n := range asked {
		if n != 1 {
			t.Errorf("the crawl asked %d times for %s", n, address)
		}
	}
}

func TestRouteHours(t *testing.T) {
	for text, want := range map[string]float64{
		"1 hr 15 mins":        1.25,
		"30 min":              0.5,
		"45 minutes - 1 hour": 1,
		"¾ hour":              0.75,
		"1 - 2 days":          48,
		"½ day":               4,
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
