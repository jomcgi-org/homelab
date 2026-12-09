// Package admissionread bounds individual requests within an admission poll.
package admissionread

import (
	"context"
	"errors"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/itsaplan"
)

func Do(poll context.Context, timeout time.Duration, read func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(poll, timeout)
	defer cancel()
	return read(ctx)
}

// Walk visits each unresolved issue once. resolve records the edge and
// returns a blocker to expand, or nil for a completed or released dependency.
func Walk(root *itsaplan.Issue, graph map[int64][]int64, resolve func(*itsaplan.Issue, itsaplan.IssueLink) (*itsaplan.Issue, error)) error {
	if _, seen := graph[root.ID]; seen {
		return nil
	}
	graph[root.ID] = nil
	for _, link := range root.Links {
		if !link.BlockedBy() {
			continue
		}
		if link.Issue.ID <= 0 {
			return errors.New("blocked_by link has no issue ID")
		}
		blocker, err := resolve(root, link)
		if err != nil {
			return err
		}
		if blocker != nil {
			if err := Walk(blocker, graph, resolve); err != nil {
				return err
			}
		}
	}
	return nil
}

// AfterAdmission continues the run with the poll context once all admission
// checks succeed. A request deadline is local to its read.
func AfterAdmission(ctx context.Context, admit func(context.Context) (bool, error), proceed func(context.Context) error) error {
	ready, err := admit(ctx)
	if err != nil || !ready {
		return err
	}
	return proceed(ctx)
}
