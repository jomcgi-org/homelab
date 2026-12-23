package syncer

import (
	"context"
	"errors"
	"fmt"
	"time"
)

const (
	minRetry = 30 * time.Second
	maxRetry = 5 * time.Minute
)

// problem is a call that failed, or an import whose next try waits. An error
// gets one log line when it starts, and one when the call did not fail for
// maxRetry.
type problem struct {
	text   string        // the logged error
	logged time.Time     // zero without an error
	wait   time.Duration // doubles each time
	next   time.Time     // a postponed call waits until then
	seen   time.Time     // when a pass last ran into the problem
}

// check reports whether a call worked, and records the problem if it did not.
func (s *Syncer) check(stats *SyncStats, call string, err error) bool {
	if err == nil {
		return true
	}
	if errors.Is(err, context.Canceled) {
		return false // The daemon stops.
	}
	stats.Errors++
	p := s.delay(call)
	// An error text can hold a random ID or port, so another text waits an hour.
	if text := err.Error(); p.logged.IsZero() || text != p.text && time.Since(p.logged) >= time.Hour {
		p.text, p.logged = text, time.Now()
		fmt.Fprintf(s.cfg.LogOut, "t3-ate-sync: %s: %s\n", call, text)
	}
	return false
}

// delay makes the next try of a call wait, twice as long each time.
func (s *Syncer) delay(call string) *problem {
	p := s.problems[call]
	if p == nil {
		p = &problem{}
		s.problems[call] = p
	}
	p.seen = time.Now()
	p.wait = min(max(2*p.wait, minRetry), maxRetry)
	p.next = p.seen.Add(p.wait)
	return p
}

// limitImports lets imports start for one more interval. T3 can take minutes
// for each, and the threads that it has must not wait for all of them.
func (s *Syncer) limitImports() {
	if s.interval > 0 {
		s.lastImport = time.Now().Add(s.interval)
	}
}

// postponed reports that an import must wait for a later pass, because its last
// try was a short time ago or because this pass takes too long.
func (s *Syncer) postponed(call string) bool {
	now := time.Now()
	wait := !s.lastImport.IsZero() && now.After(s.lastImport)
	if p := s.problems[call]; p != nil && (wait || now.Before(p.next)) {
		p.seen, wait = now, true
	}
	return wait
}

// nextTry is zero for a call that does not wait.
func (s *Syncer) nextTry(call string) time.Time {
	if p := s.problems[call]; p != nil {
		return p.next
	}
	return time.Time{}
}

// endPass drops the problems that no pass ran into for maxRetry. One pass
// without a failure proves nothing, because it can have made no such call.
func (s *Syncer) endPass() {
	for call, p := range s.problems {
		if time.Since(p.seen) >= maxRetry {
			delete(s.problems, call)
			if !p.logged.IsZero() {
				fmt.Fprintf(s.cfg.LogOut, "t3-ate-sync: %s: no failure for %s\n", call, maxRetry)
			}
		}
	}
}
