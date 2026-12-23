package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/walks"
)

func TestForecastReplacement(t *testing.T) {
	now := time.Date(2026, 6, 20, 0, 0, 0, 0, time.UTC)
	summits := []string{"Ben Nevis"}
	w := walk{SummitNames: &summits, Lat: 57, Lon: -4, ID: "retained", Name: "Route", URL: "https://www.walkhighlands.co.uk/route.shtml", Duration: 2, Distance: 5, Ascent: 150}
	response := `{"properties":{"timeseries":[{"time":"2026-06-20T12:00:00Z","data":{"instant":{"details":{"wind_speed":4.1}},"next_1_hours":{"details":{}}}},{"time":"2026-06-20T00:00:00Z","data":{"next_1_hours":{"details":{}}}}]}}`
	if err := forecast(strings.NewReader(response), &w, now); err != nil {
		t.Fatal(err)
	}
	if len(w.Hours) != 1 || *w.Hours[0][3] != 14.76 || w.Hours[0][5] != nil {
		t.Fatalf("unexpected hours: %v", w.Hours)
	}
	if err := forecast(strings.NewReader("{}"), &w, now.Add(time.Hour)); err == nil || !w.Fetched.Equal(now) || len(w.Hours) != 1 || w.ID != "retained" {
		t.Fatal("bad response replaced last-good data")
	}
	var payload bytes.Buffer
	if err := encode(&payload, snapshot{Fetched: &now, Walks: []walk{w}}, now); err != nil {
		t.Fatal(err)
	}
	ds, err := walks.Parse(payload.Bytes(), "generation")
	if err != nil {
		t.Fatal(err)
	}
	got := ds.Walks[0]
	if len(got.SummitNames) != 1 || got.SummitNames[0] != summits[0] || got.ID != w.ID || got.Name != w.Name || got.URL != w.URL || got.DurationH != w.Duration || got.AscentM != w.Ascent || got.LengthKm != w.Distance || !got.ForecastFetchedAt.Equal(now) || len(got.Hours) != 1 || got.Hours[0].Unix != now.Add(12*time.Hour).Unix() || got.Hours[0].WindKmh != 14.76 {
		t.Fatalf("connector decoded %+v", got)
	}
}

func TestBootstrapSeedKeepsHubWalks(t *testing.T) {
	fetched := time.Date(2026, 11, 19, 20, 0, 0, 0, time.UTC)
	hub := `{"schema_version":2,"generated_at":"2026-11-19T20:20:38.530470+00:00","fetched_at":"2026-11-19T20:00:00+00:00","walks":[` +
		`{"id":"kept","name":"Old name","url":"https://www.walkhighlands.co.uk/kept.shtml","lat":57,"lon":-4,"distance_km":5,"ascent_m":100,"duration_h":2,"forecast_fetched_at":"2026-11-19T20:00:00+00:00","hours":[[1795636800,1,2,3,4,5,6]]},` +
		`{"id":"unscraped","name":"Gone","url":"https://www.walkhighlands.co.uk/gone.shtml","lat":56,"lon":-5,"distance_km":3,"ascent_m":50,"duration_h":1,"forecast_fetched_at":"2026-11-19T20:00:00+00:00","hours":[]}]}`
	v1 := `{"schema_version":1,"walks":[{"id":"x"}]}`
	sha12 := func(body string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(body)))[:12] }
	// The site's layout: latest.json names a copy of the hub object by the
	// first 12 hex digits of its SHA-256.
	files := map[string]string{}
	publish := func(dir, walksPath, body string) {
		if walksPath == "" {
			walksPath = "/data/hikes/v/walks-" + sha12(body) + ".json"
		}
		files[dir+"/latest.json"] = fmt.Sprintf(`{"asOf":"2026-11-19T20:20:40.000Z","files":{"walks":%q},"sources":{"walks":{"bucket":"stars","key":"walks.json","lastModified":"2026-11-19T20:20:40.000Z"}}}`, walksPath)
		if strings.HasPrefix(walksPath, "/") {
			files[walksPath] = body
		}
	}
	publish("/data/hikes", "", hub)
	publish("/v1", "", v1)
	publish("/mismatch", "/data/hikes/v/walks-000000000000.json", hub)
	publish("/elsewhere", "https://example.com/data/hikes/v/walks-"+sha12(hub)+".json", hub)
	publish("/unnamed", "/data/hikes/v/walks.json", hub)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := files[r.URL.Path]
		if !ok || r.Method != http.MethodGet {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, body)
	}))
	defer server.Close()
	hc := server.Client()
	for _, c := range []struct{ name, address, want string }{
		{"missing manifest", server.URL + "/missing/latest.json", "HTTP 404"},
		{"plain HTTP fixture URL", strings.Replace(server.URL, "https://", "http://", 1) + "/data/hikes/latest.json", "need an https URL"},
		{"walks on another host", server.URL + "/elsewhere/latest.json", "unexpected walks path"},
		{"walks not content-named", server.URL + "/unnamed/latest.json", "unexpected walks path"},
		{"digest mismatch", server.URL + "/mismatch/latest.json", "digest mismatch"},
		{"schema version 1", server.URL + "/v1/latest.json", "need schema version 2"},
	} {
		if _, err := seed(hc, c.address); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got error %v, want %q", c.name, err, c.want)
		}
	}
	data, err := seed(hc, server.URL+"/data/hikes/latest.json")
	if err != nil {
		t.Fatal(err)
	}
	merge(&data, crawl{routes: []walk{
		{ID: "at 57,-4", Name: "New name", URL: "https://www.walkhighlands.co.uk/kept.shtml", Lat: 57, Lon: -4, Distance: 6, Ascent: 120, Duration: 2.5},
		{ID: "new", Name: "New route", URL: "https://www.walkhighlands.co.uk/new.shtml", Lat: 58, Lon: -3, Distance: 4, Ascent: 80, Duration: 1.5},
	}})
	byID := map[string]walk{}
	for _, w := range data.Walks {
		byID[w.ID] = w
	}
	kept := byID["kept"]
	if len(byID) != 3 || kept.Name != "New name" || kept.Distance != 6 || !kept.Fetched.Equal(fetched) || len(kept.Hours) != 1 || *kept.Hours[0][1] != 1 {
		t.Fatalf("catalogue lost the seeded forecast: %+v", data.Walks)
	}
	if gone := byID["unscraped"]; gone.Name != "Gone" || !gone.Fetched.Equal(fetched) {
		t.Fatalf("catalogue dropped a seeded walk: %+v", gone)
	}
	if added := byID["new"]; added.Fetched != nil || len(added.Hours) != 0 {
		t.Fatalf("new walk has a forecast: %+v", added)
	}
}

func TestWalkHighlandsRouteLayouts(t *testing.T) {
	const address = "https://www.walkhighlands.co.uk/example/route.shtml"
	base, err := url.Parse(address)
	if err != nil {
		t.Fatal(err)
	}
	const canonical = `<link rel="canonical" href="` + address + `">`
	const coords = `<a href="https://www.google.com/maps/search/55.59740,-2.43091/">Open in Google Maps</a>`
	for _, tc := range []struct {
		name string
		html string
	}{
		{"current", `<h1 class="hero-title">Example route</h1>
			<div class="route-main-col">
				<div class="distance"><h2>Distance</h2><div><b>11.75km&nbsp;<wbr>(7.25 miles)</b></div></div>
				<div class="time"><h2>Time</h2><div><b>3 - 3½ hours</b></div></div>
				<div class="ascent"><h2>Ascent</h2><div><b>120m</b> (<a href="#route-profile">Profile</a>)</div></div>
				<h2>Time on a connecting route</h2><div>8 hours</div>
			</div>`},
		{"legacy", `<h1 class="wtitle">Example route</h1><dl id="col">
			<dt>Distance</dt><dd>11.75 km</dd>
			<dt>Time</dt><dd>3 to 3.5 hours</dd>
			<dt>Ascent</dt><dd>120 m</dd>
		</dl>`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, got, err := page(strings.NewReader(canonical+tc.html+coords), base, 3)
			if err != nil {
				t.Fatal(err)
			}
			if got.Name != "Example route" || got.URL != address || got.ID == "" ||
				got.Lat != 55.5974 || got.Lon != -2.43091 || got.Distance != 11.75 ||
				got.Duration != 3.5 || got.Ascent != 120 {
				t.Fatalf("unexpected route: %+v", got)
			}
		})
	}
}

func TestCatalogueMergeSummitNames(t *testing.T) {
	names := []string{"Ben Nevis"}
	data := snapshot{Walks: []walk{{ID: "route", SummitNames: &names}}}
	merge(&data, crawl{routes: []walk{{ID: "route"}}})
	if got := data.Walks[0].SummitNames; got == nil || len(*got) != 1 || (*got)[0] != "Ben Nevis" {
		t.Fatal("catalogue update lost existing summit coverage")
	}

	empty := []string{}
	merge(&data, crawl{routes: []walk{{ID: "route", SummitNames: &empty}}})
	if got := data.Walks[0].SummitNames; got == nil || len(*got) != 0 {
		t.Fatal("catalogue update did not retain explicit empty coverage")
	}
}

func TestPublishedHillIndex(t *testing.T) {
	body, err := hillIndex(strings.NewReader("Number,Name,Country,Classification,Metres,Latitude,Longitude\n1347,Ben Nevis,S,M,1345,56.79685,-5.00351\n"), "18.6")
	if err != nil {
		t.Fatal(err)
	}
	hills, err := walks.ParseHills(body, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	h := hills.Hills[0]
	if h.Number != 1347 || h.Lat != 56.79685 || h.Lon != -5.00351 || hills.Source.Version != "18.6" {
		t.Fatal(h)
	}
	const html = `<link rel="canonical" href="https://www.walkhighlands.co.uk/fixture.shtml"><h1 class="wtitle">Mountain Track</h1>
<a href="https://www.google.com/maps/search/56.81,-5.076/">Map</a><div id="col"><dl>
<dt>Distance</dt><dd>17 km</dd><dt>Time</dt><dd>9 hours</dd><dt>Ascent</dt><dd>1350 m</dd>
</dl><h2>Summits Climbed</h2><dl class="box1"><dt>Munro</dt><dd><a href="/munros/ben-nevis">Ben Nevis</a></dd></dl></div>`
	t.Setenv("HIKES_HILLS_ENABLED", "false")
	_, disabled, err := page(strings.NewReader(html), nil, 3)
	if err != nil || disabled.SummitNames != nil {
		t.Fatalf("disabled: %+v, %v", disabled, err)
	}
	t.Setenv("HIKES_HILLS_ENABLED", "true")
	standalone := strings.Replace(html, `</dl><h2>Summits Climbed</h2><dl class="box1"><dt>Munro`, `<dt>Munros`, 1)
	_, legacy, err := page(strings.NewReader(standalone), nil, 3)
	if err != nil || legacy.SummitNames == nil || !slices.Equal(*legacy.SummitNames, []string{"Ben Nevis"}) {
		t.Fatalf("standalone summit list: %v, error %v", legacy.SummitNames, err)
	}
	_, w, err := page(strings.NewReader(html), nil, 3)
	if err != nil {
		t.Fatal(err)
	}
	if w.SummitNames == nil || !slices.Equal(*w.SummitNames, []string{"Ben Nevis"}) {
		t.Fatalf("summit names: %v", w.SummitNames)
	}
	var payload bytes.Buffer
	if err := encode(&payload, snapshot{Walks: []walk{w}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	ds, err := walks.Parse(payload.Bytes(), "fixture")
	if err != nil {
		t.Fatal(err)
	}
	joined := ds.WithHills(hills).Walks[0]
	if len(joined.Hills) != 1 || joined.Hills[0] != (walks.HillMatch{Name: "Ben Nevis", Class: "Munro", HeightM: 1345}) {
		t.Fatal(joined.Hills)
	}
}

// The index has the Scottish hills of each class. A Donald can stand on the
// border, and a hill in England can have the letter of a class.
func TestHillIndexCountries(t *testing.T) {
	body, err := hillIndex(strings.NewReader(`Number,Name,Country,Classification,Metres,Latitude,Longitude
2303,Windy Gyle,ES,"Hu,Sim,Hew,N,D",619.4,55.43,-2.228
2304,English hill,E,"Hu,D",700,54.5,-3
2305,Unclassed border hill,ES,"Hu,Hew",610,55.4,-2.3
278,Ben Nevis,S,"Ma,M",1344.5,56.79685,-5.00351
`), "18.6")
	if err != nil {
		t.Fatal(err)
	}
	index, err := walks.ParseHills(body, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, h := range index.Hills {
		got = append(got, h.Name+" "+strings.Join(h.Classes, " "))
	}
	if want := []string{"Ben Nevis Munro", "Windy Gyle Donald"}; !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// A row that the parser cannot read stops the index, and the last one stays. The
// connector reads each index that the parser gives.
func TestHillIndexRows(t *testing.T) {
	const header, hill = "Number,Name,Country,Classification,Metres,Latitude,Longitude\n", "278,Ben Nevis,S,\"Ma,M\",1344.5,56.79685,-5.00351\n"
	for _, tc := range []struct {
		name, csv, want string // the number, name, classes and height of each hill, or a part of the error
	}{
		{"in the order of the numbers", header + "9,B,S,MT,900,57,-4\n" + hill + "3,C,S,\"C, G,D\",700,58,-5\n", "3 C [Corbett Graham Donald] 700; 9 B [Munro Top] 900; 278 Ben Nevis [Munro] 1344.5"},
		{"other columns", "Region,Longitude,Latitude,Metres,Classification,Country,Name,Number\n04A,-5.00351,56.79685,1344.5,M,S, Ben Nevis ,278\n", "278 Ben Nevis [Munro] 1344.5"},
		{"a hill that is not in the index", header + hill + "x,Snowdon,W,M,x,x,x\nx,Law,S,Hu,x,x,x\n", "278 Ben Nevis [Munro] 1344.5"},
		{"no number", header + strings.Replace(hill, "278", "", 1), "invalid syntax"},
		{"no height", header + strings.Replace(hill, "1344.5", "", 1), "invalid syntax"},
		{"no latitude", header + strings.Replace(hill, "56.79685", "", 1), "invalid syntax"},
		{"no longitude", header + strings.Replace(hill, "-5.00351", "", 1), "invalid syntax"},
		{"a number twice", header + hill + hill, "invalid or duplicate hill"},
		{"a short row", header + "278,Ben Nevis,S\n", "wrong number of fields"},
		{"no hill", header, "invalid schema"},
		{"no header", "", "EOF"},
		{"no country", strings.Replace(header, "Country", "Region", 1) + hill, "missing DoBIH column Country"},
	} {
		body, err := hillIndex(strings.NewReader(tc.csv), "18.6")
		if err != nil {
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
			}
			continue
		}
		index, err := walks.ParseHills(body, "fixture")
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, h := range index.Hills {
			got = append(got, fmt.Sprintf("%d %s %s %v", h.Number, h.Name, h.Classes, h.HeightM))
		}
		if strings.Join(got, "; ") != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestDoBIHDownload(t *testing.T) {
	const csv = "Number,Name,Country,Classification,Metres,Latitude,Longitude\n1347,Ben Nevis,S,M,1345,56.79685,-5.00351\n"
	var archive bytes.Buffer
	zw := zip.NewWriter(&archive)
	f, err := zw.Create("DoBIH_v18_6.csv")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte(csv)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write(archive.Bytes()) }))
	defer srv.Close()
	digest := fmt.Sprintf("%x", sha256.Sum256(archive.Bytes()))

	body, err := dobihCSV(srv.Client(), srv.URL, digest, "18.6")
	if err != nil || string(body) != csv {
		t.Fatalf("got %q, %v", body, err)
	}
	if _, err := hillIndex(bytes.NewReader(body), "18.6"); err != nil {
		t.Fatal(err)
	}
	if _, err := dobihCSV(srv.Client(), srv.URL, strings.Repeat("0", 64), "18.6"); err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Fatalf("a changed archive passed: %v", err)
	}
	if _, err := dobihCSV(srv.Client(), srv.URL, digest, "18.7"); err == nil {
		t.Fatal("an archive without the version's CSV passed")
	}
}

const routeFixture = `<link rel="canonical" href="/route"><h1 class="wtitle">Peak</h1>
<a href="https://www.google.com/maps/search/55,-3/">Map</a><dl id="col">
<dt>Distance</dt><dd>5 km</dd><dt>Ascent</dt><dd>0 m</dd><dt>Time</dt><dd>2 hours</dd></dl>`

func TestMissingRouteFields(t *testing.T) {
	for field, marker := range map[string]string{
		"name": "Peak", "URL": "/route", "coordinates": "55,-3",
		"distance": "5 km", "ascent": "0 m", "time": "2 hours",
	} {
		_, _, err := page(strings.NewReader(strings.Replace(routeFixture, marker, "", 1)), nil, 3)
		if err == nil || err.Error() != "incomplete walk: missing "+field {
			t.Errorf("missing %s: got %v", field, err)
		}
	}
	for _, start := range []string{"0,0", "55,3", "55,-9.1", "55,0.1", "53.9,-3", "61.1,-1", "-55,-3", "55", "55,-3,15"} {
		_, _, err := page(strings.NewReader(strings.Replace(routeFixture, "55,-3", start, 1)), nil, 3)
		if err == nil || err.Error() != "incomplete walk: missing coordinates" {
			t.Errorf("a start at %s: got %v", start, err)
		}
	}
	for _, start := range []string{"54.6354,-4.9", "60.8127,-0.7508", "57.8,-8.5661", "54,-9", "61,0"} {
		if _, _, err := page(strings.NewReader(strings.Replace(routeFixture, "55,-3", start, 1)), nil, 3); err != nil {
			t.Errorf("a start at %s: %v", start, err)
		}
	}
}

func TestCommandNeedsOneMode(t *testing.T) {
	for _, args := range [][]string{nil, {"roadworks", "now"}, {"ukv", "now"}} {
		if err := command(args); err == nil || !strings.HasPrefix(err.Error(), "expected bootstrap, ") {
			t.Errorf("%q: %v", args, err)
		}
	}
}

func TestCatalogueSkipLimit(t *testing.T) {
	if value := os.Getenv("TEST_CATALOGUE_SKIPS"); value != "" {
		skips, err := strconv.Atoi(value)
		if err != nil {
			t.Fatal(err)
		}
		fetchPage := func(address string, consume func(io.Reader) error) error {
			var body string
			switch address {
			case "https://www.walkhighlands.co.uk/":
				body = `<div id="choosearea" class="cell"><a href="/area">Area</a></div>`
			case "https://www.walkhighlands.co.uk/area":
				body = `<div id="arealist" class="cell"><a href="/list">List</a></div>`
			case "https://www.walkhighlands.co.uk/list":
				body = `<table class="walktable table1">`
				for i := 0; i < 4; i++ {
					body += fmt.Sprintf(`<tr><td><a href="/route%d">Route</a></td></tr>`, i)
				}
				body += "</table>"
			default:
				index, err := strconv.Atoi(strings.TrimPrefix(address, "https://www.walkhighlands.co.uk/route"))
				if err != nil {
					t.Fatal(err)
				}
				if index >= skips {
					body = routeFixture
				} else if index == 0 {
					body = `<h1 class="wtitle">Peak</h1>`
				}
			}
			return consume(strings.NewReader(body))
		}
		if _, err := crawlCatalogue(fetchPage, 0); err != nil {
			log.Fatal(err)
		}
		return
	}
	for skips, level := range []string{"INFO", "WARN", "WARN", "WARN"} {
		end := "\n"
		if skips > 0 {
			end = ` err="https://www.walkhighlands.co.uk/route0: `
		}
		cmd := exec.Command(os.Args[0], "-test.run=^TestCatalogueSkipLimit$")
		cmd.Env = append(os.Environ(), fmt.Sprintf("TEST_CATALOGUE_SKIPS=%d", skips))
		out, err := cmd.CombinedOutput()
		want := level + fmt.Sprintf(" catalogue summary: pages=4 skipped=%d name=%d URL=%[1]d coordinates=%[1]d distance=%[1]d ascent=%[1]d time=%[1]d", skips, max(skips-1, 0))
		if strings.Count(string(out), want+end) != 1 || (err != nil) != (skips > 2) {
			t.Errorf("%d skips: exit %v, logs:\n%s", skips, err, out)
		}
	}
}

// The routes of an index page that fails do not count as skipped.
func TestCatalogueWithoutAnIndexPageWarns(t *testing.T) {
	fetchPage := func(address string, consume func(io.Reader) error) error {
		body := routeFixture
		switch strings.TrimPrefix(address, "https://www.walkhighlands.co.uk") {
		case "/":
			body = `<div id="choosearea" class="cell"><a href="/skye">Skye</a><a href="/arran">Arran</a></div>`
		case "/skye":
			body = `<div id="arealist" class="cell"><a href="/skye/list">List</a></div>`
		case "/skye/list":
			body = `<table class="walktable table1"><tr><td><a href="/route">Route</a></td></tr></table>`
		case "/arran":
			return httpStatus(500)
		}
		return consume(strings.NewReader(body))
	}
	var err error
	line := warned(func() { _, err = crawlCatalogue(fetchPage, 0) })
	if err != nil || !strings.Contains(line, "pages=1 skipped=0 ") || !strings.Contains(line, "arran: HTTP 500") {
		t.Errorf("%v, and the log agent exports %q", err, line)
	}
}

func TestCurrentSummitBlock(t *testing.T) {
	t.Setenv("HIKES_HILLS_ENABLED", "true")
	const start = `<link rel="canonical" href="/route"><h1 class="hero-title">Route</h1>
<a href="https://www.google.com/maps/search/56.81,-5.076/">Map</a><div class="route-main-col">
<div class="distance"><h2>Distance</h2><div>17 km</div></div>
<div class="time"><h2>Time</h2><div>9 hours</div></div>
<div class="ascent"><h2>Ascent</h2><div>1350 m</div></div><h2>Summits Climbed</h2>`
	const links = `<a href="/one">First</a>, <a href="/two">Second</a>`
	const end = `<h2>Nearby</h2><div><a href="/three">Third</a></div></div>
<aside><dl id="col"><dt>Munros</dt><dd><a href="/four">Fourth</a></dd></dl></aside>`
	for _, tc := range []struct {
		block string
		want  []string
	}{
		{"<div>" + links + "</div>", []string{"First", "Second"}},
		{"<dl><dt>Munros</dt><dd>" + links + "</dd></dl>", []string{"First", "Second"}},
		{"<div>None</div>", []string{}},
	} {
		_, w, err := page(strings.NewReader(start+tc.block+end), nil, 3)
		if err != nil || w.SummitNames == nil || !slices.Equal(*w.SummitNames, tc.want) {
			t.Errorf("%s: summit names %v, error %v", tc.block, w.SummitNames, err)
		}
	}
}
