package store_test

import (
	"context"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/connector/store"
)

// Each round starts with a fresh engineering retry budget. Infrastructure
// failures in earlier rounds must not leave a later round with no retry.
func TestEachRoundStartsWithAFreshEngineeringRetryBudget(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name  string
		start func(*store.Store, *store.WorkItem) (*store.Run, error)
	}{
		{"review", func(st *store.Store, w *store.WorkItem) (*store.Run, error) {
			return st.StartRound(ctx, st.DB, w, "prompt", "abc", "tree")
		}},
		{"rebase", func(st *store.Store, w *store.WorkItem) (*store.Run, error) {
			return st.StartRebaseRound(ctx, st.DB, w, "prompt", "abc", "tree")
		}},
		{"split", func(st *store.Store, w *store.WorkItem) (*store.Run, error) {
			return st.StartSplitRound(ctx, st.DB, w, "prompt", "abc", "tree")
		}},
		{"recut", func(st *store.Store, w *store.WorkItem) (*store.Run, error) {
			pr, err := st.RecordPullRequest(ctx, st.DB, store.PullRequest{WorkItemID: w.ID, Number: 9, NodeID: "PR_9", URL: "https://example.test/9", HeadSHA: "abc", State: "open"})
			if err != nil {
				return nil, err
			}
			return st.StartRecut(ctx, st.DB, w, pr, "prompt", "abc", "tree")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := open(t)
			b := store.Binding{Name: "repo", Owner: "org", Repo: "repo", BaseBranch: "main", ItsaplanProject: "HL", KagentNamespace: "ns", KagentAgent: "coder", BranchPrefix: "factory/"}
			if err := st.UpsertBinding(ctx, b); err != nil {
				t.Fatal(err)
			}
			if _, _, err := st.RecordClaim(ctx, store.ClaimedRun{ID: 7, AgentKey: "coder", IssueID: 707, IssueKey: "HL-707", Attempt: 1}); err != nil {
				t.Fatal(err)
			}
			w, _, err := st.ResolveWorkItem(ctx, 7, store.NewWorkItem{Binding: b, IssueID: 707, IssueKey: "HL-707", AgentKey: "coder"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := st.DB.ExecContext(ctx, `UPDATE work_item SET state='review', engineering_retries=2 WHERE id=$1`, w.ID); err != nil {
				t.Fatal(err)
			}
			round, err := tc.start(st, w)
			if err != nil {
				t.Fatal(err)
			}
			var tree string
			if err := st.DB.QueryRowContext(ctx, `SELECT round_head_tree FROM run WHERE id=$1`, round.ID).Scan(&tree); err != nil || tree != "tree" {
				t.Fatalf("stored tree=%q err=%v", tree, err)
			}
			var retries int
			var state string
			if err := st.DB.QueryRowContext(ctx, `SELECT engineering_retries, state FROM work_item WHERE id=$1`, w.ID).Scan(&retries, &state); err != nil {
				t.Fatal(err)
			}
			if retries != 0 || state != store.WorkActive {
				t.Fatalf("after a %s round: engineering_retries=%d state=%s; want 0 and %s", tc.name, retries, state, store.WorkActive)
			}
		})
	}
}
