package gallery

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/discord/archive"
	"github.com/jomcgi/homelab/projects/factory/discord/artifacts"
	"github.com/jomcgi/homelab/projects/factory/discord/hindsightview"
)

const (
	guild  = "1501965852042330302"
	other  = "1290668195249917964"
	open   = "1501965852042331000"
	closed = "1501965852042331001"
	msg    = "1501965852042333001"
	base   = "/" + guild + "/"
	key    = guild + "/" + open + "/" + msg + "/42.jpg"
)

type fixture struct {
	names             hindsightview.GuildNames
	rows              []archive.ImageRecord
	search            archive.ImageSearchArgs
	tagServer, prefix string
	tagChannels       []string
	counts            map[string]int
	countServer       string
	countChannels     []string
	readServer        string
	readChannels      []string
	reads             []string
	err               error
}

func newViewer() (*Handler, *fixture) {
	f := &fixture{
		names: hindsightview.GuildNames{
			Name: "<script>server</script>", Open: []string{open},
			Channels: map[string]string{open: "harbour", closed: "secret room"},
		},
		rows: []archive.ImageRecord{{
			ID: 7, GuildID: guild, ChannelID: open, MessageID: msg, AuthorName: "Sam",
			Caption: "<img onerror=alert(1)>", ObjectKey: key, Summary: "Fishing boat",
			Tags: []string{"places/sea/boats"},
		}},
		counts: map[string]int{open: 1},
	}
	return &Handler{Servers: []string{guild, other}, Store: f, Bucket: f, Places: f}, f
}

func (f *fixture) Guild(context.Context, string) hindsightview.GuildNames { return f.names }

func (f *fixture) SearchImages(_ context.Context, a archive.ImageSearchArgs) ([]archive.ImageRecord, error) {
	f.search = a
	return f.rows, f.err
}

func (f *fixture) ImageTagChildren(_ context.Context, s string, channels []string, prefix string) ([]string, error) {
	f.tagServer, f.tagChannels, f.prefix = s, channels, prefix
	return []string{"places/sea/boats"}, nil
}

func (f *fixture) ImageChannelCounts(_ context.Context, s string, channels []string) (map[string]int, error) {
	f.countServer, f.countChannels = s, channels
	return f.counts, f.err
}

func (f *fixture) OpenImage(_ context.Context, s string, channels []string, id int64) (archive.ImageRecord, error) {
	f.readServer, f.readChannels = s, channels
	for _, row := range f.rows {
		if row.ID == id {
			return row, f.err
		}
	}
	return archive.ImageRecord{}, archive.ErrNotFound
}

func (f *fixture) Open(_ context.Context, key string) (io.ReadCloser, error) {
	f.reads = append(f.reads, key)
	return io.NopCloser(strings.NewReader("JPEG bytes")), nil
}

func request(t *testing.T, h http.Handler, method, path, groups string, code int) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	r := httptest.NewRequest(method, path, nil)
	r.Header.Set(GroupsHeader, groups)
	h.ServeHTTP(w, r)
	if w.Code != code {
		t.Fatalf("%s %s: got %d, want %d: %s", method, path, w.Code, code, w.Body.String())
	}
	for header, want := range map[string]string{
		"Content-Security-Policy":      "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; font-src 'self'; connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'",
		"X-Content-Type-Options":       "nosniff",
		"Referrer-Policy":              "no-referrer",
		"Cross-Origin-Resource-Policy": "same-origin",
		"X-Frame-Options":              "DENY",
		"Cache-Control":                "no-store",
	} {
		if got := w.Header().Get(header); got != want {
			t.Errorf("%s %s = %q, want %q", path, header, got, want)
		}
	}
	return w
}

func TestRoutes(t *testing.T) {
	h, _ := newViewer()
	for _, groups := range []string{"", "discord-" + guild, "authentik Admins"} {
		w := request(t, h, "GET", "/", groups, 200)
		body := w.Body.String()
		if strings.Contains(body, guild) != (groups != "") || strings.Contains(body, other) != (groups == "authentik Admins") ||
			strings.Contains(body, "<script>") || w.Header().Get("Vary") != GroupsHeader {
			t.Errorf("index for %q: %s", groups, body)
		}
	}
	w := request(t, h, "GET", "/"+guild+"?q=boats", "", 302)
	if w.Header().Get("Location") != base+"?q=boats" {
		t.Errorf("redirect: %v", w.Header())
	}
	request(t, h, "GET", "/healthz", "", 204)
	request(t, h, "HEAD", base+"image/7", "", 200)
	request(t, h, "GET", "/_static/app.css", "", 200)
	w = request(t, h, "GET", "/_static/favicon.svg", "", 200)
	if w.Header().Get("Content-Type") != "image/svg+xml; charset=utf-8" || !strings.HasPrefix(w.Body.String(), "<svg ") ||
		strings.Contains(w.Body.String(), "<style") {
		t.Errorf("favicon: %v %s", w.Header(), w.Body.String())
	}
	page := request(t, h, "GET", base, "", 200).Body.String()
	for path, body := range map[string]string{"/": request(t, h, "GET", "/", "", 200).Body.String(), base: page} {
		if !strings.Contains(body, `<link rel="icon" type="image/svg+xml" href="/_static/favicon.svg" />`) {
			t.Errorf("%s has no favicon link", path)
		}
	}
	js := request(t, h, "GET", base+"_static/app.js", "", 200).Body.String()
	if strings.Contains(page, "<style") || strings.Contains(page, " style=") || !strings.Contains(page, `<script src="_static/app.js" defer></script>`) ||
		!strings.Contains(js, ".textContent") || strings.Contains(js, "innerHTML") || strings.Contains(js, "insertAdjacentHTML") {
		t.Fatal("gallery must use external styles, scripts and text-only rendering")
	}
	for _, path := range []string{"/999/", "/admin" + base, base + "../" + other + "/", base + "%2e%2e/" + other + "/", base + "image/" + key, base + "image/0"} {
		request(t, h, "GET", path, "authentik Admins", 404)
	}
	for _, method := range []string{"POST", "PUT", "PATCH", "DELETE"} {
		request(t, h, method, base+"api/images", "authentik Admins", 405)
	}
}

func TestSearchAndTagsUseTheSameOpenChannels(t *testing.T) {
	h, f := newViewer()
	f.names.Open = append(f.names.Open, "1501965852042331002")
	for _, row := range []archive.ImageRecord{
		{GuildID: guild, ChannelID: closed, Caption: "private"},
		{GuildID: other, ChannelID: open, Caption: "foreign"},
	} {
		f.rows = append(f.rows, row)
	}
	for _, filter := range []string{open, "%23HARBOUR"} {
		w := request(t, h, "GET", base+"api/images?q=fishing+boats&tag=places%2Fsea&author=Sam&from=2026-01-01&to=2026-11-01&channel="+filter, "", 200)
		var out results
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		a := f.search
		if a.GuildID != guild || a.Query != "fishing boats" || a.Tag != "places/sea" || a.Author != "Sam" || a.From != "2026-01-01" || a.To != "2026-11-01" ||
			!slices.Equal(a.AllowedChannels, []string{open}) || f.tagServer != guild || f.prefix != a.Tag || !slices.Equal(f.tagChannels, a.AllowedChannels) {
			t.Fatalf("search and tag scope: %+v", f)
		}
		if len(out.Images) != 1 || out.Images[0].Src != base+"image/7" || out.Images[0].Jump != "https://discord.com/channels/"+guild+"/"+open+"/"+msg ||
			out.Images[0].ChannelID != open ||
			out.Images[0].Caption != f.rows[0].Caption || !slices.Equal(out.Children, []string{"places/sea/boats"}) {
			t.Fatalf("results: %+v", out)
		}
		for _, forbidden := range []string{key, closed, "private", "foreign", "secret room", "<img", "<script>"} {
			if strings.Contains(w.Body.String(), forbidden) {
				t.Errorf("response contains %q: %s", forbidden, w.Body.String())
			}
		}
	}
}

func TestChannelListHasCountsAndAStableOrder(t *testing.T) {
	const (
		beta   = "1501965852042331010"
		alpha  = "1501965852042331011"
		twin   = "1501965852042331012"
		thread = "1501965852042331013"
		empty  = "1501965852042331014"
		apple  = "1501965852042331015"
	)
	h, f := newViewer()
	f.names.Open = []string{thread, apple, twin, empty, beta, alpha}
	f.names.Channels = map[string]string{
		beta: "beta", alpha: "Alpha", twin: "beta", thread: "alpha / Zebra", apple: "Alpha / apple", empty: "quiet", closed: "secret room",
	}
	// A count for a closed channel must not add it to the list.
	f.counts = map[string]int{beta: 2, alpha: 1, twin: 4, thread: 5, apple: 3, closed: 9}
	all := []channel{{alpha, "Alpha", 1}, {beta, "beta", 2}, {twin, "beta", 4}, {apple, "Alpha / apple", 3}, {thread, "alpha / Zebra", 5}}
	withEmpty := slices.Insert(slices.Clone(all), 3, channel{empty, "quiet", 0})
	for _, tc := range []struct {
		filter string
		want   []channel
	}{{"", all}, {beta, all}, {"zebra", all}, {empty, withEmpty}, {"%23Quiet", withEmpty}} {
		w := request(t, h, "GET", base+"api/images?channel="+tc.filter, "", 200)
		var out results
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(out.Channels, tc.want) {
			t.Errorf("channels for %q: got %v, want %v", tc.filter, out.Channels, tc.want)
		}
		if f.countServer != guild || !slices.Equal(f.countChannels, f.names.Open) {
			t.Errorf("count scope: %s %v", f.countServer, f.countChannels)
		}
	}
}

func TestEmptyOrClosedScopeNeverQueriesTheArchive(t *testing.T) {
	for _, channel := range []string{"", closed, "secret+room"} {
		h, f := newViewer()
		if channel == "" {
			f.names.Open = []string{}
		}
		w := request(t, h, "GET", base+"api/images?channel="+channel, "authentik Admins", 200)
		if f.search.GuildID != "" || f.tagServer != "" || f.countServer != "" || strings.Contains(w.Body.String(), closed) || strings.Contains(w.Body.String(), "secret room") {
			t.Fatalf("closed filter %q: %+v %s", channel, f, w.Body.String())
		}
	}
}

func TestImageLookupChecksServerChannelAndKey(t *testing.T) {
	h, f := newViewer()
	w := request(t, h, "GET", base+"image/7?key=ignored", "", 200)
	if w.Body.String() != "JPEG bytes" || w.Header().Get("Content-Type") != "image/jpeg" || !slices.Equal(f.reads, []string{key}) ||
		f.readServer != guild || !slices.Equal(f.readChannels, []string{open}) {
		t.Fatalf("body %s, reads %+v", w.Body.String(), f)
	}
	request(t, h, "GET", "/"+other+"/image/7", "authentik Admins", 404)
	request(t, h, "GET", base+"image/8", "", 404)
	f.names.Open = []string{closed}
	request(t, h, "GET", base+"image/7", "authentik Admins", 404)
	f.names.Open = []string{open}
	for _, bad := range []string{other + "/" + open + "/" + msg + "/42.jpg", guild + "/" + closed + "/" + msg + "/42.jpg", key + "/../3.jpg", "../42.jpg"} {
		f.rows[0].ObjectKey = bad
		request(t, h, "GET", base+"image/7", "", 404)
	}
	if !slices.Equal(f.reads, []string{key}) {
		t.Fatalf("unexpected reads: %v", f.reads)
	}
}

// invariant: HOME-2580-1
func TestPlacesFreshnessGatesSearchPageAndBookmarkedImages(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	start := now
	var reply atomic.Value
	reply.Store("")
	bridge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/places" {
			t.Errorf("unexpected request: %v", r)
		}
		snapshot := reply.Load().(string)
		if snapshot == "" {
			w.WriteHeader(503)
			return
		}
		_, _ = io.WriteString(w, `{"guilds":{"`+guild+`":{"open":`+snapshot+`}}}`)
	}))
	defer bridge.Close()
	h, f := newViewer()
	h.Places = &hindsightview.PlacesCache{URL: bridge.URL + "/places", Now: func() time.Time { return now }}
	unavailable := func() {
		t.Helper()
		f.search = archive.ImageSearchArgs{}
		f.tagServer, f.countServer, f.readServer = "", "", ""
		f.reads = nil
		for _, path := range []string{base, base + "api/images", base + "image/7"} {
			request(t, h, "GET", path, "authentik Admins", 503)
		}
		if f.search.GuildID != "" || f.tagServer != "" || f.countServer != "" || f.readServer != "" || len(f.reads) != 0 {
			t.Fatal("expired scope reached storage")
		}
	}
	unavailable()
	now = start.Add(time.Minute)
	reply.Store(`["` + open + `"]`)
	request(t, h, "GET", base+"api/images", "", 200)
	reply.Store("null")
	now = start.Add(15*time.Minute + 59*time.Second)
	request(t, h, "GET", base+"image/7", "", 200)
	// The successful reply with null must not renew the previous list.
	now = start.Add(16 * time.Minute)
	unavailable()
	reply.Store("")
	now = now.Add(time.Minute)
	unavailable()
	reply.Store(`["` + open + `"]`)
	now = now.Add(time.Minute)
	request(t, h, "GET", base+"image/7", "", 200)
	reply.Store("[]")
	now = now.Add(time.Minute)
	request(t, h, "GET", base+"image/7", "", 404)
}

func TestPagesAndErrors(t *testing.T) {
	h, f := newViewer()
	f.rows[0].ID = 100
	for n := 1; n <= pageSize; n++ {
		row := f.rows[0]
		row.ID -= int64(n)
		f.rows = append(f.rows, row)
	}
	w := request(t, h, "GET", base+"api/images", "", 200)
	var out results
	err := json.Unmarshal(w.Body.Bytes(), &out)
	if err != nil || len(out.Images) != pageSize || out.Next != msg+"."+strconv.FormatInt(f.rows[pageSize-1].ID, 10) {
		t.Fatalf("page: %+v, %v", out, err)
	}
	request(t, h, "GET", base+"api/images?before="+out.Next, "", 200)
	if f.search.BeforeMessage != msg || f.search.BeforeID != f.rows[pageSize-1].ID {
		t.Fatalf("cursor: %+v", f.search)
	}
	request(t, h, "GET", base+"api/images?before=bad", "", 400)
	request(t, h, "GET", base+"api/images?q="+strings.Repeat("x", 501), "", 400)
	f.err = errors.New("sensitive backend details")
	for _, path := range []string{"api/images", "image/100"} {
		w = request(t, h, "GET", base+path, "", 503)
		if strings.Contains(w.Body.String(), "sensitive") {
			t.Fatalf("backend error: %s", w.Body.String())
		}
	}
}

func TestGarageStream(t *testing.T) {
	garage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/bosun-images/"+key || r.Header.Get("Authorization") == "" {
			t.Errorf("unexpected request: %v", r)
		}
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Set-Cookie", "untrusted")
		_, _ = io.WriteString(w, "image data")
	}))
	defer garage.Close()
	h, _ := newViewer()
	bucket, err := artifacts.NewS3(garage.URL, "garage", "bosun-images", "test", "test")
	if err != nil {
		t.Fatal(err)
	}
	h.Bucket = bucket
	w := request(t, h, "GET", base+"image/7", "", 200)
	if w.Body.String() != "image data" || w.Header().Get("Content-Type") != "image/jpeg" || w.Header().Get("Set-Cookie") != "" {
		t.Fatalf("stream: %v %q", w.Header(), w.Body.String())
	}
}
