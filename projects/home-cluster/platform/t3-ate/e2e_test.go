package t3ate_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/encoding/protowire"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/acp"
	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/ate"
	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/bridge"
	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

type e2eFakeTemporal struct {
	mu      sync.Mutex
	steers  []protocol.WorkflowSteerRequest
	decides []protocol.WorkflowDecideRequest
}

func (f *e2eFakeTemporal) FactoryGroups(context.Context) (map[string]protocol.WorkGroup, error) {
	return map[string]protocol.WorkGroup{}, nil
}

func (f *e2eFakeTemporal) DescribeWorkflow(_ context.Context, workflowID, runID string) (*protocol.WorkflowStatusResponse, error) {
	return &protocol.WorkflowStatusResponse{
		WorkflowID:   workflowID,
		RunID:        "run-e2e-1",
		Namespace:    "factory",
		WorkflowType: "WorkItemWorkflow",
		Status:       "RUNNING",
		TaskQueue:    "author-runner",
	}, nil
}

func (f *e2eFakeTemporal) SteerWorkflow(_ context.Context, req protocol.WorkflowSteerRequest) (*protocol.WorkflowUpdateResponse, error) {
	f.mu.Lock()
	f.steers = append(f.steers, req)
	f.mu.Unlock()
	return &protocol.WorkflowUpdateResponse{
		WorkflowID:     req.WorkflowID,
		Accepted:       true,
		IdempotencyKey: req.IdempotencyKey,
		Action:         req.Action,
	}, nil
}

func (f *e2eFakeTemporal) DecideWorkflow(_ context.Context, req protocol.WorkflowDecideRequest) (*protocol.WorkflowUpdateResponse, error) {
	f.mu.Lock()
	f.decides = append(f.decides, req)
	f.mu.Unlock()
	return &protocol.WorkflowUpdateResponse{
		WorkflowID:     req.WorkflowID,
		Accepted:       true,
		IdempotencyKey: req.IdempotencyKey,
		Action:         req.Decision,
	}, nil
}

type (
	rawBytes []byte
	rawCodec struct{}
)

func (rawCodec) Marshal(v any) ([]byte, error) { return []byte(*v.(*rawBytes)), nil }
func (rawCodec) Unmarshal(d []byte, v any) error {
	*v.(*rawBytes) = append([]byte(nil), d...)
	return nil
}
func (rawCodec) Name() string { return "proto" }

func startFakeAteGRPC(t *testing.T) *ate.Client {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer(
		grpc.ForceServerCodec(rawCodec{}),
		grpc.UnknownServiceHandler(func(_ any, stream grpc.ServerStream) error {
			method, _ := grpc.MethodFromServerStream(stream)
			var req rawBytes
			if err := stream.RecvMsg(&req); err != nil {
				return err
			}
			var meta []byte
			meta = protowire.AppendTag(meta, 1, protowire.BytesType)
			meta = protowire.AppendString(meta, "t3-operator")
			meta = protowire.AppendTag(meta, 2, protowire.BytesType)
			meta = protowire.AppendString(meta, "session-e2e")
			meta = protowire.AppendTag(meta, 3, protowire.BytesType)
			meta = protowire.AppendString(meta, "uid-e2e-1")

			var st []byte
			st = protowire.AppendTag(st, 1, protowire.VarintType)
			st = protowire.AppendVarint(st, 2) // RUNNING

			var actor []byte
			actor = protowire.AppendTag(actor, 1, protowire.BytesType)
			actor = protowire.AppendBytes(actor, meta)
			actor = protowire.AppendTag(actor, 5, protowire.BytesType)
			actor = protowire.AppendBytes(actor, st)

			switch {
			case strings.HasSuffix(method, "/CreateActor"), strings.HasSuffix(method, "/GetActor"):
				resp := rawBytes(actor)
				return stream.SendMsg(&resp)
			case strings.HasSuffix(method, "/ResumeActor"), strings.HasSuffix(method, "/SuspendActor"), strings.HasSuffix(method, "/RevertActor"):
				var wrapped []byte
				wrapped = protowire.AppendTag(wrapped, 1, protowire.BytesType)
				wrapped = protowire.AppendBytes(wrapped, actor)
				resp := rawBytes(wrapped)
				return stream.SendMsg(&resp)
			case strings.HasSuffix(method, "/GetActorEgressPolicy"):
				var ep []byte
				ep = protowire.AppendTag(ep, 2, protowire.BytesType)
				ep = protowire.AppendString(ep, "default")
				resp := rawBytes(ep)
				return stream.SendMsg(&resp)
			default:
				resp := rawBytes(nil)
				return stream.SendMsg(&resp)
			}
		}),
	)
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(srv.Stop)

	conn, err := grpc.NewClient(ln.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return ate.NewClient(conn)
}

func startFakeArtifactsSSE(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/internal/v1/grants/reserve":
			var req bridge.ReserveGrantRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(bridge.GrantReceipt{
				TurnID:    req.TurnID,
				Atespace:  req.Atespace,
				ActorName: req.ActorName,
				Status:    "reserved",
			})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/activate"):
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/turns/") && strings.HasSuffix(r.URL.Path, "/stream"):
			turnID := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/turns/"), "/stream")
			w.Header().Set("Content-Type", "text/event-stream")
			flusher := w.(http.Flusher)
			fmt.Fprintf(w, "id: 1\nevent: text\ndata: {\"id\":1,\"turn_id\":%q,\"type\":\"text\",\"text\":\"Hello from t3-ate v2 direct-ATE!\"}\n\n", turnID)
			fmt.Fprintf(w, "id: 2\nevent: done\ndata: {\"id\":2,\"turn_id\":%q,\"type\":\"done\"}\n\n", turnID)
			flusher.Flush()
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/revoke"):
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

type e2eRPCClient struct {
	t      *testing.T
	enc    *json.Encoder
	reader *bufio.Reader
	nextID int
	// serve answers a request of the server. A notification has no reply.
	serve func(method string, params json.RawMessage) (result any)
}

func (c *e2eRPCClient) call(method string, params any) (json.RawMessage, []json.RawMessage) {
	c.t.Helper()
	c.nextID++
	id := c.nextID
	req := map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}
	if err := c.enc.Encode(req); err != nil {
		c.t.Fatalf("encode %s: %v", method, err)
	}
	var notes []json.RawMessage
	for {
		line, err := c.reader.ReadBytes('\n')
		if err != nil {
			c.t.Fatalf("read response for %s: %v", method, err)
		}
		var msg struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
			Result json.RawMessage `json:"result"`
			Error  *acp.RPCError   `json:"error"`
		}
		if err := json.Unmarshal(line, &msg); err != nil {
			c.t.Fatalf("unmarshal %s frame: %v", method, err)
		}
		if c.serve != nil && strings.HasPrefix(msg.Method, "mcp/") {
			result := c.serve(msg.Method, msg.Params)
			if msg.ID == nil {
				continue
			}
			if err := c.enc.Encode(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": result}); err != nil {
				c.t.Fatalf("answer %s: %v", msg.Method, err)
			}
			continue
		}
		if msg.ID == nil {
			notes = append(notes, append(json.RawMessage(nil), line...))
			continue
		}
		if string(msg.ID) != strconv.Itoa(id) {
			c.t.Fatalf("%s got a frame with ID %s: %s", method, msg.ID, line)
		}
		if msg.Error != nil {
			c.t.Fatalf("RPC %s failed: %+v", method, msg.Error)
		}
		return msg.Result, notes
	}
}

// startE2E runs the bridge on a Unix socket and the ACP server on pipes.
func startE2E(t *testing.T, artSrv *httptest.Server, tempCtl *e2eFakeTemporal) *e2eRPCClient {
	t.Helper()
	artClient, err := bridge.NewHTTPArtifactsClient(artSrv.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	ateCtl := startFakeAteGRPC(t)

	cfg := bridge.Config{
		DefaultAgentID:    "t3-operator/t3-operator",
		TemporalNamespace: "factory",
		Agents: []protocol.AgentDescriptor{
			{
				ID:            "t3-operator/t3-operator",
				Namespace:     "t3-operator",
				Name:          "t3-operator",
				Atespace:      "t3-operator",
				Pool:          "t3-operator",
				ActorTemplate: "t3-operator",
				PoolClass:     protocol.PoolClassSystrap,
				DisplayName:   "T3 Operator (Systrap)",
				Harness:       "claude",
				Model:         "test-model",
			},
		},
	}

	svc, err := bridge.NewService(cfg, bridge.NewMemoryThreadStore(), &bridge.DirectATETurnRunner{
		Artifacts:      artClient,
		Ate:            ateCtl,
		ArtifactsURL:   artSrv.URL,
		T3MCPAtespaces: []string{"t3-operator"},
	}, ateCtl, tempCtl, nil)
	if err != nil {
		t.Fatal(err)
	}

	sockDir, err := os.MkdirTemp("/tmp", "t3-ate-e2e-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "bridge.sock")

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	httpSrv := &http.Server{Handler: bridge.Handler(svc)}
	go func() { _ = httpSrv.Serve(ln) }()
	t.Cleanup(func() { _ = httpSrv.Close() })

	bridgeClient, err := acp.NewHTTPClient(acp.ClientConfig{SocketPath: sockPath})
	if err != nil {
		t.Fatal(err)
	}

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	acpSrv, err := acp.NewServer(acp.ServerConfig{
		Bridge:            bridgeClient,
		In:                inR,
		Out:               outW,
		Version:           "2.0.0-test",
		DisableGitContext: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = acpSrv.Serve(ctx)
	}()
	t.Cleanup(func() {
		_ = inW.Close()
		_ = outR.Close()
		cancel()
		<-served
	})
	return &e2eRPCClient{t: t, enc: json.NewEncoder(inW), reader: bufio.NewReader(outR)}
}

func TestE2EDirectATESSESocketAndTemporalCommands(t *testing.T) {
	tempCtl := &e2eFakeTemporal{}
	rpc := startE2E(t, startFakeArtifactsSSE(t), tempCtl)

	rpc.call("initialize", map[string]any{"protocolVersion": 1})
	rawNew, _ := rpc.call("session/new", map[string]any{"cwd": t.TempDir()})
	var newRes struct {
		SessionID string `json:"sessionId"`
	}
	if err := json.Unmarshal(rawNew, &newRes); err != nil {
		t.Fatal(err)
	}

	// 1. Direct-ATE turn streams SSE from factory-artifacts over Unix socket.
	rawPrompt, notes := rpc.call("session/prompt", map[string]any{
		"sessionId": newRes.SessionID,
		"prompt":    []map[string]any{{"type": "text", "text": "hello v2"}},
	})
	if !strings.Contains(string(rawPrompt), "end_turn") {
		t.Fatalf("expected end_turn result, got %s", rawPrompt)
	}
	joined := ""
	for _, n := range notes {
		joined += string(n)
	}
	if !strings.Contains(joined, "Hello from t3-ate v2 direct-ATE!") {
		t.Fatalf("expected streamed SSE text in ACP updates, got %s", joined)
	}

	// 2. Temporal /ate-workflow attach, /steer, and /decide work end-to-end.
	_, wfNotes := rpc.call("session/prompt", map[string]any{
		"sessionId": newRes.SessionID,
		"prompt":    []map[string]any{{"type": "text", "text": "/ate-workflow wi/homelab/HOME/HOME-1728"}},
	})
	if !strings.Contains(fmt.Sprintf("%s", wfNotes), "WorkItemWorkflow") {
		t.Fatalf("expected WorkItemWorkflow status reply, got %s", wfNotes)
	}

	_, _ = rpc.call("session/prompt", map[string]any{
		"sessionId": newRes.SessionID,
		"prompt":    []map[string]any{{"type": "text", "text": "/steer wi/homelab/HOME/HOME-1728 prioritize tests"}},
	})
	_, _ = rpc.call("session/prompt", map[string]any{
		"sessionId": newRes.SessionID,
		"prompt":    []map[string]any{{"type": "text", "text": "/decide wi/homelab/HOME/HOME-1728 approve ready to land"}},
	})

	tempCtl.mu.Lock()
	defer tempCtl.mu.Unlock()
	if len(tempCtl.steers) != 1 || tempCtl.steers[0].Message != "prioritize tests" {
		t.Fatalf("unexpected steers: %+v", tempCtl.steers)
	}
	if len(tempCtl.decides) != 1 || tempCtl.decides[0].Decision != "approve" {
		t.Fatalf("unexpected decides: %+v", tempCtl.decides)
	}
}

// startFakeArtifactsMCP is factory-artifacts with an actor that makes the calls ("<method> <params>")
// in its turn. The turn ends when each call has a response.
func startFakeArtifactsMCP(t *testing.T, calls map[string]string, assigned *atomic.Bool, responses *sync.Map) *httptest.Server {
	t.Helper()
	arrived := make(chan struct{}, len(calls))
	mux := http.NewServeMux()
	mux.HandleFunc("POST /internal/v1/grants/reserve", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			TurnID     string `json:"turn_id"`
			Atespace   string `json:"atespace"`
			ActorName  string `json:"actor_name"`
			Assignment struct {
				T3MCP bool `json:"t3_mcp"`
			} `json:"assignment"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		assigned.Store(req.Assignment.T3MCP)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(bridge.GrantReceipt{TurnID: req.TurnID, Atespace: req.Atespace, ActorName: req.ActorName, Status: "reserved"})
	})
	mux.HandleFunc("GET /v1/turns/{turn}/stream", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		send := func(id int, event map[string]any) {
			event["id"], event["turn_id"] = id, r.PathValue("turn")
			raw, _ := json.Marshal(event)
			fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", id, event["type"], raw)
			w.(http.Flusher).Flush()
		}
		id := 0
		for callID, call := range calls {
			id++
			method, _, _ := strings.Cut(call, " ")
			payload := fmt.Sprintf(`{"call_id":%q,"method":%q,"params":%s}`, callID, method, strings.TrimPrefix(call, method))
			send(id, map[string]any{"type": "mcp_request", "tool_id": callID, "tool_name": method, "payload": json.RawMessage(payload)})
		}
		for range calls {
			select {
			case <-arrived:
			case <-r.Context().Done():
				return
			}
		}
		send(id+1, map[string]any{"type": "done"})
	})
	mux.HandleFunc("POST /internal/v1/turns/{turn}/mcp/responses/{call}", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		responses.Store(r.PathValue("call"), string(raw))
		fmt.Fprint(w, `{}`)
		arrived <- struct{}{}
	})
	mux.HandleFunc("POST /", func(http.ResponseWriter, *http.Request) {}) // activate and revoke
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// TestE2EActorUsesT3CodeTools carries the MCP calls of an actor from the event stream of
// factory-artifacts to T3 Code on stdio, and the responses back.
func TestE2EActorUsesT3CodeTools(t *testing.T) {
	var assigned atomic.Bool
	var responses sync.Map
	rpc := startE2E(t, startFakeArtifactsMCP(t, map[string]string{
		"list":   `tools/list {}`,
		"call":   `tools/call {"name":"t3_thread_list","arguments":{"limit":1}}`,
		"denied": `tools/call {"name":"tool_call","arguments":{"name":"request_secret","arguments":{}}}`,
	}, &assigned, &responses), &e2eFakeTemporal{})

	var called []string // the tools that T3 Code ran
	rpc.serve = func(method string, params json.RawMessage) any {
		var msg struct {
			ServerID     string `json:"serverId"`
			ConnectionID string `json:"connectionId"`
			Method       string `json:"method"`
			Params       struct {
				Name string `json:"name"`
			} `json:"params"`
		}
		if err := json.Unmarshal(params, &msg); err != nil {
			t.Errorf("%s params: %v", method, err)
		}
		switch {
		case method == "mcp/connect" && msg.ServerID == "t3-code":
			return map[string]any{"connectionId": "conn-1"}
		case msg.ConnectionID != "conn-1":
			t.Errorf("%s has no connection: %s", method, params)
		case msg.Method == "tools/list":
			return map[string]any{"tools": []map[string]any{{"name": "t3_thread_list"}, {"name": "request_secret"}, {"name": "device_open"}}}
		case msg.Method == "tools/call":
			called = append(called, msg.Params.Name)
			return map[string]any{"content": []map[string]any{{"type": "text", "text": "two threads"}}}
		}
		return map[string]any{}
	}

	rawInit, _ := rpc.call("initialize", map[string]any{"protocolVersion": 1})
	if !strings.Contains(string(rawInit), `"mcpCapabilities":{"acp":true}`) {
		t.Fatalf("initialize does not offer MCP over ACP: %s", rawInit)
	}
	rawNew, _ := rpc.call("session/new", map[string]any{
		"cwd":        t.TempDir(),
		"mcpServers": []map[string]any{{"type": "acp", "name": "t3-code", "serverId": "t3-code"}},
	})
	var newRes struct {
		SessionID string `json:"sessionId"`
	}
	if err := json.Unmarshal(rawNew, &newRes); err != nil {
		t.Fatal(err)
	}
	rawPrompt, _ := rpc.call("session/prompt", map[string]any{
		"sessionId": newRes.SessionID,
		"prompt":    []map[string]any{{"type": "text", "text": "list the threads"}},
	})
	if !strings.Contains(string(rawPrompt), "end_turn") {
		t.Fatalf("prompt = %s, want end_turn", rawPrompt)
	}

	if !assigned.Load() {
		t.Error("the assignment has no t3_mcp")
	}
	if !slices.Equal(called, []string{"t3_thread_list"}) {
		t.Errorf("T3 Code ran %q, want only t3_thread_list", called)
	}
	response := func(callID string) string {
		raw, _ := responses.Load(callID)
		s, _ := raw.(string)
		return strings.TrimSpace(s)
	}
	if got := response("list"); got != `{"result":{"tools":[{"name":"t3_thread_list"}]}}` {
		t.Errorf("tools/list = %s", got)
	}
	if got := response("call"); !strings.Contains(got, `"text":"two threads"`) || strings.Contains(got, `"error"`) {
		t.Errorf("tools/call = %s", got)
	}
	if got := response("denied"); !strings.Contains(got, `"isError":true`) || !strings.Contains(got, "request_secret") {
		t.Errorf("denied call = %s", got)
	}
}
