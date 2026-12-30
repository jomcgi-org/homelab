package main

import (
	"context"
	"errors"
	"log"
	"regexp"
	"strconv"
	"strings"

	"go.temporal.io/api/serviceerror"
)

const (
	signalWorkItemDelivery = "work-item-delivery-event"
	// workItemBinding is the binding of each work item that v2 starts.
	workItemBinding = "homelab"
)

// workItemBranch matches the branch of a work item: factory/ and its issue key
// in lower case.
var workItemBranch = regexp.MustCompile(`(?i)^factory/([a-z][a-z0-9]*)-([1-9][0-9]*)$`)

// WorkItemDeliverySignal wakes a WorkItemWorkflow that waits for its PR. The run
// reads GitHub again, so the signal names no PR: a late event of an older PR of
// the branch must not change which PR the run follows.
type WorkItemDeliverySignal struct {
	EventKind string `json:"event_kind"`
	HeadSHA   string `json:"head_sha,omitempty"`
	Summary   string `json:"summary,omitempty"`
}

// workItemOfBranch returns the issue key of a branch, or "".
func workItemOfBranch(branch string) string {
	if !workItemBranch.MatchString(branch) {
		return ""
	}
	return strings.ToUpper(branch[len("factory/"):])
}

// workItemOfHead is workItemOfBranch for the head of a PR. A fork can use the
// same branch name, so the head must be in the repository itself.
func workItemOfHead(repo int64, head ref) string {
	if repo <= 0 || head.Repo.ID != repo {
		return ""
	}
	return workItemOfBranch(head.Ref)
}

// workItemWorkflowID matches WorkItemWorkflowID of the v2 worker.
func workItemWorkflowID(issueKey string) string {
	project, _, _ := strings.Cut(issueKey, "-")
	return "wi/" + workItemBinding + "/" + project + "/" + issueKey
}

// workItemSignals returns one signal for each work item whose PR a delivery can
// move on. The check of the factory's own review counts too: a work item waits
// for its verdict.
func (b *temporalBridge) workItemSignals(ctx context.Context, kind, deliveryID string, p payload) []reviewSignalTarget {
	var keys []string
	sig := PRReviewSignal{DeliveryID: deliveryID, EventKind: kind, Action: p.Action}
	checked := func(c check) {
		// Only the end of a check can end a wait.
		if c.Status != "completed" {
			return
		}
		sig.HeadSHA, sig.Action = c.Head, c.Conclusion
		for _, pr := range c.PullRequests {
			keys = append(keys, workItemOfHead(p.Repository.ID, pr.Head))
		}
	}
	switch kind {
	case "pull_request":
		sig.HeadSHA = p.PR.Head.SHA
		keys = append(keys, workItemOfHead(p.Repository.ID, p.PR.Head))
	case "pull_request_review":
		sig.HeadSHA, sig.Action = p.Review.Commit, p.Review.State
		keys = append(keys, workItemOfHead(p.Repository.ID, p.PR.Head))
	case "check_run":
		checked(p.Run)
	case "check_suite":
		checked(p.Suite)
	case "status":
		if p.State == "pending" {
			return nil
		}
		sig.HeadSHA, sig.Action = p.SHA, p.State
		for _, branch := range p.Branches {
			// A branch can have newer commits than the one of the status.
			if branch.Commit.SHA == p.SHA {
				keys = append(keys, workItemOfBranch(branch.Name))
			}
		}
	case "merge_group":
		m := queueRef.FindStringSubmatch(p.Group.HeadRef)
		if m == nil || b.workItem == nil {
			return nil
		}
		number, err := strconv.ParseInt(m[1], 10, 64)
		if err != nil {
			return nil
		}
		key, err := b.workItem(ctx, p.Repository.ID, number)
		if err != nil {
			log.Printf("temporal bridge signal lost: event=%s delivery=%s: find the work item of its PR: %v", kind, deliveryID, err)
			return nil
		}
		keys = append(keys, key)
	}
	seen := map[string]bool{"": true}
	var targets []reviewSignalTarget
	for _, key := range keys {
		if !seen[key] {
			seen[key] = true
			targets = append(targets, reviewSignalTarget{WorkflowID: workItemWorkflowID(key), Signal: sig, WorkItem: true})
		}
	}
	return targets
}

// signalWorkItem signals the open run of a work item. It never starts one: only
// the dispatcher does. No open run is no error, because the item can be done, or
// the branch can be the work of a session.
func (b *temporalBridge) signalWorkItem(ctx context.Context, t reviewSignalTarget) error {
	err := b.client.SignalWorkflow(ctx, t.WorkflowID, "", signalWorkItemDelivery, WorkItemDeliverySignal{
		EventKind: t.Signal.EventKind,
		HeadSHA:   t.Signal.HeadSHA,
		Summary:   t.Signal.Action,
	})
	var notFound *serviceerror.NotFound
	if errors.As(err, &notFound) {
		return nil
	}
	return err
}
