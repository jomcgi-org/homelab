package review

import "strings"

// A pre-check reads files in path order. Its notes can quote any part of the PR.
type precheck func([]PullRequestFile) []string

const maxPrecheckBytes = 1024

func writePrechecks(b *strings.Builder, checks []precheck, files []PullRequestFile) {
	var notes strings.Builder
	left := maxPrecheckBytes
	for _, check := range checks {
		for _, note := range check(files) {
			// Count each escaped line with its quote prefix and newline.
			if len(note) > left || strings.TrimSpace(note) == "" {
				continue
			}
			line := untrustedLine(note)
			if size := len(line) + len("> \n"); size <= left {
				notes.WriteString(line + "\n")
				left -= size
			}
		}
	}
	if notes.Len() > 0 {
		b.WriteString("\n## Pre-checks\n\n")
		writeUntrusted(b, "PRE-CHECKS", notes.String())
	}
}
