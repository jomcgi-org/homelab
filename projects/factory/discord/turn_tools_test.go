package discord

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/discord/artifacts"
	"github.com/jomcgi/homelab/projects/factory/discord/turnplace"
)

// The start of each command, before the options that the tools change.
var commandStart = []string{
	"claude", "--print", "--output-format", "json",
	"--model", "claude-opus-5-5", "--effort", "low",
}

// plainCommand is the command of a turn without tools, up to its task.
var plainCommand = slices.Concat(commandStart, []string{
	"--max-turns", "1", "--system-prompt", "You are Bosun.",
	"--strict-mcp-config", "--disable-slash-commands", "--tools", "", "--",
})

// toolCommand is the command of a turn with the artifact tools, up to its task.
var toolCommand = slices.Concat(commandStart, []string{
	"--max-turns", "8", "--system-prompt", "You are Bosun.",
	"--mcp-config", `{"mcpServers":{"bosun-artifacts":{"type":"http","url":"http://bosun-artifacts.factory-discord.svc.cluster.test:8080/mcp",` +
		`"headers":{"Authorization":"Bearer actor-jwt"},"alwaysLoad":true,"timeout":60000}}}`,
	"--allowedTools", "mcp__bosun-artifacts__put,mcp__bosun-artifacts__template,mcp__bosun-artifacts__list,mcp__bosun-artifacts__delete",
	"--strict-mcp-config", "--disable-slash-commands", "--tools", "", "--",
})

var plainEnv = map[string]string{
	"CLAUDE_CODE_DISABLE_REFUSAL_RETRY":    "1",
	"CLAUDE_CODE_DISABLE_REFUSAL_FALLBACK": "1",
	"CLAUDE_CODE_MAX_OUTPUT_TOKENS":        "32000",
	"CLAUDE_CODE_MAX_RETRIES":              "3",
}

// checkAssignment compares the command, up to its one task argument, and the
// environment of the last turn.
func checkAssignment(t *testing.T, name string, fake *fakeArtifacts, command []string, tools bool) {
	t.Helper()
	env := maps.Clone(plainEnv)
	if tools {
		env["ENABLE_TOOL_SEARCH"] = "false"
	}
	a := fake.reserved.Assignment
	if len(a.Command) != len(command)+1 || !slices.Equal(a.Command[:len(command)], command) {
		t.Errorf("%s: command\n%q\nwant\n%q and the task", name, a.Command, command)
	}
	if !maps.Equal(a.Env, env) {
		t.Errorf("%s: environment %q, want %q", name, a.Env, env)
	}
	if fake.reserved.MaxSpendMicros != 2_000_000 {
		t.Errorf("%s: spend limit %d", name, fake.reserved.MaxSpendMicros)
	}
}

// toolRunner is the default runner on a pool that names both MCP servers, and
// the context of a turn in an open channel.
func toolRunner(t *testing.T) (*DirectATERunner, *fakeArtifacts, *fakeATEControl, context.Context) {
	t.Helper()
	r, fake, ate := turnFixture(t)
	r.Pool.MCPServers = []string{"personal-mcp", "bosun-artifacts"}
	r.MCPServers = r.Pool.PlaceMCPServers()
	r.ArtifactsActorHost, r.ClusterDomain = "factory-artifacts.factory.svc", "cluster.test"
	return r, fake, ate, withTurnPlace(t.Context(), turnplace.Place{Server: placeGuildA, Channel: openA})
}

// The same turns get the rule and the tools. The message in each turn asks for
// another server, and the command does not change.
// invariant: HOME-2683-1
func TestOnlyATurnWithAPlaceGetsTheArtifactTools(t *testing.T) {
	b, fake, run, last := placeTurns(t, "personal-mcp", "bosun-artifacts")
	for _, channel := range []string{openA, threadA, closedA, privThreadA} {
		run(placeGuildA, channel)
		if last() == nil {
			t.Errorf("%s: no rule for the service", channel)
		}
		checkAssignment(t, channel, fake, toolCommand, true)
	}
	noPlace := func(name, guild, channel string) {
		t.Helper()
		run(guild, channel)
		if last() != nil {
			t.Errorf("%s: a rule for the service", name)
		}
		checkAssignment(t, name, fake, plainCommand, false)
	}
	noPlace("a channel with unknown permissions", placeGuildA, unknownA)
	noPlace("an unknown channel", placeGuildA, missingA)
	noPlace("no server ID", "", openA)
	b.Places.disconnected()
	noPlace("no gateway session", placeGuildA, openA)
}

// Each runner here is on a pool that names both servers, and its context even
// holds a place. It gets no place-bound server (TestOnlyTheDefaultRunnerGetsAPlaceBoundServer
// in cmd/discord-bridge), so it has the command without tools.
// invariant: HOME-2683-1
func TestOtherRunnersHaveNoTools(t *testing.T) {
	r, fake, ate, ctx := toolRunner(t)
	r.Pool.Atespace = "discord-" + placeGuildA
	for _, c := range []struct {
		name    string
		servers []string
		rules   int
	}{
		{"agent of its own server", r.Pool.MCPServersFor(placeGuildA), 3}, // personal-mcp
		{"agent of another server", r.Pool.MCPServersFor(placeGuildB), 2},
		{"operator, unsafe, offer and explorer", nil, 2},
	} {
		r.MCPServers, ate.createdPolicies = c.servers, nil
		if _, err := r.Turn(ctx, "chan-1", "99", "hi"); err != nil {
			t.Fatal(err)
		}
		if rules := egressRules(t, ate); len(rules) != c.rules {
			t.Errorf("%s: egress rules:\n%s", c.name, strings.Join(rules, "\n"))
		}
		checkAssignment(t, c.name, fake, plainCommand, false)
	}
}

// The task cannot add an option, a server or a tool.
// invariant: HOME-2683-1
func TestATaskStaysOneArgument(t *testing.T) {
	r, fake, _, ctx := toolRunner(t)
	for task, want := range map[string]string{
		"--mcp-config x @/etc/hosts":                         `--mcp-config x \u0040/etc/hosts`,
		"--allowedTools Bash":                                "--allowedTools Bash",
		"-- --tools default":                                 "-- --tools default",
		`"}}} --mcp-config {"mcpServers":{"x":{"url":"y"}}}`: `"}}} --mcp-config {"mcpServers":{"x":{"url":"y"}}}`,
	} {
		for _, c := range []struct {
			servers []string
			command []string
		}{{r.Pool.PlaceMCPServers(), toolCommand}, {nil, plainCommand}} {
			r.MCPServers = c.servers
			if _, err := r.Stateless().Turn(ctx, "99", task); err != nil {
				t.Fatal(err)
			}
			if got := fake.reserved.Assignment.Command; !slices.Equal(got, append(slices.Clone(c.command), want)) {
				t.Errorf("%s: command %q", task, got)
			}
		}
	}
}

// The server entry of the command and the egress rule of the same turn agree,
// so the gateway puts the actor JWT in place of the header. With the audiences
// of that rule, the service takes each allowed tool.
// invariant: HOME-2683-1
func TestTheCommandAndTheEgressRuleAgree(t *testing.T) {
	r, fake, ate, ctx := toolRunner(t)
	r.SessionMeshActorHost, r.SessionMeshAtespaces = "session-mesh.factory.svc", []string{r.Pool.Atespace}
	if _, err := r.Stateless().Turn(ctx, "99", "hi"); err != nil {
		t.Fatal(err)
	}
	a := fake.reserved.Assignment
	value := func(option string) string { return a.Command[slices.Index(a.Command, option)+1] }
	var config struct {
		MCPServers map[string]struct {
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(value("--mcp-config")), &config); err != nil || len(config.MCPServers) != 2 {
		t.Fatalf("%v: %+v", err, config)
	}
	checkMeshEntry(t, config.MCPServers["session-mesh"].URL, config.MCPServers["session-mesh"].Headers, a.Env["SESSION_MESH_URL"], ate)
	server := config.MCPServers["bosun-artifacts"]
	u, err := url.Parse(server.URL)
	if err != nil || u.Scheme != "http" || u.Path != "/mcp" {
		t.Fatalf("URL %q: %v", server.URL, err)
	}
	mesh, err := url.Parse(a.Env["SESSION_MESH_URL"])
	if err != nil {
		t.Fatal(err)
	}
	const full = ".svc.cluster.test"
	if !strings.HasSuffix(mesh.Hostname(), full) || !strings.HasSuffix(u.Hostname(), full) {
		t.Errorf("hosts %q and %q do not have the same form", mesh.Hostname(), u.Hostname())
	}

	var audiences []string
	for _, rule := range ate.createdPolicies[0].GetEgressPolicy().GetRules() {
		h := rule.GetHttp()
		if !slices.Contains(h.GetHostnames(), u.Hostname()) {
			continue
		}
		if ports := h.GetPorts().GetNumbers(); len(ports) != 1 || strconv.Itoa(int(ports[0])) != u.Port() {
			t.Errorf("port %s, rule %v", u.Port(), ports)
		}
		header := h.GetEffects().GetReplaceHeaders()[0]
		if len(server.Headers) != 1 || server.Headers[header.GetHeader()] != header.GetPrefix()+"actor-jwt" {
			t.Errorf("headers %q, rule %s: %s", server.Headers, header.GetHeader(), header.GetPrefix())
		}
		audiences = header.GetActorJwt().GetAudiences()
	}
	if audiences == nil {
		t.Fatalf("no egress rule for %s", u.Hostname())
	}

	var tools []string
	for _, tool := range artifacts.Tools {
		tools = append(tools, "mcp__bosun-artifacts__"+tool.Name)
	}
	allowed := strings.Split(value("--allowedTools"), ",")
	if n := len(tools); len(allowed) < n || !slices.Equal(allowed[:n], tools) || !slices.Equal(allowed[n:], meshTools) {
		t.Fatalf("allowed tools %q, want those of the service %q and %q", allowed, tools, meshTools)
	}
	allowed = allowed[:len(tools)]

	bucket, call := artifactService(t)
	args := map[string]string{"put": `{"path":"a.md","content":"x"}`, "delete": `{"path":"a.md"}`}
	for _, tool := range allowed {
		tool = strings.TrimPrefix(tool, "mcp__bosun-artifacts__")
		if args[tool] == "" {
			args[tool] = `{}`
		}
		if code, body, _ := call(audiences, tool, args[tool]); code != http.StatusOK || !strings.Contains(body, `"isError":false`) {
			t.Errorf("%s: status %d: %s", tool, code, body)
		}
		if key := placeGuildA + "/" + openA + "/a.md"; tool == "put" && bucket.files[key] != "x" {
			t.Errorf("files %v, want %s", bucket.files, key)
		}
	}
}

// meshTools has no tool that starts a message to a peer or opens a route.
var meshTools = []string{
	"mcp__session-mesh__attach", "mcp__session-mesh__set_topics", "mcp__session-mesh__mesh_inbox",
	"mcp__session-mesh__ack", "mcp__session-mesh__reply",
}

// checkMeshEntry compares the server entry of session-mesh with the egress rule
// of the last turn. The entry has the one header that the rule replaces, which is
// never Authorization.
func checkMeshEntry(t *testing.T, entry string, headers map[string]string, env string, ate *fakeATEControl) {
	t.Helper()
	u, err := url.Parse(entry)
	if err != nil || entry != env || u.Path != "/mcp" {
		t.Fatalf("mesh URL %q, turn-agent has %q: %v", entry, env, err)
	}
	policy := ate.createdPolicies[len(ate.createdPolicies)-1]
	for _, rule := range policy.GetEgressPolicy().GetRules() {
		h := rule.GetHttp()
		if !slices.Contains(h.GetHostnames(), u.Hostname()) {
			continue
		}
		if ports := h.GetPorts().GetNumbers(); len(ports) != 1 || strconv.Itoa(int(ports[0])) != u.Port() {
			t.Errorf("mesh port %s, rule %v", u.Port(), ports)
		}
		replaced := h.GetEffects().GetReplaceHeaders()
		if len(replaced) != 1 || replaced[0].GetHeader() != "x-mesh-authorization" ||
			!maps.Equal(headers, map[string]string{"x-mesh-authorization": replaced[0].GetPrefix() + "actor-jwt"}) {
			t.Errorf("mesh headers %q, rule %v", headers, replaced)
		}
		return
	}
	t.Errorf("no egress rule for %s", u.Hostname())
}

// The mesh adds its server only beside a place-bound one, on a pool that may
// reach it. Each other turn keeps its command, also with the mesh on.
// invariant: HOME-2683-1
func TestOnlyATurnWithAPlaceBoundServerGetsTheMeshTools(t *testing.T) {
	const meshURL = "http://session-mesh.factory.svc.cluster.test:4000/mcp"
	meshCommand := slices.Clone(toolCommand)
	config := slices.Index(meshCommand, "--mcp-config") + 1
	meshCommand[config] = strings.TrimSuffix(meshCommand[config], "}}") + `,"session-mesh":{"type":"http","url":"` + meshURL +
		`","headers":{"x-mesh-authorization":"Bearer actor-jwt"},"alwaysLoad":true,"timeout":60000}}}`
	meshCommand[slices.Index(meshCommand, "--allowedTools")+1] += "," + strings.Join(meshTools, ",")

	const agent = "factory-discord-agent"
	for _, c := range []struct {
		name, atespace string
		allowed        []string
		servers        []string
		place          bool
		command        []string
		env            string
	}{
		{"with a place", agent, []string{agent}, []string{"bosun-artifacts"}, true, meshCommand, meshURL},
		{"without a known place", agent, []string{agent}, []string{"bosun-artifacts"}, false, plainCommand, meshURL},
		{"without a place-bound server", agent, []string{agent}, nil, true, plainCommand, meshURL},
		{"operator", "factory-discord-operator", []string{"factory-discord-operator"}, nil, true, plainCommand, meshURL},
		{"another pool has the mesh", agent, []string{"discord-explorer"}, []string{"bosun-artifacts"}, true, toolCommand, ""},
		{"unsafe, also when listed", "discord-unsafe", []string{"discord-unsafe"}, []string{"bosun-artifacts"}, true, toolCommand, ""},
		{"intsec, also when listed", "factory-intsec", []string{"factory-intsec"}, []string{"bosun-artifacts"}, true, toolCommand, ""},
	} {
		r, fake, _, ctx := toolRunner(t)
		r.Pool.Atespace, r.MCPServers = c.atespace, c.servers
		r.SessionMeshActorHost, r.SessionMeshAtespaces = "session-mesh.factory.svc", c.allowed
		if !c.place {
			ctx = withTurnPlace(t.Context(), turnplace.Place{})
		}
		if _, err := r.Stateless().Turn(ctx, "99", "hi"); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		a := fake.reserved.Assignment
		if got := a.Env["SESSION_MESH_URL"]; got != c.env {
			t.Errorf("%s: SESSION_MESH_URL %q, want %q", c.name, got, c.env)
		}
		delete(a.Env, "SESSION_MESH_URL")
		checkAssignment(t, c.name, fake, c.command, slices.Contains(c.command, "--mcp-config"))
	}
}

// Claude Code gives its result no text when it ends at the step limit, and the
// turn agent does not send the subtype of that result. So the turn fails as any
// other exit without a reason, and no text of Claude Code leaves the bridge.
func TestTheStepLimitIsAFailureWithoutItsText(t *testing.T) {
	for _, c := range []struct {
		events         []string
		reason, detail string
	}{
		{[]string{usageEvent, doneEvent(1)}, FailUnknown, "task failed: claude exited 1"},
		{[]string{usageEvent, doneEvent(0)}, FailNoText, "task failed: no answer"},
		{[]string{textEvent("Reached maximum number of turns (8)"), usageEvent, doneEvent(1)}, FailUnknown, "task failed: claude exited 1"},
	} {
		r, fake, _, ctx := toolRunner(t)
		fake.streams = [][]string{c.events}
		answer, err := r.Stateless().Turn(ctx, "99", "hi")
		reason, detail := ClassifyFailure(err)
		if answer != "" || err == nil || reason != c.reason || detail != c.detail {
			t.Errorf("%q: Turn = %q, %v: %q, %q", c.events, answer, err, reason, detail)
		}
		if err != nil && strings.Contains(err.Error(), "maximum") {
			t.Errorf("the error holds the text of Claude Code: %v", err)
		}
	}
}
