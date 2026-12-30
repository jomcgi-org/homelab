package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

func TestHTTPArtifactsClientReadsATurn(t *testing.T) {
	replies := map[string]string{
		"/internal/v1/grants?atespace=space":                      `{"grants":[{"turn_id":"t-1","actor_name":"turn-1-g1","state":"active"}]}`,
		"/internal/v1/grants?actor_name=turn-0-g1&atespace=space": `{"grants":[{"turn_id":"t-0","actor_name":"turn-0-g1","state":"committed"}]}`,
		"/internal/v1/grants/t-0":                                 `{"grant":{"turn_id":"t-0","workflow_id":"wi/b/HOME/HOME-1","role":"coder","state":"committed","assignment":{"cli":"claude","interactive":true,"max_turns":3},"expires_at":"2026-12-28T10:00:00Z"},"blobs":[],"committed":true,"outcome":"succeeded"}`,
		"/internal/v1/grants/t-0/inputs/prompt.md":                "fix it",
		"/internal/v1/turns/t-0/blobs/transcript.jsonl.gz":        "zipped",
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reply, ok := replies[r.URL.String()]
		if !ok || r.Method != http.MethodGet {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"factory_error":"grant_not_found"}`)
			return
		}
		fmt.Fprint(w, reply)
	}))
	defer srv.Close()
	client, err := NewHTTPArtifactsClient(srv.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if active, err := client.ListGrants(ctx, "space", ""); err != nil || len(active) != 1 || active[0] != (GrantRef{TurnID: "t-1", ActorName: "turn-1-g1", State: "active"}) {
		t.Errorf("active grants = %+v, %v", active, err)
	}
	if one, err := client.ListGrants(ctx, "space", "turn-0-g1"); err != nil || len(one) != 1 || one[0] != (GrantRef{TurnID: "t-0", ActorName: "turn-0-g1", State: "committed"}) {
		t.Errorf("grant of an actor = %+v, %v", one, err)
	}
	turn, err := client.GetTurn(ctx, "t-0")
	if err != nil {
		t.Fatal(err)
	}
	if g := turn.Grant; g.TurnID != "t-0" || g.WorkflowID != "wi/b/HOME/HOME-1" || g.Role != "coder" || !g.Assignment.Interactive || !turn.ended() || turn.result() != "succeeded" {
		t.Errorf("turn = %+v", turn)
	}
	for want, open := range map[string]func() (io.ReadCloser, error){
		"fix it": func() (io.ReadCloser, error) { return client.OpenInput(ctx, "t-0", promptInput) },
		"zipped": func() (io.ReadCloser, error) { return client.OpenBlob(ctx, "t-0", transcriptBlob) },
	} {
		body, err := open()
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(body)
		body.Close()
		if err != nil || string(got) != want {
			t.Errorf("body = %q, %v, want %q", got, err, want)
		}
	}
	if _, err := client.GetTurn(ctx, "t-9"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown turn: %v", err)
	}
}

func TestToolResultWithTextOnlyShowsIt(t *testing.T) {
	ev := translateArtifactsEvent(artifactsSSEEvent{Type: protocol.EventToolResult, ToolID: "a", Text: "2 files"})
	if ev.ToolOutput != "2 files" || ev.ToolStatus != protocol.ToolStatusCompleted {
		t.Errorf("event = %+v", ev)
	}
}

func TestHTTPArtifactsClientReserveStreamAndRevoke(t *testing.T) {
	tokenPath := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenPath, []byte("sa-jwt-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var (
		gotReserveAuth  string
		gotActivateUID  string
		gotActivateName string
		gotStreamAuth   string
		gotLastEventID  string
		revokedReason   string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/internal/v1/grants/reserve":
			gotReserveAuth = r.Header.Get("Authorization")
			var req ReserveGrantRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(GrantReceipt{
				TurnID:    req.TurnID,
				Atespace:  req.Atespace,
				ActorName: req.ActorName,
				Status:    "reserved",
			})
		case r.Method == http.MethodPost && r.URL.Path == "/internal/v1/grants/turn-99/activate":
			var body struct {
				ActorUID  string `json:"actor_uid"`
				ActorName string `json:"actor_name"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			gotActivateUID = body.ActorUID
			gotActivateName = body.ActorName
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/turns/turn-99/stream":
			gotStreamAuth = r.Header.Get("Authorization")
			gotLastEventID = r.Header.Get("Last-Event-ID")
			w.Header().Set("Content-Type", "text/event-stream")
			flusher := w.(http.Flusher)
			fmt.Fprint(w, ": keepalive\n\n")
			fmt.Fprint(w, "id: 1\nevent: thought\ndata: {\"id\":1,\"turn_id\":\"turn-99\",\"type\":\"thought\",\"text\":\"planning\"}\n\n")
			fmt.Fprint(w, "id: 2\nevent: tool_call\ndata: {\"id\":2,\"turn_id\":\"turn-99\",\"type\":\"tool_call\",\"tool_id\":\"tc-1\",\"tool_name\":\"bash\",\"payload\":{\"cmd\":\"ls\"}}\n\n")
			fmt.Fprint(w, "id: 3\nevent: tool_result\ndata: {\"id\":3,\"turn_id\":\"turn-99\",\"type\":\"tool_result\",\"tool_id\":\"tc-1\",\"tool_name\":\"bash\",\"payload\":{\"status\":\"completed\",\"output\":\"ok\"}}\n\n")
			fmt.Fprint(w, "id: 4\nevent: text\ndata: {\"id\":4,\"turn_id\":\"turn-99\",\"type\":\"text\",\"text\":\"all done\"}\n\n")
			fmt.Fprint(w, "id: 5\nevent: usage\ndata: {\"id\":5,\"turn_id\":\"turn-99\",\"type\":\"usage\",\"payload\":{\"input_tokens\":50,\"output_tokens\":20,\"cached_tokens\":40}}\n\n")
			fmt.Fprint(w, "id: 6\nevent: done\ndata: {\"id\":6,\"turn_id\":\"turn-99\",\"type\":\"done\"}\n\n")
			flusher.Flush()
		case r.Method == http.MethodPost && r.URL.Path == "/internal/v1/grants/turn-99/revoke":
			var body struct {
				Reason string `json:"reason"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			revokedReason = body.Reason
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client, err := NewHTTPArtifactsClient(srv.URL, tokenPath)
	if err != nil {
		t.Fatal(err)
	}

	receipt, err := client.ReserveGrant(context.Background(), ReserveGrantRequest{
		TurnID:        "turn-99",
		WorkflowID:    "ate-1",
		Atespace:      "t3-operator",
		PoolNamespace: "t3-operator",
		PoolName:      "t3-operator",
		ActorName:     "session-ate-1",
		Generation:    1,
		Role:          "t3-operator",
	})
	if err != nil {
		t.Fatalf("ReserveGrant failed: %v", err)
	}
	if receipt.TurnID != "turn-99" || gotReserveAuth != "Bearer sa-jwt-token" {
		t.Fatalf("unexpected receipt=%+v auth=%q", receipt, gotReserveAuth)
	}
	if err := client.ActivateGrant(context.Background(), "turn-99", "session-ate-1", "uid-99"); err != nil {
		t.Fatalf("ActivateGrant failed: %v", err)
	}
	if gotActivateUID != "uid-99" || gotActivateName != "session-ate-1" {
		t.Fatalf("unexpected activate payload: uid=%q name=%q", gotActivateUID, gotActivateName)
	}

	var events []protocol.TurnEvent
	if err := client.StreamTurn(context.Background(), "turn-99", 0, func(ev protocol.TurnEvent) error {
		events = append(events, ev)
		return nil
	}); err != nil {
		t.Fatalf("StreamTurn failed: %v", err)
	}
	if gotStreamAuth != "Bearer sa-jwt-token" || gotLastEventID != "" {
		t.Fatalf("unexpected stream auth=%q lastEventID=%q", gotStreamAuth, gotLastEventID)
	}
	if len(events) != 6 {
		t.Fatalf("got %d events, want 6: %+v", len(events), events)
	}
	if events[1].Type != protocol.EventToolCall || events[1].ToolCallID != "tc-1" || events[1].ToolStatus != protocol.ToolStatusInProgress {
		t.Errorf("unexpected tool_call event: %+v", events[1])
	}
	if events[2].Type != protocol.EventToolResult || events[2].ToolStatus != protocol.ToolStatusCompleted {
		t.Errorf("unexpected tool_result event: %+v", events[2])
	}
	if events[3].Type != protocol.EventText || events[3].Text != "all done" {
		t.Errorf("unexpected text event: %+v", events[3])
	}
	if events[4].Type != protocol.EventUsage || events[4].InputTokens != 50 || events[4].CachedTokens != 40 {
		t.Errorf("unexpected usage event: %+v", events[4])
	}
	if events[5].Type != protocol.EventDone || events[5].StopReason != protocol.StopEndTurn {
		t.Errorf("unexpected done event: %+v", events[5])
	}

	if err := client.RevokeGrant(context.Background(), "turn-99", "completed"); err != nil {
		t.Fatalf("RevokeGrant failed: %v", err)
	}
	if revokedReason != "completed" {
		t.Errorf("revokedReason = %q, want completed", revokedReason)
	}
}

// The names match reserveGrantRequest and grantStatusResponse of
// factory-artifacts, which refuses an unknown field.
func TestResumeFieldsOnTheWire(t *testing.T) {
	var reserved map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			_ = json.NewDecoder(r.Body).Decode(&reserved)
			fmt.Fprint(w, `{"turn_id":"turn-2"}`)
			return
		}
		fmt.Fprint(w, `{"grant":{"turn_id":"turn-1","state":"committed"},"committed":true,"outcome":"succeeded",
			"blobs":[{"turn_id":"turn-1","name":"session/cli_state.jsonl.gz","s3_key":"turns/turn-1/session/cli_state.jsonl.gz","sha256":"abc","size_bytes":3,"created_at":"2026-12-29T00:00:00Z"}],
			"commit":{"turn_id":"turn-1","manifest_sha256":"def","manifest_json":{"turn_id":"turn-1","session_id":"cli-1","session_archived":true},"committed_at":"2026-12-29T00:00:00Z"}}`)
	}))
	defer srv.Close()
	client, err := NewHTTPArtifactsClient(srv.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	turn, err := client.GetTurn(t.Context(), "turn-1")
	if err != nil {
		t.Fatal(err)
	}
	cliSessionID, inputs := turn.resumeState()
	if cliSessionID != "cli-1" || len(inputs) != 1 {
		t.Fatalf("resumeState() = %q, %+v", cliSessionID, inputs)
	}
	if _, err := client.ReserveGrant(t.Context(), ReserveGrantRequest{
		TurnID: "turn-2", TurnSeq: 2, InputKeys: inputs,
		Assignment: &TurnAssignmentSpec{SessionID: cliSessionID, Resume: true},
	}); err != nil {
		t.Fatal(err)
	}
	got, _ := json.Marshal(map[string]any{"turn_seq": reserved["turn_seq"], "input_keys": reserved["input_keys"], "assignment": reserved["assignment"]})
	const want = `{"assignment":{"resume":true,"session_id":"cli-1"},"input_keys":[{"name":"session/cli_state.jsonl.gz","s3_key":"turns/turn-1/session/cli_state.jsonl.gz","sha256":"abc"}],"turn_seq":2}`
	if string(got) != want {
		t.Errorf("reserve request = %s, want %s", got, want)
	}
}

func TestArtifactsRefusalKeepsOnlyTheCode(t *testing.T) {
	const internal = `password authentication failed for user "factory_v2_artifacts"`
	for _, tc := range []struct {
		name string
		code int
		body string
		kind error
		want string
	}{
		{"conflict", http.StatusConflict, `{"factory_error":"grant_conflict","detail":` + strconv.Quote(internal) + `}`, ErrConflict, "bridge: conflict: grant_conflict"},
		{"other text", http.StatusConflict, internal, ErrConflict, "bridge: conflict: Conflict"},
		{"unknown grant", http.StatusNotFound, `{"factory_error":"grant_not_found"}`, ErrNotFound, "bridge: not found: grant_not_found"},
		{"wrong request", http.StatusBadRequest, `{"factory_error":"invalid_role"}`, ErrInvalidInput, "bridge: invalid input: invalid_role"},
		{"no access", http.StatusForbidden, internal, ErrAgentNotAllowed, "bridge: agent not in authorized registry: artifacts auth rejected (403)"},
		{"outage", http.StatusInternalServerError, internal, ErrUnavailable, "upstream agent runtime unavailable"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, tc.body, tc.code)
		}))
		client, err := NewHTTPArtifactsClient(srv.URL, "")
		if err != nil {
			t.Fatal(err)
		}
		_, err = client.ReserveGrant(t.Context(), ReserveGrantRequest{TurnID: "turn-1"})
		srv.Close()
		if !errors.Is(err, tc.kind) || sanitizeClientError(err) != tc.want {
			t.Errorf("%s: the caller sees %q, want %q", tc.name, sanitizeClientError(err), tc.want)
		}
	}
}
