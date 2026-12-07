package dispatch

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/github"
	"github.com/jomcgi/homelab/projects/factory/connector/store"
)

// The escaped-defect scan (HOME-1520, connector/escaped-defects.md). For 14
// days after a factory merge, it reads the fix commits on the base branch
// that touch the merge's files. A fix whose deleted or changed lines blame
// to the merge commit is a candidate.

// EscapeGitHub is the GitHub surface of the scan. A client without it
// leaves the scan off.
type EscapeGitHub interface {
	Commit(ctx context.Context, repo, sha string, before func() error) (*github.CommitDetail, error)
	PathCommits(ctx context.Context, repo, branch, path string, since, until time.Time, before func(int) error) ([]github.CommitSummary, error)
	Blame(ctx context.Context, repo, sha, path string, before func() error) ([]github.BlameRange, error)
}

const (
	// escapeEvery is the interval between two scans of one merge.
	escapeEvery = 24 * time.Hour
	// escapeLag keeps the scan behind the clock. A queued merge can reach
	// main after its committer date: on 2026-12-04 the 90th percentile was
	// 27 minutes and the maximum 50 minutes.
	escapeLag = 6 * time.Hour
	// escapeBackfill bounds the merges the scan reads: the snapshot's five
	// merge weeks.
	escapeBackfill = 35 * 24 * time.Hour
	// maxEscapeFiles bounds the files of one merge. A merge over it is
	// scanned in part and marked partial.
	maxEscapeFiles = 60
	// maxEscapeFixes is a page: one scan reads at most this many fixes,
	// earliest first, and moves the cursor to the last one. The next page
	// is due at once.
	maxEscapeFixes = 20
	// escapeRetry is the wait after a failed scan. After maxEscapeFailures
	// failed scans in a row, the merge is marked partial and the cursor
	// skips to the bound.
	escapeRetry       = time.Hour
	maxEscapeFailures = 6
	// escapeReadsPerHour bounds the GitHub reads of the scan loop. A daily
	// scan of 60 merges a day needs about 420 an hour.
	escapeReadsPerHour = 1000
)

var (
	fixSubject     = regexp.MustCompile(`(?i)^(fix(\([^)]*\))?!?:|revert(\([^)]*\))?!?:|revert ")`)
	revertSubject  = regexp.MustCompile(`(?i)^(revert(\([^)]*\))?!?:|revert ")`)
	escapeRefsLine = regexp.MustCompile(`(?m)^Refs:?[ \t]+([A-Z][A-Z0-9]*-[0-9]+(?:[ \t,]+[A-Z][A-Z0-9]*-[0-9]+)*)`)
	issueKeyWord   = regexp.MustCompile(`[A-Z][A-Z0-9]*-[0-9]+`)
	hunkHeader     = regexp.MustCompile(`^@@ -(\d+)`)
)

// escapeScan is one page of a merge's scan. The cursor (since, sinceSHA)
// is the last fix read: every fix at or before it in (time, SHA) order is
// recorded.
type escapeScan struct {
	prID         int64
	node, repo   string
	branch, sha  string
	issue        string
	merged       time.Time
	since, until time.Time
	sinceSHA     string
	failures     int
}

// escapePage is the result of one page.
type escapePage struct {
	found []store.Escape
	// next is the new cursor. done reports a page that read every fix up
	// to the bound.
	next    time.Time
	nextSHA string
	done    bool
	// partial reports a page that skipped files of the merge or a fix,
	// or lines it could not read.
	partial bool
}

// RunEscapedDefects runs the scan in its own loop, off the dispatch tick,
// so a long scan or a backfill never delays the other phases.
func (e *Engine) RunEscapedDefects(ctx context.Context, every time.Duration) error {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if err := e.escapePass(ctx); err != nil {
			if fatal(err) {
				return err
			}
			e.m.TickErrors.WithLabelValues("escaped_defects").Inc()
			e.log.ErrorContext(ctx, "escaped-defect scan failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
}

// escapePass scans due pages until none is due or the hour's read budget
// is spent. The budget is checked between pages, so a pass can exceed it
// by one page.
func (e *Engine) escapePass(ctx context.Context) error {
	for {
		if now := e.cfg.Now(); now.Sub(e.escapeHour) >= time.Hour {
			e.escapeHour, e.escapeReads = now, 0
		}
		if e.escapeReads >= escapeReadsPerHour {
			return nil
		}
		ok, err := e.checkEscapedDefects(ctx)
		if err != nil || !ok {
			return err
		}
	}
}

// checkEscapedDefects scans one page of one merge and reports whether a
// page was due. The persisted bound makes a retry or a takeover read the
// same interval, and RecordEscapes makes the second pass change nothing.
//
// invariant: HOME-1520-1
func (e *Engine) checkEscapedDefects(ctx context.Context) (bool, error) {
	g, ok := e.gh.(EscapeGitHub)
	if e.gh == nil || !ok {
		return false, nil
	}
	now := e.cfg.Now()
	var s escapeScan
	// A persisted bound is a scan in progress: its next page is due at once.
	err := e.st.DB.QueryRowContext(ctx, `
		SELECT p.id, o.node_id, b.owner || '/' || b.repo, b.base_branch, o.merge_sha, w.issue_key, o.merged_at,
			coalesce(sc.checked_until, o.merged_at), coalesce(sc.checked_sha, ''), coalesce(sc.failures, 0),
			coalesce(sc.scan_until, least($1::timestamptz - $2::interval, o.merged_at + $3::interval))
		FROM delivery_outcome o JOIN work_item w ON w.id = o.work_item_id
		JOIN repo_binding b ON b.name = w.binding_name
		JOIN pull_request p ON p.work_item_id = w.id
		LEFT JOIN escape_scan sc ON sc.node_id = o.node_id
		WHERE o.merge_sha IS NOT NULL AND o.merged_at >= $1::timestamptz - $4::interval
		  AND (sc.retry_at IS NULL OR sc.retry_at <= $1)
		  AND (sc.scan_until IS NOT NULL
		    OR coalesce(sc.checked_until, o.merged_at) < o.merged_at + $3::interval
		      AND (coalesce(sc.checked_until, o.merged_at) + $5::interval <= $1 - $2::interval
		        OR o.merged_at + $3::interval <= $1 - $2::interval))
		ORDER BY greatest(sc.retry_at, coalesce(sc.checked_until, o.merged_at)), o.node_id LIMIT 1`,
		now, interval(escapeLag), interval(store.EscapeWindow), interval(escapeBackfill), interval(escapeEvery),
	).Scan(&s.prID, &s.node, &s.repo, &s.branch, &s.sha, &s.issue, &s.merged, &s.since, &s.sinceSHA, &s.failures, &s.until)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// Persist the bound first, so a retry or a takeover reads the same pages.
	if err := e.w.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO escape_scan(node_id, checked_until, scan_until) VALUES ($1, $2, $3)
			ON CONFLICT (node_id) DO UPDATE SET scan_until = excluded.scan_until`, s.node, s.since, s.until)
		return err
	}); err != nil {
		return false, err
	}
	page, err := e.findEscapes(ctx, g, s)
	if err != nil {
		if fatal(err) {
			return false, err
		}
		// A rate-limit refusal or a missing token sent nothing: it says
		// nothing about this merge. End the pass without a failure, so a
		// long rate limit cannot mark every due merge partial. The bound
		// stays. Rotate this merge behind older due scans.
		var unsent *github.RequestNotSentError
		if errors.As(err, &unsent) {
			e.log.InfoContext(ctx, "escaped-defect scan waits: request not sent", "node", s.node, "error", err)
			return false, e.w.Tx(ctx, func(tx *sql.Tx) error {
				_, err := tx.ExecContext(ctx, `UPDATE escape_scan SET retry_at=$2 WHERE node_id=$1`, s.node, now.Add(escapeRetry))
				return err
			})
		}
		if s.failures+1 < maxEscapeFailures {
			retryErr := e.w.Tx(ctx, func(tx *sql.Tx) error {
				_, err := tx.ExecContext(ctx, `UPDATE escape_scan SET retry_at = $2, failures = failures + 1 WHERE node_id = $1`,
					s.node, now.Add(escapeRetry))
				return err
			})
			return false, errors.Join(err, retryErr)
		}
		// A read that never succeeds, such as a path with more commits than
		// one listing reads, must not hold the merge's week open for good.
		// Skip to the bound and mark the merge partial.
		e.log.WarnContext(ctx, "escaped-defect scan skipped after repeated failures", "node", s.node, "failures", s.failures+1, "error", err)
		page = escapePage{next: s.until, done: true, partial: true}
	}
	// Record the escapes, then advance the cursor, in one transaction.
	return true, e.w.Tx(ctx, func(tx *sql.Tx) error {
		if err := store.RecordEscapes(ctx, tx, s.node, page.found, now); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE escape_scan SET checked_until = $2, checked_sha = $3,
			scan_until = CASE WHEN $4 THEN NULL ELSE scan_until END, retry_at = NULL, failures = 0,
			partial = partial OR $5 WHERE node_id = $1`, s.node, page.next, page.nextSHA, page.done, page.partial)
		return err
	})
}

// findEscapes reads one page of the scan's interval: the earliest
// maxEscapeFixes fixes after the cursor.
func (e *Engine) findEscapes(ctx context.Context, g EscapeGitHub, s escapeScan) (escapePage, error) {
	read := func(op, resource string, page int) error {
		if err := e.guard(ctx); err != nil {
			return err
		}
		e.escapeReads++
		id := fmt.Sprintf("escape/%s/%d/%s/%d/%s/%s/%d", s.node, s.since.UnixMicro(), short(s.sinceSHA), s.until.UnixMicro(), op, resource, page)
		if err := e.st.RecordDeliveryRead(ctx, s.prID, e.w.Epoch, id, "escape-"+op, resource); err != nil {
			return err
		}
		return e.guard(ctx)
	}
	orig, err := g.Commit(ctx, s.repo, s.sha, func() error { return read("commit", short(s.sha), 1) })
	if err != nil {
		return escapePage{}, err
	}
	var files []string
	for _, f := range orig.Files {
		if !generatedFile(f.Path) {
			files = append(files, f.Path)
		}
	}
	out := escapePage{next: s.until, done: true, partial: orig.Truncated || len(files) > maxEscapeFiles}
	inOrig := map[string]bool{}
	for i, p := range files {
		if i == maxEscapeFiles {
			break
		}
		inOrig[p] = true
	}
	paths := make([]string, 0, len(inOrig))
	for p := range inOrig {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	fixes := map[string]github.CommitSummary{}
	for _, p := range paths {
		list, err := g.PathCommits(ctx, s.repo, s.branch, p, s.since, s.until, func(page int) error { return read("path", p, page) })
		if err != nil {
			return escapePage{}, err
		}
		for _, c := range list {
			subject, _, _ := strings.Cut(c.Message, "\n")
			if strings.EqualFold(c.SHA, s.sha) || !c.At.After(s.merged) || !afterCursor(c, s.since, s.sinceSHA) || !fixSubject.MatchString(subject) {
				continue
			}
			fixes[c.SHA] = c
		}
	}
	ordered := make([]github.CommitSummary, 0, len(fixes))
	for _, c := range fixes {
		ordered = append(ordered, c)
	}
	sort.Slice(ordered, func(i, j int) bool {
		if !ordered[i].At.Equal(ordered[j].At) {
			return ordered[i].At.Before(ordered[j].At)
		}
		return ordered[i].SHA < ordered[j].SHA
	})
	if len(ordered) > maxEscapeFixes {
		ordered = ordered[:maxEscapeFixes]
		last := ordered[len(ordered)-1]
		out.next, out.nextSHA, out.done = last.At, last.SHA, false
	}
	for _, c := range ordered {
		fix, err := g.Commit(ctx, s.repo, c.SHA, func() error { return read("commit", short(c.SHA), 1) })
		if err != nil {
			return escapePage{}, err
		}
		if fix.Parent == "" {
			continue
		}
		// A fix over GitHub's file list may hide a file of the merge.
		out.partial = out.partial || fix.Truncated
		var hit []string
		for _, ch := range fix.Files {
			if !inOrig[ch.Path] {
				continue
			}
			if ch.Patch == "" {
				// GitHub omits the diff of a very large change: its lines
				// cannot be blamed.
				out.partial = out.partial || ch.Changes > 0
				continue
			}
			lines := deletedLines(ch.Patch)
			if len(lines) == 0 {
				continue
			}
			ranges, err := g.Blame(ctx, s.repo, fix.Parent, ch.Path, func() error { return read("blame", short(fix.Parent)+"/"+ch.Path, 1) })
			if err != nil {
				return escapePage{}, err
			}
			if blamedTo(ranges, lines, s.sha) {
				hit = append(hit, ch.Path)
			}
		}
		if len(hit) > 0 {
			out.found = append(out.found, classifyEscape(s.issue, orig.Message, fix.Message, c.SHA, c.At, hit))
		}
	}
	return out, nil
}

// generatedFiles are base-name patterns (path.Match) of files that a tool
// writes: render hashes, lock files and checksums. A later refresh of one
// blames to whichever merge wrote it last, so it is never evidence of a
// defect. On 2026-12-04 these files caused 56 of the 61 backfill
// candidates (escaped-defects.md).
var generatedFiles = []string{
	"*.sha256",    // render.sha256 and other content hashes
	"*.lock",      // Chart.lock, Cargo.lock, MODULE.bazel.lock
	"*lock.json",  // apko.lock.json, package-lock.json, tla-manifest.lock.json
	"*-lock.yaml", // pnpm-lock.yaml
	"go.sum",
}

// generatedFile reports a file that generatedFiles names. The scan leaves
// it out of the merge's files.
func generatedFile(p string) bool {
	base := path.Base(p)
	for _, g := range generatedFiles {
		if ok, _ := path.Match(g, base); ok {
			return true
		}
	}
	return false
}

// afterCursor reports a commit after the cursor in (time, SHA) order.
func afterCursor(c github.CommitSummary, at time.Time, sha string) bool {
	return c.At.After(at) || c.At.Equal(at) && c.SHA > sha
}

// deletedLines returns the old-side line numbers that a unified diff of one
// file deletes or changes.
func deletedLines(patch string) []int {
	var out []int
	old := 0
	for _, line := range strings.Split(patch, "\n") {
		switch {
		case strings.HasPrefix(line, "@@"):
			m := hunkHeader.FindStringSubmatch(line)
			if m == nil {
				return out
			}
			old, _ = strconv.Atoi(m[1])
		case old == 0:
		case strings.HasPrefix(line, "-"):
			out = append(out, old)
			old++
		case strings.HasPrefix(line, " "):
			old++
		}
	}
	return out
}

// blamedTo reports whether a blame at the fix's parent gives any of lines
// to the merge commit.
func blamedTo(ranges []github.BlameRange, lines []int, merge string) bool {
	for _, r := range ranges {
		if !strings.EqualFold(r.Commit, merge) {
			continue
		}
		for _, n := range lines {
			if n >= r.Start && n <= r.End {
				return true
			}
		}
	}
	return false
}

// classifyEscape applies the deterministic rules. A revert stays in
// change failure; a fix with the original's issue key, or one the
// original's commit message names, is planned work. The rest wait for the
// planner's judgment.
//
// invariant: HOME-1520-2
func classifyEscape(origIssue, origMessage, fixMessage, sha string, at time.Time, paths []string) store.Escape {
	subject, _, _ := strings.Cut(fixMessage, "\n")
	var refs []string
	for _, m := range escapeRefsLine.FindAllStringSubmatch(fixMessage, -1) {
		refs = append(refs, issueKeyWord.FindAllString(m[1], -1)...)
	}
	esc := store.Escape{FixSHA: sha, FixedAt: at, Subject: subject, Paths: paths, Rule: store.RuleCandidate}
	if len(refs) > 0 {
		esc.Behaviour = strings.ToLower(refs[0])
	} else {
		esc.Behaviour = strings.ToLower(short(sha))
	}
	switch {
	case revertSubject.MatchString(subject):
		esc.Rule = store.RuleRevert
	case containsKey(refs, origIssue):
		esc.Rule = store.RuleSameIssue
	case namesAny(origMessage, refs):
		esc.Rule = store.RulePlannedFollowUp
	}
	return esc
}

func containsKey(keys []string, key string) bool {
	for _, k := range keys {
		if strings.EqualFold(k, key) {
			return true
		}
	}
	return false
}

// namesAny reports whether text holds one of keys as a whole word.
func namesAny(text string, keys []string) bool {
	for _, word := range issueKeyWord.FindAllString(text, -1) {
		if containsKey(keys, word) {
			return true
		}
	}
	return false
}

func interval(d time.Duration) string { return fmt.Sprintf("%d seconds", int64(d.Seconds())) }
