package main

import (
	"io"
	"log/slog"
	"slices"
	"testing"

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
