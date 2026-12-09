package admissionread

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/itsaplan"
)

func TestAdmissionReadDeadlines(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const timeout = 2 * time.Second
		start := time.Now()
		root := &itsaplan.Issue{ID: 101}
		for id := int64(102); id <= 104; id++ {
			link := itsaplan.IssueLink{Kind: "blocks", Direction: "inward"}
			link.Issue.ID = id
			root.Links = append(root.Links, link)
		}
		var reads, dispatches int
		err := AfterAdmission(t.Context(), func(poll context.Context) (bool, error) {
			err := Walk(root, map[int64][]int64{}, func(parent *itsaplan.Issue, link itsaplan.IssueLink) (*itsaplan.Issue, error) {
				if parent != root || link.Issue.ID != int64(102+reads) {
					t.Fatalf("unexpected dependency %d on %d", link.Issue.ID, parent.ID)
				}
				reads++
				return nil, Do(poll, timeout, func(ctx context.Context) error {
					deadline, ok := ctx.Deadline()
					if !ok || !deadline.Equal(time.Now().Add(timeout)) {
						t.Fatalf("unexpected read deadline %v", deadline)
					}
					time.Sleep(800 * time.Millisecond)
					return ctx.Err()
				})
			})
			return err == nil, err
		}, func(poll context.Context) error {
			dispatches++
			return poll.Err()
		})
		if dispatches != 1 {
			t.Fatalf("dispatch count = %d, want 1 (admission error %v)", dispatches, err)
		}
		if err != nil || reads != 3 {
			t.Fatalf("traversal finished after %d reads: %v", reads, err)
		}
		if time.Since(start) <= timeout {
			t.Fatal("reads did not outlast a single request timeout")
		}
	})
}
