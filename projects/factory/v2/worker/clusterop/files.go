package clusterop

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/conflict"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
)

const (
	// maxReads bounds the files of one review, and readers the calls at a time.
	maxReads = 150
	readers  = 8
	// maxListedFiles is the number of files at which GitHub ends the list.
	maxListedFiles = 3000
)

// readFiles gives the whole text of the files that can ask for capacity. The
// diff only says which files it can leave out: three lines around a change do
// not show the kind, the replicas or the autoscaler.
func (p *PRReviewer) readFiles(ctx context.Context, in review.VerifyAndPublishInput, pr *review.PullRequest) ([]File, error) {
	listed, err := p.GitHubReader.ListPullRequestFiles(ctx, in.Owner, in.Repo, in.PRNumber)
	if err != nil {
		return nil, fmt.Errorf("list the files: %w", err)
	}
	type read struct {
		file          review.PullRequestFile
		before, after string // the path of each side; empty: the side has no file
	}
	var out []File
	var reads []read
	for _, f := range listed {
		r := read{file: f, before: f.Path, after: f.Path}
		if f.PreviousPath != "" {
			r.before = f.PreviousPath
		}
		if f.Status == "added" || f.Status == "copied" || !Candidate(r.before) {
			r.before = ""
		}
		if f.Status == "removed" || !Candidate(r.after) {
			r.after = ""
		}
		switch {
		case r.before == "" && r.after == "" || Quiet(f):
		case len(reads) == maxReads:
			out = append(out, File{Path: f.Path, Unread: fmt.Sprintf("the pull request changes more than %d manifests", maxReads)})
		default:
			reads = append(reads, r)
		}
	}
	if len(listed) >= maxListedFiles {
		out = append(out, File{Path: "values.yaml", Unread: fmt.Sprintf("GitHub lists only %d files", maxListedFiles)})
	}
	if len(reads) == 0 {
		return out, nil
	}
	cmp, err := p.GitHubReader.CompareCommits(ctx, in.Owner, in.Repo, pr.BaseRef, pr.HeadSHA)
	if err != nil {
		return nil, fmt.Errorf("find the merge base: %w", err)
	}
	base := cmp.MergeBase
	if base == "" {
		base = pr.BaseSHA
	}

	files, errs := make([]File, len(reads)), make([]error, len(reads))
	slots := make(chan struct{}, readers)
	var wg sync.WaitGroup
	for i, r := range reads {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			f := File{Path: r.file.Path}
			if r.after == "" {
				f.Path = r.before
			}
			for _, s := range []struct {
				path, ref string
				text      *string
			}{{r.before, base, &f.Before}, {r.after, pr.HeadSHA, &f.After}} {
				if s.path == "" || f.Unread != "" {
					continue
				}
				raw, err := p.GitHubReader.GetFileContent(ctx, in.Owner, in.Repo, s.path, s.ref)
				switch {
				case errors.Is(err, conflict.ErrNotFound):
					f.Unread = "GitHub has no such file at one of the commits"
				case err != nil:
					errs[i] = fmt.Errorf("read %s: %w", s.path, err)
					return
				case len(raw) == 0 && r.file.Additions+r.file.Deletions != 0:
					f.Unread = "GitHub gave no text, as for a file above 1 MB"
				}
				*s.text = string(raw)
			}
			files[i] = f
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return append(out, files...), nil
}
