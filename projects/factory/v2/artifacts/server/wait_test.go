package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/artifacts/pgtest"
	"github.com/jomcgi/homelab/projects/factory/v2/artifacts/store"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
)

const waitAtespace = "factory-r-homelab"

// waitTurn makes an active grant. env turns on the resident mode.
func (h *testHarness) waitTurn(t *testing.T, turnID, atespace string, env map[string]string) {
	t.Helper()
	assignment, _ := json.Marshal(TurnAssignmentSpec{Env: env})
	if _, _, err := h.srv.store.ReserveGrant(t.Context(), store.ReserveGrantParams{
		TurnID: turnID, WorkflowID: "wf", TurnSeq: 1, Atespace: atespace, PoolNamespace: atespace, PoolName: "p",
		ActorName: turnID + "-g1", Generation: 1, Role: "coder", Assignment: assignment,
		OutputPrefix: "turns/" + turnID, MaxConcurrency: 1, ExpiresAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.srv.store.ActivateGrantWithActor(t.Context(), turnID, "uid-"+turnID, turnID+"-g1"); err != nil {
		t.Fatal(err)
	}
}

func (h *testHarness) commitTurn(t *testing.T, turnID string) {
	t.Helper()
	if _, _, err := h.srv.store.CommitTurn(t.Context(), turnID, strings.Repeat("b", 64), []byte(`{}`), nil, noUpload); err != nil {
		t.Fatal(err)
	}
}

func noUpload(context.Context) error { return nil }

func slotBody(admission string) []byte {
	return []byte(fmt.Sprintf(`{"admission_id":%q,"pool_key":"pool","repo_key":"o/r","pr_number":1,"head_sha":"h",
		"kind":"post_push","priority_tier":1,"starve_after_seconds":900,"workflow_id":"w","max_concurrency":1,"lease_seconds":900}`, admission))
}

// otherReplica is a second factory-artifacts on the same database. It learns of a
// change of h only through PostgreSQL.
func (h *testHarness) otherReplica(t *testing.T) *testHarness {
	t.Helper()
	st := &store.Store{DB: pgtest.OpenAsRole(t, h.ownerDB, "factory_v2_artifacts")}
	srv, err := New(Config{
		Mode: ModeStandard, Store: st, Objects: h.objects, ActorVerifier: h.verifier, TokenReviewer: h.reviewer,
		AllowedInternalSubjects: []string{"system:serviceaccount:factory:author-runner"},
	})
	if err != nil {
		t.Fatal(err)
	}
	listens, stop := st.Wakes.Subscribe("start")
	defer stop()
	ctx, end := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		st.ListenWakes(ctx, pgtest.DSNAsRole(t, h.ownerDB, "factory_v2_artifacts"), false, slog.Default())
	}()
	t.Cleanup(func() { end(); <-done })
	select {
	case <-listens:
	case <-time.After(20 * time.Second):
		t.Fatal("the replica does not listen")
	}
	other := *h
	other.srv = srv
	return &other
}

type waitResult struct {
	at  time.Time
	rec *httptest.ResponseRecorder
}

// startWait sends a wait and makes sure that it blocks.
func (h *testHarness) startWait(t *testing.T, method, path string, body []byte) <-chan waitResult {
	t.Helper()
	return h.startWaitAs(t, "runner-tok", method, path, body)
}

func (h *testHarness) startWaitAs(t *testing.T, token, method, path string, body []byte) <-chan waitResult {
	t.Helper()
	ch := make(chan waitResult, 1)
	go func() {
		rec := h.do(t, method, path, token, body, nil)
		ch <- waitResult{time.Now(), rec}
	}()
	select {
	case got := <-ch:
		t.Fatalf("%s %s does not wait: %d %s", method, path, got.rec.Code, got.rec.Body)
	case <-time.After(100 * time.Millisecond):
	}
	return ch
}

// wantFastWake runs event against a waiter some times. A busy machine can delay
// one of them, so the fastest one must take less than 100 ms, and each one less
// than the 2 s of a poll.
func wantFastWake(t *testing.T, attempt func(n int) (event, answer time.Time)) {
	t.Helper()
	fastest := time.Hour
	for n := range 3 {
		event, answer := attempt(n)
		took := answer.Sub(event)
		if took > 2*time.Second {
			t.Fatalf("the wake took %s", took)
		}
		fastest = min(fastest, took)
	}
	if fastest >= 100*time.Millisecond {
		t.Fatalf("the fastest wake took %s, want less than 100 ms", fastest)
	}
	t.Logf("fastest wake: %s", fastest)
}

func TestAWaitEndsWithItsEvent(t *testing.T) {
	h := newHarness(t, ModeStandard, "", nil)
	resident := map[string]string{"TURN_AGENT_RESIDENT": "true"}
	put := func(turn, name string) {
		if _, _, err := h.srv.store.PutBlob(t.Context(), turn, name, turn+name, strings.Repeat("a", 64), 1, noUpload); err != nil {
			t.Fatal(err)
		}
	}
	for replica, waiter := range map[string]*testHarness{"the same replica": h, "another replica": h.otherReplica(t)} {
		id := strings.ReplaceAll(replica, " ", "-")
		turnWait := func(t *testing.T, turn, query string) <-chan waitResult {
			return waiter.startWait(t, http.MethodGet, "/internal/v1/grants/"+turn+"/wait?timeout=20s"+query, nil)
		}
		finish := func(t *testing.T, ch <-chan waitResult, event time.Time, want string) (time.Time, time.Time) {
			t.Helper()
			got := <-ch
			if got.rec.Code != http.StatusOK || !strings.Contains(got.rec.Body.String(), want) {
				t.Fatalf("wait = %d %s, want %s", got.rec.Code, got.rec.Body, want)
			}
			return event, got.at
		}
		t.Run("commit on "+replica, func(t *testing.T) {
			wantFastWake(t, func(n int) (time.Time, time.Time) {
				turn := fmt.Sprintf("commit-%s-%d", id, n)
				h.waitTurn(t, turn, waitAtespace, nil)
				ch := turnWait(t, turn, "")
				event := time.Now()
				h.commitTurn(t, turn)
				return finish(t, ch, event, `"committed":true`)
			})
		})
		t.Run("resident wake on "+replica, func(t *testing.T) {
			wantFastWake(t, func(n int) (time.Time, time.Time) {
				turn := fmt.Sprintf("wake-%s-%d", id, n)
				h.waitTurn(t, turn, waitAtespace, resident)
				put(turn, "wakes/0001/request-0001")
				put(turn, "wakes/0001/manifest.json")
				ch := turnWait(t, turn, "&request=2")
				// The wake of a mesh message is no answer to request 2.
				put(turn, "wakes/0002/manifest.json")
				put(turn, "wakes/0003/request-0002")
				select {
				case got := <-ch:
					t.Fatalf("the wait ends without the answer: %s", got.rec.Body)
				case <-time.After(100 * time.Millisecond):
				}
				event := time.Now()
				put(turn, "wakes/0003/manifest.json")
				return finish(t, ch, event, "wakes/0003/manifest.json")
			})
		})
		t.Run("revoke on "+replica, func(t *testing.T) {
			wantFastWake(t, func(n int) (time.Time, time.Time) {
				turn := fmt.Sprintf("revoke-%s-%d", id, n)
				h.waitTurn(t, turn, waitAtespace, nil)
				ch := turnWait(t, turn, "")
				event := time.Now()
				if _, err := h.srv.store.RevokeGrant(t.Context(), turn); err != nil {
					t.Fatal(err)
				}
				return finish(t, ch, event, `"state":"revoked"`)
			})
		})
		t.Run("slot release on "+replica, func(t *testing.T) {
			wantFastWake(t, func(n int) (time.Time, time.Time) {
				holder, next := fmt.Sprintf("holder-%s-%d", id, n), fmt.Sprintf("next-%s-%d", id, n)
				if rec := h.do(t, http.MethodPost, "/internal/v1/review/admission/wait", "runner-tok", slotBody(holder), nil); !strings.Contains(rec.Body.String(), `"admitted":true`) {
					t.Fatalf("a free slot = %d %s", rec.Code, rec.Body)
				}
				ch := waiter.startWait(t, http.MethodPost, "/internal/v1/review/admission/wait?timeout=20s", slotBody(next))
				event := time.Now()
				if rec := h.do(t, http.MethodPost, "/internal/v1/review/admission/"+holder+"/release", "runner-tok", nil, nil); rec.Code != http.StatusOK {
					t.Fatalf("release = %d %s", rec.Code, rec.Body)
				}
				event, answer := finish(t, ch, event, `"admitted":true`)
				if rec := h.do(t, http.MethodPost, "/internal/v1/review/admission/"+next+"/release", "runner-tok", nil, nil); rec.Code != http.StatusOK {
					t.Fatalf("release = %d %s", rec.Code, rec.Body)
				}
				return event, answer
			})
		})
	}
}

// A resident actor waits for its next request in the grace window of its park.
func TestAnActorWaitEndsWithTheNextRequest(t *testing.T) {
	h := newHarness(t, ModeStandard, "", nil)
	resident := map[string]string{"TURN_AGENT_RESIDENT": "true"}
	stage := func(t *testing.T, turn, name string) {
		t.Helper()
		if rec := h.do(t, http.MethodPut, "/internal/v1/grants/"+turn+"/inputs/"+name, "runner-tok", []byte(name), nil); rec.Code != http.StatusCreated {
			t.Fatalf("put %s = %d %s", name, rec.Code, rec.Body)
		}
	}
	for replica, waiter := range map[string]*testHarness{"the same replica": h, "another replica": h.otherReplica(t)} {
		id := strings.ReplaceAll(replica, " ", "-")
		start := func(t *testing.T, turn string) <-chan waitResult {
			h.waitTurn(t, turn, waitAtespace, resident)
			h.waitTurn(t, "other-"+turn, waitAtespace, resident)
			token := h.actorToken(t, waitAtespace, turn+"-g1", "uid-"+turn)
			return waiter.startWaitAs(t, token, http.MethodGet, "/v1/requests/wait?after=1&timeout=20s", nil)
		}
		t.Run("a request on "+replica, func(t *testing.T) {
			wantFastWake(t, func(n int) (time.Time, time.Time) {
				turn := fmt.Sprintf("request-%s-%d", id, n)
				ch := start(t, turn)
				stage(t, "other-"+turn, "requests/0002/prompt.md")
				stage(t, turn, "requests/0002/base.bundle")
				select {
				case got := <-ch:
					t.Fatalf("the wait ends before the prompt: %s", got.rec.Body)
				case <-time.After(100 * time.Millisecond):
				}
				event := time.Now()
				stage(t, turn, "requests/0002/prompt.md")
				got := <-ch
				if got.rec.Code != http.StatusOK || !strings.Contains(got.rec.Body.String(), `"request":2`) {
					t.Fatalf("wait = %d %s", got.rec.Code, got.rec.Body)
				}
				return event, got.at
			})
		})
		t.Run("a revoke on "+replica, func(t *testing.T) {
			turn := "actor-revoke-" + id
			ch := start(t, turn)
			if _, err := h.srv.store.RevokeGrant(t.Context(), turn); err != nil {
				t.Fatal(err)
			}
			if got := <-ch; got.rec.Code != http.StatusForbidden {
				t.Fatalf("wait = %d %s, want 403", got.rec.Code, got.rec.Body)
			}
		})
	}
}

func TestAnActorWaitKeepsTheAccessRules(t *testing.T) {
	std, intsec := newHarness(t, ModeStandard, "", nil), newHarness(t, ModeIntsec, "", nil)
	std.waitTurn(t, "turn-1", waitAtespace, nil)
	intsec.waitTurn(t, "turn-secret", IntsecAtespace, nil)
	stdToken := func(h *testHarness) string { return h.actorToken(t, waitAtespace, "turn-1-g1", "uid-turn-1") }
	secretToken := func(h *testHarness) string {
		return h.actorToken(t, IntsecAtespace, "turn-secret-g1", "uid-turn-secret")
	}
	for _, tc := range []struct {
		name  string
		h     *testHarness
		token string
		query string
		want  int
	}{
		{"an actor", std, stdToken(std), "after=1&timeout=0s", http.StatusOK},
		{"an intsec actor", intsec, secretToken(intsec), "after=1&timeout=0s", http.StatusOK},
		{"no token", std, "", "after=1&timeout=0s", http.StatusUnauthorized},
		{"the token of a worker", std, "runner-tok", "after=1&timeout=0s", http.StatusUnauthorized},
		{"an actor with no grant", std, std.actorToken(t, waitAtespace, "turn-2-g1", "uid-turn-2"), "after=1&timeout=0s", http.StatusForbidden},
		{"an intsec actor on the standard server", std, secretToken(std), "after=1&timeout=0s", http.StatusForbidden},
		{"a standard actor on the intsec server", intsec, stdToken(intsec), "after=1&timeout=0s", http.StatusForbidden},
		{"no request number", std, stdToken(std), "timeout=0s", http.StatusBadRequest},
		{"request zero", std, stdToken(std), "after=0&timeout=0s", http.StatusBadRequest},
		{"a bad timeout", std, stdToken(std), "after=1&timeout=soon", http.StatusBadRequest},
	} {
		if rec := tc.h.do(t, http.MethodGet, "/v1/requests/wait?"+tc.query, tc.token, nil, nil); rec.Code != tc.want {
			t.Errorf("%s = %d %s, want %d", tc.name, rec.Code, rec.Body, tc.want)
		}
	}
}

// A notification can get lost. The wait then ends with its timeout, and that
// answer has the state of the moment.
func TestAWaitWithoutAnEventEndsWithItsTimeout(t *testing.T) {
	h := newHarness(t, ModeStandard, "", nil)
	h.waitTurn(t, "turn-1", waitAtespace, nil)
	const path = "/internal/v1/grants/turn-1/wait"

	if rec := h.do(t, http.MethodGet, path+"?timeout=0s", "runner-tok", nil, nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"committed":false`) {
		t.Fatalf("wait = %d %s", rec.Code, rec.Body)
	}
	ch := h.startWait(t, http.MethodGet, path+"?timeout=1s", nil)
	if _, err := h.roleDB.Exec(`UPDATE factory_v2.turn_grant SET state = 'committed' WHERE turn_id = 'turn-1'`); err != nil {
		t.Fatal(err)
	}
	if got := <-ch; !strings.Contains(got.rec.Body.String(), `"state":"committed"`) {
		t.Fatalf("wait = %d %s", got.rec.Code, got.rec.Body)
	}

	const slot = "/internal/v1/review/admission/wait?timeout=1s"
	if rec := h.do(t, http.MethodPost, slot, "runner-tok", slotBody("holder"), nil); !strings.Contains(rec.Body.String(), `"admitted":true`) {
		t.Fatalf("a free slot = %d %s", rec.Code, rec.Body)
	}
	ch = h.startWait(t, http.MethodPost, slot, slotBody("next"))
	// The holder died, and nobody releases its slot.
	if _, err := h.roleDB.Exec(`UPDATE factory_v2.review_admission SET lease_expires_at = now() WHERE admission_id = 'holder'`); err != nil {
		t.Fatal(err)
	}
	if got := <-ch; !strings.Contains(got.rec.Body.String(), `"admitted":true`) {
		t.Fatalf("wait = %d %s", got.rec.Code, got.rec.Body)
	}
}

func TestWaitsEndWhenTheServerStops(t *testing.T) {
	h := newHarness(t, ModeStandard, "", nil)
	h.waitTurn(t, "turn-1", waitAtespace, nil)
	ch := h.startWait(t, http.MethodGet, "/internal/v1/grants/turn-1/wait?timeout=20s", nil)
	stopped := time.Now()
	h.srv.StopWaits()
	if got := <-ch; got.rec.Code != http.StatusOK || got.at.Sub(stopped) > 5*time.Second {
		t.Fatalf("wait = %d after %s", got.rec.Code, got.at.Sub(stopped))
	}
}

func TestWaitsKeepTheAccessRules(t *testing.T) {
	std, intsec := newHarness(t, ModeStandard, "", nil), newHarness(t, ModeIntsec, "", nil)
	std.waitTurn(t, "turn-1", waitAtespace, nil)
	std.commitTurn(t, "turn-1")
	intsec.waitTurn(t, "turn-secret", IntsecAtespace, nil)
	intsec.commitTurn(t, "turn-secret")

	const slot = "/internal/v1/review/admission/wait"
	turn := func(id, query string) string { return "/internal/v1/grants/" + id + "/wait" + query }
	for _, tc := range []struct {
		name         string
		h            *testHarness
		method, path string
		token        string
		want         int
	}{
		{"a turn", std, http.MethodGet, turn("turn-1", ""), "runner-tok", http.StatusOK},
		{"a turn without a token", std, http.MethodGet, turn("turn-1", ""), "", http.StatusUnauthorized},
		{"a turn for another caller", std, http.MethodGet, turn("turn-1", ""), "unknown-tok", http.StatusForbidden},
		{"a turn for a stream reader", std, http.MethodGet, turn("turn-1", ""), "bridge-tok", http.StatusForbidden},
		{"an unknown turn", std, http.MethodGet, turn("turn-2", ""), "runner-tok", http.StatusNotFound},
		{"a bad timeout", std, http.MethodGet, turn("turn-1", "?timeout=-1s"), "runner-tok", http.StatusBadRequest},
		{"a bad request number", std, http.MethodGet, turn("turn-1", "?request=x"), "runner-tok", http.StatusBadRequest},
		{"a slot without a token", std, http.MethodPost, slot, "", http.StatusUnauthorized},
		{"a slot for another caller", std, http.MethodPost, slot, "unknown-tok", http.StatusForbidden},
		{"a slot without its fields", std, http.MethodPost, slot, "runner-tok", http.StatusBadRequest},
		{"an intsec turn", intsec, http.MethodGet, turn("turn-secret", ""), "runner-tok", http.StatusOK},
		{"no slots in intsec mode", intsec, http.MethodPost, slot, "runner-tok", http.StatusNotFound},
	} {
		if rec := tc.h.do(t, tc.method, tc.path, tc.token, []byte(`{}`), nil); rec.Code != tc.want {
			t.Errorf("%s = %d %s, want %d", tc.name, rec.Code, rec.Body, tc.want)
		}
	}

	// The two modes share one database. Neither shows a turn of the other one, not
	// even with a login that can read it.
	for _, tc := range []struct {
		from, to *testHarness
		turn     string
	}{{std, intsec, "turn-1"}, {intsec, std, "turn-secret"}} {
		wrong := &Server{mode: tc.to.srv.mode, store: tc.from.srv.store, logger: slog.Default()}
		req := httptest.NewRequest(http.MethodGet, turn(tc.turn, "?timeout=0s"), nil)
		req.SetPathValue("turn_id", tc.turn)
		rec := httptest.NewRecorder()
		wrong.handleWaitGrant(rec, req)
		if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "manifest") {
			t.Errorf("the wait for %s of the other mode = %d %s", tc.turn, rec.Code, rec.Body)
		}
	}
}

// The real worker activities against the real server, with no poll interval.
func TestWorkerActivitiesWakeOnTheirEvent(t *testing.T) {
	h := newHarness(t, ModeStandard, "", nil)
	srv := httptest.NewServer(h.srv)
	defer srv.Close()
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("runner-tok"), 0o600); err != nil {
		t.Fatal(err)
	}
	acts := &activities.RunnerActivities{ArtifactsURL: srv.URL, ArtifactsTokenFile: token, HTTPClient: srv.Client()}

	type result struct {
		at  time.Time
		ok  bool
		err error
	}
	run := func(wait func() (bool, error)) <-chan result {
		ch := make(chan result, 1)
		go func() {
			ok, err := wait()
			ch <- result{time.Now(), ok, err}
		}()
		select {
		case got := <-ch:
			t.Fatalf("the activity does not wait: %+v", got)
		case <-time.After(200 * time.Millisecond):
		}
		return ch
	}
	t.Run("AwaitTurnCommit", func(t *testing.T) {
		wantFastWake(t, func(n int) (time.Time, time.Time) {
			turn := fmt.Sprintf("turn-%d", n)
			h.waitTurn(t, turn, waitAtespace, nil)
			ch := run(func() (bool, error) {
				res, err := acts.AwaitTurnCommit(t.Context(), activities.AwaitTurnCommitInput{TurnID: turn})
				return res.Committed && res.ManifestSHA256 == strings.Repeat("b", 64), err
			})
			event := time.Now()
			h.commitTurn(t, turn)
			got := <-ch
			if !got.ok || got.err != nil {
				t.Fatalf("AwaitTurnCommit = %+v", got)
			}
			return event, got.at
		})
	})
	t.Run("AcquireReviewSlot", func(t *testing.T) {
		in := activities.AcquireReviewSlotInput{PoolKey: "pool", RepoKey: "o/r", PRNumber: 1, HeadSHA: "h", MaxConcurrency: 1, WorkflowID: "w"}
		in.AdmissionID = "adm-0"
		if res, err := acts.AcquireReviewSlot(t.Context(), in); err != nil || !res.Admitted {
			t.Fatalf("a free slot = %+v, %v", res, err)
		}
		wantFastWake(t, func(n int) (time.Time, time.Time) {
			in.AdmissionID = fmt.Sprintf("adm-%d", n+1)
			ch := run(func() (bool, error) {
				res, err := acts.AcquireReviewSlot(t.Context(), in)
				return res.Admitted, err
			})
			event := time.Now()
			if err := acts.ReleaseReviewSlot(t.Context(), activities.ReleaseReviewSlotInput{AdmissionID: fmt.Sprintf("adm-%d", n)}); err != nil {
				t.Fatal(err)
			}
			got := <-ch
			if !got.ok || got.err != nil {
				t.Fatalf("AcquireReviewSlot = %+v", got)
			}
			return event, got.at
		})
	})
}
