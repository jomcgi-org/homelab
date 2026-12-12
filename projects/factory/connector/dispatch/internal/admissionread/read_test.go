package admissionread

import (
	"context"
	"errors"
	"reflect"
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

func dependency(id int64) itsaplan.IssueLink {
	link := itsaplan.IssueLink{Kind: "blocks", Direction: "inward"}
	link.Issue.ID = id
	return link
}

func TestWalkCycleAndReplay(t *testing.T) {
	issues := map[int64]*itsaplan.Issue{
		1: {ID: 1, Links: []itsaplan.IssueLink{dependency(2), dependency(3)}},
		2: {ID: 2, Links: []itsaplan.IssueLink{dependency(1), dependency(3)}},
		3: {ID: 3},
	}
	want := map[int64][]int64{1: {2, 3}, 2: {1, 3}, 3: nil}
	for range 2 {
		graph := map[int64][]int64{}
		edges := 0
		for range 2 {
			err := Walk(issues[1], graph, func(parent *itsaplan.Issue, link itsaplan.IssueLink) (*itsaplan.Issue, error) {
				edges++
				if edges > 4 {
					t.Fatalf("expanded issue %d again", parent.ID)
				}
				graph[parent.ID] = append(graph[parent.ID], link.Issue.ID)
				return issues[link.Issue.ID], nil
			})
			if err != nil || !reflect.DeepEqual(graph, want) {
				t.Fatalf("Walk returned %v, graph = %v, want %v", err, graph, want)
			}
		}
	}
}

func TestWalkNestedFailure(t *testing.T) {
	readErr := errors.New("read failed")
	for _, tc := range []struct {
		name string
		id   int64
	}{
		{"missing ID", 0}, {"negative ID", -1}, {"resolver error", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			outward := dependency(0)
			outward.Direction = "outward"
			root := &itsaplan.Issue{ID: 1, Links: []itsaplan.IssueLink{outward, dependency(2), dependency(4)}}
			child := &itsaplan.Issue{ID: 2, Links: []itsaplan.IssueLink{dependency(tc.id)}}
			err := Walk(root, map[int64][]int64{}, func(parent *itsaplan.Issue, link itsaplan.IssueLink) (*itsaplan.Issue, error) {
				switch {
				case parent == root && link.Issue.ID == 2:
					return child, nil
				case parent == child && link.Issue.ID == 3:
					return nil, readErr
				default:
					t.Fatalf("unexpected resolution %d -> %d", parent.ID, link.Issue.ID)
					return nil, nil
				}
			})
			if tc.id == 3 {
				if !errors.Is(err, readErr) {
					t.Fatalf("Walk error = %v, want %v", err, readErr)
				}
			} else if err == nil || err.Error() != "blocked_by link has no issue ID" {
				t.Fatalf("expected malformed dependency error, got %v", err)
			}
		})
	}
}

func TestDoCancellationBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name       string
		cancelPoll bool
		timeout    time.Duration
		want       error
	}{
		{"canceled poll", true, time.Hour, context.Canceled},
		{"zero timeout", false, 0, context.DeadlineExceeded},
		{"negative timeout", false, -1, context.DeadlineExceeded},
		{"completed read", false, time.Hour, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			poll, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.cancelPoll {
				cancel()
			}
			var request context.Context
			err := Do(poll, tc.timeout, func(ctx context.Context) error {
				request = ctx
				return ctx.Err()
			})
			if err != tc.want || request == nil || request.Err() == nil {
				t.Fatalf("Do error = %v, want %v and a closed request context", err, tc.want)
			}
			if !tc.cancelPoll && poll.Err() != nil {
				t.Fatalf("poll canceled: %v", poll.Err())
			}
		})
	}
}

func TestAfterAdmissionGate(t *testing.T) {
	admitErr := errors.New("admission failed")
	proceedErr := errors.New("continuation failed")
	for _, tc := range []struct {
		name      string
		ready     bool
		err       error
		wantCalls int
		wantErr   error
	}{
		{"waiting", false, nil, 0, nil},
		{"failed", false, admitErr, 0, admitErr},
		{"ready with error", true, admitErr, 0, admitErr},
		{"continuation fails", true, nil, 1, proceedErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls int
			err := AfterAdmission(t.Context(), func(context.Context) (bool, error) {
				return tc.ready, tc.err
			}, func(ctx context.Context) error {
				if ctx != t.Context() {
					t.Fatal("continuation lost poll context")
				}
				calls++
				return proceedErr
			})
			if err != tc.wantErr || calls != tc.wantCalls {
				t.Fatalf("error = %v, calls = %d; want %v, %d", err, calls, tc.wantErr, tc.wantCalls)
			}
		})
	}
}
