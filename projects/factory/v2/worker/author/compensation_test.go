package author

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

type fakeFencingClient struct {
	gen     int64
	state   string
	intents map[string]WriteIntentRecord
}

func (f *fakeFencingClient) StopWorkItem(_ context.Context, key string) (WorkItemGenerationRecord, error) {
	f.gen++
	f.state = "stopped"
	return WorkItemGenerationRecord{WorkItemKey: key, StopGeneration: f.gen, State: f.state}, nil
}

func (f *fakeFencingClient) ReserveWriteIntent(_ context.Context, key string, req ReserveIntentRequest) (WriteIntentRecord, bool, error) {
	if req.ExpectedStopGeneration != f.gen {
		return WriteIntentRecord{}, false, ErrStaleGeneration
	}
	if f.intents == nil {
		f.intents = map[string]WriteIntentRecord{}
	}
	if cur, ok := f.intents[req.IntentID]; ok {
		return cur, false, nil
	}
	rec := WriteIntentRecord{
		IntentID:       req.IntentID,
		WorkItemKey:    key,
		StopGeneration: req.ExpectedStopGeneration,
		ActionKind:     req.ActionKind,
		PayloadDigest:  req.PayloadDigest,
		Status:         IntentStatusReserved,
	}
	f.intents[req.IntentID] = rec
	return rec, true, nil
}

func (f *fakeFencingClient) SettleWriteIntent(_ context.Context, _ string, intentID string, req SettleIntentRequest) (WriteIntentRecord, error) {
	rec := f.intents[intentID]
	rec.Status = req.Status
	if req.ExternalID != "" {
		rec.ExternalID = req.ExternalID
	}
	f.intents[intentID] = rec
	return rec, nil
}

func (f *fakeFencingClient) GetWorkItemState(_ context.Context, key string) (WorkItemStateRecord, error) {
	var out []WriteIntentRecord
	for _, it := range f.intents {
		out = append(out, it)
	}
	return WorkItemStateRecord{
		Generation: WorkItemGenerationRecord{WorkItemKey: key, StopGeneration: f.gen, State: f.state},
		Intents:    out,
	}, nil
}

type fakeCompGitHub struct {
	prs       map[int]*PullRequestRecord
	branchPR  *PullRequestRecord
	dequeued  []string
	commented []int
	closed    []int
	closeErr  error
}

func (g *fakeCompGitHub) GetPullRequest(_ context.Context, _, _ string, number int) (*PullRequestRecord, error) {
	return g.prs[number], nil
}

func (g *fakeCompGitHub) FindOpenPullRequestByBranch(_ context.Context, _, _, _ string) (*PullRequestRecord, error) {
	return g.branchPR, nil
}

func (g *fakeCompGitHub) CreatePullRequest(context.Context, string, string, string, string, string, string) (*PullRequestRecord, error) {
	return nil, nil
}

func (g *fakeCompGitHub) UpdatePullRequest(context.Context, string, string, int, string, string) (*PullRequestRecord, error) {
	return nil, nil
}

func (g *fakeCompGitHub) CommentPullRequest(_ context.Context, _, _ string, number int, _ string) (int64, error) {
	g.commented = append(g.commented, number)
	return int64(number * 10), nil
}

func (g *fakeCompGitHub) ClosePullRequest(_ context.Context, _, _ string, number int) error {
	if g.closeErr != nil {
		return g.closeErr
	}
	g.closed = append(g.closed, number)
	if pr := g.prs[number]; pr != nil {
		pr.State = "closed"
	}
	return nil
}

func (g *fakeCompGitHub) EnqueuePullRequest(context.Context, string, string, string, string, string) (string, error) {
	return "QUEUED", nil
}

func (g *fakeCompGitHub) DequeuePullRequest(_ context.Context, _, _, prNodeID string) error {
	g.dequeued = append(g.dequeued, prNodeID)
	return nil
}

func (g *fakeCompGitHub) GetRefSHA(context.Context, string, string, string) (string, error) {
	return "", nil
}

type fakeTracker struct {
	comments []CommentRequest
}

func (tr *fakeTracker) PutHumanGate(context.Context, string, string, HumanGateRequest) (HumanGateResponse, error) {
	return HumanGateResponse{ID: 1, Revision: 1, Created: true}, nil
}

func (tr *fakeTracker) PutRunReceipt(context.Context, int64, string, RunReceiptRequest) (RunReceiptResponse, error) {
	return RunReceiptResponse{ID: 2, Revision: 1, Created: true}, nil
}

func (tr *fakeTracker) PutProposal(context.Context, string, string, ProposalRequest) (ProposalResponse, error) {
	return ProposalResponse{ID: 3, Revision: 1, Created: true}, nil
}

func (tr *fakeTracker) DecideProposal(context.Context, string, string, DecideProposalRequest) (DecideProposalResponse, error) {
	return DecideProposalResponse{ID: 3, CommentID: 4, Revision: 2, Decided: true, Created: true}, nil
}

func (tr *fakeTracker) PutComment(_ context.Context, _ int64, _ string, req CommentRequest) (CommentResponse, error) {
	tr.comments = append(tr.comments, req)
	return CommentResponse{ID: int64(100 + len(tr.comments)), Revision: 1, Created: true}, nil
}

func TestCompensateStoppedWorkItemHOME138(t *testing.T) {
	ctx := context.Background()

	t.Run("dequeues late enqueue and comments and closes late-created PR", func(t *testing.T) {
		fencing := &fakeFencingClient{
			gen:   1,
			state: "stopped",
			intents: map[string]WriteIntentRecord{
				"enqueue-1": {IntentID: "enqueue-1", ActionKind: IntentActionEnqueuePR, Status: IntentStatusSettled, ExternalID: "pr#501:NODE_501"},
			},
		}
		gh := &fakeCompGitHub{
			prs: map[int]*PullRequestRecord{
				501: {Number: 501, NodeID: "NODE_501", State: "open", InMergeQueue: true},
				502: {Number: 502, NodeID: "NODE_502", State: "open", InMergeQueue: false},
			},
			// PR #502 was created after a lost HTTP response and discovered on the branch!
			branchPR: &PullRequestRecord{Number: 502, NodeID: "NODE_502", State: "open"},
		}
		tr := &fakeTracker{}

		res, err := CompensateStoppedWorkItem(ctx, fencing, gh, tr, StopCompensationInput{
			WorkItemKey:    "wi/homelab/HOME/HOME-138",
			IssueID:        138,
			IssueKey:       "HOME-138",
			Repository:     "jomcgi-org/homelab",
			Branch:         "factory/home-138",
			StopGeneration: 1,
			RequestedBy:    "joe",
			Reason:         "operator stop",
		})
		if err != nil {
			t.Fatalf("CompensateStoppedWorkItem: %v", err)
		}
		if res.MovedIssueToDone {
			t.Fatal("stopped work item must never be moved to Done")
		}
		if len(res.DequeuedPRNumbers) != 1 || res.DequeuedPRNumbers[0] != 501 {
			t.Fatalf("expected PR #501 dequeued, got %+v", res.DequeuedPRNumbers)
		}
		if len(res.ClosedPRNumbers) != 2 || len(gh.commented) != 2 || len(gh.closed) != 2 {
			t.Fatalf("expected both PR #501 and late PR #502 commented and closed: res=%+v", res)
		}
		if fencing.intents["enqueue-1"].Status != IntentStatusCompensated {
			t.Fatalf("expected intent marked compensated, got %+v", fencing.intents["enqueue-1"])
		}
	})

	t.Run("records already-merged PR without moving stopped issue to Done", func(t *testing.T) {
		fencing := &fakeFencingClient{
			gen:   1,
			state: "stopped",
			intents: map[string]WriteIntentRecord{
				"pr-1": {IntentID: "pr-1", ActionKind: IntentActionCreatePR, Status: IntentStatusSettled, ExternalID: "pr#600:NODE_600"},
			},
		}
		gh := &fakeCompGitHub{
			prs: map[int]*PullRequestRecord{
				600: {Number: 600, NodeID: "NODE_600", State: "closed", Merged: true},
			},
		}
		tr := &fakeTracker{}

		res, err := CompensateStoppedWorkItem(ctx, fencing, gh, tr, StopCompensationInput{
			WorkItemKey:    "wi/homelab/HOME/HOME-139",
			IssueID:        139,
			IssueKey:       "HOME-139",
			Repository:     "jomcgi-org/homelab",
			StopGeneration: 1,
		})
		if err != nil {
			t.Fatalf("CompensateStoppedWorkItem(merged): %v", err)
		}
		if res.MovedIssueToDone {
			t.Fatal("stopped work item with already-merged PR must NOT move issue to Done")
		}
		if len(res.MergedPRNumbers) != 1 || res.MergedPRNumbers[0] != 600 || res.RecordedCommentID == 0 {
			t.Fatalf("expected merged PR #600 recorded via keyed comment, got %+v", res)
		}
		if len(tr.comments) != 1 || !strings.Contains(tr.comments[0].Body, "without moving the stopped issue to Done") {
			t.Fatalf("unexpected tracker comment: %+v", tr.comments)
		}
	})

	t.Run("comments once when the close needs a retry", func(t *testing.T) {
		pr := &PullRequestRecord{Number: 700, NodeID: "NODE_700", State: "open"}
		fencing := &fakeFencingClient{gen: 1, state: "stopped"}
		gh := &fakeCompGitHub{prs: map[int]*PullRequestRecord{700: pr}, branchPR: pr, closeErr: errors.New("HTTP 502")}
		in := StopCompensationInput{
			WorkItemKey:    "wi/homelab/HOME/HOME-140",
			IssueKey:       "HOME-140",
			Repository:     "jomcgi-org/homelab",
			Branch:         "factory/home-140",
			StopGeneration: 1,
		}
		if _, err := CompensateStoppedWorkItem(ctx, fencing, gh, &fakeTracker{}, in); err == nil {
			t.Fatal("a failed close must fail the attempt")
		}
		gh.closeErr = nil
		res, err := CompensateStoppedWorkItem(ctx, fencing, gh, &fakeTracker{}, in)
		if err != nil {
			t.Fatalf("CompensateStoppedWorkItem(retry): %v", err)
		}
		if len(gh.commented) != 1 || !slices.Equal(gh.closed, []int{700}) || res.CompensatedCount != 0 {
			t.Fatalf("expected one comment, PR #700 closed and no compensated intent: commented=%v closed=%v res=%+v", gh.commented, gh.closed, res)
		}
	})
}

func TestHTTPWorkItemFencingClientStaleGeneration409(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/intents/reserve"):
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]string{"factory_error": "stale_generation"})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/stop"):
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(WorkItemGenerationRecord{WorkItemKey: "k1", StopGeneration: 2, State: "stopped"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cli := &HTTPWorkItemFencingClient{BaseURL: srv.URL}
	gen, err := cli.StopWorkItem(context.Background(), "k1")
	if err != nil || gen.StopGeneration != 2 {
		t.Fatalf("StopWorkItem = %+v err=%v", gen, err)
	}
	_, _, err = cli.ReserveWriteIntent(context.Background(), "k1", ReserveIntentRequest{
		IntentID:               "i1",
		ExpectedStopGeneration: 1,
		ActionKind:             IntentActionGuardedPush,
		PayloadDigest:          "sha256:abc",
	})
	if !IsStaleGeneration(err) {
		t.Fatalf("expected IsStaleGeneration(err)=true, got %v", err)
	}
}
