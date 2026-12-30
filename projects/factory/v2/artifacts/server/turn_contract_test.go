package server

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/artifacts/sse"
	"github.com/jomcgi/homelab/projects/factory/v2/artifacts/store"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
)

// TestThreeServiceTurnWireContract runs a full in-process end-to-end turn using
// the REAL artifacts/server + PostgreSQL, REAL worker activities.RunnerActivities,
// and the REAL compiled turn-agent binary through a simulated atenet-egress
// Actor JWT header-replacement proxy.
func TestThreeServiceTurnWireContract(t *testing.T) {
	turnAgentBin := os.Getenv("TURN_AGENT_BIN")
	if turnAgentBin == "" {
		t.Fatal("TURN_AGENT_BIN env var not set")
	}
	absBin := turnAgentBin
	if _, err := os.Stat(absBin); err != nil {
		if srcdir := os.Getenv("TEST_SRCDIR"); srcdir != "" {
			absBin = filepath.Join(srcdir, "_main", turnAgentBin)
		}
	}
	var err error
	absBin, err = filepath.Abs(absBin)
	if err != nil {
		t.Fatalf("resolve TURN_AGENT_BIN %q: %v", turnAgentBin, err)
	}

	h := newHarness(t, ModeStandard, "", []store.PoolKey{
		{PoolNamespace: "substrate-pilot-systrap", PoolName: "pilot-systrap"},
	})
	artifactsSrv := httptest.NewServer(h.srv)
	defer artifactsSrv.Close()

	tokenPath := filepath.Join(t.TempDir(), "sa-token")
	if err := os.WriteFile(tokenPath, []byte("runner-tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	acts := &activities.RunnerActivities{
		ArtifactsURL:       artifactsSrv.URL,
		ArtifactsTokenFile: tokenPath,
		HTTPClient:         artifactsSrv.Client(),
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	turnID := "turn-contract-1"
	atespace := "pilot-systrap"
	actorName := activities.DeterministicActorName(turnID, 1)
	actorUID := "uid-contract-1"

	// 1. Reserve grant with embedded assignment payload via REAL RunnerActivities.
	reserved, err := acts.ReserveGrant(ctx, activities.ReserveGrantInput{
		TurnID:           turnID,
		WorkflowID:       "pilot-turn/pilot-systrap/" + turnID,
		TurnSeq:          1,
		Generation:       1,
		Atespace:         atespace,
		ActorTemplate:    "pilot-systrap-v2",
		ActorName:        actorName,
		PoolNamespace:    "substrate-pilot-systrap",
		PoolName:         "pilot-systrap",
		Role:             "coder",
		ModelAllowlist:   []string{"claude-sonnet-4-6"},
		BudgetMicros:     250_000,
		ExpiresInSeconds: 600,
		Assignment: &activities.TurnAssignment{
			CLI:                "command",
			Model:              "claude-sonnet-4-6",
			Prompt:             "verify contract",
			Interactive:        true,
			MaxLifetimeSeconds: 60,
			Env: map[string]string{
				"OPENAI_BASE_URL":    "http://broker.example/v1",
				"ANTHROPIC_BASE_URL": "http://broker.example/anthropic",
			},
			Command: []string{
				"/bin/sh", "-c",
				`test "$OPENAI_API_KEY" = "broker-injected" && test "$ANTHROPIC_API_KEY" = "broker-injected" && echo "contract-hello"`,
			},
		},
	})
	if err != nil {
		t.Fatalf("ReserveGrant: %v", err)
	}
	if reserved.GrantID != turnID || reserved.ActorName != actorName {
		t.Fatalf("ReserveGrant = %+v, want grant_id=%q actor_name=%q", reserved, turnID, actorName)
	}

	// 2. Stage an input blob via PUT /internal/v1/grants/{turn_id}/inputs/{name}
	//    (and verify idempotent retry).
	var gzBuf bytes.Buffer
	gw := gzip.NewWriter(&gzBuf)
	_, _ = gw.Write([]byte(`{"type":"user","text":"staged"}` + "\n"))
	_ = gw.Close()
	stagedBytes := gzBuf.Bytes()

	staged, err := acts.PutInput(ctx, activities.PutInputInput{
		TurnID: turnID,
		Name:   "cli_state.jsonl.gz",
		Data:   stagedBytes,
	})
	if err != nil {
		t.Fatalf("PutInput: %v", err)
	}
	if staged.Name != "cli_state.jsonl.gz" || staged.Path != "/v1/inputs/cli_state.jsonl.gz" || staged.SHA256 != shaHex(stagedBytes) {
		t.Fatalf("unexpected staged input ref: %+v", staged)
	}
	if _, err := acts.PutInput(ctx, activities.PutInputInput{
		TurnID: turnID,
		Name:   "cli_state.jsonl.gz",
		Data:   stagedBytes,
	}); err != nil {
		t.Fatalf("idempotent PutInput retry: %v", err)
	}

	// 3. Activate grant via REAL RunnerActivities (sending actor_uid + actor_name).
	if err := acts.ActivateGrant(ctx, activities.ActivateGrantInput{
		GrantID:   reserved.GrantID,
		Atespace:  atespace,
		ActorName: actorName,
		ActorUID:  actorUID,
	}); err != nil {
		t.Fatalf("ActivateGrant: %v", err)
	}

	// 4. Subscribe to live SSE stream before running turn-agent.
	sseReq, err := http.NewRequestWithContext(ctx, http.MethodGet, artifactsSrv.URL+"/v1/turns/"+turnID+"/stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	sseReq.Header.Set("Authorization", "Bearer bridge-tok")
	sseResp, err := artifactsSrv.Client().Do(sseReq)
	if err != nil {
		t.Fatalf("open SSE stream: %v", err)
	}
	defer sseResp.Body.Close()
	if sseResp.StatusCode != http.StatusOK {
		t.Fatalf("SSE stream status = %d, want 200", sseResp.StatusCode)
	}
	sseDone := make(chan []sse.Event, 1)
	go func() {
		var events []sse.Event
		scanner := bufio.NewScanner(sseResp.Body)
		for scanner.Scan() {
			line := scanner.Text()
			if strings.HasPrefix(line, "data: ") {
				var ev sse.Event
				if json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &ev) == nil {
					events = append(events, ev)
				}
			}
		}
		sseDone <- events
	}()

	// 5. Boot a simulated atenet-egress proxy that enforces turn-agent sends the
	//    placeholder "Bearer actor-jwt" header and replaces it with a real ES384
	//    Actor JWT before forwarding to artifactsSrv.
	actorJWT := h.actorToken(t, atespace, actorName, actorUID)
	targetURL, _ := url.Parse(artifactsSrv.URL)
	proxy := httputil.NewSingleHostReverseProxy(targetURL)
	var sawRequests atomic.Int32
	var missingPlaceholder atomic.Int32
	egressProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawRequests.Add(1)
		if r.Header.Get("Authorization") != "Bearer actor-jwt" {
			missingPlaceholder.Add(1)
			http.Error(w, "missing placeholder actor-jwt", http.StatusUnauthorized)
			return
		}
		r.Header.Set("Authorization", "Bearer "+actorJWT)
		proxy.ServeHTTP(w, r)
	}))
	defer egressProxy.Close()

	// 6. Execute the REAL compiled turn-agent binary in direct mode against egressProxy.
	wsDir := filepath.Join(t.TempDir(), "workspace")
	workDir := filepath.Join(t.TempDir(), "work")
	cmd := exec.CommandContext(ctx, absBin,
		"--mode=direct",
		"--artifacts-url="+egressProxy.URL,
		"--workspace="+wsDir,
		"--work="+workDir,
		"--healthz-addr=127.0.0.1:0",
		"--max-lifetime-sec=60",
	)
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + t.TempDir(),
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("turn-agent failed: %v\noutput:\n%s", err, string(out))
	}
	if missingPlaceholder.Load() != 0 {
		t.Fatalf("turn-agent sent %d requests without Authorization: Bearer actor-jwt", missingPlaceholder.Load())
	}
	if sawRequests.Load() < 6 {
		t.Fatalf("expected >= 6 turn-agent requests (assignment, input, progress, events, blobs, commit), got %d", sawRequests.Load())
	}

	// 7. AwaitTurnCommit via REAL RunnerActivities polls GET /internal/v1/grants/{turn_id}.
	committed, err := acts.AwaitTurnCommit(ctx, activities.AwaitTurnCommitInput{
		TurnID:       turnID,
		PollInterval: 10 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("AwaitTurnCommit: %v", err)
	}
	if !committed.Committed || committed.Outcome != "succeeded" || committed.ManifestSHA256 == "" ||
		committed.ManifestKey != "turns/"+turnID+"/manifest.json" {
		t.Fatalf("unexpected AwaitTurnCommit result: %+v", committed)
	}

	// Verify SSE subscriber received the rich text event + done event.
	select {
	case events := <-sseDone:
		var sawText, sawDone bool
		for _, ev := range events {
			if ev.Type == "text" && ev.Text == "contract-hello" {
				sawText = true
			}
			if ev.Type == "done" {
				sawDone = true
			}
		}
		if !sawText || !sawDone {
			t.Fatalf("expected SSE text='contract-hello' and done events, got %+v", events)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for SSE stream completion")
	}

	// Verify progress status was persisted in Postgres by turn-agent's POST /v1/progress.
	grantRec, blobs, commitRec, err := h.srv.store.GetGrant(ctx, turnID)
	if err != nil {
		t.Fatalf("store.GetGrant: %v", err)
	}
	if grantRec.LastProgressStatus == "" || commitRec == nil || len(blobs) == 0 {
		t.Fatalf("expected persisted progress, blobs, and commit; got status=%q blobs=%d commit=%v", grantRec.LastProgressStatus, len(blobs), commitRec != nil)
	}

	// Verify result.json uploaded by turn-agent is readable via internal proxy and reports contract-hello.
	resRec := h.do(t, http.MethodGet, "/internal/v1/turns/"+turnID+"/blobs/result.json", "runner-tok", nil, nil)
	if resRec.Code != http.StatusOK {
		t.Fatalf("internal get result.json status = %d body=%s", resRec.Code, resRec.Body.String())
	}
	var turnRes struct {
		Status    string `json:"status"`
		FinalText string `json:"final_text"`
		ExitCode  int    `json:"exit_code"`
	}
	if err := json.Unmarshal(resRec.Body.Bytes(), &turnRes); err != nil {
		t.Fatalf("decode result.json: %v", err)
	}
	if turnRes.Status != "completed" || turnRes.ExitCode != 0 || turnRes.FinalText != "contract-hello" {
		t.Fatalf("unexpected result.json: %+v", turnRes)
	}

	// 8. RevokeGrant via REAL RunnerActivities.
	if err := acts.RevokeGrant(ctx, activities.RevokeGrantInput{
		GrantID: reserved.GrantID,
		Reason:  "completed",
	}); err != nil {
		t.Fatalf("RevokeGrant: %v", err)
	}
	afterRevoke, _, _, err := h.srv.store.GetGrant(ctx, turnID)
	if err != nil {
		t.Fatalf("GetGrant after revoke: %v", err)
	}
	if afterRevoke.State != "revoked" {
		t.Fatalf("grant state after RevokeGrant = %q, want revoked", afterRevoke.State)
	}
}

func TestReserveGrantAcceptsReasoningEffortWireContract(t *testing.T) {
	h := newHarness(t, ModeStandard, "", []store.PoolKey{
		{PoolNamespace: "substrate-planner-v2", PoolName: "planner-v2"},
	})
	artifactsSrv := httptest.NewServer(h.srv)
	defer artifactsSrv.Close()

	tokenPath := filepath.Join(t.TempDir(), "sa-token")
	if err := os.WriteFile(tokenPath, []byte("runner-tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	acts := &activities.RunnerActivities{
		ArtifactsURL:       artifactsSrv.URL,
		ArtifactsTokenFile: tokenPath,
		BrokerActorHost:    "factory-broker.factory.example.test",
		HTTPClient:         artifactsSrv.Client(),
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	turnID := "pass-triage-effort-1"
	atespace := "factory-r-homelab-planner"
	actorName := activities.DeterministicActorName(turnID, 1)
	actorUID := "uid-effort-1"

	reserved, err := acts.ReserveGrant(ctx, activities.ReserveGrantInput{
		TurnID:           turnID,
		WorkflowID:       "pass/triage-effort-1",
		TurnSeq:          1,
		Generation:       1,
		Atespace:         atespace,
		ActorTemplate:    "planner-v2",
		ActorName:        actorName,
		PoolNamespace:    "substrate-planner-v2",
		PoolName:         "planner-v2",
		Role:             "scheduled",
		ModelAllowlist:   []string{"gpt-6.3-astra"},
		ExpiresInSeconds: 600,
		Assignment: &activities.TurnAssignment{
			CLI:             "codex",
			Model:           "gpt-6.3-astra",
			ReasoningEffort: "high",
		},
	})
	if err != nil {
		t.Fatalf("ReserveGrant with reasoning_effort failed: %v", err)
	}
	if err := acts.ActivateGrant(ctx, activities.ActivateGrantInput{
		GrantID:   reserved.GrantID,
		Atespace:  atespace,
		ActorName: actorName,
		ActorUID:  actorUID,
	}); err != nil {
		t.Fatalf("ActivateGrant: %v", err)
	}

	actorJWT := h.actorToken(t, atespace, actorName, actorUID)
	assignRec := h.do(t, http.MethodGet, "/v1/assignment", actorJWT, nil, nil)
	if assignRec.Code != http.StatusOK {
		t.Fatalf("GET /v1/assignment status = %d body=%s", assignRec.Code, assignRec.Body.String())
	}
	var got struct {
		ReasoningEffort string            `json:"reasoning_effort"`
		Env             map[string]string `json:"env"`
	}
	if err := json.Unmarshal(assignRec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode assignment: %v", err)
	}
	if got.ReasoningEffort != "high" {
		t.Fatalf("reasoning_effort = %q, want high", got.ReasoningEffort)
	}
	wantURL := "http://factory-broker.factory.example.test/v1/effort/high"
	if got.Env["OPENAI_BASE_URL"] != wantURL {
		t.Fatalf("OPENAI_BASE_URL = %q, want %q", got.Env["OPENAI_BASE_URL"], wantURL)
	}
}

// Only the roles that stay parked between turns get a grant of more than a day.
func TestReserveGrantLimitsTheLifeOfAGrantByRole(t *testing.T) {
	h := newHarness(t, ModeStandard, "", nil)
	const day = 24 * 3600
	for i, tc := range []struct {
		role string
		ttl  int64
		want int
	}{
		{"orchestrator", 7 * day, http.StatusCreated},
		{"factory_orchestrator", 7 * day, http.StatusCreated},
		{"perf_orchestrator", 7 * day, http.StatusCreated},
		{"orchestrator", 7*day + 1, http.StatusBadRequest},
		{"coder", day, http.StatusCreated},
		{"coder", day + 1, http.StatusBadRequest},
	} {
		body, err := json.Marshal(map[string]any{
			"turn_id": fmt.Sprintf("ttl-%d", i), "turn_seq": 1, "atespace": "factory-r-homelab-orchestrator", "pool_namespace": "p", "pool_name": "p",
			"actor_name": fmt.Sprintf("ttl-%d-g1", i), "role": tc.role, "expires_in_seconds": tc.ttl,
		})
		if err != nil {
			t.Fatal(err)
		}
		if rec := h.do(t, http.MethodPost, "/internal/v1/grants/reserve", "runner-tok", body, nil); rec.Code != tc.want {
			t.Errorf("%s with %d seconds: HTTP %d, want %d: %s", tc.role, tc.ttl, rec.Code, tc.want, rec.Body)
		}
	}
}
