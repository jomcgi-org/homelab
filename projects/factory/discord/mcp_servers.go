package discord

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/jomcgi/homelab/projects/factory/discord/turnplace"
	"github.com/jomcgi/homelab/projects/factory/run/ateapi"
)

// mcpServer is a cluster MCP server that an actor reaches through Substrate's
// egress gateway. The server verifies the actor JWT for its own audience and
// admits atespaces by name, so an egress rule alone gives no access.
type mcpServer struct {
	host     string
	port     int32
	path     string // "/mcp" when empty.
	audience string
	// timeoutMs is the limit of one call; 0 is defaultMCPTimeoutMs.
	timeoutMs int
	// placeBound is a server that serves each Discord server and takes the
	// place of a call from the token. The rule of a turn then names a second
	// audience, the place of that turn (turnplace).
	placeBound bool
	// openOnly is a place-bound server for turns in open channels alone, and only
	// of the Discord servers that DirectATERunner.PeerAllowed admits.
	openOnly     bool
	operatorOnly bool
	// tools are the tools of a server that a turn may call. A new
	// tool of the server reaches no turn until this list names it.
	tools []string
}

const defaultMCPTimeoutMs = 60_000

// sessionMeshName is the name of session-mesh in the command of a turn.
const sessionMeshName = "session-mesh"

// sessionMeshTools are the tools of session-mesh that a turn may call. With them
// a turn reads and answers what a peer sent to it. Discord text can steer a turn,
// so the list has no tool that starts a message to a peer (notify, ask), lists
// the peers, or opens a route to the actor (expose).
var sessionMeshTools = []string{"attach", "set_topics", "mesh_inbox", "ack", "reply"}

const operatorAtespace = "factory-discord-operator"

// invariant: HOME-2825-2
func (p DirectAtePool) OperatorMCPServers() []string {
	var names []string
	if p.Atespace == operatorAtespace {
		for _, name := range p.MCPServers {
			if mcpServers[name].operatorOnly {
				names = append(names, name)
			}
		}
	}
	return names
}

// mcpServers holds each server that a pool's mcpServers list can name. The
// policy names a server and never gives a host, so it cannot send an actor
// JWT to another service.
var mcpServers = map[string]mcpServer{
	"bosun-operator": {
		host: "discord-bridge.factory-discord.svc", port: 8080, path: "/operator/mcp", audience: "bosun-operator-mcp", operatorOnly: true, timeoutMs: 60_000,
		tools: []string{"repo_search", "repo_read", "issue_list", "issue_get", "issue_create", "issue_update", "factory_status", "orchestrator_steer"},
	},
	"factory-observe": {
		host: "factory-observe.factory-discord.svc", port: 8080, path: "/mcp", audience: "factory-observe", operatorOnly: true, timeoutMs: 60_000,
		tools: []string{"metrics", "alerts", "rollout_status", "k8s_get", "logs", "triage", "factory_schema", "factory_sql", "ci_log"},
	},
	"bosun-artifacts": {
		host: "bosun-artifacts.factory-discord.svc", port: 8080, audience: "bosun-artifacts", placeBound: true,
		tools: []string{"put", "template", "list", "delete"},
	},
	// The bridge itself (peers_mcp.go). An ask waits for a whole turn of the
	// other server.
	"bosun-peers": {
		host: "discord-bridge.factory-discord.svc", port: 8080, path: "/peers/mcp", audience: "bosun-peers",
		timeoutMs: 180_000, placeBound: true, openOnly: true,
		tools: []string{"peers_list", "peer_ask", "peer_post"},
	},
	"personal-mcp": {host: "personal-mcp.personal-mcp.svc", port: 8080, audience: "personal-mcp"},
}

// MCPServersFor returns the MCP servers for turns of the Discord server guild.
// Only the server that the atespace is named for (discord-<guild ID>) gets
// them. Another server that shares the pool gets none (HOME-1936). A
// place-bound MCP server is not among them (PlaceMCPServers).
func (p DirectAtePool) MCPServersFor(guild string) []string {
	if guild == "" || p.Atespace != "discord-"+guild {
		return nil
	}
	return p.mcpServers(false)
}

// PlaceMCPServers returns the pool's place-bound MCP servers. Only the default
// runner gets them, for the turns of each Discord server.
func (p DirectAtePool) PlaceMCPServers() []string { return p.mcpServers(true) }

func (p DirectAtePool) mcpServers(placeBound bool) []string {
	var names []string
	for _, name := range p.MCPServers {
		if !mcpServers[name].operatorOnly && mcpServers[name].placeBound == placeBound {
			names = append(names, name)
		}
	}
	return names
}

// turnPlaceKey holds the place of a turn in the context of that turn. No
// runner or actor keeps it: each turn has its own context and its own actor. The
// empty place says that the bridge does not know the place.
type turnPlaceKey struct{}

func withTurnPlace(ctx context.Context, p turnplace.Place) context.Context {
	return context.WithValue(ctx, turnPlaceKey{}, p)
}

// audiences are the audiences of the actor JWT for a call to the server in the
// turn of ctx. A place-bound server has none, and so no rule, in a turn whose
// place the bridge does not know. A context that holds no place value at all is a
// fault in the wiring, so it is an error. An open-only server has no audience in
// a private place either.
// invariant: HOME-2675-1
// invariant: HOME-2675-2
// invariant: HOME-2791-1
func (s mcpServer) audiences(ctx context.Context) ([]string, error) {
	if !s.placeBound {
		return []string{s.audience}, nil
	}
	p, ok := ctx.Value(turnPlaceKey{}).(turnplace.Place)
	if ok && (p == (turnplace.Place{}) || (s.openOnly && p.Private)) {
		return nil, nil
	}
	place, err := p.Audience()
	if err != nil {
		return nil, err
	}
	return []string{s.audience, place}, nil
}

// turnServer is an MCP server that the actor of one turn may call.
type turnServer struct {
	mcpServer
	name string
	// signed are the audiences of the actor JWT for the server.
	signed []string
}

// turnServers returns the MCP servers for the turn of ctx. The egress rules and
// the command of a turn both come from this list, so the command names no server
// without a rule.
// invariant: HOME-2683-1
// invariant: HOME-2791-1
func (r *DirectATERunner) turnServers(ctx context.Context) ([]turnServer, error) {
	var servers []turnServer
	for _, name := range r.MCPServers {
		server, ok := mcpServers[name]
		if !ok {
			return nil, fmt.Errorf("unknown MCP server %q", name)
		}
		if server.operatorOnly && (r.Pool.Atespace != operatorAtespace || r.SessionPrefix != "operator") {
			continue
		}
		if server.openOnly {
			if place, ok := ctx.Value(turnPlaceKey{}).(turnplace.Place); ok && (r.PeerAllowed == nil || !r.PeerAllowed(place.Server)) {
				continue
			}
		}
		audiences, err := server.audiences(ctx)
		if err != nil {
			return nil, fmt.Errorf("the turn has no place for MCP server %q: %w", name, err)
		}
		if len(audiences) == 0 {
			continue // The place of the turn is not known, or not open enough.
		}
		servers = append(servers, turnServer{mcpServer: server, name: name, signed: audiences})
	}
	return servers, nil
}

// mcpConfig gives Claude only the tools of place-bound or operator servers.
// Both may use the mesh when the pool allows it. Only Joe may list peers.
// invariant: HOME-2683-1
func mcpConfig(servers []turnServer, clusterDomain, meshURL string) (config string, tools []string) {
	type entry struct {
		Type    string            `json:"type"`
		URL     string            `json:"url"`
		Headers map[string]string `json:"headers"`
		// AlwaysLoad shows the tools to the model from the first step.
		AlwaysLoad bool `json:"alwaysLoad"`
		Timeout    int  `json:"timeout"` // Of one call, in milliseconds.
	}
	entries := map[string]entry{}
	operator := false
	for _, s := range servers {
		operator = operator || s.operatorOnly
		if !s.placeBound && !s.operatorOnly {
			continue
		}
		entries[s.name] = entry{
			Type: "http",
			URL:  "http://" + expandClusterHosts(s.host, clusterDomain)[0] + ":" + strconv.Itoa(int(s.port)) + cmp.Or(s.path, "/mcp"),
			// The egress gateway puts the actor JWT in place of this fixed word.
			Headers:    map[string]string{"Authorization": "Bearer actor-jwt"},
			AlwaysLoad: true,
			Timeout:    cmp.Or(s.timeoutMs, defaultMCPTimeoutMs),
		}
		for _, tool := range s.tools {
			tools = append(tools, "mcp__"+s.name+"__"+tool)
		}
	}
	if len(entries) == 0 {
		return "", nil
	}
	if meshURL != "" {
		entries[sessionMeshName] = entry{
			Type: "http",
			URL:  meshURL,
			// Never Authorization: the egress rule of the mesh replaces this header.
			Headers:    map[string]string{"x-mesh-authorization": "Bearer actor-jwt"},
			AlwaysLoad: true,
			Timeout:    defaultMCPTimeoutMs,
		}
		if operator {
			tools = append(tools, "mcp__"+sessionMeshName+"__peers")
		}
		for _, tool := range sessionMeshTools {
			tools = append(tools, "mcp__"+sessionMeshName+"__"+tool)
		}
	}
	raw, _ := json.Marshal(map[string]any{"mcpServers": entries}) // Strings and numbers always encode.
	return string(raw), tools
}

// egressRule lets an actor call the server, with an actor JWT for audiences
// that the gateway injects.
func (s mcpServer) egressRule(clusterDomain string, audiences []string) *ateapi.EgressRule {
	return &ateapi.EgressRule{
		Http: &ateapi.HttpRule{
			Hostnames: expandClusterHosts(s.host, clusterDomain),
			Ports:     &ateapi.Ports{Numbers: []int32{s.port}},
			Effects: &ateapi.HttpRuleEffects{
				ReplaceHeaders: []*ateapi.CredentialHeader{
					{
						Header: "Authorization",
						Prefix: "Bearer ",
						ActorJwt: &ateapi.ActorJwtSource{
							Audiences:         audiences,
							ExpirationSeconds: 900,
						},
					},
				},
			},
		},
	}
}
