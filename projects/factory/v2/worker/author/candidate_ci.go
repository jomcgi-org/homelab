// invariant: FACT-10

package author

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/temporal"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
)

// The outcomes of RunCandidateCI.
const (
	CandidateCIPassed  = "passed"
	CandidateCIFailed  = "failed"
	CandidateCISkipped = "skipped"
)

const (
	// maxCIOutages is how often one attempt asks an attester that gives no result.
	// The waits between them take about two minutes, which is longer than a
	// restart of its pod.
	maxCIOutages  = 4
	ciOutageWait  = 20 * time.Second
	ciBusyWait    = time.Minute
	ciHeartbeat   = 20 * time.Second
	ciAnswerAfter = 6 * time.Minute // the upload, and the read of main from GitHub
	ciFrameAfter  = 2 * time.Minute // the attester sends a ping each 15 seconds
)

// errAttesterBusy says that the attester runs another commit.
var errAttesterBusy = errors.New("factory-ci-attester runs another commit")

// CandidateCICommit is the commit that the attester runs.
type CandidateCICommit struct {
	Repository string `json:"repository"`
	MergeBase  string `json:"merge_base"`
	HeadSHA    string `json:"head_sha"`
	TreeSHA    string `json:"tree_sha"`
}

// CandidateCIRunner runs the full pr-checks profile for a commit that is not on
// GitHub. An error says that there is no result.
type CandidateCIRunner interface {
	Attest(ctx context.Context, commit CandidateCICommit, bundle []byte) (RunCandidateCIResult, error)
}

// RunCandidateCI runs pr-checks for the verified patch of an author turn, before
// a reviewer reads it (RFC 5). A pass is a candidate_ci_v1 record in
// factory-artifacts, and the attester writes it. This result only selects the next
// step of the run: it is no gate, and pr-checks on GitHub still decides.
func (a *AuthorApplyActivities) RunCandidateCI(ctx context.Context, in RunCandidateCIInput) (RunCandidateCIResult, error) {
	if a.CandidateCI == nil {
		return RunCandidateCIResult{Outcome: CandidateCISkipped, Reason: "the CI before the push is off"}, nil
	}
	if a.Artifacts == nil {
		return RunCandidateCIResult{}, errors.New("author-apply: artifacts store not configured")
	}
	patch, _, err := a.Artifacts.GetBlob(ctx, in.AuthorTurnID, "patch.bundle")
	if err != nil {
		return RunCandidateCIResult{}, fmt.Errorf("fetch author patch.bundle: %w", err)
	}
	defer heartbeats(ctx)()

	commit := CandidateCICommit{Repository: in.Repository, MergeBase: in.BaseSHA, HeadSHA: in.HeadSHA, TreeSHA: in.TreeSHA}
	for outage := 1; ; outage++ {
		res, err := a.CandidateCI.Attest(ctx, commit, patch)
		var final *temporal.ApplicationError
		switch {
		case err == nil:
			return res, nil
		case errors.Is(err, errAttesterBusy):
			// Temporal starts the next attempt, so a wait for the only run holds
			// no worker.
			return RunCandidateCIResult{}, temporal.NewApplicationErrorWithOptions(err.Error(), "AttesterBusy",
				temporal.ApplicationErrorOptions{NextRetryDelay: ciBusyWait})
		case ctx.Err() != nil, errors.As(err, &final):
			return RunCandidateCIResult{}, err
		case outage == maxCIOutages:
			return RunCandidateCIResult{}, refuse("AttesterUnavailable", "the CI before the push gave no result in %d tries: %v", outage, err)
		}
		select {
		case <-ctx.Done():
			return RunCandidateCIResult{}, ctx.Err()
		case <-time.After(cmp.Or(a.ciWait, ciOutageWait) << (outage - 1)):
		}
	}
}

// heartbeats tells Temporal that the activity runs, until the returned function is
// called. Each one also brings a cancellation, so a stop ends the run in the
// attester.
func heartbeats(ctx context.Context) func() {
	if !activity.IsActivity(ctx) {
		return func() {}
	}
	stop := make(chan struct{})
	go func() {
		ticker := time.NewTicker(ciHeartbeat)
		defer ticker.Stop()
		for {
			activity.RecordHeartbeat(ctx)
			select {
			case <-stop:
				return
			case <-ticker.C:
			}
		}
	}()
	return func() { close(stop) }
}

// HTTPCandidateCI calls POST /internal/v1/attest of factory-ci-attester
// (projects/factory/v2/ci-attester).
type HTTPCandidateCI struct {
	BaseURL   string
	TokenFile string
	// answerAfter and frameAfter limit the silence before and after the headers.
	answerAfter, frameAfter time.Duration
}

// ciClient follows no redirect, so the token goes to no other host. It sends the
// bundle after the attester asks for it: a busy attester answers without a read,
// and a connection that closes during the upload would look like an outage.
var ciClient = &http.Client{
	Transport:     &http.Transport{ExpectContinueTimeout: 30 * time.Second},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// ciFrame is one line of the answer.
type ciFrame struct {
	Type        string `json:"type"`
	Data        []byte `json:"b64"`
	Code        *int   `json:"code"`
	Error       string `json:"error"`
	Attestation *struct {
		AttestationID string `json:"attestation_id"`
	} `json:"attestation"`
}

// Attest implements CandidateCIRunner.
func (c *HTTPCandidateCI) Attest(ctx context.Context, commit CandidateCICommit, bundle []byte) (RunCandidateCIResult, error) {
	var none RunCandidateCIResult
	token, err := os.ReadFile(c.TokenFile)
	if err != nil {
		return none, fmt.Errorf("read the token for factory-ci-attester: %w", err)
	}
	meta, err := json.Marshal(commit)
	if err != nil {
		return none, err
	}
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	part, err := form.CreateFormField("meta")
	if err == nil {
		_, err = part.Write(meta)
	}
	if err == nil {
		part, err = form.CreateFormFile("bundle", "patch.bundle")
	}
	if err == nil {
		_, err = part.Write(bundle)
	}
	if err = errors.Join(err, form.Close()); err != nil {
		return none, err
	}

	// The attester has a limit for the whole run. This ends the call when the
	// attester is gone and the connection does not say so.
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	silent := time.AfterFunc(cmp.Or(c.answerAfter, ciAnswerAfter), func() { cancel(errors.New("factory-ci-attester is silent")) })
	defer silent.Stop()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.BaseURL, "/")+"/internal/v1/attest", &body)
	if err != nil {
		return none, err
	}
	req.Header.Set("Expect", "100-continue")
	req.Header.Set("Content-Type", form.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	resp, err := ciClient.Do(req)
	if err != nil {
		return none, cmp.Or(context.Cause(ctx), err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ciRefusal(resp)
	}

	var out ciOutput
	frames := json.NewDecoder(resp.Body)
	for {
		silent.Reset(cmp.Or(c.frameAfter, ciFrameAfter))
		var f ciFrame
		if err := frames.Decode(&f); err != nil {
			return none, fmt.Errorf("the answer of factory-ci-attester has no result: %w", cmp.Or(context.Cause(ctx), err))
		}
		switch {
		case f.Type == "out" || f.Type == "err":
			out.write(f.Type, f.Data)
		case f.Type != "result":
		case f.Attestation != nil && f.Attestation.AttestationID != "" && f.Error == "":
			return RunCandidateCIResult{Outcome: CandidateCIPassed, AttestationID: f.Attestation.AttestationID}, nil
		case f.Code != nil && *f.Code != 0:
			return RunCandidateCIResult{
				Outcome: CandidateCIFailed,
				Reason:  fmt.Sprintf("pr-checks failed with exit code %d", *f.Code),
				Notes:   out.notes(*f.Code),
			}, nil
		default:
			return none, fmt.Errorf("factory-ci-attester has no result: %s", review.BoundNote(f.Error, maxCIReasonBytes))
		}
	}
}

// ciRefusal reads an answer that is not a run.
func ciRefusal(resp *http.Response) (RunCandidateCIResult, error) {
	var body struct {
		Code   string `json:"factory_error"`
		Detail string `json:"detail"`
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
	_ = json.Unmarshal(raw, &body)
	why := review.BoundNote(fmt.Sprintf("factory-ci-attester returned HTTP %d %s: %s", resp.StatusCode, body.Code, body.Detail), maxCIReasonBytes)
	switch code := resp.StatusCode; {
	case code == http.StatusUnprocessableEntity:
		// The attester does not run such a commit, for example one that changes
		// the pr-checks profile itself. Only pr-checks on GitHub can check it.
		return RunCandidateCIResult{Outcome: CandidateCISkipped, Reason: why}, nil
	case code == http.StatusTooManyRequests:
		return RunCandidateCIResult{}, errAttesterBusy
	case code == http.StatusRequestTimeout, code >= 500:
		return RunCandidateCIResult{}, errors.New(why)
	}
	return RunCandidateCIResult{}, refuse("AttesterRefused", "%s", why)
}

const (
	maxCIReasonBytes = 500
	// maxCINotesBytes bounds the notes in the JSON of a payload, as
	// review.BlockingNotes does: the feedback of a round can have 8 KiB more.
	maxCINotesBytes = 6 << 10
	maxCILineBytes  = 400
	maxCIErrorBytes = 2 << 10
	maxCITestBytes  = 1_500
	maxCITests      = 2
	maxCITailBytes  = 1_000
)

var (
	ansiRE = regexp.MustCompile("\x1b\\[[0-9;?]*[ -/]*[@-~]")
	// ciErrorRE finds the lines that name a failure: of Bazel, of its test summary,
	// of go test and pytest, and of the scripts of pr-checks.
	ciErrorRE = regexp.MustCompile(`^(?:ERROR|FAILED|FAIL|Error|error)\b|^::error|^\s*--- FAIL|^//\S+\s+(?:\(cached\)\s+)?(?:FAILED|TIMEOUT|NO STATUS)\b|:\d+(?::\d+)?: error:`)
	// ciTestRE is the line that Bazel writes before the log of a failed test.
	ciTestRE = regexp.MustCompile(`^=+ Test output for (.+?):?$`)
	ciRuleRE = regexp.MustCompile(`^={20,}$`)
)

// lineTail keeps the last lines of a text, up to max bytes.
type lineTail struct {
	lines []string
	size  int
	max   int
}

func (t *lineTail) add(line string) {
	t.lines, t.size = append(t.lines, line), t.size+len(line)+1
	for t.size > t.max && len(t.lines) > 1 {
		t.size -= len(t.lines[0]) + 1
		t.lines = t.lines[1:]
	}
}

func (t *lineTail) String() string { return strings.TrimSpace(strings.Join(t.lines, "\n")) }

// ciOutput keeps the parts of the output of pr-checks that an author can use. The
// end alone is not enough: the other gates write after a failed test.
type ciOutput struct {
	partial map[string]string // the open line of each stream
	errors  []string
	seen    map[string]bool
	size    int
	tests   []ciTest
	inTest  bool
	tail    lineTail
}

type ciTest struct {
	name string
	log  lineTail
}

func (o *ciOutput) write(stream string, data []byte) {
	if o.partial == nil {
		o.partial, o.seen, o.tail.max = map[string]string{}, map[string]bool{}, maxCITailBytes
	}
	text := o.partial[stream] + string(data)
	for {
		line, rest, ok := strings.Cut(text, "\n")
		if !ok {
			break
		}
		o.line(line)
		text = rest
	}
	// A progress bar can write for a long time without a new line.
	o.partial[stream] = text[max(0, len(text)-4<<10):]
}

func (o *ciOutput) line(line string) {
	line = strings.TrimRight(ansiRE.ReplaceAllString(line, ""), " \t\r")
	line = line[strings.LastIndex(line, "\r")+1:]
	if line == "" {
		return
	}
	line = strings.ToValidUTF8(line[:min(len(line), maxCILineBytes)], "")
	if m := ciTestRE.FindStringSubmatch(line); m != nil {
		o.inTest = len(o.tests) < maxCITests
		if o.inTest {
			o.tests = append(o.tests, ciTest{name: m[1], log: lineTail{max: maxCITestBytes}})
		}
		return
	}
	if o.inTest {
		if ciRuleRE.MatchString(line) {
			o.inTest = false
		} else {
			o.tests[len(o.tests)-1].log.add(line)
		}
		return
	}
	if ciErrorRE.MatchString(line) && !o.seen[line] && o.size+len(line) <= maxCIErrorBytes {
		o.seen[line] = true
		o.errors, o.size = append(o.errors, line), o.size+len(line)
	}
	o.tail.add(line)
}

// notes are for the next author turn. All of their sizes in JSON are at most
// maxCINotesBytes.
func (o *ciOutput) notes(code int) []string {
	for stream, text := range o.partial {
		if text != "" {
			o.line(text)
			o.partial[stream] = ""
		}
	}
	out := []string{fmt.Sprintf("The full pr-checks failed for your commit with exit code %d, before the push and before a review. Fix the cause. If your change did not cause it, keep your commits as they are and say so.", code)}
	left := maxCINotesBytes - len(out[0]) - 100
	add := func(title, text string) {
		if text == "" {
			return
		}
		note := review.BoundNote(title+":\n"+text, left)
		if note == "" {
			return
		}
		raw, _ := json.Marshal(note)
		out, left = append(out, note), left-len(raw)
	}
	add("Lines that name a failure", strings.Join(o.errors, "\n"))
	for _, t := range o.tests {
		add("End of the log of "+t.name, t.log.String())
	}
	if len(o.tests) == 0 {
		add("End of the output", o.tail.String())
	}
	return out
}
