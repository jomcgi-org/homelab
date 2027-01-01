package review

import (
	"path"
	"regexp"
	"strings"
)

var removedControl = regexp.MustCompile(`(?im)^-.*negative[ _-]?control`)

// EvaluationPath reports whether p matches the embedded Evaluation Integrity
// review skill globs.
func EvaluationPath(p string) bool {
	return evaluationPath(p)
}

func evaluationPath(p string) bool {
	for _, s := range modules.skills {
		if s.Name == "Evaluation Integrity" {
			return matchAnyGlob(s.Paths, p)
		}
	}
	return false
}

// These are leads for the reviewer. A patch can omit the enclosing YAML key
// or the replacement for a removed line.
func evaluationIntegrity(files []PullRequestFile) []string {
	var notes []string
	for _, f := range files {
		if !evaluationPath(f.Path) {
			continue
		}
		if path.Base(f.Path) != "experiment.yaml" {
			if removedControl.MatchString(f.Patch) {
				notes = append(notes, f.Path+" removes a line about a negative control")
			}
			continue
		}
		var editable, risky bool
		present, removed := map[string]bool{}, map[string]bool{}
		for line := range strings.SplitSeq(f.Patch, "\n") {
			if strings.HasPrefix(line, "@@") {
				editable = false
			}
			if len(line) < 2 || !strings.ContainsRune(" +-", rune(line[0])) {
				continue
			}
			content, _, _ := strings.Cut(line[1:], "#")
			content = strings.TrimSpace(content)
			if content == "" {
				continue
			}
			key, value, field := strings.Cut(content, ":")
			if line[0] == '-' {
				if field {
					removed[key] = true
				}
				continue
			}
			if field && !strings.HasPrefix(content, "-") {
				switch strings.TrimSpace(value) {
				case "[]", "null", "~":
					removed[key] = true
				default:
					present[key] = true
				}
				editable = key == "editable_paths"
				content = value
			}
			if editable && line[0] == '+' {
				for _, token := range []string{"experiment.yaml", "evaluator", "holdout", "_test.go", "REVIEW.md"} {
					risky = risky || strings.Contains(content, token)
				}
			}
		}
		for _, key := range []string{"guard_metrics", "immutable_paths"} {
			if !present[key] && (f.Status == "added" || removed[key]) {
				notes = append(notes, f.Path+" patch shows no active "+key+" after the change")
			}
		}
		if risky {
			notes = append(notes, f.Path+" adds a protected path to editable_paths")
		}
	}
	return notes
}
