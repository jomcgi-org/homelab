// invariant: FACT-12
package meshmeter

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"
)

// A reservation holds a call slot of its turn until the meter closes it. As in
// v2grants, the broker keeps each ended call and repeats its settlement in the
// background, one at a time. The meter counts a repeated step once.
const (
	firstRetry = 100 * time.Millisecond
	maxRetry   = 2 * time.Second
	// retryFor and maxEnded bound what a long outage leaves to do. After
	// retryFor each lease has expired, and the meter has closed it.
	retryFor = leaseTime
	maxEnded = 1000
	// refusedFor is how long the rest of a cost waits for a free call slot.
	refusedFor = 2 * time.Minute
)

// closeLater takes over a call whose reservation the meter did not close.
func (m *Meter) closeLater(c *call) {
	c.since = time.Now()
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.calls, c.id)
	if len(m.ended) == maxEnded {
		m.logger.Error("mesh meter reservation given up, too many are open", "reservation_id", c.id, "spent_micros", c.spent)
		return
	}
	m.ended = append(m.ended, c)
	if !m.retrying {
		m.retrying = true
		go m.retry()
	}
}

func (m *Meter) retry() {
	for wait := cmp.Or(m.firstRetry, firstRetry); ; wait = min(2*wait, maxRetry) {
		time.Sleep(wait)
		if !m.closeEnded() {
			return
		}
	}
}

// closeEnded tries to close the reservation of each ended call and reports
// whether one is left. An outage stops the round, so it costs one attempt. The
// call that failed goes to the end of the queue, so it holds up no other call.
func (m *Meter) closeEnded() (left bool) {
	m.mu.Lock()
	round := slices.Clone(m.ended)
	m.mu.Unlock()
	for _, c := range round {
		ctx, cancel := m.bound(context.Background())
		err := m.close(ctx, c)
		cancel()
		age, limit := time.Since(c.since), retryFor
		if refused(err) {
			limit = refusedFor
		}
		again := err != nil && !final(err) && age < limit
		if err == nil {
			m.logger.Info("mesh meter reservation closed late", "reservation_id", c.id, "after", age.String())
		} else if !again {
			m.logger.Error("mesh meter reservation given up", "reservation_id", c.id, "spent_micros", c.spent, "after", age.String(), "err", err)
		}
		m.mu.Lock()
		m.ended = m.ended[1:]
		if again {
			m.ended = append(m.ended, c)
		}
		m.mu.Unlock()
		if again && !refused(err) {
			break
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.retrying = len(m.ended) > 0
	return m.retrying
}

// Drain waits until every call has ended and the meter has closed its
// reservation. Call it when no new call can start.
func (m *Meter) Drain(ctx context.Context) error {
	for {
		m.mu.Lock()
		open := len(m.calls) + len(m.ended)
		m.mu.Unlock()
		if open == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%d mesh meter reservations are not closed", open)
		case <-time.After(20 * time.Millisecond):
		}
	}
}
