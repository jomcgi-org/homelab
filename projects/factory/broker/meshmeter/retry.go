// invariant: FACT-12
package meshmeter

import (
	"cmp"
	"context"
	"net/http"
	"time"
)

const (
	// Backoff of a settlement that the mesh did not answer. The mesh counts a
	// repeated settlement once.
	firstRetry = 100 * time.Millisecond
	maxRetry   = 5 * time.Second
	// maxPending bounds what a long outage leaves to do.
	maxPending = 1000
)

// settleLater repeats a settlement until the mesh answers it. Each call has its
// own schedule, because one replica of the mesh can be away while the others
// answer.
func (m *Meter) settleLater(id string, in settleRequest) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pending >= maxPending {
		m.logger.Error("mesh meter settlement given up, too many are open", "reservation_id", id)
		return
	}
	m.pending++
	go func() {
		defer m.confirmed()
		start := time.Now()
		for wait := cmp.Or(m.firstRetry, firstRetry); ; wait = min(2*wait, maxRetry) {
			time.Sleep(wait)
			ctx, cancel := m.bound(context.Background())
			err := m.post(ctx, "settle", in, nil)
			cancel()
			age := time.Since(start)
			switch {
			case err == nil:
				m.logger.Info("mesh meter call settled late", "reservation_id", id, "after", age.String())
				return
			case in.Handle == "" && answered(err) == http.StatusNotFound:
				return // the admission did not take effect
			case final(err) || age >= leaseTime:
				m.logger.Error("mesh meter settlement given up", "reservation_id", id, "after", age.String(), "err", err)
				return
			}
		}
	}()
}
