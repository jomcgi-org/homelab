package dispatch

import (
	"database/sql"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/github"
	"github.com/jomcgi/homelab/projects/factory/connector/internal/pgtest"
	"github.com/jomcgi/homelab/projects/factory/connector/store"
)

func TestTransitionSequences(t *testing.T) {
	started := time.Now()
	seeds := make([]int64, 200)
	for i := range seeds {
		seeds[i] = int64(i + 1)
	}
	if raw, ok := os.LookupEnv("FACTORY_TRANSITION_SEED"); ok {
		seed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		seeds = []int64{seed}
	}
	st, err := store.Open(pgtest.NewDB(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.DB.Close()
	writer, err := st.TryAcquireWriter(t.Context(), "transitions")
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Release()
	binding := store.Binding{Name: "repo", Owner: "org", Repo: "repo", BaseBranch: "main", ItsaplanProject: "HL", KagentNamespace: "ns", KagentAgent: "coder", BranchPrefix: "factory/"}
	if err := st.UpsertBinding(t.Context(), binding); err != nil {
		t.Fatal(err)
	}
	for i, seed := range seeds {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) { transitionSequence(t, st, writer, binding, int64(i+1), seed) })
	}
	if elapsed := time.Since(started); elapsed >= time.Minute {
		t.Fatalf("transition sequences took %s, budget is 60s", elapsed)
	}
}

func transitionSequence(t *testing.T, st *store.Store, writer *store.Writer, binding store.Binding, issue, seed int64) {
	ctx := t.Context()
	rng := rand.New(rand.NewSource(seed))
	work := store.NewWorkItem{Binding: binding, IssueID: issue, IssueKey: fmt.Sprintf("HL-%d", issue), AgentKey: fmt.Sprintf("coder-%d", issue)}
	step := 0
	event := "setup"
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("step %d %s: %v", step, event, err)
		}
	}
	var runs []*store.Run
	var wi *store.WorkItem
	claim := func() {
		id := issue*100 + int64(len(runs)+1)
		r, _, err := st.RecordWriterClaim(ctx, writer, store.ClaimedRun{ID: id, AgentKey: work.AgentKey, IssueID: issue, IssueKey: work.IssueKey, Attempt: 1})
		must(err)
		wi, _, err = st.ResolveWorkItem(ctx, r.ID, work)
		must(err)
		must(st.SetRunState(ctx, st.DB, r.ID, store.RunWaiting, ""))
		runs = append(runs, r)
	}
	claim()
	detail := github.PullRequestDetail{HeadMessage: "fix: change\n\nActivation: none"}
	detail.HeadSHA, detail.BaseRef = "head-0", "main"
	policy := ReviewPolicy{TrustedReviewers: []string{"reviewer"}}
	heads := []string{detail.HeadSHA}
	var approved string
	var pr *store.PullRequest
	var stoppedThrough int64
	var stoppedCompleted int
	completed := func() int {
		var n int
		must(st.DB.QueryRow(`SELECT count(*) FROM delivery_attempt a JOIN run r ON r.id=a.run_id WHERE r.work_item_id=$1 AND r.id<=$2 AND a.state='completed'`, wi.ID, stoppedThrough).Scan(&n))
		return n
	}
	events := []string{"claim", "start", "finish", "fail", "stop work", "stop run", "record PR", "approve", "new head", "merge"}
	done := false
	for step = 1; step <= 30; step++ {
		priorRuns := len(runs)
		event = events[rng.Intn(len(events))]
		r, err := st.GetRun(ctx, runs[rng.Intn(len(runs))].ID)
		must(err)
		switch event {
		case "claim":
			if rng.Intn(2) == 0 {
				claim()
			} else {
				// Transport redelivery keeps the run identity.
				_, _, err := st.RecordWriterClaim(ctx, writer, store.ClaimedRun{ID: r.ID, AgentKey: r.AgentKey, IssueID: issue, IssueKey: work.IssueKey, Attempt: r.Attempt + 1})
				must(err)
			}
		case "start":
			busy, err := st.CountBusyRuns(ctx, r.AgentKey, r.ID)
			must(err)
			if busy == 0 && r.State == store.RunWaiting && !r.StopRequested && wi.State != store.WorkStopped {
				must(st.SetRunState(ctx, st.DB, r.ID, store.RunDispatched, ""))
				msg := fmt.Sprintf("%d-%d", issue, step)
				a, err := st.RecordAttempt(ctx, st.DB, store.Attempt{RunID: r.ID, RunAttempt: r.Attempt, WorkItemEpoch: wi.Epoch, Kind: "initial", WriterEpoch: writer.Epoch, DecisionID: msg, MessageID: msg, KagentNamespace: "ns", KagentAgent: "coder"})
				must(err)
				_, err = st.MarkIssued(ctx, writer, a, r.Attempt, time.Now())
				must(err)
			}
		case "finish", "fail":
			a, err := st.LatestAttempt(ctx, r.ID)
			must(err)
			if a != nil && a.Open() {
				err = st.AttemptTx(ctx, writer, r, wi, a, func(tx *sql.Tx) error {
					state := store.AttemptFailed
					if event == "finish" {
						state = store.AttemptCompleted
						if err := st.FinishTurn(ctx, tx, wi.ID, a.ID); err != nil {
							return err
						}
					}
					if err := st.FinishAttempt(ctx, tx, a.ID, state, "", ""); err != nil {
						return err
					}
					return st.SetRunState(ctx, tx, r.ID, store.RunClosed, event)
				})
				if !errors.Is(err, store.ErrAttemptChanged) {
					must(err)
				}
			}
		case "stop work":
			stopped, err := st.StopWork(ctx, wi.ID, "operator stop", "operator")
			must(err)
			if stopped {
				if n := completed(); n != stoppedCompleted {
					t.Fatalf("step %d: stopped completions %d", step, n)
				}
				stoppedThrough = runs[len(runs)-1].ID
				stoppedCompleted = completed()
			}
		case "stop run":
			_, err := st.StopMergedRun(ctx, r.ID)
			must(err)
		case "record PR", "new head":
			if event == "new head" {
				detail.HeadSHA = fmt.Sprintf("head-%d", step)
				heads = append(heads, detail.HeadSHA)
			}
			if event == "record PR" || pr != nil {
				pr, err = st.RecordPullRequest(ctx, st.DB, store.PullRequest{WorkItemID: wi.ID, Number: int(issue), NodeID: work.IssueKey, State: "open", HeadSHA: detail.HeadSHA})
				must(err)
			}
		case "approve":
			approved = heads[rng.Intn(len(heads))]
			detail.Reviews = append(detail.Reviews, github.Review{State: "APPROVED", Author: "reviewer", CommitSHA: approved})
		case "merge":
			if pr != nil {
				_, err = st.MarkMerged(ctx, st.DB, pr, "merge", time.Now())
				must(err)
			}
		}
		wi, err = st.GetWorkItem(ctx, wi.ID)
		must(err)
		var active int
		must(st.DB.QueryRow(`SELECT count(*) FROM run WHERE work_item_id=$1 AND state NOT IN ('waiting','closed','stale') AND stopped_reason IS NULL`, wi.ID).Scan(&active))
		if n := completed(); active > 1 || n != stoppedCompleted {
			t.Fatalf("step %d %s: active=%d stopped completions=%d want %d", step, event, active, n, stoppedCompleted)
		}
		if done && wi.State == store.WorkActive && len(runs) == priorRuns {
			t.Fatalf("step %d %s reactivated done work", step, event)
		}
		if len(runs) > priorRuns {
			done = false
		}
		done = done || wi.State == store.WorkDone
		if pr != nil && gateOpen(&policy, "main", pr, &detail, nil, nil) != (approved == detail.HeadSHA) {
			t.Fatalf("step %d %s: enqueue gate on %s with approval for %q", step, event, detail.HeadSHA, approved)
		}
	}
}
