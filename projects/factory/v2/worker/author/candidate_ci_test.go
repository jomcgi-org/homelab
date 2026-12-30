package author

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.temporal.io/sdk/temporal"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/payloadguard"
)

// ciWorld is author-apply with a fake of factory-ci-attester.
type ciWorld struct {
	acts  *AuthorApplyActivities
	calls int
	// answer writes the answer of call n.
	answer func(w http.ResponseWriter, r *http.Request, n int)
}

func newCIWorld(t *testing.T, answer func(w http.ResponseWriter, r *http.Request, n int)) *ciWorld {
	t.Helper()
	w := &ciWorld{answer: answer}
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		w.calls++
		w.answer(rw, r, w.calls)
	}))
	t.Cleanup(srv.Close)
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("the-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	art := newMemArtifacts()
	art.blobs["a1/patch.bundle"] = []byte("the bundle")
	w.acts = &AuthorApplyActivities{
		Artifacts: art, ciWait: time.Millisecond,
		CandidateCI: &HTTPCandidateCI{BaseURL: srv.URL, TokenFile: token},
	}
	return w
}

func (w *ciWorld) run() (RunCandidateCIResult, error) {
	return w.acts.RunCandidateCI(context.Background(), RunCandidateCIInput{
		AuthorTurnID: "a1", Repository: "o/r", BaseSHA: "base", HeadSHA: "head", TreeSHA: "tree",
	})
}

// frames answers as the attester does (projects/factory/v2/ci-attester/attester).
func frames(lines ...string) func(http.ResponseWriter, *http.Request, int) {
	return func(w http.ResponseWriter, r *http.Request, _ int) {
		_, _ = io.Copy(io.Discard, r.Body)
		_, _ = io.WriteString(w, strings.Join(lines, "\n"))
	}
}

func outFrame(text string) string {
	return fmt.Sprintf(`{"type":"out","b64":%q}`, base64.StdEncoding.EncodeToString([]byte(text)))
}

func TestCandidateCIPasses(t *testing.T) {
	w := newCIWorld(t, func(w http.ResponseWriter, r *http.Request, n int) {
		if r.Method != http.MethodPost || r.URL.Path != "/internal/v1/attest" || r.Header.Get("Authorization") != "Bearer the-token" {
			t.Errorf("%s %s with %q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
		}
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Fatal(err)
		}
		var meta map[string]string
		if err := json.Unmarshal([]byte(r.FormValue("meta")), &meta); err != nil || len(meta) != 4 ||
			meta["repository"] != "o/r" || meta["merge_base"] != "base" || meta["head_sha"] != "head" || meta["tree_sha"] != "tree" {
			t.Errorf("meta = %v, %v", meta, err)
		}
		file, _, err := r.FormFile("bundle")
		if err != nil {
			t.Fatal(err)
		}
		if raw, _ := io.ReadAll(file); string(raw) != "the bundle" || len(r.MultipartForm.Value) != 1 || len(r.MultipartForm.File) != 1 {
			t.Errorf("the attester got %q in %+v", raw, r.MultipartForm)
		}
		frames(`{"type":"status","message":"fork"}`, outFrame("ERROR: not an end\n"), `{"type":"ping"}`, `{"type":"result","code":0,"attestation":{"attestation_id":"cci-1"}}`)(w, r, n)
	})
	if got, err := w.run(); err != nil || got.Outcome != CandidateCIPassed || got.AttestationID != "cci-1" || len(got.Notes) != 0 {
		t.Fatalf("%+v, %v", got, err)
	}
	// The record of an earlier run of this commit has no exit code.
	w.answer = frames(`{"type":"result","attestation":{"attestation_id":"cci-1"}}`)
	if got, err := w.run(); err != nil || got.Outcome != CandidateCIPassed {
		t.Fatalf("%+v, %v", got, err)
	}
}

func TestCandidateCIFailureNamesTheCause(t *testing.T) {
	var log strings.Builder
	log.WriteString("\x1b[32mINFO: \x1b[0mAnalyzed 900 targets\n//a:ok (cached) PASSED in 1s\n")
	log.WriteString("==================== Test output for //pkg:x_test:\n")
	for i := range 500 {
		fmt.Fprintf(&log, "early line %d\n", i)
	}
	log.WriteString("--- FAIL: TestX (0.00s)\n    x_test.go:12: got \"1\" & <2>\n================================================================================\n")
	log.WriteString("\x1b[31m\x1b[1mERROR: \x1b[0mprojects/a/BUILD:3:1: no such target\n")
	log.WriteString("//pkg:x_test                     \x1b[0m\x1b[31mFAILED\x1b[0m in 0.4s\n//pkg:slow_test  TIMEOUT in 60s\n")
	for i := range 2000 {
		fmt.Fprintf(&log, "a gate that passes %d\n", i)
	}
	lines := []string{}
	for text := log.String(); text != ""; { // a frame ends at any byte
		n := min(len(text), 1000)
		lines, text = append(lines, outFrame(text[:n])), text[n:]
	}
	w := newCIWorld(t, frames(append(lines, `{"type":"result","code":3,"error":"pr-checks failed with exit code 3"}`)...))
	got, err := w.run()
	if err != nil || got.Outcome != CandidateCIFailed || got.AttestationID != "" || w.calls != 1 {
		t.Fatalf("%+v, %v after %d calls", got, err, w.calls)
	}
	notes := strings.Join(got.Notes, "\n")
	for _, want := range []string{
		"exit code 3", "ERROR: projects/a/BUILD:3:1: no such target", "FAILED in 0.4s", "//pkg:slow_test  TIMEOUT", "End of the log of //pkg:x_test",
		"--- FAIL: TestX", "x_test.go:12: got \"1\" & <2>",
	} {
		if !strings.Contains(notes, want) {
			t.Errorf("the notes do not have %q:\n%s", want, notes)
		}
	}
	for _, no := range []string{"\x1b", "[31m", "early line 1\n", "PASSED"} {
		if strings.Contains(notes, no) {
			t.Errorf("the notes have %q", no)
		}
	}

	// The notes and the feedback of a round are one payload.
	hostile := strings.Repeat("ERROR: <\"&>\\\t\x01 日本\n", 5000)
	w.answer = frames(outFrame("==================== Test output for //a:b (shard 1 of 2):\n"+hostile+"================================================================================\n"+hostile), `{"type":"result","code":1,"error":"no"}`)
	if got, err = w.run(); err != nil || got.Outcome != CandidateCIFailed {
		t.Fatalf("%+v, %v", got, err)
	}
	if raw, _ := json.Marshal(got.Notes); len(raw) > maxCINotesBytes {
		t.Errorf("the notes have %d bytes, want at most %d", len(raw), maxCINotesBytes)
	}
	stage := StageAuthorInputsInput{TurnID: "a2", BlockingFindingNotes: got.Notes, FeedbackSummary: boundFeedback(hostile)}
	if err := payloadguard.ValidateValues(nil, stage); err != nil {
		t.Error(err)
	}

	// Output without a known pattern gives its end.
	w.answer = frames(outFrame("one\ntwo"), `{"type":"result","code":1,"error":"no"}`)
	if got, _ := w.run(); !strings.Contains(strings.Join(got.Notes, "\n"), "one\ntwo") {
		t.Errorf("notes = %q", got.Notes)
	}
}

func TestCandidateCIWithoutAResult(t *testing.T) {
	status := func(code int, body string) func(http.ResponseWriter, *http.Request, int) {
		return func(w http.ResponseWriter, _ *http.Request, _ int) {
			w.WriteHeader(code)
			_, _ = io.WriteString(w, body)
		}
	}
	for name, tc := range map[string]struct {
		answer  func(http.ResponseWriter, *http.Request, int)
		outcome string
		kind    string // of the error
		again   bool   // Temporal tries again
		calls   int
	}{
		"a change of the profile": {answer: status(422, `{"factory_error":"profile_changed","detail":"x"}`), outcome: CandidateCISkipped, calls: 1},
		"another refused commit":  {answer: status(422, `{"factory_error":"commit_mismatch"}`), outcome: CandidateCISkipped, calls: 1},
		"another run":             {answer: status(429, `{"factory_error":"busy"}`), kind: "AttesterBusy", again: true, calls: 1},
		"a caller without access": {answer: status(401, ""), kind: "AttesterRefused", calls: 1},
		"a bad request":           {answer: status(400, `{"factory_error":"invalid_request"}`), kind: "AttesterRefused", calls: 1},
		"a redirect": {answer: func(w http.ResponseWriter, r *http.Request, _ int) {
			http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
		}, kind: "AttesterRefused", calls: 1},
		"an outage":                {answer: status(503, `{"factory_error":"verify_unavailable"}`), kind: "AttesterUnavailable", calls: maxCIOutages},
		"a run that did not end":   {answer: frames(outFrame("x"), `{"type":"result","error":"the run did not finish"}`), kind: "AttesterUnavailable", calls: maxCIOutages},
		"an answer without an end": {answer: frames(outFrame("x")), kind: "AttesterUnavailable", calls: maxCIOutages},
		"a pass without a record":  {answer: frames(`{"type":"result","code":0}`), kind: "AttesterUnavailable", calls: maxCIOutages},
		"a restart": {answer: func(w http.ResponseWriter, r *http.Request, n int) {
			if n == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			frames(`{"type":"result","code":0,"attestation":{"attestation_id":"cci-1"}}`)(w, r, n)
		}, outcome: CandidateCIPassed, calls: 2},
	} {
		t.Run(name, func(t *testing.T) {
			w := newCIWorld(t, tc.answer)
			got, err := w.run()
			if got.Outcome != tc.outcome || w.calls != tc.calls || (err != nil) != (tc.kind != "") {
				t.Fatalf("%+v, %v after %d calls", got, err, w.calls)
			}
			var app *temporal.ApplicationError
			if tc.kind != "" && (!errors.As(err, &app) || app.Type() != tc.kind || app.NonRetryable() == tc.again) {
				t.Errorf("error = %v, want %s", err, tc.kind)
			}
			if name == "a change of the profile" && !strings.Contains(got.Reason, "profile_changed") {
				t.Errorf("reason = %q", got.Reason)
			}
		})
	}
}

func TestCandidateCIOffOrSilent(t *testing.T) {
	got, err := (&AuthorApplyActivities{}).RunCandidateCI(context.Background(), RunCandidateCIInput{})
	if err != nil || got.Outcome != CandidateCISkipped {
		t.Errorf("without an attester: %+v, %v", got, err)
	}

	w := newCIWorld(t, func(w http.ResponseWriter, r *http.Request, _ int) {
		_, _ = io.Copy(io.Discard, r.Body) // only then the server sees the end of the connection
		_, _ = io.WriteString(w, `{"type":"ping"}`+"\n")
		_ = http.NewResponseController(w).Flush()
		<-r.Context().Done()
	})
	w.acts.CandidateCI.(*HTTPCandidateCI).frameAfter = 50 * time.Millisecond
	if _, err := w.run(); err == nil || !strings.Contains(err.Error(), "silent") {
		t.Errorf("an attester that stops in its answer gives %v", err)
	}
}
