package activities

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/conflict"
)

// requests records which endpoint each request asked: "plain" or "wait".
type requests struct {
	mu  sync.Mutex
	log []string
}

func (r *requests) add(path string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	kind := "plain"
	if strings.HasSuffix(path, "/wait") {
		kind = "wait"
	}
	r.log = append(r.log, kind)
	return len(r.log)
}

func (r *requests) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Join(r.log, " ")
}

// waitCases runs the two activities that wait against one server. handle gets the
// number of the request, and says whether the turn is committed or the slot free.
func waitCases(t *testing.T, handle func(w http.ResponseWriter, n int, wait bool) (done, answered bool), check func(t *testing.T, seen string, took time.Duration, err error)) {
	for name, run := range map[string]func(context.Context, *RunnerActivities) error{
		"AwaitTurnCommit": func(ctx context.Context, a *RunnerActivities) error {
			res, err := a.AwaitTurnCommit(ctx, AwaitTurnCommitInput{TurnID: "t"})
			if err == nil && !res.Committed {
				err = errors.New("no commit")
			}
			return err
		},
		"AcquireReviewSlot": func(ctx context.Context, a *RunnerActivities) error {
			res, err := a.AcquireReviewSlot(ctx, AcquireReviewSlotInput{AdmissionID: "a", PoolKey: "p", RepoKey: "o/r", HeadSHA: "h"})
			if err == nil && !res.Admitted {
				err = errors.New("no slot")
			}
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			var seen requests
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				wait := strings.HasSuffix(r.URL.Path, "/wait")
				if wait && r.URL.Query().Get("timeout") != "15s" {
					t.Errorf("the wait asks for timeout %q", r.URL.Query().Get("timeout"))
				}
				done, answered := handle(w, seen.add(r.URL.Path), wait)
				if !answered {
					_ = json.NewEncoder(w).Encode(map[string]any{"committed": done, "admitted": done})
				}
			}))
			defer srv.Close()
			ctx, stop := context.WithTimeout(t.Context(), 20*time.Second)
			defer stop()
			start := time.Now()
			err := run(ctx, &RunnerActivities{ArtifactsURL: srv.URL, HTTPClient: srv.Client()})
			check(t, seen.String(), time.Since(start), err)
		})
	}
}

// During a rollout a new worker can meet an old factory-artifacts.
func TestAnOlderServerGetsPolls(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusMethodNotAllowed} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			waitCases(t, func(w http.ResponseWriter, n int, wait bool) (bool, bool) {
				if wait {
					http.Error(w, "404 page not found", status)
					return false, true
				}
				return n == 4, false
			}, func(t *testing.T, seen string, took time.Duration, err error) {
				// One poll interval is between the last two requests.
				if err != nil || seen != "plain wait plain plain" || took < defaultCommitPollInterval {
					t.Fatalf("requests %q in %s, %v", seen, took, err)
				}
			})
		})
	}
}

// The answer of a wait that ran to its limit has the state after a lost event.
func TestAWaitThatEndsWithoutAnEventIsAskedAgain(t *testing.T) {
	waitCases(t, func(_ http.ResponseWriter, n int, _ bool) (bool, bool) {
		if n > 1 {
			time.Sleep(defaultCommitPollInterval)
		}
		return n == 3, false
	}, func(t *testing.T, seen string, took time.Duration, err error) {
		// The activity does not sleep after a full wait.
		if err != nil || seen != "plain wait wait" || took > 3*defaultCommitPollInterval {
			t.Fatalf("requests %q in %s, %v", seen, took, err)
		}
	})
}

func TestEventWaiterPausesAfterAWaitThatEndsEarly(t *testing.T) {
	const interval = 200 * time.Millisecond
	w := newEventWaiter(0, interval)
	ask := func(wantWait bool, answer error) time.Duration {
		t.Helper()
		start := time.Now()
		if err := w.next(t.Context(), func(ctx context.Context, wait bool) error {
			if _, bounded := ctx.Deadline(); wait != wantWait || bounded != wantWait {
				t.Fatalf("wait = %t with a limit = %t, want %t", wait, bounded, wantWait)
			}
			return answer
		}); !errors.Is(err, answer) {
			t.Fatal(err)
		}
		if err := w.pause(t.Context()); err != nil {
			t.Fatal(err)
		}
		return time.Since(start)
	}
	if took := ask(false, nil); took >= interval {
		t.Errorf("the first request delays the wait by %s", took)
	}
	outage := conflict.WrapHTTPStatus(http.StatusServiceUnavailable, "factory-artifacts", "")
	for _, answer := range []error{nil, outage, nil} {
		if took := ask(true, answer); took < interval {
			t.Errorf("a wait that ends at once (%v) is asked again after %s", answer, took)
		}
	}
	ctx, stop := context.WithCancel(t.Context())
	stop()
	if err := w.pause(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("pause = %v after the cancel", err)
	}
	if w := newEventWaiter(time.Millisecond, interval); !w.polls || w.interval != time.Millisecond {
		t.Error("an interval in the input must ask for polls")
	}
}
