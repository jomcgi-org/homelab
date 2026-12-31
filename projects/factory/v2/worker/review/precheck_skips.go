package review

import "strings"

func skippedGoTests(files []PullRequestFile) []string {
	var notes []string
	for _, f := range files {
		if !strings.HasSuffix(f.Path, "_test.go") {
			continue
		}
		for line := range strings.SplitSeq(f.Patch, "\n") {
			added, ok := strings.CutPrefix(line, "+")
			if !ok {
				continue
			}
			call, _, ok := strings.Cut(strings.TrimSpace(added), "(")
			if ok && (call == "t.Skip" || call == "t.Skipf" || call == "t.SkipNow") {
				notes = append(notes, f.Path+" adds a call to "+call)
				break
			}
		}
	}
	return notes
}
