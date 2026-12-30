package main

import (
	"bytes"
	"cmp"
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
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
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
	mu           sync.Mutex
	calls        []recordedSignal
	items        []recordedSignal // signals that start no workflow
	gone         error            // the answer to them
	hangs        bool             // a call gets no answer
	refuses      bool
	closed       bool
	calledClosed bool // a signal came after Close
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
	f.mu.Lock()
	f.calledClosed = f.calledClosed || f.closed
	f.calls = append(f.calls, recordedSignal{
		WorkflowID:   workflowID,
		SignalName:   signalName,
		SignalArg:    signalArg,
		Options:      options,
		Workflow:     workflow,
		WorkflowArgs: append([]any(nil), workflowArgs...),
	})
	hangs, refuses := f.hangs, f.refuses
	f.mu.Unlock()
	if refuses {
		return nil, errRefused
	}
	if hangs {
		<-ctx.Done()
	}
	return nil, ctx.Err()
}

func (f *fakeSignalStarter) SignalWorkflow(ctx context.Context, workflowID, runID, signalName string, arg any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.items = append(f.items, recordedSignal{WorkflowID: workflowID + runID, SignalName: signalName, SignalArg: arg})
	return cmp.Or(f.gone, ctx.Err())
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
			wantWorkflowIDs: nil,
			wantSignals:     nil,
		},
		{
			name:  "merge_group_non_matching_ref",
			event: "merge_group",
			body: `{
				"action":"checks_requested",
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
			bridge := newBridge(fake, defaultTemporalReviewTaskQueue, func(ctx context.Context, repo int64, head string) ([]prRef, error) {
				if _, ok := ctx.Deadline(); !ok {
					t.Error("the lookup has no time limit")
				}
				if repo != 9 || head != headSHA {
					return nil, nil
				}
				return []prRef{{Number: 303}}, nil
			})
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
			bridge.Close()
			slices.SortFunc(fake.calls, func(a, b recordedSignal) int { return strings.Compare(a.WorkflowID, b.WorkflowID) })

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

// A review reads GitHub again, so a lost row must not cost the review.
func TestPostgresFailureStillSignals(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	const delivery = "11111111-2222-3333-4444-555555555557"
	body := `{"action":"opened","repository":{"id":9,"full_name":"jomcgi-org/homelab"},"pull_request":{"number":15,"state":"open","head":{"sha":"` + strings.Repeat("a", 40) + `"},"base":{"ref":"main"},"updated_at":"2026-12-14T00:00:00Z"}}`
	secret := []byte("secret")
	fake := &fakeSignalStarter{}
	bridge := newBridge(fake, defaultTemporalReviewTaskQueue, nil)
	h := receiverWithBridge(secret, map[int64]bool{9: true}, func(context.Context, int64, string, int64, string, fact) error {
		return errors.New("postgres unavailable")
	}, bridge)
	req := httptest.NewRequest(http.MethodPost, "/webhooks/github", strings.NewReader(body))
	req.Header.Set("X-Hub-Signature-256", signWebhook(secret, body))
	req.Header.Set("X-GitHub-Delivery", delivery)
	req.Header.Set("X-GitHub-Event", "pull_request")
	w := httptest.NewRecorder()
	h(w, req)
	bridge.Close()
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d", w.Code, http.StatusServiceUnavailable)
	}
	if len(fake.calls) != 1 || fake.calls[0].WorkflowID != "pr-review/jomcgi-org/homelab/15" {
		t.Fatalf("signals = %+v, want one for PR 15", fake.calls)
	}
	if want := "delivery not stored: event=pull_request delivery=" + delivery + ": postgres unavailable"; !strings.Contains(logged.String(), want) {
		t.Fatalf("log = %q, want %q", logged.String(), want)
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
	bridge.notify(context.Background(), "pull_request", "11111111-2222-3333-4444-555555555558", payload{})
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
	bridge.client.Close()
	fake := &fakeSignalStarter{}
	bridge.client = fake
	var p payload
	if err := json.Unmarshal([]byte(statusBody("abcdefabcdefabcdefabcdefabcdefabcdefabcd", "success")), &p); err != nil {
		t.Fatal(err)
	}
	bridge.notify(t.Context(), "status", "11111111-2222-3333-4444-555555555559", p)
	bridge.Close()
	if len(fake.calls) != 1 {
		t.Fatalf("%d signals", len(fake.calls))
	}
}

func TestTemporalConfigDefaultsAndOverrides(t *testing.T) {
	t.Setenv("TEMPORAL_ADDRESS", "temporal-server.factory.svc:7233")
	t.Setenv("TEMPORAL_NAMESPACE", "")
	t.Setenv("TEMPORAL_REVIEW_TASK_QUEUE", "")
	t.Setenv("TEMPORAL_SERVER_NAME", "temporal-server.factory.svc")
	cfg := loadTemporalConfigFromEnv()
	if cfg.ServerName != "temporal-server.factory.svc" {
		t.Errorf("ServerName = %q", cfg.ServerName)
	}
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
	if tlsCfg.GetClientCertificate == nil {
		t.Fatal("expected GetClientCertificate to be configured")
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

// issueCert returns a certificate and the chain of its issuer. No name makes it a
// CA, and no issuer a root.
func issueCert(t *testing.T, issuer *tls.Certificate, name string, edits ...func(*x509.Certificate)) *tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{
		SerialNumber:          big.NewInt(time.Now().UnixNano()),
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
		IsCA:                  name == "",
	}
	if name != "" {
		cert.DNSNames = []string{name}
	}
	for _, edit := range edits {
		edit(cert)
	}
	parent, signer, chain := cert, key, [][]byte(nil)
	if issuer != nil {
		parent, signer, chain = issuer.Leaf, issuer.PrivateKey.(*ecdsa.PrivateKey), issuer.Certificate
	}
	der, err := x509.CreateCertificate(rand.Reader, cert, parent, &key.PublicKey, signer)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return &tls.Certificate{Certificate: append([][]byte{der}, chain...), PrivateKey: key, Leaf: leaf}
}

func TestBuildTemporalTLSFollowsTheCA(t *testing.T) {
	const name = "temporal-server.factory.svc"
	oldCA, newCA := issueCert(t, nil, ""), issueCert(t, nil, "")
	oldServer, newServer := issueCert(t, oldCA, name), issueCert(t, newCA, name)
	expired := issueCert(t, oldCA, name, func(c *x509.Certificate) {
		c.NotAfter = time.Now().Add(-time.Minute)
	})
	forClients := issueCert(t, oldCA, name, func(c *x509.Certificate) {
		c.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
	})
	path := filepath.Join(t.TempDir(), "trust-bundle.pem")
	trust := func(cas ...*tls.Certificate) {
		var bundle []byte
		for _, ca := range cas {
			bundle = append(bundle, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.Certificate[0]})...)
		}
		if err := os.WriteFile(path, bundle, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	trust(oldCA)
	cfg, err := buildTemporalTLS(temporalConfig{ServerName: name, TLSCA: path})
	if err != nil {
		t.Fatal(err)
	}
	connect := func(server *tls.Certificate) error {
		client, conn := net.Pipe()
		defer client.Close()
		defer conn.Close()
		_ = client.SetDeadline(time.Now().Add(10 * time.Second))
		go func() { _ = tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{*server}}).Handshake() }()
		return tls.Client(client, cfg).Handshake()
	}
	for _, tc := range []struct {
		name    string
		trusted []*tls.Certificate
		server  *tls.Certificate
		want    bool
	}{
		{"before the rotation", []*tls.Certificate{oldCA}, oldServer, true},
		{"another server of the CA", []*tls.Certificate{oldCA}, issueCert(t, oldCA, "other.factory.svc"), false},
		{"an expired server", []*tls.Certificate{oldCA}, expired, false},
		{"a certificate for clients", []*tls.Certificate{oldCA}, forClients, false},
		{"an intermediate CA", []*tls.Certificate{oldCA}, issueCert(t, issueCert(t, oldCA, ""), name), true},
		{"a CA that is not trusted yet", []*tls.Certificate{oldCA}, newServer, false},
		{"the old server in the overlap", []*tls.Certificate{oldCA, newCA}, oldServer, true},
		{"the new server in the overlap", []*tls.Certificate{oldCA, newCA}, newServer, true},
		{"no CA in the file", nil, newServer, false},
		{"after the rotation", []*tls.Certificate{newCA}, newServer, true},
		{"the old server after the rotation", []*tls.Certificate{newCA}, oldServer, false},
	} {
		trust(tc.trusted...)
		if err := connect(tc.server); (err == nil) != tc.want {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if connect(oldServer) == nil || connect(newServer) == nil {
		t.Error("a server passes without a CA file")
	}
	if err := cfg.VerifyConnection(tls.ConnectionState{}); err == nil {
		t.Error("a server without a certificate passes")
	}
}

func TestBuildTemporalTLSNeedsACheckableServer(t *testing.T) {
	dir := t.TempDir()
	good, empty := filepath.Join(dir, "ca.pem"), filepath.Join(dir, "empty.pem")
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: issueCert(t, nil, "").Certificate[0]})
	if err := errors.Join(os.WriteFile(good, ca, 0o600), os.WriteFile(empty, nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	for _, cfg := range []temporalConfig{
		{TLSCA: good},
		{TLSCA: empty, ServerName: "temporal"},
		{TLSCA: filepath.Join(dir, "missing.pem"), ServerName: "temporal"},
	} {
		if _, err := buildTemporalTLS(cfg); err == nil {
			t.Errorf("%+v is accepted", cfg)
		}
	}
}

func TestWithoutACAGoChecksTheServer(t *testing.T) {
	if cfg, err := buildTemporalTLS(temporalConfig{ServerName: "temporal"}); err != nil || cfg.InsecureSkipVerify {
		t.Errorf("nothing checks the server: %v", err)
	}
}

func TestNewTemporalBridgeConnectsWithMTLS(t *testing.T) {
	const name = "temporal-server.factory.svc"
	dir, ca := t.TempDir(), issueCert(t, nil, "")
	caPath, bundlePath := filepath.Join(dir, "trust-bundle.pem"), filepath.Join(dir, "credential-bundle.pem")
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.Certificate[0]})
	_, bundle := generateTestCertBundle(t, "factory-github-receiver")
	if err := errors.Join(os.WriteFile(caPath, caPEM, 0o600), os.WriteFile(bundlePath, bundle, 0o600)); err != nil {
		t.Fatal(err)
	}
	server, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	_ = server.(*net.TCPListener).SetDeadline(time.Now().Add(10 * time.Second))

	bridge, err := newTemporalBridge(temporalConfig{
		Address:    server.Addr().String(),
		ServerName: name,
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

	go func() { _ = bridge.signal(t.Context(), reviewSignalTarget{WorkflowID: "pr-review/o/r/1"}) }()
	raw, err := server.Accept()
	if err != nil {
		t.Fatalf("the client did not connect: %v", err)
	}
	defer raw.Close()
	_ = raw.SetDeadline(time.Now().Add(10 * time.Second))
	conn := tls.Server(raw, &tls.Config{
		Certificates: []tls.Certificate{*issueCert(t, ca, name)},
		ClientAuth:   tls.RequireAnyClientCert,
	})
	if err := conn.Handshake(); err != nil {
		t.Fatalf("the client did not finish the handshake: %v", err)
	}
	state := conn.ConnectionState()
	if cn := state.PeerCertificates[0].Subject.CommonName; state.ServerName != name || cn != "factory-github-receiver" {
		t.Errorf("the client asked for %q as %q", state.ServerName, cn)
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
	pRun.Run.PullRequests = []prRef{{Number: 42}}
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
