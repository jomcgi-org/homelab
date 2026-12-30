package discord

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
)

type operatorVerifier struct{ space, aud string }

func (v operatorVerifier) VerifyAudiences(context.Context, string) (actorjwt.Identity, []string, error) {
	return actorjwt.Identity{Atespace: v.space}, []string{v.aud}, nil
}

// invariant: HOME-2825-2
func TestOnlyOperatorActorsReachFactoryTools(t *testing.T) {
	for _, tc := range []struct {
		space, aud string
		status     int
	}{
		{"factory-discord-agent", "bosun-operator-mcp", 403},
		{operatorAtespace, "bosun-peers", 403},
		{operatorAtespace, "bosun-operator-mcp", 200},
	} {
		h := OperatorHandler{Verifier: operatorVerifier{tc.space, tc.aud}}
		r := httptest.NewRequest("POST", "/operator/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		r.Header.Set("Authorization", "Bearer test")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.status {
			t.Fatal(tc, w.Code)
		}
		if w.Code == 200 {
			var result struct {
				Result struct{ Tools []struct{ Name string } }
			}
			if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			var names []string
			for _, tool := range result.Result.Tools {
				names = append(names, tool.Name)
			}
			if !slices.Equal(names, mcpServers["bosun-operator"].tools) {
				t.Fatal(names)
			}
		}
	}
}

// invariant: HOME-2825-2
func TestOperatorOnlyCommandAndMesh(t *testing.T) {
	p := DirectAtePool{Atespace: "discord-123", Model: "claude-opus-5-6", MCPServers: []string{"bosun-operator", "factory-observe"}}
	if len(p.MCPServersFor("123"))+len(p.PlaceMCPServers())+len(p.OperatorMCPServers()) != 0 {
		t.Fatal("ordinary pool got operator tools")
	}
	p.Atespace = operatorAtespace
	r := DirectATERunner{Pool: p, MCPServers: p.OperatorMCPServers(), SessionPrefix: "agent"}
	if servers, err := r.turnServers(t.Context()); err != nil || len(servers) > 0 {
		t.Fatal(servers, err)
	}
	r.SessionPrefix = "operator"
	servers, err := r.turnServers(t.Context())
	if err != nil || len(servers) != 2 {
		t.Fatal(servers, err)
	}
	assignment, err := p.assignment("hello", time.Minute, servers, "cluster.local", "http://mesh/mcp")
	if err != nil {
		t.Fatal(err)
	}
	command := strings.Join(assignment.Command, " ")
	for _, want := range []string{"--max-turns 12", "--tools  --", "--strict-mcp-config", "--disable-slash-commands", "mcp__session-mesh__peers", "mcp__bosun-operator__issue_update", "mcp__factory-observe__logs", "/operator/mcp", "factory-observe.factory-discord.svc"} {
		if !strings.Contains(command, want) {
			t.Error(want, command)
		}
	}
}

func TestOperatorSteerContract(t *testing.T) {
	cfg := OperatorTemporal{WorkflowID: "factory-orchestrator/homelab"}
	opts, err := cfg.update(SteerArgs{Action: "wake", Instructions: "prioritize HOME-1", IdempotencyKey: "test"})
	if err != nil || opts.UpdateName != "factory-orchestrator-human-steer" || opts.WorkflowID != cfg.WorkflowID {
		t.Fatal(opts, err)
	}
	b, _ := json.Marshal(opts.Args[0])
	if string(b) != `{"operator":"jomcgi","instructions":"prioritize HOME-1","action":"wake","idempotency_key":"test"}` {
		t.Fatal(string(b))
	}
	for _, invalid := range []SteerArgs{{}, {Action: "restart"}} {
		if _, err := cfg.update(invalid); err == nil {
			t.Fatal(invalid)
		}
	}
	for _, path := range []string{"/absolute", "../escape", "a/../b", "a\\b", "a?ref=other"} {
		if repoPath(path) {
			t.Fatal(path)
		}
	}
}
