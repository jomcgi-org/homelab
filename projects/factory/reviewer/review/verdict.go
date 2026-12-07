// invariant: FACT-9
// invariant: FACT-10
package review

// The functions in this file turn findings, the human gate and merge groups
// into a check conclusion and write it. REVIEW.md "Joe decides" gates this
// file, not the rest of engine.go (Joe's decision, HOME-1769).

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/jomcgi/homelab/projects/factory/connector/github"
	"github.com/jomcgi/homelab/projects/factory/connector/itsaplan"
	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
)

// retainGate carries PR facts across cached heads without importing approval.
func (e *Engine) retainGate(b *Binding, pr github.PullRequest, g *Gate, fresh bool) (*Gate, bool) {
	if g == nil {
		g = &Gate{ObservedLabels: gateLabels(b, pr.Labels)}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	key := fmt.Sprintf("%s#%d", b.Name, pr.Number)
	m := e.contexts[key]
	if m == nil {
		m = &heldContext{head: pr.HeadSHA, token: g.ContextToken, labels: append([]string(nil), g.Labels...), shared: g.SharedHead, recovery: g.RecoveryEpoch != ""}
		e.contexts[key] = m
	}
	headChanged := m.head != pr.HeadSHA && (m.shared || m.recovery || len(m.labels) > 0)
	changed := fresh || headChanged
	for _, label := range g.Labels {
		if !slices.Contains(m.labels, label) {
			m.labels = append(m.labels, label)
			changed = true
		}
	}
	changed = changed || (g.SharedHead && !m.shared) || (g.RecoveryEpoch != "" && !m.recovery)
	m.shared, m.recovery, m.head = m.shared || g.SharedHead, m.recovery || g.RecoveryEpoch != "", pr.HeadSHA
	if changed && (m.shared || m.recovery || len(m.labels) > 0) {
		m.token = rand.Text()
	}
	if m.token == "" || g.ContextToken == m.token {
		return g, false
	}
	imported := (m.shared && !g.SharedHead) || (m.recovery && g.RecoveryEpoch == "") || slices.ContainsFunc(m.labels, func(l string) bool { return !slices.Contains(g.Labels, l) })
	g.Labels, g.SharedHead, g.ContextToken = append([]string(nil), m.labels...), m.shared, m.token
	if !fresh || headChanged || imported {
		g.RecoveryEpoch, g.RecoveryPR, m.recovery = e.epoch, pr.Number, true
		g.resetApproval(e.cfg.Now())
	}
	return g, true
}

func sharedHeadOutcome(prev *github.CheckRun, labels []string, now time.Time) Outcome {
	o := Outcome{Conclusion: ConclusionFailure, Output: github.CheckRunOutput{
		Title: "Unambiguous PR context required",
		Summary: "This commit has duplicate PRs, an incomplete PR listing, or a review belonging to another PR. Close, draft or move duplicates; the listing must be complete. " +
			"The remaining PR will receive a new review and require fresh human approval.\n\n" + duplicateHeadMarker + "\n\n" + gateOnlyMarker,
	}, Comment: &CommentUpdate{Verdict: VerdictHold, Headline: "Another ready PR shares this commit", Note: "Close, draft or move the duplicate."}}
	var st State
	if prev != nil {
		st, _ = LoadState(prev.Text) // Keep prior findings available to a later head.
	}
	if st.Gate == nil {
		st.Gate = &Gate{}
	}
	st.Gate.SharedHead = true
	for _, label := range labels {
		if !slices.Contains(st.Gate.Labels, label) {
			st.Gate.Labels = append(st.Gate.Labels, label)
			st.Gate.resetApproval(now)
		}
	}
	o.Output.Text = encodeState(st)
	o.Output.Summary = keepEnqueueHistory(o.Output.Summary, prev)
	return o
}

func (e *Engine) holdSharedHead(ctx context.Context, b *Binding, pr github.PullRequest, prev *github.CheckRun, labels []string) *github.CheckRun {
	key := headKey{b.Name, pr.HeadSHA}
	pending := e.pendingHold(key)
	if pending != nil {
		prev = pending
	}
	now := e.cfg.Now().UTC()
	o := sharedHeadOutcome(prev, labels, now)
	previous := ""
	if prev != nil {
		previous = prev.Text
	}
	o.Output.Text = recordComment(o.Output.Text, previous, pr.HeadSHA, o.Comment)
	if pending == nil && sharedHeadHeld(prev) && o.Output.Text == prev.Text {
		return prev
	}
	run, err := e.createReviewVerdict(ctx, b, github.CheckRunWrite{
		Name: e.cfg.CheckName, HeadSHA: pr.HeadSHA, ExternalID: MessageID(b.repo(), pr.Number, pr.HeadSHA),
		Status: "completed", Conclusion: o.Conclusion, StartedAt: &now, CompletedAt: &now, Output: &o.Output,
	})
	if err != nil {
		e.ghError(ctx, e.prLog(b, pr), b, "create_check", err)
		// Revoke an existing pass even if creating its replacement failed.
		if prev != nil && prev.ID > 0 {
			run, err = e.updateReviewVerdict(ctx, b, prev.ID, github.CheckRunWrite{
				Status: "completed", Conclusion: o.Conclusion, CompletedAt: &now, Output: &o.Output,
			})
		}
		if err != nil {
			e.rememberHold(key, prev, o)
			return nil
		}
	}
	e.mu.Lock()
	delete(e.pendingHolds, key)
	e.mu.Unlock()
	trace.SpanFromContext(ctx).SetAttributes(attribute.String("review.verdict", o.Conclusion))
	e.queueCompletedComment(ctx, b, pr, run, o.Output.Text, o.Comment)
	return run
}

// Pending intent fences this process; startup recovery fences after a restart.
func (e *Engine) rememberHold(key headKey, prev *github.CheckRun, o Outcome) {
	run := &github.CheckRun{HeadSHA: key.sha}
	if prev != nil {
		*run = *prev
	}
	run.Status, run.Conclusion = "completed", o.Conclusion
	run.Summary, run.Text = o.Output.Summary, o.Output.Text
	e.mu.Lock()
	e.pendingHolds[key] = run
	e.mu.Unlock()
}

// recoveryGate applies the PR's recovery to its gate. A gate an earlier
// process held only for recovery clears once this process confirms the PR's
// context; a recovery hold with any other reason stays as it is.
func (e *Engine) recoveryGate(b *Binding, pr github.PullRequest, gate *Gate) (*Gate, bool) {
	r := e.recoveryOf(b, pr)
	if gate == nil {
		if r == recoveryClear {
			return nil, false
		}
		gate = &Gate{ObservedLabels: gateLabels(b, pr.Labels)}
	}
	hold := func() bool {
		gate.RecoveryEpoch, gate.RecoveryPR = e.epoch, pr.Number
		gate.resetApproval(e.cfg.Now())
		return true
	}
	changed := false
	if gate.RecoveryEpoch != "" && gate.RecoveryPR != pr.Number {
		changed = hold() // Another PR's recovery baseline cannot approve this PR.
	}
	switch r {
	case recoveryClear:
		if gate.recoveryOnly() && gate.RecoveryEpoch != e.epoch {
			gate.RecoveryEpoch, gate.RecoveryPR = "", 0
			gate.ApprovalAfter, gate.ApprovalSnapshot, gate.ApprovalNonce, gate.Approver = time.Time{}, nil, "", ""
			changed = true
		}
	case recoveryShared:
		if !gate.SharedHead {
			gate.SharedHead = true
			gate.resetApproval(e.cfg.Now())
			changed = true
		}
	default:
		if gate.RecoveryEpoch == "" {
			changed = hold()
		}
	}
	return gate, changed
}

// gather reads the PR's changed files and the previous round's state.
func (e *Engine) gather(ctx context.Context, b *Binding, pr github.PullRequest, l *slog.Logger) (*inputs, error) {
	files, err := e.gh.PullRequestFiles(ctx, b.repo(), pr.Number)
	if err != nil {
		e.ghError(ctx, l, b, "files", err)
		return nil, err
	}
	prior, head, unknown, err := e.previousState(ctx, b, pr)
	if err != nil {
		return nil, errors.Join(errPriorStateUnread, err)
	}
	if unknown != "" {
		l.WarnContext(ctx, "previous review state is incomplete; retaining the hold and asking for a full review", "reason", unknown)
	}
	comparison, err := e.prComparison(ctx, b, pr)
	if err != nil {
		return nil, err
	}
	base := comparison.MergeBase
	size, err := e.comparisonSize(ctx, b, pr, comparison)
	if err != nil {
		return nil, err
	}
	scopes := make(map[string]*RuleFile)
	for _, f := range files {
		if f.Status == "added" {
			for dir := path.Dir(f.Path); ; dir = path.Dir(dir) {
				scopes[path.Join(dir, invariantFile)] = nil
				if dir == "." || dir == "/" {
					break
				}
			}
		}
	}
	// One read of the base tree serves the policy and the fidelity record.
	gh := &treeMemo{GitHub: e.gh}
	policy, err := readInvariantPolicy(ctx, gh, b.repo(), base, scopes)
	if err != nil {
		e.ghError(ctx, l, b, "invariants", err)
		return nil, err
	}
	window := &rowWindow{gh: e.gh, b: b, policyHead: pr.BaseSHA, now: e.cfg.Now()}
	weakened, err := policy.weakened(ctx, gh, b.repo(), base, pr.HeadSHA, files, window)
	if err != nil {
		e.ghError(ctx, l, b, "invariants", err)
		return nil, err
	}
	gate := humanGate(b, changedPaths(files), pr.Labels, weakened)
	if prior.Gate.held() {
		if gate == nil {
			gate = &Gate{ObservedLabels: gateLabels(b, pr.Labels)}
		}
		gate.inherit(prior.Gate)
	}
	return &inputs{
		invariantScopes: scopes, invariantBase: base, windowExpiry: window.expiry, issues: e.issueContext(ctx, b, pr, files),
		files: files, size: size, quotaDiff: quotaDiffDigest(b, pr), gate: gate,
		prior: prior, priorHead: head, priorUnknown: unknown,
		// Observe only: the record is made after the gate and feeds no verdict.
		fidelity: e.observeFidelity(ctx, gh, b, base, pr.HeadSHA, files, l),
		weakened: weakened,
	}, nil
}

// joeDecisions are the trusted comments by a human approver: Joe's, not
// those of every login whose comments reach the prompt.
func joeDecisions(b *Binding, pr github.PullRequest, comments []github.Comment) Decisions {
	d := Decisions{Repo: b.repo(), Number: pr.Number}
	for _, c := range comments {
		if authorControlsComment(c) && containsFold(b.HumanApprovers, c.Author) && !machineComment(c.Body) {
			d.Comments = append(d.Comments, c)
		}
	}
	return d
}

// gateFindings counts a gate's human-gate findings.
func gateFindings(g *Gate) int {
	if g == nil {
		return 0
	}
	return len(g.Findings)
}

// outcome reads a quiescent task. Only a parsed report can pass, and a
// gated head passes only once its human approved it.
func (e *Engine) outcome(ctx context.Context, code trace.Span, round int, b *Binding, pr github.PullRequest, task *kagent.Task, in *inputs, decisionComment int64, l *slog.Logger) result {
	footer := e.footer(b, pr, task.ID)
	switch task.Status.State {
	case kagent.StateCompleted, kagent.StateInputRequired:
		var r *Report
		var err error
		if in.reuse != nil {
			r = in.reuse.report(in.prior)
		} else {
			reply := ReplyText(task)
			r, err = ParseReport(reply)
			if err != nil {
				l.WarnContext(ctx, "the review reply has no usable report", "task", task.ID, "error", err, "reply_bytes", len(reply))
				return result{reason: "the reviewer's reply had no usable findings report: " + oneLine(err.Error(), maxTitle) + "."}
			}
		}
		restoreExposures(r, in.prior)
		validateSuggestions(r, b, in)
		findings, verdict := codeReviewResult(r, in.prior.Previous(), b.ItsaplanProject)
		recordFindings(code, findings)
		code.SetAttributes(attribute.String("review.verdict", verdict), attribute.String("review.outcome", "assessed"))
		code.AddEvent("report parsed")
		code.End()
		// Only a usable code review starts the goal check, which costs a
		// second model call.
		commits := e.commitMessages(ctx, b, pr, "", l)
		key := goalKey(in.issues)
		if key == "" {
			in.goal = nil // The State keeps no answer for another issue.
		} else {
			in.goal = e.goalCheck(ctx, b, pr, round, in, r, headActivation(pr.HeadSHA, commits), l)
		}
		assessActivation(r, pr.HeadSHA, commits)
		prior := in.prior.Previous()
		if _, err := e.interdiff(ctx, b, pr, in, l); err != nil {
			// review reads the interdiff before outcome; never assess without it.
			return result{reason: "the reviewer could not read the changes since the previous review: " + oneLine(err.Error(), maxTitle) + "."}
		}
		scope, err := e.laterScope(ctx, b, pr, in, l)
		if err != nil {
			return result{reason: "the reviewer could not read the changes since the previous review: " + oneLine(err.Error(), maxTitle) + "."}
		}
		if in.prior.Incomplete || !in.prior.ClearedComplete() {
			scope = nil // A fixed finding missing from the record could be lowered.
		}
		r = scope.Lower(r, prior, in.prior.Cleared)
		// The service's own evidence findings are added after lowering, so
		// none of them is ever lowered.
		if e.cfg.ModelChecks && modelPaths(in.files) {
			// The service derives every required run from the diff and runs
			// it on its sidecar. An agent receipt for the same run is a
			// cross-check; the sidecar's own receipts replace the agent's
			// copies, so a published counterexample is always the verified one.
			verified, err := e.verifyModelRuns(ctx, b, pr.HeadSHA, serviceModelRuns(pr.HeadSHA, in.files, r.ModelRuns))
			if err != nil {
				return result{reason: "incomplete independent model verification: " + err.Error()}
			}
			// The pr-checks gate below covers the replay targets.
			r.ModelRuns, r.SimulationHead, r.modelFindings = verified, pr.HeadSHA, nil
			if err := r.applyModelRuns(pr.HeadSHA, in.files); err != nil {
				return result{reason: err.Error()}
			}
			if len(r.ModelRuns) > 0 && !slices.ContainsFunc(r.ModelRuns, func(run modelRun) bool {
				return run.Status == "violation" && !(run.Mode == "check" && run.Invariant != "" && expectedModelViolation[run.Config] == run.Invariant)
			}) {
				// Each model supplies data to its corresponding Go replay target.
				if !slices.ContainsFunc(b.RequiredChecks, func(c Check) bool { return c.Name == "pr-checks" }) {
					return result{reason: "the binding has no required PR simulation check"}
				}
				if green, err := e.requiredGreen(ctx, b, pr.HeadSHA, l); err != nil || !green {
					return result{reason: "the PR simulation check has no successful result for this head"}
				}
			}
		}
		applyIssueFindings(r, in.issues)
		if b.ItsaplanProject != "" {
			applyGoal(r, prior, b.ItsaplanProject, key, in.goal)
		}
		var decisions Decisions
		// Only conversation comments captured in the prompt can justify a
		// finding. Approval reviews are read separately by the human gate.
		if len(in.promptVersions) > 0 {
			comments, err := e.gh.PullRequestComments(ctx, b.repo(), pr.Number)
			if err != nil {
				e.ghError(ctx, l, b, "comments", err)
				return result{reason: "the reviewer could not verify the PR's trusted comments."}
			}
			decisions = joeDecisions(b, pr, comments)
			decisions.Comments = slices.DeleteFunc(decisions.Comments, func(c github.Comment) bool {
				return !containsFold(b.TrustedCommenters, c.Author) || !slices.Contains(in.promptVersions, DecisionStamp{ID: c.ID, Hash: bodyHash(c.Body), UpdatedAt: c.UpdatedAt})
			})
		}
		decisions.Carried = in.prior.Decisions
		recordFindings(trace.SpanFromContext(ctx), r.Findings)
		a := AssessDecided(r, prior, decisions)
		a.Earlier, a.EarlierPartial = decisions.Revalidate(in.prior.Cleared), !in.prior.ClearedComplete()
		a.Later = in.priorHead != "" && in.priorHead != pr.HeadSHA
		capped := e.reviewCap(ctx, b, pr, l)
		if capped == capApplied {
			a.AtCap()
		}
		for _, f := range a.Deferred {
			if f.Lowered != "" {
				l.InfoContext(ctx, "lowered a new finding outside the interdiff", "id", f.ID, "severity", f.Lowered)
			}
		}
		a.Incomplete, a.Overflow = in.prior.Incomplete, in.prior.Overflow
		a.TaskID = task.ID
		// Include the binding before Render decides whether the complete
		// state fits. The task's recorded digest was checked against this input.
		a.IssueDigest, a.Goal = issueDigest(in.issues), in.goal
		a.GoalKey = key
		gate := &Gate{ObservedLabels: []string{}}
		if in.gate != nil {
			*gate = *in.gate
		}
		gate.observeLabels(gateLabels(b, pr.Labels), e.cfg.Now())
		for _, f := range a.Gated {
			gate.Findings = append(gate.Findings, storable(f))
		}
		if !gate.Needed() {
			gate = nil
		} else {
			if gate.Approver, err = e.approval(ctx, b, pr, gate); err != nil {
				l.WarnContext(ctx, "could not verify the PR's approval; the human gate stays closed", "error", err)
			}
			if gate.approved() {
				a.Approved, a.Approver = gate.Findings, gate.Approver
				if gate.Authorship != "" {
					a.Approver = pr.Author
				}
			} else {
				if gate.held() {
					a.Blocking = append(a.Blocking, Blocked{Finding: gateFinding(b, gate)})
				}
				for _, f := range gate.Findings {
					a.Blocking = append(a.Blocking, Blocked{Finding: f})
				}
				sortBlocked(a.Blocking)
			}
		}
		st := stateOf(a, r, gate)
		if e.cfg.ModelChecks && modelPaths(in.files) {
			st.ModelFindings = r.modelFindings
			st.ModelDigest = modelFindingsDigest(st.ModelFindings)
		}
		st.OptionalIDs = optionalReviewIDs(in.prior.OptionalIDs, r, a)
		// Comments shown in this review already had their opportunity.
		if in.priorHead == pr.HeadSHA {
			st.DecisionComment = in.prior.DecisionComment
		}
		st.DecisionComment = max(st.DecisionComment, decisionComment)
		if in.semgrep != nil {
			// The goal check can run another model task after the code review.
			// Check scan freshness after both tasks, before saving the verdict.
			fresh := e.semgrepEvidence(ctx, b, pr, time.Time{})
			if *fresh.stamp() != *in.semgrep.stamp() {
				in.semgrep.Unavailable = "Semgrep evidence changed during the review; this head needs another review"
			}
			// Save the agent assessment before adding the service finding.
			// An agent finding with the same ID keeps its identity and severity.
			st.Semgrep = in.semgrep.stamp()
			enforceSemgrep(&a, in.semgrep)
		}
		a.Conclusion = ConclusionSuccess
		if len(a.Blocking) > 0 || a.Incomplete {
			a.Conclusion = ConclusionFailure
		}
		st.Round = round
		st.InvariantBase = in.invariantBase
		st.WindowExpiry = in.windowExpiry
		st.GatePathsDigest = gatePathsDigest(b.HumanGatePaths)
		st.Fidelity = in.fidelity.observation()
		st.Rounds = e.roundRecord(ctx, b, pr, in, &a, l) // Observe only (HOME-1519).
		st.PendingResolutions = in.prior.PendingResolutions
		if stored, _ := LoadState(encodeState(st)); !a.Incomplete && !stored.Incomplete {
			st.PendingResolutions = e.postInline(ctx, b, pr, &a, in, r)
		}
		st.ReviewCap = capped
		st.Basis = in.basis
		st.InterdiffTask = b.primary != nil || (in.reuse != nil && in.prior.InterdiffTask)
		o := render(a, r, gate, footer, &st)
		session := sessionAfter(b, pr, in, task)
		if in.reuse != nil {
			session = reuseSession(in.prior.Session, pr)
		}
		o.Output.Text = withSession(o.Output.Text, session)
		if stored, _ := LoadState(o.Output.Text); stored.Incomplete {
			a.Incomplete = true
		}

		o.Comment = reviewComment(a, r, b, gate)
		if summary := acceptanceSummary(st.Goal); !a.Incomplete && summary != "" && st.Goal.Head == pr.HeadSHA {
			body := summary + "\n\n" + *o.Comment.Findings
			o.Comment.Findings = &body
		}
		if block := fidelityComment(in.fidelity.observation()); block != "" && len(*o.Comment.Findings)+len(block) < maxFindings {
			body := *o.Comment.Findings + "\n\n" + block
			o.Comment.Findings = &body
		}
		// A retained low finding can survive even when omitted from this report.
		// Its identity may be absent from the bounded check output.
		if !a.Incomplete && a.DroppedLow == 0 {
			e.triageSemgrep(ctx, b, pr, in.semgrep, r, &o, a.Optional, a.Deferred)
		}
		if in.reuse != nil {
			o.Output.Summary = clip(in.reuse.note(), maxPreface) + o.Output.Summary
		}
		if in.priorUnknown != "" {
			// Render left maxPreface for this note, so the summary's tail
			// (the human-hold marker and footer) survives.
			o.Output.Summary = clip(fmt.Sprintf("The complete review state of an earlier head could not be recovered (%s). This head was reviewed in full; known unresolved findings still carry forward.\n\n",
				clip(in.priorUnknown, maxPreface-200)), maxPreface) + o.Output.Summary
		}
		return result{o: o, r: r, a: &a, session: session}
	}
	state := strings.ToLower(strings.TrimPrefix(task.Status.State, "TASK_STATE_"))
	status := ""
	if task.Status.Message != nil {
		status = clip(ReplyText(&kagent.Task{Status: task.Status}), 2000)
	}
	// The status text can be provider output; it stays in the logs.
	l.WarnContext(ctx, "the review task ended without a report", "task", task.ID, "state", state, "status", status)
	return result{reason: fmt.Sprintf("its task ended %s without a report; the reviewer's logs hold its status.", oneLine(state, 40))}
}

// approval is the configured human whose APPROVED review of the PR's head
// clears its gate, or empty. It also refreshes the transient authorship waiver.
func (e *Engine) approval(ctx context.Context, b *Binding, pr github.PullRequest, gate *Gate) (string, error) {
	gate.Authorship = ""
	reviews, err := e.gh.PullRequestReviews(ctx, b.repo(), pr.Number)
	if err != nil {
		e.ghError(ctx, e.prLog(b, pr), b, "reviews", err)
		return "", err
	}
	// Capture once per hold, only after a complete review read.
	if (gate.RecoveryEpoch != "" || !gate.ApprovalAfter.IsZero()) && gate.ApprovalSnapshot == nil {
		gate.ApprovalSnapshot = snapshotReviews(reviews, gate.ApprovalAfter, gate.RecoveryEpoch != "")
	}
	acknowledged := map[int64]bool{}
	// Authenticate body, author and editor together, including third-party edits.
	latest := latestDecisions(reviews)
	for _, author := range b.HumanApprovers {
		r := latest[strings.ToLower(author)]
		if r.ID <= 0 || r.NodeID == "" || r.State != "APPROVED" || r.CommitSHA != pr.HeadSHA ||
			!containsFold(b.HumanApprovers, r.Author) || (gate.RecoveryEpoch == "" && !r.SubmittedAt.Equal(gate.ApprovalAfter.Truncate(time.Second))) ||
			!acknowledges(r.Body, gate.ApprovalNonce) || approvalAfter(r, gate.ApprovalAfter, gate.ApprovalSnapshot, false) {
			continue
		}
		proof, err := e.gh.PullRequestReviewAcknowledgement(ctx, b.repo(), pr.Number, r.NodeID)
		if err != nil {
			e.ghError(ctx, e.prLog(b, pr), b, "review_acknowledgement", err)
			continue
		}
		if proof.State == "APPROVED" && proof.CommitSHA == pr.HeadSHA && strings.EqualFold(proof.Author, r.Author) &&
			((proof.Editor == "" && proof.LastEditedAt == nil) || (proof.LastEditedAt != nil && strings.EqualFold(proof.Editor, r.Author))) &&
			acknowledges(proof.Body, gate.ApprovalNonce) {
			acknowledged[r.ID] = true
		}
	}
	approver := approvedBy(b, reviews, pr.HeadSHA, gate.ApprovalAfter, gate.ApprovalSnapshot, acknowledged)
	if approver == "" && !gate.reviewRequired() {
		gate.Authorship, err = e.authorshipApproval(ctx, b, pr)
		if err != nil {
			e.ghError(ctx, e.prLog(b, pr), b, "authorship_approval", err)
		}
	}
	return approver, err
}

// reconcileGate revalidates completed human gates and persists changes.
// It returns the current check (nil on write failure) and whether to defer enqueue.
func (e *Engine) reconcileGate(ctx context.Context, b *Binding, pr github.PullRequest, run *github.CheckRun) (*github.CheckRun, bool) {
	if run.Title == "No review report" {
		return run, true
	}
	st, ok := LoadState(run.Text)
	if st.Semgrep != nil && (st.Semgrep.NoReport || !st.Semgrep.Verified) {
		return run, true
	}
	if !ok && run.Conclusion != ConclusionSuccess {
		return run, false
	}
	st.Incomplete = st.Incomplete || !ok
	if st.Incomplete && run.Conclusion == ConclusionSuccess {
		// Revoke the unsafe pass before potentially slow history/task reads.
		// Keep current labels even if recovery cannot finish this poll.
		if st.Gate == nil {
			st.Gate = &Gate{}
		}
		st.Gate.observeLabels(gateLabels(b, pr.Labels), e.cfg.Now())
		st.Gate.Approver = ""
		run = e.gateCheck(ctx, b, pr, run, st, ConclusionFailure,
			"Review state incomplete", incompleteStateMessage, nil, e.prLog(b, pr))
		if run == nil {
			return nil, true
		}
	}
	recovered, carried := false, false
	if st.Incomplete {
		before := st
		var rec replay
		st, rec = e.retrySameHeadHistory(ctx, b, pr, run, st)
		if rec == replayUnread {
			return run, true
		}
		recovered = rec == replayDone
		// A gap keeps it incomplete for good; persist the findings it carries.
		carried = rec == replayGap && (st.Overflow != before.Overflow || len(st.Blocking) != len(before.Blocking) ||
			gateFindings(st.Gate) != gateFindings(before.Gate))
	}
	if recovered && st.IssuesPending {
		return e.holdIssues(ctx, b, pr, run, st, nil), true
	}
	labels := gateLabels(b, pr.Labels)
	gate := &Gate{}
	if st.Gate != nil {
		*gate = *st.Gate
	}
	// Recompute the path decision against current base policy before trusting a saved pass.
	comparison, err := e.prComparison(ctx, b, pr)
	digest := gatePathsDigest(b.HumanGatePaths)
	refresh := err == nil && (st.InvariantBase != comparison.MergeBase || st.GatePathsDigest != digest)
	// A saved waiver depends on mutable review evidence and current main policy.
	// Read it each poll, but publish a replacement only when the decision changes.
	recheckWindow := st.WindowExpiry != 0
	if err == nil && (refresh || recheckWindow) {
		base := comparison.MergeBase
		var policy invariantPolicy
		policy, err = loadInvariantPolicy(ctx, e.gh, b.repo(), base)
		var files []github.PullRequestFile
		if err == nil {
			files, err = e.gh.PullRequestFiles(ctx, b.repo(), pr.Number)
		}
		window := &rowWindow{gh: e.gh, b: b, policyHead: pr.BaseSHA, now: e.cfg.Now()}
		var weakened []string
		if err == nil {
			weakened, err = policy.weakened(ctx, e.gh, b.repo(), base, pr.HeadSHA, files, window)
		}
		if err == nil {
			if current := humanGate(b, changedPaths(files), nil, weakened); current != nil {
				for _, p := range current.Paths {
					if !slices.Contains(gate.Paths, p) {
						gate.Paths = append(gate.Paths, p)
						refresh = true
					}
				}
			}
			st.InvariantBase = base
			refresh = refresh || st.WindowExpiry != window.expiry
			st.WindowExpiry = window.expiry
			st.GatePathsDigest = digest
		}
	}
	if err != nil {
		e.ghError(ctx, e.prLog(b, pr), b, "invariants", err)
		if run.Conclusion != ConclusionSuccess {
			return run, true
		}
		return e.gateCheck(ctx, b, pr, run, st, ConclusionFailure, policyWait, "The reviewer could not verify the base invariant policy.", &CommentUpdate{Verdict: VerdictHold, Headline: policyWait}, e.prLog(b, pr)), true
	}
	gate, recovery := e.recoveryGate(b, pr, gate)
	priorNonce := gate.ApprovalNonce
	changed := gate.observeLabels(labels, e.cfg.Now()) || recovery || recovered || carried || refresh
	events, err := e.gh.PullRequestLabelEvents(ctx, b.repo(), pr.Number)
	if err != nil {
		e.ghError(ctx, e.prLog(b, pr), b, "label_events", err)
		gate, retained := e.retainGate(b, pr, gate, priorNonce != gate.ApprovalNonce)
		changed = changed || retained
		if gate.Needed() {
			st.Gate = gate
		}
		if !changed && run.Conclusion == ConclusionFailure && strings.Contains(run.Summary, labelHistoryMarker) {
			return run, true
		}
		cur := e.gateCheck(ctx, b, pr, run, st, ConclusionFailure, "Waiting for hold history",
			"The reviewer could not read complete label history. It will retry before allowing this head to pass.\n\n"+labelHistoryMarker,
			&CommentUpdate{Verdict: VerdictHold, Headline: "Waiting for complete label history"}, e.prLog(b, pr))
		return cur, true
	}
	changed = gate.observeLabelEvents(b, events) || changed
	gate, retained := e.retainGate(b, pr, gate, priorNonce != gate.ApprovalNonce)
	changed = changed || retained
	if st.Incomplete {
		// No approval or review clears an incomplete state.
		gate.Approver, gate.Authorship = "", ""
		st.Gate = gate
		if changed || run.Conclusion != ConclusionFailure {
			return e.gateCheck(ctx, b, pr, run, st, ConclusionFailure,
				"Unresolved review findings", "The earlier review still blocks this head.",
				&CommentUpdate{Verdict: VerdictChanges, Headline: "Unresolved review findings", Gate: gate}, e.prLog(b, pr)), true
		}
		return run, true
	}
	if !gate.Needed() {
		// Complete label history ends a wait for it; a confirmed context
		// ends a hold an earlier process placed only for its restart.
		history := strings.Contains(run.Summary, labelHistoryMarker) || run.Title == policyWait
		if !recovered && !history && (!recovery || run.Conclusion == ConclusionSuccess) &&
			!(len(st.Blocking) > 0 && run.Conclusion != ConclusionFailure) {
			if refresh {
				return e.gateCheck(ctx, b, pr, run, st, run.Conclusion, run.Title, "The reviewer rechecked the gated paths.", nil, e.prLog(b, pr)), true
			}
			return run, len(st.Blocking) > 0
		}
		title, why := "Hold history checked", "The complete label history contains no human hold."
		if !history {
			title, why = "Review context recovered", "The reviewer confirmed this PR's context from GitHub after its restart, so no human hold remains."
		}
		st.Gate = gate
		if len(st.Blocking) > 0 {
			return e.gateCheck(ctx, b, pr, run, st, ConclusionFailure, "Blocking findings remain",
				why+" The review's other blocking findings still need to be resolved.",
				&CommentUpdate{Verdict: VerdictChanges, Headline: "Blocking findings remain"}, e.prLog(b, pr)), true
		}
		return e.gateCheck(ctx, b, pr, run, st, ConclusionSuccess, title, why,
			&CommentUpdate{Verdict: VerdictApproved, Headline: "No blocking findings"}, e.prLog(b, pr)), true
	}
	// Unreadable approval closes a pass, but creates no new sticky hold.
	before := gate.ApprovalSnapshot
	approver, _ := e.approval(ctx, b, pr, gate)
	changed = changed || before != gate.ApprovalSnapshot
	changed = changed || gate.Approver != approver
	gate.Approver = approver
	changed = changed || (gate.Authorship != "" && !strings.Contains(run.Summary, gate.Authorship))
	changed = changed || (gate.Authorship == "" && strings.Contains(run.Summary, authorshipPrefix))
	conclusion := ConclusionSuccess
	title, summary := "Human gate cleared by "+approver, fmt.Sprintf("%s approved this exact head, which clears its human gate.", approver)
	if gate.Authorship != "" {
		title, summary = "Human gate cleared by authorship", gate.Authorship
	}
	u := &CommentUpdate{Verdict: VerdictApproved, Headline: title, Note: gate.Authorship, Gate: gate}
	if !gate.approved() {
		conclusion = ConclusionFailure
		f := gateFinding(b, gate)
		title, summary = "Waiting for a human review", f.Title+". "+f.Detail+"\n\n"+gateOnlyMarker
		u = &CommentUpdate{Verdict: VerdictHuman, Headline: needsApproval(b), Gate: gate}
		if gate.ApprovalNonce != "" {
			u.Note = acknowledgeNote(gate)
		}
	}
	if len(st.Blocking) > 0 {
		conclusion, title = ConclusionFailure, "Blocking findings remain"
		summary = strings.ReplaceAll(summary, gateOnlyMarker, "") + "\n\nThe review's other blocking findings still need to be resolved."
		u.Verdict, u.Headline = VerdictChanges, title
	}
	if !changed && conclusion == run.Conclusion {
		return run, !gate.approved() || len(st.Blocking) > 0
	}
	l := e.prLog(b, pr)
	st.Gate = gate // Keep the cleared record, session and both evidence bindings.
	cur := e.gateCheck(ctx, b, pr, run, st, conclusion, title, summary, u, l)
	if cur != nil && conclusion == ConclusionFailure && run.Conclusion == ConclusionSuccess {
		e.notifyGate(ctx, b, l, "the current human gate")
	}
	return cur, true
}

// gateCheck posts a new review check run on the head that changes only its
// human gate; the earlier run keeps the review's findings.
func (e *Engine) gateCheck(ctx context.Context, b *Binding, pr github.PullRequest, prev *github.CheckRun, st State, conclusion, title, summary string, u *CommentUpdate, l *slog.Logger) *github.CheckRun {
	now := e.cfg.Now().UTC()
	if conclusion == ConclusionSuccess && st.windowExpired(now) {
		conclusion, title, summary = ConclusionFailure, policyWait, "The row exception expired. The reviewer will recheck the invariant policy."
		u = &CommentUpdate{Verdict: VerdictHold, Headline: title, Note: summary}
	}
	st.TaskID = e.sourceTask(b, prev, st)
	text := encodeState(st)
	if saved, _ := LoadState(text); saved.Incomplete {
		conclusion, title, summary = ConclusionFailure, "Review state incomplete", incompleteStateMessage
		u = &CommentUpdate{Verdict: VerdictHold, Headline: title, Note: incompleteStateMessage, Gate: st.Gate}
		if st.Gate.held() {
			f := gateFinding(b, st.Gate)
			summary += "\n\n" + f.Title + ". " + f.Detail
		}
	}
	summary += fmt.Sprintf("\n\nThe review's findings are on the earlier `%s` check run", e.cfg.CheckName)
	if prev.URL != "" {
		summary += " (" + prev.URL + ")"
	}
	summary += "."
	summary += ownedSection(st)
	if !st.Incomplete && st.Goal != nil && st.Goal.Head == pr.HeadSHA && st.Goal.ReplyRevision > 0 {
		summary += "\n\n" + itsaplan.GoalReplyReviewed(st.Goal.ReplyRevision)
	}
	summary = keepEnqueueHistory(summary, prev)
	text = recordComment(text, prev.Text, pr.HeadSHA, u)
	run, err := e.createReviewVerdict(ctx, b, github.CheckRunWrite{
		Name: e.cfg.CheckName, HeadSHA: pr.HeadSHA, ExternalID: MessageID(b.repo(), pr.Number, pr.HeadSHA),
		Status: "completed", Conclusion: conclusion, StartedAt: &now, CompletedAt: &now,
		Output: &github.CheckRunOutput{Title: title, Summary: summary, Text: text},
	})
	if err != nil {
		e.ghError(ctx, l, b, "create_check", err)
		return nil
	}
	e.m.ReviewsCompleted.WithLabelValues(b.Name, conclusion).Inc()
	approver := ""
	if st.Gate != nil {
		approver = st.Gate.Approver
	}
	l.InfoContext(ctx, "human gate check posted", "conclusion", conclusion, "approver", approver)
	e.queueCompletedComment(ctx, b, pr, run, run.Text, u)
	return run
}

// complete finishes the check run. GitHub refusing the annotations (an
// unknown path, say) completes it without them. A failure leaves the check
// in progress; the next poll re-attaches and completes it again.
func (e *Engine) complete(ctx context.Context, b *Binding, run *github.CheckRun, o Outcome, l *slog.Logger) bool {
	now := e.cfg.Now().UTC()
	o.Output.Summary = keepEnqueueHistory(o.Output.Summary, run)
	if o.Conclusion == ConclusionCancelled && o.Output.Text == "" {
		o.Output.Text = run.Text // Cancellation must not erase findings needed after another hold.
	}
	w := github.CheckRunWrite{ExternalID: run.ExternalID, Status: "completed", Conclusion: o.Conclusion, CompletedAt: &now, Output: &o.Output}
	_, err := e.updateReviewVerdict(ctx, b, run.ID, w)
	var he *github.HTTPError
	if errors.As(err, &he) && he.Status == http.StatusUnprocessableEntity && len(o.Output.Annotations) > 0 {
		l.WarnContext(ctx, "GitHub refused the review's annotations; completing without them", "error", err)
		o.Output.Annotations = nil
		o.Output.Summary += "\n\nGitHub refused this review's line annotations; the findings above are complete."
		_, err = e.updateReviewVerdict(ctx, b, run.ID, w)
	}
	if err != nil {
		e.ghError(ctx, l, b, "update_check", err)
		l.ErrorContext(ctx, "completing the review check failed; the next poll re-attaches", "conclusion", o.Conclusion)
		if strings.Contains(o.Output.Summary, duplicateHeadMarker) {
			e.rememberHold(headKey{b.Name, run.HeadSHA}, run, o)
		}
		return false
	}
	// A cancellation can arrive while the code check is active. The verdict
	// belongs to the review that owns the GitHub check run.
	if work, ok := ctx.Value(reviewUsageKey{}).(*spanUsage); ok {
		work = work.root()
		work.span.SetAttributes(attribute.String("review.verdict", o.Conclusion))
		work.completed = true
	} else {
		// A check completed outside its review worker (for example a
		// superseded head) ends that review's parked root.
		key := headKey{b.Name, run.HeadSHA}
		ts, recorded := resumedTrace(run)
		ended := e.endParked(func(p *parkedRoot) bool {
			return p.key == key && (!recorded || formatParent(p.usage.span.SpanContext()) == ts.Parent)
		}, o.Conclusion)
		if !ended && recorded {
			// An earlier process stopped during this review.
			_, root := restoreRoot(ctx, ts, github.PullRequest{Number: ts.PR, HeadSHA: run.HeadSHA})
			root.SetAttributes(attribute.String("review.verdict", o.Conclusion))
			root.End()
		}
	}
	e.m.ReviewsCompleted.WithLabelValues(b.Name, o.Conclusion).Inc()
	l.InfoContext(ctx, "review check completed", "conclusion", o.Conclusion, "title", o.Output.Title)
	return true
}

func (e *Engine) expiredPass(write github.CheckRunWrite) bool {
	if write.Conclusion != ConclusionSuccess || write.Output == nil {
		return false
	}
	st, ok := LoadState(write.Output.Text)
	return ok && st.windowExpired(e.cfg.Now())
}

// Record verdicts only after GitHub accepts a PR check write. Merge-group
// checks and output-only updates do not represent PR review transitions.
func (e *Engine) createReviewVerdict(ctx context.Context, b *Binding, write github.CheckRunWrite) (*github.CheckRun, error) {
	if e.expiredPass(write) {
		return nil, errors.New("invariant window expired before check publication")
	}
	run, err := e.gh.CreateCheckRun(ctx, b.repo(), write)
	if err == nil {
		e.observeReviewVerdict(ctx, b, run, write.Conclusion)
	}
	return run, err
}

func (e *Engine) updateReviewVerdict(ctx context.Context, b *Binding, id int64, write github.CheckRunWrite) (*github.CheckRun, error) {
	if e.expiredPass(write) {
		return nil, errors.New("invariant window expired before check publication")
	}
	run, err := e.gh.UpdateCheckRun(ctx, b.repo(), id, write)
	if err == nil {
		e.observeReviewVerdict(ctx, b, run, write.Conclusion)
	}
	return run, err
}

const policyWait = "Waiting for invariant policy"

func (st State) windowExpired(now time.Time) bool {
	return st.WindowExpiry != 0 && now.Unix() >= st.WindowExpiry
}

// reviewPassed requires complete persisted evidence as well as a successful
// conclusion. Callers use only this poll's reconciled check: reconcileGate
// revalidates approval, including authorship evidence that is never persisted.
func reviewPassed(run *github.CheckRun, now time.Time) bool {
	if run == nil || run.Status != "completed" || run.Conclusion != ConclusionSuccess {
		return false
	}
	st, ok := LoadState(run.Text)
	return ok && !st.windowExpired(now) && !st.Incomplete && !st.IssuesPending && len(st.Blocking) == 0 &&
		(st.Semgrep == nil || st.Semgrep.Verified && !st.Semgrep.NoReport)
}

const groupExpiryPrefix = "Invariant waiver expires at Unix time "

type groupCheck struct {
	conclusion string
	expiry     int64
}

// mergeGroups posts the review check on each merge group commit, whose
// required checks GitHub evaluates again: success when this poll read a
// pass on the queued PR's head, failure when it read a non-pass. A group
// posted as passing is checked on every readable poll: once its PR's head
// stops passing (a hold label or a newer review), the group gets a failing
// check, so the queue cannot merge it on the earlier pass. The group's
// other PRs are ahead of it in the queue and carry their own groups.
//
// A PR in unknown, or every PR when reviews is nil, has no readable review
// state this poll (for example a GitHub rate limit). Its group gets no new
// conclusion and the next poll tries again (HOME-751, Joe's 2026-12-03
// decision). A group with no posted check never passes on an unread state;
// if no poll reads it, the queue's own check timeout removes it. A group
// that already passed keeps its pass until the next readable poll or its recorded waiver deadline.
func (e *Engine) mergeGroups(ctx context.Context, b *Binding, prs []github.PullRequest, reviews map[int]*github.CheckRun, unknown map[int]bool) {
	stamp := make(map[int]queuePollPR, len(prs))
	for _, pr := range prs {
		run := reviews[pr.Number]
		if prev, ok := b.queuePRs[pr.Number]; ok && unknown[pr.Number] && prev.head == pr.HeadSHA && prev.updated.Equal(pr.UpdatedAt) {
			// An unread PR (say outside a focused tick) keeps its last stamp,
			// so it alone does not force a queue read.
			stamp[pr.Number] = prev
			continue
		}
		stamp[pr.Number] = queuePollPR{
			head: pr.HeadSHA, updated: pr.UpdatedAt,
			passed:   reviewPassed(run, e.cfg.Now()),
			enqueued: run != nil && strings.Contains(run.Summary, enqueuedMarker),
		}
	}
	now := e.cfg.Now()
	repo := b.repo()
	heads, refErr := e.gh.MergeGroupHeads(ctx, repo, b.BaseBranch)
	entries := b.queueEntries
	if refErr != nil || !now.Before(b.queueRefreshAt) || !maps.Equal(stamp, b.queuePRs) || !maps.Equal(heads, b.queueHeads) {
		var err error
		entries, err = e.gh.MergeQueueEntries(ctx, repo, b.BaseBranch)
		b.queueRefreshAt = time.Time{}
		if err != nil {
			e.ghError(ctx, e.log.With("binding", b.Name, "repo", repo), b, "merge_queue", err)
			// Cached groups may still have deadlines even when queue discovery fails.
			entries = b.queueEntries
			reviews = nil
		}
		confirmed := map[string]bool{}
		for _, entry := range entries {
			if entry.HeadCommit != "" {
				confirmed[entry.HeadCommit] = true
			}
		}
		// A ref change can race the GraphQL read. Retry discovery next poll
		// unless both snapshots agree on the group commits.
		if err == nil && refErr == nil && maps.Equal(confirmed, heads) {
			b.queueRefreshAt = now.Add(5 * time.Minute)
			b.queuePRs, b.queueHeads, b.queueEntries = stamp, heads, entries
		} else if refErr == nil {
			// REST identifies live group commits even when GraphQL cannot identify
			// their PR. Recover existing deadlines without authorizing a new pass.
			for sha := range heads {
				if !confirmed[sha] {
					entries = append(entries, github.MergeQueueEntry{HeadCommit: sha})
				}
			}
		}
	}
	if len(e.groups) > maxGroups {
		clear(e.groups)
	}
	for _, en := range entries {
		key := repo + "@" + en.HeadCommit
		if en.HeadCommit == "" || e.groups[key].conclusion == ConclusionFailure {
			continue // a failed group cannot merge; GitHub removes it
		}
		l := e.log.With("binding", b.Name, "repo", repo, "pr", en.Number, "sha", en.PRHeadSHA, "merge_group", en.HeadCommit)
		posted := e.groups[key]
		if posted.conclusion == "" {
			existing, err := e.reviewCheck(ctx, b, en.HeadCommit)
			if err != nil {
				continue
			}
			if existing != nil {
				posted.conclusion = ConclusionFailure
				if existing.Status == "completed" && existing.Conclusion == ConclusionSuccess {
					posted.conclusion = ConclusionSuccess
					if raw, ok := strings.CutPrefix(existing.Text, groupExpiryPrefix); ok {
						posted.expiry, _ = strconv.ParseInt(raw, 10, 64)
					}
				}
				e.groups[key] = posted
				if posted.conclusion == ConclusionFailure {
					continue
				}
			}
		}
		now := e.cfg.Now().UTC()
		unread := en.Number == 0 || reviews == nil || unknown[en.Number]
		expired := posted.expiry != 0 && now.Unix() >= posted.expiry
		if unread && !expired {
			l.DebugContext(ctx, "merge group check deferred: the queued PR's review state is unread this poll")
			continue
		}
		review := reviews[en.Number] // Only this poll can authorize the queued head.
		passed := !unread && reviewPassed(review, now) && review.HeadSHA == en.PRHeadSHA
		o := github.CheckRunOutput{
			Title:   "Reviewed in the queued PR",
			Summary: fmt.Sprintf("This merge group commit adds PR #%d, whose head %s passed `%s`.", en.Number, short(en.PRHeadSHA), e.cfg.CheckName),
		}
		next := groupCheck{conclusion: ConclusionSuccess}
		if passed {
			state, _ := LoadState(review.Text)
			next.expiry = state.WindowExpiry
			if next.expiry != 0 {
				o.Text = groupExpiryPrefix + strconv.FormatInt(next.expiry, 10)
			}
		}
		switch {
		case posted.conclusion == "" && !passed:
			next.conclusion = ConclusionFailure
			o.Title = "Queued PR not reviewed"
			o.Summary = fmt.Sprintf("PR #%d's head %s has no passing `%s`, so this merge group cannot merge.", en.Number, short(en.PRHeadSHA), e.cfg.CheckName)
		case posted.conclusion == "":
		case !passed:
			// The queued head stopped passing after its group's check, say
			// for a hold label: the group must not merge on the earlier pass.
			next.conclusion = ConclusionFailure
			if expired {
				o.Title = "Queued PR waiver expired"
				o.Summary = fmt.Sprintf("The invariant waiver for merge group %s expired at %s.", short(en.HeadCommit), time.Unix(posted.expiry, 0).UTC().Format(time.RFC3339))
				break
			}
			o.Title = "Queued PR no longer passes"
			o.Summary = fmt.Sprintf("PR #%d's head %s no longer passes `%s` (a hold or a newer review), so this merge group cannot merge.",
				en.Number, short(en.PRHeadSHA), e.cfg.CheckName)
		case posted.expiry == next.expiry:
			continue // posted and still passing with the same deadline
		}
		_, err := e.gh.CreateCheckRun(ctx, repo, github.CheckRunWrite{
			Name: e.cfg.CheckName, HeadSHA: en.HeadCommit, Status: "completed", Conclusion: next.conclusion,
			StartedAt: &now, CompletedAt: &now, Output: &o,
		})
		if err != nil {
			e.ghError(ctx, l, b, "create_check", err)
			continue
		}
		e.groups[key] = next
		e.m.MergeGroupChecks.WithLabelValues(b.Name, next.conclusion).Inc()
		l.InfoContext(ctx, "merge group check posted", "conclusion", next.conclusion)
	}
}
