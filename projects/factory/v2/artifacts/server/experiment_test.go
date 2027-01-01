package server

import (
	"net/http"
	"strings"
	"testing"
)

func TestExperimentObjects(t *testing.T) {
	h := newHarness(t, ModeStandard, "", nil)
	explorer := h.actorToken(t, "factory-r-homelab", "explorer", "uid-1")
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
		{"PUT", "trials%2Ftrial-1%2Fpatch.diff", "runner-tok", "+change", http.StatusCreated},
		{"PUT", "trials%2Ftrial-1%2Ftrace.json", "runner-tok", "{}", http.StatusCreated},
		{"PUT", "trials%2Ftrial-1%2Ftrace.json", "runner-tok", "{}x", http.StatusConflict},
		{"GET", "trials%2Ftrial-1%2Ftrace.json", "runner-tok", "", http.StatusOK},
		{"GET", "trials%2Ftrial-1%2Ftrace.json", "unknown-tok", "", http.StatusForbidden},
		{"GET", "trials%2Ftrial-1%2Ftrace.json", explorer, "", http.StatusUnauthorized},
		{"PUT", "trials%2Ftrial-2%2Fpatch.diff", explorer, "x", http.StatusUnauthorized},
		{"PUT", "trials%2Ftrial-1%2Flog.jsonl", "runner-tok", "x", http.StatusBadRequest},
		{"PUT", "trials%2F..%2Fpatch.diff", "runner-tok", "x", http.StatusBadRequest},
		{"PUT", "trials%2Ftrial-0%2Fpatch.diff", "runner-tok", "x", http.StatusBadRequest},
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
	if got := string(h.objects.objects["experiments/HOME-1-abc/trials/trial-1/patch.diff"]); got != "+change" {
		t.Fatalf("trial diff = %q", got)
	}
}

func TestStoryboardExperimentRoutes(t *testing.T) {
	const base = "/internal/v1/storyboard/experiments"
	const token = "storyboard-tok"
	const valid = "/HOME-1-abc/"
	h := newHarness(t, ModeStandard, "", nil)
	actor := h.actorToken(t, "factory-r-homelab", "explorer", "uid-1")
	for _, key := range []string{"Z2-2-fff/log.jsonl", "HOME-0-af/log.jsonl", "HOME-1-AB/log.jsonl", "replay-holdout/private.tar", "HOME-01-a/log.jsonl", "HOME-1-abc/contract.yaml", "HOME-1-abc/log.jsonl", "HOME-1-abc/outcome.json"} {
		h.objects.objects["experiments/"+key] = []byte(key)
	}
	if r := h.do(t, "GET", base, token, nil, nil); r.Code != 200 || strings.TrimSpace(r.Body.String()) != `{"experiments":["HOME-1-abc","Z2-2-fff"]}` {
		t.Fatalf("list %d %s", r.Code, r.Body)
	}
	for _, name := range []string{"contract.yaml", "log.jsonl", "outcome.json"} {
		if r := h.do(t, "GET", base+valid+name, token, nil, nil); r.Code != 200 || r.Body.String() != "HOME-1-abc/"+name {
			t.Fatalf("get %s: %d %s", name, r.Code, r.Body)
		}
	}
	for _, path := range []string{"/replay-holdout/contract.yaml", "/HOME-1-AA/log.jsonl", valid + "baseline.bundle", valid + "patch.diff", valid + "trace.json", valid + "trials%2Ftrial-1%2Ftrace.json", valid + "..%2Flog.jsonl"} {
		if r := h.do(t, "GET", base+path, token, nil, nil); r.Code != 400 {
			t.Errorf("get %s: %d", path, r.Code)
		}
	}
	intsec := newHarness(t, ModeIntsec, "", nil)
	for _, path := range []string{base, base + valid + "log.jsonl"} {
		for who, code := range map[string]int{"": 401, "runner-tok": 403, "unknown-tok": 403, actor: 403} {
			if r := h.do(t, "GET", path, who, nil, nil); r.Code != code {
				t.Errorf("get %s: %d want %d", path, r.Code, code)
			}
		}
		if r := h.do(t, "PUT", path, token, nil, nil); r.Code != 405 {
			t.Errorf("put %s: %d", path, r.Code)
		}
		if r := intsec.do(t, "GET", path, token, nil, nil); r.Code != 404 {
			t.Errorf("intsec %s: %d", path, r.Code)
		}
	}
	if r := h.do(t, "GET", "/internal/v1/experiments"+valid+"baseline.bundle", token, nil, nil); r.Code != 403 {
		t.Fatalf("internal access: %d", r.Code)
	}
}
