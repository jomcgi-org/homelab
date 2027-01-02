package clusterop

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
)

const (
	// CheckName is the check run of the capacity review. It is never a success:
	// neutral says that it stops nothing, and failure that it blocks.
	CheckName = "cluster capacity"

	conclusionNeutral = "neutral"
	commentMarker     = "<!-- factory-capacity-v1 -->"
	// reviewBudget bounds the capacity review, so the code review keeps its time.
	reviewBudget = 45 * time.Second
	maxPaths     = 5
)

// PRReviewer adds the capacity review to the last activity of PRReviewWorkflow.
// The workflow has no new command, so an open run replays as before. The result
// is a check run and a comment of its own, and not a finding of the code review:
// a stored review has the basis hash of its inputs, and the headroom of the
// cluster is not one of them.
type PRReviewer struct {
	*review.ReviewApplyActivities
	// Enforce makes the answer a gate of the code review, and the gate fails
	// closed: an error or an incomplete answer never passes. Without it, the
	// capacity review blocks nothing.
	Enforce bool
	Querier Querier
	Intents WriteIntents
	Metrics *ReviewMetrics
	Now     func() time.Time
}

// VerifyAndPublishReview reviews the capacity, and then publishes the review. The
// answer goes to the verdict in this process. The check run on GitHub is only for
// people, because another App can write one with the same name.
func (p *PRReviewer) VerifyAndPublishReview(ctx context.Context, in review.VerifyAndPublishInput) (review.VerifyAndPublishResult, error) {
	if p.ReviewApplyActivities == nil {
		return review.VerifyAndPublishResult{}, errors.New("review activities are not configured")
	}
	blocks, err := p.reviewCapacity(ctx, in)
	if err != nil {
		p.Metrics.Record(prKey(in), p.mode(), OutcomeUnknown)
		if p.Enforce {
			return review.VerifyAndPublishResult{}, fmt.Errorf("capacity review: %w", err)
		}
		slog.WarnContext(ctx, "the capacity review failed and blocks nothing", "pr", prKey(in), "head", in.ExpectedHeadSHA, "error", err)
	}
	if blocks && p.Enforce {
		in.PendingGates = append(in.PendingGates, CheckName)
	}
	return p.ReviewApplyActivities.VerifyAndPublishReview(ctx, in)
}

func (p *PRReviewer) mode() string {
	if p.Enforce {
		return ModeEnforce
	}
	return ModeObserve
}

func (p *PRReviewer) now() time.Time {
	if p.Now != nil {
		return p.Now().UTC()
	}
	return time.Now().UTC()
}

func prKey(in review.VerifyAndPublishInput) string {
	return fmt.Sprintf("%s/%s#%d", in.Owner, in.Repo, in.PRNumber)
}

// intentKey names the pull request in the record of the write intents.
func intentKey(in review.VerifyAndPublishInput) string {
	return fmt.Sprintf("capacity:%s:%s:%d", in.Owner, in.Repo, in.PRNumber)
}

// ownCheck says if the review App made a check run for the head. Another App, and
// a commit status, can have the same name.
func ownCheck(c review.CheckRun, head string) bool {
	return c.Name == CheckName && c.HeadSHA == head && !c.IsStatus && c.AppSlug == review.DefaultCheckApp
}

func ownComment(c review.Comment) bool {
	return strings.EqualFold(c.Author, review.DefaultCheckApp+"[bot]") && strings.HasPrefix(c.Body, commentMarker)
}

// reviewCapacity says if the capacity of the cluster blocks the pull request.
func (p *PRReviewer) reviewCapacity(ctx context.Context, in review.VerifyAndPublishInput) (bool, error) {
	if in.GateOnly || in.Split || in.NoReport != "" || in.ShadowMode || p.DefaultShadowMode {
		return false, nil // none of these gives a check that passes
	}
	if p.Querier == nil && !p.Enforce {
		return false, nil
	}
	if p.Querier == nil || p.GitHubReader == nil || p.GitHubWriter == nil || p.Intents == nil {
		return false, errors.New("Prometheus, GitHub or the write intents are not configured")
	}
	ctx, cancel := context.WithTimeout(ctx, reviewBudget)
	defer cancel()
	pr, err := p.GitHubReader.GetPullRequest(ctx, in.Owner, in.Repo, in.PRNumber)
	if err != nil {
		return false, fmt.Errorf("read the pull request: %w", err)
	}
	if !p.Policy.InScope(in.Owner+"/"+in.Repo, pr) || pr.HeadSHA != in.ExpectedHeadSHA {
		return true, nil // nobody reviewed the capacity of the expected head
	}
	files, err := p.readFiles(ctx, in, pr)
	if err != nil {
		return false, err
	}
	change := Detect(files)
	if !change.Triggered() {
		if err := p.supersede(ctx, in, pr.HeadSHA); err != nil {
			slog.WarnContext(ctx, "an old capacity comment stays", "pr", prKey(in), "error", err)
		}
		return false, nil
	}
	checks, err := p.GitHubReader.ListCheckRuns(ctx, in.Owner, in.Repo, pr.HeadSHA)
	if err != nil {
		return false, fmt.Errorf("list the checks: %w", err)
	}
	last := review.CheckRun{}
	for _, c := range checks {
		if ownCheck(c, pr.HeadSHA) && c.ID > last.ID {
			last = c
		}
	}
	if err := p.settleSeen(ctx, in, last.ExternalID); err != nil {
		return false, err
	}
	if !p.Enforce && last.ID != 0 && !strings.Contains(last.Title, unknownTitle) {
		return false, nil // one observation for each head
	}

	headroom := ReadHeadroom(ctx, p.Querier)
	if err := ctx.Err(); err != nil {
		return false, fmt.Errorf("read the headroom: %w", err)
	}
	result := Assess(change, headroom)
	blocks := false
	if (result.Tight || len(result.Unknown) > 0) && p.Enforce && !in.AuthorApproved {
		waived, err := review.CheckAuthorshipWaiver(ctx, p.ReviewApplyActivities, in.Owner, in.Repo, pr)
		if err != nil {
			return false, err
		}
		if !waived {
			accepted, err := p.accepted(ctx, in, pr.HeadSHA)
			if err != nil {
				return false, err
			}
			blocks = !accepted
		}
	}
	outcome := OutcomeFits
	switch {
	case result.Tight && blocks:
		outcome = OutcomeBlocked
	case result.Tight:
		outcome = OutcomeWouldBlock
	case len(result.Unknown) > 0:
		outcome = OutcomeUnknown
	}
	text := p.report(change, result, blocks, pr.HeadSHA)
	conclusion := conclusionNeutral
	if blocks {
		conclusion = review.ConclusionFailure
	}
	if last.ID != 0 && last.Conclusion == conclusion && last.Title == text.title {
		return blocks, nil // the numbers move all the time, and the answer did not
	}

	// The check is the record that this head is done, so it comes last.
	if err := p.comment(ctx, in, pr.HeadSHA, text, outcome != OutcomeFits); err != nil {
		return blocks, err
	}
	if err := p.check(ctx, in, pr.HeadSHA, conclusion, text, last.ID); err != nil {
		return blocks, err
	}
	p.Metrics.Record(prKey(in), p.mode(), outcome)
	level := slog.LevelInfo
	if outcome != OutcomeFits {
		level = slog.LevelWarn
	}
	slog.Log(ctx, level, "capacity review", "pr", prKey(in), "head", pr.HeadSHA, "mode", p.mode(), "outcome", outcome,
		"triggers", change.Kinds(), "memory_ratio_after", result.Memory, "pressure_level", headroom.Level, "reasons", result.Reasons, "unknown", result.Unknown)
	return blocks, nil
}

// accepted says if a human approver approved this head. That accepts its use of
// capacity too, so a person can always end a block.
func (p *PRReviewer) accepted(ctx context.Context, in review.VerifyAndPublishInput, head string) (bool, error) {
	reviews, err := p.GitHubReader.ListPullRequestReviews(ctx, in.Owner, in.Repo, in.PRNumber)
	if err != nil {
		return false, fmt.Errorf("list the reviews: %w", err)
	}
	return review.LatestExactHeadApprover(p.Policy.HumanApprovers, reviews, head, time.Time{}) != "", nil
}

type reportText struct{ title, body string }

// unknownTitle is the title of an answer that is not complete.
const unknownTitle = "he capacity review has no complete answer for this pull request"

func (p *PRReviewer) report(c Change, a Assessment, blocks bool, head string) reportText {
	title, until := "The cluster has room for this pull request", ""
	switch {
	case a.Tight:
		title, until = "The cluster has no room for this pull request", "the cluster has room, the pull request is smaller"
	case len(a.Unknown) > 0:
		title, until = "T"+unknownTitle, "the answer is complete"
	case !c.Grows:
		title = "This pull request asks for no more capacity"
	}
	mode := "This does not block the merge."
	switch {
	case blocks:
		mode = "This blocks the merge until " + until + ", or a human approver approves this head."
	case !p.Enforce:
		title = "Observe mode: " + strings.ToLower(title[:1]) + title[1:]
		mode = "Observe mode: this does not block the merge."
	}
	var b strings.Builder
	heading := strings.TrimPrefix(title, "Observe mode: ")
	fmt.Fprintf(&b, "**Cluster capacity: %s.** %s\n", strings.ToLower(heading[:1])+heading[1:], mode)
	section := func(name string, lines []string, mark func(int) string) {
		if len(lines) == 0 {
			return
		}
		fmt.Fprintf(&b, "\n%s\n\n", name)
		for i, l := range lines {
			fmt.Fprintf(&b, "%s %s\n", mark(i), l)
		}
	}
	dash := func(int) string { return "-" }
	section("Why:", a.Reasons, dash)
	section("Not known:", short(a.Unknown), dash)
	section("Add or drop, the recommended choice first:", a.Options, func(i int) string { return fmt.Sprintf("%d.", i+1) })
	var asks []string
	for _, t := range c.Triggers {
		asks = append(asks, fmt.Sprintf("%s in %s", strings.ReplaceAll(t.Kind, "_", " "), codeSpan(t.Path)))
	}
	section("What changes:", short(asks), dash)
	known := "Requests change"
	if len(c.Unknown) > 0 {
		known = "The requests that the files show change"
	}
	facts := []string{fmt.Sprintf("%s by %s memory, %s CPU and %s storage.", known, bytesText(c.Memory), coresText(c.CPU), bytesText(c.Storage))}
	if a.Memory > 0 {
		facts = append(facts, fmt.Sprintf("The fullest node is at %s of its memory at p95 after the merge. The limit is %s.", percent(a.Memory), percent(MaxMemoryRatio)))
	}
	section("Numbers:", append(facts, short(a.Notes)...), dash)
	fmt.Fprintf(&b, "\nHead `%s`.\n", head)
	return reportText{title: title, body: b.String()}
}

// short bounds a list of the report.
func short(lines []string) []string {
	if more := len(lines) - maxPaths; more > 0 {
		return append(lines[:maxPaths:maxPaths], fmt.Sprintf("%d more.", more))
	}
	return lines
}

// check publishes the answer as a check run. after is the last check run of the
// head, so an answer that comes back later is a new write.
func (p *PRReviewer) check(ctx context.Context, in review.VerifyAndPublishInput, head, conclusion string, text reportText, after int64) error {
	err := writeOnce(ctx, p.Intents, p.now(), keyedWrite{
		key: intentKey(in), kind: intentCheck,
		id: writeID(intentCheck, in, head, conclusion+text.title) + ":" + strconv.FormatInt(after, 10),
		find: func(ctx context.Context, id string) (string, bool, error) {
			checks, err := p.GitHubReader.ListCheckRuns(ctx, in.Owner, in.Repo, head)
			if err != nil {
				return "", false, fmt.Errorf("list the checks: %w", err)
			}
			for _, c := range checks {
				if ownCheck(c, head) && c.ExternalID == id {
					return strconv.FormatInt(c.ID, 10), true, nil
				}
			}
			return "", false, nil
		},
		write: func(ctx context.Context, id string) (string, error) {
			now := p.now()
			run, err := p.GitHubWriter.CreateCheckRun(ctx, in.Owner, in.Repo, review.CheckRunWrite{
				Name: CheckName, HeadSHA: head, ExternalID: id,
				Status: "completed", Conclusion: conclusion, StartedAt: &now, CompletedAt: &now,
				Title: text.title, Summary: text.body,
			})
			if err != nil || run == nil {
				return "", err
			}
			return strconv.FormatInt(run.ID, 10), nil
		},
	})
	if err != nil {
		return fmt.Errorf("publish the check: %w", err)
	}
	return nil
}

// writeID names a write by its action, pull request, head and answer.
func writeID(kind string, in review.VerifyAndPublishInput, head, answer string) string {
	return fmt.Sprintf("%s:%s:%s:%d:%s:%s", kind, in.Owner, in.Repo, in.PRNumber, head, digest(answer))
}

// settleSeen settles the intent of a write that GitHub shows, when its answer was
// lost.
func (p *PRReviewer) settleSeen(ctx context.Context, in review.VerifyAndPublishInput, id string) error {
	if id == "" {
		return nil
	}
	state, err := p.Intents.GetWorkItemState(ctx, intentKey(in))
	if err != nil {
		return fmt.Errorf("read the write intents: %w", err)
	}
	for _, i := range state.Intents {
		if i.IntentID == id && i.Status == author.IntentStatusReserved {
			if _, err := p.Intents.SettleWriteIntent(ctx, intentKey(in), id, author.SettleIntentRequest{Status: author.IntentStatusSettled}); err != nil {
				return fmt.Errorf("settle a write: %w", err)
			}
		}
	}
	return nil
}

// writtenBy finds the intent of a comment in its second line.
var writtenBy = regexp.MustCompile(`^<!-- factory-capacity-v1 -->\n<!-- capacity-write ([^ ]+) -->`)

// comment writes the trade-off on the pull request. Without create, it only
// corrects a comment that is there.
func (p *PRReviewer) comment(ctx context.Context, in review.VerifyAndPublishInput, head string, text reportText, create bool) error {
	current := func(ctx context.Context) (review.Comment, string, error) {
		comments, err := p.GitHubReader.ListPullRequestComments(ctx, in.Owner, in.Repo, in.PRNumber)
		if err != nil {
			return review.Comment{}, "", fmt.Errorf("list the comments: %w", err)
		}
		for _, c := range comments {
			if ownComment(c) {
				id := ""
				if m := writtenBy.FindStringSubmatch(c.Body); m != nil {
					id = m[1]
				}
				return c, id, nil
			}
		}
		return review.Comment{}, "", nil
	}
	old, oldID, err := current(ctx)
	if err != nil {
		return err
	}
	if old.ID == 0 && !create {
		return nil
	}
	if err := p.settleSeen(ctx, in, oldID); err != nil {
		return err
	}
	id := writeID(intentComment, in, head, text.title)
	if strings.HasPrefix(oldID, id+":") {
		return nil
	}
	err = writeOnce(ctx, p.Intents, p.now(), keyedWrite{
		key: intentKey(in), kind: intentComment, id: id + ":" + digest(old.Body),
		find: func(ctx context.Context, id string) (string, bool, error) {
			c, seen, err := current(ctx)
			return strconv.FormatInt(c.ID, 10), seen == id, err
		},
		write: func(ctx context.Context, id string) (string, error) {
			n, err := p.GitHubWriter.UpsertReviewComment(ctx, in.Owner, in.Repo, in.PRNumber, review.CommentWrite{
				Marker: commentMarker, Body: commentMarker + "\n<!-- capacity-write " + id + " -->\n" + text.body,
			})
			return strconv.FormatInt(n, 10), err
		},
	})
	if err != nil {
		return fmt.Errorf("publish the comment: %w", err)
	}
	return nil
}

// supersede corrects the comment of an earlier head when this head asks for no
// capacity.
func (p *PRReviewer) supersede(ctx context.Context, in review.VerifyAndPublishInput, head string) error {
	return p.comment(ctx, in, head, reportText{
		title: "superseded",
		body:  fmt.Sprintf("**Cluster capacity: superseded.** This head asks for no capacity, so the earlier trade-off does not apply.\n\nHead `%s`.\n", head),
	}, false)
}

// codeSpan shows a path of the pull request, which its author chose.
func codeSpan(s string) string {
	s = strings.Map(func(r rune) rune {
		if r == '`' || r < ' ' || r == 0x7f {
			return '?'
		}
		return r
	}, s)
	if r := []rune(s); len(r) > 200 {
		s = string(r[:200]) + "…"
	}
	return "`" + s + "`"
}
