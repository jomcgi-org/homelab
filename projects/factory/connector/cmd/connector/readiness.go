package main

import (
	"net/http"
	"sync/atomic"
)

// Startup phases for /readyz (HOME-1748). The Deployment rolls out a new pod
// beside the old one and stops the old pod only once the new one is ready.
// Ready therefore means "can take over": the config loaded, the migrations
// applied and the rest of startup passed. A pod that fails any of these
// exits before it is ready, and the old pod keeps the writer lock.
//
//	starting ──keys missing──▶ waiting-keys (ready) ──keys──▶ starting
//	starting ──lock held by peer──▶ standby (ready) ──lock──▶ writer (ready)
//
// waiting-keys is ready because on a fresh install the itsaplan bootstrap
// writes the keys only once the rest of the release is healthy.
const (
	phaseStarting int32 = iota
	phaseWaitingKeys
	phaseStandby
	phaseWriter
)

type readiness struct{ phase atomic.Int32 }

func (r *readiness) set(p int32) { r.phase.Store(p) }

func (r *readiness) acquired(ok bool, err error) {
	switch {
	case err != nil:
		r.set(phaseStarting)
	case ok:
		r.set(phaseWriter)
	default:
		r.set(phaseStandby)
	}
}

func (r *readiness) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	if r.phase.Load() == phaseStarting {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusOK)
}
