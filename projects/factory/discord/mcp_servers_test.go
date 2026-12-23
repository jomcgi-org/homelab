package discord

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
)

const (
	homelabGuild = "1501965852042330302"
	otherGuild   = "185442367703220224"
)

// egressRules returns each rule of an actor's EgressPolicy on one line.
func egressRules(t *testing.T, ate *fakeATEControl) []string {
	t.Helper()
	if len(ate.createdPolicies) != 1 {
		t.Fatalf("created %d egress policies, want 1", len(ate.createdPolicies))
	}
	var out []string
	for _, rule := range ate.createdPolicies[0].GetEgressPolicy().GetRules() {
		http := rule.GetHttp()
		line := fmt.Sprintf("%s %v", strings.Join(http.GetHostnames(), ","), http.GetPorts().GetNumbers())
		for _, h := range http.GetEffects().GetReplaceHeaders() {
			line += fmt.Sprintf(" %s=%s%v", h.GetHeader(), h.GetPrefix(), h.GetActorJwt().GetAudiences())
		}
		out = append(out, line)
	}
	return out
}

// Each Bosun pool gets the artifacts and broker rules. Only a turn of the
// homelab server, in the atespace named for it, gets the personal-mcp rule.
func TestOnlyHomelabServerTurnsReachPersonalMCP(t *testing.T) {
	base := []string{
		"factory-artifacts.factory.svc.cluster.test,factory-artifacts.factory.svc [8080] Authorization=Bearer [factory-artifacts]",
		"factory-broker.factory.svc.cluster.test,factory-broker.factory.svc [80 8080] Authorization=Bearer [factory-broker] x-api-key=[factory-broker]",
	}
	personal := "personal-mcp.personal-mcp.svc.cluster.test,personal-mcp.personal-mcp.svc [8080] Authorization=Bearer [personal-mcp]"
	grant := []string{"personal-mcp"}
	homelab := DirectAtePool{Atespace: "discord-" + homelabGuild, Pool: "homelab", MCPServers: grant}

	for _, tc := range []struct {
		name    string
		pool    DirectAtePool
		guild   string
		granted bool
	}{
		{"homelab server", homelab, homelabGuild, true},
		{"other server on the homelab pool", homelab, otherGuild, false},
		{"no server on the homelab pool", homelab, "", false},
		{"homelab server on its pool without the grant", DirectAtePool{Atespace: homelab.Atespace, Pool: "homelab"}, homelabGuild, false},
		{"other server in its own atespace", DirectAtePool{Atespace: "discord-" + otherGuild, Pool: "other"}, otherGuild, false},
		// A grant by mistake on a pool that several servers share.
		{"shared agent pool", DirectAtePool{Atespace: "factory-discord-agent", Pool: "bosun", MCPServers: grant}, homelabGuild, false},
		{"operator pool", DirectAtePool{Atespace: "factory-discord-operator", Pool: "bosun-operator", MCPServers: grant}, homelabGuild, false},
		{"explorer pool", DirectAtePool{Atespace: "discord-explorer", Pool: "explorer", MCPServers: grant}, homelabGuild, false},
		{"unsafe pool", DirectAtePool{Atespace: "discord-unsafe", Pool: "unsafe", MCPServers: grant}, homelabGuild, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ate := &fakeATEControl{}
			runner := &DirectATERunner{
				Pool:               tc.pool,
				MCPServers:         tc.pool.MCPServersFor(tc.guild),
				ATEClient:          ate,
				ArtifactsActorHost: "factory-artifacts.factory.svc",
				ClusterDomain:      "cluster.test",
			}
			if err := runner.ensureActorEgressPolicy(context.Background(), tc.pool.Atespace, "bosun-abc"); err != nil {
				t.Fatal(err)
			}
			want := slices.Clone(base)
			if tc.granted {
				want = append(want, personal)
			}
			if got := egressRules(t, ate); !slices.Equal(got, want) {
				t.Fatalf("egress rules:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
		})
	}
}

// A rule with no hostname could match every host, so an unknown name must not
// create a policy.
func TestUnknownMCPServerCreatesNoEgressPolicy(t *testing.T) {
	ate := &fakeATEControl{}
	runner := &DirectATERunner{MCPServers: []string{"personal"}, ATEClient: ate, ArtifactsActorHost: "factory-artifacts.factory.svc"}
	err := runner.ensureActorEgressPolicy(context.Background(), "discord-"+homelabGuild, "bosun-abc")
	if err == nil || !strings.Contains(err.Error(), `unknown MCP server "personal"`) {
		t.Fatalf("got %v, want an unknown MCP server error", err)
	}
	if len(ate.createdPolicies) != 0 {
		t.Fatalf("created %d egress policies, want 0", len(ate.createdPolicies))
	}
}

func TestParsePolicyMCPServers(t *testing.T) {
	const policy = `{
		"directAte": {"pools": {"homelab": {"atespace": "discord-1501965852042330302", "pool": "homelab", "mcpServers": [%q]}}},
		"userLimit": {"count": 1, "window": "1s"},
		"guildLimit": {"count": 1, "window": "1s"},
		"globalLimit": {"count": 1, "window": "1s"}
	}`
	cfg, err := ParsePolicy(fmt.Appendf(nil, policy, "personal-mcp"))
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.DirectAte.Pools["homelab"].MCPServers; !slices.Equal(got, []string{"personal-mcp"}) {
		t.Fatalf("mcpServers = %q", got)
	}
	_, err = ParsePolicy(fmt.Appendf(nil, policy, "personal-mcp.personal-mcp.svc"))
	if want := `directAte: pool "homelab" names unknown MCP server "personal-mcp.personal-mcp.svc"`; err == nil || err.Error() != want {
		t.Fatalf("got %v, want %q", err, want)
	}
}
