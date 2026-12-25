package discord

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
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
	directA     = "311111111111111120" // A direct message.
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
		{"id":"`+closedThrA+`","type":11,"parent_id":"`+closedA+`"}]}`))
	p.Apply("GUILD_CREATE", json.RawMessage(`{"id":"`+placeGuildB+`","name":"b",`+fmt.Sprintf(placeRoles, placeGuildB)+`,"channels":[
		{"id":"`+openB+`","type":0,"permission_overwrites":[]}]}`))
}

// The bridge names the folder of a server only for a channel that each member
// can read now.
// invariant: HOME-2675-1
func TestATurnsFolderIsPrivateUnlessTheChannelIsOpen(t *testing.T) {
	p := &Places{}
	check := func(step, guild, channel, folder string) {
		t.Helper()
		if got, want := p.turnPlace(guild, channel), (turnplace.Place{Folder: folder, Channel: channel}); got != want {
			t.Errorf("%s: %+v, want %+v", step, got, want)
		}
	}
	check("before a session", placeGuildA, openA, "private")
	placeEvents(p)
	for _, c := range []struct{ name, guild, channel, folder string }{
		{"open", placeGuildA, openA, placeGuildA},
		{"another open channel", placeGuildA, openA2, placeGuildA},
		{"another server", placeGuildB, openB, placeGuildB},
		{"thread in an open channel", placeGuildA, threadA, placeGuildA},
		{"a role cannot read it", placeGuildA, closedA, "private"},
		{"thread in a closed channel", placeGuildA, closedThrA, "private"},
		{"private thread", placeGuildA, privThreadA, "private"},
		{"age-restricted", placeGuildA, adultA, "private"},
		{"no permissions sent", placeGuildA, unknownA, "private"},
		{"unknown channel", placeGuildA, missingA, "private"},
		{"channel of another server", placeGuildB, openA, "private"},
		{"unknown server", "333333333333333333", openA, "private"},
		{"direct message", "", directA, "private"},
	} {
		check(c.name, c.guild, c.channel, c.folder)
	}

	apply := func(event, data string) { p.Apply(event, json.RawMessage(data)) }
	apply("CHANNEL_UPDATE", `{"id":"`+openA+`","guild_id":"`+placeGuildA+`","type":0,"permission_overwrites":[{"id":"`+placeGuildA+`","allow":"0","deny":"1024"}]}`)
	check("the channel closed", placeGuildA, openA, "private")
	check("its thread closed", placeGuildA, threadA, "private")
	p.disconnected()
	check("no session", placeGuildA, openA2, "private")
	apply("RESUMED", `{}`)
	check("the session came back", placeGuildA, openA2, placeGuildA)
	apply("READY", `{}`)
	check("a new session, before it sends the server", placeGuildA, openA2, "private")
	apply("GUILD_UPDATE", `{"id":"`+placeGuildA+`","name":"a","roles":[{"id":"`+placeGuildA+`","permissions":"66560"}]}`)
	apply("GUILD_ROLE_UPDATE", `{"guild_id":"`+placeGuildA+`","role":{"id":"`+placeGuildA+`","permissions":"66560"}}`)
	check("a new session that sent only the roles", placeGuildA, openA2, "private")

	p = nil
	check("no cache", placeGuildA, openA, "private")
}

// placeTurns is a bridge whose default agent is a direct-ATE runner on the pool
// that all servers share. run runs one turn and returns its egress rules.
func placeTurns(t *testing.T, servers ...string) (places *Places, fake *fakeArtifacts, run func(guild, channel string) []string, last func() []string) {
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
	// last returns the audiences of the last turn's rule for the service.
	last = func() []string {
		t.Helper()
		for _, rule := range ate.createdPolicies[0].GetEgressPolicy().GetRules() {
			if http := rule.GetHttp(); slices.Contains(http.GetHostnames(), "bosun-artifacts.factory-discord.svc") {
				return http.GetEffects().GetReplaceHeaders()[0].GetActorJwt().GetAudiences()
			}
		}
		t.Fatal("no rule for the artifact service")
		return nil
	}
	return b.Places, fake, run, last
}

var defaultTurnRules = []string{
	"factory-artifacts.factory.svc.cluster.test,factory-artifacts.factory.svc [8080] Authorization=Bearer [factory-artifacts]",
	"factory-broker.factory.svc.cluster.test,factory-broker.factory.svc [80 8080] Authorization=Bearer [factory-broker] x-api-key=[factory-broker]",
}

// One runner serves each server and channel. Each turn signs its own place, and
// no turn signs the place of an earlier one.
// invariant: HOME-2675-1
func TestEachTurnSignsItsOwnPlace(t *testing.T) {
	places, _, run, _ := placeTurns(t, "bosun-artifacts")
	for _, c := range []struct{ guild, channel, place string }{
		{placeGuildA, openA, placeGuildA + "/" + openA},
		{placeGuildB, openB, placeGuildB + "/" + openB},
		{placeGuildA, openA2, placeGuildA + "/" + openA2},
		{placeGuildA, closedA, "private/" + closedA},
		{placeGuildA, privThreadA, "private/" + privThreadA},
		{placeGuildA, openA, placeGuildA + "/" + openA},
	} {
		want := append(slices.Clone(defaultTurnRules), "bosun-artifacts.factory-discord.svc.cluster.test,bosun-artifacts.factory-discord.svc [8080] Authorization=Bearer [bosun-artifacts bosun-place:"+c.place+"]")
		if got := run(c.guild, c.channel); !slices.Equal(got, want) {
			t.Fatalf("egress rules:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
	// The channel closes, so the next turn there is private.
	places.disconnected()
	if got := run(placeGuildA, openA); !strings.HasSuffix(got[len(got)-1], " bosun-place:private/"+openA+"]") {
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

// A runner whose turn has no place writes no policy, so its actor never starts.
func TestAPlaceBoundServerNeedsAPlace(t *testing.T) {
	for name, ctx := range map[string]context.Context{
		"no place":  t.Context(),
		"bad place": withTurnPlace(t.Context(), turnplace.Place{Folder: "general", Channel: openA}),
	} {
		ate := &fakeATEControl{}
		r := &DirectATERunner{MCPServers: []string{"bosun-artifacts"}, ATEClient: ate, ArtifactsActorHost: "factory-artifacts.factory.svc"}
		err := r.ensureActorEgressPolicy(ctx, "factory-discord-agent", "bosun-abc")
		if err == nil || !strings.Contains(err.Error(), "the turn has no place") || len(ate.createdPolicies) != 0 {
			t.Errorf("%s: %v, %d policies", name, err, len(ate.createdPolicies))
		}
	}
}

// The whole way: the bridge names the audiences, the issuer signs them, and the
// service files the page. The message asks for another server, and so does the
// call.
// invariant: HOME-2675-1
func TestAPageGoesToThePlaceOfItsTurn(t *testing.T) {
	var mu sync.Mutex
	var stored []string
	bucket := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet { // Whether a file is at a path.
			_, _ = io.WriteString(w, `<ListBucketResult></ListBucketResult>`)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		stored = append(stored, r.Method+" "+r.URL.Path)
	}))
	defer bucket.Close()
	s3, err := artifacts.NewS3(bucket.URL, "garage", "bosun-artifacts", "GKtest", "secret")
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
	service := &artifacts.Handler{
		Store:    &artifacts.Store{S3: s3, BaseURL: "https://artifact.jomcgi.dev", Servers: map[string]bool{placeGuildA: true, placeGuildB: true}},
		Verifier: verifier,
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	// call calls a tool as the gateway does for an actor with audiences. paths
	// holds each change of the bucket.
	call := func(audiences []string, tool, args string) (code int, body string, paths []string) {
		t.Helper()
		claims := fakes.ActorClaims(idp.URL, "", "factory-discord-agent", "bosun-abc", time.Now())
		claims["aud"] = audiences
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+tool+`","arguments":`+args+`}}`))
		req.Header.Set("Authorization", "Bearer "+key.Sign(t, claims))
		w := httptest.NewRecorder()
		service.ServeHTTP(w, req)
		mu.Lock()
		defer mu.Unlock()
		paths, stored = stored, nil
		return w.Code, w.Body.String(), paths
	}

	_, _, run, last := placeTurns(t, "bosun-artifacts")
	const page = `{"path":"a.md","content":"x"}`
	for _, c := range []struct{ guild, channel, folder string }{
		{placeGuildA, openA, placeGuildA},
		{placeGuildB, openB, placeGuildB},
		{placeGuildA, threadA, placeGuildA},
		{placeGuildA, closedA, "private"},
		{placeGuildA, privThreadA, "private"},
		{placeGuildA, unknownA, "private"},
	} {
		run(c.guild, c.channel)
		audiences := last()
		for args, folder := range map[string]string{page: c.folder, `{"path":"a.md","content":"x","private":true}`: "private"} {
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
