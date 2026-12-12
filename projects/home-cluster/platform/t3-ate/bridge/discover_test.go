package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

func TestKubeAgentDiscovererListsPaginatesFiltersAndCaches(t *testing.T) {
	t.Parallel()

	tokenPath := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenPath, []byte("kube-caller-jwt\n"), 0o600); err != nil {
		t.Fatalf("write token file: %v", err)
	}

	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodGet {
			t.Errorf("unexpected method %s", r.Method)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer kube-caller-jwt" {
			t.Errorf("unexpected auth header %q", got)
		}
		if r.URL.Path != "/apis/api.kagent.dev/v1alpha3/agents" {
			t.Errorf("unexpected path %q", r.URL.Path)
		}

		cont := r.URL.Query().Get("continue")
		w.Header().Set("Content-Type", "application/json")
		if cont == "" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"metadata": map[string]any{"continue": "page-2"},
				"items": []map[string]any{
					{
						"metadata": map[string]any{"namespace": "factory-fable", "name": "fable"},
						"spec": map[string]any{
							"harnessRef": map[string]any{"name": "claude"},
							"template": map[string]any{
								"inline": map[string]any{"description": "Weekly reliability proposer"},
							},
						},
					},
					{
						"metadata": map[string]any{
							"namespace":         "factory-old",
							"name":              "terminating-agent",
							"deletionTimestamp": "2026-12-09T10:00:00Z",
						},
						"spec": map[string]any{
							"harnessRef": map[string]any{"name": "codex"},
						},
					},
				},
			})
			return
		}
		if cont != "page-2" {
			t.Errorf("unexpected continue token %q", cont)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"metadata": map[string]any{},
			"items": []map[string]any{
				{
					"metadata": map[string]any{"namespace": "factory-arbiter", "name": "arbiter"},
					"spec": map[string]any{
						"harnessRef": map[string]any{"name": "claude"},
						"template": map[string]any{
							"inline": map[string]any{"description": "Hold arbiter"},
						},
					},
				},
			},
		})
	}))
	defer srv.Close()

	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	disc, err := NewKubeAgentDiscoverer(KubeAgentDiscovererConfig{
		APIServerURL:    srv.URL,
		CallerTokenFile: tokenPath,
		CacheTTL:        30 * time.Second,
		HTTPClient:      srv.Client(),
		Now:             func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("NewKubeAgentDiscoverer: %v", err)
	}

	got, err := disc.ListAgents(context.Background())
	if err != nil {
		t.Fatalf("ListAgents: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 live agents (terminating filtered), got %+v", got)
	}
	// Sorted alphabetically by ID.
	if got[0].ID != "factory-arbiter/arbiter" || got[0].Atespace != "factory-arbiter" || got[0].Harness != "claude" || got[0].Description != "Hold arbiter" {
		t.Fatalf("unexpected first agent: %+v", got[0])
	}
	if got[1].ID != "factory-fable/fable" || got[1].DisplayName != "factory-fable/fable" || got[1].Description != "Weekly reliability proposer" {
		t.Fatalf("unexpected second agent: %+v", got[1])
	}
	if calls.Load() != 2 {
		t.Fatalf("expected 2 paginated API calls, got %d", calls.Load())
	}

	// Second call within CacheTTL hits memory cache.
	got2, err := disc.ListAgents(context.Background())
	if err != nil {
		t.Fatalf("cached ListAgents: %v", err)
	}
	if len(got2) != 2 || calls.Load() != 2 {
		t.Fatalf("expected cached response with 2 total API calls, got len=%d calls=%d", len(got2), calls.Load())
	}

	// Advance past CacheTTL to trigger refresh.
	now = now.Add(31 * time.Second)
	if _, err := disc.ListAgents(context.Background()); err != nil {
		t.Fatalf("refreshed ListAgents: %v", err)
	}
	if calls.Load() != 4 {
		t.Fatalf("expected 4 total API calls after TTL expiry, got %d", calls.Load())
	}
}

func TestConfigNormalizeDiscoverAllAgentsAndWildcards(t *testing.T) {
	t.Parallel()

	// Empty static agents is allowed when discoverAllAgents=true.
	cfg, err := ParseConfig([]byte(`{
		"discoverAllAgents": true,
		"defaultAgentId": "factory-fable/fable",
		"excludeNamespaces": ["kube-system", "kube-system"],
		"excludeAgents": ["discord-unsafe/unsafe"],
		"delegatedIdentities": [
			{
				"namespace": "factory",
				"serviceAccount": "factory-connector",
				"agentIds": ["*"]
			},
			{
				"namespace": "factory",
				"serviceAccount": "factory-intsec-audit",
				"agentIds": ["factory-intsec/intsec-audit"]
			}
		]
	}`))
	if err != nil {
		t.Fatalf("ParseConfig discoverAllAgents: %v", err)
	}
	if !cfg.DiscoverAllAgents {
		t.Fatalf("expected DiscoverAllAgents=true")
	}
	if len(cfg.ExcludeNamespaces) != 1 || cfg.ExcludeNamespaces[0] != "kube-system" {
		t.Fatalf("unexpected ExcludeNamespaces: %+v", cfg.ExcludeNamespaces)
	}
	if len(cfg.ExcludeAgents) != 1 || cfg.ExcludeAgents[0] != "discord-unsafe/unsafe" {
		t.Fatalf("unexpected ExcludeAgents: %+v", cfg.ExcludeAgents)
	}
	if len(cfg.DelegatedIdentities) != 2 || len(cfg.DelegatedIdentities[0].AgentIDs) != 1 || cfg.DelegatedIdentities[0].AgentIDs[0] != "*" {
		t.Fatalf("unexpected DelegatedIdentities: %+v", cfg.DelegatedIdentities)
	}

	// Wildcard is also valid on static allowlist configs.
	staticWildcard, err := ParseConfig([]byte(`{
		"agents": [{"namespace": "factory-r-homelab", "name": "homelab-codex"}],
		"delegatedIdentities": [
			{"namespace": "factory", "serviceAccount": "factory-connector", "agentIds": ["*"]}
		]
	}`))
	if err != nil {
		t.Fatalf("ParseConfig static wildcard: %v", err)
	}
	if staticWildcard.DelegatedIdentities[0].AgentIDs[0] != "*" {
		t.Fatalf("expected wildcard preserved: %+v", staticWildcard.DelegatedIdentities[0])
	}

	// Invalid excludeAgent rejected.
	if _, err := ParseConfig([]byte(`{"discoverAllAgents": true, "excludeAgents": ["not-an-agent"]}`)); err == nil {
		t.Fatalf("expected error for invalid excludeAgents entry")
	}

	// Static mode still requires at least one agent.
	if _, err := ParseConfig([]byte(`{"discoverAllAgents": false}`)); err == nil || !strings.Contains(err.Error(), "at least one allowlisted agent") {
		t.Fatalf("expected allowlist requirement error, got %v", err)
	}
}

type fakeDiscoverer struct {
	agents []protocol.AgentDescriptor
	err    error
}

func (f *fakeDiscoverer) ListAgents(_ context.Context) ([]protocol.AgentDescriptor, error) {
	if f.err != nil {
		return nil, f.err
	}
	return cloneAgentDescriptors(f.agents), nil
}

func TestServiceDynamicDiscoveryMergeWildcardDelegationAndFallback(t *testing.T) {
	t.Parallel()

	primarySess := newFakeSessions()
	primaryA2A := newFakeA2A()
	delegSess := newFakeSessions()
	delegA2A := newFakeA2A()
	ateCtl := &fakeAte{
		actorsByAtespace: map[string][]protocol.ActorInfo{
			"factory-fable": {
				{
					Atespace:  "factory-fable",
					Name:      "session-fable-sess-1",
					State:     "RUNNING",
					Available: true,
				},
			},
		},
	}

	// Seed a factory session owned by factory-connector on a dynamically discovered agent.
	delegSess.sessions["fable-sess-1"] = &kagent.Session{
		ID:             "fable-sess-1",
		ContextID:      "fable-sess-1",
		Name:           "Weekly reliability audit",
		AgentNamespace: "factory-fable",
		AgentName:      "fable",
		State:          kagent.RuntimeReady,
		CreatedAt:      time.Date(2026, 12, 9, 11, 0, 0, 0, time.UTC),
	}

	cfg := Config{
		DiscoverAllAgents: true,
		DefaultAgentID:    "factory-r-homelab/homelab-codex",
		ExcludeNamespaces: []string{"excluded-ns"},
		ExcludeAgents:     []string{"factory-arbiter/hidden"},
		Agents: []protocol.AgentDescriptor{
			{
				Namespace:     "factory-r-homelab",
				Name:          "homelab-codex",
				DisplayName:   "Homelab Coder (Codex)",
				EgressSummary: "Guarded Git push",
				RepoPatterns:  []string{"github.com/jomcgi-org/homelab"},
			},
		},
	}

	svc, err := NewService(cfg, primarySess, primaryA2A, ateCtl, nil)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	disc := &fakeDiscoverer{
		agents: []protocol.AgentDescriptor{
			{
				ID:          "factory-r-homelab/homelab-codex",
				Namespace:   "factory-r-homelab",
				Name:        "homelab-codex",
				Atespace:    "factory-r-homelab",
				DisplayName: "factory-r-homelab/homelab-codex",
				Description: "Native CRD description",
				Harness:     "codex",
			},
			{
				ID:          "factory-fable/fable",
				Namespace:   "factory-fable",
				Name:        "fable",
				Atespace:    "factory-fable",
				DisplayName: "factory-fable/fable",
				Description: "Weekly reliability proposer",
				Harness:     "claude",
			},
			{
				ID:        "excluded-ns/skip-me",
				Namespace: "excluded-ns",
				Name:      "skip-me",
				Atespace:  "excluded-ns",
			},
			{
				ID:        "factory-arbiter/hidden",
				Namespace: "factory-arbiter",
				Name:      "hidden",
				Atespace:  "factory-arbiter",
			},
		},
	}
	svc.SetAgentDiscoverer(disc)

	// Register wildcard delegated client.
	if err := svc.AddDelegatedClient(DelegatedClient{
		Owner:    "factory/factory-connector",
		AgentIDs: []string{WildcardAgentID},
		Sessions: delegSess,
		A2A:      delegA2A,
	}); err != nil {
		t.Fatalf("AddDelegatedClient wildcard: %v", err)
	}

	ctx := context.Background()

	// Agents merges static overrides with native CRD fields and excludes filtered entries.
	agentsResp := svc.AgentsWithContext(ctx)
	if agentsResp.DefaultAgentID != "factory-r-homelab/homelab-codex" {
		t.Fatalf("unexpected default agent: %q", agentsResp.DefaultAgentID)
	}
	if len(agentsResp.Agents) != 2 {
		t.Fatalf("expected 2 merged agents, got %+v", agentsResp.Agents)
	}
	// Static override stays first, keeping DisplayName/EgressSummary/RepoPatterns and inheriting Description/Harness.
	if agentsResp.Agents[0].ID != "factory-r-homelab/homelab-codex" ||
		agentsResp.Agents[0].DisplayName != "Homelab Coder (Codex)" ||
		agentsResp.Agents[0].Description != "Native CRD description" ||
		agentsResp.Agents[0].Harness != "codex" {
		t.Fatalf("unexpected merged static agent: %+v", agentsResp.Agents[0])
	}
	if agentsResp.Agents[1].ID != "factory-fable/fable" || agentsResp.Agents[1].Harness != "claude" {
		t.Fatalf("unexpected discovered agent: %+v", agentsResp.Agents[1])
	}

	// Wildcard delegated identity sees sessions on the dynamically discovered agent.
	threadsResp, err := svc.ListThreadsWithOptions(ctx, "", true)
	if err != nil {
		t.Fatalf("ListThreadsWithOptions: %v", err)
	}
	if len(threadsResp.Threads) != 1 || threadsResp.Threads[0].SessionID != "fable-sess-1" || threadsResp.Threads[0].Owner != "factory/factory-connector" {
		t.Fatalf("expected delegated session on discovered agent, got %+v", threadsResp.Threads)
	}

	// GetThread resolves the dynamically discovered delegated session.
	detail, err := svc.GetThread(ctx, "fable-sess-1")
	if err != nil {
		t.Fatalf("GetThread on discovered agent: %v", err)
	}
	if detail.AgentID != "factory-fable/fable" || detail.Name != "Weekly reliability audit" {
		t.Fatalf("unexpected thread detail: %+v", detail)
	}

	// ListActors discovers the actor in factory-fable and marks it interactive.
	actorsResp, err := svc.ListActors(ctx, "")
	if err != nil {
		t.Fatalf("ListActors: %v", err)
	}
	if len(actorsResp.Actors) != 1 || !actorsResp.Actors[0].Interactive || actorsResp.Actors[0].SessionName != "Weekly reliability audit" {
		t.Fatalf("expected interactive actor in discovered atespace, got %+v", actorsResp.Actors)
	}

	// CreateThread works directly on a dynamically discovered agent.
	created, err := svc.CreateThread(ctx, protocol.CreateThreadRequest{
		AgentID: "factory-fable/fable",
		Title:   "Operator fable session",
	})
	if err != nil {
		t.Fatalf("CreateThread on discovered agent: %v", err)
	}
	if created.AgentID != "factory-fable/fable" {
		t.Fatalf("unexpected created agentId: %+v", created)
	}

	// Transient discovery failure falls back to last known discovered catalog.
	disc.err = errors.New("apiserver timeout")
	fallbackResp := svc.AgentsWithContext(ctx)
	if len(fallbackResp.Agents) != 2 {
		t.Fatalf("expected stale cache fallback with 2 agents, got %+v", fallbackResp.Agents)
	}
}

type discoveryTransport func(*http.Request) (*http.Response, error)

func (f discoveryTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDiscoverMinimalAgentWithoutAnnotations(t *testing.T) {
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: discoveryTransport(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"items":[{"metadata":{"namespace":"agents","name":"plain"}}]}`))}, nil
	})}
	d, err := NewKubeAgentDiscoverer(KubeAgentDiscovererConfig{APIServerURL: "https://example.invalid", CallerTokenFile: token, HTTPClient: client})
	if err != nil {
		t.Fatal(err)
	}
	agents, err := d.ListAgents(context.Background())
	if err != nil || len(agents) != 1 {
		t.Fatalf("agents = %+v, err = %v", agents, err)
	}
	a := agents[0]
	if a.ID != "agents/plain" || a.DisplayName != a.ID || a.Atespace != "agents" || a.Description != "" || a.Harness != "" {
		t.Fatalf("minimal agent = %+v", a)
	}
}
