package syncer

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"nhooyr.io/websocket"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/acp"
	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

type stubBridge struct {
	acp.BridgeClient
	threads []protocol.ThreadSummary
	actors  []protocol.ActorSummary
}

func (b *stubBridge) ListThreads(context.Context, string) (*protocol.ThreadsResponse, error) {
	return &protocol.ThreadsResponse{Threads: b.threads}, nil
}

func (b *stubBridge) ListActors(context.Context, string) (*protocol.ActorsResponse, error) {
	return &protocol.ActorsResponse{Actors: b.actors}, nil
}

type recordingImporter struct {
	calls []ImportSessionInput
}

func (r *recordingImporter) ImportSession(_ context.Context, input ImportSessionInput) (*ImportSessionResult, error) {
	r.calls = append(r.calls, input)
	return &ImportSessionResult{ThreadID: "thr-" + input.SessionID, Imported: true}, nil
}

func TestSyncOnceSelectionAndDedup(t *testing.T) {
	bridge := &stubBridge{
		threads: []protocol.ThreadSummary{
			{
				SessionID: "ksess-own-1",
				Name:      "Explorer check",
				ActorName: "session-own-1",
				CreatedAt: time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC),
			},
		},
		actors: []protocol.ActorSummary{
			{
				ActorInfo: protocol.ActorInfo{Atespace: "discord-explorer", Name: "session-own-1", State: "SUSPENDED"},
				SessionID: "ksess-own-1", OwnedByBridge: true,
			},
			{
				ActorInfo: protocol.ActorInfo{Atespace: "factory-r-homelab", Name: "session-01a259ff-1111-7000-8000-000000000001", State: "RUNNING"},
			},
			{
				ActorInfo: protocol.ActorInfo{Atespace: "factory-r-homelab", Name: "session-01a238bc-1111-7000-8000-000000000002", State: "CRASHED"},
			},
			{
				ActorInfo: protocol.ActorInfo{Atespace: "factory-r-homelab", Name: "session-01a25001-1111-7000-8000-000000000003", State: "SUSPENDED"},
			},
			{
				ActorInfo: protocol.ActorInfo{Atespace: "factory-r-homelab", Name: "session-01a25002-1111-7000-8000-000000000004", State: "SUSPENDED"},
			},
		},
	}

	imp := &recordingImporter{}
	s, err := New(Config{
		Bridge:            bridge,
		Importer:          imp,
		ProjectID:         "proj-factory",
		InstanceID:        "acpRegistry_ate",
		IncludeOwnThreads: true,
		IncludeCrashed:    true,
		IncludeSuspended:  1,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	stats, err := s.SyncOnce(context.Background())
	if err != nil {
		t.Fatalf("SyncOnce: %v", err)
	}
	if stats.Imported != 4 || stats.Errors != 0 {
		t.Fatalf("unexpected first pass stats: %+v", stats)
	}
	wantIDs := []string{
		"ksess-own-1",
		"actor:factory-r-homelab/session-01a259ff-1111-7000-8000-000000000001",
		"actor:factory-r-homelab/session-01a238bc-1111-7000-8000-000000000002",
		// Newest suspended actor (01a25002 > 01a25001) wins the IncludeSuspended=1 slot.
		"actor:factory-r-homelab/session-01a25002-1111-7000-8000-000000000004",
	}
	if len(imp.calls) != len(wantIDs) {
		t.Fatalf("got %d calls, want %d: %+v", len(imp.calls), len(wantIDs), imp.calls)
	}
	for i, want := range wantIDs {
		if imp.calls[i].SessionID != want {
			t.Errorf("call[%d].SessionID = %q, want %q", i, imp.calls[i].SessionID, want)
		}
	}

	// Second pass skips all already-imported sessions without redundant RPCs.
	stats2, err := s.SyncOnce(context.Background())
	if err != nil {
		t.Fatalf("second SyncOnce: %v", err)
	}
	if stats2.Skipped != 4 || stats2.Imported != 0 || len(imp.calls) != 4 {
		t.Fatalf("unexpected second pass stats=%+v calls=%d", stats2, len(imp.calls))
	}
}

func TestT3RPCClientImportSessionRoundTrip(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/auth/websocket-ticket/rpc", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ticket":"ticket-123"}`))
	})
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("wsTicket") != "ticket-123" {
			http.Error(w, "missing ticket", http.StatusUnauthorized)
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")

		_, data, err := conn.Read(r.Context())
		if err != nil {
			return
		}
		var req struct {
			Tag     string             `json:"tag"`
			ID      string             `json:"id"`
			Payload ImportSessionInput `json:"payload"`
		}
		if err := json.Unmarshal(data, &req); err != nil {
			return
		}
		resp := map[string]any{
			"_tag":      "Exit",
			"requestId": req.ID,
			"exit": map[string]any{
				"_tag": "Success",
				"value": ImportSessionResult{
					ThreadID: "thr-imported-1",
					Imported: true,
				},
			},
		}
		out, _ := json.Marshal(resp)
		_ = conn.Write(r.Context(), websocket.MessageText, out)
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	client, err := NewT3RPCClient(T3ClientConfig{
		Origin:   srv.URL,
		TokenCmd: "printf 'test-token'",
	})
	if err != nil {
		t.Fatalf("NewT3RPCClient: %v", err)
	}

	res, err := client.ImportSession(context.Background(), ImportSessionInput{
		InstanceID: "acpRegistry_ate",
		ProjectID:  "proj-1",
		SessionID:  "actor:factory-r-homelab/session-1",
		Title:      "🔴 factory-r-homelab · session-1 (CRASHED)",
	})
	if err != nil {
		t.Fatalf("ImportSession: %v", err)
	}
	if !res.Imported || res.ThreadID != "thr-imported-1" {
		t.Fatalf("unexpected ImportSessionResult: %+v", res)
	}
}
