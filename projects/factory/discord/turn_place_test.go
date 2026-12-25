package discord

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
	"github.com/jomcgi/homelab/projects/factory/broker/internal/fakes"
	"github.com/jomcgi/homelab/projects/factory/discord/artifacts"
	"github.com/jomcgi/homelab/projects/factory/discord/turnplace"
)

// Two servers and their channels. All the IDs are invented.
const (
	placeGuildA = "111111111111111111"
	placeGuildB = "222222222222222222"

	openA       = "311111111111111111"
	openA2      = "311111111111111112"
	closedA     = "311111111111111113"
	adultA      = "311111111111111114"
	unknownA    = "311111111111111115" // Discord sent no permissions.
	threadA     = "311111111111111116"
	privThreadA = "311111111111111117"
	closedThrA  = "311111111111111118" // A public thread in closedA.
	missingA    = "311111111111111119" // Discord never sent it.
	orphanA     = "311111111111111120" // A thread in missingA.
	nestedA     = "311111111111111121" // A thread in threadA.
	openB       = "322222222222222221"
)

const placeRoles = `"roles":[{"id":"%s","permissions":"66560"},{"id":"399999999999999999","permissions":"0"}]`

func placeEvents(p *Places) {
	p.Apply("READY", json.RawMessage(`{}`))
	p.Apply("GUILD_CREATE", json.RawMessage(`{"id":"`+placeGuildA+`","name":"a",`+fmt.Sprintf(placeRoles, placeGuildA)+`,"channels":[
		{"id":"`+openA+`","type":0,"permission_overwrites":[]},
		{"id":"`+openA2+`","type":0,"permission_overwrites":[]},
		{"id":"`+closedA+`","type":0,"permission_overwrites":[{"id":"399999999999999999","allow":"0","deny":"1024"}]},
		{"id":"`+adultA+`","type":0,"nsfw":true,"permission_overwrites":[]},
		{"id":"`+unknownA+`","type":0}],
		"threads":[{"id":"`+threadA+`","type":11,"parent_id":"`+openA+`"},{"id":"`+privThreadA+`","type":12,"parent_id":"`+openA+`"},
		{"id":"`+closedThrA+`","type":11,"parent_id":"`+closedA+`"},{"id":"`+orphanA+`","type":11,"parent_id":"`+missingA+`"},
		{"id":"`+nestedA+`","type":11,"parent_id":"`+threadA+`"}]}`))
	p.Apply("GUILD_CREATE", json.RawMessage(`{"id":"`+placeGuildB+`","name":"b",`+fmt.Sprintf(placeRoles, placeGuildB)+`,"channels":[
		{"id":"`+openB+`","type":0,"permission_overwrites":[]}]}`))
}

// The bridge names the folder of a server only for a channel that each member
// can read, and private only for a channel whose permissions do not let every
// member read it. A channel that it does not know has no place.
// invariant: HOME-2675-1
// invariant: HOME-2675-2
func TestATurnsPlaceIsWhatTheBridgeKnows(t *testing.T) {
	p := &Places{}
	// want is a server, private/ and a server, or the reason for no place.
	check := func(step, guild, channel, want string) {
		t.Helper()
		server, private := strings.CutPrefix(want, "private/")
		place, unknown := turnplace.Place{Server: server, Channel: channel, Private: private}, ""
		if want == "no_session" || want == "server_not_sent" || want == "channel_not_known" {
			place, unknown = turnplace.Place{}, want
		}
		if got, reason := p.turnPlace(guild, channel); got != place || reason != unknown {
			t.Errorf("%s: %+v %q, want %+v %q", step, got, reason, place, unknown)
		}
	}
	check("before a session", placeGuildA, openA, "no_session")
	placeEvents(p)
	for _, c := range []struct{ name, guild, channel, folder string }{
		{"open", placeGuildA, openA, placeGuildA},
		{"another open channel", placeGuildA, openA2, placeGuildA},
		{"another server", placeGuildB, openB, placeGuildB},
		{"thread in an open channel", placeGuildA, threadA, placeGuildA},
		{"a role cannot read it", placeGuildA, closedA, "private/" + placeGuildA},
		{"thread in a closed channel", placeGuildA, closedThrA, "private/" + placeGuildA},
		{"private thread", placeGuildA, privThreadA, "private/" + placeGuildA},
		{"age-restricted", placeGuildA, adultA, "private/" + placeGuildA},
		{"no permissions sent", placeGuildA, unknownA, "channel_not_known"},
		{"unknown channel", placeGuildA, missingA, "channel_not_known"},
		{"thread in an unknown channel", placeGuildA, orphanA, "channel_not_known"},
		{"thread in a thread", placeGuildA, nestedA, "channel_not_known"},
		{"channel of another server", placeGuildB, openA, "channel_not_known"},
		{"unknown server", "333333333333333333", openA, "server_not_sent"},
		{"no server ID", "", openA, "server_not_sent"},
	} {
		check(c.name, c.guild, c.channel, c.folder)
	}

	apply := func(event, data string) { p.Apply(event, json.RawMessage(data)) }
	apply("CHANNEL_UPDATE", `{"id":"`+openA+`","guild_id":"`+placeGuildA+`","type":0,"permission_overwrites":[{"id":"`+placeGuildA+`","allow":"0","deny":"1024"}]}`)
	check("the channel closed", placeGuildA, openA, "private/"+placeGuildA)
	check("its thread closed", placeGuildA, threadA, "private/"+placeGuildA)
	p.disconnected()
	check("no session", placeGuildA, openA2, "no_session")
	check("no session, a closed channel", placeGuildA, closedA, "no_session")
	apply("RESUMED", `{}`)
	check("the session came back", placeGuildA, openA2, placeGuildA)
	apply("READY", `{}`)
	check("a new session, before it sends the server", placeGuildA, openA2, "server_not_sent")
	check("a private thread before the server", placeGuildA, privThreadA, "server_not_sent")
	apply("GUILD_UPDATE", `{"id":"`+placeGuildA+`","name":"a","roles":[{"id":"`+placeGuildA+`","permissions":"66560"}]}`)
	apply("GUILD_ROLE_UPDATE", `{"guild_id":"`+placeGuildA+`","role":{"id":"`+placeGuildA+`","permissions":"66560"}}`)
	check("a new session that sent only the roles", placeGuildA, openA2, "server_not_sent")
	placeEvents(p)
	check("the server came", placeGuildA, openA2, placeGuildA)
	apply("GUILD_DELETE", `{"id":"`+placeGuildA+`","unavailable":true}`)
	check("an outage", placeGuildA, openA2, "server_not_sent")
	check("an outage of another server", placeGuildB, openB, placeGuildB)

	p = nil
	check("no cache", placeGuildA, openA, "no_session")
}

// One value that is missing or does not parse leaves the whole channel unknown,
// also when another value closes it.
// invariant: HOME-2675-2
func TestAPermissionThatIsNotKnownGivesNoPlace(t *testing.T) {
	const closing = `{"id":"399999999999999999","allow":"0","deny":"1024"}`
	for name, c := range map[string]struct{ role, channel string }{
		"no overwrites":                 {"66560", `"type":0`},
		"no overwrites, age-restricted": {"66560", `"type":0,"nsfw":true`},
		"a bad deny":                    {"66560", `"type":0,"permission_overwrites":[{"id":"1","allow":"0","deny":"x"}]`},
		"a bad allow":                   {"66560", `"type":0,"permission_overwrites":[{"id":"1","allow":"","deny":"0"}]`},
		"a bad value, age-restricted":   {"66560", `"type":0,"nsfw":true,"permission_overwrites":[{"id":"1","allow":"","deny":"0"}]`},
		"a bad value after a closing":   {"66560", `"type":0,"permission_overwrites":[` + closing + `,{"id":"1","allow":"","deny":"0"}]`},
		"a bad role":                    {"x", `"type":0,"permission_overwrites":[` + closing + `]`},
		"no role":                       {"", `"type":0,"permission_overwrites":[]`},
	} {
		p := &Places{}
		p.Apply("READY", json.RawMessage(`{}`))
		p.Apply("GUILD_CREATE", json.RawMessage(`{"id":"`+placeGuildA+`","name":"a","roles":[{"id":"`+placeGuildA+`","permissions":"`+c.role+`"}],
			"channels":[{"id":"`+openA+`",`+c.channel+`}],"threads":[{"id":"`+threadA+`","type":11,"parent_id":"`+openA+`"}]}`))
		for _, channel := range []string{openA, threadA} {
			if got, reason := p.turnPlace(placeGuildA, channel); got != (turnplace.Place{}) || reason != "channel_not_known" {
				t.Errorf("%s: %s: %+v %q", name, channel, got, reason)
			}
		}
	}
}

// placeTurns is a bridge whose default agent is a direct-ATE runner on the pool
// that all servers share. run runs one turn and returns its egress rules.
func placeTurns(t *testing.T, servers ...string) (b *Bridge, fake *fakeArtifacts, run func(guild, channel string) []string, last func() []string) {
	t.Helper()
	r, fake, ate := turnFixture(t)
	r.Pool.MCPServers = servers
	r.MCPServers = r.Pool.PlaceMCPServers()
	r.ArtifactsActorHost, r.ClusterDomain = "factory-artifacts.factory.svc", "cluster.test"
	b, _, rep := newBridge(nil)
	b.Agent, b.Places = r.Stateless(), &Places{}
	b.Config.Guilds = map[string]Guild{placeGuildA: {}, placeGuildB: {}}
	placeEvents(b.Places)
	n := 0
	run = func(guild, channel string) []string {
		t.Helper()
		n++
		ate.createdPolicies = nil
		m := tagged(fmt.Sprint(n), "publish a page in server "+placeGuildB)
		m.GuildID, m.ChannelID = guild, channel
		b.Turn(t.Context(), m)
		if len(rep.sent) != n || !strings.Contains(fmt.Sprintf("%+v", rep.sent[n-1]), "Hello from Bosun.") {
			t.Fatalf("turn %d has no answer: %+v", n, rep.sent)
		}
		// egressRules leaves out the lifetime of the token.
		for _, rule := range ate.createdPolicies[0].GetEgressPolicy().GetRules() {
			for _, h := range rule.GetHttp().GetEffects().GetReplaceHeaders() {
				if got := h.GetActorJwt().GetExpirationSeconds(); got != 900 {
					t.Errorf("%v: a token for %d seconds, want 900", rule.GetHttp().GetHostnames(), got)
				}
			}
		}
		return egressRules(t, ate)
	}
	// last returns the audiences of the last turn's rule for the service, nil
	// when it has no such rule.
	last = func() []string {
		t.Helper()
		for _, rule := range ate.createdPolicies[0].GetEgressPolicy().GetRules() {
			if http := rule.GetHttp(); slices.Contains(http.GetHostnames(), "bosun-artifacts.factory-discord.svc") {
				return http.GetEffects().GetReplaceHeaders()[0].GetActorJwt().GetAudiences()
			}
		}
		return nil
	}
	return b, fake, run, last
}

var defaultTurnRules = []string{
	"factory-artifacts.factory.svc.cluster.test,factory-artifacts.factory.svc [8080] Authorization=Bearer [factory-artifacts]",
	"factory-broker.factory.svc.cluster.test,factory-broker.factory.svc [80 8080] Authorization=Bearer [factory-broker] x-api-key=[factory-broker]",
}

// One runner serves each server and channel. Each turn signs its own place, and
// no turn signs the place of an earlier one.
// invariant: HOME-2675-1
func TestEachTurnSignsItsOwnPlace(t *testing.T) {
	b, _, run, _ := placeTurns(t, "bosun-artifacts")
	for _, c := range []struct{ guild, channel, place string }{
		{placeGuildA, openA, placeGuildA + "/" + openA},
		{placeGuildB, openB, placeGuildB + "/" + openB},
		{placeGuildA, openA2, placeGuildA + "/" + openA2},
		{placeGuildA, closedA, "private/" + placeGuildA + "/" + closedA},
		{placeGuildA, privThreadA, "private/" + placeGuildA + "/" + privThreadA},
		{placeGuildA, openA, placeGuildA + "/" + openA},
	} {
		want := append(slices.Clone(defaultTurnRules), "bosun-artifacts.factory-discord.svc.cluster.test,bosun-artifacts.factory-discord.svc [8080] Authorization=Bearer [bosun-artifacts bosun-place:"+c.place+"]")
		if got := run(c.guild, c.channel); !slices.Equal(got, want) {
			t.Fatalf("egress rules:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
	// The channel closes, so the next turn there is private.
	b.Places.Apply("CHANNEL_UPDATE", json.RawMessage(`{"id":"`+openA+`","guild_id":"`+placeGuildA+`","type":0,"permission_overwrites":[{"id":"`+placeGuildA+`","allow":"0","deny":"1024"}]}`))
	if got := run(placeGuildA, openA); !strings.HasSuffix(got[len(got)-1], " bosun-place:private/"+placeGuildA+"/"+openA+"]") {
		t.Errorf("rule %s", got[len(got)-1])
	}
}

// Without a place-bound server in its pool, as the values of today, a default
// turn has the two rules and the command of today. personal-mcp stays with the
// runner of its own server. A place-bound server adds a rule and no tool.
func TestADefaultTurnOfTodayDoesNotChange(t *testing.T) {
	command := []string{
		"claude", "--print", "--output-format", "json",
		"--model", "claude-opus-5-5", "--effort", "low", "--max-turns", "1",
		"--system-prompt", "You are Bosun.",
		"--strict-mcp-config", "--disable-slash-commands", "--tools", "", "--",
	}
	for name, c := range map[string]struct {
		servers []string
		rules   int
	}{
		"today":              {nil, 2},
		"personal-mcp":       {[]string{"personal-mcp"}, 2},
		"the artifact tools": {[]string{"bosun-artifacts"}, 3},
	} {
		t.Run(name, func(t *testing.T) {
			_, fake, run, _ := placeTurns(t, c.servers...)
			rules := run(placeGuildA, openA)
			if len(rules) != c.rules || !slices.Equal(rules[:2], defaultTurnRules) {
				t.Errorf("egress rules:\n%s", strings.Join(rules, "\n"))
			}
			if got := fake.reserved.Assignment.Command; len(got) != len(command)+1 || !slices.Equal(got[:len(command)], command) {
				t.Errorf("command = %q", got)
			}
		})
	}
}

// A context that holds no place value, or a bad one, is a fault in the wiring.
// The runner writes no policy, so its actor never starts.
func TestAPlaceBoundServerNeedsAPlace(t *testing.T) {
	for name, ctx := range map[string]context.Context{
		"no place":  t.Context(),
		"bad place": withTurnPlace(t.Context(), turnplace.Place{Server: "general", Channel: openA}),
	} {
		ate := &fakeATEControl{}
		r := &DirectATERunner{MCPServers: []string{"bosun-artifacts"}, ATEClient: ate, ArtifactsActorHost: "factory-artifacts.factory.svc"}
		err := r.ensureActorEgressPolicy(ctx, "factory-discord-agent", "bosun-abc")
		if err == nil || !strings.Contains(err.Error(), "the turn has no place") || len(ate.createdPolicies) != 0 {
			t.Errorf("%s: %v, %d policies", name, err, len(ate.createdPolicies))
		}
	}
}

// artifactBucket is a bucket in memory. It notes each change.
type artifactBucket struct {
	mu      sync.Mutex
	files   map[string]string
	changes []string
}

func (f *artifactBucket) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := strings.TrimPrefix(r.URL.Path, "/bosun-artifacts/")
	switch r.Method {
	case http.MethodPut:
		body, _ := io.ReadAll(r.Body)
		f.files[key] = string(body)
	case http.MethodDelete:
		delete(f.files, key)
		w.WriteHeader(http.StatusNoContent)
	default:
		q := r.URL.Query()
		limit, _ := strconv.Atoi(q.Get("max-keys"))
		_, _ = io.WriteString(w, "<ListBucketResult>")
		for _, k := range slices.Sorted(maps.Keys(f.files)) {
			if strings.HasPrefix(k, q.Get("prefix")) && limit > 0 {
				_, _ = io.WriteString(w, fmt.Sprintf("<Contents><Key>%s</Key><Size>%d</Size></Contents>", k, len(f.files[k])))
				limit--
			}
		}
		_, _ = io.WriteString(w, "</ListBucketResult>")
		return
	}
	f.changes = append(f.changes, r.Method+" "+r.URL.Path)
}

// artifactService is the service on a bucket and an issuer of the test. call
// calls a tool as the gateway does for an actor with audiences. paths holds each
// change of the bucket.
func artifactService(t *testing.T) (bucket *artifactBucket, call func(audiences []string, tool, args string) (code int, body string, paths []string)) {
	t.Helper()
	bucket = &artifactBucket{files: map[string]string{}}
	srv := httptest.NewServer(bucket)
	t.Cleanup(srv.Close)
	s3, err := artifacts.NewS3(srv.URL, "garage", "bosun-artifacts", "GKtest", "secret")
	if err != nil {
		t.Fatal(err)
	}
	idp, key := fakes.NewIdP(t), fakes.NewECSigner(t, "k1")
	idp.Publish(key)
	verifier, err := actorjwt.New(actorjwt.Options{
		Issuer: idp.URL, Audience: "bosun-artifacts", HTTPClient: idp.Client(), AllowedAtespaces: []string{"factory-discord-agent"},
	})
	if err != nil {
		t.Fatal(err)
	}
	limit := artifacts.Limit{Bytes: 1 << 30, Files: 1000}
	service := &artifacts.Handler{
		Store: &artifacts.Store{
			S3: s3, BaseURL: "https://artifact.jomcgi.dev", Servers: map[string]bool{placeGuildA: true, placeGuildB: true},
			Limits: artifacts.Limits{Server: limit, Private: limit},
		},
		Verifier: verifier,
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	call = func(audiences []string, tool, args string) (code int, body string, paths []string) {
		t.Helper()
		claims := fakes.ActorClaims(idp.URL, "", "factory-discord-agent", "bosun-abc", time.Now())
		claims["aud"] = audiences
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+tool+`","arguments":`+args+`}}`))
		req.Header.Set("Authorization", "Bearer "+key.Sign(t, claims))
		w := httptest.NewRecorder()
		service.ServeHTTP(w, req)
		bucket.mu.Lock()
		defer bucket.mu.Unlock()
		paths, bucket.changes = bucket.changes, nil
		return w.Code, w.Body.String(), paths
	}
	return bucket, call
}

// The whole way: the bridge names the audiences, the issuer signs them, and the
// service files the page. The message asks for another server, and so does the
// call.
// invariant: HOME-2675-1
func TestAPageGoesToThePlaceOfItsTurn(t *testing.T) {
	_, call := artifactService(t)
	_, _, run, last := placeTurns(t, "bosun-artifacts")
	const page = `{"path":"a.md","content":"x"}`
	for _, c := range []struct{ guild, channel, folder string }{
		{placeGuildA, openA, placeGuildA},
		{placeGuildB, openB, placeGuildB},
		{placeGuildA, threadA, placeGuildA},
		{placeGuildA, closedA, "private/" + placeGuildA},
		{placeGuildA, privThreadA, "private/" + placeGuildA},
	} {
		run(c.guild, c.channel)
		audiences := last()
		if audiences == nil {
			t.Fatalf("%s: no rule for the artifact service", c.channel)
		}
		for args, folder := range map[string]string{page: c.folder, `{"path":"a.md","content":"x","private":true}`: "private/" + c.guild} {
			code, body, paths := call(audiences, "put", args)
			if want := []string{"PUT /bosun-artifacts/" + folder + "/" + c.channel + "/a.md"}; code != http.StatusOK || !slices.Equal(paths, want) {
				t.Errorf("%s: status %d, stored %q, want %q: %s", c.channel, code, paths, want, body)
			}
		}
		for _, other := range []struct{ tool, args string }{
			{"put", `{"path":"a.md","content":"x","server":"` + placeGuildB + `"}`},
			{"put", `{"path":"a.md","content":"x","channel":"` + openB + `"}`},
			{"list", `{"server":"` + placeGuildB + `"}`},
			{"delete", `{"path":"a.md","server":"` + placeGuildB + `"}`},
		} {
			if _, body, paths := call(audiences, other.tool, other.args); paths != nil || !strings.Contains(body, "Invalid arguments: unknown field") {
				t.Errorf("%s: %s %s changed %q: %s", c.channel, other.tool, other.args, paths, body)
			}
		}
		// The rule without its place is no way in.
		if code, _, paths := call(audiences[:1], "put", page); code != http.StatusForbidden || paths != nil {
			t.Errorf("%s: no place: status %d, stored %q", c.channel, code, paths)
		}
	}
}

// A turn in an open channel makes a private file. When the bridge then does not
// know the channel, the next turn there answers, but has no rule for the service
// and cannot reach the file.
// invariant: HOME-2675-2
func TestATurnInAnUnknownChannelGetsNoToken(t *testing.T) {
	send := func(event, data string) func(*Bridge) {
		return func(b *Bridge) { b.Places.Apply(event, json.RawMessage(data)) }
	}
	remove := send("CHANNEL_DELETE", `{"id":"`+openA+`","guild_id":"`+placeGuildA+`","type":0}`)
	for name, c := range map[string]struct {
		guild, channel string // Of the second turn.
		change         func(*Bridge)
		reason         string
	}{
		"the gateway ended":           {placeGuildA, openA, func(b *Bridge) { b.Places.disconnected() }, "no_session"},
		"no cache":                    {placeGuildA, openA, func(b *Bridge) { b.Places = nil }, "no_session"},
		"READY without the server":    {placeGuildA, openA, send("READY", `{}`), "server_not_sent"},
		"an outage":                   {placeGuildA, openA, send("GUILD_DELETE", `{"id":"`+placeGuildA+`","unavailable":true}`), "server_not_sent"},
		"no server ID":                {"", openA, func(*Bridge) {}, "server_not_sent"},
		"a channel not in the cache":  {placeGuildA, openA, remove, "channel_not_known"},
		"a thread without its parent": {placeGuildA, threadA, remove, "channel_not_known"},
	} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			b, _, run, last := placeTurns(t, "bosun-artifacts")
			b.Log = slog.New(slog.NewTextHandler(&out, nil))
			bucket, call := artifactService(t)
			run(placeGuildA, c.channel)
			key := "private/" + placeGuildA + "/" + c.channel + "/secret.md"
			if _, body, _ := call(last(), "put", `{"path":"secret.md","content":"for Joe","private":true}`); bucket.files[key] != "for Joe" {
				t.Fatalf("the first turn made no private file: %s", body)
			}
			if strings.Contains(out.String(), "the turn has no place") {
				t.Errorf("the first turn has a place, log:\n%s", out.String())
			}

			c.change(b)
			if got := run(c.guild, c.channel); !slices.Equal(got, defaultTurnRules) {
				t.Errorf("egress rules:\n%s", strings.Join(got, "\n"))
			}
			// With a rule, the actor would have its audiences.
			audiences := last()
			if audiences == nil {
				audiences = []string{"bosun-artifacts"}
			}
			for tool, args := range map[string]string{
				"list": `{}`, "delete": `{"path":"secret.md"}`, "put": `{"path":"secret.md","content":"mine"}`,
			} {
				if code, body, paths := call(audiences, tool, args); code != http.StatusForbidden || paths != nil || strings.Contains(body, "secret.md") {
					t.Errorf("%s: status %d, changed %q: %s", tool, code, paths, body)
				}
			}
			if len(bucket.files) != 1 || bucket.files[key] != "for Joe" {
				t.Errorf("files %v", bucket.files)
			}

			var lines []string
			for line := range strings.Lines(out.String()) {
				if _, line, ok := strings.Cut(line, `msg="the turn has no place" `); ok {
					lines = append(lines, line)
				}
			}
			guild := c.guild
			if guild == "" {
				guild = `""`
			}
			if want := "reason=" + c.reason + " guild=" + guild + " channel=" + c.channel + "\n"; !slices.Equal(lines, []string{want}) {
				t.Errorf("log lines %q, want %q", lines, want)
			}
		})
	}
}

// A channel that the bridge knows as closed keeps full control of its files.
// invariant: HOME-2675-2
func TestAKnownClosedChannelControlsItsFiles(t *testing.T) {
	_, _, run, last := placeTurns(t, "bosun-artifacts")
	bucket, call := artifactService(t)
	for _, channel := range []string{closedA, closedThrA, adultA, privThreadA} {
		key := "private/" + placeGuildA + "/" + channel + "/a.md"
		for _, content := range []string{"first", "second"} {
			run(placeGuildA, channel)
			if _, body, _ := call(last(), "put", `{"path":"a.md","content":"`+content+`"}`); bucket.files[key] != content {
				t.Errorf("%s: put %s: %s", channel, content, body)
			}
		}
		run(placeGuildA, channel)
		if _, body, _ := call(last(), "list", `{}`); !strings.Contains(body, key) {
			t.Errorf("%s: list: %s", channel, body)
		}
		if _, body, _ := call(last(), "delete", `{"path":"a.md"}`); len(bucket.files) != 0 {
			t.Errorf("%s: delete: %s", channel, body)
		}
	}
}
