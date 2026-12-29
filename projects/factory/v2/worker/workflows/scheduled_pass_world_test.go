package workflows_test

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/jomcgi/homelab/projects/factory/run/ateapi"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/conflict"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/intsec"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/schedules"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/workflows"
)

const (
	// The schedule fires every passFires. A pass that has work and no trouble
	// has a good run in passCatchUp firings.
	passFires   = 4 * time.Hour
	passCatchUp = 4

	// What a run must wait through before it gives up: for the grant, the actor
	// and the worker of a turn, for the apply worker, and for a cleanup call.
	passSetupPatience   = 50 * time.Minute
	passApplyPatience   = 20 * time.Hour
	passCleanupPatience = 8 * time.Minute

	// passUpload is how long a run may wait for a bundle after the time of its
	// turn, and passFreed how long a bundle may wait for the cleanup.
	passUpload = 10 * time.Minute
	passFreed  = 21 * time.Minute
)

// passStep names the wait of the run (pc in scheduled_pass.tla) that each
// activity ends, in both trust domains.
var passStep = map[string]string{
	"SweepIntsecOrphans": "sweep",
	"PrepareAgentPass":   "prepare", "PrepareIntsecPass": "prepare",
	"ReserveGrant": "reserve", "ReserveIntsecGrant": "reserve",
	"StagePassInputs": "stage", "StageIntsecInputs": "stage",
	"CreateActor": "create", "CreateIntsecActor": "create",
	"ActivateGrant": "activate", "ActivateIntsecGrant": "activate",
	"CreateActorEgressPolicy": "egress", "CreateIntsecEgressPolicy": "egress",
	"ResumeActor": "resume", "ResumeIntsecActor": "resume",
	"AwaitTurnCommit": "model", "AwaitIntsecTurnCommit": "model",
	"RevokeGrant": "revoke", "RevokeIntsecGrant": "revoke",
	"DeleteActor": "delete", "DeleteIntsecActor": "delete",
	"ApplyAgentPassOutcome": "apply", "VerifyAndApplyIntsecPass": "apply",
}

// passNeeds is the time that one attempt needs when its service is slow: the
// start of an actor reads its image, and an apply can have ten findings.
var passNeeds = map[string]time.Duration{"resume": 20 * time.Second, "stage": time.Minute, "prepare": time.Minute, "apply": 2 * time.Minute}

// passTurn is one turn: its row in factory-artifacts, its actor and its model.
type passTurn struct {
	id, name string // the turn and its actor
	state    string // the grant: "reserved", "active", "committed" or "revoked"
	expires  time.Time
	files    []string          // the findings that the report must cover
	inputs   map[string]string // what the run staged
	sum      string            // the digest of the manifest in the commit
	actor    *ateapi.Actor     // nil: the turn has no actor
	egress   bool              // the actor reaches factory-artifacts
	placed   bool              // the actor has the worker of the pool

	// What the model gives: a "good" or a "bad" bundle. Or it "fails" without one,
	// it "hangs", its actor "crashes" at the start or is "evicted" later, or a
	// person has its grant "revoked".
	result  string
	ends    time.Time
	ended   bool
	over    time.Time // from here, a look at the turn tells that it gives no bundle
	paid    bool      // the run has the bundle
	applied bool
	revoked bool // the run, or a person, tried to end the grant
	freed   bool // the run tried to delete the actor
}

func (t *passTurn) live(now time.Time) bool {
	return (t.state == "reserved" || t.state == "active") && now.Before(t.expires)
}

// passFinding is one issue of the private tracker.
type passFinding struct {
	id       int64
	key      string
	comments []string
	keyed    map[string]string // the comments by their idempotency key
	tickets  int
	refused  bool // the tracker refuses each comment on it
	deleted  bool
}

func (f *passFinding) recorded() bool {
	return slices.ContainsFunc(f.comments, func(c string) bool { return strings.HasPrefix(c, intsec.RecordMarkerPrefix) })
}

// passWorld is what scheduled_pass.tla models outside a run: the Temporal
// schedule of one pass, factory-artifacts, Agent Substrate with a pool of one
// worker, the sweeps of other passes and the trackers. It is the client of the
// real activities for each of these services.
type passWorld struct {
	*world
	ateapi.ControlClient
	pass schedules.PassSpec
	mux  *http.ServeMux

	// The schedule. wish: a person paused it, and no person resumed it.
	schedule *client.Schedule
	wish     bool

	// Each service that is down, and until when: "artifacts", "ate" or
	// "tracker". The turn of another pass holds the worker until "pool".
	until map[string]time.Time
	rest  time.Duration // the rest of the outage that the present attempt met
	slip  func(call string, nth int) callFault

	turns    []*passTurn
	blob     map[string][]byte
	findings []*passFinding
	refs     map[string]*passFinding // the finding behind the reference of a ticket
	quota    bool
	models   int
	model    func(turn int) (result string, work time.Duration)
	verdict  func(turn int) string
	audits   int // the turns that an audit needs

	// The sweep of another pass. It waits between its two reads of the grants.
	sweeping bool
	pause    func()
	finish   func()

	// The present firing.
	firings   int
	results   []string // the end of each firing, and its model turns
	limit     time.Duration
	first     int // the grants before this firing
	paid      int // the model turns before it
	applies   int // the bundles that it applied
	cancelled time.Time
	good      bool // the last firing had no trouble

	// The present run. It waits for pc, and since has the start of each wait.
	open   bool
	began  time.Time
	pc     string
	since  map[string]time.Time
	turn   *passTurn
	due    *passTurn // an orphan that the run found, and did not try to delete
	gaveUp string    // the wait after which the run may fail

	// No worker can run the workflow from the wait hang on, or for the time late
	// after the present wait, which is until away. The worker of an attempt dies in
	// the wait dies.
	hang  string
	stuck bool
	late  time.Duration
	away  time.Time
	dies  string

	// The steps of a trace.
	count  map[string]int
	onStep func(event string, nth int)
}

func newPassWorld(t testing.TB, pass string) *passWorld {
	spec, ok := schedules.LookupPass(pass)
	if !ok {
		t.Fatalf("no pass %q", pass)
	}
	w := &passWorld{
		world: newWorld(t), pass: spec, schedule: oldSchedule(spec), until: map[string]time.Time{}, blob: map[string][]byte{},
		refs: map[string]*passFinding{}, quota: true, audits: 1, count: map[string]int{},
		model: func(int) (string, time.Duration) { return "good", 5 * time.Minute },
		// Two turns on one finding give two verdicts, and so two tickets.
		verdict: func(turn int) string { return []string{intsec.VerdictSecret, intsec.VerdictReal}[turn%2] },
	}
	w.mux = w.routes()
	w.world.fault = func(call string, nth int) callFault {
		if rest := w.outage(call); rest > 0 {
			w.rest = rest
			return callRefused
		}
		if w.slip != nil {
			return w.slip(call, nth)
		}
		return callOK
	}
	w.world.around = w.attempts
	w.world.options = w.scheduled
	w.world.runner = &activities.RunnerActivities{
		ATEClient: w, HTTPClient: &http.Client{Transport: w},
		ArtifactsURL: "http://" + intsec.ArtifactsServiceHostPrefix, ArtifactsActorHost: intsec.ArtifactsServiceHostPrefix,
		ArtifactsAudience: intsec.ArtifactsAudience,
	}
	return w
}

func (w *passWorld) private() bool { return w.pass.Mode == schedules.PassModeIntsec }

func (w *passWorld) now() time.Time {
	if w.open {
		return w.env.Now()
	}
	return w.clock
}

// outage is the time until the service of a call works.
func (w *passWorld) outage(call string) time.Duration {
	service, _, _ := strings.Cut(call, ".")
	return w.until[service].Sub(w.now())
}

// breaks stops a service for d, or gives the worker to the turn of another pass.
func (w *passWorld) breaks(service string, d time.Duration) {
	w.note("%s: gone for %s", service, d)
	w.until[service] = w.now().Add(d)
}

// --- What people and other passes do. ----------------------------------------

// pauses pauses or resumes the schedule, as a person does in Temporal.
func (w *passWorld) pauses(on bool) {
	w.note("person: pauses the schedule: %t", on)
	w.wish, w.schedule.State = on, &client.ScheduleState{Paused: on, Note: "a person did it"}
}

// rollsOut is the start of a worker with the present chart.
func (w *passWorld) rollsOut(paused bool) {
	w.note("chart: pauses the schedule: %t", paused)
	if _, err := schedules.ReconcileSchedules(context.Background(), w, schedules.ReconcileSchedulesOptions{
		Namespace: w.pass.Namespace, Passes: []schedules.PassSpec{w.pass}, Paused: paused,
	}); err != nil {
		w.t.Fatal(err)
	}
	if w.wish && !w.schedule.State.Paused {
		w.broken("PauseHolds: a rollout resumes the schedule that a person paused")
	}
}

func (w *passWorld) cancels() {
	if w.stuck || !w.open {
		return
	}
	if away := w.away.Sub(w.now()); away > 0 {
		w.step(away+time.Millisecond, w.cancels)
		return
	}
	w.note("person: cancels the pass")
	if w.cancelled.IsZero() {
		w.cancelled = w.now()
	}
	w.env.SignalWorkflow(workflows.SignalScheduledPassCancel, workflows.ScheduledPassCancelSignal{RequestedBy: "jomcgi"})
}

// stops cancels the run in Temporal, which is not the cancel signal. The run
// only frees its worker then: it applies no bundle.
func (w *passWorld) stops() {
	if w.stuck || !w.open || w.away.After(w.now()) {
		return
	}
	w.note("person: cancels the run in Temporal")
	w.gaveUp = w.pc
	if w.turn != nil && w.turn.paid {
		w.gaveUp = "apply"
	}
	w.env.CancelWorkflow()
}

// finds adds a finding for the triage. The other passes have work at each firing.
func (w *passWorld) finds() {
	if w.pass.Name != schedules.PassIntsecTriage {
		return
	}
	n := int64(len(w.findings) + 1)
	w.findings = append(w.findings, &passFinding{id: n, key: fmt.Sprintf("sast/%d", 100+n), keyed: map[string]string{}})
	w.note("tracker: finding %d", n)
}

// sweeps runs the sweep of another pass. The time d is between its first read
// of the grants and the rest.
func (w *passWorld) sweeps(d time.Duration) {
	if w.finish != nil {
		return
	}
	next, stop := iter.Pull(func(yield func(bool) bool) {
		w.pause = func() { yield(true) }
		out, err := w.sweeper().Sweep(context.Background(), schedules.OrphanSweepInput{Atespaces: []string{w.pass.Atespace}})
		w.note("sweep: deletes %d actors (error: %v)", out.OrphansDeleted, err)
	})
	goesOn := func() {
		w.sweeping = true
		next()
		w.sweeping, w.pause = false, nil
	}
	w.note("sweep: starts")
	goesOn()
	w.finish = func() {
		goesOn()
		stop()
	}
	if w.open {
		w.after(d, w.endSweep)
	} else {
		w.endSweep()
	}
}

func (w *passWorld) endSweep() {
	if finish := w.finish; finish != nil {
		w.finish = nil
		finish()
	}
}

func (w *passWorld) sweeper() *schedules.OrphanSweeper {
	return &schedules.OrphanSweeper{ATEClient: w, Grants: w, Now: w.now}
}

// deletes removes a finding from the tracker.
func (w *passWorld) deletes(f *passFinding) {
	w.note("person: deletes finding %d", f.id)
	f.deleted = true
}

// --- The schedule in Temporal (schedules.ScheduleClient). -------------------

// oldSchedule is the schedule that an older chart wrote.
func oldSchedule(pass schedules.PassSpec) *client.Schedule {
	return &client.Schedule{
		Spec:   &client.ScheduleSpec{CronExpressions: []string{"59 23 31 12 *"}},
		Action: &client.ScheduleWorkflowAction{ID: pass.WorkflowIDPrefix(), Args: []any{schedules.ScheduleWorkflowArg{PassName: "old"}}},
		Policy: &client.SchedulePolicies{Overlap: enumspb.SCHEDULE_OVERLAP_POLICY_ALLOW_ALL},
		State:  &client.ScheduleState{Note: "Managed by Factory v2 ReconcileSchedules (pass=old)"},
	}
}

func (w *passWorld) GetHandle(context.Context, string) schedules.ScheduleHandle { return w }

func (w *passWorld) Create(_ context.Context, o client.ScheduleOptions) (schedules.ScheduleHandle, error) {
	w.schedule = &client.Schedule{
		Spec: &o.Spec, Action: o.Action, Policy: &client.SchedulePolicies{Overlap: o.Overlap},
		State: &client.ScheduleState{Paused: o.Paused, Note: o.Note},
	}
	return w, nil
}

func (w *passWorld) Describe(context.Context) (*client.ScheduleDescription, error) {
	if w.schedule == nil {
		return nil, serviceerror.NewNotFound("no schedule")
	}
	return &client.ScheduleDescription{Schedule: *w.schedule}, nil
}

func (w *passWorld) Delete(context.Context) error {
	if w.schedule == nil {
		return serviceerror.NewNotFound("no schedule")
	}
	w.schedule = nil
	return nil
}

func (w *passWorld) Update(ctx context.Context, o client.ScheduleUpdateOptions) error {
	desc, err := w.Describe(ctx)
	if err != nil {
		return err
	}
	upd, err := o.DoUpdate(client.ScheduleUpdateInput{Description: *desc})
	if err == nil {
		w.schedule = upd.Schedule
	}
	return err
}

// --- Agent Substrate (ateapi.ControlClient). ---------------------------------

// asks is a call of the run, or of the sweep of another pass.
func (w *passWorld) asks(call string, effect func() error) error {
	switch {
	case !w.sweeping:
		return w.call(call, effect)
	case w.outage(call) > 0:
		return errDown
	}
	return effect()
}

func (w *passWorld) byActor(ref *ateapi.ObjectRef) (*passTurn, error) {
	for _, t := range w.turns {
		if t.name == ref.GetName() && t.actor != nil {
			return t, nil
		}
	}
	return nil, status.Error(codes.NotFound, "no actor")
}

func (w *passWorld) CreateActor(_ context.Context, in *ateapi.CreateActorRequest, _ ...grpc.CallOption) (*ateapi.Actor, error) {
	var out *ateapi.Actor
	err := w.asks("ate.create", func() error {
		meta := in.GetActor().GetMetadata()
		if _, err := w.byActor(&ateapi.ObjectRef{Name: meta.GetName()}); err == nil {
			return status.Error(codes.AlreadyExists, "the actor exists")
		}
		w.calls["uid"]++
		out = &ateapi.Actor{Status: &ateapi.ActorStatus{State: ateapi.ActorState_ACTOR_STATE_SUSPENDED}, Metadata: &ateapi.ResourceMetadata{
			Atespace: meta.GetAtespace(), Name: meta.GetName(), Uid: fmt.Sprintf("uid-%d", w.calls["uid"]), CreateTime: timestamppb.New(w.now()),
		}}
		for _, t := range w.turns {
			if t.name == meta.GetName() {
				t.actor = out
				return nil
			}
		}
		return status.Error(codes.PermissionDenied, "the actor has no grant")
	})
	return out, err
}

func (w *passWorld) GetActor(_ context.Context, in *ateapi.GetActorRequest, _ ...grpc.CallOption) (*ateapi.Actor, error) {
	var out *ateapi.Actor
	err := w.asks("ate.get", func() error {
		t, err := w.byActor(in.GetActor())
		if err == nil {
			out = t.actor
		}
		return err
	})
	if err != nil && w.pc == "delete" && w.turn != nil {
		w.turn.freed = true // a delete without the UID reads it first
	}
	return out, err
}

func (w *passWorld) CreateActorEgressPolicy(_ context.Context, in *ateapi.CreateActorEgressPolicyRequest, _ ...grpc.CallOption) (*ateapi.EgressPolicy, error) {
	return &ateapi.EgressPolicy{}, w.asks("ate.policy", func() error {
		t, err := w.byActor(in.GetActor())
		if err == nil && t.egress {
			err = status.Error(codes.AlreadyExists, "the actor has its policy")
		} else if err == nil {
			t.egress = true
		}
		return err
	})
}

func (w *passWorld) ResumeActor(_ context.Context, in *ateapi.ResumeActorRequest, _ ...grpc.CallOption) (*ateapi.ResumeActorResponse, error) {
	return &ateapi.ResumeActorResponse{Resumed: true}, w.asks("ate.resume", func() error {
		t, err := w.byActor(in.GetActor())
		if err != nil || t.placed {
			return err
		}
		if t.actor.GetStatus().GetState() == ateapi.ActorState_ACTOR_STATE_CRASHED {
			w.rest = 100 * time.Hour
			return status.Error(codes.FailedPrecondition, "the actor is crashed")
		}
		busy := w.until["pool"].Sub(w.now())
		if slices.ContainsFunc(w.turns, func(o *passTurn) bool { return o.actor != nil && o.placed }) {
			busy = max(busy, time.Hour) // until a sweep deletes that actor
		}
		if busy > 0 {
			w.rest = busy
			return status.Error(codes.ResourceExhausted, "the pool has no free worker")
		}
		return w.works(t)
	})
}

func (w *passWorld) DeleteActor(_ context.Context, in *ateapi.DeleteActorRequest, _ ...grpc.CallOption) (*ateapi.Actor, error) {
	if t := w.turn; t != nil && !w.sweeping && w.pc == "delete" && t.name == in.GetActor().GetName() {
		t.freed = true
	}
	return &ateapi.Actor{}, w.asks("ate.delete", func() error {
		t, err := w.byActor(in.GetActor())
		if err != nil {
			return err
		}
		if in.GetOptions().GetUid() != t.actor.GetMetadata().GetUid() {
			return status.Error(codes.FailedPrecondition, "another actor has the name")
		}
		if t == w.turn && !t.ended && !t.freed && !w.stuck {
			w.broken("TurnKept: a sweep deletes the actor of the turn, and the run waits for %s", w.pc)
		}
		t.actor, t.placed = nil, false
		return nil
	})
}

func (w *passWorld) ListActors(context.Context, *ateapi.ListActorsRequest, ...grpc.CallOption) (*ateapi.ListActorsResponse, error) {
	if w.sweeping && w.pause != nil {
		w.pause()
	}
	out := &ateapi.ListActorsResponse{}
	return out, w.asks("ate.list", func() error {
		for _, t := range w.turns {
			if t.actor != nil {
				out.Actors = append(out.Actors, t.actor)
			}
		}
		return nil
	})
}

// --- factory-artifacts, as projects/factory/v2/artifacts/store does it. -----

func (w *passWorld) row(id string) *passTurn {
	for _, t := range w.turns {
		if t.id == id {
			return t
		}
	}
	return nil
}

func (w *passWorld) ListActiveGrants(_ context.Context, atespace string) ([]schedules.ActiveGrant, error) {
	var out []schedules.ActiveGrant
	err := w.asks("artifacts.list", func() error {
		for _, t := range w.turns {
			if t.live(w.now()) {
				g := schedules.ActiveGrant{TurnID: t.id, Atespace: atespace, ActorName: t.name, State: t.state}
				if t.state == "active" {
					g.ActorUID = t.actor.GetMetadata().GetUid()
				}
				out = append(out, g)
			}
		}
		return nil
	})
	return out, err
}

// RoundTrip answers a request on the goroutine of the activity.
func (w *passWorld) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := req.Context().Err(); err != nil {
		return nil, err
	}
	if t := w.turn; t != nil && w.pc == "revoke" && req.URL.Path == "/internal/v1/grants/"+t.id+"/revoke" {
		t.revoked = true
	}
	rec := httptest.NewRecorder()
	if req.Body == nil {
		req.Body = http.NoBody
	}
	w.mux.ServeHTTP(rec, req)
	return rec.Result(), nil
}

func (w *passWorld) routes() *http.ServeMux {
	const inactive = httpStatus(http.StatusConflict)
	mux := http.NewServeMux()
	serve := func(route, call string, answer func(*http.Request, *passTurn) (any, error)) {
		mux.HandleFunc(route, func(rw http.ResponseWriter, req *http.Request) {
			var out any
			err := w.asks(call, func() (err error) {
				t := w.row(req.PathValue("turn"))
				if req.PathValue("turn") != "" && t == nil {
					return httpStatus(http.StatusNotFound)
				}
				out, err = answer(req, t)
				return err
			})
			if raw, ok := out.([]byte); ok && err == nil {
				_, _ = rw.Write(raw)
				return
			}
			if err != nil {
				code := httpStatus(http.StatusBadGateway)
				_ = errors.As(err, &code)
				http.Error(rw, err.Error(), int(code))
				return
			}
			_ = json.NewEncoder(rw).Encode(out)
		})
	}
	serve("POST /internal/v1/grants/reserve", "artifacts.reserve", func(req *http.Request, _ *passTurn) (any, error) {
		var in struct {
			TurnID           string `json:"turn_id"`
			ActorName        string `json:"actor_name"`
			TurnSeq          int    `json:"turn_seq"`
			ExpiresInSeconds int64  `json:"expires_in_seconds"`
			Assignment       activities.TurnAssignment
		}
		if err := json.NewDecoder(req.Body).Decode(&in); err != nil {
			return nil, httpStatus(http.StatusBadRequest)
		}
		t := w.row(in.TurnID)
		if t == nil {
			life := time.Duration(cmp.Or(in.ExpiresInSeconds, 3600)) * time.Second
			t = &passTurn{
				id: in.TurnID, name: in.ActorName, state: "reserved", expires: w.now().Add(min(life, 24*time.Hour)),
				files: in.Assignment.TargetFiles, inputs: map[string]string{},
			}
			w.turns = append(w.turns, t)
			w.assigned(t, in.TurnSeq)
		}
		w.turn = t
		return obj{"turn_id": t.id, "actor_name": t.name}, nil
	})
	serve("PUT /internal/v1/grants/{turn}/inputs/{name}", "artifacts.put", func(req *http.Request, t *passTurn) (any, error) {
		data, err := io.ReadAll(req.Body)
		name := req.PathValue("name")
		if old, ok := t.inputs[name]; ok && old != string(data) || !ok && (t.state != "reserved" || !t.live(w.now())) {
			return nil, inactive
		}
		t.inputs[name] = string(data)
		return obj{}, err
	})
	serve("POST /internal/v1/grants/{turn}/activate", "artifacts.activate", func(req *http.Request, t *passTurn) (any, error) {
		var in struct {
			UID string `json:"actor_uid"`
		}
		err := json.NewDecoder(req.Body).Decode(&in)
		if !t.live(w.now()) || in.UID != t.actor.GetMetadata().GetUid() {
			return nil, inactive
		}
		t.state = "active"
		return obj{}, err
	})
	serve("POST /internal/v1/grants/{turn}/revoke", "artifacts.revoke", func(req *http.Request, t *passTurn) (any, error) {
		var in struct{ Reason string }
		err := json.NewDecoder(req.Body).Decode(&in)
		if t.paid != (in.Reason == "completed") {
			w.broken("RunKept: the run revokes a grant with the reason %q, and it has the bundle: %t", in.Reason, t.paid)
		}
		t.state = "revoked"
		return obj{}, err
	})
	serve("GET /internal/v1/grants/{turn}", "artifacts.grant", func(_ *http.Request, t *passTurn) (any, error) {
		return obj{
			"grant": obj{"turn_id": t.id, "state": t.state}, "committed": t.sum != "", "outcome": "succeeded",
			"manifest_key": t.id + "/manifest.json", "manifest_sha256": t.sum,
		}, nil
	})
	serve("GET /internal/v1/turns/{turn}/blobs/{name}", "artifacts.get", func(req *http.Request, t *passTurn) (any, error) {
		data, ok := w.blob[t.id+"/"+req.PathValue("name")]
		if !ok {
			return nil, httpStatus(http.StatusNotFound)
		}
		return data, nil
	})
	return mux
}

// assigned checks the assignment of a new turn.
func (w *passWorld) assigned(t *passTurn, seq int) {
	if seq > w.pass.MaxTurns {
		w.broken("TurnsBounded: turn %d of a pass with %d turns", seq, w.pass.MaxTurns)
	}
	for _, f := range w.findings {
		if slices.Contains(t.files, f.key) && f.recorded() {
			w.broken("OneTicket: a turn works on finding %d, which has its record", f.id)
		}
	}
}

// --- The model. --------------------------------------------------------------

// works starts the model of a turn, in the worker of the pool.
func (w *passWorld) works(t *passTurn) error {
	w.models++
	result, work := w.model(w.models)
	t.result = result
	if result == "crashes" {
		w.crashes(t)
		return status.Error(codes.Internal, "the node has no space for the image")
	}
	if t.state != "active" || !t.egress || t.inputs["prompt.md"] == "" {
		w.broken("TurnKept: the model starts with a grant that is %s, egress: %t, inputs: %d", t.state, t.egress, len(t.inputs))
	}
	if left := t.expires.Sub(w.now()); left < time.Duration(w.pass.MaxTurnSeconds)*time.Second {
		w.broken("TurnKept: the model starts with a grant for %s", left)
	}
	t.actor.Status.State = ateapi.ActorState_ACTOR_STATE_RUNNING
	t.placed, t.ends = true, w.now().Add(work)
	if result == "hangs" {
		t.ends = w.now().Add(100 * time.Hour)
	}
	w.note("model: turn %d works for %s", w.models, t.ends.Sub(w.now()))
	w.step(t.ends.Sub(w.now()), func() { w.finishes(t) })
	return nil
}

// crashes ends the actor of a turn, and frees its worker.
func (w *passWorld) crashes(t *passTurn) {
	w.note("ate: the actor of turn %d crashes", w.models)
	t.actor.Status.State = ateapi.ActorState_ACTOR_STATE_CRASHED
	t.over, t.ended, t.placed = w.now(), true, false
}

// finishes commits the bundle of a turn, and ends its process. Agent Substrate
// goes on with the actor.
func (w *passWorld) finishes(t *passTurn) {
	if t.actor == nil || t.ended {
		return
	}
	switch t.result {
	case "evicted":
		w.crashes(t)
		return
	case "revoked":
		w.note("person: revokes the grant of turn %d", w.models)
		t.state, t.revoked, t.over, t.ended = "revoked", true, w.now(), true
		return
	}
	if rest := w.outage("artifacts"); rest > 0 && t.result != "fails" {
		t.ends = w.now().Add(rest)
		w.step(rest, func() { w.finishes(t) })
		return
	}
	w.note("model: the turn ends with %q", t.result)
	t.ended = true
	if t.result == "fails" {
		return
	}
	if !t.live(w.now()) {
		if !t.revoked {
			w.broken("TurnKept: the model commits its bundle, and the grant is over since %s", t.expires)
		}
		return
	}
	t.state = "committed"
	w.commits(t)
	w.reaches("commit")
}

// commits writes the bundle of a turn: a verdict for each finding in its input.
// The report of a bad bundle is not complete, or its manifest is not the one of
// the commit (FACT-10).
func (w *passWorld) commits(t *passTurn) {
	coverage := intsec.CoverageReport{Status: "complete"}
	verdicts := []intsec.TriageVerdict{}
	bad := map[bool]int{true: 1 + w.models%3}[t.result == "bad"]
	for _, f := range w.findings {
		if !strings.Contains(t.inputs["findings.json"], `"`+f.key+`"`) || bad == 1 && len(t.files) == len(verdicts)+1 {
			continue
		}
		if slices.Contains(t.files, f.key) {
			coverage.InspectedFiles = append(coverage.InspectedFiles, f.key)
		}
		v := intsec.TriageVerdict{Issue: f.id, Verdict: w.verdict(w.models), Note: "Checked."}
		switch v.Verdict {
		case intsec.VerdictReal:
			v.Title = "Harden the request parser"
		case intsec.VerdictFalsePositive:
			v.Reason = "false_positive"
		}
		verdicts = append(verdicts, v)
	}
	if bad == 2 || bad == 1 && len(t.files) == 0 {
		coverage.Status = "partial"
	}
	manifest := intsec.BundleManifest{TurnID: t.id}
	for _, f := range []struct {
		name string
		body any
	}{
		{"coverage.json", coverage},
		{"result.json", intsec.TurnResult{TurnID: t.id, FinalText: intsec.ResultLinePrefix + string(w.json(obj{"verdicts": verdicts}))}},
	} {
		data := w.json(f.body)
		w.blob[t.id+"/"+f.name] = data
		manifest.Artifacts = append(manifest.Artifacts, intsec.BundleArtifact{
			Name: f.name, SHA256: fmt.Sprintf("%x", sha256.Sum256(data)), Size: int64(len(data)),
		})
	}
	data := w.json(manifest)
	t.sum = fmt.Sprintf("%x", sha256.Sum256(data))
	if bad == 3 {
		data = append(data, '\n')
	}
	w.blob[t.id+"/manifest.json"] = data
}

func (w *passWorld) json(v any) []byte {
	data, err := json.Marshal(v)
	if err != nil {
		w.t.Fatal(err)
	}
	return data
}

// --- The trackers, and the backend of the passes in the factory domain. ------

func (w *passWorld) finding(id int64) *passFinding { return w.findings[id-1] }

func (w *passWorld) issue(f *passFinding) intsec.PrivateIntsecIssue {
	return intsec.PrivateIntsecIssue{
		ID: f.id, Identifier: fmt.Sprintf("INTSEC-%d", f.id), Comments: slices.Clone(f.comments),
		Description: fmt.Sprintf("Semgrep finding ID: %s\n\n    {\"rule\":\"rule-%d\"}\n", f.key, f.id),
	}
}

func (w *passWorld) ListOpenSyncIssues(context.Context, string, string) ([]intsec.PrivateIntsecIssue, error) {
	var out []intsec.PrivateIntsecIssue
	err := w.asks("tracker.list", func() error {
		for _, f := range w.findings {
			if !f.deleted {
				out = append(out, w.issue(f))
			}
		}
		return nil
	})
	return out, err
}

func (w *passWorld) GetIssue(_ context.Context, id int64) (out *intsec.PrivateIntsecIssue, err error) {
	return out, w.asks("tracker.get", func() error {
		if f := w.finding(id); !f.deleted {
			issue := w.issue(f)
			out = &issue
		}
		return nil
	})
}

// writes is an effect of a bundle outside the factory.
func (w *passWorld) writes(call string, effect func() error) error {
	if w.turn.result != "good" {
		w.broken("RejectHasNoEffect: %s for a bundle that is %s", call, w.turn.result)
	}
	return w.asks(call, effect)
}

var passRefRE = regexp.MustCompile(` ref=(\S+)`)

// PostComment takes a comment once for each key.
func (w *passWorld) PostComment(_ context.Context, id int64, key, body string) error {
	return w.writes("tracker.comment", func() error {
		f := w.finding(id)
		old, ok := f.keyed[key]
		switch {
		case f.refused:
			return conflict.WrapHTTPStatus(http.StatusUnprocessableEntity, "tracker", "no such state")
		case ok && old != body:
			return conflict.WrapHTTPStatus(http.StatusConflict, "tracker", "the key has another comment")
		case ok:
			return nil
		}
		f.keyed[key] = body
		if m := passRefRE.FindStringSubmatch(body); m != nil {
			w.refs[m[1]] = f
		}
		f.comments = append(f.comments, body)
		return nil
	})
}

func (w *passWorld) AddLabel(context.Context, int64, string) error {
	return w.writes("tracker.label", func() error { return nil })
}

func (w *passWorld) FindByRef(_ context.Context, _, ref string) (string, error) {
	var out string
	err := w.asks("tracker.find", func() error {
		if f := w.refs[ref]; f != nil && w.calls["ticket "+ref] > 0 {
			out = "HOME-" + ref
		}
		return nil
	})
	return out, err
}

func (w *passWorld) CreateNeutralIssue(_ context.Context, ticket intsec.NeutralHomeTicket) (string, error) {
	return "HOME-" + ticket.Ref, w.writes("tracker.file", func() error {
		f := w.refs[ticket.Ref]
		if f == nil {
			w.broken("OneTicket: a ticket has no intent on its finding")
			return nil
		}
		w.calls["ticket "+ticket.Ref]++
		if f.tickets++; f.tickets > 1 {
			w.broken("OneTicket: finding %d has %d tickets", f.id, f.tickets)
		}
		return nil
	})
}

func (w *passWorld) RecordAuditTurn(context.Context, string, *intsec.VerifiedIntsecBundle) (bool, int, error) {
	return w.count["reserve"]-w.first < w.audits, 1, w.writes("tracker.audit", func() error { return nil })
}

func (w *passWorld) Prepare(context.Context, schedules.PassSpec, schedules.PrepareAgentPassInput) (schedules.PrepareAgentPassResult, error) {
	out := schedules.PrepareAgentPassResult{Action: "run"}
	if !w.quota {
		out.Action = "skip"
	}
	return out, w.asks("tracker.quota", func() error { return nil })
}

func (w *passWorld) StageInputs(ctx context.Context, _ schedules.PassSpec, in schedules.StagePassInputsInput) (schedules.StagePassInputsResult, error) {
	_, _, err := w.store().PutInput(ctx, in.TurnID, "prompt.md", []byte("Do it."), "text/markdown")
	return schedules.StagePassInputsResult{}, err
}

func (w *passWorld) ApplyOutcome(ctx context.Context, _ schedules.PassSpec, in schedules.ApplyAgentPassInput) (schedules.ApplyAgentPassResult, error) {
	if _, err := w.store().GetBlob(ctx, in.TurnID, "manifest.json"); err != nil {
		return schedules.ApplyAgentPassResult{}, err
	}
	return schedules.ApplyAgentPassResult{Status: "completed"}, w.writes("tracker.proposals", func() error { return nil })
}

func (w *passWorld) store() *intsec.HTTPArtifactsStore {
	return &intsec.HTTPArtifactsStore{BaseURL: "http://" + intsec.ArtifactsServiceHostPrefix, HTTPClient: &http.Client{Transport: w}}
}

// --- Runs. -------------------------------------------------------------------

// scheduled checks the options of an activity that the environment ignores.
func (w *passWorld) scheduled(name string, o workflow.ActivityOptions) {
	step := passStep[name]
	switch step {
	case "sweep", "prepare", "revoke", "delete", "apply":
	default:
		if !o.WaitForCancellation {
			w.broken("WorkerFreed: the cleanup does not wait for the end of %s", name)
		}
	}
	// The environment writes 10 into the policy that the two cleanup calls share.
	if n := o.RetryPolicy.MaximumAttempts; n > 0 && step != "delete" {
		w.broken("RunKept: the run gives up %s after %d attempts", name, n)
	}
	if wait := o.RetryPolicy.MaximumInterval; wait == 0 || wait > time.Minute {
		w.broken("RunKept: the run waits up to %s for the next attempt of %s", wait, name)
	}
	if need := cmp.Or(passNeeds[step], 10*time.Second); min(o.StartToCloseTimeout, o.ScheduleToCloseTimeout) < need {
		w.broken("RunKept: an attempt of %s has %s of %s, and it needs %s", name, o.StartToCloseTimeout, o.ScheduleToCloseTimeout, need)
	}
}

// attempts runs one attempt of an activity.
func (w *passWorld) attempts(ctx context.Context, info *activity.Info, body func(context.Context) (any, error)) (any, error) {
	step := passStep[info.ActivityType.Name]
	w.rest = 0
	var out any
	var err error
	if step == "model" {
		out, err = w.polls(ctx, body)
	} else {
		out, err = body(ctx)
	}
	if w.hang == step {
		w.note("temporal: no worker can run the workflow")
		w.hang, w.stuck = "", true
		if w.limit == 0 {
			w.broken("EachRunEnds: the schedule has no limit for a run that is stuck")
			w.env.CancelWorkflow()
		}
		return nil, activity.ErrResultPending
	}
	if w.dies == step {
		// Temporal starts the next attempt when the heartbeat of this one is late,
		// or at its limit.
		w.dies = ""
		wait := cmp.Or(info.HeartbeatTimeout, info.StartToCloseTimeout)
		w.note("temporal: the worker of the attempt dies, and the next one starts %s later", wait)
		if wait > 5*time.Minute {
			w.broken("RunKept: the run waits %s for a worker that died", wait)
		}
		return nil, temporal.NewApplicationErrorWithOptions("the worker died", "Outage", temporal.ApplicationErrorOptions{NextRetryDelay: wait})
	}
	if d := w.late; d > 0 && err == nil {
		w.late, w.away = 0, w.now().Add(d)
		w.note("temporal: no worker runs the workflow for %s", d)
		token := info.TaskToken
		w.step(d, func() {
			for wait := range w.since {
				if wait != "reserve" { // the window of the turn goes on
					w.since[wait] = w.since[wait].Add(d)
				}
			}
			_ = w.env.CompleteActivity(token, out, nil)
		})
		return nil, activity.ErrResultPending
	}
	return out, w.later(info, err)
}

// polls asks once for the bundle of the turn. The clock of the environment
// stands still in a body, so the next poll is the next attempt.
func (w *passWorld) polls(ctx context.Context, body func(context.Context) (any, error)) (any, error) {
	poll, end := context.WithCancel(ctx)
	defer end()
	w.beat = end
	out, err := body(poll)
	w.beat = nil
	if poll.Err() == nil {
		return out, err
	}
	w.rest = max(w.rest, w.turn.ends.Sub(w.now())+time.Second)
	if t := w.turn; t.ended && t.sum == "" && t.over.IsZero() {
		w.rest = 2 * time.Hour // Agent Substrate does not say that the model ended
	}
	return nil, errors.New("the model works")
}

// later lets the run try again at the end of an outage. The environment starts
// 10 attempts at most, so six of them cover the window of the activity. It gives
// the time of the run to an activity that has no window.
func (w *passWorld) later(info *activity.Info, err error) error {
	window := info.ScheduleToCloseTimeout
	app, ok := err.(*temporal.ApplicationError)
	if err == nil || w.rest <= 0 || window >= 72*time.Hour || ok && app.NonRetryable() {
		return err
	}
	return temporal.NewApplicationErrorWithOptions(err.Error(), "Outage", temporal.ApplicationErrorOptions{
		Cause: err, NextRetryDelay: min(w.rest, window/6),
	})
}

// play fires the schedule until the pass has no work. The first firings have
// the steps of the trace.
func (w *passWorld) play(firings int) {
	w.rollsOut(false)
	for w.firings < firings+passCatchUp && w.violation == "" {
		w.clock = w.clock.Truncate(passFires).Add(passFires)
		if w.firings++; w.firings <= firings {
			w.reaches("firing")
		} else if w.good && !slices.ContainsFunc(w.findings, func(f *passFinding) bool { return !f.recorded() && !f.deleted }) {
			return
		} else {
			w.calms()
		}
		if !w.private() {
			w.sweeps(0) // the orphan-sweep pass runs every 2 minutes
		}
		if w.schedule.State.Paused {
			w.note("temporal: the schedule is paused")
			w.results = append(w.results, "paused 0")
			continue
		}
		w.fires()
	}
	w.broken("WorkGoesOn: %d firings without trouble, and the pass has work", passCatchUp)
}

// calms ends each trouble of the trace.
func (w *passWorld) calms() {
	clear(w.until)
	w.slip, w.onStep, w.onCall, w.hang, w.late, w.dies, w.quota = nil, nil, nil, "", 0, "", true
	for _, f := range w.findings {
		f.refused = false
	}
	w.model = func(int) (string, time.Duration) { return "good", 5 * time.Minute }
	if w.wish {
		w.pauses(false)
	}
	if w.schedule.State.Paused {
		w.rollsOut(false)
	}
}

// fires starts the run of a firing. No run is open then
// (SCHEDULE_OVERLAP_POLICY_SKIP).
func (w *passWorld) fires() {
	if w.schedule.Policy.Overlap != enumspb.SCHEDULE_OVERLAP_POLICY_SKIP || !slices.Equal(w.schedule.Spec.CronExpressions, []string{w.pass.Cron}) {
		w.broken("WorkGoesOn: the schedule has the policy %s and the times %q", w.schedule.Policy.Overlap, w.schedule.Spec.CronExpressions)
	}
	action := w.schedule.Action.(*client.ScheduleWorkflowAction)
	id := action.ID + "-" + w.clock.Format(time.RFC3339)
	w.note("temporal: starts %s", id)
	var in workflows.ScheduledPassInput
	if args, err := converter.GetDefaultDataConverter().ToPayloads(action.Args...); err != nil {
		w.t.Fatal(err)
	} else if err := converter.GetDefaultDataConverter().FromPayloads(args, &in); err != nil {
		w.t.Fatal(err)
	}
	w.limit, w.cancelled, w.good = action.WorkflowRunTimeout, time.Time{}, false
	w.first, w.paid, w.applies = w.count["reserve"], w.models, 0
	domain := intsec.DomainConfig{
		Namespace: intsec.Namespace, Atespace: intsec.Atespace, BundleBucket: intsec.BundleBucket,
		ArtifactsURL:  "http://" + intsec.ArtifactsServiceHostPrefix,
		IntsecProject: "INTSEC", HomeFixProject: "HOME", IntsecAgentKey: "key-1", HomeFixAgentKey: "key-2",
	}
	for {
		w.began, w.since, w.pc, w.turn, w.away = w.clock, map[string]time.Time{}, "", nil, time.Time{}
		w.gaveUp, w.stuck, w.due = "", false, nil
		for _, t := range w.turns {
			if w.private() && t.actor != nil && !t.live(w.clock) {
				w.due = t
			}
		}
		env := w.newEnv(w.start)
		w.open = true
		env.RegisterWorkflow(workflows.ScheduledPassWorkflow)
		env.RegisterActivity(&schedules.PassActivities{AgentBackend: w})
		env.RegisterActivity(&intsec.RunnerActivities{Domain: domain, Runner: w.runner.(*activities.RunnerActivities), OrphanSweeper: w.sweeper()})
		env.RegisterActivity(&intsec.ApplyActivities{
			Domain: domain, Artifacts: w.store(), IntsecStore: w, HomeFixes: w, AuditStore: w,
		})
		env.SetOnActivityCompletedListener(func(info *activity.Info, _ converter.EncodedValue, err error) {
			if !errors.Is(err, activity.ErrResultPending) {
				w.locked(func() { w.answered(passStep[info.ActivityType.Name], err) })
			}
		})
		env.SetStartWorkflowOptions(client.StartWorkflowOptions{ID: id})
		if w.limit > 0 {
			env.SetWorkflowRunTimeout(w.limit)
		}
		err := w.runs(workflows.ScheduledPassWorkflow, in)
		w.open = false
		w.endSweep()
		var next *workflow.ContinueAsNewError
		if !errors.As(err, &next) {
			w.ends(err)
			return
		}
		w.note("run: continues as new")
		w.settles()
		in = workflows.ScheduledPassInput{}
		if err := converter.GetDefaultDataConverter().FromPayloads(next.Input, &in); err != nil {
			w.t.Fatalf("continue-as-new input: %v", err)
		}
	}
}

// start runs before each attempt of an activity.
func (w *passWorld) start(name string, attempt int) {
	step := passStep[name]
	if step == "apply" && attempt > 1 && !w.turn.freed {
		w.broken("WorkerFreed: the run waits for the apply worker, and the turn has its actor")
	}
	if attempt > 1 {
		return
	}
	if waited := w.now().Sub(w.since["revoke"]); step == "apply" && w.turn.freed && waited > passFreed {
		w.broken("WorkerFreed: the bundle waits %s for the cleanup", waited)
	}
	w.pc, w.since[step] = step, w.now()
	t, stops := w.turn, !w.cancelled.IsZero() && w.now().Sub(w.cancelled) > time.Minute
	switch step {
	case "sweep":
		w.due = nil
	case "prepare":
		if w.due != nil && w.due.actor != nil {
			w.broken("OrphanSwept: the run prepares its turn, and did not try to delete the actor of %s", w.due.id)
		}
	case "model":
		if stops {
			w.broken("CancelStops: the run waits for a model %s after the cancel", w.now().Sub(w.cancelled))
		}
	case "revoke":
		if stops && (t == nil || !t.paid) {
			w.broken("CancelStops: the run stops its turn %s after the cancel", w.now().Sub(w.cancelled))
		}
		if t != nil && !t.over.IsZero() {
			over := slices.MaxFunc([]time.Time{t.over, w.until["ate"], w.until["artifacts"], w.away}, time.Time.Compare)
			if waited := w.now().Sub(over); waited > time.Minute {
				w.broken("TurnsBounded: the run waits %s for a turn that is over", waited)
			}
		}
	}
	w.reaches(step)
}

// reaches counts an event of the run, and runs its step of the trace.
func (w *passWorld) reaches(event string) {
	w.count[event]++
	if w.onStep != nil {
		w.onStep(event, w.count[event])
	}
}

// answered runs when the run gets the result of an activity. The run may give up
// after an outage that is longer than its window, and after a turn that gave no
// good bundle.
func (w *passWorld) answered(step string, err error) {
	t, waited, patience := w.turn, w.now().Sub(w.since[step]), passSetupPatience
	switch step {
	case "prepare":
		patience = passApplyPatience
	case "model":
		limit := time.Duration(w.pass.MaxTurnSeconds) * time.Second
		if waited > limit+passUpload {
			w.broken("TurnsBounded: a turn of %s takes %s", limit, waited)
		}
		t.paid, patience = err == nil, (limit+passUpload)*5/6
	case "sweep", "revoke", "delete":
		patience = passCleanupPatience
	case "apply":
		t.applied, patience = err == nil, passApplyPatience
	default:
		// The run starts no step after the window of the turn.
		if waited = w.now().Sub(w.since["reserve"]); waited >= patience {
			w.gaveUp = step
		}
	}
	if err == nil {
		if step == "apply" {
			w.applies++
		}
		return
	}
	w.note("run: %s fails after %s", step, waited)
	switch {
	case step == "sweep" || step == "revoke" || step == "delete":
		if waited < patience {
			w.broken("RunKept: the run gives up its cleanup after %s", waited)
		}
	case waited >= patience || t != nil && t.result != "" && t.result != "good":
		w.gaveUp = step
	case step == "apply" && slices.ContainsFunc(w.findings, func(f *passFinding) bool { return f.refused }):
		w.gaveUp = "refused"
	}
}

// settles checks the end of a turn.
func (w *passWorld) settles() {
	t := w.turn
	if t == nil {
		return
	}
	if t.live(w.clock) && !t.revoked || t.actor != nil && !t.freed {
		w.broken("WorkerFreed: the run ends, and did not try to free the worker of %s", t.id)
	}
	if !t.paid || t.result != "good" || w.gaveUp == "apply" {
		return
	}
	if !t.applied && w.gaveUp != "refused" {
		w.broken("PaidIsApplied: the run ends, and did not apply the bundle of %s", t.id)
	}
	for _, f := range w.findings {
		if slices.Contains(t.files, f.key) && !f.recorded() && !f.refused && !f.deleted {
			w.broken("PaidIsApplied: the run ends, and finding %d has no record", f.id)
		}
	}
}

// ends checks the end of a firing.
func (w *passWorld) ends(err error) {
	var out workflows.ScheduledPassResult
	if err == nil {
		err = w.env.GetWorkflowResult(&out)
	}
	w.note("run: ends with %q (error: %v)", out.Status, err)
	switch {
	case w.stuck:
		out.Status = "stuck"
	case err != nil:
		out.Status = "failed"
	}
	w.results = append(w.results, fmt.Sprintf("%s %d", out.Status, w.models-w.paid))
	stopped := !w.cancelled.IsZero() && w.clock.Sub(w.cancelled) > time.Second
	switch {
	case w.stuck:
		return
	case w.limit > 0 && w.clock.Sub(w.began) >= w.limit:
		w.broken("EachRunEnds: the limit of the schedule ends a run that works")
	case err != nil && w.gaveUp == "":
		w.broken("RunKept: the run fails: %v", err)
	case err == nil && out.TurnsRun != w.applies:
		w.broken("RunKept: the run tells of %d turns, and it applied %d", out.TurnsRun, w.applies)
	case stopped && err == nil && out.Status != "cancelled" && (w.turn == nil || !w.turn.paid):
		w.broken("CancelStops: the cancelled run ends with %q", out.Status)
	}
	w.settles()
	w.good = err == nil && w.cancelled.IsZero()
}
