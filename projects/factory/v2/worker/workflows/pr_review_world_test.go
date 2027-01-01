package workflows_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	commonpb "go.temporal.io/api/common/v1"
	"go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/workflows"
)

const (
	worldOwner, worldRepo, worldPRNumber = "jomcgi-org", "homelab", 4000

	// A person who may approve, and whose comments are input of the review.
	worldPerson = "jomcgi"

	// worldTries is the number of turns without a report that the factory pays
	// for in a row (maxReviewTries), and worldRest is the shortest wait before
	// the next one. A run that waits longer than worldRetry rests: it has
	// nothing to do before the next signal.
	worldTries = 3
	worldRest  = 30 * time.Minute
	worldRetry = 15 * time.Minute

	// The reconcile pass runs every worldTick. After worldCatchUp quiet passes
	// the check must be right.
	worldTick    = 10 * time.Minute
	worldCatchUp = 36

	// worldMaxReviewStarts is more activities than a trace needs.
	worldMaxReviewStarts = 1500

	// The verifier finds a violation in a run of this model.
	worldBadModel = "work_item_writer_bad.cfg"

	// worldTurnTime is how long the model works, and worldAnswer is the longest
	// time that the run needs to act on a signal.
	worldTurnTime = 4 * time.Minute
	worldAnswer   = time.Minute

	// worldProbe is the time between two probes of the broker
	// (relay.DefaultQuotaProbeInterval).
	worldProbe = 30 * time.Minute
)

// worldTurn is one turn of the reviewer's model. Its result is "clean",
// "proved", "defects" or "model" when it gives a report. "forgets" is a report
// that says nothing about the open findings of the last head. A turn without a
// complete report opens no file ("partial"), no file without a diff ("skips"),
// or writes no JSON ("broken"). Or its model ends with an error ("exits"), its
// actor is gone ("fails"), or it takes too long ("hangs"). Or the provider is out
// of quota ("shed"), and that is no turn without a report.
type worldTurn struct {
	goal    bool     // a private goal turn on its own grant
	head    string   // the PR's head at the start of the turn
	targets []string // the files that the assignment names
	input   string   // what the prompt says about the head, the body and the comments
	result  string
	blind   bool // a changed file was not in the workspace
	failed  bool // the run knows that the turn gave no report
	stored  bool // factory-artifacts has the review
	codex   bool // Codex reviews, and it needs no Claude quota
}

func (t *worldTurn) reviewed() bool {
	return slices.Contains([]string{"clean", "proved", "defects", "model", "forgets"}, t.result)
}

func (t *worldTurn) exits() bool { return t.result == "exits" || t.result == "shed" }

func (t *worldTurn) clean() bool { return t.result == "clean" || t.result == "proved" }

// worldFile is one file that the PR changes. GitHub shows no diff of a binary
// file, and none of some text files of a large PR.
type worldFile struct {
	path   string
	data   []byte
	noDiff bool
}

// worldRead is what the present attempt of an activity read.
type worldRead struct {
	head                   string
	label, approved, green bool
	turn                   *worldTurn // the code review
	goal                   *worldTurn // the verdicts of the private turn
}

// reviewWorld is what pr_review.tla models outside a run: one PR on GitHub, its
// webhooks, the reconcile pass, factory-artifacts and the model verifier. The
// real review-apply activities run against it with their real HTTP clients.
type reviewWorld struct {
	*world
	mux  *http.ServeMux
	blob map[string][]byte

	// GitHub. The review of a head needs the approval of a person when a label
	// holds the PR, or when the head weakens an invariant.
	state    string // "open", "draft" or "closed"
	head     string
	heads    int
	body     int
	comments []review.Comment
	remarks  int // the comments of a person
	label    bool
	approved string            // the head that a person approved
	weak     map[string]string // the invariant file that a head weakens
	green    map[string]bool   // the heads that passed CI
	quick    bool              // CI passes each head at once
	records  bool              // the CI attester runs some heads before their push
	attested map[string]bool   // the heads that have a candidate_ci_v1 record
	unfound  bool              // the last read of the PR did not get a record
	checks   []review.CheckRun
	group    string // the commit of the PR's merge group
	groups   int
	prunes   bool          // the commit of an ended group is gone
	slow     time.Duration // until GitHub shows the commit of a new group
	shown    time.Time     // when GitHub shows the commit of the present group
	missed   bool          // the present group waits for the next reconcile pass
	files    []worldFile
	updated  time.Time

	// The webhooks on the way. how is what happens to the next ones: they
	// arrive at once (""), "late" or never ("lost").
	wire    []workflows.PRHeadSignal
	how     string
	hooks   int
	unheard bool      // a webhook got lost after the run's last read
	heard   time.Time // when the run got its last signal

	// The branch of a factory PR names HOME-4000. The tracker has no
	// webhook. An edit can change a goal while the run waits or works.
	factoryPR bool
	issue     *review.GoalIssue
	goalModel func(turn int) string
	goals     int
	lines     []review.LineComment
	public    []string // all writes, including comments that a later write replaces

	// factory-artifacts: the stored reviews by their basis.
	saved map[string][]byte

	// The model verifier refuses each run.
	refusing bool

	// factory-broker has a quota warning since the reading at warnedAt, or since
	// its last probe. The provider has quota again at lifts, and the broker hears
	// of it at the next probe.
	warned          bool
	warnedAt, lifts time.Time
	// spare says that Codex has quota for a review that Claude cannot do.
	spare bool
	seeds []string // the actor templates of the turns

	// The model. truth has the first accepted review of each input, and tried
	// has the end of each turn that gave no report. The end of a run forgets
	// tried, and each review that is not stored.
	model  func(turn int) string
	models int
	takes  time.Duration
	turn   string // of the run: "busy" with other activities, or the model "works"
	turns  map[string]*worldTurn
	last   *worldTurn
	truth  map[string]*worldTurn
	tried  map[string][]time.Time

	// Optional observe-mode findings and their activity receipt.
	observations  []review.Finding
	observeLenses []string
	published     review.VerifyAndPublishResult

	// told is the last verdict that the work item of the PR heard.
	told string

	act     string // the present activity
	attempt int
	read    worldRead
	excused bool // more than a late webhook can cancel the turn of this round

	// The present run.
	open   bool
	knows  map[string]bool // the heads that the run read, or heard as the PR's
	timer  int             // the number of the last timer
	idle   bool            // the run waits for a signal
	worked bool            // the run started an activity since it was last idle
	starts int
	news   bool // something else than a reconcile pass woke the run since its last round
	quiet  int  // the reconcile passes since the last change or fault

	// The steps of a trace. Each one says if it did something.
	onServed func(call string, nth int)
	onIdle   func(nth int) bool
	onEnd    func(nth int)
	idles    int
	ends     int
	closing  string // how the webhook of the last close arrives
}

func newReviewWorld(t testing.TB) *reviewWorld {
	w := &reviewWorld{
		world: newWorld(t), blob: map[string][]byte{}, state: "open", body: 1,
		weak: map[string]string{}, green: map[string]bool{}, attested: map[string]bool{}, saved: map[string][]byte{},
		turns: map[string]*worldTurn{}, truth: map[string]*worldTurn{}, tried: map[string][]time.Time{},
		knows: map[string]bool{}, takes: worldTurnTime,
	}
	w.digests = map[string]string{}
	w.world.admit, w.world.freed = w.startTurn, w.stopTurn
	w.world.begin, w.world.commit = w.assignTurn, w.startModel
	w.world.schedules, w.world.wakes = w.schedule, w.hears
	w.mux = w.routes()
	w.updated = w.clock
	w.newHead("")
	return w
}

// --- What people, CI and the merge queue do. --------------------------------

func (w *reviewWorld) now() time.Time {
	if w.open {
		return w.env.Now()
	}
	return w.clock
}

// changes notes a change of the PR and moves its updated_at, which has a
// resolution of one second.
func (w *reviewWorld) changes(format string, args ...any) {
	w.note("github: "+format, args...)
	w.updated = w.updated.Add(time.Second)
	if now := w.now().Truncate(time.Second); now.After(w.updated) {
		w.updated = now
	}
	w.quiet = 0
}

func (w *reviewWorld) newHead(weak string) {
	w.heads++
	w.head = worldSHA("head", w.heads)
	w.weak[w.head], w.green[w.head] = weak, w.quick
	w.attested[w.head] = w.records && w.heads%3 != 0
}

// attests gives the present head a candidate_ci_v1 record, and two of each three
// later ones.
func (w *reviewWorld) attests() { w.records, w.attested[w.head] = true, true }

// passesAtOnce makes CI pass the present head and each later one.
func (w *reviewWorld) passesAtOnce() { w.quick, w.green[w.head] = true, true }

func (w *reviewWorld) pushes(weak string) {
	w.newHead(weak)
	w.changes("a push makes %.7s the head (weakens an invariant of %q)", w.head, weak)
	w.leavesQueue()
	w.sends("pull_request", "synchronize", w.head)
}

func (w *reviewWorld) edits() {
	w.body++
	w.changes("the body is version %d", w.body)
	w.sends("pull_request", "edited", w.head)
}

func (w *reviewWorld) remarksOn() {
	w.remarks++
	w.comment(worldPerson, fmt.Sprintf("remark %d.", w.remarks))
}

// A person adds a remark to the same comment. Its ID and the PR head stay put.
func (w *reviewWorld) editsRemark() {
	for i, c := range w.comments {
		if c.Author == worldPerson && strings.HasPrefix(c.Body, "remark ") {
			w.remarks++
			w.comments[i].Body += fmt.Sprintf(" remark %d.", w.remarks)
			w.changes("%s edits comment %d", c.Author, c.ID)
			w.sends("issue_comment", "edited", "")
			return
		}
	}
	w.broken("no remark to edit")
}

// CI posts the diff of the Helm charts from the account of a person.
func (w *reviewWorld) postsHelmDiff() {
	w.comment(worldPerson, "<!-- helm-manifest-diff -->\nThe charts did not change.")
}

func (w *reviewWorld) comment(author, body string) {
	w.comments = append(w.comments, review.Comment{ID: int64(100 + len(w.comments)), Author: author, Body: body})
	w.changes("%s comments %q", author, strings.SplitN(body, "\n", 2)[0])
	w.sends("issue_comment", "created", "")
}

func (w *reviewWorld) labels(on bool) {
	w.label = on
	w.changes("the PR has the hold label: %t", on)
	w.sends("pull_request", map[bool]string{true: "labeled", false: "unlabeled"}[on], w.head)
}

func (w *reviewWorld) approves() {
	w.approved = w.head
	w.changes("a person approves %.7s", w.head)
	w.sends("pull_request_review", "approved", w.head)
}

func (w *reviewWorld) dismisses() {
	w.approved = ""
	w.changes("a person dismisses the approval")
	w.sends("pull_request_review", "dismissed", w.head)
}

// moves makes the PR open, a draft or closed.
func (w *reviewWorld) moves(state, action string) {
	w.state = state
	w.changes("the PR is %s", state)
	w.excused = true
	w.leavesQueue()
	w.sends("pull_request", action, w.head)
}

func (w *reviewWorld) closes()  { w.moves("closed", "closed") }
func (w *reviewWorld) reopens() { w.moves("open", "reopened") }
func (w *reviewWorld) drafts()  { w.moves("draft", "converted_to_draft") }
func (w *reviewWorld) readies() { w.moves("open", "ready_for_review") }

// passes ends CI on the head. That is no change of the PR.
func (w *reviewWorld) passes() {
	w.green[w.head] = true
	w.quiet = 0
	w.note("ci: %.7s is green", w.head)
	w.sends("status", "success", w.head)
}

// queues puts the PR in a merge group, which asks for its check.
func (w *reviewWorld) queues() {
	w.groups++
	w.group, w.shown = worldSHA("group", w.groups), w.now().Add(w.slow)
	w.quiet = 0
	w.note("queue: group %.7s asks for its check", w.group)
	w.sends("merge_group", "checks_requested", "")
}

func (w *reviewWorld) leavesQueue() {
	if w.group == "" {
		return
	}
	w.note("queue: group %.7s ends", w.group)
	w.group, w.missed = "", false
	w.quiet = 0
	w.sends("merge_group", "destroyed", "")
}

// --- What wakes a run. ------------------------------------------------------

// sends is the webhook of a change, as the bridge maps it to a signal
// (projects/factory/connector/cmd/github-receiver/temporal_bridge.go).
func (w *reviewWorld) sends(kind, action, head string) {
	w.hooks++
	sig := workflows.PRHeadSignal{HeadSHA: head, DeliveryID: fmt.Sprintf("hook-%d", w.hooks), EventKind: kind, Action: action}
	switch {
	case kind == "pull_request":
		sig.Closed, sig.Draft = w.state == "closed", w.state == "draft"
	case action == "checks_requested":
		sig.MergeGroupHead = w.group
	}
	switch {
	case w.how == "lost":
		w.note("  its webhook gets lost")
		w.missed = w.missed || sig.MergeGroupHead != ""
		w.unheard = w.unheard || kind != "merge_group"
	case w.how != "" || !w.open:
		w.note("  %s is on the way", sig.DeliveryID)
		w.wire = append(w.wire, sig)
	default:
		w.signal(sig)
	}
}

// arrives delivers webhook n of those on the way.
func (w *reviewWorld) arrives(n int) {
	sig := w.wire[n]
	w.wire = slices.Delete(w.wire, n, n+1)
	w.signal(sig)
}

func (w *reviewWorld) signal(sig workflows.PRHeadSignal) {
	w.note("run: hears %s %s/%s %.7s %.7s", sig.DeliveryID, sig.EventKind, sig.Action, sig.HeadSHA, sig.MergeGroupHead)
	w.news = w.news || sig.Action != "reconcile" || sig.MergeGroupHead != ""
	w.heard = w.now()
	// A close cancels the turn. So does a head that the run did not see before,
	// because no signal tells which of two heads is the newer one.
	if sig.EventKind == "pull_request" {
		w.excused = w.excused || sig.Closed || !w.knows[sig.HeadSHA]
		w.knows[sig.HeadSHA] = true
	}
	w.env.SignalWorkflow(workflows.SignalPRHeadUpdated, sig)
}

// reconciles is the signal of the reconcile pass (ReconcileGitHub). It names the
// merge group when that has no check.
func (w *reviewWorld) reconciles() workflows.PRHeadSignal {
	w.unheard, w.missed = false, false
	if w.waitsForQuota() {
		w.quiet = 0
	}
	if w.quiet++; w.quiet > worldCatchUp {
		w.broken("CheckCatchesUp: the check is not right %d reconcile passes after the last change", w.quiet)
		w.env.CancelWorkflow()
	}
	sig := workflows.PRHeadSignal{
		HeadSHA: w.head, DeliveryID: "reconcile", EventKind: "pull_request", Action: "reconcile",
		Draft: w.state == "draft", UpdatedAt: w.updated,
	}
	if w.conclusion(w.group) == "" {
		sig.MergeGroupHead = w.group
	}
	return sig
}

// warns starts a quota warning that the provider ends after d.
func (w *reviewWorld) warns(d time.Duration) {
	w.warned, w.warnedAt, w.lifts = true, w.now(), w.now().Add(d)
	w.note("broker: a quota warning starts")
}

// ClaudeShedUntil follows relay.Claude.QuotaHandler.
func (w *reviewWorld) ClaudeShedUntil(context.Context, string) time.Time {
	if due := w.warnedAt.Add(worldProbe); w.warned && w.now().Before(due) {
		return due
	}
	return time.Time{}
}

// AllowCodex says if Codex can take the turns of Claude.
func (w *reviewWorld) AllowCodex(context.Context, int) (bool, string) { return w.spare, "" }

// hasQuota is the first call of a turn. It takes the probe.
func (w *reviewWorld) hasQuota() bool {
	if !w.warned {
		return true
	}
	if w.now().Before(w.warnedAt.Add(worldProbe)) {
		w.broken("a turn starts, and the broker refuses its calls")
		return false
	}
	w.warnedAt, w.warned = w.now(), w.now().Before(w.lifts)
	w.note("broker: a probe passes (warning: %t)", w.warned)
	return !w.warned
}

// waitsForQuota says that the PR needs a turn, and that the broker has a warning.
func (w *reviewWorld) waitsForQuota() bool {
	return w.warned && !w.spare && w.state == "open" && (w.truth[w.input()] == nil || w.needsGoal() && w.truth[w.goalInput()] == nil)
}

func (w *reviewWorld) nextTick() time.Time { return w.now().Truncate(worldTick).Add(worldTick) }

// ticks runs the reconcile pass every 10 minutes while the run is open.
func (w *reviewWorld) ticks() {
	w.step(w.nextTick().Sub(w.now()), func() {
		if w.state != "closed" {
			w.signal(w.reconciles())
		}
		w.ticks()
	})
}

// --- GitHub, factory-artifacts and the model verifier over HTTP. ------------

// RoundTrip answers a request on the goroutine of the activity, which keeps the
// order of the steps.
func (w *reviewWorld) RoundTrip(req *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	if req.Body == nil {
		req.Body = http.NoBody
	}
	if req.Method != http.MethodGet && (req.URL.Host == "github" || req.URL.Host == "broker") {
		raw, _ := io.ReadAll(req.Body)
		w.public = append(w.public, string(raw))
		req.Body = io.NopCloser(bytes.NewReader(raw))
	}
	w.mux.ServeHTTP(rec, req)
	return rec.Result(), nil
}

func (w *reviewWorld) routes() *http.ServeMux {
	mux := http.NewServeMux()
	serve := func(route, call string, answer func(*http.Request) (any, error)) {
		mux.HandleFunc(route, func(rw http.ResponseWriter, req *http.Request) {
			var out any
			err := w.call(call, func() (err error) {
				out, err = answer(req)
				return err
			})
			if call == "artifacts.ci" {
				w.unfound = err != nil
			}
			if w.onServed != nil {
				w.onServed(call, w.calls[call])
			}
			status := httpStatus(http.StatusBadGateway)
			if err != nil {
				if !errors.As(err, &status) {
					w.quiet = 0
					// The next signal tries again to act on a hold during a turn.
					w.unheard = w.unheard || w.last != nil && w.act == "VerifyAndPublishReview"
				}
				http.Error(rw, err.Error(), int(status))
				return
			}
			if raw, ok := out.([]byte); ok {
				_, _ = rw.Write(raw)
				return
			}
			_ = json.NewEncoder(rw).Encode(out)
		})
	}
	serve("GET /projects/HOME/issues/4000", "tracker.issue", func(*http.Request) (any, error) {
		if w.issue == nil {
			return nil, httpStatus(http.StatusNotFound)
		}
		return w.issue, nil
	})
	serve("POST /lines", "broker.lines", func(req *http.Request) (any, error) {
		var in struct{ Comments []review.LineComment }
		if err := json.NewDecoder(req.Body).Decode(&in); err != nil {
			return nil, err
		}
		w.lines = append(w.lines, in.Comments...)
		return obj{}, nil
	})
	repo := " /repos/" + worldOwner + "/" + worldRepo
	serve("GET"+repo+"/pulls/{n}", "github.pr", w.getPR)
	serve("GET"+repo+"/pulls", "github.pulls", func(*http.Request) (any, error) {
		return []obj{{"number": worldPRNumber, "draft": w.state == "draft", "head": obj{"sha": w.head}}}, nil
	})
	serve("GET"+repo+"/pulls/{n}/files", "github.files", w.getFiles)
	serve("GET"+repo+"/pulls/{n}/reviews", "github.reviews", w.getReviews)
	serve("GET"+repo+"/issues/{n}/comments", "github.comments", func(*http.Request) (any, error) {
		out := []obj{}
		for _, c := range w.comments {
			out = append(out, obj{"id": c.ID, "user": obj{"login": c.Author}, "body": c.Body})
		}
		return out, nil
	})
	serve("POST"+repo+"/issues/{n}/comments", "github.comment.write", w.putReport)
	serve("PATCH"+repo+"/issues/comments/{id}", "github.comment.write", w.putReport)
	serve("GET"+repo+"/commits/{sha}", "github.tree", func(req *http.Request) (any, error) {
		return obj{"commit": obj{"tree": obj{"sha": worldSHA("tree", req.PathValue("sha"))}}}, nil
	})
	serve("GET"+repo+"/commits/{sha}/check-runs", "github.checks", w.getChecks)
	serve("GET"+repo+"/commits/{sha}/statuses", "github.statuses", w.getStatuses)
	serve("POST"+repo+"/check-runs", "github.check.write", w.postCheck)
	serve("GET"+repo+"/compare/{range}", "github.compare", func(*http.Request) (any, error) {
		return obj{"status": "ahead", "merge_base_commit": obj{"sha": worldSHA("main")}}, nil
	})
	serve("GET"+repo+"/contents/{path...}", "github.file", w.getFile)

	serve("PUT /internal/v1/grants/{turn}/inputs/{name}", "artifacts.put", func(req *http.Request) (any, error) {
		data, err := io.ReadAll(req.Body)
		w.blob["inputs/"+req.PathValue("turn")+"/"+req.PathValue("name")] = data
		return obj{}, err
	})
	serve("PUT /internal/v1/turns/{turn}/blobs/{name}", "artifacts.put", func(req *http.Request) (any, error) {
		data, err := io.ReadAll(req.Body)
		w.blob[req.PathValue("turn")+"/"+req.PathValue("name")] = data
		return obj{}, err
	})
	serve("GET /internal/v1/turns/{turn}/blobs/{name}", "artifacts.get", w.getBlob)
	serve("GET /internal/v1/review/candidates/{basis}", "artifacts.fetch", func(req *http.Request) (any, error) {
		if raw, ok := w.saved[req.PathValue("basis")]; ok {
			return raw, nil
		}
		return nil, httpStatus(http.StatusNotFound)
	})
	serve("PUT /internal/v1/review/candidates/{basis}", "artifacts.save", w.putCandidate)
	serve("GET /internal/v1/ci-attestations", "artifacts.ci", w.getRecord)
	serve("POST /verify", "model.verify", w.verifyModel)
	return mux
}

// The pr-checks profile of the world has only its own list.
const worldProfileList = "bazel/tools/ci/ci_profile_files.txt"

// getRecord returns the CI record of a head. The key names the head's commit.
func (w *reviewWorld) getRecord(req *http.Request) (any, error) {
	query := req.URL.Query()
	head := query.Get("head_sha")
	key := review.CandidateCIKey{
		Repository: worldOwner + "/" + worldRepo, MergeBase: worldSHA("main"), HeadSHA: head, TreeSHA: worldSHA("tree", head),
		ProfileDigest: review.ComputeDigest(map[string][]byte{worldProfileList: []byte(worldProfileList + "\n")}),
	}
	got := review.CandidateCIKey{
		Repository: query.Get("repository"), MergeBase: query.Get("merge_base"), HeadSHA: head, TreeSHA: query.Get("tree_sha"),
		ProfileDigest: query.Get("profile_digest"),
	}
	if got != key {
		w.broken("the run looks for the CI record %+v, want %+v", got, key)
	}
	if !w.attested[head] {
		return nil, httpStatus(http.StatusNotFound)
	}
	return review.CandidateCI{
		AttestationID: "cci-" + head, Schema: review.CandidateCISchema, CandidateCIKey: key,
		ExpiresAt: w.now().Add(time.Hour),
	}, nil
}

// verifyModel follows projects/factory/harness/codex/model-server.
func (w *reviewWorld) verifyModel(req *http.Request) (any, error) {
	var in struct {
		Head, Mode, Config string
		Input              *string
		Blobs              map[string][]byte
	}
	if err := json.NewDecoder(req.Body).Decode(&in); err != nil || w.refusing || in.Input == nil || in.Blobs[in.Config] == nil {
		return nil, httpStatus(http.StatusUnprocessableEntity)
	}
	out := review.ModelVerifyReceipt{Head: in.Head, Mode: in.Mode, Config: in.Config, Input: *in.Input, Status: "complete"}
	if in.Config == worldBadModel {
		out.Status, out.Invariant, out.Trace = "violation", "OneWriter", "1. Init"
	}
	return out, nil
}

func (w *reviewWorld) getPR(*http.Request) (any, error) {
	if w.read.head == "" {
		w.read.head, w.read.label = w.head, w.label
		w.unheard = w.unheard && (w.act == "StageReviewInputs" || w.act == "StageGoalInputs")
	}
	w.knows[w.head] = true
	labels := []obj{}
	if w.label {
		labels = append(labels, obj{"name": "hold"})
	}
	author := "homelab-coder[bot]"
	if w.factoryPR {
		author = "jomcgi-factory[bot]"
	}
	return obj{
		"number": worldPRNumber, "title": "feat: replay", "body": fmt.Sprintf("body %d.", w.body),
		"state": map[bool]string{true: "closed", false: "open"}[w.state == "closed"], "draft": w.state == "draft",
		"user":   obj{"login": author, "type": "Bot"},
		"base":   obj{"ref": "main", "sha": worldSHA("main")},
		"head":   obj{"ref": worldBranch, "sha": w.head, "repo": obj{"full_name": worldOwner + "/" + worldRepo}},
		"labels": labels, "updated_at": w.updated,
	}, nil
}

const worldInvariants = "invariants:\n  - id: A-1\n    state: live\n    rule: one\n"

// changed has the files that a head changes.
func (w *reviewWorld) changed(head string) []worldFile {
	out := append([]worldFile{{path: "a.go", data: []byte("package a // " + head)}}, w.files...)
	if name := w.weak[head]; name != "" {
		out = append(out, worldFile{path: name, data: []byte("invariants: []\n")})
	}
	return out
}

func (w *reviewWorld) getFiles(*http.Request) (any, error) {
	out := []obj{}
	for _, f := range w.changed(w.head) {
		file := obj{"filename": f.path, "status": "modified", "sha": worldSHA(f.path, string(f.data))}
		if f.noDiff {
			file["additions"], file["deletions"] = 0, 0
		} else {
			file["additions"], file["deletions"], file["patch"] = 1, 1, "@@ -1 +1 @@\n-old\n+new"
		}
		out = append(out, file)
	}
	return out, nil
}

func (w *reviewWorld) getFile(req *http.Request) (any, error) {
	name, atHead := req.PathValue("path"), req.URL.Query().Get("ref") == w.head
	var data []byte
	switch {
	case name == "AGENTS.md" || name == "REVIEW.md":
		data = []byte("Rules.")
	case strings.HasSuffix(name, "INVARIANTS.yaml") && !atHead:
		data = []byte(worldInvariants)
	case name == worldProfileList && !atHead:
		data = []byte(worldProfileList + "\n")
	case strings.HasPrefix(name, "projects/factory/connector/specs/work_item_writer"):
		data = []byte(name)
	}
	for _, f := range w.changed(w.head) {
		if f.path == name && atHead {
			data = f.data
		}
	}
	if data == nil {
		return nil, httpStatus(http.StatusNotFound)
	}
	return obj{"content": base64.StdEncoding.EncodeToString(data), "encoding": "base64"}, nil
}

func (w *reviewWorld) getReviews(*http.Request) (any, error) {
	w.read.approved = w.approved == w.head
	if w.approved == "" {
		return []obj{}, nil
	}
	return []obj{{"id": 1, "state": "APPROVED", "commit_id": w.approved, "user": obj{"login": worldPerson}}}, nil
}

func (w *reviewWorld) getChecks(req *http.Request) (any, error) {
	sha := req.PathValue("sha")
	if w.pruned(sha) {
		return nil, httpStatus(http.StatusUnprocessableEntity)
	}
	runs := []obj{}
	for _, c := range w.checks {
		if c.HeadSHA == sha {
			runs = append(runs, obj{
				"id": c.ID, "name": c.Name, "head_sha": sha, "status": c.Status, "conclusion": c.Conclusion,
				"output": obj{"title": c.Title, "summary": c.Summary},
			})
		}
	}
	return obj{"check_runs": runs}, nil
}

func (w *reviewWorld) getStatuses(req *http.Request) (any, error) {
	sha := req.PathValue("sha")
	if sha == w.head {
		w.read.green = w.green[sha]
	}
	return []obj{{"id": 1, "context": "pr-checks", "state": map[bool]string{true: "success", false: "pending"}[w.green[sha]]}}, nil
}

// pruned says that sha is the commit of a merge group, and that GitHub does not
// have it any more, or not yet. The run can leave the present group to the next
// reconcile pass when GitHub did not show it for five seconds.
func (w *reviewWorld) pruned(sha string) bool {
	if sha != w.group {
		return w.prunes && w.isGroup(sha)
	}
	hidden, asked := w.now().Before(w.shown), w.shown.Add(-w.slow)
	w.missed = w.missed || hidden && w.now().Sub(asked) >= 5*time.Second
	return hidden
}

func (w *reviewWorld) isGroup(sha string) bool {
	for n := range w.groups {
		if worldSHA("group", n+1) == sha {
			return true
		}
	}
	return false
}

// postCheck writes a check.
func (w *reviewWorld) postCheck(req *http.Request) (any, error) {
	var in struct {
		Name       string `json:"name"`
		HeadSHA    string `json:"head_sha"`
		Conclusion string `json:"conclusion"`
		Output     struct{ Title, Summary string }
	}
	if err := json.NewDecoder(req.Body).Decode(&in); err != nil || w.pruned(in.HeadSHA) {
		return nil, httpStatus(http.StatusUnprocessableEntity)
	}
	run := review.CheckRun{
		ID: int64(1000 + len(w.checks)), Name: in.Name, HeadSHA: in.HeadSHA, Status: "completed",
		Conclusion: in.Conclusion, Title: in.Output.Title, Summary: in.Output.Summary,
	}
	w.checks = append(w.checks, run)
	w.note("github: the check of %.7s is %s: %s", run.HeadSHA, run.Conclusion, run.Title)
	passes := run.Conclusion == review.ConclusionSuccess
	if w.isGroup(run.HeadSHA) {
		if passes && w.conclusion(w.read.head) != run.Conclusion {
			w.broken("PassIsEarned: the merge group passes, and the PR does not")
		}
		return obj{"id": run.ID}, nil
	}

	var truth *worldTurn
	if t := w.read.turn; t != nil {
		truth = w.truth[t.input]
	}
	if passes && w.needsGoal() && (w.read.goal == nil || w.read.goal.input != w.goalInput() || !w.read.goal.clean() || w.read.goal.blind) {
		w.broken("PassIsEarned: a pass without a complete goal review of this input")
	}
	held := (w.read.label || w.weak[run.HeadSHA] != "") && !w.read.approved
	switch {
	case passes && (truth == nil || !truth.clean() || truth.blind || held || !w.read.green):
		w.broken("PassIsEarned: the check passes, and its reads do not allow it (held: %t, green: %t, review: %+v)", held, w.read.green, truth)
	case review.CheckVerdict(&run) == review.VerdictChangesRequested && (truth == nil || truth.clean()) && !w.goalBlocks():
		w.broken("ChangesHaveDefect: the check asks for changes, and the review has no finding")
	}
	return obj{"id": run.ID}, nil
}

// putReport writes the comment of the review, which moves updated_at.
func (w *reviewWorld) putReport(req *http.Request) (any, error) {
	const bot = review.DefaultCheckApp + "[bot]"
	var in struct{ Body string }
	if err := json.NewDecoder(req.Body).Decode(&in); err != nil {
		return nil, httpStatus(http.StatusBadRequest)
	}
	w.changes("the review writes its report")
	for i, c := range w.comments {
		if c.Author == bot {
			w.comments[i].Body = in.Body
			return obj{"id": c.ID}, nil
		}
	}
	w.comments = append(w.comments, review.Comment{ID: int64(100 + len(w.comments)), Author: bot, Body: in.Body})
	return obj{"id": w.comments[len(w.comments)-1].ID}, nil
}

func (w *reviewWorld) getBlob(req *http.Request) (any, error) {
	turn, name := req.PathValue("turn"), req.PathValue("name")
	data, ok := w.blob[turn+"/"+name]
	if !ok {
		return nil, httpStatus(http.StatusNotFound)
	}
	t := w.turns[turn]
	if t.goal {
		w.read.goal = t
	} else {
		w.read.turn = t
	}
	// The coverage is the last file of a bundle, so the run knows then if the
	// turn gave a report. The manifest says that the model ended with an error.
	switch last := name == "coverage.json"; {
	case t.result == "shed":
	case last && t.reviewed():
		w.accepts(t)
	case last || t.result == "exits":
		w.gaveNoReport(t)
	}
	return data, nil
}

// putCandidate follows Store.PutReviewCandidate.
func (w *reviewWorld) putCandidate(req *http.Request) (any, error) {
	var in map[string]any
	raw, err := io.ReadAll(req.Body)
	if err != nil || json.Unmarshal(raw, &in) != nil {
		return nil, httpStatus(http.StatusBadRequest)
	}
	for _, field := range []string{"repo_key", "author_app", "branch", "commit_sha", "tree_sha", "merge_base", "rules_digest", "turn_id", "findings_blob_key", "findings_sha256"} {
		if in[field] == "" {
			return nil, httpStatus(http.StatusBadRequest)
		}
	}
	w.saved[req.PathValue("basis")] = raw
	w.turns[in["turn_id"].(string)].stored = true
	return obj{}, nil
}

func (w *reviewWorld) accepts(t *worldTurn) {
	if w.truth[t.input] == nil {
		w.truth[t.input] = t
	}
}

// --- The reviewer's model. --------------------------------------------------

func (w *reviewWorld) startTurn(in activities.AcquireReviewSlotInput) {
	w.last = &worldTurn{head: in.HeadSHA}
	w.turns[strings.TrimPrefix(in.AdmissionID, "adm-")] = w.last
}

func (w *reviewWorld) assignTurn(in activities.ReserveGrantInput) {
	t := w.turns[in.TurnID]
	t.goal = strings.HasSuffix(in.TurnID, "-goal")
	if in.Role != "reviewer" || in.Atespace != "factory-r-homelab-review" || in.Assignment.Prompt != "" {
		w.broken("the reviewer needs a staged prompt and its own role and atespace")
	}
	t.targets, t.codex = in.Assignment.TargetFiles, in.Assignment.CLI == "codex"
	w.seeds = append(w.seeds, in.ActorTemplate)
	if want := map[bool]string{false: "model", true: "codex-model"}[t.codex]; in.Assignment.Model != want || !slices.Equal(in.ModelAllowlist, []string{want}) {
		w.broken("the turn of %q gets the model %q and a grant for %v, want %q", in.Assignment.CLI, in.Assignment.Model, in.ModelAllowlist, want)
	}
}

func (w *reviewWorld) stopTurn(_, reason string) {
	t := w.last
	w.last = nil
	if reason != "superseded" {
		return
	}
	if t.failed { // and the run did not hear of it
		t.failed = false
		w.tried[t.input] = w.tried[t.input][:len(w.tried[t.input])-1]
	}
	if w.state == "open" && t.head == w.head && !w.excused {
		w.broken("TurnKept: a late webhook cancelled the turn of the PR's head")
	}
}

func (w *reviewWorld) gaveNoReport(t *worldTurn) {
	if !t.failed {
		t.failed = true
		w.tried[t.input] = append(w.tried[t.input], w.now())
	}
}

var worldInputRE = regexp.MustCompile(`Head commit: \w+|body \d+\.|remark \d+\.`)

// input names the PR's head, its body and its comments as a prompt does.
func (w *reviewWorld) input() string {
	parts := []string{"Head commit: " + w.head, fmt.Sprintf("body %d.", w.body)}
	for n := range w.remarks {
		parts = append(parts, fmt.Sprintf("remark %d.", n+1))
	}
	return strings.Join(parts, " ")
}

// The fake tracker has one plain list, no list, or a malformed list.
const (
	worldPrivate = "HOME-9853271"
	worldList    = "Done when\n- " + worldPrivate + "\n- The tests pass."
)

func (w *reviewWorld) linkGoal() {
	w.factoryPR = true
	w.issue = &review.GoalIssue{Key: "HOME-4000", ID: 4000, Title: "Private " + worldPrivate, Description: worldList}
}

func (w *reviewWorld) needsGoal() bool {
	return w.factoryPR && w.issue != nil && strings.HasPrefix(w.issue.Description, worldList)
}

func (w *reviewWorld) goalInput() string {
	return fmt.Sprintf("goal %s %d %s", w.head, w.body, w.issue.Description)
}

func (w *reviewWorld) goalBlocks() bool {
	if !w.factoryPR {
		return false
	}
	if !w.needsGoal() {
		return w.issue == nil || strings.Contains(w.issue.Description, "Done when")
	}
	t := w.truth[w.goalInput()]
	return t != nil && !t.clean()
}

// startModel starts one paid turn.
func (w *reviewWorld) startModel(id string) error {
	t := w.turns[id]
	prompt := string(w.blob["inputs/"+id+"/prompt.md"])
	t.result = "clean"
	if t.goal {
		if !strings.HasPrefix(prompt, "# Goal check") || !strings.Contains(prompt, worldPrivate) {
			w.broken("the goal prompt lacks the private issue")
		}
		t.input = w.goalInput()
		if w.goals++; w.goalModel != nil {
			t.result = w.goalModel(w.goals)
		}
	} else {
		if strings.Contains(prompt, worldPrivate) || strings.Contains(prompt, "HOME-4000:goal:") {
			w.broken("the code review received goal data")
		}
		t.input = strings.Join(worldInputRE.FindAllString(prompt, -1), " ")
		if w.models++; w.model != nil {
			t.result = w.model(w.models)
		}
	}
	if !t.codex && !w.hasQuota() {
		t.result = "shed"
	}
	w.note("model: %s starts, and it ends with %q", id, t.result)
	if !w.green[t.head] && !w.attested[t.head] {
		w.broken("ChecksFirst: the model reviews %.7s, and CI did not pass it", t.head)
	}
	if w.truth[t.input] != nil {
		w.broken("ReviewedOnce: the model reviews an input that has a review")
	}
	if tried := w.tried[t.input]; len(tried) >= worldTries && w.now().Sub(tried[len(tried)-1]) < worldRest {
		w.broken("TurnsBounded: turn %d without a report follows the last one in %s", len(tried)+1, w.now().Sub(tried[len(tried)-1]))
	}
	w.step(w.takes, func() {
		if w.grants[id] != "revoked" {
			w.turn = "busy"
			w.turnEnds(id, w.endTurn(id))
		}
	})
	return activity.ErrResultPending
}

// schedule runs on the run's side. A turn has its own coroutine, and meanwhile
// the run can publish that the PR needs a person. The world starts that when the
// model works, or after the turn. So one activity runs at a time, and a seed has
// one trace.
func (w *reviewWorld) schedule(ctx workflow.Context, name string) {
	switch name {
	case "":
		w.turn = "busy"
	case "VerifyAndPublishReview":
		_ = workflow.Await(ctx, func() bool { return w.turn != "busy" })
	}
}

// completed runs at the last end of an activity, and when the model starts.
func (w *reviewWorld) completed(info *activity.Info, result converter.EncodedValue, err error) {
	if info.ActivityType.Name == "VerifyAndPublishReview" && err == nil && len(w.observations) > 0 {
		if err := result.Get(&w.published); err != nil {
			w.broken("publish receipt: %v", err)
		}
	}
	if err != nil && strings.Contains(err.Error(), worldPrivate) {
		w.t.Error("private text in Temporal activity error")
	}
	switch name := info.ActivityType.Name; {
	case name == "AwaitTurnCommit" && errors.Is(err, activity.ErrResultPending):
		w.turn = "works"
		w.env.RegisterDelayedCallback(func() {}, time.Nanosecond) // wakes the run
	case name == "ReleaseReviewSlot" || name == "CancelReviewSlot":
		w.turn = ""
	}
}

// endTurn writes the bundle of a turn, or says why there is none.
func (w *reviewWorld) endTurn(id string) error {
	t := w.turns[id]
	w.note("model: %s ends", id)
	w.holdShows()
	switch t.result {
	case "fails":
		w.gaveNoReport(t)
		return temporal.NewNonRetryableApplicationError("the actor is gone", "ActorGone", nil)
	case "hangs":
		w.gaveNoReport(t)
		return temporal.NewTimeoutError(enums.TIMEOUT_TYPE_SCHEDULE_TO_CLOSE, nil)
	case "exits", "shed":
		w.outcome[id] = "failed"
	}

	// The turn agent compares what the agent opened with the targets. A review is
	// complete when the agent opened each file that the PR changes.
	workspace := w.unpack(w.blob["inputs/"+id+"/untracked.tar.gz"])
	coverage := review.CoverageReport{Status: "complete", TargetFiles: t.targets}
	complete := true
	for _, f := range w.changed(t.head) {
		if t.result == "partial" || t.exits() || t.result == "skips" && f.noDiff {
			complete = false
			continue
		}
		coverage.InspectedFiles = append(coverage.InspectedFiles, f.path)
		t.blind = t.blind || !slices.Contains(workspace, f.path)
	}
	for _, target := range t.targets {
		if !slices.Contains(coverage.InspectedFiles, target) {
			coverage.Status = "partial"
			coverage.SkippedFiles = append(coverage.SkippedFiles, target)
		}
	}
	if t.result == "skips" && complete {
		t.result = "clean"
	}

	// turn-agent knows the Read calls of Claude Code only. The commands of Codex
	// are in its transcript.
	var transcript bytes.Buffer
	if t.codex {
		gz := gzip.NewWriter(&transcript)
		for _, f := range coverage.InspectedFiles {
			_, _ = gz.Write(append(w.json(obj{"type": "item.completed", "item": obj{
				"type": "command_execution", "command": "/bin/bash -lc \"cat -- '/workspace/" + f + "'\"", "exit_code": 0, "status": "completed",
			}}), '\n'))
		}
		_ = gz.Close()
		coverage = review.CoverageReport{Status: "blind", TargetFiles: t.targets, SkippedFiles: t.targets}
	}

	report := review.ReviewReport{Summary: "Done.", Findings: []review.Finding{}}
	if t.result != "defects" && t.result != "forgets" {
		report.Previous = []review.PreviousAccount{{ID: "a.go:bug", Status: review.StatusFixed}}
	}
	switch t.result {
	case "defects":
		report.Findings = append(report.Findings, review.Finding{ID: "a.go:bug", Severity: review.SeverityHigh, Path: "a.go", Line: 1, Title: "a bug"})
	case "proved":
		report.ModelRuns = []review.ModelRun{{Head: t.head, Mode: "check", Config: "work_item_writer.cfg"}}
	case "model":
		report.ModelRuns = []review.ModelRun{{Head: t.head, Mode: "check", Config: worldBadModel}}
	}
	report.Findings = append(report.Findings, w.observations...)
	text := w.json(report)
	if t.result == "broken" {
		text = []byte("No findings.")
	}
	if t.goal {
		switch t.result {
		case "clean":
			text = []byte(`{"criteria":[{"criterion":1,"verdict":"met"},{"criterion":2,"verdict":"met"}]}`)
		case "defects":
			// A valid but unnamed follow-up is an unmet line. Only the
			// service can write its public explanation.
			text = []byte(`{"criteria":[{"criterion":1,"verdict":"not_met"},{"criterion":2,"verdict":"remaining","follow_up":"` + worldPrivate + `"}]}`)
		default:
			text = []byte("invalid answer " + worldPrivate)
		}
	}
	manifest := review.TurnManifest{TurnID: id, HeadSHA: t.head, CLI: "claude"}
	put := func(name string, data []byte) {
		w.blob[id+"/"+name] = data
		manifest.Artifacts = append(manifest.Artifacts, review.ArtifactEntry{Name: name, SHA256: fmt.Sprintf("%x", sha256.Sum256(data)), Size: int64(len(data))})
	}
	if t.codex {
		manifest.CLI = "codex"
		put("transcript.jsonl.gz", transcript.Bytes())
	}
	if t.exits() {
		text, manifest.ExitCode = []byte("The model provider is down."), 1
	}
	if t.result == "shed" {
		text = []byte(`API Error: Request rejected (429) · {"factory_error":"claude_quota_warning"}`)
	}
	for _, f := range []struct {
		name string
		body any
	}{{"result.json", review.TurnResult{TurnID: id, FinalText: string(text)}}, {"coverage.json", coverage}} {
		put(f.name, w.json(f.body))
	}
	w.blob[id+"/manifest.json"] = w.json(manifest)
	w.digests[id] = fmt.Sprintf("%x", sha256.Sum256(w.blob[id+"/manifest.json"]))
	return nil
}

// holdShows checks HoldShows at the end of a turn, when the run heard of each
// change and had the time to act on it.
func (w *reviewWorld) holdShows() {
	if w.state == "open" && w.held() && len(w.wire) == 0 && !w.unheard && w.now().Sub(w.heard) >= worldAnswer {
		w.closed("the turn ends")
	}
}

// closed checks that the merge queue cannot take a PR that needs a person.
func (w *reviewWorld) closed(when string) {
	for _, sha := range []string{w.head, w.group} {
		if w.conclusion(sha) == review.ConclusionSuccess {
			w.broken("HoldShows: %s, the PR needs a person, and the check of %.7s passes", when, sha)
		}
	}
}

func (w *reviewWorld) json(v any) []byte {
	data, err := json.Marshal(v)
	if err != nil {
		w.t.Fatal(err)
	}
	return data
}

// unpack lists the files of a workspace archive.
func (w *reviewWorld) unpack(archive []byte) []string {
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil
	}
	var names []string
	for tr := tar.NewReader(gz); ; {
		hdr, err := tr.Next()
		if err != nil {
			return names
		}
		names = append(names, hdr.Name)
	}
}

// --- Runs. ------------------------------------------------------------------

// play starts runs until the PR is closed and nothing wakes the workflow. A
// webhook or a reconcile pass that finds no run starts one (SignalWithStart).
func (w *reviewWorld) play() {
	w.sends("pull_request", "opened", w.head)
	for w.violation == "" {
		switch {
		case len(w.wire) > 0:
			sig := w.wire[0]
			w.wire = w.wire[1:]
			w.run(sig)
		case w.state != "closed":
			w.clock = w.nextTick()
			w.run(w.reconciles())
		default:
			return
		}
	}
}

// run executes one run, also across ContinueAsNew.
func (w *reviewWorld) run(sig workflows.PRHeadSignal) {
	client := &http.Client{Transport: w}
	github := &review.HTTPGitHubClient{BaseURL: "http://github", LineCommentURL: "http://broker/lines", HTTPClient: client}
	in := workflows.PRReviewInput{
		Owner: worldOwner, Repo: worldRepo, PRNumber: worldPRNumber, HeadSHA: sig.HeadSHA, Closed: sig.Closed,
		// The test environment gives each run the same ID. This keeps the IDs of
		// its turns apart.
		ReviewRounds: w.started["PrepareReview"],
	}
	first := func() { w.signal(sig) }
	w.open, w.worked, w.news, w.knows = true, true, true, map[string]bool{sig.HeadSHA: true}
	for {
		env := w.newEnv(w.start)
		if w.factoryPR {
			env.SetDataConverter(converter.NewCodecDataConverter(converter.GetDefaultDataConverter(), privatePayloadCheck{w.t}))
		}
		env.RegisterWorkflow(workflows.PRReviewWorkflow)
		// Without spare quota the calls are the ones of a worker without a fallback,
		// so a seed keeps its trace.
		var fallback *review.CodexFallback
		if w.spare {
			fallback = &review.CodexFallback{Template: review.CodexFallbackTemplate, Model: "codex-model", Quota: w}
		}
		env.RegisterActivity(&review.ReviewApplyActivities{
			GitHubReader: github, GitHubWriter: github, Now: env.Now,
			GoalTracker:   &review.HTTPGoalTracker{BaseURL: "http://tracker", HTTPClient: client},
			Artifacts:     &review.HTTPArtifactsStore{BaseURL: "http://artifacts", HTTPClient: client},
			ModelVerifier: &review.HTTPModelVerifier{Endpoint: "http://verifier/verify", HTTPClient: client},
			ClaudeQuota:   w,
			CodexFallback: fallback,
			// Without a record the calls are the ones of a worker that looks for none.
			CandidateCIEnabled: w.records,
			ReviewerModel:      "model", ReviewerCLI: "claude",
			Policy: review.GatePolicy{
				ObserveModeLenses: w.observeLenses,
				HumanApprovers:    []string{worldPerson}, TrustedCommenters: []string{worldPerson},
				HumanGateLabels: []string{"hold"}, RequiredChecks: []string{"pr-checks"},
			},
		})
		env.SetOnTimerScheduledListener(func(_ string, d time.Duration) { w.waits(d) })
		env.SetOnActivityCompletedListener(w.completed)
		w.turn = ""
		w.step(0, func() { first(); w.ticks() })
		env.ExecuteWorkflow(workflows.PRReviewWorkflow, in)
		w.clock = env.Now()
		w.slotFreed("the run ends")
		var next *workflow.ContinueAsNewError
		err := env.GetWorkflowError()
		if !errors.As(err, &next) {
			w.open = false
			w.stops(err)
			return
		}
		w.note("run: continues as new")
		w.news = true // a run without a review reads the PR again
		in, first = workflows.PRReviewInput{}, func() {}
		if err := converter.GetDefaultDataConverter().FromPayloads(next.Input, &in); err != nil {
			w.t.Fatalf("continue-as-new input: %v", err)
		}
	}
}

// stops runs at the end of a run.
func (w *reviewWorld) stops(err error) {
	w.note("run: ends (error: %v)", err)
	w.settled("the run ended")
	clear(w.tried)
	maps.DeleteFunc(w.truth, func(_ string, t *worldTurn) bool { return !t.stored })
	if w.ends++; w.onEnd != nil {
		w.onEnd(w.ends)
	}
}

// start runs before each attempt of an activity.
func (w *reviewWorld) start(name string, attempt int) {
	w.act, w.attempt, w.read = name, attempt, worldRead{}
	w.idle, w.worked = false, true
	if name == "PrepareReview" {
		w.unfound = true
	}
	if w.dark {
		w.quiet = 0
	}
	if attempt > 1 {
		return
	}
	if name == "PrepareReview" {
		w.slotFreed("the run starts a round")
		if !w.news && w.quiet > 1 && w.done() {
			w.broken("IdleIsCheap: the run reads the PR again, and nothing changed")
		}
		w.excused, w.news = false, false
	}
	if w.starts++; w.starts == worldMaxReviewStarts {
		w.broken("CheckCatchesUp: %d activities started, and the run goes on", w.starts)
		w.env.CancelWorkflow()
	}
}

// waits runs when the run starts a timer.
func (w *reviewWorld) waits(d time.Duration) {
	w.timer++
	timer := w.timer
	w.idle = d > worldRetry
	w.step(0, func() {
		if w.idle && timer == w.timer {
			w.rests()
		}
	})
}

// rests runs when the run waits for the next signal, and none is on the way to
// it.
func (w *reviewWorld) rests() {
	w.slotFreed("the run rests")
	w.settled("the run rests")
	if w.worked {
		w.worked = false
		w.note("run: rests")
		if w.idles++; w.onIdle != nil && w.onIdle(w.idles) {
			return
		}
	}
	w.goesOn()
}

// goesOn is what happens when nobody acts: the webhooks arrive, CI passes, and
// the PR closes after 3 quiet reconcile passes, or after 18 without a report.
func (w *reviewWorld) goesOn() {
	switch {
	case len(w.wire) > 0:
		w.arrives(0)
	case w.state == "closed":
	case w.state == "draft":
		w.readies()
	case !w.green[w.head]:
		w.passes()
	case w.quiet >= 18 || w.quiet >= 3 && w.shows() != review.VerdictNoReport:
		w.how = w.closing
		w.closes()
		w.how = ""
	}
}

func (w *reviewWorld) slotFreed(when string) {
	if w.last != nil {
		w.broken("SlotFreed: %s, and the turn has its slot", when)
	}
}

// settled checks IdleIsCurrent: when no webhook is on the way and the run heard
// of each change, then the check is right.
func (w *reviewWorld) settled(when string) {
	if len(w.wire) > 0 || w.unheard || w.waitsForQuota() {
		return
	}
	// CI can start again after a stored code review. The old check stays
	// while the next goal turn waits for CI.
	if w.state == "open" && !w.green[w.head] && w.needsGoal() && w.truth[w.goalInput()] == nil {
		return
	}
	switch got, want := w.shows(), w.verdict(); {
	case w.state == "closed" && w.open:
		w.broken("IdleIsCurrent: %s, and the PR is closed", when)
	case w.state == "open" && got != want:
		w.broken("IdleIsCurrent: %s, and the check says %q, not %q", when, got, want)
	case w.state == "open" && got != "nothing" && got != w.told:
		w.broken("IdleIsCurrent: %s, and the check says %q, but the work item heard %q", when, got, w.told)
	case w.group != "" && !w.missed && w.conclusion(w.group) != w.conclusion(w.head):
		w.broken("IdleIsCurrent: %s, and the merge group has %q, not %q", when, w.conclusion(w.group), w.conclusion(w.head))
	}
}

func (w *reviewWorld) lastCheck(sha string) *review.CheckRun {
	for i := len(w.checks) - 1; i >= 0; i-- {
		if w.checks[i].HeadSHA == sha {
			return &w.checks[i]
		}
	}
	return &review.CheckRun{}
}

func (w *reviewWorld) conclusion(sha string) string { return w.lastCheck(sha).Conclusion }

// shows is the verdict of the check on the head.
func (w *reviewWorld) shows() string {
	if run := w.lastCheck(w.head); run.ID != 0 {
		return review.CheckVerdict(run)
	}
	return "nothing"
}

// done says that the check is right until a person or the queue does something.
// After a turn without a report, the run reads the PR again for the next one,
// also when the PR is a draft by then or has another input.
func (w *reviewWorld) done() bool {
	if w.awaitsChecks() {
		return false
	}
	verdict := w.verdict()
	return w.state == "draft" && len(w.tried) == 0 ||
		w.shows() == verdict && verdict != "nothing" && verdict != review.VerdictWaitingCI && verdict != review.VerdictNoReport
}

// held says that the PR needs a person now.
func (w *reviewWorld) held() bool {
	return (w.label || w.weak[w.head] != "") && w.approved != w.head
}

// hears is the work item of the PR. A signal to a closed run fails, and that
// must change nothing for the review.
func (w *reviewWorld) hears(workflowID, signalName string, arg any) error {
	sig, ok := arg.(workflows.WorkItemDeliverySignal)
	if !ok || workflowID != "wi/homelab/HOME/HOME-4000" || signalName != workflows.SignalWorkItemDeliveryEvent || sig.PRNumber != 0 {
		w.broken("the run sends %q with %+v to %s", signalName, arg, workflowID)
	}
	w.told = sig.Summary
	if len(w.checks)%2 == 0 {
		return errors.New("no open run")
	}
	return nil
}

// awaitsChecks says that no turn can start: CI did not pass the head, and the run
// found no record of it.
func (w *reviewWorld) awaitsChecks() bool {
	return w.truth[w.input()] == nil && !w.green[w.head] && (!w.attested[w.head] || w.unfound)
}

// verdict is what the review, the holds and CI say now. A head that did not pass
// CI gets no review without a CI record. A head with a record can have a check of
// an earlier input when the last lookup failed. That check does not pass.
func (w *reviewWorld) verdict() string {
	t := w.truth[w.input()]
	switch {
	case w.awaitsChecks() && w.attested[w.head] && w.shows() != review.VerdictApproved:
		return w.shows()
	case w.awaitsChecks():
		return "nothing"
	case t == nil && len(w.tried[w.input()]) >= worldTries:
		return review.VerdictNoReport
	case t == nil:
		return "the review of " + w.input()
	case w.needsGoal() && w.truth[w.goalInput()] == nil:
		if len(w.tried[w.goalInput()]) >= worldTries {
			return review.VerdictNoReport
		}
		return "a goal review"
	case !t.clean() || w.goalBlocks():
		return review.VerdictChangesRequested
	case w.held():
		return review.VerdictWaitingHumanGate
	case !w.green[w.head]:
		return review.VerdictWaitingCI
	}
	return review.VerdictApproved
}

// privatePayloadCheck inspects the encoded Temporal payloads, including
// activity arguments and results, signals and continue-as-new state.
type privatePayloadCheck struct{ t testing.TB }

func (c privatePayloadCheck) Encode(payloads []*commonpb.Payload) ([]*commonpb.Payload, error) {
	for _, p := range payloads {
		if bytes.Contains(p.Data, []byte(worldPrivate)) {
			c.t.Error("private issue or answer in a Temporal payload")
		}
	}
	return payloads, nil
}

func (c privatePayloadCheck) Decode(payloads []*commonpb.Payload) ([]*commonpb.Payload, error) {
	return c.Encode(payloads)
}
