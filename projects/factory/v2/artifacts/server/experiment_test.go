package server

import (
	"net/http"
	"testing"
)

func TestExperimentObjects(t *testing.T) {
	h := newHarness(t, ModeStandard, "", nil)
	const dir = "/internal/v1/experiments/HOME-1-abc/"
	for _, step := range []struct {
		method, name, token, body string
		code                      int
	}{
		{"GET", "log.jsonl", "runner-tok", "", http.StatusNotFound},
		{"PUT", "log.jsonl", "unknown-tok", "one\n", http.StatusForbidden},
		{"PUT", "log.jsonl", "runner-tok", "one\n", http.StatusCreated},
		{"PUT", "log.jsonl", "runner-tok", "one\n", http.StatusOK}, // a replay
		{"PUT", "log.jsonl", "runner-tok", "one\ntwo\n", http.StatusOK},
		{"PUT", "log.jsonl", "runner-tok", "one\n", http.StatusConflict},
		{"PUT", "log.jsonl", "runner-tok", "uno\ntwo\nthree\n", http.StatusConflict},
		{"PUT", "contract.yaml", "runner-tok", "a", http.StatusCreated},
		{"PUT", "contract.yaml", "runner-tok", "a", http.StatusOK},
		{"PUT", "contract.yaml", "runner-tok", "ab", http.StatusConflict},
		{"PUT", "..%2F..%2Fturns", "runner-tok", "a", http.StatusBadRequest},
		{"GET", "a%2Fb", "runner-tok", "", http.StatusBadRequest},
		{"GET", "log.jsonl", "unknown-tok", "", http.StatusForbidden},
	} {
		if rec := h.do(t, step.method, dir+step.name, step.token, []byte(step.body), nil); rec.Code != step.code {
			t.Errorf("%s %s %q = %d, want %d: %s", step.method, step.name, step.body, rec.Code, step.code, rec.Body)
		}
	}
	if rec := h.do(t, "GET", dir+"log.jsonl", "runner-tok", nil, nil); rec.Code != http.StatusOK || rec.Body.String() != "one\ntwo\n" {
		t.Fatalf("log = %d %q", rec.Code, rec.Body)
	}
	if got := string(h.objects.objects["experiments/HOME-1-abc/contract.yaml"]); got != "a" {
		t.Fatalf("contract = %q", got)
	}
}
