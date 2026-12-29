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
	"strings"
	"sync"
	"testing"
	"time"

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
			ID     *int            `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *acp.RPCError   `json:"error"`
		}
		if err := json.Unmarshal(line, &msg); err != nil {
			c.t.Fatalf("unmarshal %s frame: %v", method, err)
		}
		if msg.ID == nil {
			notes = append(notes, append(json.RawMessage(nil), line...))
			continue
		}
		if msg.Error != nil {
			c.t.Fatalf("RPC %s failed: %+v", method, msg.Error)
		}
		return msg.Result, notes
	}
}

func TestE2EDirectATESSESocketAndTemporalCommands(t *testing.T) {
	artSrv := startFakeArtifactsSSE(t)
	artClient, err := bridge.NewHTTPArtifactsClient(artSrv.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	ateCtl := startFakeAteGRPC(t)
	tempCtl := &e2eFakeTemporal{}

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
		Artifacts:    artClient,
		Ate:          ateCtl,
		ArtifactsURL: artSrv.URL,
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
	t.Cleanup(cancel)
	go func() { _ = acpSrv.Serve(ctx) }()

	rpc := &e2eRPCClient{t: t, enc: json.NewEncoder(inW), reader: bufio.NewReader(outR)}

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

	_ = inW.Close()
	_ = outR.Close()
	time.Sleep(10 * time.Millisecond)
}
