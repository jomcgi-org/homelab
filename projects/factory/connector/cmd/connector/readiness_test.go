package main

import (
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
