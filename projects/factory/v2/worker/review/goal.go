// invariant: HOME-2813-1
package review

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/criteria"
)

const goalWake = " An issue edit alone does not run this check. Comment on the PR or edit its description to run it again."

// Goal is the private issue input of one goal turn.
type Goal struct {
	Key, Title, Description string
	Lines                   []string
	TrustedText             bool
}

// ReadGoal returns a goal only when the PR qualifies and there is a list to
// judge. A missing issue or unreadable list blocks without a model call.
func ReadGoal(ctx context.Context, tracker GoalTracker, pr PullRequest, commits []Commit, policy GatePolicy) (*Goal, []Finding, error) {
	key := ResolveGoalIssue(pr, commits, policy)
	if key == "" {
		return nil, nil, nil
	}
	if tracker == nil {
		return nil, nil, fmt.Errorf("%w: no goal tracker", errOutage)
	}
	issue, err := tracker.GetIssue(ctx, key)
	if err != nil {
		return nil, nil, err
	}
	if issue == nil {
		return nil, []Finding{{
			ID: key + ":goal:issue", Severity: SeverityMedium, Kind: KindEvidence,
			Title: key + " does not exist", Detail: "Correct the issue reference for this PR." + goalWake,
		}}, nil
	}
	if issue.Key != key {
		return nil, nil, fmt.Errorf("%w: wrong HOME issue", errOutage)
	}
	lines, state := criteria.Read(issue.Description, issue.Checklists)
	switch state {
	case criteria.NoList:
		return nil, nil, nil
	case criteria.Unreadable:
		return nil, []Finding{{
			ID: key + ":goal:list", Severity: SeverityMedium, Kind: KindEvidence,
			Title: "Cannot read the Done when list of " + key, Detail: "Use one list of top-level items under the heading." + goalWake,
		}}, nil
	}
	return &Goal{Key: key, Title: issue.Title, Description: issue.Description, Lines: lines, TrustedText: issue.TrustedText}, nil, nil
}

// goalInput stays in review-apply. Only digest crosses the activity boundary.
type goalInput struct {
	issue    *Goal
	prompt   PromptInput
	digest   string
	findings []Finding
}

func (a *ReviewApplyActivities) readGoal(ctx context.Context, owner, repo string, pr *PullRequest, files []PullRequestFile) (goalInput, error) {
	if a.GoalTracker == nil {
		return goalInput{}, nil
	}
	var commits []Commit
	if containsFold(a.Policy.HumanApprovers, pr.Author) && ResolveGoalIssue(*pr, nil, a.Policy) == "" {
		var err error
		commits, err = a.GitHubReader.ListPullRequestCommits(ctx, owner, repo, pr.Number, pr.HeadSHA)
		if err != nil {
			return goalInput{}, fmt.Errorf("read issue references: %w", err)
		}
	}
	goal, findings, err := ReadGoal(ctx, a.GoalTracker, *pr, commits, a.Policy)
	if err != nil {
		return goalInput{}, fmt.Errorf("%w: cannot read the review issue", errOutage)
	}
	if goal == nil {
		return goalInput{findings: findings}, nil
	}
	prompt := PromptInput{HeadSHA: pr.HeadSHA, Title: pr.Title, Body: pr.Body, ChangedFiles: files}
	return goalInput{issue: goal, prompt: prompt, digest: GoalDigest(*goal, prompt)}, nil
}

// A code review cannot supply a finding in the service's goal namespace.
func goalFinding(f Finding) bool {
	key, _, ok := strings.Cut(strings.TrimSpace(f.ID), ":goal:")
	return ok && validGoalKey(key)
}

const (
	goalMet          = "met"
	goalNotMet       = "not_met"
	goalUnclear      = "unclear"
	goalAfterRollout = "after_rollout"
	goalRemaining    = "remaining"
)

// GoalAnswer holds validated verdicts in issue order. Follow-up keys stay private.
type GoalAnswer struct {
	lines []goalVerdict
}

type goalVerdict struct {
	verdict, followUp string
}

var errGoalAnswer = errors.New("invalid goal check answer")

// ParseGoal requires one JSON object and exactly one verdict per input line.
// Never include the model's text in a parse error.
func ParseGoal(reply string, count int) (*GoalAnswer, error) {
	var answer struct {
		Criteria []struct {
			Criterion int            `json:"criterion"`
			Verdict   string         `json:"verdict"`
			FollowUp  jsontext.Value `json:"follow_up"`
		} `json:"criteria"`
	}
	if count <= 0 || json.Unmarshal([]byte(reply), &answer, json.RejectUnknownMembers(true)) != nil || len(answer.Criteria) != count {
		return nil, errGoalAnswer
	}
	out := &GoalAnswer{lines: make([]goalVerdict, count)}
	for _, c := range answer.Criteria {
		if c.Criterion < 1 || c.Criterion > count || out.lines[c.Criterion-1].verdict != "" {
			return nil, errGoalAnswer
		}
		v := goalVerdict{verdict: c.Verdict}
		switch c.Verdict {
		case goalMet, goalNotMet, goalUnclear, goalAfterRollout:
			if c.FollowUp != nil {
				return nil, errGoalAnswer
			}
		case goalRemaining:
			if json.Unmarshal(c.FollowUp, &v.followUp) != nil || !validGoalKey(v.followUp) {
				return nil, errGoalAnswer
			}
		default:
			return nil, errGoalAnswer
		}
		out.lines[c.Criterion-1] = v
	}
	return out, nil
}

// GoalFindings verifies each distinct follow-up once. Only the service writes
// public text, including when a follow-up fails verification.
func GoalFindings(ctx context.Context, tracker GoalTracker, goal Goal, in PromptInput, answer *GoalAnswer) ([]Finding, error) {
	if !validGoalKey(goal.Key) || answer == nil || len(answer.lines) == 0 || len(answer.lines) != len(goal.Lines) {
		return nil, errGoalAnswer
	}
	class := goalClass(goal, in.ChangedFiles)
	named := goalKey.FindAllString(in.Body, -1)
	open := make(map[string]bool)
	var findings []Finding
	for i, line := range answer.lines {
		v := line.verdict
		if v == goalMet {
			continue
		}
		if v == goalRemaining {
			key := line.followUp
			if _, seen := open[key]; !seen && key != goal.Key && slices.Contains(named, key) {
				if tracker == nil {
					return nil, fmt.Errorf("%w: no goal tracker", errOutage)
				}
				ok, err := tracker.IsOpen(ctx, key)
				if err != nil {
					return nil, err
				}
				open[key] = ok
			}
			if !open[key] {
				v = goalNotMet
			}
		}
		findings = append(findings, criterionFinding(goal.Key, i+1, v, class))
	}
	return findings, nil
}

// criterionFinding takes no issue text, model prose or follow-up key.
func criterionFinding(key string, number int, verdict, class string) Finding {
	f := Finding{
		ID: fmt.Sprintf("%s:goal:criterion-%d", key, number), Severity: SeverityMedium, Verdict: verdict,
		Title: fmt.Sprintf("%s criterion %d ", key, number),
	}
	switch verdict {
	case goalNotMet:
		f.Title += "not met"
		f.Detail = "The change does not meet this criterion."
	case goalUnclear:
		f.Title += "unverified"
		f.Detail = "The change does not show whether it meets this criterion."
		f.Kind = KindEvidence
	case goalAfterRollout:
		f.Title += "needs a check after rollout"
		f.Detail = "The delivery owner checks this criterion after rollout."
		f.Severity = SeverityLow
	case goalRemaining:
		f.Title += "has an open follow-up"
		f.Detail = "The PR names an open issue for the remaining work."
		f.Severity = SeverityLow
	}
	if class != "" && (verdict == goalNotMet || verdict == goalUnclear) {
		f.Severity, f.Advisory = SeverityLow, true
		f.Title += " (advisory)"
		f.Detail += " This finding is advisory on a " + class + " PR."
	}
	f.Detail += goalWake
	return f
}

var spikeTitle = regexp.MustCompile(`(?i)^spike(?:[^\pL\pN]|$)`)

// goalClass follows projects/factory/REVIEW.md. GitHub can cut a listing
// at 3000 files. Both sides of a rename must qualify.
func goalClass(goal Goal, files []PullRequestFile) string {
	if len(files) == 0 || len(files) >= 3000 {
		return ""
	}
	allDocs, allTests := true, true
	var hasDocs, hasTests bool
	for _, f := range files {
		paths := []string{f.Path}
		if f.PreviousPath != "" || f.Status == "renamed" {
			paths = append(paths, f.PreviousPath)
		}
		for _, p := range paths {
			parts := strings.Split(p, "/")
			dirs, base := parts[:len(parts)-1], parts[len(parts)-1]
			if base == "" || slices.Contains(dirs, "templates") {
				return ""
			}
			lower := strings.ToLower(base)
			docs := strings.HasSuffix(lower, ".md") || strings.HasSuffix(lower, ".markdown") || slices.Contains(dirs, "docs")
			test := strings.HasSuffix(base, "_test.go") || strings.HasSuffix(base, "_test.py") ||
				(strings.HasPrefix(base, "test_") && strings.HasSuffix(base, ".py")) || slices.Contains(dirs, "tests")
			allDocs, allTests = allDocs && docs, allTests && test
			hasDocs, hasTests = hasDocs || docs, hasTests || test
		}
	}
	switch {
	case allDocs:
		return "docs"
	case allTests:
		return "test"
	case hasDocs && hasTests:
		return ""
	}
	if goal.TrustedText && spikeTitle.MatchString(strings.TrimSpace(goal.Title)) {
		return "spike"
	}
	return ""
}
