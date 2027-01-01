package workflows_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/workflows"
)

// residentPR is one PR and the review activities on it. Its exported methods have
// the names of the real activities, and delta_test.go tests those.
type residentPR struct {
	w      *world
	state  string // "open", "draft" or "closed"
	head   string
	base   string // the merge base
	rules  string
	inv    string
	codex  bool // Claude has no quota, and Codex reviews
	goal   bool
	stales int // the next StageReviewInputs that find another PR
	waits  int // the next StageReviewInputs that find no quota
	reject int // the next turns that give no good report

	staged   []string // "<head> <request>", with the head of the coverage
	assigned []string // the role, the CLI and the session of each grant
	verified []string
}

type residentActivities struct{ pr *residentPR }

func (a residentActivities) PrepareReview(_ context.Context, in review.PrepareReviewInput) (review.PrepareReviewResult, error) {
	p := a.pr
	res := review.PrepareReviewResult{
		Action: review.ActionReview, HeadSHA: p.head, BasisHash: "basis-" + p.head, MergeBase: p.base,
		RulesDigest: p.rules, InvariantBaseDigest: p.inv, TargetFiles: []string{"a.go"},
		ReviewerPool: "systrap", ReviewerTemplate: "systrap-r1", ReviewerModel: "model", ReviewerCLI: "claude",
	}
	if p.goal {
		res.GoalDigest = "goal-" + p.head
	}
	switch {
	case p.state == "closed":
		res.Action = review.ActionSkipClosed
	case p.state == "draft":
		res.Action = review.ActionSkipDraft
	case in.LastReviewedHeadSHA == p.head:
		res.Action, res.ReusedCandidateID = review.ActionReuse, "stored"
	case p.codex:
		res.ReviewerModel, res.ReviewerCLI, res.ReviewerTemplate = "codex-model", "codex", "systrap-codex"
	default:
		res.Resident = &review.ResidentTurn{Pool: "systrap", Template: "systrap-r1", Topics: `[{"kind":"pr","key":"o/r#1"}]`}
		if c := in.Coverage; c != nil && c.Name == p.base+p.rules+p.inv {
			res.Resident.SessionID = "session"
		}
	}
	return res, nil
}

func (a residentActivities) StageReviewInputs(_ context.Context, in review.StageReviewInputsInput) (review.StageReviewInputsResult, error) {
	p := a.pr
	switch {
	case p.stales > 0:
		p.stales--
		return review.StageReviewInputsResult{HeadSHA: p.head, Superseded: true}, nil
	case p.waits > 0:
		p.waits--
		return review.StageReviewInputsResult{HeadSHA: p.head, QuotaRetryAt: p.w.env.Now().Add(time.Minute)}, nil
	}
	line := fmt.Sprintf("%s %d", in.ExpectedHeadSHA, in.Request)
	if in.Coverage != nil {
		line += " since " + in.Coverage.HeadSHA
	}
	p.staged = append(p.staged, line)
	return review.StageReviewInputsResult{HeadSHA: p.head, Coverage: in.Coverage}, nil
}

func (a residentActivities) VerifyAndPublishReview(_ context.Context, in review.VerifyAndPublishInput) (review.VerifyAndPublishResult, error) {
	p := a.pr
	res := review.VerifyAndPublishResult{HeadSHA: in.ExpectedHeadSHA, Verdict: review.VerdictApproved}
	if in.CandidateReused || in.NoReport != "" {
		return res, nil
	}
	if p.reject > 0 {
		p.reject--
		return res, temporal.NewNonRetryableApplicationError("no report", review.ErrorTypeTurnRejected, nil, false)
	}
	line := fmt.Sprintf("%s resident=%t", in.ExpectedHeadSHA, in.Resident)
	if in.Coverage != nil {
		line += " since " + in.Coverage.HeadSHA
	}
	p.verified = append(p.verified, line)
	if in.Resident {
		res.Coverage = &review.CoverageRef{TurnID: in.TurnID, Name: p.base + p.rules + p.inv, HeadSHA: in.ExpectedHeadSHA}
	}
	return res, nil
}

func newResidentPR(t *testing.T) *residentPR {
	p := &residentPR{w: newWorld(t), state: "open", head: "h1", base: "base", rules: "rules", inv: "inv"}
	p.w.resident = true
	p.w.commit = func(string) error { return nil }
	p.w.begin = func(in activities.ReserveGrantInput) {
		a := in.Assignment
		line := fmt.Sprintf("%s %s %s", in.Pool, a.CLI, in.ActorTemplate)
		if in.Role != "reviewer" || in.TurnSeq == 0 {
			t.Errorf("the grant is %+v", in)
		}
		if a.Env["TURN_AGENT_RESIDENT"] == "true" {
			line += " resident"
			if in.ExpiresInSeconds != int64(24*time.Hour/time.Second) || a.Env["SESSION_MESH_TOPICS"] == "" {
				t.Errorf("a resident grant is for %d s with %q", in.ExpiresInSeconds, a.Env)
			}
		}
		if a.Resume {
			line += " resumes " + a.SessionID
		}
		p.assigned = append(p.assigned, line)
	}
	return p
}

// run plays one run. Each step comes an hour after the last one, with a signal.
func (p *residentPR) run(in workflows.PRReviewInput, steps ...func()) error {
	env := p.w.newEnv(func(string, int) {})
	env.RegisterWorkflow(workflows.PRReviewWorkflow)
	env.RegisterActivity(&residentActivities{p})
	for n, step := range steps {
		p.w.after(time.Duration(n+1)*time.Hour, func() {
			step()
			p.signals()
		})
	}
	in.Owner, in.Repo, in.PRNumber = "o", "r", 1
	return p.w.runs(workflows.PRReviewWorkflow, in)
}

func (p *residentPR) signals() {
	p.w.env.SignalWorkflow(workflows.SignalPRHeadUpdated, workflows.PRHeadSignal{EventKind: "pull_request", Action: "synchronize", HeadSHA: p.head})
}

func (p *residentPR) check(t *testing.T, want string) {
	t.Helper()
	got := strings.Join([]string{strings.Join(p.staged, ", "), strings.Join(p.assigned, ", "), p.w.lifecycle()}, "\n")
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	p.w.check(t)
}

const (
	newReviewer  = "systrap claude systrap-r1 resident"
	resumes      = newReviewer + " resumes session"
	oneReviewer  = "created 1, deleted 1, reserved 1, revoked 1"
	twoReviewers = "created 2, deleted 2, reserved 2, revoked 2"
)

// The reviewer of a PR stays for the next head, and it ends with the PR, with its
// base, with its model or after two failures.
func TestPRReviewKeepsItsReviewer(t *testing.T) {
	head := func(p *residentPR, sha string) func() { return func() { p.head = sha } }
	closes := func(p *residentPR) func() { return func() { p.state = "closed" } }
	for name, tc := range map[string]struct {
		in    workflows.PRReviewInput
		steps func(p *residentPR) []func()
		want  string
	}{
		"until the PR closes": {
			steps: func(p *residentPR) []func() { return []func(){head(p, "h2"), head(p, "h3"), closes(p)} },
			want:  "h1 1, h2 2 since h1, h3 3 since h2\n" + newReviewer + "\n" + oneReviewer,
		},
		"until the PR is idle": {
			steps: func(p *residentPR) []func() { return []func(){head(p, "h2")} },
			want:  "h1 1, h2 2 since h1\n" + newReviewer + "\n" + oneReviewer,
		},
		"while the PR is a draft": {
			steps: func(p *residentPR) []func() {
				return []func(){func() { p.state = "draft" }, func() { p.state, p.head = "open", "h2" }}
			},
			want: "h1 1, h2 2 since h1\n" + newReviewer + "\n" + oneReviewer,
		},
		"when the last review is stored": {
			steps: func(p *residentPR) []func() { return []func(){func() {}, head(p, "h2")} },
			want:  "h1 1, h2 2 since h1\n" + newReviewer + "\n" + oneReviewer,
		},
		"until the merge base moves": {
			steps: func(p *residentPR) []func() { return []func(){func() { p.head, p.base = "h2", "base2" }} },
			want:  "h1 1, h2 1\n" + newReviewer + ", " + newReviewer + "\n" + twoReviewers,
		},
		"until the rules move": {
			steps: func(p *residentPR) []func() { return []func(){func() { p.head, p.rules = "h2", "rules2" }} },
			want:  "h1 1, h2 1\n" + newReviewer + ", " + newReviewer + "\n" + twoReviewers,
		},
		"until the invariants move": {
			steps: func(p *residentPR) []func() { return []func(){func() { p.head, p.inv = "h2", "inv2" }} },
			want:  "h1 1, h2 1\n" + newReviewer + ", " + newReviewer + "\n" + twoReviewers,
		},
		"until Codex reviews": {
			steps: func(p *residentPR) []func() {
				return []func(){func() { p.head, p.codex = "h2", true }, func() { p.head, p.codex = "h3", false }}
			},
			// A review without a record leaves none for the next head.
			want: "h1 1, h2 0, h3 1\n" + newReviewer + ", systrap codex systrap-codex, " + newReviewer + "\ncreated 3, deleted 3, reserved 3, revoked 3",
		},
		"after one failure": {
			steps: func(p *residentPR) []func() { return []func(){func() { p.head, p.reject = "h2", 1 }} },
			want:  "h1 1, h2 2 since h1, h2 3\n" + newReviewer + "\n" + oneReviewer,
		},
		"until two failures": {
			steps: func(p *residentPR) []func() { return []func(){func() { p.head, p.reject = "h2", 2 }} },
			want:  "h1 1, h2 2 since h1, h2 3, h2 1\n" + newReviewer + ", " + newReviewer + "\n" + twoReviewers,
		},
		"after failures that are not in a row": {
			steps: func(p *residentPR) []func() {
				return []func(){func() { p.head, p.reject = "h2", 1 }, func() { p.head, p.reject = "h3", 1 }}
			},
			want: "h1 1, h2 2 since h1, h2 3, h3 4 since h2, h3 5\n" + newReviewer + "\n" + oneReviewer,
		},
		"until it is lost": {
			steps: func(p *residentPR) []func() {
				return []func(){func() { p.head = "h2"; clear(p.w.actors) }}
			},
			want: "h1 1, h2 2 since h1, h2 1 since h1\n" + newReviewer + ", " + resumes + "\n" + twoReviewers,
		},
		"when the PR changes before the request": {
			steps: func(p *residentPR) []func() { return []func(){func() { p.head, p.stales = "h2", 1 }} },
			want:  "h1 1, h2 3 since h1\n" + newReviewer + "\n" + oneReviewer,
		},
		"when the quota ends before the request": {
			steps: func(p *residentPR) []func() { return []func(){func() { p.head, p.waits = "h2", 1 }} },
			want:  "h1 1, h2 3 since h1\n" + newReviewer + "\n" + oneReviewer,
		},
		"for a limited time": {
			in: workflows.PRReviewInput{IdleTimeoutSeconds: 30 * 3600},
			steps: func(p *residentPR) []func() {
				steps := slices.Repeat([]func(){func() {}}, 23)
				return append(steps, head(p, "h2"))
			},
			want: "h1 1, h2 1 since h1\n" + newReviewer + ", " + resumes + "\n" + twoReviewers,
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := newResidentPR(t)
			tc.in.HeadSHA = p.head
			if err := p.run(tc.in, tc.steps(p)...); err != nil {
				t.Error(err)
			}
			p.check(t, tc.want)
			if len(p.w.actors) != 0 {
				t.Errorf("the run left the actors %v", p.w.actors)
			}
		})
	}
}

// The actor and the coverage go to the next run, and a limited number of requests
// goes to one grant.
func TestPRReviewCarriesItsReviewer(t *testing.T) {
	p := newResidentPR(t)
	err := p.run(workflows.PRReviewInput{HeadSHA: "h1"}, func() { p.w.env.SetContinueAsNewSuggested(true) })
	var next *workflow.ContinueAsNewError
	if !errors.As(err, &next) {
		t.Fatalf("the run ended with %v", err)
	}
	if len(p.w.parked()) != 1 {
		t.Fatalf("the actors are %v", p.w.actors)
	}
	var in workflows.PRReviewInput
	if err := converter.GetDefaultDataConverter().FromPayloads(next.Input, &in); err != nil {
		t.Fatal(err)
	}
	if raw, _ := json.Marshal(in); in.Reviewer == nil || in.Coverage == nil || len(raw) > 4<<10 {
		t.Fatalf("the next run gets %s", raw)
	}
	in.Reviewer.Actor.Request = 49
	if err := p.run(in, func() { p.head = "h2" }, func() { p.head = "h3" }); err != nil {
		t.Error(err)
	}
	p.check(t, "h1 1, h2 50 since h1, h3 1 since h2\n"+newReviewer+", "+resumes+"\n"+twoReviewers)
	if want := "h1 resident=true, h2 resident=true since h1, h3 resident=true since h2"; strings.Join(p.verified, ", ") != want {
		t.Errorf("verified %q, want %q", p.verified, want)
	}
}

// A push during a turn ends the actor, because its model is at work. The next one
// resumes the session of the last verified turn. A cancel leaves no actor.
func TestPRReviewEndsABusyReviewer(t *testing.T) {
	for _, cancel := range []bool{false, true} {
		p := newResidentPR(t)
		p.w.commit = func(turn string) error {
			if !strings.Contains(turn, "requests/0002") {
				return nil
			}
			p.w.step(time.Minute, func() {
				if cancel {
					p.w.env.CancelWorkflow()
					return
				}
				p.head = "h3"
				p.signals()
			})
			return activity.ErrResultPending
		}
		err := p.run(workflows.PRReviewInput{HeadSHA: "h1"}, func() { p.head = "h2" })
		if (err != nil) != cancel {
			t.Errorf("cancel %t: the run ended with %v", cancel, err)
		}
		if cancel {
			p.check(t, "h1 1, h2 2 since h1\n"+newReviewer+"\n"+oneReviewer)
		} else {
			p.check(t, "h1 1, h2 2 since h1, h3 1 since h1\n"+newReviewer+", "+resumes+"\n"+twoReviewers)
		}
	}
}

// An actor that cannot stay ends with its turn, and so does each actor of a run
// that an older worker started.
func TestPRReviewWithoutAResidentActor(t *testing.T) {
	p := newResidentPR(t)
	p.w.resident = false
	if err := p.run(workflows.PRReviewInput{HeadSHA: "h1"}, func() { p.head = "h2" }); err != nil {
		t.Error(err)
	}
	p.check(t, "h1 1, h2 1 since h1\n"+newReviewer+", "+resumes+"\n"+twoReviewers)

	p = newResidentPR(t)
	p.w.older = "pr-review-resident-actor"
	if err := p.run(workflows.PRReviewInput{HeadSHA: "h1"}, func() { p.head = "h2" }); err != nil {
		t.Error(err)
	}
	p.check(t, "h1 0, h2 0\nsystrap claude systrap-r1, systrap claude systrap-r1\n"+twoReviewers)
}

// A turn of a new actor that fails after its model started counts as one without
// a report. The others are outages.
func TestPRReviewCountsAResidentFailure(t *testing.T) {
	p := newResidentPR(t)
	turns := 0
	p.w.commit = func(string) error {
		if turns++; turns == 1 {
			return temporal.NewNonRetryableApplicationError("the actor is gone", "ActorCrashed", nil)
		}
		return nil
	}
	if err := p.run(workflows.PRReviewInput{HeadSHA: "h1"}); err != nil {
		t.Error(err)
	}
	p.check(t, "h1 1, h1 1\n"+newReviewer+", "+newReviewer+"\n"+twoReviewers)
}

func (a residentActivities) StageGoalInputs(_ context.Context, in review.StageReviewInputsInput) (review.StageReviewInputsResult, error) {
	if in.Request != 0 || in.Coverage != nil || in.GoalDigest != "goal-"+a.pr.head {
		a.pr.w.broken("goal shared the resident session or had the wrong digest")
	}
	a.pr.staged = append(a.pr.staged, "goal "+in.ExpectedHeadSHA)
	return review.StageReviewInputsResult{HeadSHA: in.ExpectedHeadSHA}, nil
}

func TestPRReviewKeepsGoalsOutsideResidentSession(t *testing.T) {
	p := newResidentPR(t)
	p.goal = true
	if err := p.run(workflows.PRReviewInput{HeadSHA: "h1"}, func() { p.head = "h2" }); err != nil {
		t.Fatal(err)
	}
	p.check(t, "h1 1, goal h1, h2 2 since h1, goal h2\n"+newReviewer+", systrap claude systrap-r1, systrap claude systrap-r1\ncreated 3, deleted 3, reserved 3, revoked 3")
}
