// invariant: FACT-9

package review

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"sync"
	"unicode"
)

const (
	rulesFile      = "REVIEW.md"
	invariantsFile = "INVARIANTS.yaml"

	// The bounds of `Includes:` match projects/factory/reviewer/review/rules.go.
	maxIncludeDepth = 5
	maxIncludesEach = 10

	// maxRuleReads bounds the open reads of readFiles. A PR in many directories
	// has one read for each, and most files do not exist.
	maxRuleReads = 8
)

// FileReader reads a file of a repository at a ref.
type FileReader interface {
	GetFileContent(ctx context.Context, owner, repo, filePath, ref string) ([]byte, error)
}

// BaseRules are the rules and the invariant files that a change is subject to.
// None of them is from the head of the change.
type BaseRules struct {
	RulesDigest     string
	InvariantDigest string
	Excerpts        []RuleExcerpt
}

// RulesRequest names a change. The rules are from the tip of BaseRef, and the
// invariant files from MergeBase.
type RulesRequest struct {
	Repository string // owner/repo
	BaseRef    string
	MergeBase  string
	Files      []PullRequestFile
}

// LoadBaseRules reads what PrepareReview reads, so that a review before the push
// and a review after it have the same digests.
func LoadBaseRules(ctx context.Context, gh FileReader, req RulesRequest) (BaseRules, error) {
	owner, repo, ok := strings.Cut(strings.TrimSpace(req.Repository), "/")
	if !ok || owner == "" || repo == "" {
		return BaseRules{}, fmt.Errorf("invalid repository %q", req.Repository)
	}
	rules, excerpts, err := loadRules(ctx, gh, owner, repo, req.BaseRef, defaultRulesFiles, extractChangedPaths(req.Files))
	if err != nil {
		return BaseRules{}, fmt.Errorf("read base rules: %w", err)
	}
	invariants, err := loadInvariants(ctx, gh, owner, repo, req.MergeBase, req.Files)
	if err != nil {
		return BaseRules{}, err
	}
	return BaseRules{RulesDigest: ComputeDigest(rules), InvariantDigest: ComputeDigest(invariants), Excerpts: excerpts}, nil
}

// ErrChangedPath marks a changed path that names no file of a repository.
var ErrChangedPath = errors.New("invalid changed path")

// ruleFiles lists root and the REVIEW.md of each directory above a changed path.
// A path that it cannot read is an error: without it, the review would miss the
// rules above that path.
func ruleFiles(root, changed []string) ([]string, error) {
	out := slices.Clone(root)
	for _, p := range changed {
		if !isGitPath(p) {
			return nil, fmt.Errorf("%w %.200q", ErrChangedPath, p)
		}
		for dir := path.Dir(p); dir != "."; dir = path.Dir(dir) {
			out = append(out, dir+"/"+rulesFile)
		}
	}
	return out, nil
}

// loadRules reads the files that ruleFiles lists, and the files that they
// include, from baseRef. A file that does not exist is no error. Each other
// failure is, because a review with only a part of its rules is no review.
func loadRules(ctx context.Context, gh FileReader, owner, repo, baseRef string, root, changed []string) (map[string][]byte, []RuleExcerpt, error) {
	rules, seen := map[string][]byte{}, map[string]bool{}
	var excerpts []RuleExcerpt
	// Each pass reads one level of includes, so a file counts at its smallest
	// depth. seen ends a cycle.
	level, err := ruleFiles(root, changed)
	if err != nil {
		return nil, nil, err
	}
	for depth := 0; len(level) > 0; depth++ {
		var names []string
		for _, name := range level {
			if !seen[name] {
				seen[name] = true
				names = append(names, name)
			}
		}
		slices.Sort(names)
		files, err := readFiles(ctx, gh, owner, repo, baseRef, names)
		if err != nil {
			return nil, nil, err
		}
		level = nil
		for _, name := range names {
			data, ok := files[name]
			if !ok {
				continue
			}
			rules[name] = data
			content := string(data)
			var skipped []string
			for i, include := range includes(content) {
				switch {
				case i >= maxIncludesEach || depth >= maxIncludeDepth || !isRepoPath(include):
					skipped = append(skipped, fmt.Sprintf("%.100q", include))
				default:
					level = append(level, include)
				}
			}
			if len(skipped) > 0 {
				content += fmt.Sprintf("\n\n(Not read, because the path is not valid or is over a limit: %s)", strings.Join(skipped, ", "))
			}
			excerpts = append(excerpts, RuleExcerpt{Path: name, Content: content})
		}
	}
	return rules, excerpts, nil
}

// includes reads the "Includes: a, b" line of a rule file. It is the first line
// with text, or the first one after an H1 title.
func includes(content string) []string {
	title := false
	for line := range strings.Lines(content) {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if !title && strings.HasPrefix(line, "# ") {
			title = true
			continue
		}
		list, _ := strings.CutPrefix(line, "Includes:")
		if list == line {
			return nil
		}
		var out []string
		for p := range strings.SplitSeq(list, ",") {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, p)
			}
		}
		return out
	}
	return nil
}

// isGitPath says if p is a clean path below the root of the repository. In Git a
// backslash is a character of a name, and not a separator.
func isGitPath(p string) bool {
	return p != "" && p != "." && p != ".." && !strings.HasPrefix(p, "/") && !strings.HasPrefix(p, "../") &&
		path.Clean(p) == p && !strings.ContainsFunc(p, unicode.IsControl)
}

// isRepoPath is isGitPath for a path that a person wrote in `Includes:`.
func isRepoPath(p string) bool { return isGitPath(p) && !strings.ContainsRune(p, '\\') }

// loadInvariants reads the root INVARIANTS.yaml, and each one that the change
// touches, from the merge base.
func loadInvariants(ctx context.Context, gh FileReader, owner, repo, mergeBase string, files []PullRequestFile) (map[string][]byte, error) {
	names := []string{invariantsFile}
	for _, p := range extractChangedPaths(files) {
		if path.Base(p) == invariantsFile {
			names = append(names, p)
		}
	}
	slices.Sort(names)
	return readFiles(ctx, gh, owner, repo, mergeBase, slices.Compact(names))
}

// readFiles reads names at ref. The result has no entry for a missing file.
func readFiles(ctx context.Context, gh FileReader, owner, repo, ref string, names []string) (map[string][]byte, error) {
	if strings.TrimSpace(ref) == "" {
		return nil, errors.New("review rules and invariants require an explicit ref")
	}
	data, errs := make([][]byte, len(names)), make([]error, len(names))
	// A few files need no reads side by side.
	slots := make(chan struct{}, min(maxRuleReads, 1+len(names)/maxRuleReads))
	var wg sync.WaitGroup
	for i, name := range names {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			data[i], errs[i] = gh.GetFileContent(ctx, owner, repo, name, ref)
		})
	}
	wg.Wait()
	out := make(map[string][]byte, len(names))
	for i, name := range names {
		switch {
		case isNotFoundErr(errs[i]):
		case errs[i] != nil:
			return nil, fmt.Errorf("fetch %s at %s: %w", name, ref, errs[i])
		default:
			out[name] = data[i]
		}
	}
	return out, nil
}
