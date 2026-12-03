package main

import (
	"context"
	"testing"
	"time"
)

// Replay of the pool sweep model (specs/pool_sweep.tla) against the real pool
// and the fake ate API.
//
// Each step is one or more model actions. The pool runs List and Sweep in one
// call, so the fake API has a hook between them: a handout in that hook is
// the model's Handout after List and before Sweep. The delete workers never
// start, so a delete that the sweep decides stays in the queue, where the
// harness reads it (the model's doomed set). After every step the harness
// checks the model's invariants on the pool:
//
//   - NoLostChild: the pool tracks every child that the API holds.
//   - NoFreshChildDoomed: the sweep queues no delete for a child inside
//     SweepGrace of its handout.
//
// The first three steps of each trace are the counterexample that TLC prints
// for pool_sweep_bug_prune_without_grace_swept.cfg. To replay a new
// counterexample, translate each TLC action into the step of the same name.
type sweepReplay struct {
	*env
	child   *child               // the child of the trace
	handout map[string]time.Time // model: the start of each grace window
	doomed  map[string]bool      // model: deletes that the sweep queued
}

type sweepStep struct {
	action string // TLA+ action names, for failure messages
	do     func(r *sweepReplay)
}

func newSweepReplay(t *testing.T) *sweepReplay {
	e := newEnv(t, nil)
	e.pool.delOnce.Do(func() {}) // no delete worker starts
	return &sweepReplay{env: e, handout: map[string]time.Time{}, doomed: map[string]bool{}}
}

// fallback is path A: the pool is empty, so the request creates its child.
func (r *sweepReplay) fallback() {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	c, err := r.pool.fallbackChild(ctx)
	if err != nil {
		r.t.Fatalf("fallback child: %v", err)
	}
	r.child, r.handout[c.name] = c, r.clock.now()
}

// replenishThenClaim is the pool path: a background create, then a claim.
func (r *sweepReplay) replenishThenClaim() {
	r.t.Helper()
	p := r.pool
	name := p.newName()
	p.mu.Lock()
	p.creating[name] = struct{}{}
	p.mu.Unlock()
	p.bg.Add(1)
	p.replenish(name)
	c, ok := p.claim()
	if !ok || c.name != name {
		r.t.Fatalf("claim = %v, %v, want %s", c, ok, name)
	}
	r.child, r.handout[c.name] = c, r.clock.now()
}

// sweep is the model's List, then Sweep. With between, the handout runs
// after List: the List response is stale when the pool uses it.
func (r *sweepReplay) sweep(between func()) {
	if between != nil {
		r.api.afterList.Store(&between)
	}
	r.pool.sweep(context.Background())
	for {
		select {
		case n := <-r.pool.delQ:
			r.doomed[n] = true
			continue
		default:
		}
		return
	}
}

func (r *sweepReplay) check(step int, action string) {
	r.t.Helper()
	p := r.pool
	p.mu.Lock()
	tracked := map[string]bool{}
	for _, c := range p.waiting {
		tracked[c.name] = true
	}
	for n := range p.creating {
		tracked[n] = true
	}
	for n := range p.served {
		tracked[n] = true
	}
	p.mu.Unlock()
	for _, n := range r.api.names(r.cfg.prefix()) {
		if !tracked[n] {
			r.t.Fatalf("step %d (%s): NoLostChild: the API holds %s and the pool does not track it", step, action, n)
		}
	}
	for n := range r.doomed {
		if age := r.clock.now().Sub(r.handout[n]); age < r.cfg.SweepGrace {
			r.t.Fatalf("step %d (%s): NoFreshChildDoomed: the sweep deletes %s %s after its handout, inside SweepGrace (%s)",
				step, action, n, age.Round(time.Second), r.cfg.SweepGrace)
		}
	}
}

func TestPoolSweepModelReplay(t *testing.T) {
	listSweep := sweepStep{"List, Sweep", func(r *sweepReplay) { r.sweep(nil) }}
	// The tail continues past the counterexample. The correct protocol still
	// deletes a child that outlives its grace window (the model's witness),
	// and still drops the entry of a child that is gone.
	tail := []sweepStep{
		{"AssertKept", func(r *sweepReplay) {
			if len(r.doomed) != 0 {
				r.t.Fatalf("the sweep deleted %v inside the grace window", r.doomed)
			}
		}},
		{"GraceElapse", func(r *sweepReplay) { r.clock.advance(r.cfg.SweepGrace + time.Second) }},
		listSweep, // the child is an orphan
		listSweep, // the second sighting dooms it
		{"AssertDoomed", func(r *sweepReplay) {
			if !r.doomed[r.child.name] {
				r.t.Fatalf("the sweep did not delete %s after its grace window", r.child.name)
			}
		}},
		{"Delete", func(r *sweepReplay) { r.api.exit(r.child.name) }},
		listSweep,
		{"AssertPruned", func(r *sweepReplay) {
			r.pool.mu.Lock()
			defer r.pool.mu.Unlock()
			if len(r.pool.served) != 0 {
				r.t.Fatalf("served = %v, want no entry for a child that is gone", r.pool.served)
			}
		}},
	}
	for name, handout := range map[string]func(r *sweepReplay){
		"fallback child":     (*sweepReplay).fallback,
		"claim after refill": (*sweepReplay).replenishThenClaim,
	} {
		t.Run(name, func(t *testing.T) {
			r := newSweepReplay(t)
			trace := append([]sweepStep{
				{"List, Handout, Sweep", func(r *sweepReplay) { r.sweep(func() { handout(r) }) }},
				listSweep,
				listSweep,
			}, tail...)
			for i, s := range trace {
				s.do(r)
				r.check(i+1, s.action)
			}
		})
	}
}

// Without the model's invariant checks, the same race ends in a delete: the
// third sweep after a stale List queues the child that still serves.
func TestSweepKeepsAChildHandedOutAfterTheList(t *testing.T) {
	r := newSweepReplay(t)
	r.sweep(r.fallback)
	r.sweep(nil)
	r.sweep(nil)
	if r.doomed[r.child.name] {
		t.Fatalf("the sweep deleted %s, handed out %s ago, inside SweepGrace (%s)",
			r.child.name, r.clock.now().Sub(r.handout[r.child.name]).Round(time.Millisecond), r.cfg.SweepGrace)
	}
}
