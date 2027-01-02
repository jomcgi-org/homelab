package clusterop_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/clusterop"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/conflict"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
)

const gib = 1 << 30

const (
	reviewApp = "jomcgi-factory-review"
	marker    = "<!-- factory-capacity-v1 -->"
	manifest  = "apps/`web`/values.yaml"
)

// github is one pull request with its checks and comments.
type github struct {
	review.GitHubReader
	review.GitHubWriter
	pr            review.PullRequest
	files         []review.PullRequestFile
	before, after string // the text of each file
	checks        []review.CheckRun
	comments      []review.Comment
	reviews       []review.PullRequestReview
	activity      []review.RefActivity
	sharedHead    bool

	writeErr error
	// loses makes the next writes of the capacity review succeed without an answer.
	loses bool
	// fails names a method that fails.
	fails                   string
	checkWrites, textWrites int
}

var errGitHub = errors.New("HTTP 502")

func (g *github) fail(method string) error {
	if g.fails == method {
		return errGitHub
	}
	return nil
}

func (g *github) GetPullRequest(context.Context, string, string, int) (*review.PullRequest, error) {
	pr := g.pr
	return &pr, nil
}

func (g *github) ListPullRequestFiles(context.Context, string, string, int) ([]review.PullRequestFile, error) {
	return g.files, g.fail("files")
}

func (g *github) ListPullRequestComments(context.Context, string, string, int) ([]review.Comment, error) {
	return slices.Clone(g.comments), g.fail("comments")
}

func (g *github) ListPullRequestReviews(context.Context, string, string, int) ([]review.PullRequestReview, error) {
	return g.reviews, g.fail("reviews")
}

func (g *github) ListPullRequestCommits(context.Context, string, string, int, string) ([]review.Commit, error) {
	return nil, nil
}

func (g *github) ListCheckRuns(context.Context, string, string, string) ([]review.CheckRun, error) {
	return slices.Clone(g.checks), g.fail("checks")
}

func (g *github) CompareCommits(context.Context, string, string, string, string) (*review.CommitComparison, error) {
	return &review.CommitComparison{MergeBase: "mb"}, g.fail("compare")
}

func (g *github) GetCommitTree(context.Context, string, string, string) (string, error) {
	return "tree", nil
}

func (g *github) GetFileContent(_ context.Context, _, _, path, ref string) ([]byte, error) {
	if path == "REVIEW.md" || path == "AGENTS.md" {
		return []byte("rules"), nil
	}
	if path == manifest {
		switch ref {
		case "mb":
			return []byte(g.before), g.fail("content")
		case g.pr.HeadSHA:
			return []byte(g.after), g.fail("content")
		}
	}
	return nil, http.ErrMissingFile
}

func (g *github) ListHeadRefActivity(context.Context, string, string, string) ([]review.RefActivity, error) {
	return g.activity, g.fail("activity")
}

func (g *github) ListOpenPRsForHead(context.Context, string, string, string) ([]int, error) {
	if g.sharedHead {
		return []int{g.pr.Number, g.pr.Number + 1}, nil
	}
	return []int{g.pr.Number}, nil
}

func (g *github) CreateCheckRun(_ context.Context, _, _ string, req review.CheckRunWrite) (*review.CheckRun, error) {
	capacity := req.Name == clusterop.CheckName
	if g.writeErr != nil && capacity {
		return nil, g.writeErr
	}
	g.checks = append(g.checks, review.CheckRun{
		ID: int64(len(g.checks) + 1), Name: req.Name, HeadSHA: req.HeadSHA, Status: req.Status, Conclusion: req.Conclusion, Title: req.Title, Summary: req.Summary,
		AppSlug: reviewApp, ExternalID: req.ExternalID,
	})
	if capacity {
		g.checkWrites++
		if g.loses {
			return nil, errGitHub
		}
	}
	return &g.checks[len(g.checks)-1], nil
}

func (g *github) PublishLineComments(context.Context, string, string, int, string, []review.LineComment) ([]review.LineCommentResult, error) {
	return nil, nil
}

func (g *github) UpsertReviewComment(_ context.Context, _, _ string, _ int, req review.CommentWrite) (int64, error) {
	if req.Marker == marker {
		g.textWrites++
		if g.loses {
			defer func() { g.loses = false }()
		}
	}
	lost := req.Marker == marker && g.loses
	id := int64(0)
	for i, c := range g.comments {
		if strings.HasPrefix(c.Body, req.Marker) && c.Author == reviewApp+"[bot]" {
			g.comments[i].Body, id = req.Body, c.ID
		}
	}
	if id == 0 {
		id = int64(len(g.comments) + 1)
		g.comments = append(g.comments, review.Comment{ID: id, Author: reviewApp + "[bot]", Body: req.Body})
	}
	if lost {
		return 0, errGitHub
	}
	return id, nil
}

// last is the newest check of the review App with a name.
func (g *github) last(name string) (out review.CheckRun, count int) {
	for _, c := range g.checks {
		if c.Name == name && c.AppSlug == reviewApp {
			out, count = c, count+1
		}
	}
	return out, count
}

func (g *github) comment() string {
	for _, c := range g.comments {
		if strings.HasPrefix(c.Body, marker) && c.Author == reviewApp+"[bot]" {
			return c.Body
		}
	}
	return ""
}

// store has one stored review without findings.
type store struct{ candidate *review.CandidateReview }

func (s *store) GetBlob(context.Context, string, string) ([]byte, error) {
	return nil, errors.New("none")
}

func (s *store) PutInput(context.Context, string, string, []byte, string) (activities.InputRef, error) {
	return activities.InputRef{}, nil
}

func (s *store) PutBlob(context.Context, string, string, []byte, string) (string, error) {
	return "", nil
}

func (s *store) FetchCandidate(context.Context, string) (*review.CandidateReview, bool, error) {
	return s.candidate, s.candidate != nil, nil
}
func (s *store) SaveCandidate(context.Context, review.CandidateReview) error { return nil }
func (s *store) RecordShadowDiff(context.Context, review.ShadowDiffRecord) (string, error) {
	return "", nil
}

func (s *store) FetchCandidateCI(context.Context, review.CandidateCIKey) (*review.CandidateCI, bool, error) {
	return nil, false, nil
}

// prom answers as one node does. down makes each query fail, and without makes
// the ones with that text empty.
type prom struct {
	level   float64
	down    bool
	without string
	queries int
}

func (p *prom) Query(_ context.Context, promql string) ([]clusterop.Sample, error) {
	p.queries++
	if p.down {
		return nil, errors.New("down")
	}
	if strings.Contains(promql, "ratio > ") || p.without != "" && strings.Contains(promql, p.without) {
		return nil, nil
	}
	row := func(v float64, labels map[string]string) []clusterop.Sample {
		return []clusterop.Sample{{Labels: labels, Value: v}}
	}
	node := map[string]string{"node": "host-a", "resource": "memory"}
	cpu := row(1, map[string]string{"node": "host-a", "resource": "cpu"})[0]
	switch {
	case strings.Contains(promql, "kube_node_info"):
		return row(1, node), nil
	case strings.Contains(promql, "kube_node_status_allocatable"):
		cpu.Value = 16
		return append(row(100*gib, node), cpu), nil
	case strings.Contains(promql, "machine_memory_bytes"):
		return row(100*gib, node), nil
	case strings.Contains(promql, "cluster_pressure_bucket_quota_ratio"):
		return row(.4, map[string]string{"bucket": "cache"}), nil
	case strings.Contains(promql, "node:root_filesystem_usage:ratio"):
		return row(.4, node), nil
	case strings.Contains(promql, "container_fs_limit_bytes"):
		return row(1000*gib, node), nil
	case strings.Contains(promql, "node_memory_working_set_bytes"), strings.HasPrefix(promql, "sum by (node, resource)"):
		return append(row(40*gib, node), cpu), nil
	case strings.Contains(promql, "kube_node_spec_unschedulable"), strings.Contains(promql, "DiskPressure"):
		return row(0, node), nil
	case promql == "cluster_pressure_level":
		return row(p.level, nil), nil
	case strings.Contains(promql, "pod_memory_working_set_bytes"):
		return row(2*gib, map[string]string{"node": "host-a", "namespace": "factory", "created_by_kind": "StatefulSet", "created_by_name": "pilot", "priority_class": "factory-elastic"}), nil
	}
	return nil, nil
}

// intents is the record of factory-artifacts. An intent ID is there once.
type intents struct {
	byKey map[string][]author.WriteIntentRecord
	now   func() time.Time
	err   error
}

func (i *intents) GetWorkItemState(_ context.Context, key string) (author.WorkItemStateRecord, error) {
	if i.err != nil {
		return author.WorkItemStateRecord{}, i.err
	}
	if i.byKey[key] == nil {
		return author.WorkItemStateRecord{}, conflict.ErrNotFound
	}
	return author.WorkItemStateRecord{Intents: slices.Clone(i.byKey[key])}, nil
}

func (i *intents) ReserveWriteIntent(_ context.Context, key string, req author.ReserveIntentRequest) (author.WriteIntentRecord, bool, error) {
	if i.err != nil {
		return author.WriteIntentRecord{}, false, i.err
	}
	for _, r := range i.byKey[key] {
		if r.IntentID == req.IntentID {
			if r.PayloadDigest != req.PayloadDigest || r.ActionKind != req.ActionKind {
				return r, false, conflict.NewConflictError(errors.New("another payload"))
			}
			return r, false, nil
		}
	}
	r := author.WriteIntentRecord{IntentID: req.IntentID, WorkItemKey: key, ActionKind: req.ActionKind, PayloadDigest: req.PayloadDigest, Status: author.IntentStatusReserved, CreatedAt: i.now()}
	if i.byKey == nil {
		i.byKey = map[string][]author.WriteIntentRecord{}
	}
	i.byKey[key] = append(i.byKey[key], r)
	return r, true, nil
}

func (i *intents) SettleWriteIntent(_ context.Context, key, id string, req author.SettleIntentRequest) (author.WriteIntentRecord, error) {
	for n, r := range i.byKey[key] {
		if r.IntentID == id {
			i.byKey[key][n].Status, i.byKey[key][n].ExternalID = req.Status, req.ExternalID
			return i.byKey[key][n], nil
		}
	}
	return author.WriteIntentRecord{}, conflict.ErrNotFound
}

// open is the number of intents that are neither settled nor aborted.
func (i *intents) open() (n int) {
	for _, records := range i.byKey {
		for _, r := range records {
			if r.Status == author.IntentStatusReserved {
				n++
			}
		}
	}
	return n
}

// The pods of the values file. The change doubles the memory of each.
const podValues = "image: {tag: a}\nreplicas: 2\nresources:\n  requests:\n    cpu: 10m\n    memory: 1Gi\n"

type fixture struct {
	gh      *github
	p       *prom
	intents *intents
	now     time.Time
	rev     *clusterop.PRReviewer
	reg     *prometheus.Registry
	in      review.VerifyAndPublishInput
}

// newFixture is a pull request with a complete code review that has no findings.
// The cluster has pressure, so it has no room.
func newFixture(t *testing.T, enforce bool) *fixture {
	t.Helper()
	gh := &github{
		pr: review.PullRequest{
			Number: 7, Title: "feat: x", State: "open", Author: "jomcgi-factory[bot]", AuthorApp: "jomcgi-factory[bot]",
			BaseRef: "main", BaseSHA: "base", HeadRef: "feat/x", HeadSHA: "head", HeadRepo: "o/r",
		},
		// GitHub gives no diff of a large file.
		files:  []review.PullRequestFile{{Path: manifest, Status: "modified", SHA: "blob", Additions: 1, Deletions: 1}},
		before: podValues, after: strings.Replace(podValues, "1Gi", "2Gi", 1),
		checks: []review.CheckRun{{ID: 1, Name: "pr-checks", HeadSHA: "head", Status: "completed", Conclusion: review.ConclusionSuccess, AppSlug: "github-actions"}},
	}
	f := &fixture{gh: gh, p: &prom{level: 1}, now: time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC), reg: prometheus.NewRegistry()}
	now := func() time.Time { return f.now }
	f.intents = &intents{now: now}
	st := &store{}
	f.rev = &clusterop.PRReviewer{
		ReviewApplyActivities: &review.ReviewApplyActivities{
			GitHubReader: gh, GitHubWriter: gh, Artifacts: st,
			Policy: review.GatePolicy{HumanApprovers: []string{"jomcgi"}, TrustedCommenters: []string{"jomcgi"}, RequiredChecks: []string{"pr-checks"}},
		},
		Enforce: enforce, Querier: f.p, Intents: f.intents, Metrics: clusterop.NewReviewMetrics(f.reg), Now: now,
	}
	f.prepare(t, st)
	return f
}

// prepare stores a review of the present head.
func (f *fixture) prepare(t *testing.T, st *store) {
	t.Helper()
	prep, err := f.rev.PrepareReview(t.Context(), review.PrepareReviewInput{Owner: "o", Repo: "r", PRNumber: 7, TurnID: "t"})
	if err != nil {
		t.Fatal(err)
	}
	head := f.gh.pr.HeadSHA
	st.candidate = &review.CandidateReview{
		CandidateID: "t", BasisHash: prep.BasisHash, Repository: "o/r", AuthorApp: cmp.Or(f.gh.pr.AuthorApp, f.gh.pr.Author), Branch: "feat/x", CommitSHA: head,
		TreeSHA: "tree", MergeBase: "mb", RulesDigest: prep.RulesDigest, InvariantDigest: prep.InvariantBaseDigest, CoverageComplete: true,
	}
	f.in = review.VerifyAndPublishInput{
		Owner: "o", Repo: "r", PRNumber: 7, ExpectedHeadSHA: head, TurnID: "t2", BasisHash: prep.BasisHash,
		RulesDigest: prep.RulesDigest, InvariantBaseDigest: prep.InvariantBaseDigest, ReviewerModel: prep.ReviewerModel, ReviewerCLI: prep.ReviewerCLI, CandidateReused: true,
	}
}

// push makes a new head with its own text.
func (f *fixture) push(t *testing.T, head, after string) {
	t.Helper()
	f.gh.pr.HeadSHA, f.gh.after = head, after
	f.gh.checks = append(f.gh.checks, review.CheckRun{ID: int64(len(f.gh.checks) + 1), Name: "pr-checks", HeadSHA: head, Status: "completed", Conclusion: review.ConclusionSuccess, AppSlug: "github-actions"})
	f.prepare(t, f.rev.Artifacts.(*store))
}

// fails runs a publish that must be an error, and with no check that passes.
func (f *fixture) fails(t *testing.T) {
	t.Helper()
	got, err := f.rev.VerifyAndPublishReview(t.Context(), f.in)
	gate, count := f.gh.last(review.DefaultCheckName)
	if err == nil || got.Verdict != "" || count != 0 {
		t.Errorf("got %+v, %v and the check %+v", got, err, gate)
	}
}

func (f *fixture) publish(t *testing.T, want string) review.VerifyAndPublishResult {
	t.Helper()
	got, err := f.rev.VerifyAndPublishReview(t.Context(), f.in)
	if err != nil || got.Verdict != want {
		t.Fatalf("got %+v, %v, want %s", got, err, want)
	}
	return got
}

func TestObserveModeBlocksNothing(t *testing.T) {
	f := newFixture(t, false)
	f.publish(t, review.VerdictApproved)
	check, _ := f.gh.last(clusterop.CheckName)
	if check.Conclusion != "neutral" || !strings.HasPrefix(check.Title, "Observe mode: ") {
		t.Errorf("got the check %+v", check)
	}
	text := f.gh.comment()
	for _, want := range []string{
		"Observe mode: this does not block the merge.", "pressure level is 1", "1. Scale to zero `factory/pilot` (Tier 5, 2.0 GiB memory", "(Recommended)", "apps/?web?/values.yaml",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in\n%s", want, text)
		}
	}
	// A page that everybody can read names no node.
	if strings.Contains(text, "host-a") {
		t.Errorf("the comment names a node:\n%s", text)
	}

	// A second publish of the head is no second observation.
	queries := f.p.queries
	f.publish(t, review.VerdictApproved)
	if _, count := f.gh.last(clusterop.CheckName); count != 1 || f.p.queries != queries {
		t.Errorf("got %d checks and %d more queries", count, f.p.queries-queries)
	}
	if err := testutil.GatherAndCompare(f.reg, strings.NewReader(`
# HELP factory_v2_capacity_review_prs_total Pull requests with a capacity review that had data. The observe mode needs 10.
# TYPE factory_v2_capacity_review_prs_total counter
factory_v2_capacity_review_prs_total{mode="observe"} 1
# HELP factory_v2_capacity_reviews_total Capacity reviews of pull request heads, by mode and outcome.
# TYPE factory_v2_capacity_reviews_total counter
factory_v2_capacity_reviews_total{mode="observe",outcome="would_block"} 1
`)); err != nil {
		t.Error(err)
	}
}

func TestPullRequestsWithoutACapacityReview(t *testing.T) {
	for name, change := range map[string]func(*fixture){
		"no trigger":    func(f *fixture) { f.gh.after = strings.Replace(podValues, "tag: a", "tag: b", 1) },
		"no manifest":   func(f *fixture) { f.gh.files[0].Path = "main.go" },
		"gate only":     func(f *fixture) { f.in.GateOnly = true },
		"shadow mode":   func(f *fixture) { f.in.ShadowMode = true },
		"an older head": func(f *fixture) { f.gh.pr.HeadSHA = "new" },
	} {
		for _, enforce := range []bool{false, true} {
			f := newFixture(t, enforce)
			change(f)
			if _, err := f.rev.VerifyAndPublishReview(t.Context(), f.in); err != nil {
				t.Fatal(name, err)
			}
			if _, count := f.gh.last(clusterop.CheckName); count != 0 || f.p.queries != 0 || f.gh.comment() != "" {
				t.Errorf("%s: got %d checks, %d queries and the comment %q", name, count, f.p.queries, f.gh.comment())
			}
		}
	}
}

// Each of these leaves the review without an answer.
var missing = map[string]func(*fixture){
	"Prometheus is down":      func(f *fixture) { f.p.down = true },
	"no nodes":                func(f *fixture) { f.p.without = "kube_node_info" },
	"no p95 memory":           func(f *fixture) { f.p.without = "node_memory_working_set_bytes" },
	"no allocatable":          func(f *fixture) { f.p.without = "kube_node_status_allocatable" },
	"no requests":             func(f *fixture) { f.p.without = "sum by (node, resource)" },
	"no pressure level":       func(f *fixture) { f.p.without = "cluster_pressure_level" },
	"a demand without a size": func(f *fixture) { f.gh.after = strings.Replace(podValues, "1Gi", "{{ .Values.memory }}", 1) },
	"a file without its text": func(f *fixture) { f.gh.after = "" },
}

// Each of these is an error of a service, and the activity can try again.
var broken = map[string]func(*fixture){
	"no list of the files":    func(f *fixture) { f.gh.fails = "files" },
	"no merge base":           func(f *fixture) { f.gh.fails = "compare" },
	"no text of a file":       func(f *fixture) { f.gh.fails = "content" },
	"no list of the checks":   func(f *fixture) { f.gh.fails = "checks" },
	"no list of the reviews":  func(f *fixture) { f.gh.fails = "reviews" },
	"no list of the comments": func(f *fixture) { f.gh.fails = "comments" },
	"no write":                func(f *fixture) { f.gh.writeErr = errors.New("HTTP 403") },
	"no write intents":        func(f *fixture) { f.intents.err = errors.New("HTTP 500") },
	"no Prometheus client":    func(f *fixture) { f.rev.Querier = nil },
	"no intent client":        func(f *fixture) { f.rev.Intents = nil },
}

func TestObserveModeIgnoresMissingEvidence(t *testing.T) {
	for name, change := range missing {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, false)
			f.p.level = 0
			change(f)
			f.publish(t, review.VerdictApproved)
			check, _ := f.gh.last(clusterop.CheckName)
			if check.Conclusion != "neutral" || !strings.Contains(check.Title, "no complete answer") || strings.Contains(f.gh.comment(), "has room") {
				t.Errorf("got %+v and\n%s", check, f.gh.comment())
			}
		})
	}
	for name, change := range broken {
		t.Run(name, func(t *testing.T) {
			// The code review itself also reads some of these.
			if f := newFixture(t, false); f.codeReviewNeeds(change) {
				return
			}
			f := newFixture(t, false)
			change(f)
			f.publish(t, review.VerdictApproved)
		})
	}
}

// codeReviewNeeds says if the publisher fails without any capacity review.
func (f *fixture) codeReviewNeeds(change func(*fixture)) bool {
	change(f)
	_, err := f.rev.ReviewApplyActivities.VerifyAndPublishReview(context.Background(), f.in)
	return err != nil
}

func TestEnforceModeFailsClosed(t *testing.T) {
	for name, change := range missing {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, true)
			f.p.level = 0
			change(f)
			f.publish(t, review.VerdictWaitingCI)
			check, _ := f.gh.last(clusterop.CheckName)
			gate, _ := f.gh.last(review.DefaultCheckName)
			if check.Conclusion != review.ConclusionFailure || gate.Conclusion == review.ConclusionSuccess || !strings.Contains(check.Title, "no complete answer") || strings.Contains(check.Summary, "has room") {
				t.Errorf("got %+v and %+v", check, gate)
			}
		})
	}
	for name, change := range broken {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, true)
			change(f)
			f.fails(t)
		})
	}
}

// The check runs of other Apps and the commit statuses do not count, also with a
// higher ID.
func TestForeignChecksChangeNothing(t *testing.T) {
	title := "The cluster has room for this pull request"
	for name, c := range map[string]review.CheckRun{
		"another App":     {AppSlug: "other-app", HeadSHA: "head"},
		"GitHub Actions":  {AppSlug: "github-actions", HeadSHA: "head"},
		"no App":          {HeadSHA: "head"},
		"a commit status": {AppSlug: reviewApp, HeadSHA: "head", IsStatus: true},
		"another head":    {AppSlug: reviewApp, HeadSHA: "old"},
	} {
		c.ID, c.Name, c.Status, c.Title = 900, clusterop.CheckName, "completed", title
		for _, conclusion := range []string{review.ConclusionSuccess, "neutral"} {
			c.Conclusion = conclusion
			f := newFixture(t, true)
			f.gh.checks = append(f.gh.checks, c)
			f.publish(t, review.VerdictWaitingCI)
			if f.gh.checkWrites != 1 {
				t.Errorf("%s: enforce wrote %d checks", name, f.gh.checkWrites)
			}

			f = newFixture(t, false)
			c.Title = "Observe mode: the cluster has room for this pull request"
			f.gh.checks = append(f.gh.checks, c)
			f.publish(t, review.VerdictApproved)
			if f.gh.checkWrites != 1 || f.gh.comment() == "" {
				t.Errorf("%s: observe wrote %d checks and the comment %q", name, f.gh.checkWrites, f.gh.comment())
			}
			c.Title = title
		}
	}

	// The comment of another author stays as it is.
	f := newFixture(t, false)
	f.gh.comments = []review.Comment{{ID: 1, Author: "mallory", Body: marker + "\nroom"}}
	f.publish(t, review.VerdictApproved)
	if f.gh.comments[0].Body != marker+"\nroom" || f.gh.comment() == "" {
		t.Errorf("got %+v", f.gh.comments)
	}
}

// GitHub took a write, and its answer was lost.
func TestARetryWritesNothingTwice(t *testing.T) {
	f := newFixture(t, true)
	f.gh.loses = true
	f.fails(t) // the comment
	if f.gh.textWrites != 1 || f.intents.open() != 1 {
		t.Fatalf("got %d comments and %d open intents", f.gh.textWrites, f.intents.open())
	}
	f.publish(t, review.VerdictWaitingCI)
	f.publish(t, review.VerdictWaitingCI)
	if f.gh.textWrites != 1 || f.gh.checkWrites != 1 || f.intents.open() != 0 {
		t.Errorf("got %d comments, %d checks and %d open intents", f.gh.textWrites, f.gh.checkWrites, f.intents.open())
	}

	f = newFixture(t, true)
	f.gh.comments = nil
	lose := &loseChecks{github: f.gh}
	f.rev.GitHubWriter = lose
	f.fails(t)
	f.rev.GitHubWriter = f.gh
	f.publish(t, review.VerdictWaitingCI)
	if f.gh.textWrites != 1 || f.gh.checkWrites != 1 || f.intents.open() != 0 {
		t.Errorf("a lost check: got %d comments, %d checks and %d open intents", f.gh.textWrites, f.gh.checkWrites, f.intents.open())
	}
}

// loseChecks writes each capacity check and gives an error.
type loseChecks struct{ *github }

func (l *loseChecks) CreateCheckRun(ctx context.Context, owner, repo string, req review.CheckRunWrite) (*review.CheckRun, error) {
	run, err := l.github.CreateCheckRun(ctx, owner, repo, req)
	if req.Name == clusterop.CheckName && err == nil {
		return nil, errGitHub
	}
	return run, err
}

// A second attempt starts while the first one is between its intent and its write.
func TestConcurrentAttemptsWriteOnce(t *testing.T) {
	f := newFixture(t, true)
	second := &racingWriter{github: f.gh, t: t, f: f}
	f.rev.GitHubWriter = second
	f.publish(t, review.VerdictWaitingCI)
	if !second.raced || f.gh.textWrites != 1 || f.gh.checkWrites != 1 {
		t.Errorf("got %d comments and %d checks", f.gh.textWrites, f.gh.checkWrites)
	}
}

type racingWriter struct {
	*github
	t     *testing.T
	f     *fixture
	raced bool
}

func (r *racingWriter) UpsertReviewComment(ctx context.Context, owner, repo string, pr int, req review.CommentWrite) (int64, error) {
	if req.Marker == marker && !r.raced {
		r.raced = true
		r.f.fails(r.t)
	}
	return r.github.UpsertReviewComment(ctx, owner, repo, pr, req)
}

// The first owner ended before its write, so a later attempt must write.
func TestAnEndedAttemptIsWrittenAfterItsLease(t *testing.T) {
	f := newFixture(t, true)
	f.rev.GitHubWriter = &dropComments{github: f.gh}
	f.fails(t)
	f.rev.GitHubWriter = f.gh
	f.fails(t) // the first owner can still write
	if f.gh.textWrites != 0 {
		t.Fatalf("got %d comments", f.gh.textWrites)
	}
	f.now = f.now.Add(3 * time.Minute)
	f.publish(t, review.VerdictWaitingCI)
	if f.gh.textWrites != 1 || f.intents.open() != 0 {
		t.Errorf("got %d comments and %d open intents", f.gh.textWrites, f.intents.open())
	}
}

// dropComments writes no capacity comment. refused is the answer of GitHub that
// says so.
type dropComments struct {
	*github
	refused bool
}

func (d *dropComments) UpsertReviewComment(ctx context.Context, owner, repo string, pr int, req review.CommentWrite) (int64, error) {
	if req.Marker != marker {
		return d.github.UpsertReviewComment(ctx, owner, repo, pr, req)
	}
	if d.refused {
		return 0, conflict.WrapHTTPStatus(http.StatusUnprocessableEntity, "GitHub", "no")
	}
	return 0, errGitHub
}

func TestARefusedWriteNeedsNoLease(t *testing.T) {
	f := newFixture(t, true)
	f.rev.GitHubWriter = &dropComments{github: f.gh, refused: true}
	f.fails(t)
	f.rev.GitHubWriter = f.gh
	f.publish(t, review.VerdictWaitingCI)
	if f.gh.textWrites != 1 {
		t.Errorf("got %d comments", f.gh.textWrites)
	}
}

// A later head without a trigger must not keep the trade-off of an older one.
func TestALaterHeadSupersedesTheComment(t *testing.T) {
	for _, enforce := range []bool{false, true} {
		f := newFixture(t, enforce)
		if _, err := f.rev.VerifyAndPublishReview(t.Context(), f.in); err != nil || !strings.Contains(f.gh.comment(), "Add or drop") {
			t.Fatalf("got %v and\n%s", err, f.gh.comment())
		}
		f.push(t, "head2", strings.Replace(podValues, "tag: a", "tag: b", 1))
		f.publish(t, review.VerdictApproved)
		f.publish(t, review.VerdictApproved)
		if text := f.gh.comment(); !strings.Contains(text, "superseded") || !strings.Contains(text, "`head2`") || strings.Contains(text, "Add or drop") || f.gh.textWrites != 2 {
			t.Errorf("got %d writes and\n%s", f.gh.textWrites, text)
		}
		// The trade-off comes back with its trigger.
		f.push(t, "head3", strings.Replace(podValues, "1Gi", "2Gi", 1))
		if _, err := f.rev.VerifyAndPublishReview(t.Context(), f.in); err != nil || !strings.Contains(f.gh.comment(), "Add or drop") {
			t.Errorf("got %v and\n%s", err, f.gh.comment())
		}
	}
}

// A trade-off must end when the cluster has room again, and it can come back.
func TestEnforceModeFollowsTheCluster(t *testing.T) {
	f := newFixture(t, true)
	for i, level := range []float64{1, 0, 1, 0} {
		f.p.level = level
		want := review.VerdictApproved
		if level > 0 {
			want = review.VerdictWaitingCI
		}
		f.publish(t, want)
		if _, count := f.gh.last(clusterop.CheckName); count != i+1 || strings.Contains(f.gh.comment(), "has room for this") != (level == 0) {
			t.Errorf("step %d: got %d checks and\n%s", i, count, f.gh.comment())
		}
	}
}

func TestEnforceModeBlocksUntilTheClusterHasRoom(t *testing.T) {
	f := newFixture(t, true)
	f.publish(t, review.VerdictWaitingCI)
	check, _ := f.gh.last(clusterop.CheckName)
	gate, _ := f.gh.last(review.DefaultCheckName)
	if check.Conclusion != review.ConclusionFailure || gate.Conclusion == review.ConclusionSuccess || !strings.Contains(gate.Summary, clusterop.CheckName) {
		t.Errorf("got %+v and %+v", check, gate)
	}
	if !strings.Contains(f.gh.comment(), "This blocks the merge until") {
		t.Errorf("got\n%s", f.gh.comment())
	}

	// The same answer needs no second check.
	f.publish(t, review.VerdictWaitingCI)
	if _, count := f.gh.last(clusterop.CheckName); count != 1 {
		t.Errorf("got %d checks", count)
	}

	f.p.level = 0
	f.publish(t, review.VerdictApproved)
	if check, _ := f.gh.last(clusterop.CheckName); check.Conclusion != "neutral" || !strings.Contains(f.gh.comment(), "has room") {
		t.Errorf("got %+v and\n%s", check, f.gh.comment())
	}
}

func TestEnforceModeChecksAuthorship(t *testing.T) {
	maintainer := func(t *testing.T, held bool) *fixture {
		t.Helper()
		f := newFixture(t, true)
		f.gh.pr.Author, f.gh.pr.AuthorApp = "jomcgi", ""
		f.gh.activity = []review.RefActivity{{Ref: "refs/heads/feat/x", Type: "branch_creation", After: "head", ActorLogin: "jomcgi"}}
		f.rev.Policy.HumanGateLabels = []string{"hold"}
		if held {
			f.gh.pr.Labels = []string{"hold"}
		}
		f.prepare(t, f.rev.Artifacts.(*store))
		return f
	}
	t.Run("waiver without skipping the model review", func(t *testing.T) {
		f := maintainer(t, false)
		f.publish(t, review.VerdictApproved)
		check, _ := f.gh.last(clusterop.CheckName)
		if check.Conclusion != "neutral" || !strings.Contains(check.Summary, "This does not block the merge.") {
			t.Errorf("capacity check = %+v", check)
		}
		if err := testutil.GatherAndCompare(f.reg, strings.NewReader(`
# HELP factory_v2_capacity_reviews_total Capacity reviews of pull request heads, by mode and outcome.
# TYPE factory_v2_capacity_reviews_total counter
factory_v2_capacity_reviews_total{mode="enforce",outcome="would_block"} 1
`), "factory_v2_capacity_reviews_total"); err != nil {
			t.Error(err)
		}
	})
	t.Run("a hold needs approval", func(t *testing.T) {
		f := maintainer(t, true)
		f.publish(t, review.VerdictWaitingHumanGate)
		if check, _ := f.gh.last(clusterop.CheckName); check.Conclusion != review.ConclusionFailure {
			t.Errorf("capacity check = %+v", check)
		}
		f.gh.reviews = []review.PullRequestReview{{ID: 1, Author: "jomcgi", State: "APPROVED", CommitSHA: "head"}}
		f.publish(t, review.VerdictApproved)
	})
	t.Run("a shared head needs approval", func(t *testing.T) {
		f := maintainer(t, false)
		f.gh.sharedHead = true
		f.prepare(t, f.rev.Artifacts.(*store))
		f.publish(t, review.VerdictWaitingHumanGate)
		if check, _ := f.gh.last(clusterop.CheckName); check.Conclusion != review.ConclusionFailure {
			t.Errorf("capacity check = %+v", check)
		}
	})
	t.Run("evidence read fails", func(t *testing.T) {
		f := maintainer(t, false)
		f.gh.fails = "activity"
		f.fails(t)
		if f.gh.checkWrites != 0 || f.gh.textWrites != 0 {
			t.Error("capacity review published without authorship evidence")
		}
	})
}

func TestApprovalOfTheHeadEndsABlock(t *testing.T) {
	for commit, want := range map[string]string{"head": review.VerdictApproved, "old": review.VerdictWaitingCI} {
		f := newFixture(t, true)
		f.gh.reviews = []review.PullRequestReview{{ID: 1, Author: "jomcgi", State: "APPROVED", CommitSHA: commit}}
		f.publish(t, want)
	}
}

// A result must fit in the history of the workflow as before.
func TestResultHasNoCapacityText(t *testing.T) {
	f := newFixture(t, false)
	raw, err := json.Marshal(f.publish(t, review.VerdictApproved))
	if err != nil || strings.Contains(string(raw), "pilot") {
		t.Errorf("got %s, %v", raw, err)
	}
}

func TestCapacityReviewHonorsReviewScope(t *testing.T) {
	f := newFixture(t, true)
	f.rev.Policy.ReviewAuthors = []string{"other"}
	f.publish(t, review.VerdictSuperseded)
	if _, n := f.gh.last(clusterop.CheckName); n != 0 || f.gh.comment() != "" || f.p.queries != 0 {
		t.Fatal("capacity review ran for a PR outside the binding")
	}
	f.rev.Policy.ReviewAuthors = []string{f.gh.pr.Author}
	f.rev.Policy.MaxDiffLines = 1
	f.in.Split = true
	f.publish(t, review.VerdictChangesRequested)
	if _, n := f.gh.last(clusterop.CheckName); n != 0 || f.p.queries != 0 {
		t.Fatal("capacity review ran for a split")
	}
}
