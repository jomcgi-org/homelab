package store_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/internal/pgtest"
	"github.com/jomcgi/homelab/projects/factory/connector/migrations"
	"github.com/jomcgi/homelab/projects/factory/connector/store"
)

func TestMain(m *testing.M) { os.Exit(pgtest.Main(m)) }

func TestNotifyAttemptsRequireCurrentWriterAndContainNoPayload(t *testing.T) {
	st := open(t)
	ctx := context.Background()
	w, err := st.TryAcquireWriter(ctx, "notify")
	if err != nil {
		t.Fatal(err)
	}
	defer w.Release()
	key := "factory/2026-11-15/" + strings.Repeat("a", 64)
	for i := 0; i < 2; i++ {
		if err := st.RecordNotifyAttempt(ctx, w, key, "tools/call"); err != nil {
			t.Fatal(err)
		}
	}
	var attempts, epoch int64
	if err := st.DB.QueryRow(`SELECT attempts, writer_epoch FROM notify_attempt WHERE dedupe_key=$1`, key).Scan(&attempts, &epoch); err != nil {
		t.Fatal(err)
	}
	if attempts != 2 || epoch != w.Epoch {
		t.Fatal("attempt not recorded")
	}
	w.Release()
	if err := st.RecordNotifyAttempt(ctx, w, key, "tools/call"); !errors.Is(err, store.ErrNotWriter) {
		t.Fatalf("released writer: %v", err)
	}
	if err := st.RecordNotifyAttempt(ctx, nil, key, "token"); !errors.Is(err, store.ErrNotWriter) {
		t.Fatalf("missing writer: %v", err)
	}
}

// A broker quota read is recorded only by the current writer. Repeating it
// keeps its message ID and counts the attempt.
func TestQuotaReadsRequireTheCurrentWriter(t *testing.T) {
	st := open(t)
	ctx := context.Background()
	w, err := st.TryAcquireWriter(ctx, "quota")
	if err != nil {
		t.Fatal(err)
	}
	defer w.Release()
	ids := []string{"quota/block/kagent:factory-homelab/coder/1", "quota/stall/7"}
	for i := 0; i < 2; i++ {
		if err := st.RecordQuotaReads(ctx, w, ids); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range ids {
		var attempts, epoch int64
		if err := st.DB.QueryRow(`SELECT attempts, writer_epoch FROM quota_read WHERE message_id = $1`, id).Scan(&attempts, &epoch); err != nil {
			t.Fatal(err)
		}
		if attempts != 2 || epoch != w.Epoch {
			t.Fatalf("%s: attempts=%d epoch=%d, want 2 and %d", id, attempts, epoch, w.Epoch)
		}
	}
	w.Release()
	if err := st.RecordQuotaReads(ctx, w, ids); !errors.Is(err, store.ErrNotWriter) {
		t.Fatalf("released writer: %v", err)
	}
}

func open(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(pgtest.NewDB(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.DB.Close() })
	return st
}

func TestMigrationsAreIdempotentAndCreateTables(t *testing.T) {
	st := open(t)
	ctx := context.Background()
	if err := migrations.Apply(ctx, st.DB); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{
		"repo_binding", "work_item", "run", "delivery_attempt", "pull_request", "renovate_major", "renovate_attempt",
		"review_event", "delivery_read", "status_read", "quota_read", "cancellation", "outbox", "writer", "session_deletion",
		"human_gate_issue", "human_gate_attempt", "codex_call", "codex_usage",
	} {
		var ok bool
		if err := st.DB.QueryRow(`SELECT to_regclass($1) IS NOT NULL`, table).Scan(&ok); err != nil || !ok {
			t.Errorf("table %s missing (%v)", table, err)
		}
	}
}

func TestOutboxAllowsEveryKind(t *testing.T) {
	st := open(t)
	for _, kind := range []string{
		store.OutboxResult, store.OutboxComment, store.OutboxIssueDone, store.OutboxIssueReviewing,
		store.OutboxDeferredStart, store.OutboxReviewFollowup, store.OutboxActivation, "retain", "assessment",
		"manual_goal_feedback", store.OutboxIssueTags,
	} {
		if _, err := st.DB.Exec(`INSERT INTO outbox (kind, dedupe_key, payload) VALUES ($1, $1, '{}')`, kind); err != nil {
			t.Errorf("insert outbox kind %q: %v", kind, err)
		}
	}
}

func TestSingleWriterAndEpoch(t *testing.T) {
	st := open(t)
	ctx := context.Background()
	a, err := st.TryAcquireWriter(ctx, "a")
	if err != nil || a == nil {
		t.Fatalf("a: %v %v", a, err)
	}
	if b, err := st.TryAcquireWriter(ctx, "b"); err != nil || b != nil {
		t.Fatalf("b acquired while a holds the lock: %v %v", b, err)
	}
	if err := a.Check(ctx); err != nil {
		t.Fatal(err)
	}
	a.Release()
	var b *store.Writer
	for deadline := time.Now().Add(5 * time.Second); b == nil && time.Now().Before(deadline); {
		if b, err = st.TryAcquireWriter(ctx, "b"); err != nil {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if b == nil || b.Epoch != a.Epoch+1 {
		t.Fatalf("b = %+v, want epoch %d", b, a.Epoch+1)
	}
	defer b.Release()
	if err := a.Check(ctx); !errors.Is(err, store.ErrNotWriter) {
		t.Fatalf("released writer check = %v", err)
	}
}

func TestRunStopMigrationPreservesExistingStops(t *testing.T) {
	for _, tc := range []struct {
		name, setup, reason string
	}{
		{"stopped", `UPDATE work_item SET state = 'stopped', stopped_reason = 'stopped before upgrade'`, "stopped before upgrade"},
		{"reassigned", `DELETE FROM delivery_attempt; UPDATE work_item SET agent_key = 'coder-b', epoch = epoch + 1`, "superseded: the work item was reassigned to another agent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRecoveryFixture(t)
			_, err := f.st.DB.Exec(tc.setup)
			f.must(err)
			// The reader's embargo policies name stopped_reason; Apply makes
			// them again (HOME-1163).
			_, err = migrations.DropReaderPolicies(f.ctx, f.st.DB)
			f.must(err)
			_, err = f.st.DB.Exec(`
				ALTER TABLE run DROP COLUMN stopped_reason;
				DELETE FROM schema_migrations WHERE version = '20261116120000_run_stops'`)
			f.must(err)
			f.must(migrations.Apply(f.ctx, f.st.DB))
			f.must(migrations.Apply(f.ctx, f.st.DB))
			r, err := f.st.GetRun(f.ctx, 1)
			f.must(err)
			if !r.StopRequested || r.StoppedReason != tc.reason {
				t.Fatalf("run lost its existing stop during upgrade: %+v", r)
			}
		})
	}
}

func TestSupersededUnsentRunCannotBorrowCurrentEpoch(t *testing.T) {
	f := newRecoveryFixture(t)
	// Start from an admitted run that has never recorded a delivery attempt.
	_, err := f.st.DB.Exec(`DELETE FROM delivery_attempt`)
	f.must(err)
	work := f.work
	for i, agent := range []string{"coder-b", "coder"} {
		id := int64(i + 2)
		_, _, err := f.st.RecordClaim(f.ctx, store.ClaimedRun{ID: id, AgentKey: agent, Attempt: 1})
		f.must(err)
		work, _, err = f.st.ResolveWorkItem(f.ctx, id, store.NewWorkItem{IssueID: 101, IssueKey: "HL-101", AgentKey: agent})
		f.must(err)
	}
	// Simulate a dispatcher that already loaded the resumed work item. Its
	// fresh epoch and matching agent key cannot restore the old admission.
	a, err := f.st.RecordAttempt(f.ctx, f.st.DB, store.Attempt{
		RunID: 1, RunAttempt: 1, WorkItemEpoch: work.Epoch, DecisionID: "initial", Kind: "initial",
		MessageID: "late-initial", KagentNamespace: "ns", KagentAgent: "coder", WriterEpoch: f.w.Epoch,
	})
	f.must(err)
	f.must(f.st.SetRunState(f.ctx, f.st.DB, 1, store.RunDispatched, ""))
	_, _, err = f.st.RecordClaim(f.ctx, store.ClaimedRun{ID: 1, AgentKey: "coder", Attempt: 2})
	f.must(err)
	if issued, err := f.st.MarkIssued(f.ctx, f.w, a, 2, f.now); err != nil || issued {
		t.Fatalf("superseded run send admitted: %t, %v", issued, err)
	}
}

// `connector cancel` of a held first delegation stops its run, which has
// no work item. Resolution then creates none, and a later delegation of the
// same issue is not fenced by the earlier stop (HOME-55).
func TestStopIssueFencesAHeldFirstDelegation(t *testing.T) {
	st := open(t)
	ctx := context.Background()
	claim := store.ClaimedRun{ID: 7, AgentKey: "coder", IssueID: 707, IssueKey: "HL-707", Attempt: 1}
	if _, _, err := st.RecordClaim(ctx, claim); err != nil {
		t.Fatal(err)
	}
	if _, err := st.StopIssue(ctx, "HL-708", "no such issue", "operator:test"); err == nil {
		t.Fatal("stop of an unknown issue reported success")
	}
	if stopped, err := st.StopIssue(ctx, "HL-707", "operator canceled", "operator:test"); err != nil || stopped != (store.IssueStop{HeldRuns: 1}) {
		t.Fatalf("stop = %+v, %v; want only the held run stopped", stopped, err)
	}
	b := store.Binding{Name: "repo", Owner: "org", Repo: "repo", BaseBranch: "main", ItsaplanProject: "HL", KagentNamespace: "ns", KagentAgent: "coder", BranchPrefix: "factory/"}
	if err := st.UpsertBinding(ctx, b); err != nil {
		t.Fatal(err)
	}
	n := store.NewWorkItem{Binding: b, IssueID: 707, IssueKey: "HL-707", AgentKey: "coder"}
	if _, _, err := st.ResolveWorkItem(ctx, 7, n); !errors.Is(err, store.ErrAdmissionStopped) {
		t.Fatalf("resolve = %v, want the stop to fence it", err)
	}
	if _, err := st.WorkItemByIssue(ctx, 707); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("stopped resolution created a work item: %v", err)
	}
	if r, err := st.GetRun(ctx, 7); err != nil || !r.StopRequested || r.StoppedReason != "operator canceled" {
		t.Fatalf("run = %+v, %v; want the stop on the run", r, err)
	}
	claim.ID = 8
	if _, _, err := st.RecordClaim(ctx, claim); err != nil {
		t.Fatal(err)
	}
	if w, _, err := st.ResolveWorkItem(ctx, 8, n); err != nil || w.State != store.WorkActive {
		t.Fatalf("later delegation = %+v, %v; want it admitted", w, err)
	}
}

func TestRecordingAMessageIDTwiceReturnsTheAttempt(t *testing.T) {
	st := open(t)
	ctx := context.Background()
	if _, _, err := st.RecordClaim(ctx, store.ClaimedRun{ID: 1, AgentKey: "coder", Trigger: "mention", Attempt: 1}); err != nil {
		t.Fatal(err)
	}
	a := store.Attempt{
		RunID: 1, RunAttempt: 1, WorkItemEpoch: 1, DecisionID: "initial", Kind: "initial",
		MessageID: "itsaplan-run/1/initial", KagentNamespace: "ns", KagentAgent: "coder", WriterEpoch: 1,
	}
	first, err := st.RecordAttempt(ctx, st.DB, a)
	if err != nil {
		t.Fatal(err)
	}
	again, err := st.RecordAttempt(ctx, st.DB, a)
	if err != nil || again.ID != first.ID {
		t.Fatalf("recording the same message ID = %+v, %v; want the existing attempt", again, err)
	}
	if n, err := st.CountSends(ctx, 1); err != nil || n != 1 {
		t.Fatalf("attempts = %d, %v", n, err)
	}
}

func terminalFixture(t *testing.T) (*recoveryFixture, *store.Run) {
	t.Helper()
	f := newRecoveryFixture(t)
	f.must(f.st.SetRunState(f.ctx, f.st.DB, 1, store.RunDispatched, ""))
	f.must(f.st.SetSession(f.ctx, f.st.DB, f.work.ID, "session"))
	f.must(f.st.MarkAccepted(f.ctx, f.st.DB, f.target.ID, "session", "task"))
	var err error
	f.work, err = f.st.GetWorkItem(f.ctx, f.work.ID)
	f.must(err)
	f.target, err = f.st.GetAttempt(f.ctx, f.target.ID)
	f.must(err)
	r, err := f.st.GetRun(f.ctx, 1)
	f.must(err)
	return f, r
}

// An accepted turn with an open tool call is past its liveness lease only
// once the tool lease has passed since its last task event. A turn without
// one keeps the progress lease (HOME-159).
func TestLeaseExpiredBoundsAnOpenToolCall(t *testing.T) {
	f, _ := terminalFixture(t)
	expired := func(after time.Duration) bool {
		t.Helper()
		now := f.now.Add(after)
		got, err := f.st.LeaseExpired(f.ctx, now.Add(-5*time.Minute), now.Add(-20*time.Minute), now.Add(-time.Hour))
		f.must(err)
		return len(got) == 1 && got[0].ID == f.target.ID
	}
	f.must(f.st.SetAttemptEvents(f.ctx, f.st.DB, f.target.ID, 3, true, f.now))
	if expired(59 * time.Minute) {
		t.Fatal("an open tool call expired inside the tool lease")
	}
	if !expired(61 * time.Minute) {
		t.Fatal("an open tool call held its turn past the tool lease")
	}
	f.must(f.st.SetAttemptEvents(f.ctx, f.st.DB, f.target.ID, 4, false, f.now))
	if expired(19*time.Minute) || !expired(21*time.Minute) {
		t.Fatal("a turn without an open tool call left the progress lease")
	}
}

func TestTaskOutcomeRejectsChangedGenerations(t *testing.T) {
	for name, query := range map[string]string{
		"closed run":       `UPDATE run SET state = 'closed'`,
		"finishing run":    `UPDATE run SET state = 'finishing'`,
		"canceling run":    `UPDATE run SET state = 'canceling'`,
		"redelivery":       `UPDATE run SET attempt = attempt + 1`,
		"reassignment":     `UPDATE work_item SET epoch = epoch + 1`,
		"session":          `UPDATE work_item SET session_id = 'new-session', session_generation = session_generation + 1`,
		"review round":     `UPDATE work_item SET review_rounds = review_rounds + 1`,
		"retry":            `UPDATE work_item SET engineering_retries = engineering_retries + 1`,
		"completed turn":   `UPDATE work_item SET turn_attempt_id = (SELECT id FROM delivery_attempt LIMIT 1)`,
		"stop":             `UPDATE work_item SET state = 'stopped'`,
		"stopped run":      `UPDATE run SET stopped_reason = 'operator stop'`,
		"block":            `UPDATE work_item SET state = 'blocked'`,
		"finished attempt": `UPDATE delivery_attempt SET state = 'completed'`,
		"different task":   `UPDATE delivery_attempt SET task_id = 'new-task'`,
		"cancellation": `INSERT INTO cancellation (delivery_attempt_id, run_id, reason, state)
			SELECT id, run_id, 'run_canceled', 'pending' FROM delivery_attempt`,
		"newer attempt": `INSERT INTO delivery_attempt (run_id, seq, run_attempt, work_item_epoch,
			decision_id, kind, message_id, kagent_namespace, kagent_agent, state, writer_epoch)
			SELECT run_id, seq + 1, run_attempt, work_item_epoch, 'retry', kind, 'new-message',
				kagent_namespace, kagent_agent, 'sending', writer_epoch FROM delivery_attempt`,
		"newer rejected run": `INSERT INTO run (id, agent_key, work_item_id, trigger, prompt, system_prompt, attempt, state)
			SELECT 2, agent_key, work_item_id, trigger, prompt, system_prompt, 1, 'closed' FROM run WHERE id = 1;
			INSERT INTO delivery_attempt (run_id, seq, run_attempt, work_item_epoch,
				decision_id, kind, message_id, kagent_namespace, kagent_agent, state, writer_epoch)
			SELECT 2, 1, 1, work_item_epoch, 'initial', kind, 'rejected-message',
				kagent_namespace, kagent_agent, 'failed', writer_epoch FROM delivery_attempt`,
		"newer canceled run": `INSERT INTO run (id, agent_key, work_item_id, trigger, prompt, system_prompt, attempt, state)
			SELECT 2, agent_key, work_item_id, trigger, prompt, system_prompt, 1, 'closed' FROM run WHERE id = 1;
			INSERT INTO delivery_attempt (run_id, seq, run_attempt, work_item_epoch,
				decision_id, kind, message_id, kagent_namespace, kagent_agent, state, writer_epoch)
			SELECT 2, 1, 1, work_item_epoch, 'initial', kind, 'canceled-message',
				kagent_namespace, kagent_agent, 'canceled', writer_epoch FROM delivery_attempt`,
	} {
		t.Run(name, func(t *testing.T) {
			f, r := terminalFixture(t)
			_, err := f.st.DB.Exec(query)
			f.must(err)
			err = f.st.AttemptTx(f.ctx, f.w, r, f.work, f.target, func(*sql.Tx) error {
				t.Fatal("stale task outcome was admitted")
				return nil
			})
			if !errors.Is(err, store.ErrAttemptChanged) {
				t.Fatalf("stale outcome: %v", err)
			}
		})
	}
}

func TestSupersededGrantFailureRequiresCurrentWaitingFailure(t *testing.T) {
	for _, tc := range []struct {
		name       string
		query      string
		superseded bool
		retry      bool
	}{
		{"newer run working", "", true, false},
		{"quota failure", `UPDATE delivery_attempt SET error_class = 'quota' WHERE run_id = 1`, true, false},
		{"newer run finished", `UPDATE run SET state = 'closed' WHERE id = 2;
			UPDATE delivery_attempt SET state = 'completed' WHERE run_id = 2`, true, false},
		{"newer unsent", `UPDATE delivery_attempt SET state = 'sending', task_id = NULL WHERE run_id = 2`, false, false},
		{"newer refused", `UPDATE delivery_attempt SET state = 'sending', task_id = NULL, issues = 1 WHERE run_id = 2`, false, false},
		{"newer ambiguous", `UPDATE delivery_attempt SET state = 'ambiguous', task_id = NULL, issues = 1 WHERE run_id = 2`, false, false},
		{"newer rejected", `UPDATE delivery_attempt SET state = 'failed', task_id = NULL WHERE run_id = 2`, false, true},
		{"newer canceled without acceptance", `UPDATE run SET state = 'closed' WHERE id = 2;
			UPDATE delivery_attempt SET state = 'canceled', task_id = NULL, issues = 1 WHERE run_id = 2`, false, true},
		{"newer canceled after acceptance", `UPDATE run SET state = 'closed' WHERE id = 2;
			UPDATE delivery_attempt SET state = 'canceled' WHERE run_id = 2`, true, false},
		{"newer cancellation pending", `UPDATE run SET state = 'canceling' WHERE id = 2;
			UPDATE delivery_attempt SET state = 'ambiguous', task_id = NULL, issues = 1 WHERE run_id = 2;
			INSERT INTO cancellation (delivery_attempt_id, run_id, reason, state)
				SELECT id, run_id, 'run_canceled', 'pending' FROM delivery_attempt WHERE run_id = 2`, false, false},
		{"no newer attempt", `DELETE FROM delivery_attempt WHERE run_id = 2`, false, true},
		{"closed run", `UPDATE run SET state = 'closed' WHERE id = 1`, false, false},
		{"stopped run", `UPDATE run SET stopped_reason = 'operator stop' WHERE id = 1`, false, false},
		{"redelivered run", `UPDATE run SET attempt = attempt + 1 WHERE id = 1`, false, false},
		{"accepted attempt", `UPDATE delivery_attempt SET state = 'accepted' WHERE run_id = 1`, false, false},
		{"engineering failure", `UPDATE delivery_attempt SET error_class = 'engineering' WHERE run_id = 1`, false, false},
		{"different work", `UPDATE run SET work_item_id = NULL WHERE id = 2`, false, true},
		{"own retry", `UPDATE delivery_attempt SET run_id = 1, seq = 2 WHERE run_id = 2`, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, r := terminalFixture(t)
			f.must(f.st.FinishAttempt(f.ctx, f.st.DB, f.target.ID, store.AttemptFailed, "credential", "login required"))
			f.must(f.st.SetRunState(f.ctx, f.st.DB, r.ID, store.RunWaiting, ""))
			var err error
			r, err = f.st.GetRun(f.ctx, r.ID)
			f.must(err)
			f.target, err = f.st.GetAttempt(f.ctx, f.target.ID)
			f.must(err)
			_, err = f.st.DB.Exec(`INSERT INTO run (id, agent_key, work_item_id, trigger, prompt, system_prompt, attempt, state)
				SELECT 2, agent_key, work_item_id, trigger, prompt, system_prompt, 1, 'dispatched' FROM run WHERE id = 1`)
			f.must(err)
			newer, err := f.st.RecordAttempt(f.ctx, f.st.DB, store.Attempt{
				RunID: 2, RunAttempt: 1, WorkItemEpoch: f.work.Epoch, DecisionID: "initial", Kind: "initial",
				MessageID: "itsaplan-run/2/initial", KagentNamespace: "ns", KagentAgent: "coder", WriterEpoch: f.w.Epoch,
			})
			f.must(err)
			f.must(f.st.MarkAccepted(f.ctx, f.st.DB, newer.ID, "session", "new-task"))
			if tc.query != "" {
				_, err = f.st.DB.Exec(tc.query)
				f.must(err)
			}
			f.must(f.w.Tx(f.ctx, func(tx *sql.Tx) error {
				superseded, err := f.st.SupersededGrantFailure(f.ctx, tx, r, f.target)
				if err == nil && superseded != tc.superseded {
					t.Errorf("superseded = %v, want %v", superseded, tc.superseded)
				}
				return err
			}))
			admitted := false
			err = f.st.AttemptTx(f.ctx, f.w, r, f.work, f.target, func(*sql.Tx) error {
				admitted = true
				return nil
			})
			if admitted != tc.retry || (tc.retry && err != nil) || (!tc.retry && !errors.Is(err, store.ErrAttemptChanged)) {
				t.Fatalf("retry admitted = %v, err = %v; want %v", admitted, err, tc.retry)
			}
		})
	}
}

func TestTaskOutcomeLocksGenerationsThroughCommit(t *testing.T) {
	f, r := terminalFixture(t)
	_, err := f.st.DB.Exec(`INSERT INTO run (id, agent_key, work_item_id, trigger, prompt, system_prompt, attempt, state)
		SELECT 2, agent_key, work_item_id, trigger, prompt, system_prompt, 1, 'waiting' FROM run WHERE id = 1`)
	f.must(err)
	f.must(f.st.AttemptTx(f.ctx, f.w, r, f.work, f.target, func(tx *sql.Tx) error {
		for _, query := range []string{
			`UPDATE writer SET epoch = epoch + 1`,
			`UPDATE work_item SET state = 'stopped'`,
			`UPDATE run SET attempt = attempt + 1`,
			`UPDATE delivery_attempt SET state = 'canceled'`,
			`INSERT INTO run (id, agent_key, work_item_id, trigger, prompt, system_prompt, attempt, state)
				SELECT 3, agent_key, work_item_id, trigger, prompt, system_prompt, 1, 'waiting' FROM run WHERE id = 1`,
			`INSERT INTO delivery_attempt (run_id, seq, run_attempt, work_item_epoch,
				decision_id, kind, message_id, kagent_namespace, kagent_agent, state, writer_epoch)
				SELECT 2, 1, 1, work_item_epoch, 'next-run', kind, 'new-message',
					kagent_namespace, kagent_agent, 'sending', writer_epoch FROM delivery_attempt`,
			`INSERT INTO cancellation (delivery_attempt_id, run_id, reason, state)
				SELECT id, run_id, 'run_canceled', 'pending' FROM delivery_attempt`,
		} {
			ctx, cancel := context.WithTimeout(f.ctx, 100*time.Millisecond)
			_, err := f.st.DB.ExecContext(ctx, query)
			blocked := ctx.Err() != nil
			cancel()
			if err == nil || !blocked {
				t.Fatalf("generation write did not wait for the terminal transaction: %s: %v", query, err)
			}
		}
		if err := f.st.FinishAttempt(f.ctx, tx, f.target.ID, store.AttemptCompleted, "", ""); err != nil {
			return err
		}
		if err := f.st.FinishTurn(f.ctx, tx, f.work.ID, f.target.ID); err != nil {
			return err
		}
		return f.st.SetRunState(f.ctx, tx, r.ID, store.RunClosed, "completed")
	}))
	work, err := f.st.GetWorkItem(f.ctx, f.work.ID)
	f.must(err)
	if work.State != store.WorkReview || work.TurnAttemptID != f.target.ID {
		t.Fatalf("current task outcome did not commit: %+v", work)
	}
}

func TestSuccessorCanFinishInheritedTaskAfterRedelivery(t *testing.T) {
	f, r := terminalFixture(t)
	f.w.Release()
	var next *store.Writer
	var err error
	for deadline := time.Now().Add(5 * time.Second); next == nil && time.Now().Before(deadline); {
		next, err = f.st.TryAcquireWriter(f.ctx, "successor")
		f.must(err)
		if next == nil {
			time.Sleep(20 * time.Millisecond)
		}
	}
	if next == nil || next.Epoch <= f.target.WriterEpoch {
		t.Fatal("successor did not acquire a new epoch")
	}
	defer next.Release()
	r, _, err = f.st.RecordClaim(f.ctx, store.ClaimedRun{ID: r.ID, AgentKey: r.AgentKey, Attempt: r.Attempt + 1})
	f.must(err)
	// Delivery metadata retains the original sender and transport attempt;
	// the current run snapshot and executing writer authorize this completion.
	f.must(f.st.AttemptTx(f.ctx, next, r, f.work, f.target, func(tx *sql.Tx) error {
		if err := f.st.FinishAttempt(f.ctx, tx, f.target.ID, store.AttemptCompleted, "", ""); err != nil {
			return err
		}
		return f.st.FinishTurn(f.ctx, tx, f.work.ID, f.target.ID)
	}))
}

func TestStoryboardDeliveryPrivileges(t *testing.T) {
	st := open(t)
	_, err := st.DB.Exec(`
		INSERT INTO repo_binding (name, owner, repo, base_branch, itsaplan_project,
			kagent_namespace, kagent_agent, branch_prefix, max_engineering_retries)
		VALUES ('homelab', 'org', 'homelab', 'main', 'HOME', 'factory', 'coder', 'factory/', 2);
		INSERT INTO work_item (binding_name, issue_id, issue_key, branch, agent_key,
			kagent_namespace, kagent_agent)
		VALUES ('homelab', 213, 'HOME-213', 'factory/HOME-213', 'coder', 'factory', 'coder')`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.DB.Exec(`
        INSERT INTO work_item (binding_name, issue_id, issue_key, branch, agent_key, kagent_namespace, kagent_agent)
        VALUES ('homelab', 214, 'HOME-214', 'factory/HOME-214', 'coder', 'factory', 'coder');
        INSERT INTO pull_request (work_item_id, number, node_id, head_sha, state, merged_at)
        SELECT id, issue_id, issue_key, 'head', 'merged', now() FROM work_item WHERE issue_id IN (213,214);
        INSERT INTO work_item (binding_name, issue_id, issue_key, branch, agent_key, kagent_namespace, kagent_agent)
        SELECT 'homelab', n, k, k, 'coder', 'factory', 'coder'
        FROM (VALUES (215,'HUB-215'), (216,'INTSEC-216'), (217,'HOME-217')) AS hidden(n,k);
        INSERT INTO pull_request (work_item_id, number, node_id, head_sha, state, merged_at)
        SELECT id, issue_id, issue_key, 'head', 'merged', now() FROM work_item WHERE issue_id BETWEEN 215 AND 217;
        INSERT INTO factory_private.issue_withheld (issue_key, issue_id, withheld)
        SELECT issue_key, issue_id, issue_id=217 FROM work_item WHERE issue_id BETWEEN 213 AND 217;
        UPDATE delivery_outcome SET reverted_at = merged_at + interval '1 hour' WHERE number BETWEEN 215 AND 217;
        UPDATE delivery_outcome SET reverted_at = merged_at + interval '3 hours' WHERE number = 213`)
	if err != nil {
		t.Fatal(err)
	}
	reader := pgtest.AsRole(t, st.DB, "factory_storyboard")
	var matched int
	if err := reader.QueryRow(`SELECT count(*) FROM public.storyboard_delivery
		WHERE issue_id BETWEEN 215 AND 217 AND reverted_at IS NULL`).Scan(&matched); err != nil || matched != 3 {
		t.Fatalf("withheld outcomes masked = %d, error = %v", matched, err)
	}
	if err := reader.QueryRow(`SELECT count(*) FROM public.storyboard_delivery
        WHERE (issue_id = 213 AND reverted_at = merged_at + interval '3 hours')
           OR (issue_id = 214 AND reverted_at IS NULL AND merged_at IS NOT NULL)`).Scan(&matched); err != nil || matched != 2 {
		t.Fatalf("matching delivery outcomes = %d, error = %v", matched, err)
	}
	var project, issue string
	if err := reader.QueryRow(`SELECT itsaplan_project, issue_key FROM public.storyboard_delivery
		WHERE issue_id = 213`).Scan(&project, &issue); err != nil {
		t.Fatal(err)
	}
	if project != "HOME" || issue != "HOME-213" {
		t.Fatalf("unexpected projection: %q %q", project, issue)
	}
	for _, query := range []string{
		"SELECT prompt FROM public.run",
		"SELECT state FROM public.task_transcript",
		"SELECT * FROM public.work_item",
		"UPDATE public.work_item SET review_rounds = 1 WHERE issue_id = 213",
		"DELETE FROM public.run",
	} {
		_, err := reader.Exec(query)
		var state interface{ SQLState() string }
		if !errors.As(err, &state) || state.SQLState() != "42501" {
			t.Errorf("%s: got %v, want insufficient_privilege (42501)", query, err)
		}
	}
}

func TestResolveWorkItemRecordsComplexity(t *testing.T) {
	st := open(t)
	ctx := context.Background()
	b := store.Binding{Name: "repo", Owner: "org", Repo: "repo", BaseBranch: "main", ItsaplanProject: "HL", KagentNamespace: "ns", KagentAgent: "coder", BranchPrefix: "factory/"}
	if err := st.UpsertBinding(ctx, b); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.RecordClaim(ctx, store.ClaimedRun{ID: 7, AgentKey: "coder", IssueID: 707, IssueKey: "HL-707", Attempt: 1}); err != nil {
		t.Fatal(err)
	}
	stepDown := true
	w, _, err := st.ResolveWorkItem(ctx, 7, store.NewWorkItem{Binding: b, IssueID: 707, IssueKey: "HL-707", AgentKey: "coder", FirstArm: "sol-high", ComplexityRating: 2, ComplexityStepDown: &stepDown, ComplexityMapVersion: "v1"})
	if err != nil {
		t.Fatal(err)
	}
	var storedStepDown bool
	var rating int
	var source, version string
	err = st.DB.QueryRowContext(ctx, `SELECT complexity_rating, complexity_source, complexity_map_version, complexity_step_down FROM work_item WHERE id=$1`, w.ID).Scan(&rating, &source, &version, &storedStepDown)
	if err != nil || rating != 2 || source != "label" || version != "v1" || !storedStepDown {
		t.Fatalf("stored %d %q %q: %v", rating, source, version, err)
	}
}

// Reproduce the lock loss with the original lib/pq connection. Change only
// the writer pool, so the same database and lock protocol serve as controls.
func TestCancelledQueryDropsOriginalWriterSession(t *testing.T) {
	ctx := context.Background()
	st := open(t)
	if err := migrations.Apply(ctx, st.DB); err != nil {
		t.Fatal(err)
	}
	original := &store.Store{DB: st.DB}
	w, err := original.TryAcquireWriter(ctx, "original")
	if err != nil || w == nil {
		t.Fatalf("acquire original writer: %v", err)
	}
	defer w.Release()
	var deadlineErr error
	err = w.Tx(ctx, func(tx *sql.Tx) error {
		short, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
		defer cancel()
		_, queryErr := tx.ExecContext(short, `SELECT pg_sleep(5)`)
		deadlineErr = short.Err()
		return queryErr
	})
	if err == nil || !errors.Is(deadlineErr, context.DeadlineExceeded) {
		t.Fatalf("expected query timeout, got context %v and transaction %v", deadlineErr, err)
	}
	if err := w.Check(ctx); !errors.Is(err, store.ErrNotWriter) {
		t.Fatalf("original session after cancellation: %v", err)
	}
	next, err := st.TryAcquireWriter(ctx, "successor")
	if err != nil || next == nil {
		t.Fatalf("cancelled session retained the advisory lock: %v", err)
	}
	defer next.Release()
	if next.Epoch <= w.Epoch {
		t.Fatalf("successor epoch %d, original %d", next.Epoch, w.Epoch)
	}
}

// A caller's deadline that ends mid-statement must not cost the writer its
// session. lib/pq closes a connection whose query context ends, which dropped
// the advisory lock and exited the connector ("connection is already
// closed") about 37 times a day before the writer session ignored
// cancellation.
func TestWriterKeepsLockWhenCallerContextEndsMidStatement(t *testing.T) {
	st := open(t)
	ctx := context.Background()
	if err := migrations.Apply(ctx, st.DB); err != nil {
		t.Fatal(err)
	}
	w, err := st.TryAcquireWriter(ctx, "test")
	if err != nil || w == nil {
		t.Fatalf("acquire: %v %v", w, err)
	}
	defer w.Release()

	short, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	err = w.Tx(short, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(short, `SELECT pg_sleep(0.5)`)
		return err
	})
	if errors.Is(err, store.ErrNotWriter) {
		t.Fatalf("a caller deadline lost the writer: %v", err)
	}
	if err := w.Check(ctx); err != nil {
		t.Fatalf("writer lost its session: %v", err)
	}
	var timeout string
	if err := w.Tx(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SHOW statement_timeout`).Scan(&timeout)
	}); err != nil || timeout != "5min" {
		t.Fatalf("statement_timeout = %q, %v", timeout, err)
	}
}

func TestPlannerConversationReaderGrants(t *testing.T) {
	owner := open(t).DB
	if _, err := owner.Exec(`INSERT INTO planner_schedule(name, namespace, ceiling, min_interval, cooldown, per_run)
		VALUES ('reader-test', 'test', 'joe', '1 hour', '1 day', 1)`); err != nil {
		t.Fatal(err)
	}
	var opening, continuation string
	err := owner.QueryRow(`INSERT INTO planner_run(run_id, schedule, opening_message, continuation)
		VALUES ('run', 'reader-test', 'private-opening-1684', 'private-reply-1684') RETURNING opening_message, continuation`).Scan(&opening, &continuation)
	if err != nil || opening != "private-opening-1684" || continuation != "private-reply-1684" {
		t.Fatalf("connector round trip = %q, %q, %v", opening, continuation, err)
	}
	if _, err := migrations.GrantReaders(context.Background(), owner); err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{"bosun_reader", "bosun_gloves_reader"} {
		t.Run(role, func(t *testing.T) {
			reader := pgtest.AsRole(t, owner, role)
			checkPlannerReaderSurface(t, reader)
			var id string
			if err := reader.QueryRow(`SELECT run_id FROM planner_run WHERE schedule='reader-test'
				AND started_at IS NOT NULL AND finished_at IS NULL`).Scan(&id); err != nil || id != "run" {
				t.Fatalf("read run metadata = %q, %v", id, err)
			}
			for _, column := range []string{"opening_message", "continuation"} {
				_, err := reader.Exec("SELECT " + column + " FROM planner_run")
				var state interface{ SQLState() string }
				if !errors.As(err, &state) || state.SQLState() != "42501" {
					t.Errorf("select %s = %v, want insufficient privilege", column, err)
				}
			}
		})
	}
}

// Query each accessible application relation through its readable columns so
// a view that copies either private fixture value also fails this test.
func checkPlannerReaderSurface(t *testing.T, reader *sql.DB) {
	t.Helper()
	// Neither Bosun login needs sequence SELECT, currval or nextval.
	var sequences string
	if err := reader.QueryRow(`SELECT coalesce(string_agg(format('%I.%I',n.nspname,c.relname), ', '), '')
 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
 WHERE n.nspname <> 'information_schema' AND n.nspname !~ '^pg_'
 AND has_schema_privilege(n.oid,'USAGE') AND CASE WHEN c.relkind='S' THEN has_sequence_privilege(c.oid,'SELECT,USAGE,UPDATE') ELSE false END`).Scan(&sequences); err != nil || sequences != "" {
		t.Fatalf("unexpected sequence access %q, err=%v", sequences, err)
	}
	rows, err := reader.Query(`SELECT n.nspname, c.relname, format('%I.%I', n.nspname, c.relname),
 string_agg(quote_ident(a.attname), ', ' ORDER BY a.attname),
 string_agg(a.attname, ' ' ORDER BY a.attname COLLATE "C")
 FROM pg_namespace n JOIN pg_class c ON c.relnamespace=n.oid
 JOIN pg_attribute a ON a.attrelid=c.oid
 WHERE n.nspname <> 'information_schema' AND n.nspname !~ '^pg_'
 AND c.relkind IN ('r','p','v','m','f') AND a.attnum > 0 AND NOT a.attisdropped
 AND has_schema_privilege(n.oid,'USAGE') AND has_column_privilege(c.oid,a.attnum,'SELECT')
 GROUP BY n.nspname,c.relname ORDER BY n.nspname COLLATE "C",c.relname COLLATE "C"`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	const plannerColumns = "context_id conversation deduplicated delete_attempts dropped failure final_message finished_at heartbeat_at input_snapshot input_tokens itsaplan_attempt itsaplan_run_id message_id output_tokens processed reply_deadline reply_event_id report_after report_attempts report_status reported_at run_id schedule send_attempts send_started_at session_deleted_at started_at task_id triage_snapshot trigger"
	found := false
	var seenPublic []string
	for rows.Next() {
		var schema, name, relation, projection, names string
		if err := rows.Scan(&schema, &name, &relation, &projection, &names); err != nil {
			t.Fatal(err)
		}
		if schema != "public" {
			t.Errorf("unexpected readable relation %s", relation)
		} else {
			seenPublic = append(seenPublic, name)
		}
		if name == "planner_run" && schema == "public" {
			found = true
			if names != plannerColumns {
				t.Errorf("planner_run readable columns = %s", names)
			}
		}
		var leaked bool
		err := reader.QueryRow("SELECT EXISTS (SELECT FROM (SELECT "+projection+" FROM "+relation+") AS r WHERE strpos(row_to_json(r)::text,$1)>0 OR strpos(row_to_json(r)::text,$2)>0)", "private-opening-1684", "private-reply-1684").Scan(&leaked)
		if err != nil || leaked {
			t.Errorf("scan %s for conversation text: leaked=%t, err=%v", relation, leaked, err)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	const publicRelations = `accepted_actor_call activation_followup admission_read alert_ticket arm_delivery_results
assessment bosun_request bosun_request_status cancellation ci_head codex_call codex_usage
deferred_fence delivery_attempt delivery_outcome delivery_read escape_scan escaped_defect
fix_verdict github_consumer_checkpoint github_fact github_receipt grant_block hold_ruling human_gate_attempt
human_gate_issue joe_decision merge_lesson notify_attempt outbox outbox_kind
pending_merge_review planner_pending planner_proposal planner_run planner_schedule planner_tracker_attempt
pr_delivery_results pull_request quota_read reaper_writer recovery_hold renovate_attempt
renovate_major repo_binding review_event review_verdict run schema_migrations
scoped_worker_fence session_deletion session_merge session_merge_scan status_read
stopped_pr_attempt storyboard_delivery storyboard_messages storyboard_prose_messages
storyboard_pull_requests storyboard_reviews storyboard_run_usage task_metadata_read task_transcript triage_action
triage_card triage_digest triage_index triage_override triage_read triage_report triage_run unassigned_worker_loss
work_item worker_deletion worker_fence worker_pool_capacity writer`
	if strings.Join(seenPublic, " ") != strings.Join(strings.Fields(publicRelations), " ") {
		t.Errorf("readable public relations = %v, want %s", seenPublic, publicRelations)
	}
	if !found {
		t.Error("planner_run missing from readable relations")
	}
}

func TestOutboxLinkVisibility(t *testing.T) {
	dsn := pgtest.NewDB(t)
	st, err := store.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer st.DB.Close()
	if _, err := st.DB.Exec(`INSERT INTO repo_binding (name, owner, repo, base_branch, itsaplan_project, kagent_namespace, kagent_agent, branch_prefix, max_engineering_retries)
 VALUES ('home', 'org', 'home', 'main', 'HOME', 'factory-r-home', 'coder', 'factory/', 2);
INSERT INTO work_item (id, binding_name, issue_id, issue_key, branch, agent_key, kagent_namespace, kagent_agent, session_id)
 SELECT i, 'home', i, 'HOME-' || i, 'factory/' || i, 'coder', 'factory-r-home', 'coder', 's' || i
 FROM unnest(ARRAY[1,2,4,5]) AS i;
INSERT INTO session_merge (binding_name, number, issue_key, pr_url, seen_at)
 VALUES ('home', 10, '', 'https://example.org/pull/10', now()),
        ('home', 10, 'HOME-2', 'https://example.org/pull/10', now()),
        ('home', 11, 'HOME-2', 'https://example.org/pull/11', now());
INSERT INTO session_merge (binding_name, number, issue_key, pr_url, seen_at)
 VALUES ('home', 11, '', 'https://example.org/pull/11', now());
INSERT INTO factory_private.session_merge_links (binding_name, number, linked_issue_keys)
 VALUES ('home', 10, ARRAY['HOME-2']), ('home', 11, ARRAY['HOME-2']);
UPDATE factory_private.session_merge_links SET linked_issue_ids = ARRAY['3'] WHERE number = 10;
INSERT INTO session_merge (binding_name, number, issue_key, pr_url, seen_at)
 VALUES ('home',21,'','https://example.org/pull/21',now()), ('home',22,'','https://example.org/pull/22',now());
INSERT INTO factory_private.session_merge_links (binding_name,number,linked_issue_keys)
 VALUES ('home',21,'{}'), ('home',22,'{}');
INSERT INTO factory_private.issue_withheld (issue_key, issue_id, withheld)
 VALUES ('HOME-1', 1, true), ('HOME-2', 2, false), ('OTHER-3', 3, true);
INSERT INTO run (id, agent_key, work_item_id, issue_id, issue_key, trigger, prompt, system_prompt, attempt, state)
 SELECT id, agent_key, id, issue_id, issue_key, 'initial', 'prompt', '', 1, 'closed' FROM work_item WHERE id IN (1,2);
INSERT INTO run (id, agent_key, work_item_id, issue_id, issue_key, trigger, prompt, system_prompt, attempt, state)
 VALUES (3,'coder',4,1,'HOME-4','initial','prompt','',2,'closed'),
        (4,'coder',5,5,'HOME-1','initial','prompt','',3,'closed');
INSERT INTO session_merge (binding_name, number, issue_key, followup_key, followup_id, pr_url, seen_at)
 VALUES ('home',12,'HOME-1',NULL,NULL,'closing',now()), ('home',13,'HOME-2','HOME-1',1,'followup',now()),
        ('home',12,'',NULL,NULL,'closing',now()), ('home',13,'',NULL,NULL,'followup',now());
INSERT INTO factory_private.session_merge_links (binding_name,number,linked_issue_keys)
 VALUES ('home',12,'{}'), ('home',13,'{}');
INSERT INTO pull_request (work_item_id, number, node_id, head_sha, state)
 VALUES (1,21,'n1','h1','merged'), (2,22,'n2','h2','merged'), (4,10,'n4','h4','merged')`); err != nil {
		t.Fatal(err)
	}
	kinds := []string{
		store.OutboxActivation, store.OutboxIssueReviewing, store.OutboxIssueDone, store.OutboxIssueTags,
		store.OutboxComment, store.OutboxDeferredStart, "manual_goal_feedback", store.OutboxSessionMerge,
	}
	for _, kind := range kinds {
		for id, key := range map[int64]string{1: "HOME-1", 2: "HOME-2"} {
			for _, field := range []string{"run_id", "workId", "issueId", "issueKey"} {
				var runID int64
				payload := map[string]any{}
				switch field {
				case "run_id":
					runID = id
				case "issueKey":
					payload[field] = key
				default:
					payload[field] = id
				}
				if _, err := st.EnqueueOnce(context.Background(), st.DB, kind, fmt.Sprintf("fixture/%d/%s/%s", id, kind, field), runID, "", payload); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	for _, fixture := range []struct {
		kind, dedupe string
		payload      any
	}{
		{"comment", "assessment-result/1/parent", map[string]any{"issueId": 2}},
		{"comment", "assessment-result/2/parent", map[string]any{"body": "HOME-1"}},
		{"deferred_start", "deferred/1/date", map[string]any{"IssueID": 2}},
		{"deferred_start", "deferred/2/date", map[string]any{"IssueID": 1}},
		{"session_merge", "session-merge/home/10/HOME-2", map[string]any{"issueKey": "HOME-2", "binding": "home", "number": 10, "prUrl": "https://example.org/pull/10"}},
		{"session_merge", "fixture/2/visible-pr", map[string]any{"issueKey": "HOME-2", "binding": "home", "number": 11, "prUrl": "https://example.org/pull/11"}},
		{"activation", "activation-done/2/1", map[string]any{"issueId": 2}},
		{"activation", "observe-hidden", map[string]any{"issueId": 2, "followupId": 1}},
		{"activation", "complete-hidden", map[string]any{"complete": map[string]int{"issueId": 2, "activationChild": 1}}},
		{"comment", "assessment-result/3/parent", map[string]any{}},
		{"comment", "assessment-result/4/parent", map[string]any{}},
		{"manual_goal_feedback", "manual-goal-feedback/2/1", map[string]any{"proof": map[string]any{"request": map[string]any{"repository": "org/home", "pullRequest": 10}}}},
		{"manual_goal_feedback", "manual-goal-feedback/2/2", map[string]any{"issueId": 2, "proof": map[string]any{"request": map[string]any{"repository": "org/home", "pullRequest": 21}}}},
		{"manual_goal_feedback", "fixture/2/owned-pr", map[string]any{"issueId": 2, "proof": map[string]any{"request": map[string]any{"repository": "org/home", "pullRequest": 22}}}},
		{"manual_goal_feedback", "manual-assessment", map[string]any{"assessment": "2/org/home/10/head/1/digest/1"}},
		{"manual_goal_feedback", "fixture/2/manual", map[string]any{"assessment": "2/org/home/11/head/1/digest/1"}},
		{"manual_goal_feedback", "manual-hidden", map[string]any{"proof": map[string]any{"request": map[string]string{"issue": "HOME-1"}}}},
		{"retain", "retain-hidden", map[string]any{"items": []any{map[string]any{"tags": []string{"issue:HOME-1"}}}}},
	} {
		if _, err := st.EnqueueOnce(context.Background(), st.DB, fixture.kind, fixture.dedupe, 0, "", fixture.payload); err != nil {
			t.Fatal(err)
		}
	}
	for _, prefix := range []string{"session-merge", "session-merge-activated", "session-merge-activation-issue", "session-merge-followup"} {
		for _, number := range []int{10, 11, 12} {
			key := fmt.Sprintf("comment/%s/home/%d/HOME-2", prefix, number)
			payload := map[string]any{"issueId": 2, "body": fmt.Sprintf("https://example.org/pull/%d", number)}
			if _, err := st.EnqueueOnce(context.Background(), st.DB, store.OutboxComment, key, 0, "", payload); err != nil {
				t.Fatal(err)
			}
		}
	}
	var abandonedID int64
	if err := st.DB.QueryRow(`INSERT INTO outbox (kind, dedupe_key, payload)
 VALUES ('activation','abandoned-visible-parent','{"issueId":2}') RETURNING id`).Scan(&abandonedID); err != nil {
		t.Fatal(err)
	}
	if err := st.OutboxAbandon(context.Background(), st.DB, abandonedID, "open follow-up HOME-1"); err != nil {
		t.Fatal(err)
	}
	for _, login := range []string{"bosun_reader", "bosun_gloves_reader"} {
		db, err := sql.Open("postgres", strings.Replace(dsn, "user=factory_connector", "user="+login, 1))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		var exposed bool
		if err := db.QueryRow(`SELECT EXISTS (SELECT FROM public.session_merge m
			WHERE m.number IN (10,12,13,21))`).Scan(&exposed); err != nil || exposed {
			t.Fatalf("%s direct session_merge read: exposed=%t, err=%v", login, exposed, err)
		}
		if err := db.QueryRow(`SELECT EXISTS (SELECT FROM public.session_merge WHERE number=22 AND issue_key='')`).Scan(&exposed); err != nil || !exposed {
			t.Fatalf("%s visible owner marker: visible=%t, err=%v", login, exposed, err)
		}
		err = db.QueryRow(`SELECT 'OTHER-3' = ANY(linked_issue_keys)
			FROM factory_private.session_merge_links WHERE binding_name = 'home' AND number = 10`).Scan(&exposed)
		var pgErr interface{ SQLState() string }
		if !errors.As(err, &pgErr) || pgErr.SQLState() != "42501" {
			t.Fatalf("%s private scan read: want insufficient_privilege, got %v", login, err)
		}

		// The owner can consult the relation inventory. Evaluate privileges for
		// the reader explicitly, including column-only access. A view over
		// outbox would need its own row tests because it can run as its owner.
		rows, err := st.DB.Query(`WITH RECURSIVE outbox_views(oid) AS (
 SELECT 'public.outbox'::regclass::oid
 UNION
 SELECT rw.ev_class FROM outbox_views v JOIN pg_depend d
 ON d.refclassid = 'pg_class'::regclass AND d.refobjid = v.oid
 JOIN pg_rewrite rw ON d.classid = 'pg_rewrite'::regclass AND rw.oid = d.objid
 )
 SELECT n.nspname, c.relname FROM pg_class c
 JOIN pg_namespace n ON n.oid = c.relnamespace
 LEFT JOIN public.factory_reader_relations() l ON n.nspname = 'public' AND l.relname = c.relname
 WHERE n.nspname NOT IN ('pg_catalog','information_schema')
 AND has_schema_privilege($1::name,n.oid,'USAGE') AND CASE
 WHEN c.relkind = 'S' THEN has_sequence_privilege($1::name,c.oid,'SELECT,USAGE')
 WHEN c.relkind IN ('r','p','v','m','f') THEN has_table_privilege($1::name,c.oid,'SELECT')
 OR has_any_column_privilege($1::name,c.oid,'SELECT') ELSE false END
 AND (l.relname IS NULL OR (c.oid IN (SELECT oid FROM outbox_views)
 AND c.oid <> 'public.outbox'::regclass))`, login)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var schema, name string
			if err := rows.Scan(&schema, &name); err != nil {
				t.Fatal(err)
			}
			t.Errorf("%s reads unclassified relation or untested outbox view %s.%s", login, schema, name)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
		var hidden, visible int
		err = db.QueryRow(`SELECT count(*) FILTER (WHERE dedupe_key NOT LIKE 'fixture/2/%' AND dedupe_key NOT LIKE 'comment/%/home/11/HOME-2'),
 count(*) FILTER (WHERE dedupe_key LIKE 'fixture/2/%' OR dedupe_key LIKE 'comment/%/home/11/HOME-2') FROM outbox`).Scan(&hidden, &visible)
		if err != nil || hidden != 0 || visible != 4*len(kinds)+7 {
			t.Errorf("%s reads %d withheld and %d visible rows, err = %v", login, hidden, visible, err)
		}
		// The stored PR title can change after its merge scan.
		if _, err := st.DB.Exec("UPDATE pull_request SET title='HOME-1' WHERE number=22"); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRow("SELECT EXISTS (SELECT FROM outbox WHERE dedupe_key='fixture/2/owned-pr')").Scan(&exposed); err != nil || exposed {
			t.Fatalf("%s reads feedback for a withheld PR title: exposed=%t, err=%v", login, exposed, err)
		}
		if _, err := st.DB.Exec("UPDATE pull_request SET title='visible' WHERE number=22"); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCoderPoolCutoverRequiresMatchingOpenGrantBlock(t *testing.T) {
	st := open(t)
	ctx := context.Background()
	old := "kagent:factory-r-homelab/homelab-codex"
	active := "kagent:factory-r-homelab/factory-agents"
	check := func(wantAllowed bool) {
		t.Helper()
		err := st.CheckCoderPoolCutover(ctx, st.DB, "factory-agents")
		if (err == nil) != wantAllowed {
			t.Fatalf("cutover allowed = %t, want %t (err %v)", err == nil, wantAllowed, err)
		}
	}
	exec := func(query, scope string) {
		t.Helper()
		if _, err := st.DB.Exec(query, scope); err != nil {
			t.Fatal(err)
		}
	}
	const block = "INSERT INTO grant_block(scope, class, reason) VALUES ($1, 'credential', 'expired')"
	check(true)
	exec(block, old)
	if blocked, _, err := st.GrantBlocked(ctx, active); err != nil || !blocked {
		t.Fatalf("new Agent failed to inherit drain block: blocked=%t err=%v", blocked, err)
	}
	b := store.Binding{Name: "repo", Owner: "org", Repo: "repo", BaseBranch: "main", ItsaplanProject: "HL", KagentNamespace: "factory-r-homelab", KagentAgent: "factory-agents"}
	if err := st.UpsertBinding(ctx, b); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.RecordClaim(ctx, store.ClaimedRun{ID: 7, AgentKey: "coder", IssueID: 707, IssueKey: "HL-707", Attempt: 1}); err != nil {
		t.Fatal(err)
	}
	item := store.NewWorkItem{Binding: b, IssueID: 707, IssueKey: "HL-707", AgentKey: "coder"}
	if _, _, err := st.ResolveWorkItem(ctx, 7, item); err == nil {
		t.Fatal("admitted a new item before grant parity")
	}

	check(false)
	exec(block, active)
	if _, _, err := st.ResolveWorkItem(ctx, 7, item); err != nil {
		t.Fatal(err)
	}
	check(true)
	exec("UPDATE grant_block SET class = 'quota' WHERE scope = $1", active)
	check(false)
	exec("UPDATE grant_block SET class = 'credential', reason = 'different' WHERE scope = $1", active)
	check(false)
	exec("UPDATE grant_block SET reason = 'expired', cleared_at = now() WHERE scope = $1", active)
	check(false)
	exec("UPDATE grant_block SET cleared_at = now() WHERE scope = $1", old)
	check(true)
	for _, destination := range []string{"factory-agents", "homelab-codex"} {
		source, target := old, active
		if destination == "homelab-codex" {
			source, target = active, old
		}
		source += "-sol-medium"
		target += "-sol-medium"
		exec("UPDATE work_item SET kagent_agent = $1 WHERE issue_id = 707", destination+"-sol-medium")
		if _, err := st.DB.Exec("UPDATE run SET state = 'waiting' WHERE id = 7"); err != nil {
			t.Fatal(err)
		}
		checkCounts := func(want int) {
			t.Helper()
			_, runnable, _, err := st.DispatchCounts(ctx, "coder")
			if err != nil || runnable != want {
				t.Fatalf("%s runnable = %d, want %d: %v", destination, runnable, want, err)
			}
			count, err := st.CountActiveRuns(ctx, "coder")
			if err != nil || count != want {
				t.Fatalf("%s active = %d, want %d: %v", destination, count, want, err)
			}
		}
		checkCounts(1)
		exec(block, source)
		checkCounts(0)
		if err := st.CheckCoderPoolCutover(ctx, st.DB, destination); err != nil {
			t.Fatalf("control arm held by sol-medium pause: %v", err)
		}
		if err := st.CheckCoderPoolCutover(ctx, st.DB, destination+"-sol-medium"); err == nil {
			t.Fatalf("admitted %s with unmatched arm block", destination)
		}
		if blocked, _, err := st.GrantBlocked(ctx, target); err != nil || !blocked {
			t.Fatalf("arm %s did not inherit pause: blocked=%t err=%v", target, blocked, err)
		}
		exec(block, target)
		if err := st.CheckCoderPoolCutover(ctx, st.DB, destination+"-sol-medium"); err != nil {
			t.Fatal(err)
		}
		exec("DELETE FROM grant_block WHERE scope = $1", source)
		exec("DELETE FROM grant_block WHERE scope = $1", target)
	}
}

func TestDrainingArmWritesPairedGrantBlocks(t *testing.T) {
	st := open(t)
	ctx := context.Background()
	b := store.Binding{Name: "repo", Owner: "org", Repo: "repo", BaseBranch: "main", ItsaplanProject: "HL", KagentNamespace: "factory-r-homelab", KagentAgent: "homelab-codex"}
	if err := st.UpsertBinding(ctx, b); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.RecordClaim(ctx, store.ClaimedRun{ID: 7, AgentKey: "coder", IssueID: 707, IssueKey: "HL-707", Attempt: 1}); err != nil {
		t.Fatal(err)
	}
	w, _, err := st.ResolveWorkItem(ctx, 7, store.NewWorkItem{Binding: b, IssueID: 707, IssueKey: "HL-707", AgentKey: "coder", FirstArm: "sol-medium"})
	if err != nil {
		t.Fatal(err)
	}
	for _, class := range []string{"quota", "credential"} {
		err := st.Tx(ctx, func(tx *sql.Tx) error {
			_, err := st.Block(ctx, tx, w, class, class+" failure")
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, pool := range []string{"homelab-codex", "factory-agents"} {
			var gotClass, reason string
			err := st.DB.QueryRow("SELECT class, reason FROM grant_block WHERE scope=$1 AND cleared_at IS NULL", store.GrantScope(b.KagentNamespace, pool+"-sol-medium")).Scan(&gotClass, &reason)
			if err != nil || gotClass != class || reason != class+" failure" {
				t.Fatalf("%s block = %q %q: %v", pool, gotClass, reason, err)
			}
		}
	}
	if cleared, err := st.ClearGrantBlock(ctx, store.GrantScope(b.KagentNamespace, "factory-agents-sol-medium")); !cleared || err != nil {
		t.Fatalf("clear mirrored block: %v, %v", cleared, err)
	}
	if blocked, _, err := st.GrantBlocked(ctx, store.GrantScope(b.KagentNamespace, w.KagentAgent)); err != nil || blocked {
		t.Fatalf("draining arm still paused: %v, %v", blocked, err)
	}
}

func TestQuotaRecoveryPreservesBlockWithCredentialBlockedPeer(t *testing.T) {
	st := open(t)
	ctx := context.Background()
	writer, err := st.TryAcquireWriter(ctx, "quota-recovery")
	if err != nil || writer == nil {
		t.Fatalf("acquire writer: %v", err)
	}
	defer writer.Release()
	quota := store.GrantScope("factory-r-homelab", "factory-agents-trial")
	peer := store.GrantScope("factory-r-homelab", "homelab-codex-trial")
	_, err = st.DB.ExecContext(ctx, `INSERT INTO grant_block (scope, class, reason, created_at)
		VALUES ($1, 'quota', 'exhausted', '2025-01-01'), ($2, 'credential', 'expired', '2025-01-01')`, quota, peer)
	if err != nil {
		t.Fatal(err)
	}
	before := time.Date(2025, 1, 2, 0, 0, 0, 0, time.UTC)
	selected := []string{quota, peer}
	cleared, err := st.ClearQuotaBlocks(ctx, writer, before, selected)
	if err != nil || len(cleared) != 0 {
		t.Fatalf("recovery cleared %v with an open credential peer: %v", cleared, err)
	}
	// Clear only the credential restriction. The quota row must still be
	// open and must now qualify under the same reading and scope selection.
	if ok, err := st.ClearGrantBlock(ctx, peer); err != nil || !ok {
		t.Fatalf("clear credential block: %t, %v", ok, err)
	}
	cleared, err = st.ClearQuotaBlocks(ctx, writer, before, selected)
	if err != nil || len(cleared) != 1 || cleared[0] != quota {
		t.Fatalf("recovery cleared %v after operator unblock, want %s: %v", cleared, quota, err)
	}
}

func TestRetiredArmRouteSurvivesLaterDelegation(t *testing.T) {
	st := open(t)
	ctx := context.Background()
	b := store.Binding{Name: "homelab", Owner: "org", Repo: "repo", BaseBranch: "main", ItsaplanProject: "HL", KagentNamespace: "factory-r-homelab", KagentAgent: "homelab-codex"}
	resolve := func(id int64) *store.WorkItem {
		t.Helper()
		if _, _, err := st.RecordClaim(ctx, store.ClaimedRun{ID: id, AgentKey: "coder", IssueID: 12, IssueKey: "HL-12", Attempt: 1}); err != nil {
			t.Fatal(err)
		}
		w, _, err := st.ResolveWorkItem(ctx, id, store.NewWorkItem{Binding: b, IssueID: 12, IssueKey: "HL-12", AgentKey: "coder", FirstArm: "trial"})
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	if err := st.UpsertBinding(ctx, b); err != nil {
		t.Fatal(err)
	}
	item := resolve(1)
	writer, err := st.TryAcquireWriter(ctx, "retirement-test")
	if err != nil || writer == nil {
		t.Fatalf("writer: %v", err)
	}
	defer writer.Release()
	b.KagentAgent = "factory-agents"
	if err := st.UpsertBinding(ctx, b); err != nil {
		t.Fatal(err)
	}
	drain := func(want int64) {
		t.Helper()
		got, err := st.DrainCoderRoutes(ctx, writer, "homelab-codex")
		if err != nil || got != want {
			t.Fatalf("moved %d routes, want %d: %v", got, want, err)
		}
	}
	drain(0)
	if err := st.SetSession(ctx, st.DB, item.ID, "original-session"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetRunState(ctx, st.DB, 1, store.RunClosed, "finished"); err != nil {
		t.Fatal(err)
	}
	drain(0)
	if err := st.SetWorkState(ctx, st.DB, item.ID, store.WorkDone); err != nil {
		t.Fatal(err)
	}
	session := store.FinishedSession{ContextID: "original-session", WorkItemID: item.ID, Reason: "done", Current: true}
	if err := writer.Tx(ctx, func(tx *sql.Tx) error {
		released, err := st.ReleaseSession(ctx, tx, item.ID, session.ContextID)
		if err != nil {
			return err
		}
		if !released {
			return errors.New("sweep did not clear the session pointer")
		}
		return st.RecordSessionDeletion(ctx, tx, session, writer.Epoch, "test")
	}); err != nil {
		t.Fatal(err)
	}
	drain(0)
	if err := writer.Tx(ctx, func(tx *sql.Tx) error {
		return st.ConfirmSessionDeletion(ctx, tx, session.ContextID)
	}); err != nil {
		t.Fatal(err)
	}
	drain(1)
	drain(0)
	next := resolve(2)
	if next.ID != item.ID || next.KagentAgent != "factory-agents-trial" || next.SessionID != "" || next.Epoch != item.Epoch+1 {
		t.Fatalf("later delegation: id=%d agent=%s session=%q epoch=%d", next.ID, next.KagentAgent, next.SessionID, next.Epoch)
	}
}
