package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestReadyOnlyOnceTheConnectorCanTakeOver(t *testing.T) {
	var r readiness
	code := func() int {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/readyz", nil))
		return w.Code
	}
	for _, step := range []struct {
		phase int32
		want  int
	}{
		// Config loaded, migrations not yet applied: a rollout must wait.
		{phaseStarting, http.StatusServiceUnavailable},
		// A fresh install waits for keys the bootstrap writes after health.
		{phaseWaitingKeys, http.StatusOK},
		{phaseStarting, http.StatusServiceUnavailable},
		{phaseStandby, http.StatusOK},
		{phaseWriter, http.StatusOK},
	} {
		r.set(step.phase)
		if got := code(); got != step.want {
			t.Fatalf("phase %d: /readyz = %d, want %d", step.phase, got, step.want)
		}
	}
}

func TestAcquisitionErrorWithdrawsStandbyReadiness(t *testing.T) {
	var r readiness
	failure := errors.New("binding write failed")
	for _, step := range []struct {
		ok   bool
		err  error
		want int
	}{
		{false, failure, http.StatusServiceUnavailable},
		{false, nil, http.StatusOK},
		{false, failure, http.StatusServiceUnavailable},
		{true, nil, http.StatusOK},
	} {
		r.acquired(step.ok, step.err)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, nil)
		if w.Code != step.want {
			t.Fatalf("acquire (%t, %v): /readyz = %d, want %d", step.ok, step.err, w.Code, step.want)
		}
	}
}
