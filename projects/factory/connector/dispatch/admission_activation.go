package dispatch

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/jomcgi/homelab/projects/factory/connector/github"
	"github.com/jomcgi/homelab/projects/factory/connector/itsaplan"
	"github.com/jomcgi/homelab/projects/factory/connector/store"
)

// Start on merge (HOME-1741, specs/admission.tla). A blocker whose delivery
// merged and whose only open work is its Activate follow-up satisfies
// admission. The blocker itself does not change: it stays In Progress with
// its follow-up, and the activation still happens.
//
//	blocker state        open PR names it   label human   only open blocker    admission
//	completed            -                  -             -                    satisfied
//	started              no                 no            its Activate ticket  satisfied (release)
//	started              yes                -             -                    holds
//	started              -                  yes           -                    holds
//	canceled, other      -                  -             -                    holds
//
// Joe's decision: https://factory-plan.jomcgi.dev/factory/issue/HOME-1741#comment-26436

// activationCacheKey keeps one admission pass's project and open-PR reads.
type activationCacheKey struct{}

type activationCache struct {
	project *itsaplan.Project
	prs     map[string][]github.PullRequest // by binding repo
}

// openPullLister is the GitHub listing that the release check reads. The
// production client has it; an engine without it never releases.
type openPullLister interface {
	ListPullRequests(ctx context.Context, repo, base string) ([]github.PullRequest, bool, error)
}

// activationRelease names a blocker that a run no longer waits for.
type activationRelease struct {
	blocker, activation string
	blockerID           int64
}

// mergedAwaitingActivation returns the key of the blocker's open Activate
// follow-up when the blocker satisfies admission under Start on merge, or
// "" when it still blocks. A read failure keeps the hold, as today: only
// errAdmissionChanged and fatal errors return.
func (e *Engine) mergedAwaitingActivation(ctx context.Context, r *store.Run, b *Binding, blocker *itsaplan.Issue, states map[int64]string) (string, error) {
	if states[blocker.ColumnID] != "started" || blocker.ArchivedAt != nil {
		return "", nil
	}
	key, err := e.activationOnly(ctx, r, b, blocker, states)
	if err != nil {
		if errors.Is(err, errAdmissionChanged) || fatal(err) {
			return "", err
		}
		e.log.WarnContext(ctx, "admission kept a merged blocker's hold: evidence unreadable",
			"run", r.ID, "issue", r.IssueKey, "blocker", blocker.Identifier, "error", err)
		return "", nil
	}
	return key, nil
}

// activationOnly applies the Start on merge rule to one started blocker.
//
// invariant: HOME-1741-1
func (e *Engine) activationOnly(ctx context.Context, r *store.Run, b *Binding, blocker *itsaplan.Issue, states map[int64]string) (string, error) {
	// The only open blockers are the connector's Activate follow-ups for
	// this blocker. Any other open work, or none at all, keeps the hold.
	prefix := activationTitlePrefix + blocker.Identifier + ":"
	var follow []itsaplan.IssueRef
	for _, l := range blocker.Links {
		if !l.BlockedBy() {
			continue
		}
		s := states[l.Issue.ColumnID]
		if s == "completed" {
			continue
		}
		if s == "" || s == "canceled" || l.Issue.Archived || !strings.HasPrefix(l.Issue.Title, prefix) {
			return "", nil
		}
		follow = append(follow, l.Issue)
	}
	if len(follow) == 0 {
		return "", nil
	}
	// The follow-up exists only after the connector observed the merge.
	for _, f := range follow {
		ok, err := e.st.MergedAwaitingActivation(ctx, f.ID, blocker.ID, blocker.Identifier)
		if err != nil || !ok {
			return "", err
		}
	}
	cache, _ := ctx.Value(activationCacheKey{}).(*activationCache)
	if cache == nil {
		cache = &activationCache{}
	}
	// A human or needs-human label keeps a person's decision in front.
	if cache.project == nil {
		var project *itsaplan.Project
		err := e.readAdmission(ctx, r, "project", b.ItsaplanProject, func(ctx context.Context) error {
			var err error
			project, err = e.its.GetProject(ctx, b.ItsaplanProject)
			return err
		})
		if err != nil {
			return "", err
		}
		if project == nil {
			return "", errors.New("empty project response")
		}
		cache.project = project
	}
	human, _ := triageOwners(cache.project)
	for _, id := range blocker.LabelIDs {
		if human[id] {
			return "", nil
		}
	}
	// No open PR may still deliver the blocker: one that names it in a
	// `Closes` or `Refs` line, or in its title.
	lister, ok := e.gh.(openPullLister)
	if !ok {
		return "", nil
	}
	repo := b.repo()
	if cache.prs == nil {
		cache.prs = map[string][]github.PullRequest{}
	}
	prs, listed := cache.prs[repo]
	if !listed {
		var complete bool
		err := e.readAdmission(ctx, r, "open-prs", repo, func(ctx context.Context) error {
			var err error
			prs, complete, err = lister.ListPullRequests(ctx, repo, b.BaseBranch)
			return err
		})
		if err != nil {
			return "", err
		}
		if !complete {
			return "", errors.New("open pull request listing is incomplete")
		}
		cache.prs[repo] = prs
	}
	for _, pr := range prs {
		if namesIssue(pr, blocker.Identifier) {
			return "", nil
		}
	}
	keys := make([]string, 0, len(follow))
	for _, f := range follow {
		keys = append(keys, f.Identifier)
	}
	sort.Strings(keys)
	return strings.Join(keys, ","), nil
}

// namesIssue reports an open PR that may still deliver the issue: its
// `Closes` or `Refs` lines name the key, its body starts as a factory PR
// body for the key, or its title starts with the key. An Activate ticket's
// PR quotes the parent only after its own key, so it does not match.
func namesIssue(pr github.PullRequest, key string) bool {
	if strings.HasPrefix(strings.TrimSpace(pr.Body), "Factory delivery for "+key+".") {
		return true
	}
	closes, related := ClosingKeys(pr.Title, pr.Body)
	for _, k := range append(closes, related...) {
		if k == key {
			return true
		}
	}
	title := strings.TrimSpace(pr.Title)
	if i := strings.Index(title, ": "); i > 0 {
		title = title[:i]
	}
	for _, k := range closingKey.FindAllString(title, -1) {
		if k == key {
			return true
		}
	}
	return false
}

// activationNotices queues one comment on the run's issue for each blocker
// whose activation the run did not wait for.
func activationNotices(r *store.Run, released []activationRelease) []admissionNotice {
	var notices []admissionNotice
	for _, rel := range released {
		notices = append(notices, admissionNotice{
			key:     fmt.Sprintf("comment/admission/activation/%d/%d", r.ID, rel.blockerID),
			issueID: r.IssueID,
			body: fmt.Sprintf("Run started before blocker %s's activation (%s) was done. %s's delivery merged, and only "+
				"its activation step remains. Under Joe's [Start on merge decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1741#comment-26436), "+
				"this run does not wait for it. If this issue needs %s live, its own review and activation cover that.",
				rel.blocker, rel.activation, rel.blocker, rel.blocker),
		})
	}
	return notices
}
