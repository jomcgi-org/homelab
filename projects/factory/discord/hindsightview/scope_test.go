package hindsightview

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/discord"
)

// openChannels gives the open channels of each server.
type openChannels map[string][]string

func (o openChannels) Guild(_ context.Context, server string) GuildNames {
	return GuildNames{Open: o[server]}
}

const (
	openChannel   = "1501965852042330305"
	closedChannel = "1501965852042330399"
)

// members lets the members of each server read one of its channels.
var members = Options{Places: openChannels{homelab: {openChannel}, other: {"2001"}}}

// bank is a Hindsight with one item in an open channel, and items that a member
// must not see. Each kind of item has the same tags.
type bank struct {
	// ignoresTags answers with every item, as an engine without tag filters.
	ignoresTags bool
	bodies      []map[string]any
}

var bankTags = map[string][]string{
	"open":     {"channel:" + openChannel},
	"closed":   {"channel:" + closedChannel},
	"both":     {"channel:" + openChannel, "channel:" + closedChannel},
	"untagged": {},
	"kind":     {"kind:remembered"},
}

func (b *bank) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	tags, match := r.URL.Query()["tags"], r.URL.Query().Get("tags_match")
	if r.Method == http.MethodPost {
		var body struct {
			Tags  []string `json:"tags"`
			Match string   `json:"tags_match"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		tags, match = body.Tags, body.Match
	}
	items := []map[string]any{}
	for name, own := range bankTags {
		if len(tags) > 0 && !b.ignoresTags {
			if match != "any_strict" {
				http.Error(w, "the filter also matches items without a tag", http.StatusTeapot)
				return
			}
			if !slices.ContainsFunc(own, func(t string) bool { return slices.Contains(tags, t) }) {
				continue
			}
		}
		items = append(items, map[string]any{
			"id": name + "-id", "text": name + "-text", "canonical_name": name + "-name", "tags": own,
			"entities":    []string{name + "-name"},
			"document_id": "discord:" + name + "-document:2026-12-22", "description": name + "-description",
			"updated_at": "2026-12-22T10:00:00Z", "mention_count": 1,
		})
	}
	key := "items"
	if r.Method == http.MethodPost {
		key = "results"
	}
	_ = json.NewEncoder(w).Encode(map[string]any{key: items, "total": len(items), "total_nodes": 777777, "total_documents": 777777})
}

var apis = []string{"stats", "memories", "memories?type=world&q=x&entity_id=closed-id&document_id=closed-id", "entities", "documents", "recall?q=x"}

// invariant: HOME-2580-1
func TestAMemberSeesOnlyOpenChannels(t *testing.T) {
	for _, ignoresTags := range []bool{false, true} {
		srv, fake := newFakeServer(t, (&bank{ignoresTags: ignoresTags}).ServeHTTP)
		h := NewHandler(newTestClient(srv.URL), quiet(), members)
		for _, api := range apis {
			w := doReq(t, h, http.MethodGet, "/"+homelab+"/api/"+api)
			body := w.Body.String()
			if w.Code != http.StatusOK || api != "stats" && api != "entities" && !strings.Contains(body, "open-id") {
				t.Errorf("%s: HTTP %d, %s", api, w.Code, body)
			}
			// Hindsight's counts have the item that is also in a closed channel.
			if want := `"total_memories":6,"total_documents":2,"total_entities":0,`; api == "stats" && !ignoresTags && !strings.Contains(body, want) {
				t.Errorf("counts = %s, want %s", body, want)
			}
			if api == "stats" && !strings.Contains(body, `"last_updated":"2026-12-22T10:00:00Z"`) {
				t.Errorf("no last update in %s", body)
			}
			// The name of an entity can come from a closed channel.
			for _, hidden := range []string{"closed-", "both-", "untagged-", "kind-", closedChannel, "-name", "777777"} {
				if strings.Contains(body, hidden) {
					t.Errorf("%s shows %q: %s", api, hidden, body)
				}
			}
		}
		for _, request := range fake.requests {
			if strings.HasPrefix(request, "GET") && !strings.Contains(request, "tags=channel%3A"+openChannel+"&tags_match=any_strict") {
				t.Errorf("a request for a member reads the whole bank: %s", request)
			}
			if strings.Contains(request, "entit") {
				t.Errorf("a request for a member asks for entities: %s", request)
			}
		}
	}
}

func TestAnAdminSeesTheWholeBank(t *testing.T) {
	srv, fake := newFakeServer(t, (&bank{}).ServeHTTP)
	// The channel list is not needed.
	h := NewHandler(newTestClient(srv.URL), quiet(), Options{})
	for _, api := range apis {
		w := doReq(t, h, http.MethodGet, "/admin/"+homelab+"/api/"+api)
		body := w.Body.String()
		if w.Code != http.StatusOK {
			t.Errorf("%s: HTTP %d, %s", api, w.Code, body)
		}
		for name := range bankTags {
			if api != "stats" && (!strings.Contains(body, name+"-id") || api != "documents" && !strings.Contains(body, name+"-name")) {
				t.Errorf("%s does not show %q: %s", api, name, body)
			}
		}
	}
	if !slices.ContainsFunc(fake.requests, func(r string) bool { return strings.Contains(r, "entity_id=closed-id") }) {
		t.Errorf("no filter for an entity in %q", fake.requests)
	}
	for _, request := range fake.requests {
		if strings.Contains(request, "tags") {
			t.Errorf("a request for an admin has a filter: %s", request)
		}
	}
}

// Without tags, Hindsight reads the whole bank.
func TestAMemberWithoutOpenChannelsSeesNothing(t *testing.T) {
	srv, fake := newFakeServer(t, (&bank{}).ServeHTTP)
	for name, tc := range map[string]struct {
		opts Options
		code int
	}{
		"none is open":     {Options{Places: openChannels{homelab: {}}}, http.StatusOK},
		"not known":        {Options{Places: openChannels{}}, http.StatusServiceUnavailable},
		"no source at all": {Options{}, http.StatusServiceUnavailable},
	} {
		h := NewHandler(newTestClient(srv.URL), quiet(), tc.opts)
		for _, api := range apis {
			w := doReq(t, h, http.MethodGet, "/"+homelab+"/api/"+api)
			if w.Code != tc.code || strings.Contains(w.Body.String(), "-id") {
				t.Errorf("%s, %s: HTTP %d, %s", name, api, w.Code, w.Body.String())
			}
		}
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set(GroupsHeader, "discord-"+homelab)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		card := "No memories yet"
		if tc.code != http.StatusOK {
			card = "The numbers did not load."
		}
		if !strings.Contains(w.Body.String(), card) {
			t.Errorf("%s: no %q in %s", name, card, w.Body.String())
		}
	}
	if len(fake.requests) != 0 {
		t.Errorf("requests = %v", fake.requests)
	}
}

// The members' page has the members' API and says what it shows.
func TestThePageNamesItsChannels(t *testing.T) {
	h := NewHandler(newTestClient("http://127.0.0.1:1"), quiet(), members)
	for base, want := range map[string][]string{
		"/" + homelab:       {`data-from="1 channel that every member can read"`, `<option value="all">All<`, "Memories from 1 channel that every member can read.", "Private channels, private threads and age-restricted channels are not on this page."},
		"/admin/" + homelab: {`data-from="all channels"`, `<option value="all">All<`, "Memories from all channels.", BankID(homelab), `href="/` + homelab + `/"`, "Names<"},
	} {
		w := doReq(t, h, http.MethodGet, base+"/")
		want = append(want, `data-base="`+base+`"`, `href="`+base+`/_static/app.css"`, `src="`+base+`/_static/app.js"`)
		for _, s := range want {
			if !strings.Contains(w.Body.String(), s) {
				t.Errorf("%s: no %s in %s", base, s, w.Body.String())
			}
		}
		for _, s := range []string{"/admin/", "Names<", BankID(homelab)} {
			if strings.Contains(w.Body.String(), s) != strings.HasPrefix(base, "/admin/") {
				t.Errorf("%s: %q is in the wrong view", base, s)
			}
		}
	}
}

// A URL has a limit, a body has none.
func TestALongChannelListFitsInTheURL(t *testing.T) {
	var ids []string
	for i := range 1000 {
		ids = append(ids, strconv.Itoa(1501965852042330000+i))
	}
	b := &bank{}
	var recalled int
	srv, fake := newFakeServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			body, _ := io.ReadAll(r.Body)
			recalled = bytes.Count(body, []byte("channel:"))
			r.Body = io.NopCloser(bytes.NewReader(body))
		}
		b.ServeHTTP(w, r)
	})
	h := NewHandler(newTestClient(srv.URL), quiet(), Options{Places: openChannels{homelab: ids}})
	doReq(t, h, http.MethodGet, "/"+homelab+"/api/memories?q="+strings.Repeat("%F0", 200)+"&document_id="+strings.Repeat("%F0", 200))
	if len(fake.requests) != 1 || len(fake.requests[0]) > 16<<10 || !strings.Contains(fake.requests[0], ids[0]) {
		t.Errorf("%d requests, the first has %d bytes", len(fake.requests), len(fake.requests[0]))
	}
	doReq(t, h, http.MethodGet, "/"+homelab+"/api/recall?q=x")
	if recalled != len(ids) {
		t.Errorf("a recall has %d channels, want %d", recalled, len(ids))
	}
	if page := doReq(t, h, http.MethodGet, "/"+homelab+"/").Body.String(); !strings.Contains(page, "Memories from 400 of 1,000 channels and threads that every member can read.") {
		t.Errorf("the page does not say that its lists have 400 channels: %s", page)
	}
}

// A channel in a request makes the answer smaller, and never larger.
// invariant: HOME-2580-1
func TestAMemberReadsOneOpenChannel(t *testing.T) {
	const second = "1501965852042330306"
	var long []string
	for i := range maxScopeTags + 1 {
		long = append(long, strconv.Itoa(1501965852042330000+i))
	}
	srv, fake := newFakeServer(t, (&bank{}).ServeHTTP)
	for name, tc := range map[string]struct {
		open    []string
		channel string
		reads   bool
	}{
		"open":                   {[]string{openChannel, second}, openChannel, true},
		"open, with no memory":   {[]string{openChannel, second}, second, true},
		"the last one of a list": {long, long[maxScopeTags-1], true},
		"private":                {[]string{openChannel, second}, closedChannel, false},
		"of another server":      {[]string{openChannel, second}, "2001", false},
		"after the first 400":    {long, long[maxScopeTags], false},
		"no channel":             {[]string{openChannel, second}, "7", false},
		"no channel is open":     {[]string{}, openChannel, false},
	} {
		fake.requests = nil
		opts := Options{Places: openChannels{homelab: tc.open, other: {"2001"}}}
		h := NewHandler(newTestClient(srv.URL), quiet(), opts)
		w := doReq(t, h, http.MethodGet, "/"+homelab+"/api/memories?limit=20&offset=40&type=world&q=x&channel="+tc.channel)
		if w.Code != http.StatusOK {
			t.Errorf("%s: HTTP %d, %s", name, w.Code, w.Body.String())
		}
		if !tc.reads {
			// One answer for each of them, so it does not say that a channel exists.
			if got, want := w.Body.String(), `{"items":[],"total":0,"limit":20,"offset":40}`+"\n"; got != want {
				t.Errorf("%s: %s, want %s", name, got, want)
			}
			if len(fake.requests) != 0 {
				t.Errorf("%s: requests = %q", name, fake.requests)
			}
			continue
		}
		if len(fake.requests) != 1 {
			t.Fatalf("%s: requests = %q", name, fake.requests)
		}
		_, query, _ := strings.Cut(fake.requests[0], "?")
		got, err := url.ParseQuery(query)
		if err != nil || !slices.Equal(got["tags"], []string{"channel:" + tc.channel}) || !slices.Equal(got["tags_match"], []string{"any_strict"}) {
			t.Errorf("%s: the store reads %q, %v", name, fake.requests[0], err)
		}
	}
}

// The store can answer with more than the channel, or with an item of two.
func TestAnAnswerHasOnlyTheChosenChannel(t *testing.T) {
	const chosen = "1501965852042330306"
	items := map[string][]string{
		"one":      {"channel:" + chosen},
		"two":      {"channel:" + openChannel, "channel:" + chosen},
		"sibling":  {"channel:" + openChannel},
		"outside":  {"channel:" + chosen, "channel:" + closedChannel},
		"untagged": {},
	}
	srv, fake := newFakeServer(t, func(w http.ResponseWriter, _ *http.Request) {
		var all []map[string]any
		for id, tags := range items {
			all = append(all, map[string]any{"id": id, "tags": tags, "document_id": "discord:" + openChannel + ":2026-12-22"})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"items": all, "total": len(all)})
	})
	h := NewHandler(newTestClient(srv.URL), quiet(), Options{Places: openChannels{homelab: {openChannel, chosen}}})
	for base, want := range map[string][]string{
		"/" + homelab:       {"one", "two"},
		"/admin/" + homelab: {"one", "outside", "two"},
	} {
		fake.requests = nil
		w := doReq(t, h, http.MethodGet, base+"/api/memories?channel="+chosen)
		var page MemoriesPage
		if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, m := range page.Items {
			got = append(got, m.ID)
			if m.ChannelID != chosen {
				t.Errorf("%s: %s has the channel %s", base, m.ID, m.ChannelID)
			}
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s: items = %q, want %q", base, got, want)
		}
		if len(fake.requests) != 1 || strings.Count(fake.requests[0], "tags=") != 1 || !strings.Contains(fake.requests[0], "tags=channel%3A"+chosen+"&tags_match=any_strict") {
			t.Errorf("%s: requests = %q", base, fake.requests)
		}
	}
	// With no channel in the request, the first one of the tags stays.
	w := doReq(t, h, http.MethodGet, "/"+homelab+"/api/memories")
	if n := strings.Count(w.Body.String(), `"channel_id":"`+openChannel+`"`); n != 2 {
		t.Errorf("%d items have the first channel: %s", n, w.Body.String())
	}
}

func TestAWrongChannelIsRefused(t *testing.T) {
	srv, fake := newFakeServer(t, (&bank{}).ServeHTTP)
	h := NewHandler(newTestClient(srv.URL), quiet(), members)
	for _, base := range []string{"/" + homelab, "/admin/" + homelab} {
		for _, wrong := range []string{"general", "%20", openChannel + "%20", "%20" + openChannel, "-1", "1%002", "%D9%A1", strings.Repeat("1", 21)} {
			w := doReq(t, h, http.MethodGet, base+"/api/memories?channel="+wrong)
			if w.Code != http.StatusBadRequest || w.Body.String() != `{"error":"invalid channel filter"}`+"\n" {
				t.Errorf("%s, %q: HTTP %d, %s", base, wrong, w.Code, w.Body.String())
			}
		}
	}
	if len(fake.requests) != 0 {
		t.Errorf("requests = %q", fake.requests)
	}
	// An empty value is no filter.
	if w := doReq(t, h, http.MethodGet, "/"+homelab+"/api/memories?channel="); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "open-id") {
		t.Errorf("HTTP %d, %s", w.Code, w.Body.String())
	}

	// Without the list of open channels, no value opens a page.
	h = NewHandler(newTestClient(srv.URL), quiet(), Options{Places: openChannels{}})
	for _, query := range []string{"", "?channel=" + openChannel, "?channel=7", "?channel=general"} {
		if w := doReq(t, h, http.MethodGet, "/"+homelab+"/api/memories"+query); w.Code != http.StatusServiceUnavailable {
			t.Errorf("%q: HTTP %d, %s", query, w.Code, w.Body.String())
		}
	}
}

// What a person searches for stays out of the log.
func TestTheLogHasNoSearchText(t *testing.T) {
	srv, _ := newFakeServer(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no match for private words in "+r.URL.String(), http.StatusUnprocessableEntity)
	})
	down := httptest.NewServer(nil)
	down.Close()
	for _, url := range []string{srv.URL, down.URL} {
		var log bytes.Buffer
		h := NewHandler(newTestClient(url), slog.New(slog.NewTextHandler(&log, nil)), members)
		for _, api := range []string{"memories", "recall", "stats"} {
			w := doReq(t, h, http.MethodGet, "/"+homelab+"/api/"+api+"?q=private+words")
			if w.Code != http.StatusBadGateway || !strings.Contains(log.String(), "/memories/") {
				t.Errorf("HTTP %d, log = %s", w.Code, log.String())
			}
		}
		if strings.Contains(log.String(), "private") {
			t.Errorf("the log has the search text: %s", log.String())
		}
	}
}

// The viewer trusts the last list of open channels for a short time only.
func TestOpenChannelsExpire(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	answer := `{"guilds":{"` + homelab + `":{"name":"lab","channels":{"1":"a","2":"b"},"open":["1"]}}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if answer == "" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(answer))
	}))
	defer srv.Close()
	var log strings.Builder
	p := &PlacesCache{
		URL: srv.URL, TTL: time.Minute, Now: func() time.Time { return now },
		Log: slog.New(slog.NewTextHandler(&log, nil)),
	}
	logged := func(want ...string) {
		t.Helper()
		var got []string
		for line := range strings.Lines(log.String()) {
			if _, counts, ok := strings.Cut(line, "open channels\" server="+homelab+" "); ok {
				got = append(got, strings.TrimSpace(counts))
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("logged %q, want %q", got, want)
		}
	}
	check := func(step string, open []string) {
		t.Helper()
		g := p.Guild(context.Background(), homelab)
		if g.Name != "lab" || len(g.Channels) != 2 || !slices.Equal(g.Open, open) || (g.Open == nil) != (open == nil) {
			t.Errorf("%s: %+v, want open channels %v", step, g, open)
		}
	}
	check("first answer", []string{"1"})
	for step, a := range map[string]string{
		"bridge down":         "",
		"bridge just started": `{"guilds":{}}`,
		"no gateway session":  `{"guilds":{"` + homelab + `":{"open":null}}}`,
	} {
		answer = a
		now = now.Add(2 * time.Minute)
		check(step, []string{"1"})
	}
	now = now.Add(9 * time.Minute)
	check("after 15 minutes", nil)
	logged("open=1 channels=2")
	answer = `{"guilds":{"` + homelab + `":{"name":"lab","channels":{"1":"a","2":"b"},"open":[]}}}`
	now = now.Add(time.Minute)
	check("all closed", []string{})
	now = now.Add(time.Minute)
	check("still closed", []string{})
	logged("open=1 channels=2", "open=0 channels=2")
}

// The bridge writes the list and the viewer reads it.
func TestTheBridgeAndTheViewerAgreeOnTheList(t *testing.T) {
	bridge := &discord.Places{}
	srv := httptest.NewServer(http.HandlerFunc(bridge.ServeNames))
	defer srv.Close()
	for _, step := range []struct {
		event, data string
		open        []string
	}{
		{"READY", `{}`, nil},
		{"GUILD_UPDATE", `{"id":"1","name":"lab"}`, nil},
		{"GUILD_CREATE", `{"id":"1","name":"lab","roles":[{"id":"1","permissions":"66560"}],"channels":[{"id":"2","name":"a","type":0,"permission_overwrites":[]}]}`, []string{"2"}},
		{"CHANNEL_DELETE", `{"id":"2","guild_id":"1","type":0}`, []string{}},
	} {
		bridge.Apply(step.event, json.RawMessage(step.data))
		got := (&PlacesCache{URL: srv.URL}).Guild(context.Background(), "1").Open
		if !slices.Equal(got, step.open) || (got == nil) != (step.open == nil) {
			t.Errorf("%s: the viewer reads %#v, want %#v", step.event, got, step.open)
		}
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// One request to the bridge serves each person who waits, and goes on when the
// first one leaves.
func TestOneRequestReadsTheOpenChannels(t *testing.T) {
	started, answer := make(chan struct{}, 9), make(chan struct{})
	p := &PlacesCache{URL: "http://bridge", HTTP: &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		started <- struct{}{}
		select {
		case <-answer:
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"guilds":{"1":{"open":["2"]}}}`))}, nil
	})}}
	ctx, leave := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	read := func() {
		if got := p.Guild(ctx, "1").Open; !slices.Equal(got, []string{"2"}) {
			t.Errorf("open = %#v", got)
		}
	}
	wg.Go(read)
	<-started
	for range 3 {
		wg.Go(read)
	}
	leave()
	time.Sleep(20 * time.Millisecond) // The others are waiting now.
	close(answer)
	wg.Wait()
	if len(started) != 0 {
		t.Errorf("%d more requests", len(started))
	}
}
