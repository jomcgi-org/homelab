package main

import (
	"context"
	"log"
	"sync"
	"time"
)

const (
	signalAttempt = 10 * time.Second // one call to Temporal, the SDK's own retries included
	signalPause   = 15 * time.Second // the longest pause between two calls
	signalWindow  = time.Hour        // how long a refused signal is tried again
	signalDrain   = 4 * time.Minute  // how long a stopping pod waits for its signals
	signalBacklog = 1000             // the most signals that wait at once

	// A work item looks at its PR again after 5 minutes without a signal, so its
	// signal is worth less than the one of a review.
	workItemWindow  = 5 * time.Minute
	workItemBacklog = signalBacklog / 2
)

// signalQueue sends signals in the background and tries a refused one again.
// Temporal has one replica, so each restart of it refuses signals for minutes.
// GitHub does not resend a delivery, and the reconcile pass does not find every
// lost signal.
//
// The signals of one workflow keep their order in this pod. A late one can still
// follow a newer one from another pod. The review reads GitHub again, so that
// costs at most one more turn. The reconcile pass repairs a late closed event. A
// late request for an old merge group can hide the newer group from the review.
type signalQueue struct {
	send func(context.Context, reviewSignalTarget) error

	ctx    context.Context // ends when the queue gives up its signals
	giveUp context.CancelFunc

	mu      sync.Mutex
	closed  bool
	waiting int
	newest  map[string]chan struct{} // per workflow, closed when its newest signal is done
	running sync.WaitGroup
}

func newSignalQueue(send func(context.Context, reviewSignalTarget) error) *signalQueue {
	ctx, giveUp := context.WithCancel(context.Background())
	return &signalQueue{send: send, ctx: ctx, giveUp: giveUp, newest: map[string]chan struct{}{}}
}

func (q *signalQueue) add(t reviewSignalTarget) {
	q.mu.Lock()
	defer q.mu.Unlock()
	backlog := signalBacklog
	if t.WorkItem {
		backlog = workItemBacklog
	}
	if q.closed || q.waiting >= backlog {
		logSignal("lost", t, "the queue is full or closed")
		return
	}
	received := time.Now()
	previous, done := q.newest[t.WorkflowID], make(chan struct{})
	if previous != nil {
		logSignal("waits", t, "an earlier one is not delivered yet")
	}
	q.newest[t.WorkflowID] = done
	q.waiting++
	q.running.Go(func() {
		if previous != nil {
			<-previous
		}
		q.deliver(t, received)
		q.mu.Lock()
		defer q.mu.Unlock()
		q.waiting--
		if q.newest[t.WorkflowID] == done {
			delete(q.newest, t.WorkflowID)
		}
		close(done)
	})
}

func (q *signalQueue) deliver(t reviewSignalTarget, received time.Time) {
	pause, window := time.Second, signalWindow
	if t.WorkItem {
		window = workItemWindow
	}
	for attempt := 1; ; attempt++ {
		ctx, cancel := context.WithTimeout(q.ctx, signalAttempt)
		err := q.send(ctx, t)
		cancel()
		if err == nil {
			if attempt > 1 {
				logSignal("delivered late", t, time.Since(received))
			}
			return
		}
		if attempt == 1 {
			logSignal("refused", t, err)
		}
		if time.Since(received)+pause > window {
			logSignal("lost", t, err)
			return
		}
		select {
		case <-time.After(pause):
		case <-q.ctx.Done():
			logSignal("lost", t, err)
			return
		}
		pause = min(2*pause, signalPause)
	}
}

// close waits up to signalDrain for the queued signals and gives up the rest.
func (q *signalQueue) close() {
	q.mu.Lock()
	q.closed = true
	q.mu.Unlock()
	time.AfterFunc(signalDrain, q.giveUp)
	q.running.Wait()
}

func logSignal(outcome string, t reviewSignalTarget, detail any) {
	log.Printf("temporal bridge signal %s: event=%s delivery=%s workflow=%s: %v", outcome, t.Signal.EventKind, t.Signal.DeliveryID, t.WorkflowID, detail)
}
