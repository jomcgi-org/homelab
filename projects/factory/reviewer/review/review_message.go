package review

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/jomcgi/homelab/projects/factory/connector/github"
	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// trustedComments are the PR's review bodies and comments from trusted
// logins; dropped counts the others.
func (e *Engine) trustedComments(ctx context.Context, b *Binding, pr github.PullRequest) (out []github.Comment, dropped int, err error) {
	reviews, err := e.gh.PullRequestReviews(ctx, b.repo(), pr.Number)
	if err != nil {
		return nil, 0, err
	}
	comments, err := e.gh.PullRequestComments(ctx, b.repo(), pr.Number)
	if err != nil {
		return nil, 0, err
	}
	for _, r := range reviews {
		comments = append(comments, github.Comment{Author: r.Author, Body: r.Body})
	}
	for _, c := range comments {
		switch {
		case machineComment(c.Body):
			dropped++
		case strings.TrimSpace(c.Body) == "", e.ownComment(c), e.cfg.Semgrep != nil && strings.EqualFold(c.Author, semgrepAuthor):
		case authorControlsComment(c) && containsFold(b.TrustedCommenters, c.Author):
			out = append(out, c)
		default:
			dropped++
		}
	}
	if len(out) > maxComments {
		out = out[len(out)-maxComments:]
	}
	return out, dropped, nil
}

// decisionPrompt is the stamp of each of Joe's decision comments a review
// task shows, and the highest such comment ID.
func decisionPrompt(b *Binding, pr github.PullRequest, comments []github.Comment) (stamps []DecisionStamp, highest int64) {
	for _, c := range joeDecisions(b, pr, comments).Comments {
		highest = max(highest, c.ID)
		if c.ID > 0 && c.UpdatedAt != "" {
			stamps = append(stamps, DecisionStamp{ID: c.ID, Hash: bodyHash(c.Body), UpdatedAt: c.UpdatedAt})
		}
	}
	return stamps, highest
}

// message builds an attempt's review task, including its quota retry identity.
// It is built once per dispatch:
// kagent rejects a message ID sent again with other content. A message that
// resumes the previous head's session names it and adds "/resume" to its
// ID; any other names no session, so kagent opens a fresh one for it.
func (e *Engine) message(ctx context.Context, b *Binding, pr github.PullRequest, run *github.CheckRun, in *inputs, attempt, quotaRetry int, refused bool, l *slog.Logger) (*kagent.Message, error) {
	repo := b.repo()
	rules, err := LoadRules(ctx, e.gh, repo, b.BaseBranch, changedPaths(in.files), b.ContextDocs)
	if err != nil {
		e.ghError(ctx, l, b, "rules", err)
		return nil, err
	}
	comments, dropped, err := e.trustedComments(ctx, b, pr)
	if err != nil {
		e.ghError(ctx, l, b, "comments", err)
		return nil, err
	}
	in.promptVersions, in.decisionComment = decisionPrompt(b, pr, comments)
	in.basis = reviewBasis(b, pr, comments, rules, e.promptRevision(ctx, b, l), e.cfg.ModelChecks)
	cited := e.citedEvidence(ctx, b, pr, l)
	interdiff, err := e.interdiff(ctx, b, pr, in, l)
	if err != nil {
		return nil, err
	}
	scope, err := e.laterScope(ctx, b, pr, in, l)
	if err != nil {
		return nil, err
	}
	if !in.prior.ClearedComplete() {
		scope = nil // A fixed finding missing from the record could be lowered.
	}
	commits := e.commitMessages(ctx, b, pr, in.priorHead, l)
	plan := sessionPlan{rules: rulesDigest(rules)}
	plan.resume, plan.reason = e.resumable(ctx, b, pr, in, attempt, refused, l)
	if plan.reason == reasonUnsettled || plan.reason == reasonUnreadable {
		return nil, errUnsettledTurn
	}
	pin := PromptInput{
		ModelChecks: e.cfg.ModelChecks,
		Repo:        repo, Number: pr.Number, URL: pr.URL, Base: b.BaseBranch, SHA: pr.HeadSHA,
		Title: pr.Title, Body: pr.Body, Author: pr.Author, Files: in.files, Rules: rules,
		OptionalIDs: in.prior.OptionalIDs, Previous: in.prior.Previous(), Cleared: joeDecisions(b, pr, comments).Revalidate(in.prior.Cleared), PreviousHead: in.priorHead, Interdiff: interdiff, Scope: scope, PreviousUnknown: in.priorUnknown,
		Resumed: plan.resume != nil, RulesHeld: plan.resume != nil && plan.rules != "" && plan.resume.Rules == plan.rules,
		Comments: comments, DroppedComments: dropped, Cited: cited, Commits: &commits, Gate: in.gate, Attempt: attempt,
		InvariantScopes: in.invariantScopes, InvariantBase: in.invariantBase, CheckName: e.cfg.CheckName, Semgrep: in.semgrep,
	}
	text, scopeName := Prompt(pin), pin.ReviewScope()
	trace.SpanFromContext(ctx).SetAttributes(attribute.String("review.scope", scopeName))
	id, contextID := AttemptMessageID(repo, pr.Number, pr.HeadSHA, run.ID, attempt), ""
	if plan.resume != nil {
		id, contextID = id+"/resume", plan.resume.ContextID
	}
	// The immutable receipt must name the exact ID sent to kagent, including
	// replacement tasks after quota resets. Never mutate it after recording.
	if quotaRetry > 0 {
		id += fmt.Sprintf("/quota-%d", quotaRetry)
	}
	in.plan = plan
	msg := &kagent.Message{
		MessageID: id,
		ContextID: contextID,
		Parts:     []kagent.Part{{Text: text}},
		Metadata: map[string]any{
			"factory.jomcgi.dev/repository":   repo,
			"factory.jomcgi.dev/pull-request": pr.Number,
			"factory.jomcgi.dev/head":         pr.HeadSHA,
		},
	}
	if err := e.recordProvenance(ctx, b, in, msg, rules.Commit); err != nil {
		return nil, err
	}
	l.InfoContext(ctx, "review task built", "message_id", msg.MessageID, "attempt", attempt,
		"rules", rules.Paths(), "rules_commit", rules.Commit, "previous_head", in.priorHead, "previous_unknown", in.priorUnknown,
		"previous_findings", len(in.prior.Previous()), "trusted_comments", len(comments), "dropped_comments", dropped,
		"cited", len(cited), "commits", len(commits.List), "commits_since", commits.Since, "commits_unread", commits.Unread,
		"path", plan.path(), "reason", plan.reason, "scope", scopeName, "context_id", contextID, "prompt_bytes", len(text))
	return msg, nil
}

// interdiff is what changed since the previous reviewed head, read once per
// review: nil for a first review, a same-head review, or a head GitHub no
// longer has.
func (e *Engine) interdiff(ctx context.Context, b *Binding, pr github.PullRequest, in *inputs, l *slog.Logger) (*github.CommitComparison, error) {
	if in.prior.Incomplete {
		in.since, in.compared = nil, true
		return nil, nil
	}
	if in.compared || in.priorHead == "" || in.priorHead == pr.HeadSHA {
		return in.since, nil
	}
	d, err := e.gh.CompareCommits(ctx, b.repo(), in.priorHead, pr.HeadSHA)
	if err != nil && !errors.Is(err, github.ErrNotFound) {
		e.ghError(ctx, l, b, "compare", err)
		return nil, err
	}
	in.since, in.compared = d, true
	return d, nil
}

// laterScope is the scope a later head's new findings are held to, read
// once per review: the hunks changed since the previous reviewed head, or
// after a rebase the files whose own diff changed (RebasedScope). It is nil
// for a first review, a missing or truncated interdiff, or a rebase whose
// earlier diff the service cannot read; the whole change is then reviewed
// again at full severity.
func (e *Engine) laterScope(ctx context.Context, b *Binding, pr github.PullRequest, in *inputs, l *slog.Logger) (*Scope, error) {
	if in.scoped {
		return in.scope, nil
	}
	d, err := e.interdiff(ctx, b, pr, in, l)
	if err != nil {
		return nil, err
	}
	s := LaterScope(in.priorHead, d)
	if s == nil && d != nil && d.Status == "diverged" && in.priorHead != "" {
		before, err := e.gh.CompareCommits(ctx, b.repo(), b.BaseBranch, in.priorHead)
		switch {
		case err != nil && !errors.Is(err, github.ErrNotFound):
			e.ghError(ctx, l, b, "compare", err)
			return nil, err
		case err == nil && before != nil:
			s = RebasedScope(in.priorHead, before.Files, in.files, !before.Truncated && len(in.files) < github.MaxFilePages*100)
		}
	}
	in.scope, in.scoped = s, true
	return s, nil
}
