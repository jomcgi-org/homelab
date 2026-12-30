package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

var errRefused = errors.New("connection refused")

// A synctest bubble has its own clock, so an hour of retries takes no time.
// queueTest records when each signal is accepted, as "workflow/delivery@time".
type queueTest struct {
	*signalQueue
	start  time.Time
	refuse func(delivery string, at time.Duration) error

	record   sync.Mutex
	accepted []string
	attempts int
	logged   bytes.Buffer
}

func inQueue(t *testing.T, refuse func(string, time.Duration) error, run func(*queueTest)) {
	synctest.Test(t, func(t *testing.T) {
		q := &queueTest{start: time.Now(), refuse: refuse}
		log.SetOutput(q)
		defer log.SetOutput(os.Stderr)
		q.signalQueue = newSignalQueue(func(ctx context.Context, s reviewSignalTarget) error {
			q.record.Lock()
			defer q.record.Unlock()
			q.attempts++
			if err := q.refuse(s.Signal.DeliveryID, time.Since(q.start)); err != nil {
				return err
			}
			q.accepted = append(q.accepted, fmt.Sprintf("%s/%s@%s", s.WorkflowID, s.Signal.DeliveryID, time.Since(q.start)))
			return nil
		})
		defer q.giveUp()
		run(q)
	})
}

func (q *queueTest) signal(workflow, delivery string) {
	q.add(reviewSignalTarget{WorkflowID: workflow, Signal: PRReviewSignal{EventKind: "pull_request", DeliveryID: delivery}})
}

// want waits for d on the bubble's clock and compares the accepted signals.
func (q *queueTest) want(t *testing.T, d time.Duration, accepted string) {
	t.Helper()
	time.Sleep(d)
	synctest.Wait()
	q.record.Lock()
	defer q.record.Unlock()
	if got := strings.Join(q.accepted, " "); got != accepted {
		t.Fatalf("after %s accepted %q, want %q", time.Since(q.start), got, accepted)
	}
}

func (q *queueTest) Write(line []byte) (int, error) {
	q.record.Lock()
	defer q.record.Unlock()
	return q.logged.Write(line)
}

// log returns what the queue logged, once all its signals wait or are done.
func (q *queueTest) log() string {
	synctest.Wait()
	q.record.Lock()
	defer q.record.Unlock()
	return q.logged.String()
}

func until(end time.Duration) func(string, time.Duration) error {
	return func(_ string, at time.Duration) error {
		if at < end {
			return errRefused
		}
		return nil
	}
}

func TestRefusedSignalIsSentAgain(t *testing.T) {
	inQueue(t, until(40*time.Minute), func(q *queueTest) {
		q.signal("pr1", "a")
		q.want(t, 40*time.Minute-time.Second, "")
		q.want(t, 20*time.Second, "pr1/a@40m0s")
		// A second copy would start another pass over the PR.
		q.want(t, 2*time.Hour, "pr1/a@40m0s")
		if n := strings.Count(q.log(), "\n"); n != 2 || !strings.Contains(q.log(), "signal refused: event=pull_request delivery=a workflow=pr1: connection refused") {
			t.Fatalf("log: %s", q.log())
		}
	})
}

func TestSignalsOfOneWorkflowKeepTheirOrder(t *testing.T) {
	refuse := func(delivery string, at time.Duration) error {
		if delivery == "closed" && at < 3*time.Minute || delivery == "reopened" && at < 5*time.Minute {
			return errRefused
		}
		return nil
	}
	inQueue(t, refuse, func(q *queueTest) {
		q.signal("pr1", "closed")
		q.want(t, time.Minute, "")
		q.signal("pr1", "reopened")
		// If the pod is killed now, only this line names the signal.
		if !strings.Contains(q.log(), "signal waits: event=pull_request delivery=reopened workflow=pr1") {
			t.Fatalf("no line for a signal behind another: %s", q.log())
		}
		// The wait of one PR does not hold up another.
		q.signal("pr2", "opened")
		q.want(t, 0, "pr2/opened@1m0s")
		q.want(t, 3*time.Minute, "pr2/opened@1m0s pr1/closed@3m0s")
		q.signal("pr1", "synchronize")
		q.want(t, 2*time.Minute, "pr2/opened@1m0s pr1/closed@3m0s pr1/reopened@5m0s pr1/synchronize@5m0s")
		q.signal("pr1", "labeled")
		q.want(t, 0, "pr2/opened@1m0s pr1/closed@3m0s pr1/reopened@5m0s pr1/synchronize@5m0s pr1/labeled@6m0s")
	})
}

func TestSignalIsGivenUpAfterItsWindow(t *testing.T) {
	inQueue(t, until(1000*time.Hour), func(q *queueTest) {
		q.signal("pr1", "a")
		q.signal("pr1", "b")
		q.want(t, signalWindow-time.Minute, "")
		if strings.Contains(q.log(), "lost") {
			t.Fatalf("given up early: %s", q.log())
		}
		// The window of b also began when it arrived, not when a was given up.
		q.want(t, 2*time.Minute, "")
		for _, delivery := range []string{"a", "b"} {
			if !strings.Contains(q.log(), "signal lost: event=pull_request delivery="+delivery+" workflow=pr1: connection refused") {
				t.Fatalf("no line for lost signal %s: %s", delivery, q.log())
			}
		}
		q.record.Lock()
		defer q.record.Unlock()
		// Four tries in the first 15 s, then one each 15 s.
		if q.attempts < 200 || q.attempts > 260 {
			t.Fatalf("%d attempts in an hour", q.attempts)
		}
		q.mu.Lock()
		defer q.mu.Unlock()
		if q.waiting != 0 || len(q.newest) != 0 {
			t.Fatalf("%d signals and %d workflows still in the queue", q.waiting, len(q.newest))
		}
	})
}

func TestHangingCallEnds(t *testing.T) {
	inQueue(t, until(0), func(q *queueTest) {
		accept := q.send
		hung := false
		q.send = func(ctx context.Context, s reviewSignalTarget) error {
			if !hung {
				hung = true
				<-ctx.Done()
				return ctx.Err()
			}
			return accept(ctx, s)
		}
		q.signal("pr1", "a")
		q.want(t, 20*time.Second, "pr1/a@11s")
	})
}

func TestBacklogIsBounded(t *testing.T) {
	inQueue(t, until(time.Minute), func(q *queueTest) {
		for i := range signalBacklog {
			q.signal(fmt.Sprint("pr", i), "a")
		}
		if strings.Contains(q.log(), "lost") {
			t.Fatal("a signal was lost before the queue was full")
		}
		q.signal("late", "b")
		if !strings.Contains(q.log(), "signal lost: event=pull_request delivery=b workflow=late") {
			t.Fatal("no line for the signal that found the queue full")
		}
		time.Sleep(2 * time.Minute)
		q.log()
		q.record.Lock()
		accepted := len(q.accepted)
		q.accepted = nil
		q.record.Unlock()
		if accepted != signalBacklog {
			t.Fatalf("accepted %d signals, want %d", accepted, signalBacklog)
		}
		q.signal("next", "c")
		q.want(t, 0, "next/c@2m0s")
	})
}

func TestCloseDrainsTheQueue(t *testing.T) {
	t.Run("temporal answers again", func(t *testing.T) {
		inQueue(t, until(5*time.Minute), func(q *queueTest) {
			q.signal("pr1", "a")
			q.signal("pr1", "b")
			q.want(t, 2*time.Minute, "")
			// A delivery that is still in flight when the queue closes.
			time.AfterFunc(time.Minute, func() { q.signal("pr1", "c") })
			q.close()
			q.want(t, time.Minute, "pr1/a@5m0s pr1/b@5m0s")
			if !strings.Contains(q.log(), "signal lost: event=pull_request delivery=c") {
				t.Fatalf("no line for a signal after close: %s", q.log())
			}
		})
	})
	for name, hangs := range map[string]bool{"temporal stays away": false, "temporal does not answer": true} {
		t.Run(name, func(t *testing.T) {
			inQueue(t, until(time.Hour), func(q *queueTest) {
				if hangs {
					q.send = func(ctx context.Context, _ reviewSignalTarget) error {
						<-ctx.Done()
						return ctx.Err()
					}
				}
				q.signal("pr1", "a")
				q.signal("pr1", "b")
				q.close()
				if took := time.Since(q.start); took != signalDrain {
					t.Fatalf("close took %s, want %s", took, signalDrain)
				}
				for _, delivery := range []string{"a", "b"} {
					if !strings.Contains(q.log(), "signal lost: event=pull_request delivery="+delivery) {
						t.Fatalf("no line for lost signal %s: %s", delivery, q.log())
					}
				}
			})
		})
	}
}

// GitHub gets its answer at once, and the signal arrives when Temporal is back.
func TestTemporalOutageDoesNotLoseADelivery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		log.SetOutput(&bytes.Buffer{})
		defer log.SetOutput(os.Stderr)
		start := time.Now()
		fake := &fakeSignalStarter{hangs: true}
		bridge := newBridge(fake, defaultTemporalReviewTaskQueue, nil)
		h := receiverWithBridge([]byte("secret"), map[int64]bool{9: true}, func(context.Context, int64, string, int64, string, fact) error { return nil }, bridge)
		body := `{"action":"checks_requested","repository":{"id":9,"full_name":"jomcgi-org/homelab"},"merge_group":{"base_ref":"refs/heads/main","head_sha":"HEAD","head_ref":"refs/heads/gh-readonly-queue/main/pr-15-HEAD"}}`
		body = strings.ReplaceAll(body, "HEAD", strings.Repeat("a", 40))
		req := httptest.NewRequest("POST", "/webhooks/github", strings.NewReader(body))
		req.Header.Set("X-Hub-Signature-256", signWebhook([]byte("secret"), body))
		req.Header.Set("X-GitHub-Delivery", "11111111-2222-3333-4444-555555555556")
		req.Header.Set("X-GitHub-Event", "merge_group")
		w := httptest.NewRecorder()
		h(w, req)
		if w.Code != 204 || time.Since(start) != 0 {
			t.Fatalf("status %d after %s", w.Code, time.Since(start))
		}
		// Temporal is back while the pod stops, before the client closes.
		time.Sleep(2 * time.Second)
		synctest.Wait()
		fake.mu.Lock()
		hanging := len(fake.calls)
		fake.hangs = false
		fake.mu.Unlock()
		bridge.Close()
		if hanging != 1 || len(fake.calls) != 2 || fake.calls[1].WorkflowID != "pr-review/jomcgi-org/homelab/15" {
			t.Fatalf("%d calls without an answer, then %+v", hanging, fake.calls)
		}
		if !fake.closed || fake.calledClosed {
			t.Fatalf("client closed %t, called after that %t", fake.closed, fake.calledClosed)
		}
	})
}

// A work item looks at its PR again by itself, so its signals take no room from
// the reviews and end earlier.
func TestWorkItemSignalsGiveWayToReviews(t *testing.T) {
	inQueue(t, until(2*time.Hour), func(q *queueTest) {
		for i := range signalBacklog {
			q.add(reviewSignalTarget{WorkflowID: fmt.Sprintf("wi%d", i), WorkItem: true})
		}
		q.mu.Lock()
		waiting := q.waiting
		q.mu.Unlock()
		if waiting != workItemBacklog {
			t.Errorf("%d signals of work items wait, want %d", waiting, workItemBacklog)
		}
		q.signal("pr1", "a")
		time.Sleep(workItemWindow + time.Minute)
		synctest.Wait()
		q.mu.Lock()
		waiting = q.waiting
		q.mu.Unlock()
		if waiting != 1 {
			t.Errorf("%d signals wait after the window of the work items, want the one of the review", waiting)
		}
	})
}
