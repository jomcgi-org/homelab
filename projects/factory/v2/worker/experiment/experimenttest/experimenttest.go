// Package experimenttest has a small optimization problem for the tests of the
// experiment activities and of ExperimentWorkflow. The repository has the file
// speed, which is the metric, and the explorers commit real Git bundles. The
// evaluator reads the committed files, as a benchmark does.
package experimenttest

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/v2/evaluation"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/author/featuretest"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/conflict"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/experiment"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
)

const (
	IssueKey     = "HOME-100"
	Area         = "projects/a"
	ContractPath = "projects/a/experiment.yaml"

	// SpeedFile has the value of the metric. A repository with BrokenFile fails
	// the check "model". FixtureFile is immutable.
	SpeedFile   = "projects/a/src/speed"
	RecallFile  = "projects/a/src/recall"
	BrokenFile  = "projects/a/src/broken"
	FixtureFile = "projects/a/src/fixture"
)

// Contract asks for a lower value of speed, which starts at 100.
const Contract = `schema: experiment_contract_v1
issue_key: HOME-100
target_area: projects/a
editable_paths:
  - projects/a/src/**
immutable_paths:
  - projects/a/src/fixture
correctness_gate:
  timeout_s: 60
  checks:
    - {name: unit, cmd: "true"}
    - {name: model, cmd: "test ! -e projects/a/src/broken"}
benchmark_gate:
  timeout_s: 60
  cmd: "cat projects/a/src/speed"
  metric: speed
  direction: min
  min_delta_pct: 5
  confirm_runs: 2
  target_value: 10
execution:
  max_parallel_explorers: 2
  max_trials: 8
  plateau_limit: 4
  max_wall_clock_h: 8
  budget_microdollars: 30000000
`

// ReplayPRs is the number of pull requests in one replay of ReplayContract.
const ReplayPRs = 4

// ReplayContract gives the edits of Contract for a broker_replay evaluator. The
// controller reads speed from broker-meter: each replay of a commit costs speed
// for each pull request.
func ReplayContract() []string {
	return []string{
		`    - {name: model, cmd: "test ! -e projects/a/src/broken"}`,
		`    - {name: model, cmd: "test ! -e projects/a/src/broken"}` + "\n" + `    - {name: replay, cmd: "gate stage-live"}`,
		`cmd: "cat projects/a/src/speed"`, `cmd: "gate stage-live"`,
		"  target_value: 10\n", "  guard_metrics: [{metric: false_blocks, max_regression_pct: 0}]\n",
		"  budget_microdollars: 30000000\n", `  budget_microdollars: 30000000
evaluator:
  mode: broker_replay
  model: claude-sonnet-5-6
  replay_budget_microdollars: 6000000
  meter_metric: speed
  unique_prs: 4
`,
	}
}

// HoldoutContract adds the last check to the replay in Gate 1.
func HoldoutContract() []string {
	edits := ReplayContract()
	edits[1] += "\n" + `    - {name: replay_holdout, cmd: "gate stage-holdout"}`
	edits[len(edits)-1] += "  holdout: {name: sample-v1, max_prs: 8}\n"
	return edits
}

// HoldoutPackage builds only a container for the fake evaluator. It contains
// no review data. The marker stands in for the payload of a Git bundle.
func HoldoutPackage(t testing.TB, marker string) []byte {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	add := func(name, data string) {
		t.Helper()
		if err := w.WriteHeader(&tar.Header{Name: name, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	add("package.json", `{"schema":"reviewer_replay_holdout_v1","max_control_false_blocks":0}`)
	add("cases.json", "[]")
	add("rubrics.json", "{}")
	add("replay-cases.bundle", "# v2 git bundle\n"+marker)
	var entries []string
	for i := 1; i <= 2; i++ {
		data := fmt.Sprintf(`{"pr":%d}`, i)
		add(fmt.Sprintf("fixtures/%d.json", i), data)
		entries = append(entries, fmt.Sprintf(`{"pr":%d,"file":"%d.json","sha256":"%x"}`, i, i, sha256.Sum256([]byte(data))))
	}
	add("fixtures/manifest.json", `{"schema":"reviewer_replay_fixture_v1","cases":[`+strings.Join(entries, ",")+`]}`)
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// Lab is the outside world of the experiment activities.
type Lab struct {
	t         testing.TB
	Dir       string // the repository, whose main is the baseline
	Artifacts *featuretest.Artifacts
	Objects   map[string][]byte // the ledger, by "<exp_id>/<name>"
	Turns     []string          // each evaluator turn that ran

	// GateExit is the exit code of the first check of each Gate 1.
	GateExit int
	// HoldoutExit affects only the final, private check.
	HoldoutExit int

	// Charge is broker-meter: it gets the cost of each replay. Artifacts.Settle
	// puts the cost in the grant of the turn.
	Charge func(turnID string, units uint64)

	// Fault can fail an evaluator turn.
	Fault func(turnID string) error
}

// New creates the repository with a contract, which is Contract after edits.
// Each edit is a pair: the old text and the new one.
func New(t testing.TB, edits ...string) *Lab {
	l := &Lab{t: t, Dir: t.TempDir(), Artifacts: featuretest.NewArtifacts(), Objects: map[string][]byte{}}
	contract := strings.NewReplacer(edits...).Replace(Contract)
	l.git(l.Dir, "init", "-q", "-b", "main")
	l.Push(map[string]string{ContractPath: contract, SpeedFile: "100\n", FixtureFile: "one\n", "projects/a/src/notes": "one\n"})
	return l
}

// Push commits files on main.
func (l *Lab) Push(files map[string]string) {
	l.write(l.Dir, files)
	l.git(l.Dir, "add", "-A")
	l.git(l.Dir, "commit", "-qm", "chore: change main")
}

// Activities are the real activities in this world.
func (l *Lab) Activities(apply *author.AuthorApplyActivities) *experiment.Activities {
	apply.BaseRepoDir, apply.Artifacts = l.Dir, l.Artifacts
	return &experiment.Activities{Artifacts: l.Artifacts, Runner: l, Ledger: l, Author: apply, Budget: apply}
}

// Baseline is the commit of main.
func (l *Lab) Baseline() string { return l.git(l.Dir, "rev-parse", "main") }

// Tree is the tree of a path at a commit.
func (l *Lab) Tree(rev, path string) string { return l.git(l.Dir, "rev-parse", rev+":"+path) }

func (l *Lab) git(dir string, args ...string) string {
	l.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = []string{
		"PATH=/usr/bin:/bin", "HOME=/nonexistent", "LANG=C", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.test", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.test",
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		l.t.Errorf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (l *Lab) write(dir string, files map[string]string) {
	for name, text := range files {
		file := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			l.t.Error(err)
		}
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			l.t.Error(err)
		}
	}
}

// Turn is what an explorer does in one turn.
type Turn struct {
	Files      map[string]string // the commit, or no commit without files
	Hypothesis string
	Escalation string
	Aborted    bool
}

// Speed is a turn that changes the metric.
func Speed(value, hypothesis string) Turn {
	return Turn{Files: map[string]string{SpeedFile: value + "\n"}, Hypothesis: hypothesis}
}

// Commit commits one turn as a resident turn-agent does: on the staged base of the
// request, under wakes/NNNN/. It returns the digest of the manifest.
func (l *Lab) Commit(turnID string, request int, turn Turn) string {
	l.t.Helper()
	dir := l.t.TempDir()
	base := filepath.Join(dir, "base.bundle")
	l.must(os.WriteFile(base, l.Artifacts.Inputs[turnID+"/"+activities.RequestDir(request)+"base.bundle"], 0o600))
	work := filepath.Join(dir, "work")
	l.git(dir, "init", "-q", work)
	head := strings.Fields(l.git(work, "bundle", "unbundle", base))[0]
	l.must(os.WriteFile(filepath.Join(work, ".git", "shallow"), []byte(head+"\n"), 0o600))
	l.git(work, "checkout", "-q", "--detach", head)

	m := review.TurnManifest{TurnID: turnID, Role: author.ExplorerRole, BaseSHA: head}
	blobs := map[string][]byte{}
	if len(turn.Files) > 0 {
		l.write(work, turn.Files)
		l.git(work, "add", "-A")
		l.git(work, "commit", "-q", "--allow-empty", "-m", "perf: "+turn.Hypothesis)
		patch := filepath.Join(dir, "patch.bundle")
		l.git(work, "bundle", "create", "-q", patch, head+"..HEAD")
		data, err := os.ReadFile(patch)
		l.must(err)
		blobs["patch.bundle"] = data
	}
	if turn.Aborted {
		m.ExitCode = 137
	}
	m.HeadSHA, m.TreeSHA = l.git(work, "rev-parse", "HEAD"), l.git(work, "rev-parse", "HEAD^{tree}")
	text, _ := json.Marshal(map[string]string{"schema": experiment.ExplorerResultSchema, "hypothesis": turn.Hypothesis, "escalation": turn.Escalation})
	blobs["result.json"], _ = json.Marshal(review.TurnResult{TurnID: turnID, FinalText: string(text)})
	return l.put(m, fmt.Sprintf("wakes/%04d/", 2*request), blobs)
}

func (l *Lab) must(err error) {
	if err != nil {
		l.t.Error(err)
	}
}

func (l *Lab) put(m review.TurnManifest, dir string, blobs map[string][]byte) string {
	for _, name := range []string{evaluation.Gate1Blob, evaluation.MetricBlob, "patch.bundle", "result.json"} {
		if data, ok := blobs[name]; ok {
			sum, _ := l.Artifacts.PutBlob(context.Background(), m.TurnID, dir+name, data, "")
			m.Artifacts = append(m.Artifacts, review.ArtifactEntry{Name: dir + name, SHA256: sum, Size: int64(len(data))})
		}
	}
	raw, err := json.Marshal(m)
	l.must(err)
	l.Artifacts.Zones[m.TurnID] = m.Role
	sum, _ := l.Artifacts.PutBlob(context.Background(), m.TurnID, dir+"manifest.json", raw, "")
	return sum
}

// RunEvaluatorTurn is the evaluator zone. A second call for a turn gives the
// result of the first one.
func (l *Lab) RunEvaluatorTurn(ctx context.Context, turn experiment.EvaluatorTurn) (string, error) {
	if raw, sum, err := l.Artifacts.GetBlob(ctx, turn.TurnID, "manifest.json"); err == nil && len(raw) > 0 {
		return sum, nil
	}
	if l.Fault != nil {
		if err := l.Fault(turn.TurnID); err != nil {
			return "", err
		}
	}
	if _, err := turn.Stage(ctx); err != nil {
		return "", err
	}
	l.Turns = append(l.Turns, turn.TurnID)
	plan, err := evaluation.ParsePlan(turn.Command[2])
	if err != nil {
		return "", err
	}
	bundles := [][]byte{l.Artifacts.Inputs[turn.TurnID+"/base.bundle"], l.Artifacts.Inputs[turn.TurnID+"/patch.bundle"]}
	name, report := evaluation.Gate1Blob, any(nil)
	if plan.Stage == evaluation.StageGate1 {
		gate := evaluation.Gate1Report{Schema: evaluation.Gate1Schema, Status: evaluation.StatusComplete, CommitSHA: plan.CandidateSHA}
		for _, check := range plan.Checks {
			res := evaluation.CheckResult{Name: check.Name, Status: evaluation.CheckPassed}
			if _, err := author.BundleFile(ctx, plan.CandidateSHA, BrokenFile, bundles...); err == nil && check.Name == "model" {
				res.Status, res.ExitCode, gate.Status = evaluation.CheckFailed, 1, evaluation.StatusPartial
			}
			if l.GateExit != 0 {
				res.Status, res.ExitCode, gate.Status = evaluation.CheckFailed, l.GateExit, evaluation.StatusPartial
			}
			if evaluation.InvokesStageHoldout(check.Cmd) && l.HoldoutExit != 0 {
				res.Status, res.ExitCode, gate.Status = evaluation.CheckFailed, l.HoldoutExit, evaluation.StatusPartial
			}
			gate.Checks = append(gate.Checks, res)
			if res.Status != evaluation.CheckPassed {
				break // as turn-agent does
			}
		}
		if plan.BrokerReplay && gate.Status == evaluation.StatusComplete {
			l.Charge(turn.TurnID, ReplayPRs)
		}
		report = gate
	} else {
		metric := evaluation.MetricReport{Schema: evaluation.MetricSchema}
		for _, arm := range plan.Order {
			raw, err := author.BundleFile(ctx, plan.SHA(arm), SpeedFile, bundles...)
			if err != nil {
				return "", err
			}
			value, err := strconv.ParseFloat(strings.TrimSpace(string(raw)), 64)
			if err != nil {
				return "", err
			}
			metrics := map[string]float64{"speed": value}
			if plan.Cmd == "speed-and-recall" {
				raw, err := author.BundleFile(ctx, plan.SHA(arm), RecallFile, bundles...)
				if err != nil {
					return "", err
				}
				recall, err := strconv.ParseFloat(strings.TrimSpace(string(raw)), 64)
				if err != nil {
					return "", err
				}
				metrics["recall"] = recall
			}
			if plan.BrokerReplay {
				metrics = map[string]float64{"false_blocks": 0}
				l.Charge(turn.TurnID, uint64(value)*ReplayPRs)
			}
			run := evaluation.MetricRun{Arm: arm, CommitSHA: plan.SHA(arm), Metrics: metrics}
			if plan.Cmd == "profile" {
				run.Profile = &evaluation.ProfileSummary{
					Schema: evaluation.ProfileSchema, TotalIR: value, TotalEstCycles: value,
					Functions: []evaluation.ProfileFunction{{Name: "hot", File: SpeedFile, IR: value, EstCycles: value, Pct: 100}},
					Lines:     []evaluation.ProfileLine{{File: SpeedFile, Line: 1, Fn: "hot", EstCycles: value, Pct: 100}},
				}
			}
			metric.Runs = append(metric.Runs, run)
		}
		name, report = evaluation.MetricBlob, metric
	}
	raw, err := json.Marshal(report)
	if err != nil {
		return "", err
	}
	return l.put(review.TurnManifest{TurnID: turn.TurnID, Role: evaluation.Role, BaseSHA: plan.BaseSHA, HeadSHA: plan.CandidateSHA}, "", map[string][]byte{name: raw}), nil
}

// GetExperimentObject and PutExperimentObject follow factory-artifacts: an object
// never changes, and log.jsonl can only grow.
func (l *Lab) GetExperimentObject(_ context.Context, expID, name string) ([]byte, error) {
	data, ok := l.Objects[expID+"/"+name]
	if !ok {
		return nil, conflict.WrapHTTPStatus(http.StatusNotFound, "factory-artifacts", "object_not_found")
	}
	return data, nil
}

func (l *Lab) PutExperimentObject(_ context.Context, expID, name string, data []byte) error {
	old, ok := l.Objects[expID+"/"+name]
	if ok && !bytes.Equal(old, data) && (name != "log.jsonl" || !bytes.HasPrefix(data, old)) {
		return conflict.WrapHTTPStatus(http.StatusConflict, "factory-artifacts", "experiment_object_conflict")
	}
	l.Objects[expID+"/"+name] = data
	return nil
}

// Log reads the log of an experiment.
func (l *Lab) Log(expID string) []experiment.TrialLogEntry {
	l.t.Helper()
	entries, err := experiment.ParseTrialLog(l.Objects[expID+"/log.jsonl"])
	l.must(err)
	return entries
}

// --- The push guard and GitHub. ----------------------------------------------

// GitHub has the pushes and the pull requests of a run.
type GitHub struct {
	author.AuthorGitHubClient
	Pushes []author.GuardedPushRequest
	Speed  string // the metric file of the pushed commit
	Title  string
	Body   string
	Branch string
	PRs    int
}

func (g *GitHub) PushBareRepo(_ context.Context, req author.GuardedPushRequest) error {
	g.Pushes = append(g.Pushes, req)
	cmd := exec.Command("git", "cat-file", "blob", req.HeadSHA+":"+SpeedFile)
	cmd.Dir = req.BareRepoDir
	out, err := cmd.Output()
	g.Speed = strings.TrimSpace(string(out))
	return err
}

func (g *GitHub) DeleteRef(context.Context, author.GuardedDeleteRefRequest) error {
	return errors.New("the experiment deletes no branch")
}

func (g *GitHub) FindOpenPullRequestByBranch(context.Context, string, string, string) (*author.PullRequestRecord, error) {
	return nil, nil
}

func (g *GitHub) CreatePullRequest(_ context.Context, _, _, title, body, head, _ string) (*author.PullRequestRecord, error) {
	g.PRs++
	g.Title, g.Body, g.Branch = title, body, head
	return &author.PullRequestRecord{Number: 7, URL: "https://github.test/pull/7", State: "open", HeadSHA: g.Pushes[len(g.Pushes)-1].HeadSHA}, nil
}
