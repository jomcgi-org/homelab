package syncer

import (
	"bytes"
	"context"
	"errors"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/acp"
	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/bridge"
	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

func TestStateFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "instance", "project.json")
	f, err := openState(path, io.Discard)
	if err != nil {
		t.Fatalf("a missing file is an empty record: %v", err)
	}
	save := func() {
		t.Helper()
		if err := f.save(); err != nil {
			t.Fatal(err)
		}
	}
	restart := func(want map[string]record) {
		t.Helper()
		if f, err = openState(path, io.Discard); err != nil || !maps.Equal(f.records, want) {
			t.Fatalf("after a restart: %v, %v, want %v", f, err, want)
		}
	}
	files := func(want ...string) {
		t.Helper()
		var got []string
		entries, _ := os.ReadDir(filepath.Dir(path))
		for _, e := range entries {
			got = append(got, e.Name())
		}
		if !slices.Equal(got, want) {
			t.Errorf("files %v, want %v", got, want)
		}
	}

	f.set("running", record{State: "RUNNING"})
	f.set("open", record{})
	save()
	files("project.json")
	restart(map[string]record{"running": {State: "RUNNING"}, "open": {}})
	f.remove("running")
	save()
	restart(map[string]record{"open": {}})

	f.set("running", record{State: "RUNNING"})
	save()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if f.set("running", record{State: "RUNNING"}) {
		t.Error("set reports a change of an equal record")
	}
	save()
	files()

	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	f.set("running", record{})
	if err := f.save(); err == nil {
		t.Error("no error although a directory has the name of the file")
	}
	files("project.json")
	if _, err := openState(path, io.Discard); err == nil {
		t.Error("no error although the file is unreadable")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}

	for data, damaged := range map[string]bool{`{"running":`: true, `null`: false} {
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		restart(map[string]record{})
		if aside, _ := os.ReadFile(path + ".damaged"); (string(aside) == data) != damaged {
			t.Errorf("%s: the copy of the damaged file has %q", data, aside)
		}
		f.set("open", record{})
		save()
		restart(map[string]record{"open": {}})
	}
}

// addThread gives T3 the thread of an actor, as an older version left it.
func (f *fakeThreadManager) addThread(atespace, name, state, override string) *ThreadShell {
	th := &ThreadShell{
		ID:        fakeImportedThreadID(f.instanceID, acp.FormatActorSessionID(atespace, name)),
		ProjectID: f.projectID,
		Title:     acp.FormatActorSessionTitle(actorRow(atespace, name, state)),
	}
	if override != "" {
		th.SettledOverride = &override
	}
	f.threads[th.ID] = th
	return th
}

func actorRow(atespace, name, state string) protocol.ActorSummary {
	return protocol.ActorSummary{ActorInfo: protocol.ActorInfo{Atespace: atespace, Name: name, State: state}}
}

func newTestSyncer(t *testing.T, bridge acp.BridgeClient, importer T3Importer, change func(*Config)) *Syncer {
	t.Helper()
	cfg := Config{
		Bridge: bridge, Importer: importer, ProjectID: "project", InstanceID: "ate",
		IncludeOwnThreads: true, IncludeCrashed: true, IncludeSuspended: 5, SyncTitles: true, SyncSettled: true,
	}
	if change != nil {
		change(&cfg)
	}
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func syncOnce(t *testing.T, s *Syncer) SyncStats {
	t.Helper()
	stats, err := s.SyncOnce(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return stats
}

func TestThreadMovesWhenTheActorEntersAnotherSection(t *testing.T) {
	for _, tc := range []struct {
		states         []string // the state in the title, then one state for each pass
		override, want string
	}{
		{[]string{"RUNNING", "SUSPENDING"}, "settled", "settled"},
		{[]string{"RUNNING", "CRASHED"}, "settled", "active"},
		{[]string{"RUNNING", "DELETING"}, "active", "settled"},
		{[]string{"SUSPENDED", "DELETING"}, "settled", "settled"},
		{[]string{"SUSPENDED", "DELETING"}, "active", "active"},
		{[]string{"SUSPENDED", "RESUMING"}, "settled", "active"},
		{[]string{"CRASHED", "REVERTING", "CRASHED"}, "settled", "settled"},
		{[]string{"CRASHED", "REVERTING", "SUSPENDED"}, "active", "settled"},
		{[]string{"DELETED", "DELETED"}, "active", "active"},
		// An actor can come back under its name.
		{[]string{"RUNNING", "DELETED", "RUNNING"}, "active", "active"},
		{[]string{"DELETED", "DELETED", "RUNNING"}, "settled", "active"},
	} {
		t.Run(strings.Join(tc.states, " ")+" "+tc.override, func(t *testing.T) {
			mgr := newFakeThreadManager("project", "ate")
			th := mgr.addThread("space", "actor", tc.states[0], tc.override)
			bridge := &stubBridge{}
			s := newTestSyncer(t, bridge, mgr, nil)
			for _, state := range tc.states[1:] {
				bridge.actors = nil
				if state != acp.ActorStateDeleted {
					bridge.actors = []protocol.ActorSummary{actorRow("space", "actor", state)}
				}
				mgr.settleCalls = nil
				stats := syncOnce(t, s)
				if stats.Errors != 0 || stats.SettledChanged != len(mgr.settleCalls) || !strings.Contains(th.Title, state) {
					t.Fatalf("%s: stats %+v, calls %v, title %q", state, stats, mgr.settleCalls, th.Title)
				}
			}
			if *th.SettledOverride != tc.want {
				t.Errorf("the thread is %s, want %s", *th.SettledOverride, tc.want)
			}
		})
	}
}

// Only the bridge's not_found says that an actor is gone. The bridge also
// refuses an atespace that left its configuration, and its actors can still run.
func TestUnreadableActorKeepsItsThread(t *testing.T) {
	for name, readErr := range map[string]error{
		"refused":         &acp.BridgeError{StatusCode: http.StatusForbidden, Code: "agent_not_allowed"},
		"unknown request": &acp.BridgeError{StatusCode: http.StatusNotFound},
		"no answer":       errors.New("connection reset"),
	} {
		t.Run(name, func(t *testing.T) {
			mgr := newFakeThreadManager("project", "ate")
			kept := []*ThreadShell{mgr.addThread("closed", "a", "RUNNING", ""), mgr.addThread("closed", "b", "RUNNING", "")}
			gone := mgr.addThread("open", "c", "RUNNING", "")
			bridge := &stubBridge{readErr: map[string]error{"closed": readErr}}
			s := newTestSyncer(t, bridge, mgr, nil)

			for pass, wantReads := range []int{2, 3} { // one read of each atespace, then only the closed one
				if stats := syncOnce(t, s); stats.Errors != 1 || len(bridge.reads) != wantReads {
					t.Fatalf("pass %d: stats %+v, reads %v, want %d reads", pass+1, stats, bridge.reads, wantReads)
				}
			}
			for _, th := range kept {
				if th.SettledOverride != nil || !strings.Contains(th.Title, "RUNNING") {
					t.Errorf("a failed read changed the thread: %+v", th)
				}
			}
			if gone.SettledOverride == nil || !strings.Contains(gone.Title, "DELETED") {
				t.Errorf("the actor is gone, its thread is %+v", gone)
			}

			bridge.reads = nil
			s = newTestSyncer(t, bridge, mgr, func(c *Config) { c.Atespace = "open" })
			if stats := syncOnce(t, s); stats.Errors != 0 || !slices.Equal(bridge.reads, []string{"open/c"}) {
				t.Errorf("a daemon for one atespace: stats %+v, reads %v", stats, bridge.reads)
			}
		})
	}
}

// incompleteImporter makes the threads and fails to load their history. T3 calls
// the import that completes a thread a new one.
type incompleteImporter struct {
	*fakeThreadManager
	fails   bool
	silent  bool // no error when it fails
	refuses bool // to move a thread
	pending map[string]bool
	groups  map[string]string
}

func (m *incompleteImporter) ImportSession(ctx context.Context, in ImportSessionInput) (*ImportSessionResult, error) {
	res, err := m.fakeThreadManager.ImportSession(ctx, in)
	res.Imported = res.Imported || m.pending[res.ThreadID]
	m.pending[res.ThreadID] = res.Imported && m.fails
	if m.pending[res.ThreadID] && !m.silent {
		return nil, errors.New("could not import the history")
	}
	return res, err
}

func (m *incompleteImporter) ListProjectThreads(ctx context.Context, projectID string) ([]ThreadShell, error) {
	threads, err := m.fakeThreadManager.ListProjectThreads(ctx, projectID)
	for i := range threads {
		if m.pending[threads[i].ID] {
			threads[i].HistoryOrigin = ""
		}
	}
	return threads, err
}

func (m *incompleteImporter) SetThreadGroup(_ context.Context, id string, group *ThreadGroup) error {
	m.groups[id] = group.ID
	return nil
}

func (m *incompleteImporter) SetThreadSettled(ctx context.Context, id string, settled bool) error {
	if m.refuses {
		return errors.New("the thread is busy")
	}
	return m.fakeThreadManager.SetThreadSettled(ctx, id, settled)
}

func TestImportIsRepeatedUntilTheThreadHasItsHistory(t *testing.T) {
	mgr := &incompleteImporter{
		fakeThreadManager: newFakeThreadManager("project", "ate"),
		fails:             true, pending: map[string]bool{}, groups: map[string]string{},
	}
	bridge := &stubBridge{
		threads: []protocol.ThreadSummary{{SessionID: "ate-1", ActorName: "session-ate-1"}},
		actors:  []protocol.ActorSummary{actorRow("space", "chosen", "SUSPENDED"), actorRow("space", "woken", "SUSPENDED")},
	}
	path := filepath.Join(t.TempDir(), "project.json")
	restart := func() *Syncer {
		return newTestSyncer(t, bridge, mgr, func(c *Config) {
			c.StatePath, c.DefaultGroup = path, &ThreadGroup{ID: "ops", Name: "Ops"}
		})
	}
	own := fakeImportedThreadID("ate", "ate-1")
	mirror := func(name string) *ThreadShell {
		return mgr.threads[fakeImportedThreadID("ate", acp.FormatActorSessionID("space", name))]
	}

	syncOnce(t, restart())
	stats := syncOnce(t, restart())
	chosen, woken := mirror("chosen"), mirror("woken")
	for _, th := range []*ThreadShell{chosen, woken} {
		if stats.Errors != 3 || th.SettledOverride == nil || *th.SettledOverride != "settled" {
			t.Fatalf("a listed thread waits for its history: stats %+v, thread %+v", stats, th)
		}
	}

	// T3 can load the histories. The user moved one thread, and T3 refuses to
	// move the other one in this pass.
	chosen.SettledOverride = strPtr("active")
	bridge.actors[1].State = "RUNNING"
	mgr.fails, mgr.refuses = false, true
	s := restart()
	if stats := syncOnce(t, s); stats.Imported != 3 || stats.Errors != 1 {
		t.Fatalf("T3 can load the histories: stats %+v", stats)
	}
	mgr.refuses = false
	if stats := syncOnce(t, s); stats.Skipped != 3 || len(mgr.importCalls) != 9 {
		t.Errorf("complete threads: stats %+v, imports %v", stats, mgr.importCalls)
	}
	if mgr.groups[own] != "ops" || *chosen.SettledOverride != "active" || *woken.SettledOverride != "active" {
		t.Errorf("groups %v, threads %s and %s", mgr.groups, *chosen.SettledOverride, *woken.SettledOverride)
	}
}

func TestDeletedThreadStaysDeleted(t *testing.T) {
	mgr := newFakeThreadManager("project", "ate")
	own := fakeImportedThreadID("ate", "ate-1") // from an older version
	mgr.threads[own] = &ThreadShell{ID: own, ProjectID: "project"}
	bridge := &stubBridge{
		threads: []protocol.ThreadSummary{{SessionID: "ate-1", ActorName: "session-ate-1"}},
		actors:  []protocol.ActorSummary{actorRow("space", "actor", "RUNNING")},
	}
	path := filepath.Join(t.TempDir(), "project.json")
	restart := func() *Syncer {
		return newTestSyncer(t, bridge, mgr, func(c *Config) { c.StatePath = path })
	}
	s := restart()
	syncOnce(t, s)
	clear(mgr.threads)
	syncOnce(t, s)
	s = restart()
	if syncOnce(t, s); len(mgr.importCalls) != 1 {
		t.Fatalf("the thread that the user deleted is back: %v", mgr.importCalls)
	}

	// The file forgets the session before the caller deletes the thread.
	if err := s.Forget(ThreadShell{ID: fakeImportedThreadID("ate", acp.FormatActorSessionID("space", "actor"))}); err != nil {
		t.Fatal(err)
	}
	if syncOnce(t, restart()); len(mgr.importCalls) != 2 {
		t.Error("a forgotten session was not imported")
	}
}

// The row of an actor that runs a session of the bridge has no mark any more
// after the bridge restarted. Its name still tells.
func TestActorOfABridgeSessionGetsNoThread(t *testing.T) {
	session, err := bridge.NewMemoryThreadStore().CreateThread(t.Context(), protocol.AgentDescriptor{}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	restarted := &stubBridge{actors: []protocol.ActorSummary{actorRow("space", session.ActorName, "RUNNING")}}
	for _, ownThreads := range []bool{true, false} {
		s := newTestSyncer(t, restarted, newFakeThreadManager("project", "ate"), func(c *Config) { c.IncludeOwnThreads = ownThreads })
		if stats := syncOnce(t, s); stats != (SyncStats{}) {
			t.Errorf("--include-own-threads=%v: stats %+v, want no import of %s", ownThreads, stats, session.ActorName)
		}
	}
}

// T3 does not list an archived thread, but its session has a thread.
func TestImportLeavesAnArchivedThreadAlone(t *testing.T) {
	mgr := newFakeThreadManager("project", "ate")
	mgr.addThread("space", "actor", "SUSPENDED", "active").ArchivedAt = strPtr("2026-12-09T00:00:00Z")
	bridge := &stubBridge{actors: []protocol.ActorSummary{actorRow("space", "actor", "SUSPENDED")}}
	if stats := syncOnce(t, newTestSyncer(t, bridge, mgr, nil)); stats.Existing != 1 || len(mgr.settleCalls) != 0 {
		t.Errorf("stats %+v, settle calls %v", stats, mgr.settleCalls)
	}
}

func TestPassEndsWithoutAList(t *testing.T) {
	down := errors.New("down")
	for want, fail := range map[string]struct{ sessions, actors, threads error }{
		"list bridge threads: down": {sessions: down},
		"list bridge actors: down":  {actors: down},
		"list T3 threads: down":     {threads: down},
	} {
		mgr := newFakeThreadManager("project", "ate")
		mgr.addThread("space", "gone", "RUNNING", "")
		mgr.listErr = fail.threads
		bridge := &stubBridge{
			actors:    []protocol.ActorSummary{actorRow("space", "new", "RUNNING")},
			threadErr: fail.sessions, actorErr: fail.actors,
		}
		var log bytes.Buffer
		_, err := newTestSyncer(t, bridge, mgr, func(c *Config) { c.LogOut = &log }).SyncOnce(context.Background())
		if err == nil || log.String() != "t3-ate-sync: "+want+"\n" {
			t.Errorf("error %v, log %q, want %s", err, log.String(), want)
		}
		if len(mgr.importCalls)+len(mgr.settleCalls)+len(mgr.renames) != 0 {
			t.Errorf("%s: the pass went on", want)
		}
	}
}

func TestUnusableStateFile(t *testing.T) {
	dir := t.TempDir()
	damaged, taken, dangling := filepath.Join(dir, "damaged.json"), filepath.Join(dir, "taken.json"), filepath.Join(dir, "dangling")
	if err := errors.Join(
		os.WriteFile(damaged, []byte("{"), 0o600), os.Mkdir(taken, 0o700), os.Symlink(filepath.Join(dir, "nowhere"), dangling),
	); err != nil {
		t.Fatal(err)
	}

	var log bytes.Buffer
	config := Config{Bridge: &stubBridge{}, Importer: newFakeThreadManager("project", "ate"), ProjectID: "project", LogOut: &log}
	config.StatePath = taken
	if _, err := New(config); err == nil {
		t.Error("the daemon started and would replace a file that it cannot read")
	}
	config.StatePath = damaged
	if _, err := New(config); err != nil || !strings.Contains(log.String(), "moves to "+damaged+".damaged") {
		t.Errorf("a damaged file: %v, log %q", err, log.String())
	}

	// A file that cannot be saved does not stop the sync. Each pass tries again.
	bridge := &stubBridge{actors: []protocol.ActorSummary{actorRow("space", "actor", "RUNNING")}}
	s := newTestSyncer(t, bridge, newFakeThreadManager("project", "ate"), func(c *Config) {
		c.StatePath, c.LogOut = filepath.Join(dangling, "project.json"), &log
	})
	log.Reset()
	if stats := syncOnce(t, s); stats.Imported != 1 || stats.Errors == 0 {
		t.Errorf("the first pass: stats %+v", stats)
	}
	if stats := syncOnce(t, s); stats.Errors != 1 || !strings.Contains(log.String(), "save state") {
		t.Errorf("the next pass: stats %+v, log %q", stats, log.String())
	}
}

var orchestratorSpaces = []string{protocol.FactoryOrchestratorSpace, protocol.OrchestratorSpace}

func TestParkedOrchestratorStaysActive(t *testing.T) {
	for _, space := range orchestratorSpaces {
		t.Run(space, func(t *testing.T) {
			mgr := newFakeThreadManager("project", "ate")
			bridge := &stubBridge{}
			path := filepath.Join(t.TempDir(), "project.json")
			start := func() *Syncer {
				return newTestSyncer(t, bridge, mgr, func(c *Config) { c.StatePath, c.IncludeSuspended = path, 0 })
			}
			s := start()
			id := fakeImportedThreadID("ate", acp.FormatActorSessionID(space, "turn-1-g1"))
			pass := func(state, want string) {
				t.Helper()
				bridge.actors = nil
				if state != acp.ActorStateDeleted {
					bridge.actors = []protocol.ActorSummary{actorRow(space, "turn-1-g1", state)}
				}
				if stats := syncOnce(t, s); stats.Errors != 0 {
					t.Fatalf("%s: stats %+v", state, stats)
				}
				th := mgr.threads[id]
				if th == nil {
					t.Fatalf("%s: no thread", state)
				}
				got := "none"
				if th.SettledOverride != nil {
					got = *th.SettledOverride
				}
				if got != want || !strings.Contains(th.Title, state) {
					t.Fatalf("%s: the thread is %s, want %s: title %q", state, got, want, th.Title)
				}
			}
			// The import, with a limit of zero suspended actors, and then its turns.
			for _, state := range []string{"SUSPENDED", "SUSPENDED", "RESUMING", "RUNNING", "SUSPENDING", "SUSPENDED"} {
				pass(state, "none")
			}
			// The user's choice holds while the orchestrator parks and wakes.
			mgr.threads[id].SettledOverride = strPtr("settled")
			for _, state := range []string{"SUSPENDED", "RUNNING", "SUSPENDED"} {
				pass(state, "settled")
			}
			s = start()
			pass("SUSPENDED", "settled")
			mgr.threads[id].SettledOverride = strPtr("active")
			pass("SUSPENDED", "active")
			pass("DELETING", "settled")
			pass(acp.ActorStateDeleted, "settled")
			// The user can keep a thread whose actor is gone.
			mgr.threads[id].SettledOverride = strPtr("active")
			pass(acp.ActorStateDeleted, "active")
		})
	}
}

func TestDeletedOrchestratorSettlesFromParked(t *testing.T) {
	for _, space := range orchestratorSpaces {
		mgr := newFakeThreadManager("project", "ate")
		bridge := &stubBridge{actors: []protocol.ActorSummary{actorRow(space, "turn-1-g1", "SUSPENDED")}}
		s := newTestSyncer(t, bridge, mgr, nil)
		syncOnce(t, s)
		bridge.actors = nil
		syncOnce(t, s)
		for _, th := range mgr.threads {
			if th.SettledOverride == nil || *th.SettledOverride != "settled" {
				t.Errorf("%s: a deleted orchestrator has the thread %+v", space, th)
			}
		}
	}
}

// An older version settled the thread of a parked orchestrator and named it
// after an issue in its prompt. One pass repairs both.
func TestOldOrchestratorThreadHeals(t *testing.T) {
	const space = protocol.FactoryOrchestratorSpace
	session := acp.FormatActorSessionID(space, "turn-1-g1")
	for name, records := range map[string]string{"record": `{"` + session + `":{"state":"SUSPENDED"}}`, "no record": `{}`} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "project.json")
			if err := os.WriteFile(path, []byte(records), 0o600); err != nil {
				t.Fatal(err)
			}
			mgr := newFakeThreadManager("project", "ate")
			th := mgr.addThread(space, "turn-1-g1", "SUSPENDED", "settled")
			th.Title = "⏸ HOME-129"
			row := actorRow(space, "turn-1-g1", "SUSPENDED")
			row.TurnID = "t-1"
			bridge := &turnBridge{history: []protocol.HistoryMessage{{Role: "user", Text: "# Factory Orchestrator\n\n- HOME-129"}}}
			bridge.actors = []protocol.ActorSummary{row}
			s := newTestSyncer(t, bridge, mgr, func(c *Config) { c.StatePath, c.SmartTitles = path, true })
			syncOnce(t, s)
			if th.Title != "💤 Factory Orchestrator" || *th.SettledOverride != "active" {
				t.Fatalf("the thread is %s with the title %q", *th.SettledOverride, th.Title)
			}
			// It heals once. The user can settle it after that, or name it.
			th.SettledOverride, th.Title = strPtr("settled"), "my title"
			syncOnce(t, s)
			if th.Title != "my title" || *th.SettledOverride != "settled" {
				t.Errorf("the pass undid the user's choice: %s, %q", *th.SettledOverride, th.Title)
			}
		})
	}
}

// Parked orchestrators take no place of the other suspended actors.
func TestParkedOrchestratorsHaveNoImportLimit(t *testing.T) {
	bridge := &stubBridge{}
	for _, name := range []string{"turn-1", "turn-2", "turn-3"} {
		for _, space := range append([]string{"factory-r-homelab"}, orchestratorSpaces...) {
			bridge.actors = append(bridge.actors, actorRow(space, name, "SUSPENDED"))
		}
	}
	mgr := newFakeThreadManager("project", "ate")
	syncOnce(t, newTestSyncer(t, bridge, mgr, func(c *Config) { c.IncludeSuspended = 1 }))
	got := map[string]int{}
	for _, in := range mgr.importCalls {
		space, _, _ := acp.ParseActorSessionID(in.SessionID)
		got[space]++
	}
	if want := map[string]int{"factory-r-homelab": 1, orchestratorSpaces[0]: 3, orchestratorSpaces[1]: 3}; !maps.Equal(got, want) {
		t.Errorf("imports %v, want %v", got, want)
	}
}

// The last messages of a turn arrive when the orchestrator parks, although its
// thread keeps its section.
func TestParkedOrchestratorGetsTheEndOfItsTurn(t *testing.T) {
	mgr := newFakeThreadManager("project", "ate")
	bridge := &turnBridge{history: []protocol.HistoryMessage{{Role: "user", Text: "# Factory Orchestrator"}}}
	row := actorRow(protocol.FactoryOrchestratorSpace, "turn-1-g1", "RUNNING")
	row.TurnID = "t-1"
	s := newTestSyncer(t, bridge, mgr, func(c *Config) { c.SmartTitles, c.LiveHistorySync = true, true })
	refreshes := func(state string) (n int) {
		row.State = state
		bridge.actors = []protocol.ActorSummary{row}
		syncOnce(t, s)
		for _, in := range mgr.importCalls {
			if in.Refresh {
				n++
			}
		}
		return n
	}
	refreshes("RUNNING")
	before := refreshes("RUNNING")
	bridge.history = append(bridge.history, protocol.HistoryMessage{Role: "agent", Text: "Done."})
	if got := refreshes("SUSPENDED"); got != before+1 {
		t.Errorf("%d refreshes after the park, want %d", got, before+1)
	}
}

func TestParkedOrchestratorRetriesFailedHistoryRefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var failRefresh bool
		baseMgr := newFakeThreadManager("project", "ate")
		mgr := &hookedT3{
			fakeThreadManager: baseMgr,
			onImport: func(in ImportSessionInput) error {
				if in.Refresh && failRefresh {
					return errors.New("temporary error")
				}
				return nil
			},
			onChange: func() error { return nil },
		}
		bridge := &turnBridge{history: []protocol.HistoryMessage{{Role: "user", Text: "# Factory Orchestrator"}}}
		row := actorRow(protocol.FactoryOrchestratorSpace, "turn-1-g1", "RUNNING")
		row.TurnID = "t-1"
		s := newTestSyncer(t, bridge, mgr, func(c *Config) {
			c.SmartTitles, c.LiveHistorySync = true, true
		})
		refreshes := func() (n int) {
			for _, in := range baseMgr.importCalls {
				if in.Refresh {
					n++
				}
			}
			return n
		}

		bridge.actors = []protocol.ActorSummary{row}
		syncOnce(t, s)
		before := refreshes()

		// Park while history refresh fails transiently.
		row.State = "SUSPENDED"
		bridge.actors = []protocol.ActorSummary{row}
		bridge.history = append(bridge.history, protocol.HistoryMessage{Role: "agent", Text: "Done."})
		failRefresh = true
		syncOnce(t, s)
		if got := refreshes(); got != before {
			t.Fatalf("failed park attempt should not succeed: %d refreshes, want %d", got, before)
		}

		// Still in backoff: no immediate retry.
		failRefresh = false
		syncOnce(t, s)
		if got := refreshes(); got != before {
			t.Fatalf("during backoff: %d refreshes, want %d", got, before)
		}

		// After backoff expires: retries once and succeeds, then stops retrying.
		time.Sleep(time.Minute)
		syncOnce(t, s)
		if got := refreshes(); got != before+1 {
			t.Fatalf("after backoff: %d refreshes, want %d", got, before+1)
		}
		time.Sleep(time.Minute)
		syncOnce(t, s)
		if got := refreshes(); got != before+1 {
			t.Fatalf("after recovery: %d refreshes, want %d", got, before+1)
		}
	})
}

type groupingManager struct {
	*fakeThreadManager
}

func (m *groupingManager) SetThreadGroup(_ context.Context, threadID string, group *ThreadGroup) error {
	if th, ok := m.threads[threadID]; ok {
		if group != nil {
			g := *group
			th.Group = &g
		} else {
			th.Group = nil
		}
	}
	return nil
}

func TestEndedTurnKeepsFeatureFolder(t *testing.T) {
	const space = "factory-r-homelab-review"
	mgr := &groupingManager{fakeThreadManager: newFakeThreadManager("project", "ate")}
	row := actorRow(space, "turn-rev-1", "RUNNING")
	row.TurnID = "prepush-HOME-HOME-12-01a2c28b-t1-r1.feature.HOME-2511.wi.HOME-12"
	row.FeatureKey = "HOME-2511"
	row.FeatureTitle = "Fix T3"
	row.FeatureKnown = true
	bridge := &stubBridge{actors: []protocol.ActorSummary{row}}
	route, err := ParseGroupRoute(space + "=factory-reviewer:Reviewer")
	if err != nil {
		t.Fatal(err)
	}
	s := newTestSyncer(t, bridge, mgr, func(c *Config) {
		c.GroupRoutes = []GroupRoute{route}
	})
	id := fakeImportedThreadID("ate", acp.FormatActorSessionID(space, "turn-rev-1"))

	syncOnce(t, s)
	th := mgr.threads[id]
	if th == nil || th.Group == nil || th.Group.ID != "feature-HOME-2511" {
		t.Fatalf("initial group = %+v, want feature-HOME-2511", th)
	}

	// Turn ends: ListGrants drops the turn, while the actor is still a mesh peer without a feature topic.
	row.State = "SUSPENDED"
	row.TurnID = ""
	row.FeatureKey = ""
	row.FeatureTitle = ""
	row.FeatureKnown = true
	bridge.actors = []protocol.ActorSummary{row}
	syncOnce(t, s)
	if th.Group == nil || th.Group.ID != "feature-HOME-2511" || th.Group.Name != "HOME-2511 · Fix T3" {
		t.Fatalf("after turn ends: group = %+v, want feature-HOME-2511", th.Group)
	}
}
