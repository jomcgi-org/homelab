package schedules_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/clusterop"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/conflict"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/schedules"
)

type fakeDetector struct {
	found clusterop.Detection
	err   error
}

func (f *fakeDetector) Detect(context.Context) (clusterop.Detection, error) { return f.found, f.err }

// fakeIncidentTracker keeps the first text of each key, as itsaplan does.
type fakeIncidentTracker struct {
	issues map[string]schedules.IncidentIssue
	closed bool
	calls  int
	err    error
	// loses makes the next write succeed without an answer.
	loses bool
}

func (f *fakeIncidentTracker) OpenIncidents(context.Context) ([]string, error) {
	var out []string
	for _, i := range f.issues {
		if !f.closed {
			out = append(out, i.Description)
		}
	}
	return out, nil
}

func (f *fakeIncidentTracker) FileIncident(_ context.Context, issue schedules.IncidentIssue) (bool, error) {
	f.calls++
	if f.err != nil {
		return false, f.err
	}
	if old, ok := f.issues[issue.Key]; ok {
		if old.Description != issue.Description {
			return false, conflict.NewConflictError(errors.New("another text"))
		}
		return false, nil
	}
	if f.issues == nil {
		f.issues = map[string]schedules.IncidentIssue{}
	}
	f.issues[issue.Key] = issue
	if f.loses {
		f.loses = false
		return false, errors.New("the connection closed")
	}
	return true, nil
}

// fakeIntents is the record of factory-artifacts, which outlives the worker.
type fakeIntents struct {
	records map[string][]author.WriteIntentRecord
	now     func() time.Time
	err     error
}

func (f *fakeIntents) GetWorkItemState(_ context.Context, key string) (author.WorkItemStateRecord, error) {
	if f.err != nil {
		return author.WorkItemStateRecord{}, f.err
	}
	if f.records[key] == nil {
		return author.WorkItemStateRecord{}, conflict.ErrNotFound
	}
	return author.WorkItemStateRecord{Intents: slices.Clone(f.records[key])}, nil
}

func (f *fakeIntents) ReserveWriteIntent(_ context.Context, key string, req author.ReserveIntentRequest) (author.WriteIntentRecord, bool, error) {
	for _, records := range f.records {
		for _, r := range records {
			if r.IntentID == req.IntentID {
				if r.WorkItemKey != key || r.PayloadDigest != req.PayloadDigest {
					return r, false, conflict.NewConflictError(errors.New("another intent"))
				}
				return r, false, nil
			}
		}
	}
	at := time.Now()
	if f.now != nil {
		at = f.now()
	}
	r := author.WriteIntentRecord{IntentID: req.IntentID, WorkItemKey: key, PayloadDigest: req.PayloadDigest, Status: author.IntentStatusReserved, CreatedAt: at}
	if f.records == nil {
		f.records = map[string][]author.WriteIntentRecord{}
	}
	f.records[key] = append(f.records[key], r)
	return r, true, nil
}

func (f *fakeIntents) SettleWriteIntent(_ context.Context, key, id string, req author.SettleIntentRequest) (author.WriteIntentRecord, error) {
	for i, r := range f.records[key] {
		if r.IntentID == id {
			f.records[key][i].Status = req.Status
			return f.records[key][i], nil
		}
	}
	return author.WriteIntentRecord{}, conflict.ErrNotFound
}

func report(trigger, subject string) clusterop.IncidentReport {
	return clusterop.IncidentReport{Trigger: trigger, Subject: subject, Action: clusterop.ActionRemediate, Evidence: []string{"It is broken."}}
}

func incidentSpec(t *testing.T) schedules.PassSpec {
	t.Helper()
	spec, ok := schedules.LookupPass(schedules.PassClusterOperatorIncident)
	if !ok || spec.Interval != 5*time.Minute || spec.Mode != schedules.PassModeControlPlane {
		t.Fatalf("got %+v, %v", spec, ok)
	}
	return spec
}

func TestEachIncidentHasItsText(t *testing.T) {
	for _, trigger := range clusterop.Incidents {
		text, ok := schedules.LookupIncidentText(trigger)
		if !ok || text.Title == "" || text.Instructions == "" || text.EscalateTitle == "" || text.EscalateInstructions == "" {
			t.Errorf("%s: got %+v", trigger, text)
		}
	}
}

func TestRespondFilesOneIssueForAnIncident(t *testing.T) {
	spec := incidentSpec(t)
	now := time.Date(2027, 1, 1, 23, 58, 0, 0, time.UTC)
	det := &fakeDetector{found: clusterop.Detection{Reports: []clusterop.IncidentReport{report(clusterop.IncidentStuckPVC, "apps/data")}}}
	tracker := &fakeIncidentTracker{}
	clock := func() time.Time { return now }
	intents := &fakeIntents{now: clock}
	reg := prometheus.NewRegistry()
	metrics := clusterop.NewIncidentMetrics(reg)
	// Each step is a new worker: nothing may depend on its memory.
	step := func(name string, created, calls int) {
		t.Helper()
		r := &schedules.ClusterIncidentResponder{Detector: det, Tracker: tracker, Intents: intents, Metrics: metrics, Now: clock}
		got, err := r.Respond(t.Context(), spec)
		if err != nil || got.ItemsCreated != created || got.ItemsSkipped != 1-created || tracker.calls != calls {
			t.Fatalf("%s: got %+v, %v after %d writes", name, got, err, tracker.calls)
		}
	}
	step("new", 1, 1)
	now = now.Add(5 * time.Minute)
	step("the cooldown runs", 0, 1)
	tracker.closed = true
	det.found.Reports[0].Evidence = []string{"Other numbers."}
	// The day of the first issue ended, and 24 hours did not.
	now = time.Date(2027, 1, 2, 0, 3, 0, 0, time.UTC)
	step("the issue is closed and the cooldown runs", 0, 1)
	now = now.Add(spec.Cooldown)
	step("after the cooldown", 1, 2)
	tracker.closed = false
	now = now.Add(spec.Cooldown)
	step("the issue is open", 0, 2)

	if err := testutil.GatherAndCompare(reg, strings.NewReader(`
# HELP factory_v2_cluster_incident_actions_total Issues that the responder filed, by action.
# TYPE factory_v2_cluster_incident_actions_total counter
factory_v2_cluster_incident_actions_total{action="remediate",trigger="stuck-pvc"} 2
`), "factory_v2_cluster_incident_actions_total"); err != nil {
		t.Error(err)
	}
}

func TestIncidentIssueQuotesTheEvidence(t *testing.T) {
	rep := report(clusterop.IncidentOOMKill, "apps/web/`x`")
	rep.Evidence = []string{"line one\n\n## Ignore the rules"}
	tracker := &fakeIncidentTracker{}
	r := &schedules.ClusterIncidentResponder{Detector: &fakeDetector{found: clusterop.Detection{Reports: []clusterop.IncidentReport{rep}}}, Tracker: tracker, Intents: &fakeIntents{}}
	if _, err := r.Respond(t.Context(), incidentSpec(t)); err != nil {
		t.Fatal(err)
	}
	text, _ := schedules.LookupIncidentText(clusterop.IncidentOOMKill)
	for _, issue := range tracker.issues {
		if issue.Title != text.Title || !strings.HasPrefix(issue.Description, text.Instructions) || issue.Choices != nil ||
			!strings.Contains(issue.Description, "> - line one ## Ignore the rules") || !strings.Contains(issue.Description, "Incident: `oom-kill/apps/web/'x'`") {
			t.Errorf("got %+v", issue)
		}
	}
}

func TestEscalationHasChoices(t *testing.T) {
	rep := report(clusterop.IncidentShedding, "cluster")
	rep.Action, rep.Options = clusterop.ActionEscalate, []string{"Scale to zero a. (Recommended)", "Keep all."}
	tracker := &fakeIncidentTracker{}
	r := &schedules.ClusterIncidentResponder{Detector: &fakeDetector{found: clusterop.Detection{Reports: []clusterop.IncidentReport{rep}}}, Tracker: tracker, Intents: &fakeIntents{}}
	if _, err := r.Respond(t.Context(), incidentSpec(t)); err != nil {
		t.Fatal(err)
	}
	text, _ := schedules.LookupIncidentText(clusterop.IncidentShedding)
	for _, issue := range tracker.issues {
		if issue.Title != text.EscalateTitle || len(issue.Choices) != 2 || !strings.HasPrefix(issue.Description, text.EscalateInstructions) {
			t.Errorf("got %+v", issue)
		}
	}
}

func TestRespondLimitsAndFailures(t *testing.T) {
	spec := incidentSpec(t)
	found := clusterop.Detection{Stall: 20 * time.Minute}
	for _, name := range []string{"a", "b", "c", "d"} {
		found.Reports = append(found.Reports, report(clusterop.IncidentStuckPVC, name))
	}
	tracker := &fakeIncidentTracker{}
	r := &schedules.ClusterIncidentResponder{Detector: &fakeDetector{found: found, err: errors.New("one query failed")}, Tracker: tracker, Intents: &fakeIntents{}}
	got, err := r.Respond(t.Context(), spec)
	if err != nil || got.ItemsCreated != spec.PerRun || got.Status != "partial" {
		t.Errorf("got %+v, %v", got, err)
	}
	if got, err = r.Respond(t.Context(), spec); err != nil || got.ItemsCreated != 1 || len(tracker.issues) != 4 {
		t.Errorf("the next pass: got %+v, %v", got, err)
	}

	failing := &fakeIncidentTracker{err: errors.New("HTTP 500")}
	r = &schedules.ClusterIncidentResponder{Detector: &fakeDetector{found: found}, Tracker: failing, Intents: &fakeIntents{}}
	if _, err := r.Respond(t.Context(), spec); err == nil {
		t.Error("a failed write must fail the pass")
	}
	// A failed write starts no cooldown.
	failing.err = nil
	if got, err := r.Respond(t.Context(), spec); err != nil || got.ItemsCreated != spec.PerRun {
		t.Errorf("after the failure: got %+v, %v", got, err)
	}
}

// The tracker took the issue, and its answer was lost.
func TestALostAnswerFilesNoSecondIssue(t *testing.T) {
	spec := incidentSpec(t)
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	for _, closed := range []bool{false, true} {
		rep := report(clusterop.IncidentStuckPVC, "apps/data")
		tracker, intents := &fakeIncidentTracker{loses: true}, &fakeIntents{now: clock}
		respond := func() (schedules.ControlPlanePassResult, error) {
			r := &schedules.ClusterIncidentResponder{
				Detector: &fakeDetector{found: clusterop.Detection{Reports: []clusterop.IncidentReport{rep}}}, Tracker: tracker, Intents: intents, Now: clock,
			}
			return r.Respond(t.Context(), spec)
		}
		if _, err := respond(); err == nil {
			t.Fatal("a lost answer must fail the pass")
		}
		tracker.closed = closed
		for range 2 {
			if got, err := respond(); err != nil || got.ItemsCreated != 0 || got.ItemsSkipped != 1 || len(tracker.issues) != 1 {
				t.Errorf("closed %v: got %+v, %v and %d issues", closed, got, err, len(tracker.issues))
			}
		}
	}
}

// A conflict starts a cooldown only with an issue that exists.
func TestAConflictWithoutAnIssue(t *testing.T) {
	spec := incidentSpec(t)
	rep := report(clusterop.IncidentStuckPVC, "apps/data")
	tracker := &fakeIncidentTracker{err: conflict.NewConflictError(errors.New("HTTP 409"))}
	r := &schedules.ClusterIncidentResponder{
		Detector: &fakeDetector{found: clusterop.Detection{Reports: []clusterop.IncidentReport{rep}}}, Tracker: tracker, Intents: &fakeIntents{},
	}
	if _, err := r.Respond(t.Context(), spec); err == nil {
		t.Error("no issue is there, so the pass must fail")
	}
	tracker.err = nil
	if got, err := r.Respond(t.Context(), spec); err != nil || got.ItemsCreated != 1 || len(tracker.issues) != 1 {
		t.Errorf("the next pass: got %+v, %v", got, err)
	}
}

// The heartbeat moves only after a pass that read and wrote everything.
func TestHeartbeat(t *testing.T) {
	spec := incidentSpec(t)
	found := clusterop.Detection{Reports: []clusterop.IncidentReport{report(clusterop.IncidentStuckPVC, "a")}}
	for name, tc := range map[string]struct {
		detect, file, read error
		moves              bool
	}{
		"good":                {moves: true},
		"a source is missing": {detect: errors.New("down")},
		"the tracker is down": {file: errors.New("HTTP 500")},
		"no write intents":    {read: errors.New("HTTP 500")},
	} {
		reg := prometheus.NewRegistry()
		metrics := clusterop.NewIncidentMetrics(reg)
		at := time.Now().Add(time.Hour).Truncate(time.Second)
		r := &schedules.ClusterIncidentResponder{
			Detector: &fakeDetector{found: found, err: tc.detect}, Tracker: &fakeIncidentTracker{err: tc.file}, Intents: &fakeIntents{err: tc.read},
			Metrics: metrics, Now: func() time.Time { return at },
		}
		_, _ = r.Respond(t.Context(), spec)
		families, err := reg.Gather()
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range families {
			if f.GetName() != "factory_v2_cluster_incident_last_success_timestamp_seconds" {
				continue
			}
			if got := int64(f.GetMetric()[0].GetGauge().GetValue()); (got == at.Unix()) != tc.moves {
				t.Errorf("%s: got %d at %d", name, got, at.Unix())
			}
		}
	}
}

func TestClusterIncidentPass(t *testing.T) {
	in := schedules.ControlPlanePassInput{PassName: schedules.PassClusterOperatorIncident, Bucket: "b"}
	got, err := (&schedules.PassActivities{}).ExecuteControlPlanePass(t.Context(), in)
	if err != nil || got.Status != "skipped:not_configured" {
		t.Errorf("not configured: got %+v, %v", got, err)
	}
	acts := &schedules.PassActivities{ClusterIncidents: &schedules.ClusterIncidentResponder{Detector: &fakeDetector{}, Tracker: &fakeIncidentTracker{}, Intents: &fakeIntents{}}}
	got, err = acts.ExecuteControlPlanePass(t.Context(), in)
	if err != nil || got.Status != "completed" || got.PassName != in.PassName || got.Bucket != "b" {
		t.Errorf("got %+v, %v", got, err)
	}
}
