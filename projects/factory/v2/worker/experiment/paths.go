// invariant: HOME-2806-1

package experiment

import (
	"fmt"
	"slices"
	"strings"

	"go.temporal.io/sdk/temporal"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
)

// RejectedImmutableEdit is the type of the non-retryable error for a patch that
// leaves the editable surface of its contract (OPT-2).
const RejectedImmutableEdit = "RejectedImmutableEdit"

const (
	maxNamedPaths    = 10
	maxNamedPathSize = 200
)

// oraclePaths are immutable in every contract, because they judge the candidate:
// the evaluator itself, the formal specs and the invariants.
var oraclePaths = []string{
	"**/INVARIANTS.yaml",
	"**/specs/**",
	"**/*.tla",
	"projects/factory/v2/evaluation/**",
	"projects/factory/v2/turn-agent/**",
	"projects/factory/v2/worker/experiment/**",
}

// ValidatePatchPaths accepts a patch only when each changed path is editable and
// none is immutable. An immutable match always wins. The caller must also list
// the deleted files and the old names of renamed files.
func ValidatePatchPaths(c Contract, changedPaths []string) error {
	if len(changedPaths) == 0 {
		return temporal.NewNonRetryableApplicationError("the patch changes no file", RejectedImmutableEdit, nil)
	}
	immutable := slices.Concat(c.ImmutablePaths, oraclePaths)
	var rejected []string
	for _, p := range changedPaths {
		reason := ""
		switch {
		case checkRelativePath(p) != nil:
			reason = "not a clean path"
		case slices.ContainsFunc(immutable, func(pattern string) bool { return covers(pattern, p) }):
			reason = "immutable"
		case !slices.ContainsFunc(c.EditablePaths, func(pattern string) bool { return matchPath(pattern, p) }):
			reason = "not editable"
		default:
			continue
		}
		rejected = append(rejected, fmt.Sprintf("%q (%s)", author.CutText(p, maxNamedPathSize), reason))
	}
	if len(rejected) == 0 {
		return nil
	}
	named := strings.Join(rejected[:min(len(rejected), maxNamedPaths)], ", ")
	if more := len(rejected) - maxNamedPaths; more > 0 {
		named += fmt.Sprintf(" and %d more", more)
	}
	return temporal.NewNonRetryableApplicationError("the patch leaves the editable paths: "+named, RejectedImmutableEdit, nil)
}

// covers also protects everything below an immutable path, so a directory
// without /** protects its content.
func covers(pattern, p string) bool {
	return matchPath(pattern, p) || matchPath(pattern+"/**", p)
}

// matchPath matches a full path. * stays in one segment, and ** takes zero or
// more segments.
func matchPath(pattern, p string) bool {
	return matchSegments(strings.Split(pattern, "/"), strings.Split(p, "/"))
}

func matchSegments(pattern, segments []string) bool {
	// row[j] says whether the pattern so far matches the first j segments.
	row := make([]bool, len(segments)+1)
	row[0] = true
	for _, want := range pattern {
		next := make([]bool, len(segments)+1)
		if want == "**" {
			seen := false
			for j, ok := range row {
				seen = seen || ok
				next[j] = seen
			}
		} else {
			for j, segment := range segments {
				next[j+1] = row[j] && matchSegment(want, segment)
			}
		}
		row = next
	}
	return row[len(segments)]
}

func matchSegment(pattern, segment string) bool {
	parts := strings.Split(pattern, "*")
	if len(parts) == 1 {
		return pattern == segment
	}
	rest, ok := strings.CutPrefix(segment, parts[0])
	if !ok {
		return false
	}
	last := parts[len(parts)-1]
	for _, part := range parts[1 : len(parts)-1] {
		_, after, found := strings.Cut(rest, part)
		if !found {
			return false
		}
		rest = after
	}
	return strings.HasSuffix(rest, last)
}
