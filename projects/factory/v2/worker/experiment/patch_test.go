package experiment

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/v2/evaluation"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/conflict"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
)

// memoryStore is factory-artifacts in memory.
type memoryStore struct {
	author.AuthorArtifactsStore
	blobs  map[string][]byte
	outage string // the blob that cannot be read
}

func (s *memoryStore) GetBlob(_ context.Context, turnID, name string) ([]byte, string, error) {
	key := turnID + "/" + name
	if key == s.outage {
		return nil, "", errors.New("outage")
	}
	data, ok := s.blobs[key]
	if !ok {
		return nil, "", conflict.ErrNotFound
	}
	return data, digest(data), nil
}

func (s *memoryStore) PutInput(_ context.Context, turnID, name string, data []byte, _ string) (activities.InputRef, error) {
	s.blobs[turnID+"/"+name] = data
	return activities.InputRef{Name: name, SHA256: digest(data)}, nil
}

// commit stores a turn as turn-agent does, and returns the manifest digest.
func (s *memoryStore) commit(m review.TurnManifest, blobs map[string][]byte) string {
	for name, data := range blobs {
		s.blobs[m.TurnID+"/"+name] = data
		m.Artifacts = append(m.Artifacts, review.ArtifactEntry{Name: name, SHA256: digest(data), Size: int64(len(data))})
	}
	raw, err := json.Marshal(m)
	if err != nil {
		panic(err)
	}
	s.blobs[m.TurnID+"/manifest.json"] = raw
	return digest(raw)
}

// fakeRunner answers each evaluator turn from the reports of a fakeEvaluator.
type fakeRunner struct {
	store *memoryStore
	fakeEvaluator
	base, head string
	turns      []EvaluatorTurn
	plans      []evaluation.Plan
	manifest   func(*review.TurnManifest)
	after      func(turnID string) // changes the store after the commit
}

func (r *fakeRunner) RunEvaluatorTurn(ctx context.Context, turn EvaluatorTurn) (string, error) {
	r.turns = append(r.turns, turn)
	refs, err := turn.Stage(ctx)
	if err != nil {
		return "", err
	}
	if len(refs) != 2 || refs[0].Name != "base.bundle" || refs[1].Name != "patch.bundle" {
		return "", errors.New("the inputs are not the two bundles")
	}
	plan, err := evaluation.ParsePlan(turn.Command[2])
	if err != nil {
		return "", err
	}
	r.plans = append(r.plans, plan)
	name, report := evaluation.Gate1Blob, any(nil)
	if plan.Stage == evaluation.StageGate1 {
		g, err := r.Gate1(ctx)
		if err != nil {
			return "", err
		}
		g.CommitSHA = plan.CandidateSHA
		report = g
	} else {
		m, err := r.Measure(ctx, plan.Order)
		if err != nil {
			return "", err
		}
		for i := range m.Runs {
			m.Runs[i].CommitSHA = plan.SHA(m.Runs[i].Arm)
		}
		name, report = evaluation.MetricBlob, m
	}
	raw, err := json.Marshal(report)
	if err != nil {
		return "", err
	}
	m := review.TurnManifest{TurnID: turn.TurnID, Role: evaluation.Role, BaseSHA: r.base, HeadSHA: r.head}
	if r.manifest != nil {
		r.manifest(&m)
	}
	sum := r.store.commit(m, map[string][]byte{name: raw, "result.json": []byte("{}")})
	if r.after != nil {
		r.after(turn.TurnID)
	}
	return sum, nil
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = []string{
		"PATH=/usr/bin:/bin", "HOME=/nonexistent", "LANG=C", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.test", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.test",
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, dir, name, text string) {
	t.Helper()
	file := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// newCandidate commits one explorer turn whose patch edit makes.
func newCandidate(t *testing.T, edit func(dir string)) (*Activities, *fakeRunner, EvaluateCandidatePatchInput) {
	t.Helper()
	dir := t.TempDir()
	git(t, dir, "init", "-q", "-b", "main")
	write(t, dir, "projects/a/src/lib.rs", "slow\n")
	write(t, dir, "projects/a/src/conformance_test.rs", "one fixture that a rename must not hide\nline two\nline three\n")
	write(t, dir, "projects/a/contract.txt", "contract\n")
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-qm", "base")
	base := git(t, dir, "rev-parse", "HEAD")
	bundle := func(revs string) []byte {
		file := filepath.Join(t.TempDir(), "x.bundle")
		git(t, dir, "bundle", "create", "-q", file, revs)
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	baseBundle := bundle("HEAD")
	edit(dir)
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "--allow-empty", "-m", "candidate")
	head := git(t, dir, "rev-parse", "HEAD")

	store := &memoryStore{blobs: map[string][]byte{"explorer-1/base.bundle": baseBundle}}
	sum := store.commit(review.TurnManifest{
		TurnID: "explorer-1", Role: "coder", BaseSHA: base, HeadSHA: head, TreeSHA: git(t, dir, "rev-parse", "HEAD^{tree}"),
	}, map[string][]byte{"patch.bundle": bundle(base + "..HEAD")})
	runner := &fakeRunner{store: store, base: base, head: head, fakeEvaluator: fakeEvaluator{
		gate1: passedGate1(), single: 80, guard: 10, pairs: same([2][2]float64{{100, 10}, {80, 10}}),
	}}
	return &Activities{Artifacts: store, Runner: runner}, runner, EvaluateCandidatePatchInput{
		EvaluationID: "exp-HOME-2806-t7", ContractPath: "projects/a/contract.txt", ContractYAML: contractYAML, ActorTemplate: "evaluator-v2-r1",
		ExplorerTurnID: "explorer-1", ExplorerManifestSHA256: sum, Trial: 7, Explorer: "e2", Hypothesis: "h", BestSHA: base,
		BestMetrics: map[string]float64{"p99_us": 100, "cut_ms": 10},
	}
}

func faster(t *testing.T) func(string) {
	return func(dir string) { write(t, dir, "projects/a/src/lib.rs", "fast\n") }
}

func TestEvaluateCandidatePatchKeepsAConfirmedGain(t *testing.T) {
	acts, runner, in := newCandidate(t, faster(t))
	res, err := acts.EvaluateCandidatePatch(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	if res.Decision != DecisionKept || res.BestSHA != runner.head || res.BestMetrics["p99_us"] != 80 {
		t.Fatalf("result = %+v", res)
	}
	log, err := AppendTrialLog(nil, res.Log)
	if err != nil || string(log) != res.LogLine {
		t.Fatalf("log = %s, err = %v", log, err)
	}
	var ids []string
	for i, turn := range runner.turns {
		ids = append(ids, turn.TurnID)
		if turn.MaxTurnSeconds > maxTurnSeconds || turn.BaseSHA != in.BestSHA || turn.Command[0] != "turn-agent" || runner.plans[i].CandidateSHA != runner.head {
			t.Errorf("turn = %+v", turn)
		}
	}
	if got := strings.Join(ids, " "); got != "exp-HOME-2806-t7-gate1 exp-HOME-2806-t7-gate2 exp-HOME-2806-t7-confirm" {
		t.Fatalf("turns = %s", got)
	}
}

// OPT-2: a patch outside the editable surface starts no evaluator actor.
func TestEvaluateCandidatePatchRejectsBeforeAnyActor(t *testing.T) {
	const fixture = "projects/a/src/conformance_test.rs"
	for name, tc := range map[string]struct {
		edit  func(t *testing.T, dir string)
		named string
	}{
		"edit":     {func(t *testing.T, dir string) { write(t, dir, fixture, "weaker\n") }, fixture},
		"deletion": {func(t *testing.T, dir string) { git(t, dir, "rm", "-q", fixture) }, fixture},
		"rename":   {func(t *testing.T, dir string) { git(t, dir, "mv", fixture, "projects/a/src/other.rs") }, fixture},
		"outside":  {func(t *testing.T, dir string) { write(t, dir, "projects/b/x", "x") }, "projects/b/x"},
		"contract": {func(t *testing.T, dir string) { write(t, dir, "projects/a/contract.txt", "easy\n") }, "projects/a/contract.txt"},
		"empty":    {func(*testing.T, string) {}, "no file"},
	} {
		t.Run(name, func(t *testing.T) {
			acts, runner, in := newCandidate(t, func(dir string) {
				if name != "empty" {
					faster(t)(dir) // a good edit does not hide the bad one
				}
				tc.edit(t, dir)
			})
			res, err := acts.EvaluateCandidatePatch(t.Context(), in)
			wantFault(t, name, err, RejectedImmutableEdit)
			if err != nil && !strings.Contains(err.Error(), tc.named) {
				t.Errorf("%v does not name %s", err, tc.named)
			}
			if len(runner.turns) != 0 || len(runner.store.blobs) != 3 || res.Decision != "" {
				t.Fatalf("%d evaluator turns, result = %+v", len(runner.turns), res)
			}
		})
	}
}

// OPT-3: a failed Gate 1 starts no benchmark actor.
func TestEvaluateCandidatePatchSkipsGate2(t *testing.T) {
	acts, runner, in := newCandidate(t, faster(t))
	runner.gate1.Status = evaluation.StatusPartial
	runner.gate1.Checks[1].Status, runner.gate1.Checks[1].ExitCode = evaluation.CheckFailed, 1
	res, err := acts.EvaluateCandidatePatch(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	if res.Decision != DecisionGate1 || res.FailedCheck != "model" || res.BestSHA != in.BestSHA {
		t.Fatalf("result = %+v", res)
	}
	if len(runner.turns) != 1 || len(runner.orders) != 0 {
		t.Fatalf("%d turns, %d benchmarks", len(runner.turns), len(runner.orders))
	}
}

func TestEvaluateCandidatePatchDiscardsANoisySpike(t *testing.T) {
	acts, runner, in := newCandidate(t, faster(t))
	runner.single, runner.pairs = 40, same([2][2]float64{{100, 10}, {99, 10}})
	res, err := acts.EvaluateCandidatePatch(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	if res.Decision != DecisionUnconfirmed || res.BestSHA != in.BestSHA || res.BestMetrics["p99_us"] != 100 || len(runner.orders) != 2 {
		t.Fatalf("result = %+v", res)
	}
}

// FACT-10: a turn that is not complete or not the committed one gives no decision.
func TestEvaluateCandidatePatchFailsClosed(t *testing.T) {
	const gate1 = "exp-HOME-2806-t7-gate1"
	for name, tc := range map[string]struct {
		change func(*fakeRunner, *EvaluateCandidatePatchInput)
		kind   string
		turns  int
	}{
		"explorer manifest digest": {func(_ *fakeRunner, in *EvaluateCandidatePatchInput) { in.ExplorerManifestSHA256 = digest(nil) }, InvalidPatchBundle, 0},
		"explorer patch digest": {func(r *fakeRunner, _ *EvaluateCandidatePatchInput) {
			r.store.blobs["explorer-1/patch.bundle"] = []byte("x")
		}, InvalidPatchBundle, 0},
		"other best commit": {func(_ *fakeRunner, in *EvaluateCandidatePatchInput) { in.BestSHA = baseSHA }, InvalidPatchBundle, 0},
		"no contract path":  {func(_ *fakeRunner, in *EvaluateCandidatePatchInput) { in.ContractPath = "" }, InvalidEvaluation, 0},
		"no guard baseline": {func(_ *fakeRunner, in *EvaluateCandidatePatchInput) { delete(in.BestMetrics, "cut_ms") }, InvalidEvaluation, 0},
		"evaluator exit code": {func(r *fakeRunner, _ *EvaluateCandidatePatchInput) {
			r.manifest = func(m *review.TurnManifest) { m.ExitCode = 1 }
		}, EvaluatorTurnFailed, 1},
		"evaluator timeout": {func(r *fakeRunner, _ *EvaluateCandidatePatchInput) {
			r.manifest = func(m *review.TurnManifest) { m.TimedOut = true }
		}, EvaluatorTurnFailed, 1},
		"another role": {func(r *fakeRunner, _ *EvaluateCandidatePatchInput) {
			r.manifest = func(m *review.TurnManifest) { m.Role = "coder" }
		}, EvaluatorTurnFailed, 1},
		"another head": {func(r *fakeRunner, _ *EvaluateCandidatePatchInput) {
			r.manifest = func(m *review.TurnManifest) { m.HeadSHA = m.BaseSHA }
		}, EvaluatorTurnFailed, 1},
		"changed report": {func(r *fakeRunner, _ *EvaluateCandidatePatchInput) {
			r.after = func(string) { r.store.blobs[gate1+"/coverage.json"] = []byte("{}") }
		}, EvaluatorTurnFailed, 1},
		"no report": {func(r *fakeRunner, _ *EvaluateCandidatePatchInput) {
			r.after = func(string) { delete(r.store.blobs, gate1+"/coverage.json") }
		}, EvaluatorTurnFailed, 1},
	} {
		t.Run(name, func(t *testing.T) {
			acts, runner, in := newCandidate(t, faster(t))
			tc.change(runner, &in)
			res, err := acts.EvaluateCandidatePatch(t.Context(), in)
			wantFault(t, name, err, tc.kind)
			if len(runner.turns) != tc.turns || res.Decision != "" || res.LogLine != "" {
				t.Fatalf("%d turns, result = %+v", len(runner.turns), res)
			}
		})
	}
	// An outage is not a fault of the turn, so Temporal can try it again.
	acts, runner, in := newCandidate(t, faster(t))
	runner.store.outage = gate1 + "/coverage.json"
	if _, err := acts.EvaluateCandidatePatch(t.Context(), in); err == nil || !strings.Contains(err.Error(), "outage") || strings.Contains(err.Error(), EvaluatorTurnFailed) {
		t.Fatalf("err = %v", err)
	}
}
