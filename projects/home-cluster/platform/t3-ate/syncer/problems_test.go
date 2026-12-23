package syncer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/acp"
	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

// hookedT3 lets a test act on each call and refuse it.
type hookedT3 struct {
	*fakeThreadManager
	onImport func(in ImportSessionInput) error
	onChange func() error // of the title or the section
}

func (m *hookedT3) ImportSession(ctx context.Context, in ImportSessionInput) (*ImportSessionResult, error) {
	if err := m.onImport(in); err != nil {
		return nil, err
	}
	return m.fakeThreadManager.ImportSession(ctx, in)
}

func (m *hookedT3) SetThreadSettled(ctx context.Context, id string, settled bool) error {
	if err := m.onChange(); err != nil {
		return err
	}
	return m.fakeThreadManager.SetThreadSettled(ctx, id, settled)
}

func (m *hookedT3) RenameThread(ctx context.Context, id, title string) error {
	if err := m.onChange(); err != nil {
		return err
	}
	return m.fakeThreadManager.RenameThread(ctx, id, title)
}

// timedBridge has other actors after a while. Each session has one message.
type timedBridge struct {
	acp.BridgeClient
	actors func() []protocol.ActorSummary
	flaps  bool // each second list of the atespace fails
	lists  int
}

func (b *timedBridge) ListThreads(context.Context, string) (*protocol.ThreadsResponse, error) {
	return &protocol.ThreadsResponse{}, nil
}

func (b *timedBridge) ListActors(context.Context, string) (*protocol.ActorsResponse, error) {
	if b.lists++; b.flaps && b.lists%2 == 0 {
		return &protocol.ActorsResponse{AtespaceErrors: map[string]string{"space": "no answer"}}, nil
	}
	return &protocol.ActorsResponse{Actors: b.actors()}, nil
}

func (b *timedBridge) GetActor(_ context.Context, _, name string) (*protocol.ActorDetailResponse, error) {
	for _, a := range b.actors() {
		if a.Name == name {
			return &protocol.ActorDetailResponse{ActorSummary: a}, nil
		}
	}
	return nil, &acp.BridgeError{StatusCode: http.StatusNotFound, Code: "not_found"}
}

func (b *timedBridge) GetHistory(context.Context, string) (*protocol.HistoryResponse, error) {
	return &protocol.HistoryResponse{Messages: []protocol.HistoryMessage{{Role: "user", Text: "hello"}}}, nil
}

// liveRow is an actor whose session the daemon keeps fresh in T3.
func liveRow(name string) protocol.ActorSummary {
	row := actorRow("space", name, "RUNNING")
	row.SessionID = name
	return row
}

func runFor(t *testing.T, s *Syncer, d time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), d)
	defer cancel()
	if err := s.Run(ctx, 15*time.Second); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
}

func TestFailedImportsWaitLongerEachTime(t *testing.T) {
	for _, flaps := range []bool{false, true} {
		t.Run(fmt.Sprintf("flaps=%v", flaps), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { testFailedImports(t, flaps) })
		})
	}
}

func testFailedImports(t *testing.T, flaps bool) {
	actors := []protocol.ActorSummary{liveRow("live")}
	for i := range 79 {
		actors = append(actors, actorRow("space", fmt.Sprintf("actor-%02d", i), "RUNNING"))
	}
	down, tries := true, map[string][]time.Duration{}
	start := time.Now()
	t3 := &hookedT3{fakeThreadManager: newFakeThreadManager("project", "ate")}
	t3.addThread("space", "live", "RUNNING", "") // Its import is a refresh.
	t3.onImport = func(in ImportSessionInput) error {
		tries[in.SessionID] = append(tries[in.SessionID], time.Since(start))
		switch {
		case !down:
			return nil
		case in.SessionID == "actor:space/actor-00":
			return fmt.Errorf("refused, trace %d", len(tries[in.SessionID]))
		}
		return errors.New("refused")
	}
	var log bytes.Buffer
	lines := func(text string, want int) {
		t.Helper()
		if got := strings.Count(log.String(), text); got != want {
			t.Errorf("%d lines with %q, want %d", got, text, want)
		}
	}
	bridge := &timedBridge{actors: func() []protocol.ActorSummary { return actors }, flaps: flaps}
	s := newTestSyncer(t, bridge, t3, func(c *Config) { c.LogOut, c.LiveHistorySync = &log, true })

	runFor(t, s, 3*time.Hour)
	want := []time.Duration{0, 30, 90, 210, 450, 750, 1050}
	for i := range want {
		want[i] *= time.Second
	}
	if len(tries) != 80 {
		t.Errorf("tries for %d sessions, want 80", len(tries))
	}
	for session, got := range tries {
		if len(got) != 39 || !slices.Equal(got[:len(want)], want) {
			t.Errorf("%s: %d tries at %v, want 39, the first at %v", session, len(got), got, want)
		}
	}
	lines("live-sync ", 1)
	lines(": refused", 79+3) // one, or one an hour for the text that changes
	lines("list actors of space: no answer", map[bool]int{true: 1}[flaps])
	lines("no failure", 0)

	log.Reset()
	down = false
	runFor(t, s, 2*maxRetry+time.Minute)
	lines("imported", 79)
	lines("no failure for 5m0s", 80)
}

// T3 can answer an import and load no history. Later it can load the history of
// a session that the user imported again.
func TestAnsweredImportWaitsLikeAFailedOne(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t3 := &incompleteImporter{
			fakeThreadManager: newFakeThreadManager("project", "ate"), fails: true, silent: true, pending: map[string]bool{},
		}
		var log bytes.Buffer
		bridge := &stubBridge{actors: []protocol.ActorSummary{actorRow("space", "actor", "RUNNING")}}
		s := newTestSyncer(t, bridge, t3, func(c *Config) { c.LogOut = &log })
		if runFor(t, s, time.Hour); len(t3.importCalls) != 15 {
			t.Errorf("%d imports in an hour, want 15", len(t3.importCalls))
		}
		t3.fails = false
		for range 2 {
			runFor(t, s, 2*maxRetry)
			for id, pending := range t3.pending {
				if pending {
					t.Error("the thread has no history")
				}
				t3.pending[id] = true // The user imported it again, and that import failed.
			}
		}
		if got := log.String(); strings.Count(got, "\n") != 1 || !strings.Contains(got, "imported") {
			t.Errorf("log %q, want one line for the new thread", got)
		}
	})
}

// T3 can take 2 minutes to say that it cannot load a session's history.
func TestSlowImportsHoldUpNothingElse(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const change, slow = 330 * time.Second, 2 * time.Minute
		start := time.Now()
		bridge := &timedBridge{actors: func() []protocol.ActorSummary {
			time.Sleep(20 * time.Second) // longer than the interval
			actors := []protocol.ActorSummary{actorRow("space", "old", "RUNNING")}
			for i := range 10 {
				actors = append(actors, liveRow(fmt.Sprintf("live-%d", i)))
			}
			for i := range 20 {
				actors = append(actors, actorRow("space", fmt.Sprintf("broken-%02d", i), "RUNNING"))
			}
			if time.Since(start) >= change {
				actors[0].State = "SUSPENDED"
				actors = append(actors, actorRow("space", "new", "RUNNING"))
			}
			return actors
		}}
		var imports []string
		refreshes, settled := 0, time.Duration(0)
		t3 := &hookedT3{fakeThreadManager: newFakeThreadManager("project", "ate")}
		t3.onImport = func(in ImportSessionInput) error {
			if in.Refresh {
				refreshes++
			} else if imports = append(imports, in.SessionID); in.SessionID == "actor:space/new" {
				return nil
			}
			time.Sleep(slow)
			return errors.New("could not import the history")
		}
		t3.onChange = func() error { settled = time.Since(start); return nil }
		t3.addThread("space", "old", "RUNNING", "")
		for i := range 10 {
			t3.addThread("space", fmt.Sprintf("live-%d", i), "RUNNING", "")
		}
		s := newTestSyncer(t, bridge, t3, func(c *Config) { c.LiveHistorySync = true })

		// Each pass has time for one slow refresh and one slow import.
		runFor(t, s, 4*time.Hour)
		if settled < change || settled > change+3*slow {
			t.Errorf("the thread was settled after %s, its actor stopped after %s", settled, change)
		}
		at := slices.Index(imports, "actor:space/new")
		if at < 0 || at > 2 {
			t.Fatalf("the new session was number %d: %v", at, imports)
		}
		imports = slices.Delete(imports, at, at+1)
		if refreshes < 40 || len(imports) < 40 {
			t.Fatalf("%d refreshes and %d imports", refreshes, len(imports))
		}
		for i, session := range imports[:40] {
			if slices.Index(imports, session) != i%20 {
				t.Errorf("import %d of the 20 broken sessions is out of turn: %v", i, imports[:i+1])
			}
		}
	})
}

func TestLastRefreshDoesNotWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		actors := []protocol.ActorSummary{liveRow("live")}
		var tries []time.Duration
		t3 := &hookedT3{fakeThreadManager: newFakeThreadManager("project", "ate"), onChange: func() error { return nil }}
		t3.onImport = func(ImportSessionInput) error {
			tries = append(tries, time.Since(start))
			actors[0].State = "SUSPENDED"
			return errors.New("refused")
		}
		t3.addThread("space", "live", "RUNNING", "")
		bridge := &timedBridge{actors: func() []protocol.ActorSummary { return actors }}
		s := newTestSyncer(t, bridge, t3, func(c *Config) { c.LiveHistorySync = true })
		if runFor(t, s, time.Minute); !slices.Equal(tries, []time.Duration{0, 15 * time.Second}) {
			t.Errorf("tries at %v, the actor stopped after the first", tries)
		}
	})
}

func TestStopEndsThePass(t *testing.T) {
	for at, want := range map[string]int{"thread": 2, "import": 1} { // The thread gets a move and a title.
		t.Run(at, func(t *testing.T) {
			ctx, stop := context.WithCancel(t.Context())
			t3 := &hookedT3{fakeThreadManager: newFakeThreadManager("project", "ate")}
			own := fakeImportedThreadID("ate", "ate-1") // from an older version
			t3.threads[own] = &ThreadShell{ID: own, ProjectID: "project"}
			calls := 0
			t3.onChange = func() error { calls++; stop(); return ctx.Err() }
			t3.onImport = func(ImportSessionInput) error { return t3.onChange() }
			bridge := &stubBridge{}
			for i := range 3 {
				name := fmt.Sprintf("actor-%d", i)
				bridge.actors = append(bridge.actors, actorRow("space", name, "CRASHED"))
				if at == "thread" {
					t3.addThread("space", name, "SUSPENDED", "settled")
				}
			}
			var log bytes.Buffer
			path := filepath.Join(t.TempDir(), "project.json")
			s := newTestSyncer(t, bridge, t3, func(c *Config) { c.LogOut, c.StatePath = &log, path })
			if _, err := s.SyncOnce(ctx); err != context.Canceled || calls != want {
				t.Errorf("%v after %d calls, want %d", err, calls, want)
			}
			// The user can delete the thread before the next start.
			if f, err := openState(path, io.Discard); err != nil || at == "import" && len(f.records) != 1 {
				t.Errorf("the state file has %v, %v, want the record of %s", f, err, own)
			}
			if err := s.Run(ctx, time.Hour); err != context.Canceled || log.Len() != 0 {
				t.Errorf("Run: %v, log %q", err, log.String())
			}
		})
	}
}

// Every problem has a line at its start and one after its end.
func TestProblemsAreLoggedOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "state")
		if err := os.Symlink("later", dir); err != nil {
			t.Fatal(err)
		}
		var refused error
		t3 := &hookedT3{fakeThreadManager: newFakeThreadManager("project", "ate"), onChange: func() error { return refused }}
		th := t3.addThread("space", "actor", "RUNNING", "")
		bridge := &stubBridge{readErr: map[string]error{"space": errors.New("down")}}
		var log bytes.Buffer
		s := newTestSyncer(t, bridge, t3, func(c *Config) { c.LogOut, c.StatePath = &log, filepath.Join(dir, "project.json") })
		run := func(want ...string) {
			t.Helper()
			log.Reset()
			runFor(t, s, 2*maxRetry)
			got := strings.Split(strings.TrimSpace(strings.NewReplacer(th.ID, "ID", dir, "DIR").Replace(log.String())), "\n")
			for i := range want {
				want[i] = "t3-ate-sync: " + want[i]
			}
			slices.Sort(got)
			if slices.Sort(want); !slices.Equal(got, want) {
				t.Errorf("log %q, want %q", got, want)
			}
		}
		run("read an actor of space: actor: down", "save state: mkdir DIR: file exists")
		bridge.actorErr = errors.New("down")
		run("list bridge actors: down")
		bridge.actorErr, t3.listErr = nil, errors.New("no answer")
		run("list T3 threads: no answer")
		t3.listErr = nil
		if err := os.Mkdir(filepath.Join(filepath.Dir(dir), "later"), 0o700); err != nil {
			t.Fatal(err)
		}
		run("list bridge actors: no failure for 5m0s", "list T3 threads: no failure for 5m0s", "save state: no failure for 5m0s")
		bridge.actors, bridge.listErrs = []protocol.ActorSummary{actorRow("space", "actor", "SUSPENDED")}, map[string]string{"space": "more than one page"}
		refused = errors.New("busy")
		run("read an actor of space: no failure for 5m0s", "list actors of space: more than one page", "settle ID: busy", "rename ID: busy")
		refused, bridge.listErrs = nil, nil
		run("list actors of space: no failure for 5m0s",
			"settled ID (SUSPENDED)", "settle ID: no failure for 5m0s",
			"renamed ID -> ⏸ space · actor (SUSPENDED)", "rename ID: no failure for 5m0s")
		bridge.actors[0].State = "CRASHED"
		run("unsettled ID (CRASHED)", "renamed ID -> 🔴 space · actor (CRASHED)")
	})
}
