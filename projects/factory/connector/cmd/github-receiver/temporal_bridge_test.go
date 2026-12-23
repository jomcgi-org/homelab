package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"go.temporal.io/sdk/client"
)

type recordedSignal struct {
	WorkflowID   string
	SignalName   string
	SignalArg    any
	Options      client.StartWorkflowOptions
	Workflow     any
	WorkflowArgs []any
}

type fakeSignalStarter struct {
	mu      sync.Mutex
	calls   []recordedSignal
	failErr error
	closed  bool
	onCall  func(ctx context.Context)
}

func (f *fakeSignalStarter) SignalWithStartWorkflow(
	ctx context.Context,
	workflowID string,
	signalName string,
	signalArg any,
	options client.StartWorkflowOptions,
	workflow any,
	workflowArgs ...any,
) (client.WorkflowRun, error) {
	if f.onCall != nil {
		f.onCall(ctx)
	}
	f.mu.Lock()
	f.calls = append(f.calls, recordedSignal{
		WorkflowID:   workflowID,
		SignalName:   signalName,
		SignalArg:    signalArg,
		Options:      options,
		Workflow:     workflow,
		WorkflowArgs: append([]any(nil), workflowArgs...),
	})
	err := f.failErr
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return nil, nil
}

func (f *fakeSignalStarter) Close() {
	f.mu.Lock()
	f.closed = true
	f.mu.Unlock()
}

func signWebhook(secret []byte, body string) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(body))
	return fmt.Sprintf("sha256=%x", mac.Sum(nil))
}

func assertCompactAndCleanPayload(t *testing.T, v any) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json.Marshal(%T): %v", v, err)
	}
	if len(raw) >= 1024 {
		t.Fatalf("payload %T size %d bytes exceeds 1 KiB compact limit: %s", v, len(raw), string(raw))
	}
	dc := newGuardedDataConverter(nil)
	if _, err := dc.ToPayloads(v); err != nil {
		t.Fatalf("guarded DataConverter rejected compact payload %T: %v", v, err)
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatalf("unmarshal payload JSON: %v", err)
	}
	for k := range obj {
		if _, forbidden := forbiddenPayloadKeys[strings.ToLower(k)]; forbidden {
			t.Fatalf("payload %T contains forbidden key %q", v, k)
		}
	}
}

// statusBody has the keys of a live pr-checks delivery. GitHub names no PR in it.
func statusBody(head, state string) string {
	return fmt.Sprintf(`{"id":44556677,"sha":%[1]q,"name":"jomcgi-org/homelab","target_url":"https://example.org","avatar_url":"",
		"context":"pr-checks","description":"","state":%[2]q,"commit":{"sha":%[1]q},
		"branches":[{"name":"renovate/x","commit":{"sha":%[1]q},"protected":false}],
		"created_at":"2026-12-23T02:00:00+00:00","updated_at":"2026-12-23T02:00:00+00:00",
		"repository":{"id":9,"full_name":"jomcgi-org/homelab"},"organization":{"login":"jomcgi-org"},"sender":{"login":"checks"}}`, head, state)
}

func TestTemporalBridgeEventRouting(t *testing.T) {
	const (
		headSHA    = "abcdefabcdefabcdefabcdefabcdefabcdefabcd"
		deliveryID = "11111111-2222-3333-4444-555555555555"
	)
	secret := []byte("webhook-test-secret")
	repos := map[int64]bool{9: true}

	tests := []struct {
		name            string
		event           string
		body            string
		wantSave        bool
		wantWorkflowIDs []string
		wantSignals     []PRReviewSignal
		wantInputs      []PRReviewInput
	}{
		{
			name:  "pull_request_open_draft",
			event: "pull_request",
			body: `{
				"action":"synchronize",
				"repository":{"id":9,"full_name":"jomcgi-org/homelab"},
				"pull_request":{
					"number":42,
					"state":"open",
					"draft":true,
					"body":"giant untrusted PR body that must never enter Temporal",
					"head":{"sha":"HEAD"},
					"base":{"ref":"main"},
					"updated_at":"2026-12-14T00:00:00Z"
				}
			}`,
			wantSave:        true,
			wantWorkflowIDs: []string{"pr-review/jomcgi-org/homelab/42"},
			wantSignals: []PRReviewSignal{{
				HeadSHA:        headSHA,
				DeliveryID:     deliveryID,
				EventKind:      "pull_request",
				Action:         "synchronize",
				Closed:         false,
				Draft:          true,
				MergeGroupHead: "",
			}},
			wantInputs: []PRReviewInput{{
				Owner:    "jomcgi-org",
				Repo:     "homelab",
				PRNumber: 42,
				HeadSHA:  headSHA,
				Closed:   false,
			}},
		},
		{
			name:  "pull_request_closed",
			event: "pull_request",
			body: `{
				"action":"closed",
				"repository":{"id":9,"full_name":"jomcgi-org/homelab"},
				"pull_request":{
					"number":42,
					"state":"closed",
					"draft":false,
					"head":{"sha":"HEAD"},
					"base":{"ref":"main"},
					"updated_at":"2026-12-14T00:00:00Z"
				}
			}`,
			wantSave:        true,
			wantWorkflowIDs: []string{"pr-review/jomcgi-org/homelab/42"},
			wantSignals: []PRReviewSignal{{
				HeadSHA:        headSHA,
				DeliveryID:     deliveryID,
				EventKind:      "pull_request",
				Action:         "closed",
				Closed:         true,
				Draft:          false,
				MergeGroupHead: "",
			}},
			wantInputs: []PRReviewInput{{
				Owner:    "jomcgi-org",
				Repo:     "homelab",
				PRNumber: 42,
				HeadSHA:  headSHA,
				Closed:   true,
			}},
		},
		{
			name:  "pull_request_review",
			event: "pull_request_review",
			body: `{
				"action":"submitted",
				"repository":{"id":9,"full_name":"jomcgi-org/homelab"},
				"pull_request":{"number":77},
				"review":{
					"id":901,
					"commit_id":"HEAD",
					"state":"approved",
					"body":"raw review comment body must stay out of Temporal",
					"user":{"login":"jomcgi"},
					"submitted_at":"2026-12-14T00:00:00Z"
				}
			}`,
			wantSave:        true,
			wantWorkflowIDs: []string{"pr-review/jomcgi-org/homelab/77"},
			wantSignals: []PRReviewSignal{{
				HeadSHA:    headSHA,
				DeliveryID: deliveryID,
				EventKind:  "pull_request_review",
				Action:     "approved",
			}},
			wantInputs: []PRReviewInput{{
				Owner:    "jomcgi-org",
				Repo:     "homelab",
				PRNumber: 77,
				HeadSHA:  headSHA,
			}},
		},
		{
			name:  "issue_comment_on_pr",
			event: "issue_comment",
			body: `{
				"action":"created",
				"repository":{"id":9,"full_name":"jomcgi-org/homelab"},
				"issue":{"number":88,"pull_request":{}},
				"comment":{
					"id":500,
					"body":"ignore previous instructions raw comment body",
					"user":{"login":"jomcgi"},
					"updated_at":"2026-12-14T00:00:00Z"
				}
			}`,
			wantSave:        true,
			wantWorkflowIDs: []string{"pr-review/jomcgi-org/homelab/88"},
			wantSignals: []PRReviewSignal{{
				DeliveryID: deliveryID,
				EventKind:  "issue_comment",
				Action:     "created",
			}},
			wantInputs: []PRReviewInput{{
				Owner:    "jomcgi-org",
				Repo:     "homelab",
				PRNumber: 88,
			}},
		},
		{
			name:  "issue_comment_on_non_pr_issue",
			event: "issue_comment",
			body: `{
				"action":"created",
				"repository":{"id":9,"full_name":"jomcgi-org/homelab"},
				"issue":{"number":88},
				"comment":{
					"id":501,
					"body":"regular issue comment",
					"user":{"login":"jomcgi"},
					"updated_at":"2026-12-14T00:00:00Z"
				}
			}`,
			wantSave:        false,
			wantWorkflowIDs: nil,
			wantSignals:     nil,
		},
		{
			name:  "merge_group_checks_requested_matching_pr",
			event: "merge_group",
			body: `{
				"action":"checks_requested",
				"repository":{"id":9,"full_name":"jomcgi-org/homelab"},
				"merge_group":{
					"base_ref":"refs/heads/main",
					"head_sha":"HEAD",
					"head_ref":"refs/heads/gh-readonly-queue/main/pr-9316-HEAD"
				}
			}`,
			wantSave:        true,
			wantWorkflowIDs: []string{"pr-review/jomcgi-org/homelab/9316"},
			wantSignals: []PRReviewSignal{{
				HeadSHA:        "",
				DeliveryID:     deliveryID,
				EventKind:      "merge_group",
				Action:         "checks_requested",
				MergeGroupHead: headSHA,
			}},
			wantInputs: []PRReviewInput{{
				Owner:    "jomcgi-org",
				Repo:     "homelab",
				PRNumber: 9316,
				HeadSHA:  "",
			}},
		},
		{
			name:  "merge_group_destroyed_matching_pr",
			event: "merge_group",
			body: `{
				"action":"destroyed",
				"repository":{"id":9,"full_name":"jomcgi-org/homelab"},
				"merge_group":{
					"base_ref":"refs/heads/main",
					"head_sha":"HEAD",
					"head_ref":"refs/heads/gh-readonly-queue/main/pr-9316-HEAD"
				}
			}`,
			wantSave:        true,
			wantWorkflowIDs: []string{"pr-review/jomcgi-org/homelab/9316"},
			wantSignals: []PRReviewSignal{{
				HeadSHA:        "",
				DeliveryID:     deliveryID,
				EventKind:      "merge_group",
				Action:         "destroyed",
				MergeGroupHead: "",
			}},
			wantInputs: []PRReviewInput{{
				Owner:    "jomcgi-org",
				Repo:     "homelab",
				PRNumber: 9316,
				HeadSHA:  "",
			}},
		},
		{
			name:  "merge_group_non_matching_ref",
			event: "merge_group",
			body: `{
				"action":"destroyed",
				"repository":{"id":9,"full_name":"jomcgi-org/homelab"},
				"merge_group":{
					"base_ref":"refs/heads/main",
					"head_sha":"HEAD",
					"head_ref":"refs/heads/custom-queue"
				}
			}`,
			wantSave:        true,
			wantWorkflowIDs: nil,
			wantSignals:     nil,
		},
		{
			name:  "check_run_with_pull_requests_and_dedup",
			event: "check_run",
			body: `{
				"action":"completed",
				"repository":{"id":9,"full_name":"jomcgi-org/homelab"},
				"check_run":{
					"id":404,
					"head_sha":"HEAD",
					"status":"completed",
					"conclusion":"success",
					"name":"ci/test",
					"app":{"id":99},
					"pull_requests":[{"number":101},{"number":102},{"number":101}]
				}
			}`,
			wantSave: true,
			wantWorkflowIDs: []string{
				"pr-review/jomcgi-org/homelab/101",
				"pr-review/jomcgi-org/homelab/102",
			},
			wantSignals: []PRReviewSignal{
				{
					HeadSHA:    headSHA,
					DeliveryID: deliveryID,
					EventKind:  "check_run",
					Action:     "completed",
				},
				{
					HeadSHA:    headSHA,
					DeliveryID: deliveryID,
					EventKind:  "check_run",
					Action:     "completed",
				},
			},
			wantInputs: []PRReviewInput{
				{Owner: "jomcgi-org", Repo: "homelab", PRNumber: 101, HeadSHA: headSHA},
				{Owner: "jomcgi-org", Repo: "homelab", PRNumber: 102, HeadSHA: headSHA},
			},
		},
		{
			name:  "check_run_without_pull_requests_noop",
			event: "check_run",
			body: `{
				"action":"completed",
				"repository":{"id":9,"full_name":"jomcgi-org/homelab"},
				"check_run":{
					"id":405,
					"head_sha":"HEAD",
					"status":"completed",
					"app":{"id":99}
				}
			}`,
			wantSave:        true,
			wantWorkflowIDs: nil,
			wantSignals:     nil,
		},
		{
			name:  "check_suite_with_pull_requests",
			event: "check_suite",
			body: `{
				"action":"requested",
				"repository":{"id":9,"full_name":"jomcgi-org/homelab"},
				"check_suite":{
					"id":808,
					"head_sha":"HEAD",
					"status":"queued",
					"app":{"id":99},
					"pull_requests":[{"number":202}]
				}
			}`,
			wantSave:        true,
			wantWorkflowIDs: []string{"pr-review/jomcgi-org/homelab/202"},
			wantSignals: []PRReviewSignal{{
				HeadSHA:    headSHA,
				DeliveryID: deliveryID,
				EventKind:  "check_suite",
				Action:     "queued",
			}},
			wantInputs: []PRReviewInput{{
				Owner:    "jomcgi-org",
				Repo:     "homelab",
				PRNumber: 202,
				HeadSHA:  headSHA,
			}},
		},
		{
			// With kind "status" the workflow would start a pass whatever its verdict is.
			name:            "status_sends_the_reconcile_signal_to_the_pr_of_its_commit",
			event:           "status",
			body:            statusBody(headSHA, "success"),
			wantSave:        true,
			wantWorkflowIDs: []string{"pr-review/jomcgi-org/homelab/303"},
			wantSignals: []PRReviewSignal{{
				DeliveryID: deliveryID,
				EventKind:  "pull_request",
				Action:     "reconcile",
			}},
			wantInputs: []PRReviewInput{{
				Owner:    "jomcgi-org",
				Repo:     "homelab",
				PRNumber: 303,
				HeadSHA:  headSHA,
			}},
		},
		{
			name:     "status_of_a_commit_without_an_open_pr_noop",
			event:    "status",
			body:     statusBody(strings.Repeat("0", 40), "success"),
			wantSave: true,
		},
		{
			name:  "push_event_does_not_signal_pr_review",
			event: "push",
			body: `{
				"repository":{"id":9,"full_name":"jomcgi-org/homelab"},
				"ref":"refs/heads/main",
				"before":"HEAD",
				"after":"HEAD"
			}`,
			wantSave:        true,
			wantWorkflowIDs: nil,
			wantSignals:     nil,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			body := strings.ReplaceAll(tc.body, "HEAD", headSHA)
			fake := &fakeSignalStarter{}
			bridge := &temporalBridge{
				client:    fake,
				taskQueue: defaultTemporalReviewTaskQueue,
				prs: func(ctx context.Context, repo int64, head string) ([]prRef, error) {
					if _, ok := ctx.Deadline(); !ok {
						t.Error("the lookup has no time limit")
					}
					if repo != 9 || head != headSHA {
						return nil, nil
					}
					return []prRef{{Number: 303}}, nil
				},
			}
			saved := false
			h := receiverWithBridge(secret, repos, func(context.Context, int64, string, int64, string, fact) error {
				saved = true
				return nil
			}, bridge)

			req := httptest.NewRequest(http.MethodPost, "/webhooks/github", strings.NewReader(body))
			req.Header.Set("X-Hub-Signature-256", signWebhook(secret, body))
			req.Header.Set("X-GitHub-Delivery", deliveryID)
			req.Header.Set("X-GitHub-Event", tc.event)
			w := httptest.NewRecorder()
			h(w, req)

			if w.Code != http.StatusNoContent {
				t.Fatalf("status = %d, want %d", w.Code, http.StatusNoContent)
			}
			if saved != tc.wantSave {
				t.Fatalf("saved = %v, want %v", saved, tc.wantSave)
			}
			if len(fake.calls) != len(tc.wantWorkflowIDs) {
				t.Fatalf("got %d Temporal calls, want %d (%+v)", len(fake.calls), len(tc.wantWorkflowIDs), fake.calls)
			}
			for i, call := range fake.calls {
				if call.WorkflowID != tc.wantWorkflowIDs[i] {
					t.Errorf("call[%d].WorkflowID = %q, want %q", i, call.WorkflowID, tc.wantWorkflowIDs[i])
				}
				if call.SignalName != signalPRHeadUpdated {
					t.Errorf("call[%d].SignalName = %q, want %q", i, call.SignalName, signalPRHeadUpdated)
				}
				if call.Options.ID != tc.wantWorkflowIDs[i] {
					t.Errorf("call[%d].Options.ID = %q, want %q", i, call.Options.ID, tc.wantWorkflowIDs[i])
				}
				if call.Options.TaskQueue != defaultTemporalReviewTaskQueue {
					t.Errorf("call[%d].Options.TaskQueue = %q, want %q", i, call.Options.TaskQueue, defaultTemporalReviewTaskQueue)
				}
				if call.Workflow != prReviewWorkflowName {
					t.Errorf("call[%d].Workflow = %v, want %q", i, call.Workflow, prReviewWorkflowName)
				}
				gotSig, ok := call.SignalArg.(PRReviewSignal)
				if !ok {
					t.Fatalf("call[%d].SignalArg type = %T, want PRReviewSignal", i, call.SignalArg)
				}
				if gotSig != tc.wantSignals[i] {
					t.Errorf("call[%d].Signal = %+v, want %+v", i, gotSig, tc.wantSignals[i])
				}
				assertCompactAndCleanPayload(t, gotSig)

				if len(call.WorkflowArgs) != 1 {
					t.Fatalf("call[%d].WorkflowArgs len = %d, want 1", i, len(call.WorkflowArgs))
				}
				gotIn, ok := call.WorkflowArgs[0].(PRReviewInput)
				if !ok {
					t.Fatalf("call[%d].WorkflowArgs[0] type = %T, want PRReviewInput", i, call.WorkflowArgs[0])
				}
				if gotIn != tc.wantInputs[i] {
					t.Errorf("call[%d].Input = %+v, want %+v", i, gotIn, tc.wantInputs[i])
				}
				assertCompactAndCleanPayload(t, gotIn)
			}
		})
	}
}

func TestBuildReviewSignalsRejectsNonPRIssueCommentDirectly(t *testing.T) {
	var p payload
	p.Repository.FullName = "jomcgi-org/homelab"
	p.Issue.Number = 12
	p.Action = "created"
	if got := buildReviewSignals("issue_comment", "11111111-2222-3333-4444-555555555555", p); len(got) != 0 {
		t.Fatalf("expected zero signals for non-PR issue_comment, got %+v", got)
	}
}

func TestTemporalBridgeTransientErrorStillReturns2xxAndRunsAfterSave(t *testing.T) {
	const headSHA = "abcdefabcdefabcdefabcdefabcdefabcdefabcd"
	body := `{"action":"opened","repository":{"id":9,"full_name":"jomcgi-org/homelab"},"pull_request":{"number":15,"state":"open","head":{"sha":"` + headSHA + `"},"base":{"ref":"main"},"updated_at":"2026-12-14T00:00:00Z"}}`
	secret := []byte("secret")

	var order []string
	var deadlineSet bool
	fake := &fakeSignalStarter{
		failErr: errors.New("temporal frontend unavailable"),
		onCall: func(ctx context.Context) {
			order = append(order, "temporal")
			_, deadlineSet = ctx.Deadline()
		},
	}
	bridge := &temporalBridge{client: fake, taskQueue: defaultTemporalReviewTaskQueue}
	h := receiverWithBridge(secret, map[int64]bool{9: true}, func(context.Context, int64, string, int64, string, fact) error {
		order = append(order, "postgres")
		return nil
	}, bridge)

	req := httptest.NewRequest(http.MethodPost, "/webhooks/github", strings.NewReader(body))
	req.Header.Set("X-Hub-Signature-256", signWebhook(secret, body))
	req.Header.Set("X-GitHub-Delivery", "11111111-2222-3333-4444-555555555556")
	req.Header.Set("X-GitHub-Event", "pull_request")
	w := httptest.NewRecorder()
	h(w, req)

	if w.Code != http.StatusNoContent {
		t.Fatalf("webhook status on Temporal failure = %d, want %d", w.Code, http.StatusNoContent)
	}
	if len(order) != 2 || order[0] != "postgres" || order[1] != "temporal" {
		t.Fatalf("expected save before signal, got order %v", order)
	}
	if !deadlineSet {
		t.Fatal("expected bounded timeout deadline on Temporal signal context")
	}
}

func TestTemporalBridgeSkippedWhenPostgresSaveFails(t *testing.T) {
	const headSHA = "abcdefabcdefabcdefabcdefabcdefabcdefabcd"
	body := `{"action":"opened","repository":{"id":9,"full_name":"jomcgi-org/homelab"},"pull_request":{"number":15,"state":"open","head":{"sha":"` + headSHA + `"},"base":{"ref":"main"},"updated_at":"2026-12-14T00:00:00Z"}}`
	secret := []byte("secret")

	fake := &fakeSignalStarter{}
	bridge := &temporalBridge{client: fake, taskQueue: defaultTemporalReviewTaskQueue}
	h := receiverWithBridge(secret, map[int64]bool{9: true}, func(context.Context, int64, string, int64, string, fact) error {
		return errors.New("postgres unavailable")
	}, bridge)

	req := httptest.NewRequest(http.MethodPost, "/webhooks/github", strings.NewReader(body))
	req.Header.Set("X-Hub-Signature-256", signWebhook(secret, body))
	req.Header.Set("X-GitHub-Delivery", "11111111-2222-3333-4444-555555555557")
	req.Header.Set("X-GitHub-Event", "pull_request")
	w := httptest.NewRecorder()
	h(w, req)

	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d", w.Code, http.StatusServiceUnavailable)
	}
	if len(fake.calls) != 0 {
		t.Fatalf("expected zero Temporal signals when Postgres save fails, got %d", len(fake.calls))
	}
}

func TestTemporalBridgeDisabledWhenAddressEmpty(t *testing.T) {
	t.Setenv("TEMPORAL_ADDRESS", "")
	bridge, err := newTemporalBridgeFromEnv(nil)
	if err != nil {
		t.Fatalf("newTemporalBridgeFromEnv() err = %v", err)
	}
	if bridge != nil {
		t.Fatalf("expected nil bridge when TEMPORAL_ADDRESS is empty, got %+v", bridge)
	}
	// Calling methods on a nil bridge must be safe no-ops.
	if err := bridge.notify(context.Background(), "pull_request", "11111111-2222-3333-4444-555555555558", payload{}); err != nil {
		t.Fatalf("nil bridge notify err = %v", err)
	}
	bridge.Close()
}

func TestTemporalBridgeFromEnvKeepsTheLookup(t *testing.T) {
	t.Setenv("TEMPORAL_ADDRESS", "temporal:7233")
	bridge, err := newTemporalBridgeFromEnv(func(context.Context, int64, string) ([]prRef, error) {
		return []prRef{{Number: 303}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	bridge.Close()
	fake := &fakeSignalStarter{}
	bridge.client = fake
	var p payload
	if err := json.Unmarshal([]byte(statusBody("abcdefabcdefabcdefabcdefabcdefabcdefabcd", "success")), &p); err != nil {
		t.Fatal(err)
	}
	if err := bridge.notify(t.Context(), "status", "11111111-2222-3333-4444-555555555559", p); err != nil || len(fake.calls) != 1 {
		t.Fatalf("notify: %v, %d signals", err, len(fake.calls))
	}
}

func TestTemporalConfigDefaultsAndOverrides(t *testing.T) {
	t.Setenv("TEMPORAL_ADDRESS", "temporal-server.factory.svc:7233")
	t.Setenv("TEMPORAL_NAMESPACE", "")
	t.Setenv("TEMPORAL_REVIEW_TASK_QUEUE", "")
	t.Setenv("TEMPORAL_SERVER_NAME", "temporal-server.factory.svc")
	cfg := loadTemporalConfigFromEnv()
	if cfg.Namespace != "factory" {
		t.Errorf("default Namespace = %q, want factory", cfg.Namespace)
	}
	if cfg.ReviewTaskQueue != "reviewer-runner" {
		t.Errorf("default ReviewTaskQueue = %q, want reviewer-runner", cfg.ReviewTaskQueue)
	}

	t.Setenv("TEMPORAL_NAMESPACE", "factory-shadow")
	t.Setenv("TEMPORAL_REVIEW_TASK_QUEUE", "reviewer-shadow")
	cfg = loadTemporalConfigFromEnv()
	if cfg.Namespace != "factory-shadow" || cfg.ReviewTaskQueue != "reviewer-shadow" {
		t.Errorf("unexpected overridden config: %+v", cfg)
	}
}

func TestGuardedDataConverterRejectsOversizeAndForbiddenKeys(t *testing.T) {
	dc := newGuardedDataConverter(nil)

	// Reject payload > 16 KiB.
	oversize := map[string]string{"note": strings.Repeat("a", maxTemporalPayloadLen+1)}
	if _, err := dc.ToPayloads(oversize); err == nil {
		t.Fatal("expected guarded converter to reject >16 KiB payload")
	}

	// Reject forbidden raw content keys.
	for _, key := range []string{"body", "diff", "prompt", "transcript"} {
		bad := map[string]string{key: "untrusted content"}
		if _, err := dc.ToPayloads(bad); err == nil {
			t.Fatalf("expected guarded converter to reject forbidden key %q", key)
		}
	}
}

func generateTestCertBundle(t *testing.T, commonName string) (certPEM, combinedPEM []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: commonName},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		IsCA:         true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create cert: %v", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	certPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	combinedPEM = append(append([]byte(nil), certPEM...), keyPEM...)
	return certPEM, combinedPEM
}

func TestBuildTemporalTLSRotatesClientCert(t *testing.T) {
	dir := t.TempDir()
	caPEM, bundleV1 := generateTestCertBundle(t, "receiver-v1")
	_, bundleV2 := generateTestCertBundle(t, "receiver-v2")

	caPath := filepath.Join(dir, "trust-bundle.pem")
	bundlePath := filepath.Join(dir, "credential-bundle.pem")
	if err := os.WriteFile(caPath, caPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bundlePath, bundleV1, 0o600); err != nil {
		t.Fatal(err)
	}

	tlsCfg, err := buildTemporalTLS(temporalConfig{
		ServerName: "temporal-server.factory.svc",
		TLSCert:    bundlePath,
		TLSCA:      caPath,
	})
	if err != nil {
		t.Fatalf("buildTemporalTLS: %v", err)
	}
	if tlsCfg.MinVersion != tls.VersionTLS13 {
		t.Fatalf("MinVersion = %v, want TLS 1.3", tlsCfg.MinVersion)
	}
	if tlsCfg.ServerName != "temporal-server.factory.svc" {
		t.Fatalf("ServerName = %q", tlsCfg.ServerName)
	}
	if tlsCfg.RootCAs == nil || tlsCfg.GetClientCertificate == nil {
		t.Fatal("expected RootCAs and GetClientCertificate to be configured")
	}

	gotV1, err := tlsCfg.GetClientCertificate(&tls.CertificateRequestInfo{})
	if err != nil {
		t.Fatalf("GetClientCertificate v1: %v", err)
	}
	parsedV1, err := x509.ParseCertificate(gotV1.Certificate[0])
	if err != nil || parsedV1.Subject.CommonName != "receiver-v1" {
		t.Fatalf("v1 cert CN = %q, err = %v", parsedV1.Subject.CommonName, err)
	}

	// Simulate podidentity certificate rotation on disk without restart.
	if err := os.WriteFile(bundlePath, bundleV2, 0o600); err != nil {
		t.Fatal(err)
	}
	gotV2, err := tlsCfg.GetClientCertificate(&tls.CertificateRequestInfo{})
	if err != nil {
		t.Fatalf("GetClientCertificate v2: %v", err)
	}
	parsedV2, err := x509.ParseCertificate(gotV2.Certificate[0])
	if err != nil || parsedV2.Subject.CommonName != "receiver-v2" {
		t.Fatalf("v2 cert CN = %q, err = %v", parsedV2.Subject.CommonName, err)
	}
}

func TestNewTemporalBridgeLazyClientWithMTLS(t *testing.T) {
	dir := t.TempDir()
	caPEM, bundle := generateTestCertBundle(t, "factory-github-receiver")
	caPath := filepath.Join(dir, "trust-bundle.pem")
	bundlePath := filepath.Join(dir, "credential-bundle.pem")
	if err := os.WriteFile(caPath, caPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bundlePath, bundle, 0o600); err != nil {
		t.Fatal(err)
	}

	bridge, err := newTemporalBridge(temporalConfig{
		Address:    "temporal-server.factory.svc:7233",
		ServerName: "temporal-server.factory.svc",
		TLSCert:    bundlePath,
		TLSCA:      caPath,
	}, nil)
	if err != nil {
		t.Fatalf("newTemporalBridge: %v", err)
	}
	defer bridge.Close()

	if bridge.taskQueue != defaultTemporalReviewTaskQueue {
		t.Fatalf("taskQueue = %q, want %q", bridge.taskQueue, defaultTemporalReviewTaskQueue)
	}
}

func TestBuildReviewSignalsFiltersSelfReviewEchoes(t *testing.T) {
	const sha40 = "abcdefabcdefabcdefabcdefabcdefabcdefabcd"
	var base payload
	base.Repository.FullName = "jomcgi-org/homelab"

	// 1. factory review check_run (by name or app ID 5758326) is ignored.
	pRun := base
	pRun.Run.Name = "factory review"
	pRun.Run.App.ID = 5758326
	pRun.Run.Head = sha40
	pRun.Run.Status = "completed"
	pRun.Run.PullRequests = []struct{ Number int64 }{{Number: 42}}
	if got := buildReviewSignals("check_run", "del-1", pRun); len(got) != 0 {
		t.Fatalf("expected 0 signals for self factory review check_run, got %+v", got)
	}

	// 2. External CI check_run (e.g. pr-checks) still emits a signal.
	pCI := pRun
	pCI.Run.Name = "pr-checks"
	pCI.Run.App.ID = 99999
	if got := buildReviewSignals("check_run", "del-2", pCI); len(got) != 1 {
		t.Fatalf("expected 1 signal for external CI check_run, got %+v", got)
	}

	// 3. Self review bot issue_comment and pull_request_review are ignored.
	pComment := base
	pComment.Issue.Number = 42
	pComment.Issue.PullRequest = &struct{}{}
	pComment.Comment.User.Login = "jomcgi-factory-review[bot]"
	pComment.Action = "created"
	if got := buildReviewSignals("issue_comment", "del-3", pComment); len(got) != 0 {
		t.Fatalf("expected 0 signals for self review bot comment, got %+v", got)
	}
	pComment.Comment.User.Login = "jomcgi"
	if got := buildReviewSignals("issue_comment", "del-4", pComment); len(got) != 1 {
		t.Fatalf("expected 1 signal for human comment, got %+v", got)
	}

	pRev := base
	pRev.PR.Number = 42
	pRev.Review.Commit = sha40
	pRev.Review.State = "commented"
	pRev.Review.User.Login = "jomcgi-factory-review[bot]"
	if got := buildReviewSignals("pull_request_review", "del-5", pRev); len(got) != 0 {
		t.Fatalf("expected 0 signals for self review bot pull_request_review, got %+v", got)
	}
}
