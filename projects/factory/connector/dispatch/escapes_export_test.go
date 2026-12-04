package dispatch

import (
	"context"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/github"
	"github.com/jomcgi/homelab/projects/factory/connector/store"
)

// CheckEscapedDefects runs one page of an escaped-defect scan (HOME-1520).
func (e *Engine) CheckEscapedDefects(ctx context.Context) error {
	_, err := e.checkEscapedDefects(ctx)
	return err
}

// EscapePass runs one pass of the escaped-defect loop.
func (e *Engine) EscapePass(ctx context.Context) error { return e.escapePass(ctx) }

// SpendEscapeReads starts the loop's budget hour now with n reads spent.
func (e *Engine) SpendEscapeReads(n int) { e.escapeHour, e.escapeReads = e.cfg.Now(), n }

const (
	MaxEscapeFixes     = maxEscapeFixes
	MaxEscapeFailures  = maxEscapeFailures
	MaxEscapeFiles     = maxEscapeFiles
	EscapeReadsPerHour = escapeReadsPerHour
)

// GeneratedFile reports a file the scan leaves out of a merge.
func GeneratedFile(p string) bool { return generatedFile(p) }

// DeletedLines, BlamedTo and ClassifyEscape expose the scan's rules.
func DeletedLines(patch string) []int { return deletedLines(patch) }

func BlamedTo(ranges []github.BlameRange, lines []int, merge string) bool {
	return blamedTo(ranges, lines, merge)
}

func ClassifyEscape(origIssue, origMessage, fixMessage, sha string, at time.Time, paths []string) store.Escape {
	return classifyEscape(origIssue, origMessage, fixMessage, sha, at, paths)
}
