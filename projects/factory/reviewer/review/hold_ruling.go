package review

import (
	"context"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/jomcgi/homelab/projects/factory/connector/github"
	"github.com/jomcgi/homelab/projects/factory/connector/holdruling"
	"github.com/jomcgi/homelab/projects/factory/connector/itsaplan"
)

// Arbiter rulings on coder holds (projects/factory/ARCHITECTURE.md "Arbiter
// first on coder holds"). When the Arbiter relaxes a hold, the connector
// posts the ruling on the goal issue with the holdruling marker. With
// Config.HoldRulings, the goal check reads it as the "linked trusted
// decision" that a not_met or unclear finding asks for, for the named
// criteria only:
//
//   - the factory coordinator account posted the comment, and nobody
//     edited it;
//   - its first line is the marker, for this issue, and its digest matches
//     the issue's current description;
//   - the head touches no human-gate path, INVARIANTS.yaml or the threat
//     model.
//
// A moved criterion that the goal check finds not_met or unclear becomes a
// low deferred finding (applyRulings): a follow-up issue after the merge.
// The stated problem, every code finding and the human gate are unchanged.

// RulingEvidence is one trusted relax ruling. It is part of the issue
// evidence, so a new ruling changes the digest and runs the goal check
// again.
type RulingEvidence struct {
	Comment int64             `json:"comment"`
	Moves   []holdruling.Move `json:"moves"`
}

// coordinatorAgent is the itsaplan account the connector posts with.
const coordinatorAgent = "factory-coordinator"

// rulingBlocked reports a head whose changed paths keep every ruling out:
// Joe alone decides those (holdruling.PathLimit, humanGatePaths).
func rulingBlocked(b *Binding, files []github.PullRequestFile) bool {
	for _, f := range files {
		for _, p := range []string{f.Path, f.PreviousPath} {
			if p != "" && (holdruling.PathLimit(p) != "" || matchAny(b.HumanGatePaths, p)) {
				return true
			}
		}
	}
	return false
}

// holdRulings reads the trusted relax rulings on the goal issue. A failed
// read returns its error, and the head waits like any other evidence read.
func (e *Engine) holdRulings(ctx context.Context, p *itsaplan.Project, goal *itsaplan.Issue) ([]RulingEvidence, error) {
	var coordinator string
	for _, account := range p.Assignees {
		if account.Kind == "agent" && account.Username == coordinatorAgent {
			coordinator = account.UserID
			break
		}
	}
	if coordinator == "" {
		return nil, nil
	}
	items, err := e.cfg.Itsaplan.RecentComments(ctx, goal.ID)
	if err != nil {
		return nil, err
	}
	digest := holdruling.TextDigest(goal.Description)
	var out []RulingEvidence
	for _, item := range items {
		if item.IssueID != goal.ID || item.Kind != "comment" || item.ActorUserID != coordinator || !item.OriginalComment() ||
			!strings.HasPrefix(item.Body, holdruling.MarkerPrefix) {
			continue
		}
		m, ok := holdruling.ParseMarker(item.Body)
		if !ok || m.Issue != goal.Identifier || m.Digest != digest {
			continue
		}
		out = append(out, RulingEvidence{Comment: item.ID, Moves: m.Moves})
	}
	slices.SortFunc(out, func(a, b RulingEvidence) int { return int(a.Comment - b.Comment) })
	return out, nil
}

// rulingMoves maps each moved criterion to its destination. The earliest
// ruling for a criterion stands.
func rulingMoves(in *IssueContext) map[int]string {
	if in == nil || len(in.Rulings) == 0 {
		return nil
	}
	out := map[int]string{}
	for _, r := range in.Rulings {
		for _, m := range r.Moves {
			if _, seen := out[m.Criterion]; !seen {
				out[m.Criterion] = m.To
			}
		}
	}
	return out
}

// applyRulings moves each ruled criterion that the goal check found
// not_met or unclear: to owned (a follow-up) or after_rollout (an
// activation step), and records the move in Ruled. It never changes the
// overall verdict, a met criterion, or a criterion the ruling does not name.
func applyRulings(g *GoalCheck, in *IssueContext) {
	moves := rulingMoves(in)
	if g == nil || len(moves) == 0 {
		return
	}
	for i, c := range g.Criteria {
		to, ok := moves[c.Criterion]
		if !ok || (c.Verdict != goalNotMet && c.Verdict != goalUnclear) {
			continue
		}
		if g.Ruled == nil {
			g.Ruled = map[string]string{}
		}
		g.Ruled[strconv.Itoa(c.Criterion)] = to
		g.Criteria[i].Verdict = goalOwned
		if to == holdruling.ToActivation {
			g.Criteria[i].Verdict = goalLive
		}
	}
}

// rulingFinding is the low deferred finding for a ruled criterion. Each
// word is the service's.
func rulingFinding(key string, n int, to string) Finding {
	id := key + ":goal:criterion-" + strconv.Itoa(n)
	f := Finding{
		ID: id, Severity: SeverityLow, Defer: true, Verdict: goalOwned,
		Title:  key + " criterion " + strconv.Itoa(n) + ": moved to a follow-up by an Arbiter ruling",
		Detail: holdruling.FollowUpMark + key + " moves criterion " + strconv.Itoa(n) + " out of this PR to a follow-up issue. The connector files it after the merge.",
	}
	if to == holdruling.ToActivation {
		// The verdict stays goalOwned for both moves: Assess always defers
		// an owned low finding, so a moved criterion never falls into the
		// optional overflow, which files no follow-up.
		f.Title = key + " criterion " + strconv.Itoa(n) + ": moved to a step after rollout by an Arbiter ruling"
		f.Detail = holdruling.FollowUpMark + key + " moves criterion " + strconv.Itoa(n) +
			" to a step after rollout. The head commit's Activation step names it, and the connector files a follow-up after the merge."
	}
	return f
}

// rulingPrompt tells the goal check which criteria a ruling moved.
func rulingPrompt(in *IssueContext) string {
	moves := rulingMoves(in)
	if len(moves) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("## Arbiter rulings\n\nThe service verified an Arbiter ruling on this issue: a trusted decision that moves these criteria out of this PR. " +
		"The service applies it itself. Judge each criterion as usual. A moved criterion is not evidence either way about the stated problem: " +
		"judge the stated problem only on what the reviewed tree does, and a moved criterion never makes it addressed.\n\n")
	for _, n := range slices.Sorted(maps.Keys(moves)) {
		to := "a follow-up issue"
		if moves[n] == holdruling.ToActivation {
			to = "a step after rollout"
		}
		b.WriteString("- criterion " + strconv.Itoa(n) + ": moved to " + to + "\n")
	}
	return b.String() + "\n"
}
