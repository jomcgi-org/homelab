package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/interceptor"
)

func TestADeliveryWakesTheWorkItemOfItsPR(t *testing.T) {
	const (
		head  = "abcdefabcdefabcdefabcdefabcdefabcdefabcd"
		other = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		item  = "wi/homelab/HOME/HOME-100"
	)
	pull := func(branch string, repo int) string {
		return fmt.Sprintf(`"pull_request":{"number":7,"state":"open","head":{"sha":%q,"ref":%q,"repo":{"id":%d}},
			"base":{"ref":"main"},"updated_at":"2026-12-23T02:00:00Z"}`, head, branch, repo)
	}
	run := func(kind, status string, prs ...string) string {
		return fmt.Sprintf(`%q:{"id":5,"head_sha":%q,"status":%q,"conclusion":"success","name":"factory review","app":{"id":5758326},"pull_requests":[%s]}`,
			kind, head, status, strings.Join(prs, ","))
	}
	ref := func(branch string, repo int) string {
		return fmt.Sprintf(`{"number":7,"head":{"sha":%q,"ref":%q,"repo":{"id":%d}}}`, head, branch, repo)
	}
	status := func(state, sha string) string {
		return fmt.Sprintf(`"id":4,"sha":%q,"context":"pr-checks","state":%q,"sender":{"login":"checks"},
			"branches":[{"name":"main","commit":{"sha":%[1]q}},{"name":"factory/home-100","commit":{"sha":%[3]q}}]`, head, state, sha)
	}
	group := func(number int) string {
		return fmt.Sprintf(`"action":"destroyed","merge_group":{"head_sha":%q,"base_ref":"refs/heads/main","head_ref":"refs/heads/gh-readonly-queue/main/pr-%d-%[1]s"}`, head, number)
	}
	review := `"review":{"id":3,"state":"approved","commit_id":"` + head + `","submitted_at":"2026-12-23T02:00:00Z","user":{"login":"jomcgi-factory-review[bot]"}},`
	signal := func(kind, sha, summary string) []WorkItemDeliverySignal {
		return []WorkItemDeliverySignal{{EventKind: kind, HeadSHA: sha, Summary: summary}}
	}
	for name, tc := range map[string]struct {
		event, body string
		want        []WorkItemDeliverySignal
	}{
		"a pull request":                        {"pull_request", `"action":"closed",` + pull("factory/home-100", 9), signal("pull_request", head, "closed")},
		"a branch in upper case":                {"pull_request", `"action":"closed",` + pull("Factory/HOME-100", 9), signal("pull_request", head, "closed")},
		"a branch of a session":                 {"pull_request", `"action":"closed",` + pull("t3/home-100", 9), nil},
		"a branch with more text":               {"pull_request", `"action":"closed",` + pull("factory/home-100-fix", 9), nil},
		"the branch name in a fork":             {"pull_request", `"action":"closed",` + pull("factory/home-100", 10), nil},
		"a review of the factory":               {"pull_request_review", review + pull("factory/home-100", 9), signal("pull_request_review", head, "approved")},
		"the check of the review":               {"check_run", run("check_run", "completed", ref("factory/home-100", 9)), signal("check_run", head, "success")},
		"two PRs of one branch":                 {"check_run", run("check_run", "completed", ref("factory/home-100", 9), ref("factory/home-100", 9)), signal("check_run", head, "success")},
		"a check that runs":                     {"check_run", run("check_run", "in_progress", ref("factory/home-100", 9)), nil},
		"a check of a fork":                     {"check_run", run("check_run", "completed", ref("factory/home-100", 10)), nil},
		"a check without a PR":                  {"check_run", run("check_run", "completed"), nil},
		"a check suite":                         {"check_suite", run("check_suite", "completed", ref("factory/home-100", 9)), signal("check_suite", head, "success")},
		"a status":                              {"status", status("failure", head), signal("status", head, "failure")},
		"a pending status":                      {"status", status("pending", head), nil},
		"a status of an older commit":           {"status", status("success", other), nil},
		"a merge group":                         {"merge_group", group(7), signal("merge_group", "", "destroyed")},
		"a merge group of a PR without an item": {"merge_group", group(8), nil},
		"a comment":                             {"issue_comment", `"action":"created","issue":{"number":7,"pull_request":{}},"comment":{"id":2,"user":{"login":"jomcgi"},"updated_at":"2026-12-23T02:00:00Z"}`, nil},
	} {
		t.Run(name, func(t *testing.T) {
			secret, body := []byte("test"), `{"repository":{"id":9,"full_name":"jomcgi-org/homelab"},`+tc.body+`}`
			// A work item that is done, or that never was, changes nothing for GitHub.
			for _, gone := range []error{nil, serviceerror.NewNotFound("workflow execution already completed")} {
				fake := &fakeSignalStarter{gone: gone}
				bridge := newBridge(fake, "", func(context.Context, int64, string) ([]prRef, error) { return nil, nil })
				bridge.workItem = func(_ context.Context, repo, number int64) (string, error) {
					return map[int64]string{7: "HOME-100"}[number], nil
				}
				h := receiverWithBridge(secret, map[int64]bool{9: true}, func(context.Context, int64, string, int64, string, fact) error { return nil }, bridge)
				req := httptest.NewRequest(http.MethodPost, "/webhooks/github", strings.NewReader(body))
				req.Header.Set("X-Hub-Signature-256", signWebhook(secret, body))
				req.Header.Set("X-GitHub-Delivery", "11111111-2222-3333-4444-555555555555")
				req.Header.Set("X-GitHub-Event", tc.event)
				w := httptest.NewRecorder()
				h(w, req)
				bridge.Close()
				if w.Code != http.StatusNoContent {
					t.Fatalf("status %d", w.Code)
				}
				var got []WorkItemDeliverySignal
				for _, call := range fake.items {
					if call.WorkflowID != item || call.SignalName != "work-item-delivery-event" {
						t.Errorf("signal %q goes to %q", call.SignalName, call.WorkflowID)
					}
					assertCompactAndCleanPayload(t, call.SignalArg)
					got = append(got, call.SignalArg.(WorkItemDeliverySignal))
				}
				if !slices.Equal(got, tc.want) {
					t.Errorf("signals %+v, want %+v", got, tc.want)
				}
				// SignalWithStart is only for reviews.
				for _, call := range fake.calls {
					if !strings.HasPrefix(call.WorkflowID, "pr-review/") {
						t.Errorf("the delivery can start %s", call.WorkflowID)
					}
				}
			}
		})
	}
}

func TestAWorkItemSignalThatTemporalRefusesIsSentAgain(t *testing.T) {
	outage := serviceerror.NewUnavailable("down")
	b := &temporalBridge{client: &fakeSignalStarter{gone: outage}}
	if err := b.signal(t.Context(), reviewSignalTarget{WorkflowID: "wi/homelab/HOME/HOME-1", WorkItem: true}); !errors.Is(err, outage) {
		t.Fatalf("signal = %v, want the outage", err)
	}
}

type acceptingOutbound struct {
	interceptor.ClientOutboundInterceptor
	signals int
}

func (a *acceptingOutbound) SignalWorkflow(context.Context, *interceptor.ClientSignalWorkflowInput) error {
	a.signals++
	return nil
}

func (a *acceptingOutbound) SignalWithStartWorkflow(context.Context, *interceptor.ClientSignalWithStartWorkflowInput) (client.WorkflowRun, error) {
	return nil, errors.New("not used")
}

func TestThePayloadGuardChecksPlainSignals(t *testing.T) {
	next := &acceptingOutbound{}
	guarded := newPayloadGuardInterceptor(nil).InterceptClient(next)
	for name, tc := range map[string]struct {
		arg  any
		want bool
	}{
		"a compact signal": {WorkItemDeliverySignal{EventKind: "check_run"}, true},
		"raw text":         {map[string]string{"body": "text"}, false},
		"a large signal":   {WorkItemDeliverySignal{Summary: strings.Repeat("a", maxTemporalPayloadLen)}, false},
	} {
		next.signals = 0
		err := guarded.SignalWorkflow(t.Context(), &interceptor.ClientSignalWorkflowInput{Arg: tc.arg})
		if (err == nil) != tc.want || (next.signals == 1) != tc.want {
			t.Errorf("%s: %v, %d signals sent", name, err, next.signals)
		}
	}
}
