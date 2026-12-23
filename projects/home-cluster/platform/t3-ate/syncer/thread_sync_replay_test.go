package syncer

import (
	"context"
	"errors"
	"io"
	"maps"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/acp"
	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

// Replay of the thread sync model (specs/thread_sync.tla) against the real
// Syncer and its state file.
//
// The fakes play the bridge and T3 for one conversation. Each call that a pass
// makes is the model action of that name. A trace puts the rest of the model
// into those calls: a step of the actor, the bridge or the user before the
// call, a call that fails, or a crash of the daemon. The harness mirrors the
// model's ghosts and checks its invariants before each call and after each step.
//
// To replay a new counterexample, translate each TLC action into the step or
// the call of the same name.
type syncReplay struct {
	acp.BridgeClient
	t      *testing.T
	path   string
	titles bool
	s      *Syncer
	t3     *fakeThreadManager
	calls  calls // what is left to happen in this pass

	// The actor, its native session in T3 and the thread of that session.
	name, mirrorSession, mirrorThread string

	// Model variables.
	actor, session, row string
	basis, choice       string
	met, deleted        bool

	ownMet bool // the state file has a record of the session's own thread
	open   bool // the pass has the thread and did not decide yet
	unread bool // the read of the actor failed
	unmet  bool
	failed int // calls of this pass that failed
}

type outcome int

const (
	answers outcome = iota
	fails           // no effect
	lost            // the call takes effect, but the answer does not arrive
	cut             // ListActors: the list stops before the row
	dies            // the daemon dies before the call takes effect
)

// calls says what happens at the calls of one pass, by model action.
type calls map[string]func(r *syncReplay) outcome

func is(o outcome) func(*syncReplay) outcome { return func(*syncReplay) outcome { return o } }

func after(s replayStep) func(*syncReplay) outcome { return then(s, answers) }

func then(s replayStep, o outcome) func(*syncReplay) outcome {
	return func(r *syncReplay) outcome { s.do(r); return o }
}

type replayStep struct {
	action string
	do     func(r *syncReplay)
}

const replayInstance = "ate"

var (
	ownThread = fakeImportedThreadID(replayInstance, "ate-1")
	// Another actor, last in the list. T3 always refuses its import, so each
	// pass ends in a call.
	lastActor = protocol.ActorSummary{ActorInfo: protocol.ActorInfo{Atespace: "zz", Name: "last", State: "SUSPENDED"}}

	sectionOf = map[string]string{
		"running": "active", "suspending": "active", "crashed": "crashed",
		"suspended": "settled", "deleting": "settled", "gone": "settled",
	}

	errCall = errors.New("call failed")
	errDied = errors.New("the daemon died")
)

func (r *syncReplay) start() {
	s, err := New(Config{
		Bridge: r, Importer: r, ProjectID: "project", InstanceID: replayInstance, StatePath: r.path,
		IncludeOwnThreads: true, IncludeCrashed: true, IncludeSuspended: 5, SyncTitles: r.titles, SyncSettled: true,
	})
	if err != nil {
		r.t.Fatal(err)
	}
	r.s = s
}

// summary is the actor's row in the given state of the model.
func (r *syncReplay) summary(state string) protocol.ActorSummary {
	name := strings.ToUpper(state)
	if state == "gone" {
		name = acp.ActorStateDeleted
	}
	return protocol.ActorSummary{
		ActorInfo:     protocol.ActorInfo{Atespace: "space", Name: r.name, State: name},
		OwnedByBridge: r.session == "listed",
	}
}

// override is the mirror's settledOverride, or "none".
func (r *syncReplay) override() string {
	if th := r.t3.threads[r.mirrorThread]; th != nil && th.SettledOverride != nil {
		return *th.SettledOverride
	}
	return "none"
}

// The calls of a pass.

func (r *syncReplay) call(action string) outcome {
	r.t.Helper()
	r.check("before " + action)
	do := r.calls[action]
	if do == nil {
		return answers
	}
	delete(r.calls, action)
	out := do(r)
	switch out {
	case fails, lost:
		r.failed++
	case dies:
		panic(errDied)
	}
	return out
}

func (r *syncReplay) ListThreads(context.Context, string) (*protocol.ThreadsResponse, error) {
	r.call("ListSessions")
	resp := &protocol.ThreadsResponse{}
	if r.session == "listed" && r.actor != "unborn" {
		resp.Threads = append(resp.Threads, protocol.ThreadSummary{SessionID: "ate-1", ActorName: r.name})
	}
	return resp, nil
}

func (r *syncReplay) ListActors(context.Context, string) (*protocol.ActorsResponse, error) {
	out := r.call("ListActors")
	resp := &protocol.ActorsResponse{Actors: []protocol.ActorSummary{lastActor}}
	switch {
	case out == fails:
		resp.AtespaceErrors = map[string]string{"space": "unavailable"}
	case out == answers && r.actor != "unborn" && r.actor != "gone":
		r.row = r.actor
		resp.Actors = append(resp.Actors, r.summary(r.actor))
	}
	return resp, nil
}

func (r *syncReplay) ListProjectThreads(ctx context.Context, projectID string) ([]ThreadShell, error) {
	if r.call("ListThreads") == fails {
		return nil, errCall
	}
	if th := r.t3.threads[r.mirrorThread]; th != nil {
		_, known := r.s.state.get(r.mirrorSession)
		_, _, _, managed := acp.ParseManagedActorTitle(th.Title)
		r.open, r.unmet = true, !r.met && !known && !(managed && r.titles)
	}
	return r.t3.ListProjectThreads(ctx, projectID)
}

func (r *syncReplay) GetActor(context.Context, string, string) (*protocol.ActorDetailResponse, error) {
	if r.call("FindActor") == fails {
		r.unread = true
		return nil, &acp.BridgeError{StatusCode: 503, Code: "unavailable"}
	}
	r.row = r.actor
	if r.actor == "gone" {
		return nil, &acp.BridgeError{StatusCode: 404, Code: "not_found"}
	}
	return &protocol.ActorDetailResponse{ActorSummary: r.summary(r.actor)}, nil
}

func (r *syncReplay) SetThreadSettled(ctx context.Context, id string, settled bool) error {
	r.seen()
	r.open = false
	if r.basis != sectionOf[r.row] {
		r.choice = "either"
	}
	out := r.call("T3Moves")
	if out == fails {
		return errCall
	}
	if err := r.t3.SetThreadSettled(ctx, id, settled); err != nil {
		return err
	}
	// Moved.
	if r.basis != sectionOf[r.row] || r.choice != "settled" && r.choice != "active" {
		r.basis, r.choice = sectionOf[r.row], "none"
	}
	if out == lost {
		return errCall
	}
	return nil
}

func (r *syncReplay) RenameThread(ctx context.Context, id, title string) error {
	r.decided()
	if r.call("RenameThread") == fails {
		return errCall
	}
	if strings.HasPrefix(title, "⚫") && r.actor != "gone" {
		r.t.Fatalf("DeletedMeansGone: the actor is %s, the title becomes %s", r.actor, title)
	}
	return r.t3.RenameThread(ctx, id, title)
}

func (r *syncReplay) ImportSession(ctx context.Context, in ImportSessionInput) (*ImportSessionResult, error) {
	r.decided()
	action := "ImportActor"
	switch in.SessionID {
	case acp.FormatActorSessionID(lastActor.Atespace, lastActor.Name):
		r.call("FinishPass")
		return nil, errCall
	case "ate-1":
		action = "ImportSession"
	}
	out := r.call(action)
	if out == fails {
		return nil, errCall
	}
	res, err := r.t3.ImportSession(ctx, in)
	if action == "ImportActor" && res.Imported {
		r.basis, r.choice, r.open = sectionOf[r.row], "cleared", out == answers
	}
	if out == lost {
		return nil, errCall
	}
	return res, err
}

// seen fills in the row of an actor that the pass took for gone without a read.
func (r *syncReplay) seen() {
	if r.row == "missing" {
		r.row = "gone"
	}
}

// decided mirrors the ghosts of a pass that left the override as it is.
func (r *syncReplay) decided() {
	if !r.open {
		return
	}
	r.open = false
	if r.row == "missing" && r.unread {
		return
	}
	r.seen()
	switch {
	case r.unmet && r.override() != "none":
		r.choice = r.override()
	case r.basis != sectionOf[r.row] || r.choice == "cleared" || r.choice == "either":
		r.choice = "none"
	}
	r.basis = sectionOf[r.row]
}

// check tests the model's invariants on the threads, the records and the file.
// NeverStuck shows as OverrideExplained after the next pass: decided closes
// an open choice, and the section must then fit.
func (r *syncReplay) check(step string) {
	r.t.Helper()
	disk, err := openState(r.path, io.Discard)
	if err != nil {
		r.t.Fatalf("%s: %v", step, err)
	}
	onDisk, known := disk.get(r.mirrorSession)
	r.met = r.met || known
	_, r.ownMet = disk.get("ate-1")
	inMemory, _ := r.s.state.get(r.mirrorSession)
	if r.actor != "gone" && (onDisk.State == acp.ActorStateDeleted || inMemory.State == acp.ActorStateDeleted) {
		r.t.Fatalf("%s: DeletedMeansGone: the actor is %s: record %+v, file %+v", step, r.actor, inMemory, onDisk)
	}
	mirror, own := r.t3.threads[r.mirrorThread], r.t3.threads[ownThread]
	if mirror != nil && own != nil {
		r.t.Fatalf("%s: OneThread: the conversation has two threads", step)
	}
	if r.deleted && (mirror != nil || own != nil) {
		r.t.Fatalf("%s: DeletedStaysDeleted: the thread that the user deleted is back", step)
	}
	if own != nil && own.SettledOverride != nil {
		r.t.Fatalf("%s: a pass moved the thread of a bridge session: %+v", step, own)
	}
	if mirror == nil {
		return
	}
	switch got := r.override(); {
	case (r.choice == "settled" || r.choice == "active") && got != r.choice:
		r.t.Fatalf("%s: OverrideExplained: the user chose %s, the thread is %s", step, r.choice, got)
	case r.choice == "none" && (got == "settled") != (r.basis == "settled"):
		r.t.Fatalf("%s: OverrideExplained: the actor's section is %s, the thread is %s", step, r.basis, got)
	}
}

// The steps of a trace.

func actorMoves(to string) replayStep {
	return replayStep{"ActorMoves", func(r *syncReplay) { r.actor = to }}
}

func userClicks(v string) replayStep {
	return replayStep{"UserClicks", func(r *syncReplay) {
		r.t3.threads[r.mirrorThread].SettledOverride = &v
		r.choice = v
		if rec, known := r.s.state.get(r.mirrorSession); known && rec.State == "" {
			r.choice = "either"
		}
	}}
}

var (
	bridgeRestarts = replayStep{"BridgeRestarts", func(r *syncReplay) { r.session = "forgotten" }}
	restart        = replayStep{"Restart", (*syncReplay).start}
	userRenames    = replayStep{"UserRenames", func(r *syncReplay) { r.t3.threads[r.mirrorThread].Title = "my title" }}
	userWrites     = replayStep{"UserWrites", func(r *syncReplay) {
		r.t3.threads[r.mirrorThread].SettledOverride = nil
		r.choice = "cleared"
	}}
	userDeletes = replayStep{"UserDeletes", func(r *syncReplay) {
		r.deleted = r.deleted || r.met || r.ownMet
		clear(r.t3.threads)
		r.basis, r.choice = "none", "cleared"
	}}
)

// pass runs SyncOnce. A crash starts the daemon again from the state file.
func pass(during calls) replayStep {
	return replayStep{"pass", func(r *syncReplay) {
		time.Sleep(maxRetry) // No failed import waits longer.
		r.calls = maps.Clone(during)
		r.row, r.open, r.unread, r.failed = "missing", false, false, 0
		defer func() {
			if p := recover(); p == errDied {
				r.start()
			} else if p != nil {
				panic(p)
			}
			for action := range r.calls {
				r.t.Fatalf("the pass made no call for %s", action)
			}
		}()
		stats, err := r.s.SyncOnce(context.Background())
		if err != nil {
			return
		}
		// The import of the last actor fails in each pass.
		if stats.Errors != r.failed+1 {
			r.t.Fatalf("%d calls failed, the pass counts %d errors", r.failed+1, stats.Errors)
		}
		if th := r.t3.threads[r.mirrorThread]; th != nil && r.titles && r.failed == 0 {
			rec, _ := r.s.state.get(r.mirrorSession)
			if _, _, state, managed := acp.ParseManagedActorTitle(th.Title); managed && state != rec.State {
				r.t.Fatalf("no call failed, but the title says %s and the record %s", state, rec.State)
			}
		}
	}}
}

func TestThreadSyncModelReplay(t *testing.T) {
	next := pass(nil)
	for _, tc := range []struct {
		name string
		// The model's initial state. An actor has a thread, unless it is unborn.
		// title is the state in the title when it is not the actor's.
		actor, session, title, override string
		titles                          bool
		trace                           []replayStep
		want                            string // the override at the end, or the thread that is there
	}{
		{
			name: "bug absent_is_deleted: the list stops early", actor: "running", override: "none", titles: true,
			trace: []replayStep{pass(calls{"ListActors": is(cut)}), actorMoves("suspended"), pass(calls{"ListActors": is(cut)})},
			want:  "settled",
		},
		{
			name: "bug absent_is_deleted: the atespace fails", actor: "running", override: "none", titles: true,
			trace: []replayStep{pass(calls{"ListActors": is(fails)}), pass(calls{"ListActors": is(cut), "FindActor": is(fails)}), next},
			want:  "none",
		},
		{
			name: "bug title_is_proof", actor: "running", title: "gone", override: "settled", titles: true,
			trace: []replayStep{pass(calls{"ListActors": is(cut), "FindActor": is(fails)}), pass(calls{"ListActors": is(cut)})},
			want:  "active",
		},
		{
			name: "bug state_is_section", actor: "deleting", override: "none",
			trace: []replayStep{next},
			want:  "settled",
		},
		{
			name: "bug state_is_section: the user's choice", actor: "suspended", override: "settled", titles: true,
			trace: []replayStep{
				actorMoves("deleting"), next, userClicks("active"), actorMoves("gone"),
				pass(calls{"RenameThread": is(fails)}), next,
			},
			want: "active",
		},
		{
			name: "bug title_is_record", actor: "running", title: "gone", override: "active",
			trace: []replayStep{
				pass(calls{"ListThreads": after(actorMoves("suspended")), "FinishPass": is(dies)}), next,
			},
			want: "settled",
		},
		{
			name: "bug title_is_record: T3 refuses to move the thread", actor: "running", override: "active", titles: true,
			trace: []replayStep{actorMoves("suspended"), pass(calls{"T3Moves": is(fails)}), next},
			want:  "settled",
		},
		{
			name: "bug title_is_record: titles are off", actor: "running", override: "none",
			trace: []replayStep{next, actorMoves("suspended"), next, userClicks("active"), next, next},
			want:  "active",
		},
		{
			name: "bug no_write_ahead", actor: "running", title: "gone", override: "settled", titles: true,
			trace: []replayStep{
				pass(calls{"ListThreads": after(actorMoves("suspended")), "T3Moves": is(lost), "RenameThread": is(dies)}), next,
			},
			want: "settled",
		},
		{
			name: "bug no_write_ahead: the actor runs again", actor: "running", override: "none", titles: true,
			trace: []replayStep{next, actorMoves("suspended"), pass(calls{"T3Moves": is(lost)}), actorMoves("running"), next},
			want:  "active",
		},
		{
			name: "bug no_write_ahead: the daemon dies before the call", actor: "running", override: "active", titles: true,
			trace: []replayStep{actorMoves("suspended"), pass(calls{"T3Moves": is(dies)}), next},
			want:  "settled",
		},
		{
			name: "bug late_save", actor: "suspended", override: "none",
			trace: []replayStep{pass(calls{"FinishPass": then(userClicks("active"), dies)}), next},
			want:  "active",
		},
		{
			name: "bug late_save: the user deletes a new thread", actor: "unborn", session: "listed",
			trace: []replayStep{actorMoves("running"), pass(calls{"FinishPass": then(userDeletes, dies)}), next},
		},
		{
			name: "bug failure_is_applied", actor: "running", title: "gone", override: "settled", titles: true,
			trace: []replayStep{pass(calls{"T3Moves": is(fails)}), next},
			want:  "active",
		},
		{
			name: "bug memory_only", actor: "suspending", override: "settled",
			trace: []replayStep{pass(calls{"ListThreads": after(actorMoves("crashed")), "FinishPass": is(dies)}), next},
			want:  "active",
		},
		{
			name: "bug memory_only: the user's title says nothing", actor: "running", override: "none", titles: true,
			trace: []replayStep{next, userRenames, userClicks("active"), actorMoves("suspended"), restart, next},
			want:  "settled",
		},
		{
			name: "bug memory_only: the user deletes the thread", actor: "unborn",
			trace: []replayStep{actorMoves("running"), pass(calls{"FinishPass": is(dies)}), userDeletes, next},
		},
		{
			name: "bug import_owned_actor", actor: "unborn", session: "listed",
			trace: []replayStep{
				actorMoves("running"), pass(calls{"ListActors": after(bridgeRestarts)}), next, restart, next,
				actorMoves("suspended"), next,
			},
			want: "own",
		},
		{
			name: "bug import_owned_actor: the answer is lost", actor: "unborn", session: "listed",
			trace: []replayStep{
				actorMoves("running"), pass(calls{"ListActors": after(bridgeRestarts), "ImportSession": is(lost)}), next,
			},
			want: "own",
		},
		{
			name: "bug import_without_list", actor: "running", title: "gone", override: "settled", titles: true,
			trace: []replayStep{pass(calls{"ListThreads": is(fails)}), next},
			want:  "active",
		},
		{
			name: "witness NoKeptThread", actor: "gone", override: "active", titles: true,
			trace: []replayStep{next, next},
			want:  "active",
		},
		{
			name: "a move takes effect but its answer is lost", actor: "crashed", override: "none", titles: true,
			trace: []replayStep{
				next, actorMoves("suspended"), pass(calls{"T3Moves": is(lost), "RenameThread": is(fails)}), userWrites,
				next, userClicks("active"), next,
			},
			want: "active",
		},
	} {
		replay := func(t *testing.T) {
			r := &syncReplay{
				t: t, path: filepath.Join(t.TempDir(), "state", "project.json"), titles: tc.titles,
				t3: newFakeThreadManager("project", replayInstance), actor: tc.actor, session: tc.session, choice: "cleared",
				name: "session-1",
			}
			if tc.session != "" {
				r.name = protocol.ActorName("ate-1")
			}
			r.mirrorSession = acp.FormatActorSessionID("space", r.name)
			r.mirrorThread = fakeImportedThreadID(replayInstance, r.mirrorSession)
			if tc.actor != "unborn" {
				if tc.title == "" {
					tc.title = tc.actor
				}
				th := &ThreadShell{ID: r.mirrorThread, ProjectID: "project", Title: acp.FormatActorSessionTitle(r.summary(tc.title))}
				if r.basis = sectionOf[tc.title]; tc.override != "none" {
					th.SettledOverride, r.choice = &tc.override, tc.override
				}
				r.t3.threads[r.mirrorThread] = th
			}
			r.start()
			for i, s := range tc.trace {
				s.do(r)
				r.check(s.action)
				if t.Failed() {
					t.Fatalf("failed in step %d (%s)", i+1, s.action)
				}
			}
			got := ""
			if r.t3.threads[ownThread] != nil {
				got = "own"
			} else if r.t3.threads[r.mirrorThread] != nil {
				got = r.override()
			}
			if got != tc.want {
				t.Errorf("at the end: %q, want %q", got, tc.want)
			}
		}
		t.Run(tc.name, func(t *testing.T) { synctest.Test(t, replay) })
	}
}
