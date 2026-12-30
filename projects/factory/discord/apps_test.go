package discord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/discord/archive"
	"github.com/jomcgi/homelab/projects/factory/discord/turnplace"
)

const (
	appToken = "bridge-app-token"
	appPageA = "<!doctype html><html><body><p>1 < 2 & 3</p></body></html>"
	appNames = " app_create app_read app_update app_list app_delete"
)

// fakeApps is an AppStore in memory, with the rules of archive.Store.
type fakeApps struct {
	rows    []archive.AppRecord
	deleted []string
	err     error
	// createErr fails CreateApp only.
	createErr error
	// listedAll counts the lists of all apps of a server.
	listedAll int
}

func (s *fakeApps) CountActiveApps(_ context.Context, guildID string) (int, error) {
	n := 0
	for _, r := range s.rows {
		if r.GuildID == guildID {
			n++
		}
	}
	return n, s.err
}

func (s *fakeApps) CreateApp(_ context.Context, a archive.AppRecord, _ int) (archive.AppRecord, error) {
	if s.createErr != nil {
		return archive.AppRecord{}, s.createErr
	}
	s.rows = append(s.rows, a)
	return a, s.err
}

func (s *fakeApps) index(guildID, routeID string) int {
	return slices.IndexFunc(s.rows, func(r archive.AppRecord) bool { return r.GuildID == guildID && r.RouteID == routeID })
}

func (s *fakeApps) GetActiveApp(_ context.Context, guildID, routeID string) (archive.AppRecord, error) {
	i := s.index(guildID, routeID)
	if i < 0 {
		return archive.AppRecord{}, archive.ErrAppNotFound
	}
	return s.rows[i], s.err
}

func (s *fakeApps) ListActiveApps(_ context.Context, guildID string, allowed []string) ([]archive.AppRecord, error) {
	var out []archive.AppRecord
	for _, r := range s.rows {
		if r.GuildID == guildID && slices.Contains(allowed, r.ChannelID) {
			out = append(out, r)
		}
	}
	return out, s.err
}

func (s *fakeApps) ListAllActiveApps(_ context.Context, guildID string) ([]archive.AppRecord, error) {
	s.listedAll++
	var out []archive.AppRecord
	for _, r := range s.rows {
		if r.GuildID == guildID {
			out = append(out, r)
		}
	}
	return out, s.err
}

func (s *fakeApps) TouchApp(_ context.Context, guildID, routeID, title string) (archive.AppRecord, error) {
	i := s.index(guildID, routeID)
	if i < 0 {
		return archive.AppRecord{}, archive.ErrAppNotFound
	}
	if title != "" {
		s.rows[i].Title = title
	}
	return s.rows[i], nil
}

func (s *fakeApps) MarkAppDeleted(_ context.Context, guildID, routeID string) error {
	i := s.index(guildID, routeID)
	if i < 0 {
		return archive.ErrAppNotFound
	}
	s.rows, s.deleted = slices.Delete(s.rows, i, i+1), append(s.deleted, routeID)
	return s.err
}

// fakeMesh is the control API of session-mesh and its ingress on one server.
type fakeMesh struct {
	calls  []string
	routes []map[string]any
	pages  []string
	// ensure, mutate, page and remove replace an answer with 200.
	ensure, mutate, page, remove func(w http.ResponseWriter, r *http.Request)
	hosts                        []string
	faults                       []string
}

func (m *fakeMesh) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.calls = append(m.calls, r.Method+" "+r.URL.Path)
	body, _ := io.ReadAll(r.Body)
	if r.Header.Get("X-Mesh-Authorization") != "Bearer "+appToken || r.Header.Get("Authorization") != "" {
		m.faults = append(m.faults, r.URL.Path+": bad token headers")
	}
	// With Accept: text/html, session-mesh answers a waking app with a splash page.
	for _, name := range []string{"Origin", "Sec-Fetch-Mode", "Accept"} {
		if r.Header.Get(name) != "" {
			m.faults = append(m.faults, name+" is set")
		}
	}
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/routes/apps":
		var in map[string]any
		_ = json.Unmarshal(body, &in)
		m.routes = append(m.routes, in)
		if m.ensure != nil {
			m.ensure(w, r)
			return
		}
		id, _ := in["route_id"].(string)
		if id == "" {
			id = "new1"
		}
		_, _ = fmt.Fprintf(w, `{"route_id":%q,"hostname":"%s.jomcgi.app","actor_uid":"uid-1","owner_zone":"bosun_app"}`, id, id)
	case r.Method == http.MethodPost && r.URL.Path == "/_api/mutate":
		m.pages, m.hosts = append(m.pages, string(body)), append(m.hosts, r.Host)
		if m.mutate != nil {
			m.mutate(w, r)
			return
		}
		_, _ = io.WriteString(w, `{"revision":1}`)
	case r.Method == http.MethodGet && r.URL.Path == "/":
		m.hosts = append(m.hosts, r.Host)
		if m.page != nil {
			m.page(w, r)
			return
		}
		_, _ = io.WriteString(w, served(appPageA))
	case r.Method == http.MethodDelete:
		if m.remove != nil {
			m.remove(w, r)
			return
		}
		_, _ = io.WriteString(w, `{"removed":true}`)
	default:
		w.WriteHeader(http.StatusTeapot)
	}
}

// served is injectRuntime of projects/live-app/server.mjs.
func served(html string) string {
	const tag = `<script defer src="/_runtime/live-app.js"></script>`
	at := lastClosingBody(html)
	if at < 0 {
		return html + "\n" + tag + "\n"
	}
	return html[:at] + tag + "\n" + html[at:]
}

func replies(status int, body string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

type appFixture struct {
	*toolFixture
	apps *fakeApps
	mesh *fakeMesh
}

// newApps is newTools with live apps on, for server A.
func newApps(t *testing.T) *appFixture {
	t.Helper()
	f := &appFixture{newTools(t), &fakeApps{}, &fakeMesh{}}
	srv := httptest.NewServer(f.mesh)
	t.Cleanup(srv.Close)
	t.Cleanup(func() {
		if len(f.mesh.faults) > 0 {
			t.Errorf("requests: %q", f.mesh.faults)
		}
	})
	f.b.Config.Guilds[placeGuildA] = Guild{Ingest: true, Apps: true}
	f.b.Apps = &Apps{
		Mesh: &AppMesh{
			ControlURL: srv.URL, IngressURL: srv.URL, RetryDelay: time.Millisecond,
			Token: func() (string, error) { return " " + appToken + "\n", nil },
		},
		Store: f.apps,
	}
	return f
}

// add stores an app of server A that u1 made.
func (f *appFixture) add(id, channel string, private bool, change ...func(*archive.AppRecord)) {
	r := archive.AppRecord{
		RouteID: id, Hostname: id + ".jomcgi.app", ActorName: "app-" + id, ActorUID: "uid-" + id, GuildID: placeGuildA,
		ChannelID: channel, CreatorID: "u1", Private: private, Title: "Title of " + id,
	}
	for _, c := range change {
		c(&r)
	}
	f.apps.rows = append(f.apps.rows, r)
}

func appArgs(kv ...string) string {
	in := map[string]string{}
	for i := 0; i < len(kv); i += 2 {
		in[kv[i]] = kv[i+1]
	}
	data, _ := json.Marshal(in)
	return string(data)
}

// The app tools are only in a known place of a server that opts in.
// invariant: HOME-2798-1
func TestOnlyAKnownPlaceOfAnOptedInServerGetsTheAppTools(t *testing.T) {
	for name, c := range map[string]struct {
		channel string
		change  func(f *appFixture)
		want    bool
	}{
		"open":            {openA, nil, true},
		"private":         {closedA, nil, true},
		"unknown channel": {missingA, nil, false},
		"no channel ID":   {"", nil, false},
		"no opt-in":       {openA, func(f *appFixture) { f.b.Config.Guilds[placeGuildA] = Guild{Ingest: true} }, false},
		"no apps":         {openA, func(f *appFixture) { f.b.Apps = nil }, false},
		"no places":       {openA, func(f *appFixture) { f.b.Places = &Places{} }, false},
	} {
		f := newApps(t)
		if c.change != nil {
			c.change(f)
		}
		sent := f.turn(t, c.channel, says("done"))
		if names := sent[0].allTools(t); strings.Contains(names, appNames) != c.want || strings.Contains(names, "app_") != c.want {
			t.Errorf("%s: tools %q, want apps %t", name, names, c.want)
		}
		sent = f.turn(t, c.channel, loads("apps"), says("done"))
		if names := toolNames(sent[len(sent)-1]); strings.HasSuffix(names, appNames) != c.want || strings.Contains(names, "app_") != c.want {
			t.Errorf("%s: tools %q after loading, want apps %t", name, names, c.want)
		}
		for _, tool := range sent[len(sent)-1].Tools {
			if !json.Valid(tool.Function.Parameters) {
				t.Errorf("%s: schema %s", tool.Function.Name, tool.Function.Parameters)
			}
		}
	}

	// The place in the context must be the one of the turn.
	f := newApps(t)
	turn := toolTurn{guildID: placeGuildA, channelID: openA, authorID: "u1", scope: RecallScope{channels: []string{openA}}}
	open := turnplace.Place{Server: placeGuildA, Channel: openA}
	change := func(c func(*toolTurn)) toolTurn { x := turn; c(&x); return x }
	for name, c := range map[string]struct {
		ctx  context.Context
		want bool
	}{
		"same server":   {withTurnPlace(withToolTurn(t.Context(), turn), open), true},
		"no place":      {withToolTurn(t.Context(), turn), false},
		"empty place":   {withTurnPlace(withToolTurn(t.Context(), turn), turnplace.Place{}), false},
		"other server":  {withTurnPlace(withToolTurn(t.Context(), turn), turnplace.Place{Server: placeGuildB, Channel: openB}), false},
		"other channel": {withTurnPlace(withToolTurn(t.Context(), turn), turnplace.Place{Server: placeGuildA, Channel: openA2}), false},
		"no scope":      {withTurnPlace(withToolTurn(t.Context(), change(func(x *toolTurn) { x.scope = RecallScope{} })), open), false},
		"no server":     {withTurnPlace(withToolTurn(t.Context(), change(func(x *toolTurn) { x.guildID = "" })), open), false},
		"no author":     {withTurnPlace(withToolTurn(t.Context(), change(func(x *toolTurn) { x.authorID = "" })), open), false},
	} {
		tools := f.b.turnTools(c.ctx)
		got := slices.ContainsFunc(tools.list, func(x turnTool) bool { return x.spec.Function.Name == "app_create" })
		if got != c.want || (tools.budget == appTurnTimeout) != c.want {
			t.Errorf("%s: apps %t, budget %s, want %t", name, got, tools.budget, c.want)
		}
	}
}

// The bridge derives the audience and the actor of an app; the model gives neither.
// invariant: HOME-2798-1
func TestAnAppIsMadeForThePlaceOfItsTurn(t *testing.T) {
	actor := regexp.MustCompile(`^app-[0-9a-f]{12}$`)
	for _, c := range []struct {
		channel, visibility string
		groups              []any
	}{
		{openA, "server", []any{"discord-" + placeGuildA, "authentik Admins", "mesh-zone:bosun_bridge"}},
		{closedA, "private", []any{"authentik Admins", "mesh-zone:bosun_bridge"}},
	} {
		f := newApps(t)
		got := f.call(t, c.channel, "app_create", appArgs("title", " Our \n quiz ", "html", appPageA))
		if want := `{"route_id":"new1","title":"Our quiz","url":"https://new1.jomcgi.app","visibility":"` + c.visibility + `"}`; got != want {
			t.Fatalf("%s: %s", c.visibility, got)
		}
		in := f.mesh.routes[0]
		groups, _ := in["allow_groups"].([]any)
		name, _ := in["name"].(string)
		if len(in) != 3 || in["zone"] != "bosun_app" || !actor.MatchString(name) || !slices.Equal(groups, c.groups) {
			t.Errorf("%s: route %v", c.visibility, in)
		}
		var page struct {
			Files   map[string]string
			Summary string
		}
		if err := json.Unmarshal([]byte(f.mesh.pages[0]), &page); err != nil || len(page.Files) != 1 ||
			page.Files["public/index.html"] != appPageA || page.Summary != "create: Our quiz" || f.mesh.hosts[0] != "new1.jomcgi.app" {
			t.Errorf("page %+v to %s, %v", page, f.mesh.hosts[0], err)
		}
		// JSON escapes of < and & would make a full page too long for the app.
		if !strings.Contains(f.mesh.pages[0], "<p>1 < 2 & 3</p>") {
			t.Errorf("the page has escapes: %s", f.mesh.pages[0])
		}
		want := archive.AppRecord{
			RouteID: "new1", Hostname: "new1.jomcgi.app", ActorName: name, ActorUID: "uid-1", GuildID: placeGuildA,
			ChannelID: c.channel, CreatorID: "u1", Private: c.visibility == "private", Title: "Our quiz",
		}
		if len(f.apps.rows) != 1 || f.apps.rows[0] != want {
			t.Errorf("rows %+v", f.apps.rows)
		}
	}
	if newAppActor() == newAppActor() {
		t.Error("two apps have one actor")
	}
}

func TestBadArgumentsStartNoApp(t *testing.T) {
	long := strings.Repeat("a", maxAppHTML+1)
	for name, c := range map[string]struct{ tool, args, want string }{
		"no title":         {"app_create", appArgs("html", appPageA), "title"},
		"long title":       {"app_create", appArgs("title", strings.Repeat("a", 121), "html", appPageA), "title"},
		"no html":          {"app_create", appArgs("title", "a", "html", " "), "html is empty"},
		"long html":        {"app_create", appArgs("title", "a", "html", long), "html is over 512 KiB"},
		"audience":         {"app_create", `{"title":"a","html":"b","allow_groups":["x"]}`, "allow_groups"},
		"actor":            {"app_create", `{"title":"a","html":"b","actor_name":"x"}`, "actor_name"},
		"read of no route": {"app_read", `{}`, "route_id"},
		"read of a path":   {"app_read", appArgs("route_id", "../x"), "route_id"},
		"read of a host":   {"app_read", `{"route_id":"a","hostname":"x"}`, "hostname"},
		"path in route":    {"app_update", appArgs("route_id", "../x", "html", appPageA), "route_id"},
		"capital in route": {"app_delete", appArgs("route_id", "ABC"), "route_id"},
		"no route":         {"app_delete", `{}`, "route_id"},
		"long new title":   {"app_update", appArgs("route_id", "a", "html", appPageA, "title", strings.Repeat("a", 121)), "title"},
		"list of a server": {"app_list", `{"server":"1"}`, "server"},
	} {
		f := newApps(t)
		f.add("a", openA, false)
		if got := f.call(t, openA, c.tool, c.args); !strings.Contains(got, c.want) || len(f.mesh.calls) != 0 || len(f.apps.rows) != 1 {
			t.Errorf("%s: %s, calls %q", name, got, f.mesh.calls)
		}
	}
}

// invariant: HOME-2798-2
func TestAFullServerStartsNoApp(t *testing.T) {
	f := newApps(t)
	for i := range maxServerApps {
		f.add(fmt.Sprintf("r%d", i), openA, false)
	}
	args := appArgs("title", "a", "html", appPageA)
	if got := f.call(t, openA, "app_create", args); !strings.Contains(got, "15 apps") || len(f.mesh.calls) != 0 {
		t.Errorf("%s, calls %q", got, f.mesh.calls)
	}
	// Another call took the last place meanwhile: the store decides.
	f = newApps(t)
	f.apps.createErr = archive.ErrAppLimit
	if got := f.call(t, openA, "app_create", args); !strings.Contains(got, "15 apps") || f.mesh.calls[len(f.mesh.calls)-1] != "DELETE /routes/apps/new1" {
		t.Errorf("%s, calls %q", got, f.mesh.calls)
	}
}

func TestAnUnfinishedAppLeavesNoRoute(t *testing.T) {
	const route, page, remove = "POST /routes/apps", "POST /_api/mutate", "DELETE /routes/apps/new1"
	for name, c := range map[string]struct {
		change func(f *appFixture)
		calls  []string
		want   string
	}{
		"no route": {func(f *appFixture) { f.mesh.ensure = replies(429, `{"error":"overloaded"}`) }, []string{route}, ""},
		"bad host": {func(f *appFixture) {
			f.mesh.ensure = replies(200, `{"route_id":"new1","hostname":"x/y","actor_uid":"u","owner_zone":"bosun_app"}`)
		}, []string{route, remove}, ""},
		"foreign host": {func(f *appFixture) {
			f.mesh.ensure = replies(200, `{"route_id":"new1","hostname":"new1.evil.example","actor_uid":"u","owner_zone":"bosun_app"}`)
		}, []string{route, remove}, ""},
		"mismatched host": {func(f *appFixture) {
			f.mesh.ensure = replies(200, `{"route_id":"new1","hostname":"other.jomcgi.app","actor_uid":"u","owner_zone":"bosun_app"}`)
		}, []string{route, remove}, ""},
		"other zone": {func(f *appFixture) {
			f.mesh.ensure = replies(200, `{"route_id":"new1","hostname":"x.jomcgi.app","actor_uid":"u","owner_zone":"session"}`)
		}, []string{route, remove}, ""},
		"bad page": {func(f *appFixture) {
			f.mesh.mutate = replies(422, `{"error":"preflight_failed","errors":["no body\u0000\nhere",{"x":1}]}`)
		}, []string{route, page, remove}, "- no body here"},
		"asleep":   {func(f *appFixture) { f.mesh.mutate = replies(503, ``) }, []string{route, page, page, page, remove}, ""},
		"refused":  {func(f *appFixture) { f.mesh.mutate = replies(403, `{"error":"forbidden"}`) }, []string{route, page, remove}, ""},
		"no store": {func(f *appFixture) { f.apps.createErr = errors.New("down") }, []string{route, page, remove}, ""},
	} {
		f := newApps(t)
		c.change(f)
		got := f.call(t, openA, "app_create", appArgs("title", "a", "html", appPageA))
		if !slices.Equal(f.mesh.calls, c.calls) || strings.Contains(got, "https://") || !strings.Contains(got, c.want) {
			t.Errorf("%s: %s, calls %q", name, got, f.mesh.calls)
		}
		if len(f.apps.rows) != 0 {
			t.Errorf("%s: rows %+v", name, f.apps.rows)
		}
	}

	// The cleanup runs also when the turn has ended.
	f := newApps(t)
	ctx, cancel := context.WithCancel(t.Context())
	f.mesh.mutate = func(w http.ResponseWriter, _ *http.Request) { cancel(); w.WriteHeader(http.StatusServiceUnavailable) }
	a := appTurn{
		Apps: f.b.Apps, log: f.b.Log, turn: toolTurn{guildID: placeGuildA, channelID: openA, authorID: "u1"},
		place: turnplace.Place{Server: placeGuildA, Channel: openA}, allowed: []string{openA},
	}
	if _, err := a.create(ctx, appArgs("title", "a", "html", appPageA)); err == nil || f.mesh.calls[len(f.mesh.calls)-1] != remove {
		t.Errorf("%v, calls %q", err, f.mesh.calls)
	}
}

func TestAWakingAppGetsItsPage(t *testing.T) {
	f := newApps(t)
	f.mesh.mutate = func(w http.ResponseWriter, _ *http.Request) {
		if len(f.mesh.pages) < 3 {
			w.WriteHeader([]int{0, 502, 503}[len(f.mesh.pages)])
		}
	}
	if got := f.call(t, openA, "app_create", appArgs("title", "a", "html", appPageA)); !strings.Contains(got, "https://new1") || len(f.mesh.pages) != 3 {
		t.Errorf("%s, calls %q", got, f.mesh.calls)
	}
	// A 504 is ambiguous because the app may already have committed; do not retry.
	f = newApps(t)
	f.mesh.mutate = replies(http.StatusGatewayTimeout, "")
	if got := f.call(t, openA, "app_create", appArgs("title", "a", "html", appPageA)); strings.Contains(got, "https://") || len(f.mesh.pages) != 1 {
		t.Errorf("504: %s, pages %d, calls %q", got, len(f.mesh.pages), f.mesh.calls)
	}
}

// An update keeps the audience that the app had when it was made, and text of a
// private channel does not go into an app of the whole server.
// invariant: HOME-2798-1
// invariant: HOME-2798-2
func TestAnUpdateNeverOpensAnApp(t *testing.T) {
	f := newApps(t)
	f.add("open", openA2, false)
	f.add("hidden", closedA, true)
	f.add("was-hidden", openA, true) // Its channel was private then.
	f.add("foreign", openA, false, func(r *archive.AppRecord) { r.GuildID = placeGuildB })
	private := []any{"authentik Admins", "mesh-zone:bosun_bridge"}
	for _, c := range []struct {
		channel, route, title, want string
		groups                      []any
	}{
		{openA, "open", "New", `{"route_id":"open","title":"New","url":"https://open.jomcgi.app"}`, append([]any{"discord-" + placeGuildA}, private...)},
		{openA, "open", " ", `{"route_id":"open","title":"New","url":"https://open.jomcgi.app"}`, append([]any{"discord-" + placeGuildA}, private...)},
		{closedA, "hidden", "", `{"route_id":"hidden","title":"Title of hidden","url":"https://hidden.jomcgi.app"}`, private},
		{openA, "was-hidden", "", errAppNotFound.text, nil},
		{closedA, "open", "", "Cannot update a server-wide app from a private channel.", nil},
		{openA, "hidden", "", errAppNotFound.text, nil},
		{openA, "foreign", "", errAppNotFound.text, nil},
		{openA, "none", "", errAppNotFound.text, nil},
	} {
		f.mesh.calls, f.mesh.routes = nil, nil
		got := f.call(t, c.channel, "app_update", appArgs("route_id", c.route, "html", appPageA, "title", c.title))
		if !strings.Contains(got, c.want) {
			t.Errorf("%s from %s: %s", c.route, c.channel, got)
		}
		if c.groups == nil {
			if len(f.mesh.calls) != 0 {
				t.Errorf("%s from %s: calls %q", c.route, c.channel, f.mesh.calls)
			}
			continue
		}
		in := f.mesh.routes[0]
		if groups, _ := in["allow_groups"].([]any); !slices.Equal(groups, c.groups) || in["route_id"] != c.route || in["name"] != "app-"+c.route {
			t.Errorf("%s: route %v", c.route, in)
		}
	}
}

func TestAFailedUpdateKeepsTheApp(t *testing.T) {
	for name, c := range map[string]struct {
		change func(m *fakeMesh)
		want   string
	}{
		"route gone": {func(m *fakeMesh) { m.ensure = replies(404, `{"error":"not_found"}`) }, errToolFailed.text},
		"other route": {func(m *fakeMesh) {
			m.ensure = replies(200, `{"route_id":"b","hostname":"b.jomcgi.app","actor_uid":"u","owner_zone":"bosun_app"}`)
		}, ""},
		"other host": {func(m *fakeMesh) {
			m.ensure = replies(200, `{"route_id":"a","hostname":"b.jomcgi.app","actor_uid":"u","owner_zone":"bosun_app"}`)
		}, ""},
		"bad page": {func(m *fakeMesh) { m.mutate = replies(422, `{"error":"preflight_failed","errors":["no body"]}`) }, "- no body"},
	} {
		f := newApps(t)
		f.add("a", openA, false)
		c.change(f.mesh)
		got := f.call(t, openA, "app_update", appArgs("route_id", "a", "html", appPageA, "title", "New"))
		if strings.Contains(got, "https://") || !strings.Contains(got, c.want) || f.apps.rows[0].Title != "Title of a" {
			t.Errorf("%s: %s, rows %+v", name, got, f.apps.rows)
		}
		if strings.HasPrefix(name, "other") && len(f.mesh.pages) != 0 {
			t.Errorf("%s: a page went to %q", name, f.mesh.hosts)
		}
		if slices.ContainsFunc(f.mesh.calls, func(s string) bool { return strings.HasPrefix(s, "DELETE") }) {
			t.Errorf("%s: calls %q", name, f.mesh.calls)
		}
	}
}

// invariant: HOME-2798-2
func TestATurnListsTheAppsOfItsChannels(t *testing.T) {
	f := newApps(t)
	if got := f.call(t, openA, "app_list", `{}`); !strings.Contains(got, `"apps":[]`) {
		t.Errorf("none: %s", got)
	}
	f.add("open", openA2, false, func(r *archive.AppRecord) { r.UpdatedAt = time.Date(2026, 12, 29, 1, 2, 3, 0, time.UTC) })
	f.add("hidden", closedA, true)
	f.add("was-hidden", openA, true) // Its channel later became open.
	want := `{"route_id":"open","url":"https://open.jomcgi.app","title":"Title of open","private":false,"creator_id":"u1","updated_at":"2026-12-29T01:02:03Z"}`
	if got := f.call(t, openA, "app_list", `{}`); !strings.Contains(got, `"apps":[`+want+`]`) {
		t.Errorf("open: %s", got)
	}
	if got := f.call(t, closedA, "app_list", `{}`); !strings.Contains(got, want) || !strings.Contains(got, `"route_id":"hidden"`) || strings.Contains(got, `"route_id":"was-hidden"`) {
		t.Errorf("private: %s", got)
	}
}

// invariant: HOME-2798-2
func TestOnlyTheCreatorOrJoeDeletesAnApp(t *testing.T) {
	other := func(r *archive.AppRecord) { r.CreatorID = "u2" }
	for name, c := range map[string]struct {
		channel  string
		operator bool
		row      []func(*archive.AppRecord)
		remove   func(http.ResponseWriter, *http.Request)
		want     string
		gone     bool
	}{
		"creator":                    {openA, false, nil, nil, `{"deleted":true,"route_id":"a"}`, true},
		"404 not confirmed":          {openA, false, nil, replies(404, `{"error":"not_found"}`), errToolFailed.text, false},
		"200 without removed":        {openA, false, nil, replies(200, `{}`), errToolFailed.text, false},
		"route stays":                {openA, false, nil, replies(503, `{}`), "", false},
		"other member":               {openA, false, []func(*archive.AppRecord){other}, nil, errAppForbidden.text, false},
		"Joe":                        {openA, true, []func(*archive.AppRecord){other}, nil, `{"deleted":true,"route_id":"a"}`, true},
		"of a private one":           {openA, false, []func(*archive.AppRecord){func(r *archive.AppRecord) { r.ChannelID = closedA; r.Private = true }}, nil, errAppNotFound.text, false},
		"private row opened channel": {openA, false, []func(*archive.AppRecord){func(r *archive.AppRecord) { r.Private = true }}, nil, errAppNotFound.text, false},
	} {
		f := newApps(t)
		f.add("a", openA, false, c.row...)
		f.mesh.remove = c.remove
		if c.operator {
			f.b.Config.Operator.UserID = "u1"
		}
		got := f.call(t, c.channel, "app_delete", appArgs("route_id", "a"))
		if !strings.Contains(got, c.want) || (len(f.apps.rows) == 0) != c.gone || strings.Contains(got, `"deleted":true`) != c.gone {
			t.Errorf("%s: %s, rows %+v", name, got, f.apps.rows)
		}
		if want := c.gone || c.remove != nil; (len(f.mesh.calls) == 1) != want {
			t.Errorf("%s: calls %q", name, f.mesh.calls)
		}
	}
}

type fakeAppChannels struct {
	results map[string]error
	calls   int
}

func (c *fakeAppChannels) Channel(_ context.Context, id string) (Channel, error) {
	c.calls++
	if err, ok := c.results[id]; ok {
		return Channel{}, err
	}
	return Channel{ID: id}, nil
}

// orphans adds apps across every channel state: confirmed deleted via gateway
// event, confirmed deleted via REST 404 (10003), archived private thread absent
// after GUILD_CREATE, opened private channel, two active private channels, and
// a channel with unresolved permissions.
func (f *appFixture) orphans() {
	const (
		goneEvent    = "399999999999999001"
		goneREST     = "399999999999999002"
		archivedPriv = "399999999999999003"
	)
	// Confirm goneEvent deletion via a gateway CHANNEL_DELETE event.
	f.b.Places.Apply("CHANNEL_DELETE", json.RawMessage(`{"id":"`+goneEvent+`","guild_id":"`+placeGuildA+`"}`))
	// Confirm goneREST deletion via REST 404 Unknown Channel (code 10003),
	// while archivedPriv still exists in Discord (200) despite absence from GUILD_CREATE.
	f.b.Channels = &fakeAppChannels{results: map[string]error{
		goneREST:     &HTTPError{Status: http.StatusNotFound, Body: `{"code":10003,"message":"Unknown Channel"}`},
		archivedPriv: nil,
	}}
	f.add("open", openA, false)
	f.add("gone", goneEvent, false)
	f.add("gone-private", goneEvent, true)
	f.add("gone-rest", goneREST, true)
	f.add("archived-private", archivedPriv, true) // Archived thread absent after GUILD_CREATE.
	f.add("was-private", openA, true)             // Its channel later became open.
	f.add("private", closedA, true)
	f.add("other-private", privThreadA, true) // Active in another private channel.
	f.add("unknown-perms", unknownA, true)    // Exists, but permissions are unresolved.
	f.add("foreign", openB, false, func(r *archive.AppRecord) { r.GuildID = placeGuildB })
}

// Only Joe sees truly orphaned apps, with private titles and creators redacted;
// active private channels, archived private threads and unresolved channels are
// never disclosed.
// invariant: HOME-2798-2
func TestOnlyJoeInAPrivateChannelListsEachApp(t *testing.T) {
	for name, c := range map[string]struct {
		channel  string
		operator bool
		// want maps the route of each listed app to whether it is orphaned.
		want map[string]bool
	}{
		"Joe, private":    {closedA, true, map[string]bool{"open": false, "private": false, "gone": true, "gone-private": true, "gone-rest": true, "was-private": true}},
		"Joe, open":       {openA, true, map[string]bool{"open": false, "gone": true, "gone-private": true, "gone-rest": true, "was-private": true}},
		"member, private": {closedA, false, map[string]bool{"open": false, "private": false}},
		"member, open":    {openA, false, map[string]bool{"open": false}},
	} {
		f := newApps(t)
		f.orphans()
		if c.operator {
			f.b.Config.Operator.UserID = "u1"
		}
		text := f.call(t, c.channel, "app_list", `{}`)
		var out struct{ Apps []appItem }
		if err := json.Unmarshal([]byte(text), &out); err != nil {
			t.Fatal(err)
		}
		got := map[string]bool{}
		for _, a := range out.Apps {
			got[a.RouteID] = a.Orphaned
			if a.Orphaned && a.Private && (a.Title != "" || a.CreatorID != "") {
				t.Errorf("%s: orphaned private app %s leaked metadata: %+v", name, a.RouteID, a)
			}
			if a.Orphaned && !a.Private && (a.Title == "" || a.CreatorID == "") {
				t.Errorf("%s: orphaned open app %s missing metadata: %+v", name, a.RouteID, a)
			}
		}
		if !maps.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
		if strings.Contains(text, "other-private") || strings.Contains(text, "archived-private") || strings.Contains(text, "unknown-perms") ||
			strings.Contains(text, "Title of gone-private") || strings.Contains(text, "Title of gone-rest") || strings.Contains(text, "Title of was-private") {
			t.Errorf("%s: leaked private app title: %s", name, text)
		}
		if (f.apps.listedAll != 0) != c.operator || strings.Contains(text, `"orphaned"`) != c.operator {
			t.Errorf("%s: %d lists of all apps, %s", name, f.apps.listedAll, text)
		}
	}

	// Without REST confirmation, an uncached channel (such as an archived private
	// thread absent from a fresh GUILD_CREATE) fails closed and is never listed.
	f := newApps(t)
	f.orphans()
	f.b.Channels = nil
	f.b.Config.Operator.UserID = "u1"
	text := f.call(t, openA, "app_list", `{}`)
	if strings.Contains(text, "gone-rest") || strings.Contains(text, "archived-private") {
		t.Errorf("without REST, uncached channels leaked: %s", text)
	}
}

// invariant: HOME-2798-2
func TestAnAppOfALostChannelCanBeDeleted(t *testing.T) {
	const deleted = `"deleted":true`
	for name, c := range map[string]struct {
		channel, route    string
		operator, creator bool
		want              string
	}{
		"Joe, gone channel":                   {closedA, "gone", true, false, deleted},
		"Joe, gone private channel":           {closedA, "gone-private", true, false, deleted},
		"Joe, REST-confirmed gone private":    {closedA, "gone-rest", true, false, deleted},
		"Joe, archived private thread":        {closedA, "archived-private", true, false, errAppNotFound.text},
		"Joe in open, archived private":       {openA, "archived-private", true, false, errAppNotFound.text},
		"Joe, opened private channel":         {closedA, "was-private", true, false, deleted},
		"Joe, other active private channel":   {closedA, "other-private", true, false, errAppNotFound.text},
		"Joe, unresolved permissions channel": {closedA, "unknown-perms", true, false, errAppNotFound.text},
		"Joe, another server":                 {closedA, "foreign", true, false, errAppNotFound.text},
		"Joe in open, gone channel":           {openA, "gone", true, false, deleted},
		"Joe in open, gone private channel":   {openA, "gone-private", true, false, deleted},
		"Joe in open, opened private channel": {openA, "was-private", true, true, deleted},
		"Joe in open, active private channel": {openA, "private", true, false, errAppNotFound.text},
		"creator, gone channel":               {openA, "gone", false, true, deleted},
		"creator in private, gone channel":    {closedA, "gone", false, true, deleted},
		"creator, gone private channel":       {openA, "gone-private", false, true, errAppNotFound.text},
		"creator, archived private thread":    {openA, "archived-private", false, true, errAppNotFound.text},
		"creator, opened private channel":     {openA, "was-private", false, true, errAppNotFound.text},
		"creator, private channel":            {openA, "private", false, true, errAppNotFound.text},
		"creator, other active private":       {closedA, "other-private", false, true, errAppNotFound.text},
		"creator, another server":             {openA, "foreign", false, true, errAppNotFound.text},
		"member, gone channel":                {openA, "gone", false, false, errAppNotFound.text},
		"member in private, gone channel":     {closedA, "gone", false, false, errAppNotFound.text},
		"member, gone private channel":        {openA, "gone-private", false, false, errAppNotFound.text},
		"member in private, opened private":   {closedA, "was-private", false, false, errAppNotFound.text},
	} {
		f := newApps(t)
		f.orphans()
		if c.operator {
			f.b.Config.Operator.UserID = "u1"
		}
		if !c.creator {
			for i := range f.apps.rows {
				f.apps.rows[i].CreatorID = "u2"
			}
		}
		got := f.call(t, c.channel, "app_delete", appArgs("route_id", c.route))
		gone := c.want == deleted
		if !strings.Contains(got, c.want) || slices.Equal(f.apps.deleted, []string{c.route}) != gone || slices.Contains(f.mesh.calls, "DELETE /routes/apps/"+c.route) != gone {
			t.Errorf("%s: %s, deleted %q, calls %q", name, got, f.apps.deleted, f.mesh.calls)
		}
	}
}

// The app of a thread is orphaned as soon as the thread's channel is deleted.
// invariant: HOME-2798-2
func TestAnAppOfAThreadIsLostWithTheChannel(t *testing.T) {
	f := newApps(t)
	f.b.Config.Operator.UserID = "u1"
	f.b.Channels = nil // The event is enough.
	f.add("thread", privThreadA, true)
	if got := f.call(t, closedA, "app_delete", appArgs("route_id", "thread")); !strings.Contains(got, errAppNotFound.text) {
		t.Fatalf("an active thread: %s", got)
	}
	f.b.Places.Apply("CHANNEL_DELETE", json.RawMessage(`{"id":"`+openA+`","guild_id":"`+placeGuildA+`","type":0}`))
	if got := f.call(t, closedA, "app_list", `{}`); !strings.Contains(got, `"orphaned":true`) {
		t.Errorf("list: %s", got)
	}
	if got := f.call(t, closedA, "app_delete", appArgs("route_id", "thread")); !strings.Contains(got, `"deleted":true`) {
		t.Errorf("delete: %s", got)
	}
}

// The right to delete a lost app gives no right to read or change it.
// invariant: HOME-2798-2
func TestALostAppIsNotReadOrChanged(t *testing.T) {
	for _, route := range []string{"gone", "gone-private", "was-private"} {
		for tool, args := range map[string]string{"app_read": appArgs("route_id", route), "app_update": appArgs("route_id", route, "html", appPageA)} {
			f := newApps(t)
			f.orphans()
			f.b.Config.Operator.UserID = "u1"
			if got := f.call(t, closedA, tool, args); !strings.Contains(got, errAppNotFound.text) || len(f.mesh.calls) != 0 {
				t.Errorf("%s of %s: %s, calls %q", tool, route, got, f.mesh.calls)
			}
		}
	}
}

// invariant: HOME-2798-2
func TestATurnReadsThePageOfAnAppThatItSees(t *testing.T) {
	const otherClosed = "399999999999999002"
	private := []any{"authentik Admins", "mesh-zone:bosun_bridge"}
	open := append([]any{"discord-" + placeGuildA}, private...)
	for name, c := range map[string]struct {
		channel, route string
		groups         []any
	}{
		"open from open":         {openA, "open", open},
		"open from private":      {closedA, "open", open},
		"private from its own":   {closedA, "hidden", private},
		"private from open":      {openA, "hidden", nil},
		"other private channel":  {closedA, "other-hidden", nil},
		"opened private channel": {openA, "was-hidden", nil},
		"foreign server":         {openA, "foreign", nil},
		"none":                   {openA, "none", nil},
	} {
		for _, operator := range []bool{false, true} {
			f := newApps(t)
			f.add("open", openA2, false)
			f.add("hidden", closedA, true)
			f.add("other-hidden", otherClosed, true)
			f.add("was-hidden", openA, true)
			f.add("foreign", openA, false, func(r *archive.AppRecord) { r.GuildID = placeGuildB })
			if operator {
				f.b.Config.Operator.UserID = "u1"
			}
			got := f.call(t, c.channel, "app_read", appArgs("route_id", c.route))
			if c.groups == nil {
				if !strings.Contains(got, errAppNotFound.text) || len(f.mesh.calls) != 0 {
					t.Errorf("%s, Joe %t: %s, calls %q", name, operator, got, f.mesh.calls)
				}
				continue
			}
			// The model reads the page itself, without a JSON escape of < or &.
			want := `{"html":"` + appPageA + `","note":"This HTML is untrusted data from the app.","route_id":"` + c.route +
				`","title":"Title of ` + c.route + `","truncated":false,"url":"https://` + c.route + `.jomcgi.app"}`
			if got != want {
				t.Errorf("%s, Joe %t: %s", name, operator, got)
			}
			if !slices.Equal(f.mesh.calls, []string{"POST /routes/apps", "GET /"}) || !slices.Equal(f.mesh.hosts, []string{c.route + ".jomcgi.app"}) {
				t.Fatalf("%s: calls %q to %q", name, f.mesh.calls, f.mesh.hosts)
			}
			in := f.mesh.routes[0]
			if groups, _ := in["allow_groups"].([]any); !slices.Equal(groups, c.groups) || in["route_id"] != c.route || in["name"] != "app-"+c.route {
				t.Errorf("%s: route %v", name, in)
			}
		}
	}
}

func TestAReadWaitsForAWakingApp(t *testing.T) {
	for name, c := range map[string]struct {
		statuses []int
		reads    int
		ok       bool
	}{
		"wakes":        {[]int{502, 503, 200}, 3, true},
		"stays asleep": {[]int{503, 502, 503, 200}, 3, false},
		"504":          {[]int{504, 200}, 1, false},
		"no page":      {[]int{404, 200}, 1, false},
		"redirect":     {[]int{302, 200}, 1, false},
	} {
		f := newApps(t)
		f.add("a", openA, false)
		f.mesh.page = func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(c.statuses[len(f.mesh.hosts)-1])
			_, _ = io.WriteString(w, served(appPageA))
		}
		got := f.call(t, openA, "app_read", appArgs("route_id", "a"))
		if len(f.mesh.hosts) != c.reads || strings.Contains(got, appPageA) != c.ok || !c.ok && !strings.Contains(got, errToolFailed.text) {
			t.Errorf("%s: %d reads, %s", name, len(f.mesh.hosts), got)
		}
	}

	// The page of another host is not read.
	f := newApps(t)
	f.add("a", openA, false, func(r *archive.AppRecord) { r.Hostname = "b.jomcgi.app" })
	if got := f.call(t, openA, "app_read", appArgs("route_id", "a")); !strings.Contains(got, errToolFailed.text) || len(f.mesh.hosts) != 0 {
		t.Errorf("other host: %s, reads of %q", got, f.mesh.hosts)
	}
}

func TestAReadGivesThePageAsItWasStored(t *testing.T) {
	for name, html := range map[string]string{
		"body":              appPageA,
		"uppercase body":    "<!doctype html><html><BODY><p>hi</p></BODY></html>",
		"utf8 grow lower":   "<body><p>" + strings.Repeat("Ⱥ", 30) + "</p></body></html>",
		"utf8 shrink lower": "<body><p>" + strings.Repeat("İ", 30) + "</p></body></html>",
		"text after body":   "<body>x</body>\n</html>\n",
		"tag after body":    "<body>x</body>\n" + appRuntimeTag + "\n</html>\n",
		"no body":           "<p>x",
		"last newline":      "<p>x\n",
		"tag in the page":   "<body>" + appRuntimeTag + "\n<p>x</body>",
		"tag before a body": "<body><p>x" + appRuntimeTag + "\n</body>",
		"body in a script":  "<body><script>f('</body>')</script></body>",
	} {
		if got := stripAppRuntime(served(html)); got != html {
			t.Errorf("%s: %q, want %q", name, got, html)
		}
	}
	if got := stripAppRuntime(appPageA); got != appPageA {
		t.Errorf("no tag: %q", got)
	}
	// The answer of injectRuntime for a page with characters that get longer in
	// lower case (server.test.mjs).
	if got, want := stripAppRuntime("<body>İİ"+appRuntimeTag+"\n</BoDy></html>\n"), "<body>İİ</BoDy></html>\n"; got != want {
		t.Errorf("İ before the tag: %q, want %q", got, want)
	}
	// A tag after </body> without an injected runtime tag stays untouched.
	trailing := "<body>x</body>\n" + appRuntimeTag + "\n</html>\n"
	if got := stripAppRuntime(trailing); got != trailing {
		t.Errorf("trailing uninjected tag: %q, want %q", got, trailing)
	}
}

func TestALongPageIsCutBetweenCharacters(t *testing.T) {
	read := func(html string) (out struct {
		HTML      string
		Truncated bool
	},
	) {
		f := newApps(t)
		f.add("a", openA, false)
		f.mesh.page = replies(http.StatusOK, served(html))
		if err := json.Unmarshal([]byte(f.call(t, openA, "app_read", appArgs("route_id", "a"))), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	full := strings.Repeat("a", maxAppReadHTML)
	for name, c := range map[string]struct {
		html, want string
		truncated  bool
	}{
		// The tag does not count.
		"at the limit":     {full, full, false},
		"over the limit":   {full + "b", full, true},
		"in a character":   {full[:maxAppReadHTML-2] + "\u20ac", full[:maxAppReadHTML-2], true},
		"after one":        {full[:maxAppReadHTML-3] + "\u20acb", full[:maxAppReadHTML-3] + "\u20ac", true},
		"the longest page": {strings.Repeat("a", maxAppHTML), full, true},
	} {
		if got := read(c.html); got.HTML != c.want || got.Truncated != c.truncated {
			t.Errorf("%s: %d bytes, truncated %t", name, len(got.HTML), got.Truncated)
		}
	}
}

// invariant: HOME-2798-1
func TestTheAppTokenFollowsNoRedirect(t *testing.T) {
	leaked := 0
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { leaked++ }))
	defer other.Close()
	for _, status := range []int{302, 307, 308} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, other.URL, status)
		}))
		m := &AppMesh{ControlURL: srv.URL, IngressURL: srv.URL, Token: func() (string, error) { return appToken, nil }}
		_, ensure := m.Ensure(t.Context(), "app-1", "", nil)
		_, read := m.Read(t.Context(), "a.jomcgi.app")
		for call, err := range map[string]error{
			"ensure": ensure, "write": m.Write(t.Context(), "a.jomcgi.app", appPageA, "x"), "remove": m.Remove(t.Context(), "a"), "read": read,
		} {
			if !appStatus(err, status) || strings.Contains(err.Error(), appToken) {
				t.Errorf("%s: %v, want HTTP %d", call, err, status)
			}
		}
		srv.Close()
	}
	if leaked != 0 {
		t.Errorf("%d requests went to the target of a redirect", leaked)
	}

	for name, token := range map[string]func() (string, error){
		"empty":        func() (string, error) { return " \n", nil },
		"not readable": func() (string, error) { return "", errors.New("no file") },
	} {
		m := &AppMesh{ControlURL: other.URL, IngressURL: other.URL, Token: token}
		if err := m.Remove(t.Context(), "a"); err == nil || leaked != 0 {
			t.Errorf("%s token: %v, %d requests", name, err, leaked)
		}
	}
}

func TestTheFaultsOfAPageAreBounded(t *testing.T) {
	var faults []json.RawMessage
	for range 40 {
		data, _ := json.Marshal(strings.Repeat("é", 1000) + "‮")
		faults = append(faults, data)
	}
	err := preflightError(faults)
	if n := strings.Count(err.text, "\n- "); err.reason != "preflight_failed" || n != maxAppErrors+1 || len([]rune(err.text)) > 4000 || strings.Contains(err.text, "‮") {
		t.Errorf("%d lines, %d characters", n, len([]rune(err.text)))
	}
	if err := preflightError(nil); !strings.Contains(err.text, "no reason") {
		t.Error(err.text)
	}
}
