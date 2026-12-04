package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// The escaped-defect scan (HOME-1520) reads commits on the base branch and
// blames the lines that a fix commit deleted or changed.

// MaxCommitFiles is the most files GitHub lists for one commit without
// paging. A commit with more is truncated.
const MaxCommitFiles = 300

// maxPathPages bounds the commit pages read for one path and interval.
const maxPathPages = 10

// CommitChange is one file of a commit and its unified diff. Patch is
// empty when GitHub omits it, as for a binary or a very large file.
// Changes counts the added and deleted lines; it is 0 for a binary file or
// a rename without edits.
type CommitChange struct {
	Path    string
	Patch   string
	Changes int
}

// CommitDetail is one commit, with its first parent and changed files.
type CommitDetail struct {
	SHA       string
	Message   string
	At        time.Time
	Parent    string
	Files     []CommitChange
	Truncated bool
}

// CommitSummary is one commit of a history listing.
type CommitSummary struct {
	SHA     string
	Message string
	At      time.Time
}

// BlameRange is a run of lines, from Start to End inclusive, that Commit
// last changed.
type BlameRange struct {
	Start, End int
	Commit     string
}

type restCommit struct {
	SHA    string `json:"sha"`
	Commit struct {
		Message   string
		Committer struct{ Date time.Time }
	} `json:"commit"`
	Parents []struct {
		SHA string `json:"sha"`
	} `json:"parents"`
	Files []struct {
		Filename string `json:"filename"`
		Patch    string `json:"patch"`
		Changes  int    `json:"changes"`
	} `json:"files"`
}

// Commit reads one commit with its files.
func (c *Client) Commit(ctx context.Context, repo, sha string, before func() error) (*CommitDetail, error) {
	if sha == "" {
		return nil, errors.New("github: commit without a SHA")
	}
	var got restCommit
	if err := c.send(ctx, repo, http.MethodGet, repoPath(repo)+"/commits/"+url.PathEscape(sha), nil, &got, false, sendPolicy{before: before}); err != nil {
		return nil, err
	}
	d := &CommitDetail{SHA: got.SHA, Message: got.Commit.Message, At: got.Commit.Committer.Date, Truncated: len(got.Files) >= MaxCommitFiles}
	if len(got.Parents) > 0 {
		d.Parent = got.Parents[0].SHA
	}
	for _, f := range got.Files {
		d.Files = append(d.Files, CommitChange{Path: f.Filename, Patch: f.Patch, Changes: f.Changes})
	}
	return d, nil
}

// PathCommits lists the commits on branch that touch path, with a committer
// date in [since, until]. It reads at most maxPathPages pages and reports
// more as an error, so a caller never takes a partial list as complete.
func (c *Client) PathCommits(ctx context.Context, repo, branch, path string, since, until time.Time, before func(int) error) ([]CommitSummary, error) {
	q := url.Values{"sha": {branch}, "path": {path}, "since": {since.UTC().Format(time.RFC3339)}, "until": {until.UTC().Format(time.RFC3339)}, "per_page": {strconv.Itoa(MaxListed)}}
	var out []CommitSummary
	for page := 1; page <= maxPathPages; page++ {
		q.Set("page", strconv.Itoa(page))
		var commits []restCommit
		if err := c.send(ctx, repo, http.MethodGet, repoPath(repo)+"/commits?"+q.Encode(), nil, &commits, false, sendPolicy{before: func() error { return before(page) }}); err != nil {
			return nil, err
		}
		for _, cm := range commits {
			at := cm.Commit.Committer.Date
			if at.Before(since) || at.After(until) {
				continue
			}
			out = append(out, CommitSummary{SHA: cm.SHA, Message: cm.Commit.Message, At: at})
		}
		if len(commits) < MaxListed {
			return out, nil
		}
	}
	return nil, fmt.Errorf("github: more than %d commits touch %s", maxPathPages*MaxListed, path)
}

const blameQuery = `query Blame($owner: String!, $name: String!, $oid: GitObjectID!, $path: String!) {
  repository(owner: $owner, name: $name) {
    object(oid: $oid) {
      ... on Commit { blame(path: $path) { ranges { startingLine endingLine commit { oid } } } }
    }
  }
}`

// Blame reads which commit last changed each line of path at commit sha.
func (c *Client) Blame(ctx context.Context, repo, sha, path string, before func() error) ([]BlameRange, error) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" || sha == "" || path == "" {
		return nil, errors.New("github: incomplete blame request")
	}
	var out struct {
		Repository *struct {
			Object *struct {
				Blame *struct {
					Ranges []struct {
						StartingLine int `json:"startingLine"`
						EndingLine   int `json:"endingLine"`
						Commit       struct {
							Oid string `json:"oid"`
						} `json:"commit"`
					} `json:"ranges"`
				} `json:"blame"`
			} `json:"object"`
		} `json:"repository"`
	}
	vars := map[string]any{"owner": owner, "name": name, "oid": sha, "path": path}
	if err := c.graphqlWithPolicy(ctx, repo, blameQuery, vars, &out, sendPolicy{before: before}); err != nil {
		return nil, err
	}
	if out.Repository == nil || out.Repository.Object == nil || out.Repository.Object.Blame == nil {
		return nil, fmt.Errorf("github: no blame for %s at %s", path, sha)
	}
	ranges := make([]BlameRange, 0, len(out.Repository.Object.Blame.Ranges))
	for _, r := range out.Repository.Object.Blame.Ranges {
		ranges = append(ranges, BlameRange{Start: r.StartingLine, End: r.EndingLine, Commit: r.Commit.Oid})
	}
	return ranges, nil
}
