// invariant: HOME-2253-1
package v2grants

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"slices"
	"time"
)

// A reservation holds a call slot of its turn until Postgres closes it. The
// Store therefore keeps each ended call until Postgres has confirmed that, and
// repeats a statement that failed in the background, one at a time. This counts
// no call twice, because broker_settle_call changes only a reservation that is
// still open.
const (
	firstRetry = 100 * time.Millisecond
	maxRetry   = 2 * time.Second
	// retryFor and maxEnded bound what a long outage leaves to do.
	retryFor = time.Hour
	maxEnded = 1000
	// lateReserve is how long a reserve without an answer can still take
	// effect. Its packets can be on their way, or the server can wait for a
	// lock and not notice that the connection is gone.
	lateReserve = 2 * time.Minute
)

// ending is a call that has ended, and how to close its reservation.
type ending struct {
	reservationID string
	actual        sql.NullInt64
	uncertain     bool
	// unanswered marks a reserve without an answer. Until lateReserve has
	// passed, "no such reservation" does not mean that there will be none.
	unanswered bool
	since      time.Time
}

// track counts the calls that hold a reservation.
func (s *Store) track(change int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.running += change
}

// closeLater takes over a call whose reservation Postgres did not close.
func (s *Store) closeLater(end ending) {
	end.since = time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.running--
	if len(s.ended) == maxEnded {
		s.logger().Error("v2 reservation given up, too many are open", "reservation_id", end.reservationID)
		return
	}
	s.ended = append(s.ended, end)
	if !s.retrying {
		s.retrying = true
		go s.retry()
	}
}

func (s *Store) retry() {
	for wait := cmp.Or(s.firstRetry, firstRetry); ; wait = min(2*wait, maxRetry) {
		time.Sleep(wait)
		if !s.closeEnded() {
			return
		}
	}
}

// closeEnded tries to close the reservation of each ended call and reports
// whether one is left. It stops at the first failure, so an outage costs one
// connection. The call that failed goes to the end of the queue, so it holds
// up no other call.
func (s *Store) closeEnded() (left bool) {
	s.mu.Lock()
	round := slices.Clone(s.ended)
	s.mu.Unlock()
	for _, end := range round {
		wasOpen, err := s.close(context.Background(), end)
		age := time.Since(end.since)
		again := err != nil && age < retryFor || err == nil && !wasOpen && end.unanswered && age < lateReserve
		if err != nil && !again {
			s.logger().Error("v2 reservation given up", "reservation_id", end.reservationID, "after", age.String(), "err", err)
		} else if wasOpen {
			s.logger().Info("v2 reservation closed late", "reservation_id", end.reservationID, "after", age.String())
		}
		s.mu.Lock()
		s.ended = s.ended[1:]
		if again {
			s.ended = append(s.ended, end)
		}
		s.mu.Unlock()
		if err != nil {
			break
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.retrying = len(s.ended) > 0
	return s.retrying
}

// close asks Postgres to close a reservation and reports whether it was open.
func (s *Store) close(ctx context.Context, end ending) (wasOpen bool, err error) {
	ctx, cancel := s.bound(ctx)
	defer cancel()
	err = s.DB.QueryRowContext(ctx,
		`SELECT factory_v2.broker_settle_call($1, $2, $3)`,
		end.reservationID, end.actual, end.uncertain,
	).Scan(&wasOpen)
	return wasOpen, err
}

// Drain waits until every call has ended and Postgres has closed its
// reservation. Call it when no new call can start.
func (s *Store) Drain(ctx context.Context) error {
	for {
		s.mu.Lock()
		open := s.running + len(s.ended)
		s.mu.Unlock()
		if open == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%d v2 reservations are not closed", open)
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func (s *Store) logger() *slog.Logger { return cmp.Or(s.Logger, slog.Default()) }
