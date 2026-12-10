package dispatch_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/dispatch"
	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
	"github.com/jomcgi/homelab/projects/factory/connector/store"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

// quiet moves every finished attempt past the sweep's quiet period, which
// is measured on the database's clock.
func (v *env) quiet() {
	v.t.Helper()
	if _, err := v.st.DB.Exec(`UPDATE delivery_attempt SET finished_at = finished_at - interval '1 hour' WHERE finished_at IS NOT NULL`); err != nil {
		v.t.Fatal(err)
	}
}

// sweep advances past the sweep spacing and ticks.
func (v *env) sweep() {
	v.t.Helper()
	v.clk.Advance(11 * time.Minute)
	v.tick(v.e)
}

// deletion reads a session's recorded delete; requests is 0 without one.
func (v *env) deletion(id string) (requests int, epoch int64, confirmed bool) {
	v.t.Helper()
	err := v.st.DB.QueryRow(`SELECT requests, writer_epoch, confirmed_at IS NOT NULL FROM session_deletion WHERE context_id = $1`, id).
		Scan(&requests, &epoch, &confirmed)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		v.t.Fatal(err)
	}
	return requests, epoch, confirmed
}

func (v *env) deletedFor(reason string) float64 {
	return testutil.ToFloat64(v.m.SessionsDeleted.WithLabelValues(reason))
}

func TestSweepDeletesAMergedWorkItemsSessionAndAResumeOpensANewOne(t *testing.T) {
	v := newDeliveryEnv(t)
	session := v.delivered()
	v.gh.green("sha-1")
	v.poll()
	v.gh.merge(1, "merge-sha-1")
	v.poll()
	if w := v.work(101); w.State != store.WorkDone {
		t.Fatalf("work item = %s, want done", w.State)
	}
	v.sweep()
	if d := v.kg.Deleted(); len(d) != 0 {
		t.Fatalf("deleted %v within the quiet period", d)
	}
	v.quiet()
	v.sweep()
	if d := v.kg.Deleted(); !slices.Equal(d, []string{session}) {
		t.Fatalf("deleted %v, want the merged work item's session %s", d, session)
	}
	if w := v.work(101); w.SessionID != "" || w.State != store.WorkDone {
		t.Fatalf("work item = %+v, want done with no session", w)
	}
	if got := v.deletedFor(store.SessionDone); got != 1 {
		t.Fatalf("done deletions = %v, want 1", got)
	}
	if n, epoch, confirmed := v.deletion(session); n != 1 || epoch != v.e.Epoch() || confirmed {
		t.Fatalf("deletion record = %d requests at epoch %d, confirmed %v; want 1 at %d, unconfirmed", n, epoch, confirmed, v.e.Epoch())
	}
	calls := v.kg.Calls()
	v.tick(v.e)
	if v.kg.Calls() != calls {
		t.Fatal("a sweep ran again within the sweep spacing")
	}

	// A later run on the issue opens a new session with the issue brief.
	v.its.add(2, "coder", 101, "HL-7", "Also tidy the helper.")
	v.clk.Advance(5 * time.Second)
	v.tick(v.e)
	sends := v.kg.Sends()
	last := sends[len(sends)-1].msg
	if last.ContextID != "" || last.MessageID != "itsaplan-run/2/replacement-1-0" ||
		!strings.Contains(last.Parts[0].Text, "### Issue HL-7: Issue 101 title") {
		t.Fatalf("message %q in %q, want a new session with the brief:\n%s", last.MessageID, last.ContextID, last.Parts[0].Text)
	}
	if w := v.work(101); w.SessionID == "" || w.SessionID == session {
		t.Fatalf("work item session = %q, want a new one", w.SessionID)
	}
}

func TestSweepDeletesOnlyTheCallersReplacedSessionsAndRetries(t *testing.T) {
	v := newEnv(t)
	v.its.add(1, "coder", 101, "HL-7", "Fix the flaky test.")
	v.tick(v.e)
	old := v.work(101).SessionID
	v.kg.finish(v.kg.lastTask(), kagent.StateCompleted, "Pushed factory/HL-7.", nil)
	v.clk.Advance(5 * time.Second)
	v.tick(v.e)
	// The work item moved on to another session.
	if _, err := v.st.DB.Exec(`UPDATE work_item SET session_id = 'ctx-new' WHERE issue_id = 101`); err != nil {
		t.Fatal(err)
	}
	v.quiet()

	v.kg.mu.Lock()
	v.kg.sessions[old].Creator = "someone-else"
	v.kg.mu.Unlock()
	v.sweep()
	if d := v.kg.Deleted(); len(d) != 0 {
		t.Fatalf("deleted %v, another creator's session", d)
	}
	if n, _, _ := v.deletion(old); n != 0 {
		t.Fatal("recorded a delete of another creator's session")
	}

	v.kg.mu.Lock()
	v.kg.sessions[old].Creator = v.kg.identity.PrincipalID()
	v.kg.deleteErr = []error{errors.New("rpc error: code = Unavailable")}
	v.kg.mu.Unlock()
	v.sweep()
	if d := v.kg.Deleted(); len(d) != 0 {
		t.Fatalf("deleted %v through a failed call", d)
	}
	if got := testutil.ToFloat64(v.m.TickErrors.WithLabelValues("sessions")); got != 1 {
		t.Fatalf("sessions phase errors = %v, want 1", got)
	}
	if n, _, confirmed := v.deletion(old); n != 1 || confirmed {
		t.Fatalf("deletion record = %d requests, confirmed %v; want 1 recorded before the call", n, confirmed)
	}

	// Another caller's listing does not show the session, which proves
	// nothing about it: the recorded delete stays unconfirmed.
	v.kg.mu.Lock()
	uid := v.kg.identity.ServiceAccountUID
	v.kg.identity.ServiceAccountUID = "recreated-uid"
	v.kg.mu.Unlock()
	v.sweep()
	if n, _, confirmed := v.deletion(old); n != 1 || confirmed {
		t.Fatalf("deletion record = %d requests, confirmed %v after another caller's listing", n, confirmed)
	}
	v.kg.mu.Lock()
	v.kg.identity.ServiceAccountUID = uid
	v.kg.mu.Unlock()

	// kagent admitted an earlier delete that did not finish.
	v.kg.mu.Lock()
	v.kg.sessions[old].State = kagent.RuntimeDeleting
	v.kg.mu.Unlock()
	v.sweep()
	if d := v.kg.Deleted(); !slices.Equal(d, []string{old}) {
		t.Fatalf("deleted %v, want the replaced session %s", d, old)
	}
	if got := v.deletedFor(store.SessionReplaced); got != 1 {
		t.Fatalf("replaced deletions = %v, want 1", got)
	}
	if w := v.work(101); w.SessionID != "ctx-new" {
		t.Fatalf("work item session = %q, want it kept", w.SessionID)
	}
	if n, _, confirmed := v.deletion(old); n != 2 || confirmed {
		t.Fatalf("deletion record = %d requests, confirmed %v; want 2, unconfirmed", n, confirmed)
	}
	// A complete listing without the session confirms the delete, and a
	// confirmed session is not looked at again.
	v.sweep()
	if _, _, confirmed := v.deletion(old); !confirmed {
		t.Fatal("delete not confirmed after the session left the listing")
	}
	calls := v.kg.Calls()
	v.sweep()
	if v.kg.Calls() != calls {
		t.Fatal("a sweep listed sessions for a confirmed delete")
	}
	// Each listing request was journaled before it was sent.
	var journaled int
	if err := v.st.DB.QueryRow(`SELECT coalesce(sum(attempts), 0) FROM status_read
		WHERE message_id LIKE 'kagent/ListSessions/factory-homelab/coder/%'`).Scan(&journaled); err != nil {
		t.Fatal(err)
	}
	if journaled != 5 {
		t.Fatalf("journaled listings = %d, want one per listing sweep (5)", journaled)
	}
}

func TestSweepKeepsAStoppedWorkItemsSessionForAnHour(t *testing.T) {
	v := newDeliveryEnv(t)
	session := v.delivered()
	v.gh.close(1)
	v.poll()
	if w := v.work(101); w.State != store.WorkStopped {
		t.Fatalf("work item = %s, want stopped", w.State)
	}
	v.quiet()
	v.sweep()
	if d := v.kg.Deleted(); len(d) != 0 {
		t.Fatalf("deleted %v, a session a resumed run may still use", d)
	}
	if _, err := v.st.DB.Exec(`UPDATE work_item SET updated_at = updated_at - interval '2 hours' WHERE issue_id = 101`); err != nil {
		t.Fatal(err)
	}
	v.sweep()
	if d := v.kg.Deleted(); !slices.Equal(d, []string{session}) {
		t.Fatalf("deleted %v, want the stopped work item's session %s", d, session)
	}
	if w := v.work(101); w.SessionID != "" || w.State != store.WorkStopped {
		t.Fatalf("work item = %+v, want stopped with no session", w)
	}
	if got := v.deletedFor(store.SessionStopped); got != 1 {
		t.Fatalf("stopped deletions = %v, want 1", got)
	}
}

func TestSweepDeletesASessionInReviewAfterAnHourAndARevisionOpensANewOne(t *testing.T) {
	v := newDeliveryEnv(t)
	session := v.delivered()
	if w := v.work(101); w.State != store.WorkReview {
		t.Fatalf("work item = %s, want review", w.State)
	}
	v.quiet()
	v.sweep()
	if d := v.kg.Deleted(); len(d) != 0 {
		t.Fatalf("deleted %v, a session a revision may still use", d)
	}
	if _, err := v.st.DB.Exec(`UPDATE work_item SET updated_at = updated_at - interval '2 hours' WHERE issue_id = 101`); err != nil {
		t.Fatal(err)
	}
	v.sweep()
	if d := v.kg.Deleted(); !slices.Equal(d, []string{session}) {
		t.Fatalf("deleted %v, want the review work item's session %s", d, session)
	}
	if w := v.work(101); w.SessionID != "" || w.State != store.WorkReview {
		t.Fatalf("work item = %+v, want review with no session", w)
	}
	if got := v.deletedFor(store.SessionReview); got != 1 {
		t.Fatalf("review deletions = %v, want 1", got)
	}

	// A revision opens a new session with the issue brief.
	v.its.add(2, "coder", 101, "HL-7", "Address the review.")
	v.clk.Advance(5 * time.Second)
	v.tick(v.e)
	sends := v.kg.Sends()
	last := sends[len(sends)-1].msg
	if last.ContextID != "" || !strings.Contains(last.Parts[0].Text, "### Issue HL-7: Issue 101 title") {
		t.Fatalf("message %q in %q, want a new session with the brief:\n%s", last.MessageID, last.ContextID, last.Parts[0].Text)
	}
	if w := v.work(101); w.SessionID == "" || w.SessionID == session {
		t.Fatalf("work item session = %q, want a new one", w.SessionID)
	}
}

func TestSweepKeepsASessionWithAnOpenAttempt(t *testing.T) {
	v := newDeliveryEnv(t)
	session := v.delivered()
	v.gh.green("sha-1")
	v.poll()
	v.gh.merge(1, "merge-sha-1")
	v.poll()
	// A later run is still working in the session.
	v.its.add(2, "coder", 101, "HL-7", "Also tidy the helper.")
	v.clk.Advance(5 * time.Second)
	v.tick(v.e)
	v.quiet()
	v.sweep()
	if d := v.kg.Deleted(); len(d) != 0 {
		t.Fatalf("deleted %v during a turn", d)
	}
	if w := v.work(101); w.SessionID != session {
		t.Fatalf("work item session = %q, want %s kept", w.SessionID, session)
	}
}

func TestSessionRefusalBackoffAndBudget(t *testing.T) {
	v := newDeliveryEnv(t)
	seed := v.delivered()
	// Eleven finished sessions share the sweep's ten-delete budget.
	for i := 1; i <= 11; i++ {
		id := fmt.Sprintf("old-%02d", i)
		_, err := v.st.DB.Exec(`INSERT INTO delivery_attempt
			(run_id, seq, run_attempt, work_item_epoch, decision_id, kind, message_id, kagent_namespace, kagent_agent, context_id, state, writer_epoch, finished_at)
			SELECT run_id, seq + $2, run_attempt, work_item_epoch, decision_id, kind, $1, kagent_namespace, kagent_agent, $1, 'completed', writer_epoch, now() - interval '2 hours'
			FROM delivery_attempt WHERE context_id = $3 LIMIT 1`, id, i, seed)
		if err != nil {
			t.Fatal(err)
		}
		v.kg.mu.Lock()
		session := *v.kg.sessions[seed]
		session.ID = id
		v.kg.sessions[id] = &session
		v.kg.contexts[id] = v.kg.contexts[seed]
		if i <= 10 {
			v.kg.deleteErr = append(v.kg.deleteErr, kagent.ErrSessionUnrecoverable)
		}
		v.kg.mu.Unlock()
	}
	v.sweep()
	if n, _, _ := v.deletion("old-11"); n != 0 {
		t.Fatalf("eleventh delete used budget: %d", n)
	}
	v.sweep()
	if d := v.kg.Deleted(); !slices.Equal(d, []string{"old-11"}) {
		t.Fatalf("cooldowns consumed budget: deleted %v", d)
	}
	if got := testutil.ToFloat64(v.m.SessionDeletesRefused); got != 0 {
		t.Fatalf("fresh refusals = %v", got)
	}
	for _, minutes := range []int{10, 20, 40, 80, 160, 320, 360, 360} {
		var delay int
		var scheduled bool
		err := v.st.DB.QueryRow(`SELECT extract(epoch FROM retry_delay)::int / 60, retry_at > now() FROM session_deletion WHERE context_id = 'old-01'`).Scan(&delay, &scheduled)
		if err != nil || delay != minutes || !scheduled {
			t.Fatalf("retry delay = %d, scheduled = %v, err = %v; want %d minutes", delay, scheduled, err, minutes)
		}
		if _, err := v.st.DB.Exec(`UPDATE session_deletion SET refused_since = now() - interval '2 hours', retry_at = now() WHERE context_id = 'old-01'`); err != nil {
			t.Fatal(err)
		}
		v.kg.mu.Lock()
		v.kg.deleteErr = append(v.kg.deleteErr, kagent.ErrSessionUnrecoverable)
		v.kg.mu.Unlock()
		v.sweep()
		if got := testutil.ToFloat64(v.m.SessionDeletesRefused); got != 1 {
			t.Fatalf("aged refusals = %v", got)
		}
	}
	if got := testutil.ToFloat64(v.m.TickErrors.WithLabelValues("sessions")); got != 0 {
		t.Fatalf("refusal caused %v tick errors", got)
	}
	if _, err := v.st.DB.Exec(`UPDATE session_deletion SET retry_at = now() WHERE context_id = 'old-01'`); err != nil {
		t.Fatal(err)
	}
	v.sweep()
	if got := testutil.ToFloat64(v.m.SessionDeletesRefused); got != 0 {
		t.Fatalf("refusals after success = %v", got)
	}
}

func TestGuardSessionSweepRetriesUntilConfirmed(t *testing.T) {
	v := newDeliveryEnv(t)
	agent := kagent.AgentRef{Namespace: "factory-r-homelab", Name: "shared"}
	const request = "guard-recovery"
	if err := v.e.TrackGuardSession(v.ctx, request, agent, "", true); err != nil {
		t.Fatal(err)
	}
	if err := v.e.CheckGuardCleanup(v.ctx); err == nil {
		t.Fatal("verification allowed with an unresolved create before SetGuardRef")
	}
	// The server committed the create, but its response never reached the writer.
	session, err := v.kg.CreateSession(v.ctx, agent, request)
	if err != nil {
		t.Fatal(err)
	}
	id := session.ID
	v.kg.deleteErr = []error{errors.New("active turn")}
	// Refusal, deletion in progress, then confirmed absent.
	for _, want := range []int{1, 1, 0} {
		if _, err := v.st.DB.Exec("UPDATE factory_private.guard_probe_cleanup SET retry_at=now()"); err != nil {
			t.Fatal(err)
		}
		v.sweep()
		if err := v.e.CheckGuardCleanup(v.ctx); (err != nil) != (want != 0) {
			t.Fatalf("cleanup gate with %d obligations: %v", want, err)
		}
		var got int
		if err := v.st.DB.QueryRow("SELECT count(*) FROM factory_private.guard_probe_cleanup WHERE session_id=$1", id).Scan(&got); err != nil || got != want {
			t.Fatalf("pending=%d want %d, err=%v", got, want, err)
		}
	}
	for phase, want := range map[string]int{"create": 1, "delete": 3} {
		var attempts int
		err := v.st.DB.QueryRow("SELECT attempts FROM status_read WHERE message_id=$1 AND writer_epoch=$2", "guard-recovery/"+request+"/"+phase, v.e.Epoch()).Scan(&attempts)
		if err != nil || attempts != want {
			t.Fatalf("%s recovery attempts = %d, want %d, err=%v", phase, attempts, want, err)
		}
	}
}

func TestGuardRefFailureRetainsSessionForNextSweep(t *testing.T) {
	v := newDeliveryEnv(t)
	agent := kagent.AgentRef{Namespace: "factory-r-homelab", Name: "shared"}
	const request = "guard-ref-retry"
	session, err := v.kg.CreateSession(v.ctx, agent, request)
	if err != nil {
		t.Fatal(err)
	}
	if err := v.e.TrackGuardSession(v.ctx, request, agent, session.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := v.e.SetGuardRef(v.ctx, request, "revision", "tip"); err != nil {
		t.Fatal(err)
	}
	if err := v.e.CheckGuardCleanup(v.ctx); err == nil {
		t.Fatal("verification allowed before cleanup")
	}
	recoverRef := func(_ context.Context, c dispatch.GuardCleanup) (dispatch.GuardProgress, error) {
		if c.Agent != agent || c.Session != session.ID || c.Request != request || c.Revision != "revision" || c.Expected != "tip" || c.Attempt != 1 {
			t.Fatal("lost cleanup identity")
		}
		if c.TaskID == "" {
			return dispatch.GuardProgress{TaskID: "active"}, nil
		}
		if c.TaskID != "active" {
			t.Fatal("lost cleanup task")
		}
		return dispatch.GuardProgress{Done: true}, nil
	}
	v.e.RecoverGuardRef = recoverRef
	for sweep, want := range []int{0, 1, 1} {
		if sweep == 1 {
			v.e.Release()
			v.e = v.engine("connector-b")
			v.e.RecoverGuardRef = recoverRef
		}
		if _, err := v.st.DB.Exec("UPDATE factory_private.guard_probe_cleanup SET retry_at=now()"); err != nil {
			t.Fatal(err)
		}
		v.sweep()
		if err := v.e.CheckGuardCleanup(v.ctx); (err != nil) != (sweep < 2) {
			t.Fatalf("verification gate after sweep %d: %v", sweep, err)
		}
		if got := len(v.kg.Deleted()); got != want {
			t.Fatalf("deleted %d sessions, want %d", got, want)
		}
	}
}

func TestGuardCleanupWaitsForEveryRollout(t *testing.T) {
	v := newDeliveryEnv(t)
	agent := kagent.AgentRef{Namespace: "factory-r-homelab", Name: "shared"}
	for _, rev := range []string{"older", "newer"} {
		if err := v.e.TrackGuardSession(v.ctx, rev, agent, rev, true); err != nil {
			t.Fatal(err)
		}
		if err := v.e.SetGuardRef(v.ctx, rev, rev, "tip"); err != nil {
			t.Fatal(err)
		}
	}
	if err := v.e.TrackGuardSession(v.ctx, "newer", agent, "newer", false); err != nil {
		t.Fatal(err)
	}
	if err := v.e.CheckGuardCleanup(v.ctx); err == nil {
		t.Fatal("newer rollout cleared the gate with an older ref pending")
	}
	if err := v.e.TrackGuardSession(v.ctx, "older", agent, "older", false); err != nil {
		t.Fatal(err)
	}
	if err := v.e.CheckGuardCleanup(v.ctx); err != nil {
		t.Fatal(err)
	}
}

func TestRetiredGuardCallerRequiresCleanupEvidence(t *testing.T) {
	v := newDeliveryEnv(t)
	const request = "guard-unresolved"
	if err := v.e.TrackGuardSession(v.ctx, request, kagent.AgentRef{Namespace: "factory-r-homelab", Name: "shared"}, "", true); err != nil {
		t.Fatal(err)
	}
	original := v.kg.identity.ServiceAccountUID
	v.kg.identity.ServiceAccountUID = "replacement"
	if err := v.e.CheckGuardCleanup(v.ctx); err == nil {
		t.Fatal("unverified retired create cleared the gate")
	}
	if _, err := v.st.DB.Exec("UPDATE factory_private.guard_probe_cleanup SET retry_at=now()"); err != nil {
		t.Fatal(err)
	}
	v.sweep()
	if _, err := v.st.DB.Exec("UPDATE factory_private.guard_probe_cleanup SET retirement_evidence='operator checked controller and GitHub' WHERE request_id=$1", request); err != nil {
		t.Fatal(err)
	}
	if err := v.e.CheckGuardCleanup(v.ctx); err != nil {
		t.Fatal(err)
	}
	v.kg.identity.ServiceAccountUID = original
	if err := v.e.CheckGuardCleanup(v.ctx); err == nil {
		t.Fatal("original caller bypassed its own cleanup")
	}
}
