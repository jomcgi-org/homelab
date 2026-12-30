package main

import (
	"bytes"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/discord"
)

// Each pool names personal-mcp here, also the shared ones. Only the turns of
// the server that an atespace is named for may get it (HOME-1936).
const mcpGrantPolicy = `{
	"directAte": {"pools": {
		"agent": {"atespace": "factory-discord-agent", "pool": "bosun", "mcpServers": ["personal-mcp"]},
		"operator": {"atespace": "factory-discord-operator", "pool": "bosun-operator", "mcpServers": ["personal-mcp"]},
		"homelab": {"atespace": "discord-1501965852042330302", "pool": "homelab", "mcpServers": ["personal-mcp"]},
		"explorer": {"atespace": "discord-explorer", "pool": "explorer", "mcpServers": ["personal-mcp"]},
		"unsafe": {"atespace": "discord-unsafe", "pool": "unsafe", "mcpServers": ["personal-mcp"]}
	}},
	"guilds": {"1501965852042330302": {}, "185442367703220224": {}, "1290668195249917964": {}, "1512814732392927463": {}},
	"serverAgents": {
		"1501965852042330302": "discord-1501965852042330302/homelab",
		"185442367703220224": "discord-1501965852042330302/homelab",
		"1290668195249917964": "discord-1501965852042330302/homelab",
		"1512814732392927463": "factory-discord-agent/bosun"
	},
	"unsafe": {"agent": "discord-unsafe/unsafe", "duration": "30m", "maxDuration": "4h"},
	"userLimit": {"count": 1, "window": "1s"},
	"guildLimit": {"count": 1, "window": "1s"},
	"globalLimit": {"count": 1, "window": "1s"}
}`

func TestServerAgentsKeepMCPServersWithTheirOwnServer(t *testing.T) {
	policy, err := discord.ParsePolicy([]byte(mcpGrantPolicy))
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	factory := &directATEFactory{cfg: policy.DirectAte, log: log}

	// The default, operator, explorer and unsafe turns use these runners.
	for name, pool := range policy.DirectAte.Pools {
		if r := factory.runner(pool, name, 0); len(r.MCPServers) != 0 {
			t.Errorf("runner of pool %s has MCP servers %q, want none", name, r.MCPServers)
		}
	}

	// Go changes the order of a map between loops, and servers can share a
	// runner, so check more than one order.
	for range 20 {
		b := &discord.Bridge{Config: policy}
		wireServerAgents(log, b, factory)
		wireUnsafe(log, b, factory)
		if len(b.Servers) != 4 {
			t.Fatalf("wired %d servers, want 4", len(b.Servers))
		}
		for guild, agent := range b.Servers {
			var want []string
			if guild == "1501965852042330302" {
				want = []string{"personal-mcp"}
			}
			if r := agent.(*discord.DirectATERunner); !slices.Equal(r.MCPServers, want) {
				t.Fatalf("server %s has MCP servers %q, want %q", guild, r.MCPServers, want)
			}
		}
		if b.Servers["185442367703220224"] != b.Servers["1290668195249917964"] {
			t.Fatal("two servers on one pool without MCP servers must share its runner")
		}
		if r := b.Unsafe.(*discord.DirectATERunner); len(r.MCPServers) != 0 {
			t.Fatalf("unsafe turns have MCP servers %q, want none", r.MCPServers)
		}
	}
}

// The one switch between the two runtimes of the default agent is `openrouter`
// in the policy.
func TestThePolicySelectsTheRuntimeOfTheDefaultAgent(t *testing.T) {
	var out bytes.Buffer
	log := slog.New(slog.NewTextHandler(&out, nil))
	pool := (&directATEFactory{log: log}).defaultRunner(discord.DirectAtePool{Atespace: "a", Pool: "p"}).Stateless()

	b := &discord.Bridge{Agent: pool, Config: discord.Config{GlobalCostLimit: discord.CostLimit{Micros: 1, Window: time.Hour}}}
	if err := wireOpenRouter(log, b); err != nil || b.Agent != pool {
		t.Fatalf("without openrouter the agent is %T (%v), want the pool's", b.Agent, err)
	}
	if !strings.Contains(out.String(), "the cost limits count no direct-ATE turn") {
		t.Errorf("no warning about the cost limits: %s", out.String())
	}

	b.Config.OpenRouter = &discord.OpenRouterConfig{Model: "m", SystemPrompt: "s"}
	t.Setenv("OPENROUTER_API_KEY_FILE", "")
	if err := wireOpenRouter(log, b); err == nil || !strings.Contains(err.Error(), "OPENROUTER_API_KEY_FILE is not set") {
		t.Fatalf("without a key file: %v", err)
	}
	t.Setenv("OPENROUTER_API_KEY_FILE", "/key")
	t.Setenv("OPENROUTER_BASE_URL", "https://example.test/v1")
	if err := wireOpenRouter(log, b); err != nil {
		t.Fatal(err)
	}
	want := &discord.OpenRouterAgent{Config: *b.Config.OpenRouter, BaseURL: "https://example.test/v1", KeyFile: "/key", Tools: b}
	if !reflect.DeepEqual(b.Agent, discord.Agent(want)) {
		t.Errorf("agent = %+v, want %+v", b.Agent, want)
	}
}

// The policy's operator channels are always kept apart; their session needs
// its own switch.
func TestWireOperatorNeedsTheSessionSwitch(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, session := range []bool{false, true} {
		b := &discord.Bridge{Config: discord.Config{Operator: discord.Operator{
			Guild: "1", Channels: []string{"2"}, Session: session, UserID: "3",
		}}}
		if err := wireOperator(log, b, &discord.REST{}, &directATEFactory{log: log}); err != nil {
			t.Fatal(err)
		}
		if b.Channels == nil {
			t.Errorf("session %t: the bridge cannot place the operator threads", session)
		}
		if got := b.Operator != nil; got != session {
			t.Errorf("session %t: operator turns = %t", session, got)
		}
	}
}

// Each pool names both servers. A place-bound server goes to the default runner
// alone, and personal-mcp stays with the server of its atespace.
func TestOnlyTheDefaultRunnerGetsAPlaceBoundServer(t *testing.T) {
	const own, other = "111111111111111111", "222222222222222222"
	policy, err := discord.ParsePolicy([]byte(`{
		"directAte": {"pools": {
			"agent": {"atespace": "factory-discord-agent", "pool": "bosun", "mcpServers": ["personal-mcp", "bosun-artifacts"]},
			"operator": {"atespace": "factory-discord-operator", "pool": "bosun-operator", "mcpServers": ["personal-mcp", "bosun-artifacts"]},
			"own": {"atespace": "discord-` + own + `", "pool": "own", "mcpServers": ["personal-mcp", "bosun-artifacts"]},
			"explorer": {"atespace": "discord-explorer", "pool": "explorer", "mcpServers": ["personal-mcp", "bosun-artifacts"]},
			"unsafe": {"atespace": "discord-unsafe", "pool": "unsafe", "mcpServers": ["personal-mcp", "bosun-artifacts"]}
		}},
		"guilds": {"` + own + `": {}, "` + other + `": {}},
		"serverAgents": {"` + own + `": "discord-` + own + `/own", "` + other + `": "factory-discord-agent/bosun"},
		"operator": {"guild": "` + own + `", "channels": ["333333333333333333"], "session": true},
		"explore": {"agent": "discord-explorer/explorer", "limit": {"count": 1, "window": "1s"}, "concurrency": 1,
			"timeout": "10m", "maxSessions": 1, "ttl": "1h", "maxRepoMB": 1},
		"unsafe": {"agent": "discord-unsafe/unsafe", "duration": "30m", "maxDuration": "4h"},
		"userLimit": {"count": 1, "window": "1s"},
		"guildLimit": {"count": 1, "window": "1s"},
		"globalLimit": {"count": 1, "window": "1s"}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	policy.Operator.UserID = "444444444444444444"
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	factory := &directATEFactory{cfg: policy.DirectAte, log: log}
	b := &discord.Bridge{Config: policy}
	wireServerAgents(log, b, factory)
	wireUnsafe(log, b, factory)
	wireExplorer(log, b, factory)
	if err := wireOperator(log, b, &discord.REST{}, factory); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		agent any
		want  []string
	}{
		"default":  {factory.defaultRunner(policy.DirectAte.Pools["agent"]).Stateless(), []string{"bosun-artifacts"}},
		"own":      {b.Servers[own], []string{"personal-mcp"}},
		"other":    {b.Servers[other], nil},
		"unsafe":   {b.Unsafe, nil},
		"offer":    {b.OfferWriter, nil},
		"explorer": {b.Explorer.Agent, nil},
		"operator": {b.Operator, nil},
	} {
		if got := mcpServersOf(t, c.agent); !slices.Equal(got, c.want) {
			t.Errorf("%s: MCP servers %q, want %q", name, got, c.want)
		}
	}
}

// A turn with the tools of a place-bound server can take ten minutes. personal-mcp
// gives a default turn no tool, so the turn keeps its five minutes.
func TestADefaultTurnWithToolsGetsMoreTime(t *testing.T) {
	for _, c := range []struct {
		servers []string
		want    time.Duration
	}{
		{nil, 5 * time.Minute},
		{[]string{"personal-mcp"}, 5 * time.Minute},
		{[]string{"bosun-artifacts"}, 10 * time.Minute},
		{[]string{"personal-mcp", "bosun-artifacts"}, 10 * time.Minute},
	} {
		r := (&directATEFactory{}).defaultRunner(discord.DirectAtePool{Atespace: "a", Pool: "p", MCPServers: c.servers})
		if r.Timeout != c.want {
			t.Errorf("%q: %s, want %s", c.servers, r.Timeout, c.want)
		}
	}
}

// Only the default runner carries the policy's links. The runner that answers
// another server has no MCP server and no session mesh, also on a pool that names
// them, and a lower cap.
// invariant: HOME-2791-1
// invariant: HOME-2791-2
func TestThePeerRunnerHasNoTools(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	pool := discord.DirectAtePool{Atespace: "a", Pool: "p", MCPServers: []string{"bosun-artifacts", "bosun-peers"}}
	factory := &directATEFactory{
		log: log, sessionMeshActorHost: "mesh.svc", sessionMeshAtespaces: []string{"a"},
		peerAllowed: func(guild string) bool { return guild == "1" },
	}
	r := factory.peerRunner(pool)
	if len(r.MCPServers) != 0 || len(r.Pool.MCPServers) != 0 || r.PeerAllowed != nil || len(r.SessionMeshAtespaces) != 0 {
		t.Errorf("the peer runner has tools: %+v", r)
	}
	if r.Timeout != 2*time.Minute || r.MaxSpendMicros != 500_000 || r.SessionPrefix != "peer" {
		t.Errorf("timeout %s, spend %d, prefix %q", r.Timeout, r.MaxSpendMicros, r.SessionPrefix)
	}
	if len(pool.MCPServers) != 2 {
		t.Error("the default pool lost its servers")
	}

	d := factory.defaultRunner(pool)
	if !slices.Equal(d.MCPServers, pool.MCPServers) || d.PeerAllowed == nil || !d.PeerAllowed("1") || d.PeerAllowed("2") || d.MaxSpendMicros != 0 {
		t.Errorf("default runner: %+v", d)
	}
	if factory.runner(pool, "operator", 0).PeerAllowed != nil {
		t.Error("another runner admits peer turns")
	}
	if (&directATEFactory{}).defaultRunner(pool).PeerAllowed != nil {
		t.Error("peer turns are on while the peer tools are off")
	}
}

// A deployment without the PEER_MCP_ variables starts without the tools, and so
// does one that lacks a part of them.
func TestThePeerToolsNeedEachVariable(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	all := map[string]string{
		"PEER_MCP_AUDIENCE": "bosun-peers", "ACTOR_JWT_ISSUER": "https://idp.test",
		"ACTOR_JWT_CA_FILE": filepath.Join(t.TempDir(), "missing.pem"), "PEER_MCP_ATESPACES": "a, b,",
	}
	for missing := range all {
		for name, value := range all {
			if name == missing {
				value = ""
			}
			t.Setenv(name, value)
		}
		if v, err := newPeerVerifier(log); v != nil || err != nil {
			t.Errorf("without %s: %v, %v", missing, v, err)
		}
	}
	for name, value := range all {
		t.Setenv(name, value)
	}
	if got := listEnv("PEER_MCP_ATESPACES"); !slices.Equal(got, []string{"a", "b"}) {
		t.Errorf("atespaces %q", got)
	}
	if _, err := newPeerVerifier(log); err == nil {
		t.Error("a trust bundle that is missing gave no error")
	}
}

// mcpServersOf returns the MCP servers of an agent's runner. The agent of
// Stateless hides its runner in its one field.
func mcpServersOf(t *testing.T, agent any) []string {
	t.Helper()
	v := reflect.ValueOf(agent)
	if v.Kind() == reflect.Struct && v.NumField() == 1 {
		v = v.Field(0)
	}
	if v.Type() != reflect.TypeFor[*discord.DirectATERunner]() || v.IsNil() {
		t.Errorf("%T has no direct-ATE runner", agent)
		return nil
	}
	servers := v.Elem().FieldByName("MCPServers")
	var out []string
	for i := range servers.Len() {
		out = append(out, servers.Index(i).String())
	}
	return out
}

// A pool that lists a place-bound server in vain gets one line in the log.
func TestAPlaceBoundServerOnAnotherPoolGivesAWarning(t *testing.T) {
	var out bytes.Buffer
	log := slog.New(slog.NewTextHandler(&out, &slog.HandlerOptions{ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
		if a.Key == slog.TimeKey {
			return slog.Attr{}
		}
		return a
	}}))
	both := discord.DirectAtePool{Atespace: "a", Pool: "p", MCPServers: []string{"personal-mcp", "bosun-artifacts"}}
	warnPlaceServers(log, nil)
	warnPlaceServers(log, &discord.DirectAteConfig{Pools: map[string]discord.DirectAtePool{
		"agent": both, "unsafe": both, "homelab": both,
		"explorer": {Atespace: "a", Pool: "p", MCPServers: []string{"personal-mcp"}},
	}})
	const line = `level=WARN msg="place-bound MCP server ignored: only the default pool gets one" pool=%s server=bosun-artifacts` + "\n"
	if want := fmt.Sprintf(line, "homelab") + fmt.Sprintf(line, "unsafe"); out.String() != want {
		t.Errorf("log:\n%s\nwant:\n%s", out.String(), want)
	}
}

// The default agent gets its tools from the bridge. With `peers`, the question of
// another server goes to an agent without tools. Without it, the peer agent of the
// pool stays.
// invariant: HOME-2791-1
// invariant: HOME-2791-2
// invariant: HOME-2799-6
// invariant: HOME-2799-7
// invariant: HOME-2832-1
func TestThePolicyGivesOpenRouterTurnsThePeerTools(t *testing.T) {
	var out bytes.Buffer
	log := slog.New(slog.NewTextHandler(&out, nil))
	t.Setenv("OPENROUTER_API_KEY_FILE", "/key")
	t.Setenv("OPENROUTER_BASE_URL", "https://example.test/v1")
	pool := (&directATEFactory{log: log}).peerRunner(discord.DirectAtePool{Atespace: "a", Pool: "p"}).Stateless()
	for _, before := range []discord.Agent{nil, pool} {
		b := &discord.Bridge{PeerAgent: before, Config: discord.Config{OpenRouter: &discord.OpenRouterConfig{Model: "m", SystemPrompt: "s", MaxTokens: 7}}}
		if err := wireOpenRouter(log, b); err != nil {
			t.Fatal(err)
		}
		if b.Agent.(*discord.OpenRouterAgent).Tools != b || b.PeerAgent != before || strings.Contains(out.String(), "peer tools on") {
			t.Errorf("peers off: agent %T, peer agent %T, log %s", b.Agent, b.PeerAgent, out.String())
		}
		if b.WebSearch != nil || b.Researcher != nil || b.ImageGen != nil {
			t.Errorf("web search and pictures off: %T, %T, %T", b.WebSearch, b.Researcher, b.ImageGen)
		}
	}

	b := &discord.Bridge{PeerAgent: pool, Config: discord.Config{OpenRouter: &discord.OpenRouterConfig{Model: "m", SystemPrompt: "s", MaxTokens: 7, Peers: true, WebSearch: true, CodeRun: &discord.FactoryRunEvalClient{}, WebFetch: &discord.WebFetchClient{}, PDF: &discord.PDFClient{}, ImageGen: &discord.OpenRouterImageConfig{Model: "i"}}}}
	if err := wireOpenRouter(log, b); err != nil {
		t.Fatal(err)
	}
	agent := b.Agent.(*discord.OpenRouterAgent)
	if agent.Tools != b || agent.Config.SystemPrompt != "s" || agent.Timeout != 0 {
		t.Errorf("default agent: tools %t, prompt %q, timeout %s", agent.Tools == b, agent.Config.SystemPrompt, agent.Timeout)
	}
	if b.WebSearch != discord.WebSearcher(agent) || b.Researcher != discord.Researcher(agent) {
		t.Errorf("web search on: %T, %T", b.WebSearch, b.Researcher)
	}
	if b.ImageGen != discord.ImageGenerator(agent) || agent.Config.ImageGen == nil {
		t.Errorf("pictures on: %T, %+v", b.ImageGen, agent.Config.ImageGen)
	}
	if agent.Config.CodeRun == nil {
		t.Error("the default agent has no code_run")
	}
	if b.Config.OpenRouter.ExternalInspect != discord.ExternalInspector(agent) {
		t.Errorf("reader of web_fetch and pdf_read: %T", b.Config.OpenRouter.ExternalInspect)
	}
	// The agent for other servers has no tools, no web search, no code_run, no
	// web_fetch, no pdf_read and no image_generate.
	want := &discord.OpenRouterAgent{
		Config:  discord.OpenRouterConfig{Model: "m", SystemPrompt: peerOpenRouterSystemPrompt, MaxTokens: 7},
		BaseURL: "https://example.test/v1", KeyFile: "/key", Timeout: 2 * time.Minute,
	}
	if !reflect.DeepEqual(b.PeerAgent, discord.Agent(want)) {
		t.Errorf("peer agent = %+v, want %+v", b.PeerAgent, want)
	}
	if !strings.Contains(out.String(), "openrouter peer tools on") {
		t.Errorf("log %s", out.String())
	}
}
