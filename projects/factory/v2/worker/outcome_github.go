package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/outcome"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/conflict"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/schedules"
)

func (g *liveGitHubREST) graphql(ctx context.Context, repo, query string, variables map[string]any, dst any) error {
	raw, err := json.Marshal(map[string]any{"query": query, "variables": variables})
	if err != nil {
		return err
	}
	var resp struct {
		Data   json.RawMessage
		Errors []json.RawMessage
	}
	if err := g.sendJSON(ctx, repo, http.MethodPost, "/graphql", bytes.NewReader(raw), &resp); err != nil {
		return err
	}
	if len(resp.Errors) > 0 || len(resp.Data) == 0 || string(resp.Data) == "null" {
		return errors.New("GitHub GraphQL returned incomplete data")
	}
	return json.Unmarshal(resp.Data, dst)
}

type liveEscapeGitHub struct{ GitHub *liveGitHubREST }

type githubCommit struct {
	SHA    string
	Commit struct {
		Message   string
		Committer struct{ Date time.Time }
	}
	Parents []struct{ SHA string }
	Files   []struct {
		Filename, Patch string
		Changes         int
	}
}

func (g liveEscapeGitHub) GetCommit(ctx context.Context, repo, sha string) (*schedules.EscapeCommitDetail, error) {
	var c githubCommit
	if err := g.GitHub.doJSON(ctx, repo, http.MethodGet, "/repos/"+repo+"/commits/"+url.PathEscape(sha), &c); err != nil {
		return nil, err
	}
	if c.SHA == "" || c.Files == nil {
		return nil, errors.New("missing GitHub commit detail")
	}
	d := &schedules.EscapeCommitDetail{SHA: c.SHA, Message: c.Commit.Message, Truncated: len(c.Files) >= 300}
	if len(c.Parents) > 0 {
		d.ParentSHA = c.Parents[0].SHA
	}
	for _, f := range c.Files {
		d.Files = append(d.Files, schedules.EscapeCommitFile{Path: f.Filename, Patch: f.Patch, Changes: f.Changes})
	}
	return d, nil
}

func (g *liveGitHubREST) commits(ctx context.Context, repo string, q url.Values) ([]githubCommit, error) {
	var commits []githubCommit
	err := g.doJSON(ctx, repo, http.MethodGet, "/repos/"+repo+"/commits?"+q.Encode(), &commits)
	return commits, err
}

func (g liveEscapeGitHub) ListPathCommits(ctx context.Context, repo, branch, path string, since, until time.Time) ([]schedules.EscapeCommitSummary, error) {
	q := url.Values{"sha": {branch}, "path": {path}, "since": {utcParam(since)}, "until": {utcParam(until)}, "per_page": {"100"}}
	var result []schedules.EscapeCommitSummary
	for page := 1; page <= 10; page++ {
		q.Set("page", strconv.Itoa(page))
		rows, err := g.GitHub.commits(ctx, repo, q)
		if err != nil {
			return nil, err
		}
		for _, c := range rows {
			at := c.Commit.Committer.Date
			if !at.Before(since) && !at.After(until) {
				result = append(result, schedules.EscapeCommitSummary{SHA: c.SHA, Message: c.Commit.Message, At: at})
			}
		}
		if len(rows) < 100 {
			return result, nil
		}
	}
	return nil, errors.New("path commit history exceeds scan bound")
}

func (g liveEscapeGitHub) GetBlame(ctx context.Context, repo, sha, path string) ([]schedules.BlameRange, error) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || sha == "" || path == "" {
		return nil, errors.New("invalid blame request")
	}
	const query = `query Blame($owner:String!,$name:String!,$oid:GitObjectID!,$path:String!){
 repository(owner:$owner,name:$name){object(oid:$oid){... on Commit{blame(path:$path){
 ranges{startingLine endingLine commit{oid}}}}}}}`
	var out struct {
		Repository struct {
			Object struct {
				Blame struct {
					Ranges []struct {
						StartingLine, EndingLine int
						Commit                   struct{ OID string }
					}
				}
			}
		}
	}
	if err := g.GitHub.graphql(ctx, repo, query, map[string]any{"owner": owner, "name": name, "oid": sha, "path": path}, &out); err != nil {
		return nil, err
	}
	ranges := out.Repository.Object.Blame.Ranges
	if ranges == nil {
		return nil, errors.New("GitHub returned no blame")
	}
	result := make([]schedules.BlameRange, 0, len(ranges))
	for _, r := range ranges {
		result = append(result, schedules.BlameRange{Start: r.StartingLine, End: r.EndingLine, Commit: r.Commit.OID})
	}
	return result, nil
}

type liveFixGitHub struct{ GitHub *liveGitHubREST }

const factoryChartDir = "projects/factory/chart"

var (
	sourceTrailer      = regexp.MustCompile(`(?m)^Chart-Source-Commit: ([0-9a-f]{40})$`)
	completeTrailer    = regexp.MustCompile(`(?m)^Chart-Publication-Complete: true$`)
	publicationTrailer = regexp.MustCompile(`(?m)^Chart-Published: (\S+) ([0-9]+\.[0-9]+\.[0-9]+)$`)
)

func parsePublication(message, dir string) *schedules.ChartPublicationReceipt {
	source := sourceTrailer.FindStringSubmatch(message)
	if source == nil || !completeTrailer.MatchString(message) {
		return nil
	}
	for _, match := range publicationTrailer.FindAllStringSubmatch(message, -1) {
		if match[1] == dir {
			return &schedules.ChartPublicationReceipt{Version: match[2], Source: source[1]}
		}
	}
	return nil
}

func (g liveFixGitHub) ChartPublication(ctx context.Context, repo, ref, dir string) (*schedules.ChartPublicationReceipt, error) {
	rows, err := g.GitHub.commits(ctx, repo, url.Values{"sha": {ref}, "path": {dir + "/Chart.yaml"}, "per_page": {"20"}})
	if err != nil {
		return nil, err
	}
	for _, c := range rows {
		if p := parsePublication(c.Commit.Message, dir); p != nil {
			return p, nil
		}
	}
	return nil, nil
}

func (g liveFixGitHub) IsAncestor(ctx context.Context, repo, ancestor, head string) (bool, error) {
	var resp struct{ Status string }
	err := g.GitHub.doJSON(ctx, repo, http.MethodGet, "/repos/"+repo+"/compare/"+url.PathEscape(ancestor)+"..."+url.PathEscape(head)+"?per_page=1", &resp)
	return resp.Status == "ahead" || resp.Status == "identical", err
}

type liveFixTracker struct {
	Tracker *liveItsaplanREST
	Keyed   *author.ItsaplanClient
	Outcome *httpOutcomeAuditorClient
}

func (t liveFixTracker) GetIssueStatus(ctx context.Context, id int64) (schedules.FixIssueStatus, error) {
	var st schedules.FixIssueStatus
	if t.Tracker == nil {
		return st, errors.New("fix tracker unavailable")
	}
	var issue itsaplanIssueWire
	err := t.Tracker.doJSON(ctx, http.MethodGet, fmt.Sprintf("/issues/%d", id), nil, &issue)
	if errors.Is(err, conflict.ErrNotFound) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	if issue.ID != id {
		return st, errors.New("unexpected issue id")
	}
	var project itsaplanProjectWire
	if err := t.Tracker.doJSON(ctx, http.MethodGet, "/projects/HOME", nil, &project); err != nil {
		return st, err
	}
	st.Found = true
	st.Archived = issue.isArchived()
	for _, col := range project.Columns {
		if col.ID != issue.ColumnID {
			continue
		}
		switch strings.ToLower(col.Name) {
		case "done", "completed":
			st.Done = true
		case "canceled", "cancelled":
			st.Canceled = true
		}
	}
	// A Done webhook may precede the hourly GitHub sync. Do not drop a
	// freshly merged fix until a successful poll covers the tracker change.
	if st.Done && t.Outcome != nil {
		summary, err := t.Outcome.summary(ctx)
		if err != nil {
			return st, err
		}
		if summary.SyncedThrough == nil || issue.UpdatedAt.IsZero() || issue.UpdatedAt.After(*summary.SyncedThrough) {
			st.Done = false
		}
	}
	return st, nil
}

func (t liveFixTracker) PostVerdictComment(ctx context.Context, id int64, key, marker, body string) error {
	if t.Keyed == nil || marker == "" || !strings.Contains(body, marker) {
		return errors.New("missing keyed verdict comment")
	}
	_, err := t.Keyed.PutComment(ctx, id, key, author.CommentRequest{Body: body})
	return err
}

// Order by update time so an approval counts even when a PR is still open.
const mergeQuery = `query OutcomeMerges($cursor:String){
 repository(owner:"jomcgi-org",name:"homelab"){
 pullRequests(first:50,after:$cursor,baseRefName:"main",orderBy:{field:UPDATED_AT,direction:DESC}){
 pageInfo{hasNextPage endCursor}
 nodes{id number title body createdAt updatedAt mergedAt headRefName author{login}
 mergeCommit{oid message}
 reviews(first:100){pageInfo{hasNextPage} nodes{id state submittedAt author{login}}}
 commits(first:30){pageInfo{hasNextPage} nodes{commit{statusCheckRollup{
 contexts(first:50){pageInfo{hasNextPage} nodes{__typename ... on CheckRun{name conclusion}}}
 }}}}
 }}}}`

type mergePR struct {
	ID, Title, Body, HeadRefName   string
	Number                         int
	CreatedAt, UpdatedAt, MergedAt time.Time
	Author                         struct{ Login string }
	MergeCommit                    struct{ OID, Message string }
	Reviews                        struct {
		PageInfo struct{ HasNextPage bool }
		Nodes    []struct {
			ID, State   string
			SubmittedAt time.Time
			Author      struct{ Login string }
		}
	}
	Commits struct {
		PageInfo struct{ HasNextPage bool }
		Nodes    []struct {
			Commit struct {
				StatusCheckRollup struct {
					Contexts struct {
						PageInfo struct{ HasNextPage bool }
						Nodes    []struct {
							Type             string `json:"__typename"`
							Name, Conclusion string
						}
					}
				}
			}
		}
	}
}

var (
	issueRefRE    = regexp.MustCompile(`(?im)^refs:?[ \t]+(HOME-[0-9]+)\b`)
	issueCloseRE  = regexp.MustCompile(`(?im)^(?:closes|fixes|resolves):?[ \t]+(HOME-[0-9]+)\b`)
	homeKeyRE     = regexp.MustCompile(`(?i)\bHOME-[0-9]+\b`)
	revertedPRRE  = regexp.MustCompile(`(?im)^reverts?\b.*?#([0-9]+)`)
	revertedSHARE = regexp.MustCompile(`(?im)^this reverts commit ([a-f0-9]{40})\b`)
)

// v1 counts revision rounds, so a first pass has zero rounds. A head
// with both a blocking review and failed CI needs only one revision.
func (p *mergePR) revisionRounds() (review, ci *int) {
	if p.Commits.PageInfo.HasNextPage || len(p.Commits.Nodes) == 0 {
		return nil, nil
	}
	revisions, fixes := 0, 0
	for _, n := range p.Commits.Nodes {
		checks := n.Commit.StatusCheckRollup.Contexts
		if checks.PageInfo.HasNextPage {
			return nil, nil
		}
		var blocking, failedCI bool
		for _, check := range checks.Nodes {
			if check.Type != "CheckRun" || !slices.Contains([]string{"FAILURE", "TIMED_OUT", "STARTUP_FAILURE", "ACTION_REQUIRED"}, check.Conclusion) {
				continue
			}
			switch check.Name {
			case "factory review":
				blocking = true
			case "pr-checks":
				failedCI = true
			}
		}
		if blocking || failedCI {
			revisions++
		}
		if failedCI {
			fixes++
		}
	}
	return &revisions, &fixes
}

func (p mergePR) appendTo(batch *outcome.MergeBatch, now time.Time) error {
	login := strings.ToLower(p.Author.Login)
	factory := login == "jomcgi-factory" || login == "jomcgi-factory[bot]" || strings.HasPrefix(p.HeadRefName, "factory/")
	key := homeKeyRE.FindString(p.HeadRefName)
	if !factory || key == "" {
		message := p.Body + "\n" + p.MergeCommit.Message
		if ref := issueCloseRE.FindStringSubmatch(message); ref != nil {
			key = ref[1]
		} else if ref := issueRefRE.FindStringSubmatch(message); ref != nil {
			key = ref[1]
		}
	}
	if key == "" {
		key = homeKeyRE.FindString(p.Title)
	}
	key = strings.ToUpper(key)
	if factory {
		if p.Reviews.PageInfo.HasNextPage {
			return errors.New("incomplete GitHub reviews")
		}
		for _, review := range p.Reviews.Nodes {
			if review.Author.Login == "jomcgi" && (review.State == "APPROVED" || review.State == "DISMISSED") && review.SubmittedAt.After(now.Add(-7*24*time.Hour)) {
				batch.StepIns = append(batch.StepIns, outcome.StepIn{StepInID: review.ID, Kind: "github_approval", IssueKey: key, PRNumber: p.Number, Actor: review.Author.Login, OccurredAt: review.SubmittedAt})
			}
		}
	}
	if p.MergedAt.IsZero() || p.MergedAt.Before(now.Add(-schedules.EscapeBackfill)) {
		return nil
	}
	m := outcome.Merge{NodeID: p.ID, Repo: defaultRepoFull, Branch: defaultBaseBranch, PRNumber: p.Number, MergeSHA: p.MergeCommit.OID, AuthorLogin: login, IssueKey: key, IsFactory: factory, MergedAt: p.MergedAt}
	if factory {
		m.ReviewRounds, m.CIFixRounds = p.revisionRounds()
		if !p.CreatedAt.IsZero() {
			seconds := int64(p.MergedAt.Sub(p.CreatedAt).Seconds())
			m.StartToMergeSeconds = &seconds
		}
	}
	if match := revertedSHARE.FindStringSubmatch(p.MergeCommit.Message + "\n" + p.Body); match != nil {
		m.RevertsSHA = match[1]
	} else if match := revertedPRRE.FindStringSubmatch(p.Title + "\n" + p.Body + "\n" + p.MergeCommit.Message); match != nil {
		m.RevertsPR, _ = strconv.Atoi(match[1])
	}
	batch.Merges = append(batch.Merges, m)
	return nil
}

func (c *httpOutcomeAuditorClient) sync(ctx context.Context, g *liveGitHubREST, metrics *outcomeAuditorMetrics) error {
	now := time.Now().UTC()
	summary, err := c.summary(ctx)
	if err != nil {
		return err
	}
	since := now.Add(-schedules.EscapeBackfill)
	if summary.SyncedThrough != nil && summary.SyncedThrough.Add(-time.Hour).After(since) {
		since = summary.SyncedThrough.Add(-time.Hour)
	}
	batch := outcome.MergeBatch{SyncedThrough: now}
	var cursor *string
	for page := 0; ; page++ {
		if page == 200 {
			return errors.New("GitHub merge backfill exceeds 10000 PRs")
		}
		var data struct {
			Repository struct {
				PullRequests struct {
					Nodes    []mergePR
					PageInfo struct {
						HasNextPage bool
						EndCursor   string
					}
				}
			}
		}
		if err := g.graphql(ctx, defaultRepoFull, mergeQuery, map[string]any{"cursor": cursor}, &data); err != nil {
			return err
		}
		pulls := data.Repository.PullRequests
		if pulls.Nodes == nil {
			return errors.New("missing GitHub pull request page")
		}
		done := !pulls.PageInfo.HasNextPage
		for _, p := range pulls.Nodes {
			if p.UpdatedAt.Before(since) {
				done = true
				break
			}
			if err := p.appendTo(&batch, now); err != nil {
				return err
			}
		}
		if done {
			break
		}
		if pulls.PageInfo.EndCursor == "" {
			return errors.New("missing GitHub pagination cursor")
		}
		cursor = &pulls.PageInfo.EndCursor
	}
	if err := c.request(ctx, auditorPath+"merges", batch, nil); err != nil {
		return err
	}
	summary, err = c.summary(ctx)
	if err == nil {
		metrics.refresh(summary)
	}
	return err
}
