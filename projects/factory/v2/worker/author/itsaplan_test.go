package author

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/conflict"
)

func TestItsaplanClientKeyedRoutesAndNonRetryable409(t *testing.T) {
	ctx := context.Background()

	var paths []string
	var methods []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-key") != "test-api-key" {
			http.Error(w, "missing key", http.StatusUnauthorized)
			return
		}
		methods = append(methods, r.Method)
		paths = append(paths, r.URL.Path)

		switch r.URL.Path {
		case "/projects/HOME/factory-human-gates/gate-1":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(HumanGateResponse{ID: 10, GateKey: "gate-1", Revision: 1, Created: true})
		case "/issues/42/factory-run-receipts/rcpt-1":
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(RunReceiptResponse{ID: 20, IssueID: 42, ReceiptKey: "rcpt-1", Revision: 1, Created: false})
		case "/projects/HOME/factory-proposals/prop-1":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(ProposalResponse{ID: 30, ProposalKey: "prop-1", Revision: 1, Created: true})
		case "/projects/HOME/factory-proposals/prop-1/decide":
			choice := "Option A"
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(DecideProposalResponse{
				ID: 30, CommentID: 31, ProposalKey: "prop-1", Decision: "approve", Choice: &choice, Revision: 2, Decided: true, Created: true,
			})
		case "/issues/42/factory-comments/cmt-1":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(CommentResponse{ID: 40, IssueID: 42, IdempotencyKey: "cmt-1", Revision: 1, Created: true})
		case "/issues/42/factory-comments/cmt-conflict":
			http.Error(w, `{"error":"Idempotency key already bound to different payload"}`, http.StatusConflict)
		case "/projects/HOME/factory-proposals/prop-conflict/decide":
			http.Error(w, `{"error":"Revision mismatch"}`, http.StatusConflict)
		default:
			http.Error(w, "upstream down", http.StatusBadGateway)
		}
	}))
	defer srv.Close()

	cli := &ItsaplanClient{BaseURL: srv.URL, APIKey: "test-api-key"}

	gate, err := cli.PutHumanGate(ctx, "HOME", "gate-1", HumanGateRequest{Title: "Need Joe approval"})
	if err != nil || gate.ID != 10 || !gate.Created {
		t.Fatalf("PutHumanGate = %+v err=%v", gate, err)
	}
	rcpt, err := cli.PutRunReceipt(ctx, 42, "rcpt-1", RunReceiptRequest{RunID: "run-1", Status: "completed"})
	if err != nil || rcpt.ID != 20 || rcpt.Created {
		t.Fatalf("PutRunReceipt = %+v err=%v", rcpt, err)
	}
	prop, err := cli.PutProposal(ctx, "HOME", "prop-1", ProposalRequest{Title: "Choose approach", Choices: []string{"Option A", "Option B"}})
	if err != nil || prop.ID != 30 {
		t.Fatalf("PutProposal = %+v err=%v", prop, err)
	}
	rev := 1
	dec, err := cli.DecideProposal(ctx, "HOME", "prop-1", DecideProposalRequest{
		Decision:         "approve",
		Choice:           "Option A",
		ExpectedRevision: &rev,
		IdempotencyKey:   "dec-key-1",
	})
	if err != nil || !dec.Decided || dec.Revision != 2 || dec.Choice == nil || *dec.Choice != "Option A" {
		t.Fatalf("DecideProposal = %+v err=%v", dec, err)
	}
	cmt, err := cli.PutComment(ctx, 42, "cmt-1", CommentRequest{Body: "Delivered cleanly"})
	if err != nil || cmt.ID != 40 {
		t.Fatalf("PutComment = %+v err=%v", cmt, err)
	}

	// HTTP 409 Conflict MUST be wrapped as non-retryable via conflict.WrapHTTPStatus.
	_, err = cli.PutComment(ctx, 42, "cmt-conflict", CommentRequest{Body: "mutated payload"})
	if !conflict.IsConflict(err) {
		t.Fatalf("PutComment 409 err = %v, want conflict.IsConflict == true", err)
	}
	_, err = cli.DecideProposal(ctx, "HOME", "prop-conflict", DecideProposalRequest{Decision: "reject"})
	if !conflict.IsConflict(err) {
		t.Fatalf("DecideProposal 409 err = %v, want conflict.IsConflict == true", err)
	}

	// HTTP 502 remains retryable (not a conflict).
	_, err = cli.PutComment(ctx, 42, "cmt-502", CommentRequest{Body: "transient"})
	if err == nil || conflict.IsConflict(err) {
		t.Fatalf("PutComment 502 err = %v, want retryable non-conflict error", err)
	}
}
