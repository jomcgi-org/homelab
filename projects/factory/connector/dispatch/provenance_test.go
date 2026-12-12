// invariant: FACT-575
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

	"github.com/jomcgi/homelab/projects/factory/connector/github"
	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
	"github.com/jomcgi/homelab/projects/factory/connector/provenance"
	"github.com/jomcgi/homelab/projects/factory/connector/store"
)

func (g *fakeGitHub) BranchHead(_ context.Context, _ string, branch string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.baseErr != nil {
		return "", g.baseErr
	}
	if err := g.branchErr[branch]; err != nil {
		return "", err
	}
	if b := g.branches[branch]; b != nil {
		return b.head, nil
	}
	return "", github.ErrNotFound
}

func provenanceEnv(t *testing.T) *env {
	v := newDeliveryEnv(t)
	v.cfg.Bindings[0].Runtime = &provenance.Runtime{Model: "coder-model", ReasoningEffort: "xhigh", Arm: "control", SystemPrompt: "rendered system guidance"}
	v.gh.push("main", strings.Repeat("a", 40), "base")
	v.e.Release()
	v.e = v.engine("provenance")
	return v
}

func (k *fakeKagent) PromptRevision(_ context.Context, _ kagent.AgentRef, prompt string) (string, error) {
	if k.onPromptRead != nil {
		k.onPromptRead()
	}
	if k.servedPrompt != "" && k.servedPrompt != prompt {
		return "", errors.New("prompt rollout pending")
	}
	return "current", nil
}

func (k *fakeKagent) CreateSession(_ context.Context, agent kagent.AgentRef, id string) (*kagent.Session, error) {
	ctxID := "ctx-" + id
	if k.onPromptCreate != nil {
		k.onPromptCreate(id)
	}
	if k.createErr != nil {
		return nil, k.createErr
	}
	if slices.Contains(k.deleted, ctxID) {
		return nil, fmt.Errorf("%w: request_id belongs to a deleted Session", kagent.ErrSessionUnrecoverable)
	}
	if sess := k.sessions[ctxID]; sess != nil {
		return sess, nil
	}
	revision := "current"
	if k.createdRevision != "" {
		revision = k.createdRevision
	}

	k.contexts[ctxID] = agent
	k.sessions[ctxID] = &kagent.Session{ID: ctxID, ContextID: ctxID, AgentName: agent.Name, AgentNamespace: agent.Namespace, PreparedRevision: revision, Creator: k.identity.PrincipalID(), State: kagent.RuntimeReady}
	return k.sessions[ctxID], nil
}

func TestWriterLostDuringPromptReadCannotCreateSession(t *testing.T) {
	v := provenanceEnv(t)
	v.kg.onPromptRead = func() {
		var terminated bool
		if err := v.st.DB.QueryRow(`SELECT pg_terminate_backend(pid, 5000) FROM pg_locks
 WHERE locktype='advisory' AND granted AND database=(SELECT oid FROM pg_database WHERE datname=current_database())`).Scan(&terminated); err != nil || !terminated {
			t.Fatalf("terminate writer: %v, %v", terminated, err)
		}
	}
	v.kg.onPromptCreate = func(string) { t.Fatal("fenced writer created a session") }
	v.its.add(1, "coder", 101, "HL-7", "Fix it.")
	if err := v.e.Tick(v.ctx); !errors.Is(err, store.ErrNotWriter) {
		t.Fatalf("tick: %v", err)
	}
}

func TestPromptMismatchRetiresJournaledCreation(t *testing.T) {
	v := provenanceEnv(t)
	var keys []string
	v.kg.onPromptCreate = func(key string) {
		var count int
		if err := v.st.DB.QueryRow("SELECT count(*) FROM admission_read WHERE message_id=$1 AND operation='create-prompt-session'", key).Scan(&count); err != nil || count != 1 {
			t.Fatalf("creation journal count=%d err=%v", count, err)
		}
		keys = append(keys, key)
	}
	v.kg.createdRevision = "other"
	v.its.add(1, "coder", 101, "HL-7", "Fix it.")
	v.tick(v.e)
	if len(keys) == 0 || len(v.kg.Sends()) != 0 {
		t.Fatal("mismatched session crossed dispatch gate")
	}
	v.e.Release()
	v.e = v.engine("after-rollback")
	v.kg.createdRevision = "current"
	v.tick(v.e)
	if len(v.kg.Sends()) != 1 || keys[len(keys)-1] == keys[0] {
		t.Fatal("replacement reused the retired creation request")
	}
}

func TestDeletedPromptSessionRetiresJournaledCreation(t *testing.T) {
	v := provenanceEnv(t)
	var keys []string
	v.kg.onPromptCreate = func(key string) {
		var count int
		if err := v.st.DB.QueryRow("SELECT count(*) FROM admission_read WHERE message_id=$1 AND operation='create-prompt-session'", key).Scan(&count); err != nil || count != 1 {
			t.Fatalf("creation journal count=%d err=%v", count, err)
		}
		keys = append(keys, key)
	}
	v.kg.createErr = fmt.Errorf("%w: rpc error: code = FailedPrecondition desc = request_id belongs to a deleted Session", kagent.ErrSessionUnrecoverable)
	v.its.add(1, "coder", 101, "HL-7", "Fix it.")

	// Tick 1: admissions and runs both step the run once. Each CreateSession
	// reports the request_id belongs to a deleted session, retiring the attempt
	// with error_class=runtime_changed and queueing a runtime-after-<id>
	// replacement preserving the issue brief without spending engineering_retries.
	v.tick(v.e)
	if len(keys) < 1 || len(v.kg.Sends()) != 0 {
		t.Fatalf("after tick 1: keys=%d sends=%d, want >=1 keys and 0 sends", len(keys), len(v.kg.Sends()))
	}
	var ids []int64
	rows, err := v.st.DB.Query("SELECT id FROM delivery_attempt WHERE run_id=1 ORDER BY id")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	rows.Close()
	if len(ids) != len(keys)+1 {
		t.Fatalf("attempt ids after tick 1 = %v, want %d attempts", ids, len(keys)+1)
	}
	retired, err := v.st.GetAttempt(v.ctx, ids[len(ids)-2])
	if err != nil {
		t.Fatal(err)
	}
	replacement := v.latest(1)
	if retired.ContextID != "" || retired.State != store.AttemptFailed || retired.ErrorClass != "runtime_changed" {
		t.Fatalf("retired attempt = %+v, want failed runtime_changed with empty context_id", retired)
	}
	wantDecision := fmt.Sprintf("runtime-after-%d", retired.ID)
	if replacement.ID != ids[len(ids)-1] || replacement.State != store.AttemptSending || replacement.ContextID != "" ||
		replacement.DecisionID != wantDecision || replacement.Context != retired.Context || !strings.Contains(replacement.Context, "HL-7") {
		t.Fatalf("replacement attempt = %+v, want sending %s preserving brief %q", replacement, wantDecision, retired.Context)
	}
	if retries := v.work(101).EngineeringRetries; retries != 0 {
		t.Fatalf("engineering_retries = %d after tick 1, want 0", retries)
	}

	// Tick 2: the replacement uses a fresh request_id and dispatches cleanly.
	beforeKeys := len(keys)
	v.kg.createErr = nil
	v.tick(v.e)
	if len(keys) != beforeKeys+1 || keys[len(keys)-1] == keys[0] {
		t.Fatalf("keys after tick 2 = %v, want a distinct fresh request_id", keys)
	}
	if len(v.kg.Sends()) != 1 {
		t.Fatalf("sends after tick 2 = %d, want 1", len(v.kg.Sends()))
	}
	dispatched := v.latest(1)
	if dispatched.ID != replacement.ID || dispatched.State != store.AttemptAccepted || dispatched.ContextID != "ctx-"+keys[len(keys)-1] {
		t.Fatalf("dispatched attempt = %+v, want accepted replacement on ctx-%s", dispatched, keys[len(keys)-1])
	}
	if retries := v.work(101).EngineeringRetries; retries != 0 {
		t.Fatalf("engineering_retries = %d after tick 2, want 0", retries)
	}
}

func TestConnectorResumeWithoutPRFallsBackToBaseBranch(t *testing.T) {
	v := provenanceEnv(t)
	v.its.add(1, "coder", 101, "HL-7", "Fix it.")
	// Claim the run and create its work_item, then switch it to a connector-origin
	// run with no session and no PR (mirroring a resumed coder hold before first push).
	v.kg.createErr = fmt.Errorf("pause before dispatch")
	v.tick(v.e)
	v.kg.createErr = nil
	if _, err := v.st.DB.Exec(`UPDATE run SET origin='connector', trigger='review' WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	if _, err := v.st.DB.Exec(`UPDATE work_item SET session_id=NULL WHERE issue_id=101`); err != nil {
		t.Fatal(err)
	}

	v.tick(v.e)
	if len(v.kg.Sends()) != 1 {
		t.Fatalf("sends = %d, want 1 (connector run without PR should fall back to main)", len(v.kg.Sends()))
	}
	att := v.latest(1)
	if att.State != store.AttemptAccepted || att.Provenance.BaseSHA != strings.Repeat("a", 40) {
		t.Fatalf("attempt = %+v, want accepted on base SHA %s", att, strings.Repeat("a", 40))
	}
}

func TestDispatchWaitsForServedPrompt(t *testing.T) {
	v := provenanceEnv(t)
	v.kg.servedPrompt = "previous system guidance"
	v.its.add(1, "coder", 101, "HL-7", "Fix it.")
	v.tick(v.e)
	if len(v.kg.Sends()) != 0 || v.run(1).Provenance.PromptHash != "" {
		t.Fatal("dispatch crossed the rollout gap")
	}
	v.kg.servedPrompt = v.cfg.Bindings[0].Runtime.SystemPrompt
	v.clk.Advance(time.Minute)
	v.tick(v.e)
	sends := v.kg.Sends()
	if len(sends) != 1 {
		t.Fatalf("sends=%d", len(sends))
	}
	want := provenance.New(*v.cfg.Bindings[0].Runtime, strings.Repeat("a", 40), sends[0].msg.Parts[0].Text, "unclassified")
	if v.run(1).Provenance != want {
		t.Fatal("receipt differs from served prompt")
	}
}

func TestCoderAndReworkRunProvenance(t *testing.T) {
	v := provenanceEnv(t)
	v.its.add(1, "coder", 101, "HL-7", "Fix the issue.")
	v.tick(v.e)
	sends := v.kg.Sends()
	if len(sends) != 1 {
		t.Fatalf("sends=%d", len(sends))
	}
	initial := v.run(1).Provenance
	firstAttempt := v.latest(1)
	want := provenance.New(*v.cfg.Bindings[0].Runtime, strings.Repeat("a", 40), sends[0].msg.Parts[0].Text, "unclassified")
	if initial != want {
		t.Fatalf("coder provenance=%+v want %+v", initial, want)
	}
	if firstAttempt.AnalysisMainSHA != want.BaseSHA {
		t.Fatalf("initial analysis pin=%q want %q", firstAttempt.AnalysisMainSHA, want.BaseSHA)
	}
	active, err := v.st.CurrentAnalysisTask(v.ctx, firstAttempt.KagentNamespace, strings.ToLower(firstAttempt.ContextID))
	if err != nil || active.MainSHA != firstAttempt.AnalysisMainSHA || active.TaskID != firstAttempt.TaskID {
		t.Fatalf("active analysis task=%+v err=%v", active, err)
	}
	if pin, err := v.e.ResolveAnalysisMain(v.ctx, firstAttempt.KagentNamespace, strings.ToLower(firstAttempt.ContextID)); err != nil || pin != active.MainSHA {
		t.Fatalf("working task pin=%q err=%v", pin, err)
	}
	var readAttempt int64
	if err := v.st.DB.QueryRowContext(v.ctx, `SELECT attempt_id FROM task_metadata_read WHERE message_id=$1`,
		fmt.Sprintf("task-metadata/%d", firstAttempt.ID)).Scan(&readAttempt); err != nil || readAttempt != firstAttempt.ID {
		t.Fatalf("task pin read was not journaled for attempt %d: %d, %v", firstAttempt.ID, readAttempt, err)
	}
	if _, err := v.st.CurrentAnalysisTask(v.ctx, "other-role", strings.ToLower(firstAttempt.ContextID)); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("analysis pin crossed a namespace boundary: %v", err)
	}
	head := strings.Repeat("b", 40)
	v.gh.push("factory/HL-7", head, "fix: issue")
	attemptID := v.latest(1).ID
	observed := strings.Repeat("c", 40)
	taskID := v.kg.lastTask()
	command := "git symbolic-ref --short HEAD && git rev-parse --verify HEAD"
	if !strings.Contains(sends[0].msg.Parts[0].Text, command) {
		t.Fatal("dispatch omitted the checkout probe")
	}
	call := kagent.Part{
		Metadata: map[string]any{kagent.PartTypeKey: kagent.PartToolCall},
		Data: map[string]any{
			"id": "probe", "name": "command_execution",
			"args": map[string]any{"command": "/bin/bash -lc '" + command + "'"},
		},
	}
	result := kagent.Part{
		Metadata: map[string]any{kagent.PartTypeKey: kagent.PartToolResponse},
		Data: map[string]any{
			"id": "probe", "name": "command_execution",
			"response": map[string]any{"result": map[string]any{
				"output": "factory/HL-7\n" + observed + "\n", "status": "completed", "exitCode": float64(0),
			}},
		},
	}
	artifactSnapshot(v, taskID, kagent.StateWorking,
		&kagent.Artifact{ArtifactID: "probe-call", Parts: []kagent.Part{call}},
		&kagent.Artifact{ArtifactID: "probe-result", Parts: []kagent.Part{result}},
	)
	advancedMain := strings.Repeat("e", 40)
	v.gh.push("main", advancedMain, "another change")
	if pin, err := v.e.ResolveAnalysisMain(v.ctx, firstAttempt.KagentNamespace, strings.ToLower(firstAttempt.ContextID)); err != nil || pin != firstAttempt.AnalysisMainSHA {
		t.Fatalf("main advanced during the task, pin=%q want %q, err=%v", pin, firstAttempt.AnalysisMainSHA, err)
	}
	v.kg.finish(v.kg.lastTask(), kagent.StateCompleted, fmt.Sprintf("Worktree-Start-%d: %s", attemptID, head), nil)
	if _, err := v.e.ResolveAnalysisMain(v.ctx, firstAttempt.KagentNamespace, strings.ToLower(firstAttempt.ContextID)); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("terminal kagent task retained its analysis pin before the next poll: %v", err)
	}
	v.clk.Advance(5 * time.Second)
	v.tick(v.e)
	var actual string
	var mismatch bool
	if err := v.st.DB.QueryRow("SELECT actual_start_sha,start_mismatch FROM delivery_attempt WHERE id=$1", attemptID).Scan(&actual, &mismatch); err != nil || actual != observed || !mismatch {
		t.Fatalf("start %q mismatch %v: %v", actual, mismatch, err)
	}
	if _, err := v.st.CurrentAnalysisTask(v.ctx, firstAttempt.KagentNamespace, strings.ToLower(firstAttempt.ContextID)); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("completed task retained its analysis pin: %v", err)
	}
	// Rework retains the model and system prompt pinned to the existing session,
	// even after the configuration for new sessions changes.
	original := *v.cfg.Bindings[0].Runtime
	v.cfg.Bindings[0].Runtime = &provenance.Runtime{Model: "new-model", ReasoningEffort: "high", Arm: "control", SystemPrompt: "new system guidance"}
	v.e.Release()
	v.e = v.engine("provenance-restart")
	v.gh.review(1, "CHANGES_REQUESTED", "reviewer", head, "Handle the timeout.")
	v.poll()
	rounds := v.rounds()
	if len(rounds) != 1 {
		t.Fatalf("rounds=%d", len(rounds))
	}
	sends = v.kg.Sends()
	if len(sends) != 2 {
		t.Fatalf("sends=%d", len(sends))
	}
	original.ReasoningEffort = "high"
	want = provenance.New(original, head, sends[1].msg.Parts[0].Text, "unclassified")
	if rounds[0].Provenance != want {
		t.Fatalf("rework provenance=%+v want %+v", rounds[0].Provenance, want)
	}
	if rework := v.latest(rounds[0].ID); rework.AnalysisMainSHA != advancedMain || rework.Provenance.BaseSHA != head {
		t.Fatalf("rework analysis pin=%q starting commit=%q", rework.AnalysisMainSHA, rework.Provenance.BaseSHA)
	}
	if saved := v.latest(1); saved.AnalysisMainSHA != firstAttempt.AnalysisMainSHA {
		t.Fatal("rework rewrote the original analysis pin")
	}
	if v.run(1).Provenance != initial {
		t.Fatal("rework changed the original run")
	}
}

func TestProvenanceFailurePreventsCoderSend(t *testing.T) {
	v := provenanceEnv(t)
	v.gh.baseErr = errors.New("branch read unavailable")
	v.its.add(1, "coder", 101, "HL-7", "Fix it.")
	v.tick(v.e)
	if len(v.kg.Sends()) != 0 {
		t.Fatal("sent work without provenance")
	}
	v.gh.baseErr = nil
	v.tick(v.e)
	if len(v.kg.Sends()) != 1 {
		t.Fatal("did not resume after provenance became readable")
	}
}

func TestUnavailableAnalysisMainRetriesBeforeDispatch(t *testing.T) {
	for _, status := range []int{401, 403, 404, 503} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			v := provenanceEnv(t)
			head := strings.Repeat("b", 40)
			v.gh.push("factory/HL-7", head, "work in progress")
			v.gh.branchErr = map[string]error{"main": &github.HTTPError{Status: status}}
			v.its.add(1, "coder", 101, "HL-7", "Fix it.")
			v.tick(v.e)

			first := v.latest(1)
			if len(v.kg.Sends()) != 0 || first.AnalysisMainSHA != "" {
				t.Fatal("accepted work before its trusted main read succeeded")
			}
			delete(v.gh.branchErr, "main")
			v.tick(v.e)
			accepted := v.latest(1)
			if accepted.ID != first.ID || accepted.State != store.AttemptAccepted ||
				accepted.Provenance.BaseSHA != head || accepted.AnalysisMainSHA != strings.Repeat("a", 40) {
				t.Fatalf("same attempt did not recover both commits: %+v", accepted)
			}
		})
	}
}

func TestPreparedLegacyAttemptGetsAnalysisPinBeforeSend(t *testing.T) {
	v := provenanceEnv(t)
	start := strings.Repeat("b", 40)
	v.gh.push("factory/HL-7", start, "work in progress")
	v.gh.baseErr = errors.New("pause before recording provenance")
	v.its.add(1, "coder", 101, "HL-7", "Fix the issue.")
	v.tick(v.e)
	first := v.latest(1)
	if first.State != store.AttemptSending || len(v.kg.Sends()) != 0 {
		t.Fatal("expected a prepared attempt without a send")
	}
	const text = "saved prompt"
	record := provenance.New(*v.cfg.Bindings[0].Runtime, start, text, "unclassified")
	_, err := v.st.DB.ExecContext(v.ctx, `UPDATE delivery_attempt
		SET rendered_prompt=$2, model=$3, reasoning_effort=$4, arm=$5, base_sha=$6, prompt_hash=$7, task_class=$8
		WHERE id=$1`, first.ID, text, record.Model, record.ReasoningEffort, record.Arm, record.BaseSHA, record.PromptHash, record.TaskClass)
	if err != nil {
		t.Fatal(err)
	}
	main := strings.Repeat("c", 40)
	v.gh.push("main", main, "advanced main")
	v.tick(v.e)
	if len(v.kg.Sends()) != 0 {
		t.Fatal("prepared attempt sent while its trusted pin was unavailable")
	}
	v.gh.baseErr = nil
	v.tick(v.e)
	accepted := v.latest(1)
	if accepted.ID != first.ID || accepted.State != store.AttemptAccepted ||
		accepted.AnalysisMainSHA != main || accepted.Provenance != record || accepted.RenderedPrompt != text {
		t.Fatalf("prepared attempt did not retain its inputs and acquire the assigned pin: %+v", accepted)
	}
}

func TestCoderProvenanceRetryBeforeFirstPush(t *testing.T) {
	for _, status := range []int{0, 404, 403, 503} {
		t.Run(fmt.Sprintf("branch-status-%d", status), func(t *testing.T) {
			v := provenanceEnv(t)
			v.its.add(1, "coder", 101, "HL-7", "Fix it.")
			v.tick(v.e)
			first := v.latest(1)
			session := v.work(101).SessionID
			if first.State != store.AttemptAccepted || session == "" {
				t.Fatal("initial task was not attached")
			}
			// The task fails before publishing its branch. Main and the runtime
			// for new sessions advance while this session keeps its own inputs.
			v.kg.finish(first.TaskID, kagent.StateFailed, "test command failed", nil)
			v.gh.push("main", strings.Repeat("c", 40), "new base")
			v.cfg.Bindings[0].Runtime = &provenance.Runtime{Model: "new-model", ReasoningEffort: "high", Arm: "trial", SystemPrompt: "new guidance"}
			v.e.Release()
			v.e = v.engine("retry-before-first-push")
			if status != 0 {
				v.gh.baseErr = &github.HTTPError{Status: status}
			}
			v.clk.Advance(5 * time.Second)
			v.tick(v.e)
			if status == 403 || status == 503 {
				if len(v.kg.Sends()) != 1 || v.latest(1).Issues != 0 {
					t.Fatal("branch read failure permitted a send")
				}
				v.gh.baseErr = nil
				v.tick(v.e)
			}
			next, sends := v.latest(1), v.kg.Sends()
			if len(sends) != 2 || next.State != store.AttemptAccepted || next.ContextID != session || next.MessageID == first.MessageID {
				t.Fatalf("unpublished branch blocked the continuation: %+v sends=%d", next, len(sends))
			}
			runtime := provenance.Runtime{Model: "coder-model", ReasoningEffort: "high", Arm: "control", SystemPrompt: "rendered system guidance"}
			want := provenance.New(runtime, first.Provenance.BaseSHA, sends[1].msg.Parts[0].Text, "unclassified")
			if next.Provenance != want || !strings.Contains(next.RenderedPrompt, "Worktree starting commit: "+first.Provenance.BaseSHA) {
				t.Fatal("retry did not retain its session's starting commit and pinned runtime")
			}
			if first.AnalysisMainSHA == "" || next.AnalysisMainSHA != first.AnalysisMainSHA {
				t.Fatal("retry lost the session's verified main commit before its first push")
			}
			if v.run(1).Provenance != first.Provenance {
				t.Fatal("retry changed the first execution receipt")
			}
		})
	}
}

func TestCoderProvenanceAndRenderedPromptSurviveResend(t *testing.T) {
	v := provenanceEnv(t)
	v.kg.notAccepted = 1
	v.its.add(1, "coder", 101, "HL-7", "Fix it.")
	v.tick(v.e)
	before := v.run(1).Provenance
	firstPin := v.latest(1).AnalysisMainSHA
	first := v.kg.Sends()[0].msg.Parts[0].Text
	v.gh.push("main", strings.Repeat("c", 40), "new base")
	v.its.issues[101].Description = "changed issue after first send"
	v.e.Release()
	v.e = v.engine("resend")
	v.clk.Advance(20 * time.Second)
	v.tick(v.e)
	sends := v.kg.Sends()
	if len(sends) != 2 || sends[1].msg.Parts[0].Text != first {
		t.Fatalf("resend changed input: sends=%d", len(sends))
	}
	if v.run(1).Provenance != before {
		t.Fatal("resend rewrote the run snapshot")
	}
	if firstPin != strings.Repeat("a", 40) || v.latest(1).AnalysisMainSHA != firstPin {
		t.Fatal("resend lost the original analysis main commit")
	}
}

func (k *fakeKagent) AgentRevision(context.Context, kagent.AgentRef) (string, error) {
	return "current", nil
}

func TestLegacyRunRetryRecordsOnlyAttemptProvenance(t *testing.T) {
	for _, workBranch := range []bool{true, false} {
		t.Run(fmt.Sprintf("work-branch-present-%t", workBranch), func(t *testing.T) {
			v := newDeliveryEnv(t)
			v.its.add(1, "coder", 101, "HL-7", "Fix it.")
			v.tick(v.e)
			first := v.latest(1)
			if first.State != store.AttemptAccepted || first.Provenance != (provenance.Record{}) {
				t.Fatalf("expected a legacy attempt: %+v", first)
			}
			if _, err := v.st.DB.Exec(`UPDATE run SET provenance_required=false WHERE id=1`); err != nil {
				t.Fatal(err)
			}
			session := v.work(101).SessionID
			v.kg.sessions[session].PreparedRevision = "current"
			head, main := strings.Repeat("b", 40), strings.Repeat("a", 40)
			if workBranch {
				v.gh.push("main", main, "base")
				v.gh.push("factory/HL-7", head, "partial fix")
			} else {
				main = head
				v.gh.push("main", head, "current base")
			}
			v.kg.finish(first.TaskID, kagent.StateFailed, "test command failed", nil)
			runtime := provenance.Runtime{Model: "coder-model", ReasoningEffort: "high", Arm: "control"}
			v.cfg.Bindings[0].Runtime = &runtime
			v.e.Release()
			v.e = v.engine("legacy-retry")
			v.clk.Advance(5 * time.Second)
			v.tick(v.e)
			if !workBranch {
				if len(v.kg.Sends()) != 1 || v.latest(1).Issues != 0 {
					t.Fatal("issued legacy continuation before fencing")
				}
				v.attestRecovery("retry")
				v.tick(v.e)
			}
			next, sends := v.latest(1), v.kg.Sends()
			if len(sends) != 2 || next.ID == first.ID || next.State != store.AttemptAccepted {
				t.Fatalf("retry attempt=%+v sends=%d", next, len(sends))
			}
			if !workBranch && (next.ContextID == "" || next.ContextID == session) {
				t.Fatal("replacement did not start a fresh session")
			}
			text := sends[1].msg.Parts[0].Text
			if next.RenderedPrompt != text || next.Provenance != provenance.New(runtime, head, text, "unclassified") || next.AnalysisMainSHA != main {
				t.Fatalf("incorrect retry receipt: %+v", next)
			}
			if run := v.run(1); run.ProvenanceRequired || run.Provenance != (provenance.Record{}) {
				t.Fatalf("retry attributed provenance to the legacy run: %+v", run)
			}
		})
	}
}

func legacyProvenanceEnv(t *testing.T) (*env, string, string) {
	t.Helper()
	v := provenanceEnv(t)
	v.its.add(1, "coder", 101, "HL-7", "Fix it.")
	v.tick(v.e)
	head := strings.Repeat("b", 40)
	v.gh.push("factory/HL-7", head, "fix: issue")
	v.kg.finish(v.kg.lastTask(), kagent.StateCompleted, "Pushed.", nil)
	v.clk.Advance(5 * time.Second)
	v.tick(v.e)
	// An existing session from before rollout has no model snapshot.
	if _, err := v.st.DB.Exec(`UPDATE run SET model=NULL,reasoning_effort=NULL,arm=NULL,
 base_sha=NULL,prompt_hash=NULL,task_class=NULL,guidance_system_prompt=NULL,provenance_required=false WHERE id=1;
 UPDATE delivery_attempt SET model=NULL,reasoning_effort=NULL,arm=NULL,
 base_sha=NULL,prompt_hash=NULL,task_class=NULL,guidance_system_prompt=NULL,rendered_prompt=NULL WHERE run_id=1`); err != nil {
		t.Fatal(err)
	}
	session := v.work(101).SessionID
	return v, head, session
}

func TestLegacyPinnedSessionReadIsJournaled(t *testing.T) {
	v, head, session := legacyProvenanceEnv(t)
	checked := false
	v.kg.onPromptRead = func() {
		v.kg.onSessionRead = func(id string) {
			var exists bool
			err := v.st.DB.QueryRow("SELECT EXISTS (SELECT 1 FROM admission_read WHERE operation='provenance-pinned-session' AND resource=$1)", id).Scan(&exists)
			if err != nil || !exists || id != session {
				t.Errorf("pin read %s journaled=%v error=%v", id, exists, err)
			}
			checked = true
			v.kg.onSessionRead = nil
		}
	}
	v.gh.review(1, "CHANGES_REQUESTED", "reviewer", head, "Handle timeout.")
	v.poll()
	if !checked || len(v.kg.Sends()) != 2 {
		t.Fatal("legacy continuation did not dispatch through the journaled read")
	}
}

func TestLegacySessionProvenanceUsesFencedReplacement(t *testing.T) {
	v, head, session := legacyProvenanceEnv(t)
	v.kg.sessions[session].PreparedRevision = "older"
	v.gh.review(1, "CHANGES_REQUESTED", "reviewer", head, "Handle timeout.")
	v.poll()
	if len(v.kg.Sends()) != 1 {
		t.Fatal("attributed an unknown legacy model to current settings")
	}
	old := v.latest(v.rounds()[0].ID)
	if old.Issues != 0 {
		t.Fatal("unverified legacy continuation was sent")
	}
	v.attestRecovery("retry")
	v.e.Release()
	v.e = v.engine("legacy-recovery-restart")
	v.tick(v.e)
	next := v.latest(old.RunID)
	if len(v.kg.Sends()) != 2 || next.ContextID == session || next.State != store.AttemptAccepted || next.Provenance.Model != "coder-model" {
		t.Fatalf("legacy session did not recover with verified fresh provenance: %+v", next)
	}
	if v.run(1).Provenance.Model != "" {
		t.Fatal("backfilled historical run")
	}
}

func TestRefusedCoderSendGetsNewReceiptAfterRuntimeChange(t *testing.T) {
	for _, field := range []string{"model", "effort", "arm", "system"} {
		t.Run(field, func(t *testing.T) {
			v := provenanceEnv(t)
			v.kg.notAccepted = 1
			v.its.add(1, "coder", 101, "HL-7", "Fix it.")
			v.tick(v.e)
			old := v.latest(1)
			runtime := *v.cfg.Bindings[0].Runtime
			switch field {
			case "model":
				runtime.Model = "new-model"
			case "effort":
				runtime.ReasoningEffort = "high"
			case "arm":
				runtime.Arm = "trial"
			case "system":
				runtime.SystemPrompt = "new guidance"
			}
			v.cfg.Bindings[0].Runtime = &runtime
			v.e.Release()
			v.e = v.engine("runtime-restart")
			v.clk.Advance(20 * time.Second)
			v.tick(v.e)
			next := v.latest(1)
			want := provenance.New(runtime, strings.Repeat("a", 40), next.RenderedPrompt, "unclassified")
			if next.MessageID == old.MessageID || next.State != store.AttemptAccepted || next.Provenance != want || v.run(1).Provenance != want {
				t.Fatalf("accepted dispatch has stale provenance: run=%+v attempt=%+v", v.run(1).Provenance, next)
			}
			retired, err := v.st.GetAttempt(v.ctx, old.ID)
			if err != nil || retired.Provenance != old.Provenance || retired.ErrorClass != "runtime_changed" || len(v.kg.Sends()) != 2 {
				t.Fatal("lost refusal receipt or duplicate send")
			}
		})
	}
}

func TestAmbiguousCoderSendDoesNotReplaceReceiptAfterRuntimeChange(t *testing.T) {
	v := provenanceEnv(t)
	v.kg.loseFor = map[string]bool{"itsaplan-run/1/initial": true}
	v.its.add(1, "coder", 101, "HL-7", "Fix it.")
	v.tick(v.e)
	old := v.latest(1)
	v.cfg.Bindings[0].Runtime = &provenance.Runtime{Model: "new", ReasoningEffort: "high", Arm: "trial", SystemPrompt: "new"}
	v.e.Release()
	v.e = v.engine("ambiguous-runtime-restart")
	v.clk.Advance(20 * time.Second)
	v.tick(v.e)
	if next := v.latest(1); next.ID != old.ID || next.Provenance != old.Provenance || len(v.kg.Sends()) != 1 {
		t.Fatal("ambiguous execution was replaced")
	}
}

func TestExecutedRunKeepsFirstProvenanceOnRuntimeRetry(t *testing.T) {
	v := provenanceEnv(t)
	v.its.add(1, "coder", 101, "HL-7", "Fix it.")
	v.tick(v.e)
	first := v.run(1).Provenance
	session := v.work(101).SessionID
	v.gh.push("factory/HL-7", strings.Repeat("b", 40), "fix: first attempt")
	v.kg.finish(v.kg.lastTask(), kagent.StateFailed, "test command failed", nil)
	v.kg.notAccepted = 1
	v.clk.Advance(5 * time.Second)
	v.tick(v.e)
	refused := v.latest(1)
	if refused.State != store.AttemptSending || refused.Issues != 1 {
		t.Fatalf("expected refused engineering retry: %+v", refused)
	}
	v.cfg.Bindings[0].Runtime = &provenance.Runtime{Model: "rollout-model", ReasoningEffort: "high", Arm: "trial", SystemPrompt: "rollout guidance"}
	v.e.Release()
	v.e = v.engine("engineering-runtime-restart")
	v.clk.Advance(20 * time.Second)
	v.tick(v.e)
	next := v.latest(1)
	if next.MessageID == refused.MessageID || next.State != store.AttemptAccepted || next.ContextID != session || next.Provenance.Model != first.Model || next.Provenance.ReasoningEffort != "high" {
		t.Fatalf("retry did not retain the pinned session runtime: %+v", next)
	}
	if v.run(1).Provenance != first {
		t.Fatal("rewrote an already executed run's snapshot")
	}
}

func TestRefusedCoderRetryBudgetKeepsFirstAcceptedProvenance(t *testing.T) {
	v := provenanceEnv(t)
	v.cfg.MaxIssues, v.cfg.FinalLookups = 1, 1
	v.e.Release()
	v.e = v.engine("bounded-refusals")
	v.kg.notAccepted = 2
	v.its.add(1, "coder", 101, "HL-7", "Fix it.")
	v.tick(v.e)
	v.clk.Advance(v.cfg.DispatchWindow)
	v.tick(v.e)
	old := v.latest(1)
	if old.Issues != 2 || old.State != store.AttemptSending {
		t.Fatal("expected two definitive refusals")
	}
	v.cfg.Bindings[0].Runtime = &provenance.Runtime{Model: "new", ReasoningEffort: "high", Arm: "trial", SystemPrompt: "new guidance"}
	v.e.Release()
	v.e = v.engine("bounded-refusals-rollout")
	v.clk.Advance(v.cfg.DispatchWindow)
	v.tick(v.e)
	next := v.latest(1)
	if next.ID == old.ID || next.State != store.AttemptAccepted || v.run(1).Provenance != next.Provenance || next.Provenance.Model != "new" {
		t.Fatalf("exhausted refused attempt retained a stale run snapshot: %+v", next)
	}
}

func TestTrialArmRounds(t *testing.T) {
	// Each case lists the round kinds and the round that escalates. Review
	// and CI fix rounds count against separate thresholds.
	for _, tc := range []struct {
		name  string
		kinds []string
		limit int
	}{
		{"review", []string{"review", "review", "review"}, 3},
		{"ci", []string{"ci", "ci"}, 2},
		{"two reviews and a CI fix", []string{"review", "review", "ci", "ci"}, 4},
		{"a CI fix and three reviews", []string{"ci", "review", "review", "review"}, 4},
		// A required check that fails in the merge group ejects the PR. That
		// round is a CI fix too, not a review round.
		{"queue CI", []string{"queue", "queue"}, 2},
		{"two reviews and a queue CI fix", []string{"review", "review", "queue", "queue"}, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := provenanceEnv(t)
			b := &v.cfg.Bindings[0]
			b.Review.MaxReviewRounds = 6
			b.Arms = []provenance.Arm{{Name: "luna", Model: "gpt-6-luna", ReasoningEffort: "high", Weight: 1}}
			v.e.Release()
			v.e = v.engine("trial")
			v.its.add(1, "coder", 101, "HL-7", "Fix the issue.")
			v.tick(v.e)
			initial := v.run(1).Provenance
			if initial.Arm != "luna" || initial.Model != "gpt-6-luna" {
				t.Fatal(initial)
			}
			session := v.work(101).SessionID
			// Drain the trial and restart before rework. Re-selecting by weight
			// would now send the item to control one or two rounds too early.
			b.Arms[0].Weight = 0
			b.Arms = append(b.Arms, provenance.Arm{Name: "control", Model: b.Runtime.Model, ReasoningEffort: b.Runtime.ReasoningEffort, Weight: 1})
			v.e.Release()
			v.e = v.engine("draining-trial")
			for i := 1; i <= tc.limit; i++ {
				head := fmt.Sprintf("%040x", i)
				v.gh.push("factory/HL-7", head, "fix: issue")
				v.kg.finish(v.kg.lastTask(), kagent.StateCompleted, "Pushed.", nil)
				v.clk.Advance(5 * time.Second)
				v.tick(v.e)
				switch tc.kinds[i-1] {
				case "ci":
					v.gh.check(head, "test", 100, "failure")
				case "queue":
					group := fmt.Sprintf("group-%d", i)
					v.gh.green(head)
					v.gh.review(1, "APPROVED", "reviewer", head, "")
					v.poll()
					v.gh.mergeGroup(1, group)
					v.poll()
					v.gh.check(group, "test", 100, "failure")
					v.gh.eject(1)
				default:
					v.gh.review(1, "CHANGES_REQUESTED", "reviewer", head, "Fix the timeout.")
				}
				v.poll()
				rounds := v.rounds()
				if len(rounds) != i {
					t.Fatalf("rounds=%d want %d", len(rounds), i)
				}
				wi := v.work(101)
				want := "luna"
				if i == tc.limit {
					want = "control"
				}
				if rounds[i-1].Provenance.Arm != want || wi.FirstArm != "luna" || wi.Escalated != (i == tc.limit) || (wi.SessionID != session) != (i == tc.limit) {
					t.Fatalf("round %d: work=%+v run=%+v", i, wi, rounds[i-1])
				}
			}
		})
	}
}

// These issue keys exercise all three buckets in the Homelab allocation.
// Read each run back from Postgres and compare it with the actual Send target.
func TestWeightedCoderRunColumns(t *testing.T) {
	arms := []provenance.Arm{
		{Name: "control", Model: "gpt-6.2-astra", ReasoningEffort: "xhigh", Weight: 70},
		{Name: "astra-high", Model: "gpt-6.2-astra", ReasoningEffort: "high", Weight: 15},
		{Name: "luna", Model: "gpt-6-luna", ReasoningEffort: "xhigh", Weight: 15},
	}
	for i, key := range []string{"HL-1", "HL-3", "HL-9"} {
		t.Run(key, func(t *testing.T) {
			v := provenanceEnv(t)
			b := &v.cfg.Bindings[0]
			b.Arms = arms
			b.Runtime.Model, b.Runtime.ReasoningEffort = arms[0].Model, arms[0].ReasoningEffort
			v.e.Release()
			v.e = v.engine("weighted")
			v.its.add(1, "coder", 101, key, "Fix the issue.")
			v.tick(v.e)
			got := v.run(1).Provenance
			want := arms[i]
			agent := b.KagentAgent
			if i != 0 {
				agent += "-" + want.Name
			}
			sends := v.kg.Sends()
			if len(sends) != 1 || sends[0].agent.Name != agent || got.Arm != want.Name || got.Model != want.Model || got.ReasoningEffort != want.ReasoningEffort {
				t.Fatalf("sends=%v run=%+v want agent=%s arm=%+v", sends, got, agent, want)
			}
		})
	}
}

func TestCoderArmSystemPromptOverride(t *testing.T) {
	v := provenanceEnv(t)
	b := &v.cfg.Bindings[0]
	const armPrompt = "rendered system guidance\nDefault to the factory-run MCP tools."
	b.Arms = []provenance.Arm{
		{Name: "code-runner", Model: "gpt-6.2-astra", ReasoningEffort: "xhigh", Weight: 1, SystemPrompt: armPrompt},
	}
	v.kg.servedPrompt = armPrompt
	v.e.Release()
	v.e = v.engine("arm-prompt")

	v.its.add(1, "coder", 101, "HL-99", "Fix the issue.")
	v.tick(v.e)

	sends := v.kg.Sends()
	if len(sends) != 1 || sends[0].agent.Name != b.KagentAgent+"-code-runner" {
		t.Fatalf("sends=%+v want single dispatch to %s-code-runner", sends, b.KagentAgent)
	}
	var recorded string
	if err := v.st.DB.QueryRow(`SELECT guidance_system_prompt FROM delivery_attempt WHERE run_id=1`).Scan(&recorded); err != nil {
		t.Fatal(err)
	}
	if recorded != armPrompt {
		t.Fatalf("guidance_system_prompt=%q want %q", recorded, armPrompt)
	}
}

func TestConnectorReplacementWithoutPushedBranchFallsBackToBaseBranch(t *testing.T) {
	v := provenanceEnv(t)
	v.cfg.MaxIssues, v.cfg.FinalLookups = 1, 1
	v.e.Release()
	v.e = v.engine("connector-replacement-no-branch")

	// Initial run completes without pushing the work branch (for example, a
	// turn that stopped on a coder hold before opening a PR).
	v.its.add(1, "coder", 101, "HL-7", "Fix the issue.")
	v.tick(v.e)
	firstSession := v.work(101).SessionID
	if firstSession == "" {
		t.Fatal("initial run did not attach a session")
	}
	v.kg.finish(v.kg.lastTask(), kagent.StateCompleted, "Factory-blocked: Need clarification before editing.", nil)
	v.clk.Advance(5 * time.Second)
	v.tick(v.e)

	// Start a connector-origin resume round with no recorded PR head.
	if _, err := v.st.DB.Exec(`UPDATE work_item SET state = 'review', coder_hold_at = NULL WHERE id = $1`, v.work(101).ID); err != nil {
		t.Fatal(err)
	}
	round, err := v.st.StartRound(v.ctx, v.st.DB, v.work(101), "Resume the held turn.", "", "")
	if err != nil {
		t.Fatalf("StartRound: %v", err)
	}
	if !round.Connector() || round.RoundHeadSHA != "" {
		t.Fatalf("unexpected round: %+v", round)
	}

	// Attempt 1 in the old session is definitively refused on every send, so
	// refusedFailure drops work_item.session_id and records Attempt 2 as an
	// initial replacement with context_id="".
	v.kg.notAccepted = 3
	v.tick(v.e)
	v.clk.Advance(v.cfg.DispatchWindow)
	v.tick(v.e)
	v.clk.Advance(v.cfg.DispatchWindow)
	v.tick(v.e)
	v.clk.Advance(v.cfg.DispatchWindow)
	v.tick(v.e)

	next := v.latest(round.ID)
	if next.Kind != "initial" || next.State != store.AttemptAccepted || next.ContextID == "" || next.ContextID == firstSession {
		t.Fatalf("replacement attempt did not recover in a fresh session: %+v", next)
	}
	mainSHA := strings.Repeat("a", 40)
	if next.Provenance.BaseSHA != mainSHA || next.AnalysisMainSHA != mainSHA {
		t.Fatalf("replacement provenance did not fall back to base branch: base=%q analysis=%q want %q",
			next.Provenance.BaseSHA, next.AnalysisMainSHA, mainSHA)
	}
	if wi := v.work(101); wi.SessionID != next.ContextID {
		t.Fatalf("work item session=%q want %q", wi.SessionID, next.ContextID)
	}
}

func TestBranchHeadFailureDoesNotLeakPromptSession(t *testing.T) {
	for _, tc := range []struct {
		name     string
		setup    func(*env)
		teardown func(*env)
	}{
		{
			name: "work-branch-read-error",
			setup: func(v *env) {
				v.gh.baseErr = errors.New("branch read unavailable")
			},
			teardown: func(v *env) {
				v.gh.baseErr = nil
			},
		},
		{
			name: "analysis-main-read-error",
			setup: func(v *env) {
				v.gh.push("factory/HL-7", strings.Repeat("b", 40), "wip")
				v.gh.branchErr = map[string]error{"main": &github.HTTPError{Status: 503}}
			},
			teardown: func(v *env) {
				delete(v.gh.branchErr, "main")
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := provenanceEnv(t)
			created := 0
			v.kg.onPromptCreate = func(string) { created++ }
			tc.setup(v)
			v.its.add(1, "coder", 101, "HL-7", "Fix it.")
			v.tick(v.e)
			v.clk.Advance(time.Minute)
			v.tick(v.e)

			if created != 0 || len(v.kg.Sends()) != 0 {
				t.Fatalf("failed provenance leaked sessions: created=%d sends=%d", created, len(v.kg.Sends()))
			}
			tc.teardown(v)
			v.tick(v.e)
			if created != 1 || len(v.kg.Sends()) != 1 || v.latest(1).State != store.AttemptAccepted {
				t.Fatalf("recovery after transient read error failed: created=%d sends=%d attempt=%+v",
					created, len(v.kg.Sends()), v.latest(1))
			}
		})
	}
}

func TestConnectorRoundWithRecordedHeadFailsCleanlyWhenBranchMissing(t *testing.T) {
	v := provenanceEnv(t)
	v.its.add(1, "coder", 101, "HL-7", "Fix the issue.")
	v.tick(v.e)
	head := strings.Repeat("b", 40)
	v.gh.push("factory/HL-7", head, "fix: issue")
	v.kg.finish(v.kg.lastTask(), kagent.StateCompleted, "Pushed.", nil)
	v.clk.Advance(5 * time.Second)
	v.tick(v.e)

	// Clear the session (as StartIdleRetry / escalation / refusedFailure does)
	// and delete the previously pushed PR branch before the review round issues.
	if _, err := v.st.DB.Exec(`UPDATE work_item SET session_id = NULL WHERE id = $1`, v.work(101).ID); err != nil {
		t.Fatal(err)
	}
	round, err := v.st.StartRound(v.ctx, v.st.DB, v.work(101), "Address review feedback.", head, "tree-1")
	if err != nil {
		t.Fatalf("StartRound: %v", err)
	}
	if round.RoundHeadSHA != head {
		t.Fatalf("RoundHeadSHA=%q want %q", round.RoundHeadSHA, head)
	}
	v.gh.mu.Lock()
	v.gh.branchErr = map[string]error{"factory/HL-7": github.ErrNotFound}
	v.gh.mu.Unlock()

	leaked := 0
	v.kg.onPromptCreate = func(string) { leaked++ }

	v.tick(v.e)

	gotRun, err := v.st.GetRun(v.ctx, round.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotRun.State != store.RunClosed {
		t.Fatalf("connector round with missing branch did not close: state=%q reason=%q", gotRun.State, gotRun.ClosedReason)
	}
	if !strings.Contains(gotRun.ClosedReason, "work branch factory/HL-7 not found") {
		t.Fatalf("unexpected closed reason: %q", gotRun.ClosedReason)
	}
	att := v.latest(round.ID)
	if att.State != store.AttemptFailed || att.Issues != 0 {
		t.Fatalf("attempt=%+v want failed with 0 issues", att)
	}
	if wi := v.work(101); wi.State != store.WorkReview {
		t.Fatalf("work item state=%q want %q", wi.State, store.WorkReview)
	}
	if leaked != 0 || len(v.kg.Sends()) != 1 {
		t.Fatalf("missing branch leaked a session or sent: leaked=%d sends=%d", leaked, len(v.kg.Sends()))
	}
}

func TestDeletedPromptSessionRetiresUnacceptedAttempt(t *testing.T) {
	v := provenanceEnv(t)
	var keys []string
	v.kg.onPromptCreate = func(key string) { keys = append(keys, key) }
	v.kg.notAccepted = 1
	v.its.add(1, "coder", 101, "HL-7", "Fix it.")
	v.tick(v.e)

	first := v.latest(1)
	if first.State != store.AttemptSending || first.ContextID != "" || len(keys) != 1 {
		t.Fatalf("expected definitively refused initial attempt: %+v keys=%v", first, keys)
	}
	if _, err := v.kg.DeleteSession(v.ctx, "ctx-"+keys[0]); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}

	// Next poll sees FailedPrecondition ("request_id belongs to a deleted
	// Session") and retires the unaccepted attempt for a fresh MessageID.
	v.clk.Advance(20 * time.Second)
	v.tick(v.e)
	retired, err := v.st.GetAttempt(v.ctx, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if retired.State != store.AttemptFailed || retired.ErrorClass != "runtime_changed" {
		t.Fatalf("old attempt not retired: %+v", retired)
	}
	pending := v.latest(1)
	if pending.ID == first.ID || pending.MessageID == first.MessageID || pending.State != store.AttemptSending {
		t.Fatalf("expected fresh replacement attempt waiting for next poll: %+v", pending)
	}

	// Following poll creates a new prompt session with the fresh MessageID and sends.
	v.tick(v.e)
	accepted := v.latest(1)
	if accepted.ID != pending.ID || accepted.State != store.AttemptAccepted || accepted.ContextID == "" || accepted.ContextID == "ctx-"+keys[0] {
		t.Fatalf("replacement did not recover in a fresh prompt session: %+v", accepted)
	}
	if len(v.kg.Sends()) != 2 {
		t.Fatalf("sends=%d want 2", len(v.kg.Sends()))
	}
}
