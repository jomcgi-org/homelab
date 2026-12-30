package activities

import (
	"context"
	"errors"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/conflict"
)

const (
	// eventWait is the longest time of one wait on factory-artifacts. The activity
	// then does its own checks and asks again, so a lost event costs no more.
	eventWait = 15 * time.Second
	// eventWaitCallTimeout bounds the request of one wait. It is shorter than the
	// heartbeat timeout of the activities that wait.
	eventWaitCallTimeout = 20 * time.Second
)

// eventWaiter paces an activity that asks factory-artifacts for a state until the
// state is final. The first request is a plain one. Each later one is a wait of
// up to eventWait, which factory-artifacts answers when the state changes. The
// activity polls the plain endpoint instead when its input sets an interval, or
// when factory-artifacts is too old to have the wait endpoint.
type eventWaiter struct {
	interval time.Duration // between two polls, and after a wait that ends early
	polls    bool
	asked    bool
	waited   bool          // the last request was a wait
	took     time.Duration // the time of the last request
}

func newEventWaiter(interval, defaultInterval time.Duration) *eventWaiter {
	if interval > 0 {
		return &eventWaiter{interval: interval, polls: true}
	}
	return &eventWaiter{interval: defaultInterval}
}

// next calls ask for one request: a wait, or the plain request. HTTP 404 or 405
// for a wait changes to polls for good, and asks the plain endpoint at once. That
// answer also says when the 404 is about the resource.
func (e *eventWaiter) next(ctx context.Context, ask func(ctx context.Context, wait bool) error) error {
	e.waited = e.asked && !e.polls
	e.asked = true
	if !e.waited {
		return ask(ctx, false)
	}
	start := time.Now()
	waitCtx, cancel := context.WithTimeout(ctx, eventWaitCallTimeout)
	defer cancel()
	err := ask(waitCtx, true)
	e.took = time.Since(start)
	if errors.Is(err, conflict.ErrNotFound) || errors.Is(err, conflict.ErrMethodNotAllowed) {
		e.polls, e.waited = true, false
		return ask(ctx, false)
	}
	return err
}

// pause sleeps between two polls. A wait needs no pause, unless it ended early
// with no final state: factory-artifacts stops, or it is down.
func (e *eventWaiter) pause(ctx context.Context) error {
	if !e.polls && (!e.waited || e.took >= e.interval) {
		return ctx.Err()
	}
	timer := time.NewTimer(e.interval)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
