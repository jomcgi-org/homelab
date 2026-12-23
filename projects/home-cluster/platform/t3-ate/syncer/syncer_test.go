package syncer

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"nhooyr.io/websocket"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/acp"
	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

type stubBridge struct {
	acp.BridgeClient
	threads []protocol.ThreadSummary
	actors  []protocol.ActorSummary
	readErr map[string]error // by atespace
	reads   []string

	threadErr, actorErr error             // of the lists
	listErrs            map[string]string // by atespace, in the list of actors
}

func (b *stubBridge) ListThreads(context.Context, string) (*protocol.ThreadsResponse, error) {
	if b.threadErr != nil {
		return nil, b.threadErr
	}
	return &protocol.ThreadsResponse{Threads: b.threads}, nil
}

func (b *stubBridge) ListActors(context.Context, string) (*protocol.ActorsResponse, error) {
	if b.actorErr != nil {
		return nil, b.actorErr
	}
	return &protocol.ActorsResponse{Actors: b.actors, AtespaceErrors: b.listErrs}, nil
}

func (b *stubBridge) GetActor(_ context.Context, atespace, name string) (*protocol.ActorDetailResponse, error) {
	b.reads = append(b.reads, atespace+"/"+name)
	if err := b.readErr[atespace]; err != nil {
		return nil, err
	}
	return nil, &acp.BridgeError{StatusCode: http.StatusNotFound, Code: "not_found"}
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
			{
				ActorInfo: protocol.ActorInfo{Atespace: "factory-r-homelab", Name: "session-01a25003-1111-7000-8000-000000000005", State: "DELETING"},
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

type fakeThreadManager struct {
	threads     map[string]*ThreadShell
	listErr     error
	importCalls []ImportSessionInput
	renames     map[string]string
	settleCalls []settleCall
	instanceID  string
	projectID   string
}

type settleCall struct {
	threadID string
	settled  bool
}

func newFakeThreadManager(projectID, instanceID string) *fakeThreadManager {
	return &fakeThreadManager{
		threads:    make(map[string]*ThreadShell),
		renames:    make(map[string]string),
		instanceID: instanceID,
		projectID:  projectID,
	}
}

func fakeImportedThreadID(instanceID, sessionID string) string {
	// Match T3 Code's url.PathEscape encoding of actor:<atespace>/<name>.
	escaped := ""
	for i := 0; i < len(sessionID); i++ {
		switch sessionID[i] {
		case ':':
			escaped += "%3A"
		case '/':
			escaped += "%2F"
		default:
			escaped += string(sessionID[i])
		}
	}
	return "thread:provider:acpRegistry:provider-instance:" + instanceID + ":native-thread:" + escaped
}

func (f *fakeThreadManager) ImportSession(_ context.Context, input ImportSessionInput) (*ImportSessionResult, error) {
	f.importCalls = append(f.importCalls, input)
	tid := fakeImportedThreadID(input.InstanceID, input.SessionID)
	if _, exists := f.threads[tid]; exists {
		return &ImportSessionResult{ThreadID: tid, Imported: false}, nil
	}
	f.threads[tid] = &ThreadShell{
		ID:        tid,
		ProjectID: input.ProjectID,
		Title:     input.Title,
	}
	return &ImportSessionResult{ThreadID: tid, Imported: true}, nil
}

func (f *fakeThreadManager) ListProjectThreads(_ context.Context, projectID string) ([]ThreadShell, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	var out []ThreadShell
	for _, th := range f.threads {
		if th.ProjectID == projectID && th.ArchivedAt == nil {
			cp := *th
			cp.HistoryOrigin = "v1_import"
			out = append(out, cp)
		}
	}
	return out, nil
}

func (f *fakeThreadManager) RenameThread(_ context.Context, threadID, title string) error {
	f.renames[threadID] = title
	if th, ok := f.threads[threadID]; ok {
		th.Title = title
	}
	return nil
}

func (f *fakeThreadManager) SetThreadSettled(_ context.Context, threadID string, settled bool) error {
	f.settleCalls = append(f.settleCalls, settleCall{threadID: threadID, settled: settled})
	if th, ok := f.threads[threadID]; ok {
		v := "active"
		if settled {
			v = "settled"
		}
		th.SettledOverride = &v
	}
	return nil
}

func strPtr(s string) *string { return &s }

func TestReconcileTitlesAndSettledRespectingManualOverrides(t *testing.T) {
	const (
		projectID  = "proj-factory"
		instanceID = "acpRegistry_ate"
	)

	mgr := newFakeThreadManager(projectID, instanceID)
	tidRunningToSusp := fakeImportedThreadID(instanceID, "actor:factory-r-homelab/session-01a25a01-1111-7000-8000-000000000001")
	tidSuspToRunning := fakeImportedThreadID(instanceID, "actor:factory-r-homelab/session-01a25a02-1111-7000-8000-000000000002")
	tidDisappeared := fakeImportedThreadID(instanceID, "actor:factory-r-homelab/session-01a25a03-1111-7000-8000-000000000003")
	tidManualRename := fakeImportedThreadID(instanceID, "actor:factory-r-homelab/session-01a25a04-1111-7000-8000-000000000004")
	tidManualSettledCrash := fakeImportedThreadID(instanceID, "actor:factory-r-homelab/session-01a25a05-1111-7000-8000-000000000005")
	tidManualUnsettledSusp := fakeImportedThreadID(instanceID, "actor:factory-r-homelab/session-01a25a06-1111-7000-8000-000000000006")
	tidUntouchedSusp := fakeImportedThreadID(instanceID, "actor:factory-r-homelab/session-01a25a07-1111-7000-8000-000000000007")

	mgr.threads[tidRunningToSusp] = &ThreadShell{ID: tidRunningToSusp, ProjectID: projectID, Title: "🟢 factory-r-homelab · session-01a25a01 (RUNNING)"}
	mgr.threads[tidSuspToRunning] = &ThreadShell{ID: tidSuspToRunning, ProjectID: projectID, Title: "⏸ factory-r-homelab · session-01a25a02 (SUSPENDED)", SettledOverride: strPtr("settled")}
	mgr.threads[tidDisappeared] = &ThreadShell{ID: tidDisappeared, ProjectID: projectID, Title: "🟢 factory-r-homelab · session-01a25a03 (RUNNING)"}
	mgr.threads[tidManualRename] = &ThreadShell{ID: tidManualRename, ProjectID: projectID, Title: "investigating cgroup bug"}
	mgr.threads[tidManualSettledCrash] = &ThreadShell{ID: tidManualSettledCrash, ProjectID: projectID, Title: "🔴 factory-r-homelab · session-01a25a05 (CRASHED)", SettledOverride: strPtr("settled")}
	mgr.threads[tidManualUnsettledSusp] = &ThreadShell{ID: tidManualUnsettledSusp, ProjectID: projectID, Title: "⏸ factory-r-homelab · session-01a25a06 (SUSPENDED)", SettledOverride: strPtr("active")}
	mgr.threads[tidUntouchedSusp] = &ThreadShell{ID: tidUntouchedSusp, ProjectID: projectID, Title: "⏸ factory-r-homelab · session-01a25a07 (SUSPENDED)", SettledOverride: nil}

	bridge := &stubBridge{
		actors: []protocol.ActorSummary{
			{ActorInfo: protocol.ActorInfo{Atespace: "factory-r-homelab", Name: "session-01a25a01-1111-7000-8000-000000000001", State: "SUSPENDED"}},
			{ActorInfo: protocol.ActorInfo{Atespace: "factory-r-homelab", Name: "session-01a25a02-1111-7000-8000-000000000002", State: "RUNNING"}},
			// 01a25a03 disappeared -> DELETED
			{ActorInfo: protocol.ActorInfo{Atespace: "factory-r-homelab", Name: "session-01a25a04-1111-7000-8000-000000000004", State: "SUSPENDED"}},
			{ActorInfo: protocol.ActorInfo{Atespace: "factory-r-homelab", Name: "session-01a25a05-1111-7000-8000-000000000005", State: "CRASHED"}},
			{ActorInfo: protocol.ActorInfo{Atespace: "factory-r-homelab", Name: "session-01a25a06-1111-7000-8000-000000000006", State: "SUSPENDED"}},
			{ActorInfo: protocol.ActorInfo{Atespace: "factory-r-homelab", Name: "session-01a25a07-1111-7000-8000-000000000007", State: "SUSPENDED"}},
			// Brand new suspended actor -> should be imported AND immediately settled.
			{ActorInfo: protocol.ActorInfo{Atespace: "factory-r-homelab", Name: "session-01a25a99-1111-7000-8000-000000000099", State: "SUSPENDED"}},
		},
	}

	s, err := New(Config{
		Bridge:           bridge,
		Importer:         mgr,
		ProjectID:        projectID,
		InstanceID:       instanceID,
		IncludeCrashed:   true,
		IncludeSuspended: 10,
		SyncTitles:       true,
		SyncSettled:      true,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	stats, err := s.SyncOnce(context.Background())
	if err != nil {
		t.Fatalf("SyncOnce: %v", err)
	}
	if stats.Errors != 0 {
		t.Fatalf("unexpected errors: %+v", stats)
	}

	// 1. RUNNING -> SUSPENDED: renamed and settled.
	if got := mgr.threads[tidRunningToSusp].Title; got != "⏸ factory-r-homelab · session-01a25a01 (SUSPENDED)" {
		t.Errorf("running->suspended title = %q", got)
	}
	if got := mgr.threads[tidRunningToSusp].SettledOverride; got == nil || *got != "settled" {
		t.Errorf("running->suspended expected settled, got %v", got)
	}

	// 2. SUSPENDED -> RUNNING: renamed and unsettled.
	if got := mgr.threads[tidSuspToRunning].Title; got != "🟢 factory-r-homelab · session-01a25a02 (RUNNING)" {
		t.Errorf("suspended->running title = %q", got)
	}
	if got := mgr.threads[tidSuspToRunning].SettledOverride; got == nil || *got != "active" {
		t.Errorf("suspended->running expected active, got %v", got)
	}

	// 3. Disappeared actor -> DELETED and settled.
	if got := mgr.threads[tidDisappeared].Title; got != "⚫ factory-r-homelab · session-01a25a03 (DELETED)" {
		t.Errorf("disappeared title = %q", got)
	}
	if got := mgr.threads[tidDisappeared].SettledOverride; got == nil || *got != "settled" {
		t.Errorf("disappeared expected settled, got %v", got)
	}

	// 4. Manual rename must NEVER be overwritten.
	if got := mgr.threads[tidManualRename].Title; got != "investigating cgroup bug" {
		t.Errorf("manual rename clobbered: got %q", got)
	}

	// 5. Manually settled CRASHED thread stays settled (no state transition).
	if got := mgr.threads[tidManualSettledCrash].SettledOverride; got == nil || *got != "settled" {
		t.Errorf("manual settled CRASHED thread was unsettled: %v", got)
	}

	// 6. Manually unsettled SUSPENDED thread stays active (no state transition).
	if got := mgr.threads[tidManualUnsettledSusp].SettledOverride; got == nil || *got != "active" {
		t.Errorf("manual unsettled SUSPENDED thread was re-settled: %v", got)
	}

	// 7. Untouched SUSPENDED thread (settledOverride == nil) gets settled.
	if got := mgr.threads[tidUntouchedSusp].SettledOverride; got == nil || *got != "settled" {
		t.Errorf("untouched SUSPENDED thread expected settled, got %v", got)
	}

	// 8. Brand-new imported SUSPENDED thread is settled immediately.
	tidNewSusp := fakeImportedThreadID(instanceID, "actor:factory-r-homelab/session-01a25a99-1111-7000-8000-000000000099")
	if th, ok := mgr.threads[tidNewSusp]; !ok || th.SettledOverride == nil || *th.SettledOverride != "settled" {
		t.Errorf("newly imported SUSPENDED thread expected settled, got %+v", th)
	}

	// 9. Second pass with no changes produces zero renames and zero settle calls.
	prevRenames := len(mgr.renames)
	prevSettles := len(mgr.settleCalls)
	stats2, err := s.SyncOnce(context.Background())
	if err != nil {
		t.Fatalf("second SyncOnce: %v", err)
	}
	if stats2.Renamed != 0 || stats2.SettledChanged != 0 || len(mgr.renames) != prevRenames || len(mgr.settleCalls) != prevSettles {
		t.Fatalf("expected steady-state pass with zero mutations, got stats=%+v", stats2)
	}
}

func TestT3RPCClientThreadManagementRoundTrip(t *testing.T) {
	var seenCommands []map[string]any
	mux := http.NewServeMux()
	mux.HandleFunc("/api/auth/websocket-ticket/rpc", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ticket":"ticket-xyz"}`))
	})
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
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
			Tag     string         `json:"tag"`
			ID      string         `json:"id"`
			Payload map[string]any `json:"payload"`
		}
		if err := json.Unmarshal(data, &req); err != nil {
			return
		}
		switch req.Tag {
		case "orchestration.subscribeShell":
			chunk := map[string]any{
				"_tag":      "Chunk",
				"requestId": req.ID,
				"values": []any{
					map[string]any{
						"kind": "snapshot",
						"snapshot": map[string]any{
							"threads": []ThreadShell{
								{ID: "thr-1", ProjectID: "proj-1", Title: "🟢 factory-r-homelab · session-1 (RUNNING)"},
								{ID: "thr-other", ProjectID: "proj-2", Title: "other project"},
								{ID: "thr-archived", ProjectID: "proj-1", Title: "archived", ArchivedAt: strPtr("2026-12-09T00:00:00Z")},
							},
						},
					},
				},
			}
			out, _ := json.Marshal(chunk)
			_ = conn.Write(r.Context(), websocket.MessageText, out)
		case "orchestration.dispatchCommand":
			seenCommands = append(seenCommands, req.Payload)
			resp := map[string]any{
				"_tag":      "Exit",
				"requestId": req.ID,
				"exit": map[string]any{
					"_tag":  "Success",
					"value": map[string]any{"sequence": 42},
				},
			}
			out, _ := json.Marshal(resp)
			_ = conn.Write(r.Context(), websocket.MessageText, out)
		}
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

	threads, err := client.ListProjectThreads(context.Background(), "proj-1")
	if err != nil {
		t.Fatalf("ListProjectThreads: %v", err)
	}
	if len(threads) != 1 || threads[0].ID != "thr-1" {
		t.Fatalf("expected only non-archived proj-1 thread, got %+v", threads)
	}

	if err := client.RenameThread(context.Background(), "thr-1", "⏸ factory-r-homelab · session-1 (SUSPENDED)"); err != nil {
		t.Fatalf("RenameThread: %v", err)
	}
	if err := client.SetThreadSettled(context.Background(), "thr-1", true); err != nil {
		t.Fatalf("SetThreadSettled(true): %v", err)
	}
	if err := client.SetThreadSettled(context.Background(), "thr-1", false); err != nil {
		t.Fatalf("SetThreadSettled(false): %v", err)
	}

	if len(seenCommands) != 3 {
		t.Fatalf("expected 3 dispatch commands, got %d", len(seenCommands))
	}
	if seenCommands[0]["type"] != "thread.metadata.update" ||
		seenCommands[1]["type"] != "thread.settle" ||
		seenCommands[2]["type"] != "thread.unsettle" ||
		seenCommands[2]["reason"] != "user" {
		t.Fatalf("unexpected commands dispatched: %+v", seenCommands)
	}
}

func TestSyncerSessionNameUpgradeAndPreservationOnDelete(t *testing.T) {
	const (
		projectID  = "proj-factory"
		instanceID = "acpRegistry_ate"
	)

	mgr := newFakeThreadManager(projectID, instanceID)
	actorID := "actor:factory-r-homelab/session-01a25b01-1111-7000-8000-000000000001"
	tid := fakeImportedThreadID(instanceID, actorID)
	mgr.threads[tid] = &ThreadShell{
		ID:        tid,
		ProjectID: projectID,
		Title:     "🟢 factory-r-homelab · session-01a25b01 (RUNNING)",
	}

	bridge := &stubBridge{
		actors: []protocol.ActorSummary{
			{
				ActorInfo: protocol.ActorInfo{
					Atespace: "factory-r-homelab",
					Name:     "session-01a25b01-1111-7000-8000-000000000001",
					State:    "RUNNING",
				},
				SessionName: "PR #99: migrate ingress",
			},
		},
	}

	s, err := New(Config{
		Bridge:           bridge,
		Importer:         mgr,
		ProjectID:        projectID,
		InstanceID:       instanceID,
		IncludeCrashed:   true,
		IncludeSuspended: 10,
		SyncTitles:       true,
		SyncSettled:      true,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	// Pass 1: upgrades UUID title to human-readable SessionName.
	if _, err := s.SyncOnce(context.Background()); err != nil {
		t.Fatalf("SyncOnce pass 1: %v", err)
	}
	wantUpgraded := "🟢 factory-r-homelab · PR #99: migrate ingress (RUNNING)"
	if got := mgr.threads[tid].Title; got != wantUpgraded {
		t.Fatalf("pass 1 title = %q, want %q", got, wantUpgraded)
	}

	// Pass 2: actor disappears -> keeps human-readable SessionName in DELETED title and settles.
	bridge.actors = nil
	if _, err := s.SyncOnce(context.Background()); err != nil {
		t.Fatalf("SyncOnce pass 2: %v", err)
	}
	wantDeleted := "⚫ factory-r-homelab · PR #99: migrate ingress (DELETED)"
	if got := mgr.threads[tid].Title; got != wantDeleted {
		t.Fatalf("pass 2 title = %q, want %q", got, wantDeleted)
	}
	if got := mgr.threads[tid].SettledOverride; got == nil || *got != "settled" {
		t.Fatalf("pass 2 expected settled, got %v", got)
	}
}

type conflictingThreadManager struct {
	mu sync.Mutex
	*fakeThreadManager
	attempts int
}

func (m *conflictingThreadManager) SetThreadSettled(ctx context.Context, id string, settled bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.attempts++
	if m.attempts == 1 {
		return errors.New("thread was updated concurrently")
	}
	return m.fakeThreadManager.SetThreadSettled(ctx, id, settled)
}

func TestRunRetriesConflictingSettlement(t *testing.T) {
	for _, tc := range []struct {
		name            string
		interval, delay time.Duration
	}{
		{"configured", 3 * time.Second, 3 * time.Second},
		{"zero uses default", 0, 15 * time.Second},
		{"negative uses default", -time.Second, 15 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				mgr := &conflictingThreadManager{fakeThreadManager: newFakeThreadManager("project", "instance")}
				id := fakeImportedThreadID("instance", "actor:space/session")
				thread := &ThreadShell{ID: id, ProjectID: "project", Title: "My title", SettledOverride: strPtr("active")}
				mgr.threads[id] = thread
				s, err := New(Config{Bridge: &stubBridge{}, Importer: mgr, ProjectID: "project", InstanceID: "instance", SyncTitles: true, SyncSettled: true})
				if err != nil {
					t.Fatal(err)
				}
				// The previously running actor disappeared. Its manual title cannot
				// tell reconciliation whether the state transition was applied.
				s.state.set("actor:space/session", record{State: "RUNNING"})
				check := func(when string, attempts int, override string) {
					synctest.Wait()
					mgr.mu.Lock()
					defer mgr.mu.Unlock()
					if mgr.attempts != attempts || *thread.SettledOverride != override || thread.Title != "My title" {
						t.Fatalf("%s: attempts=%d override=%s title=%q", when, mgr.attempts, *thread.SettledOverride, thread.Title)
					}
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := make(chan error, 1)
				go func() { done <- s.Run(ctx, tc.interval) }()
				synctest.Wait()
				time.Sleep(tc.delay - time.Nanosecond)
				check("before retry", 1, "active")
				time.Sleep(time.Nanosecond)
				check("after retry", 2, "settled")
				cancel()
				if err := <-done; err != context.Canceled {
					t.Fatalf("Run returned %v, want context.Canceled", err)
				}
			})
		})
	}
}
