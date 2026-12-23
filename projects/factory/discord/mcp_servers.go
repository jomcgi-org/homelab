package discord

import (
	"github.com/jomcgi/homelab/projects/factory/run/ateapi"
)

// mcpServer is a cluster MCP server that an actor reaches through Substrate's
// egress gateway. The server verifies the actor JWT for its own audience and
// admits atespaces by name, so an egress rule alone gives no access.
type mcpServer struct {
	host     string
	port     int32
	audience string
}

// mcpServers holds each server that a pool's mcpServers list can name. The
// policy names a server and never gives a host, so it cannot send an actor
// JWT to another service.
var mcpServers = map[string]mcpServer{
	"personal-mcp": {host: "personal-mcp.personal-mcp.svc", port: 8080, audience: "personal-mcp"},
}

// MCPServersFor returns the MCP servers for turns of the Discord server guild.
// Only the server that the atespace is named for (discord-<guild ID>) gets
// them. Another server that shares the pool gets none (HOME-1936).
func (p DirectAtePool) MCPServersFor(guild string) []string {
	if guild == "" || p.Atespace != "discord-"+guild {
		return nil
	}
	return p.MCPServers
}

// egressRule lets an actor call the server, with an actor JWT that the
// gateway injects.
func (s mcpServer) egressRule(clusterDomain string) *ateapi.EgressRule {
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
							Audiences:         []string{s.audience},
							ExpirationSeconds: 900,
						},
					},
				},
			},
		},
	}
}
