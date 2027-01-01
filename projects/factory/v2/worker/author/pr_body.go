package author

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

var (
	deliveryKey = regexp.MustCompile(`^HOME-[0-9]+(-[0-9]+)*$`)
	// Omit the whole message on signs of credentials, environment dumps,
	// private notes or active Markdown. Never print a partial secret.
	unsafeMessage = regexp.MustCompile(`(?i)[=<>@\[\]\x00-\x08\x0b-\x1f\x7f\p{Cf}]|://|-----BEGIN|` +
		`github_pat_|gh[pousr]_|\bsk-|AKIA[A-Z0-9]{16}|` +
		`bearer\s|\b(password|passwd|token|secret|api[_ -]?key)\s+\S*\d\S*|private[ _-](comment|note|key)|` +
		`(password|passwd|authorization|cookie|api[_ -]?key|token|secret|credentials?|private)["']?\s*:`)
	longToken    = regexp.MustCompile(`[A-Za-z0-9_+]{32,}`)
	hexDigest    = regexp.MustCompile(`^(?:[0-9a-fA-F]{40}|[0-9a-fA-F]{64})$`)
	deliveryNote = regexp.MustCompile(`^(Validation|Tests?|Follow-up|Round-limit):`)
)

func hasOpaqueToken(s string) bool {
	for _, tok := range longToken.FindAllString(s, -1) {
		if hexDigest.MatchString(tok) {
			continue
		}
		var hasLetter, hasDigit bool
		for i := 0; i < len(tok); i++ {
			c := tok[i]
			if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
				hasLetter = true
			} else if c >= '0' && c <= '9' {
				hasDigit = true
			}
		}
		if hasLetter && hasDigit {
			return true
		}
	}
	return false
}

// deliveryBody uses only the commit that will be public, Git's aggregate
// counts and known check outcomes. Tracker text and turn output stay private.
func deliveryBody(key, message, stat, status string) string {
	return deliveryBodyFromCommits(key, []string{message}, stat, status)
}

// deliveryBodyFromCommits builds the PR body from coder commits ordered
// oldest-first: the primary summary comes from the oldest safe commit so later
// review-fix rounds preserve the change rationale, while Activation and other
// trailers come from the newest commit that states them.
func deliveryBodyFromCommits(key string, messages []string, stat, status string) string {
	key = strings.TrimSpace(key)
	if len(key) > 64 || !deliveryKey.MatchString(key) {
		return "Factory delivery.\n"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Factory delivery for %s.\n\n", key)
	summary, notes := commitsSummary(key, messages)
	if summary != "" {
		fmt.Fprintf(&b, "## Summary\n\n%s\n\n", summary)
	}
	if stat = strings.TrimSpace(stat); stat != "" && len(stat) <= 128 {
		fmt.Fprintf(&b, "## Changes\n\n%s\n\n", stat)
	}
	switch status {
	case "passed":
		b.WriteString("Pre-bundle checks passed.\n\n")
	case "repaired":
		b.WriteString("Pre-bundle checks passed after automatic fixes.\n\n")
	}
	footer := fmt.Sprintf("[View %s in itsaplan](https://factory-plan.jomcgi.dev/factory/issue/%s)\n\nRefs %s\n", key, key, key)
	for _, note := range notes {
		if b.Len()+len(note)+2+len(footer) <= 4096 {
			b.WriteString(note + "\n\n")
		}
	}
	return b.String() + footer
}

func commitsSummary(key string, messages []string) (string, []string) {
	if len(messages) == 0 {
		return "", nil
	}
	var summary string
	for _, msg := range messages {
		s, _, _ := parseCommitMessage(key, msg)
		if s != "" {
			summary = s
			break
		}
	}
	var activation, notes []string
	seen := make(map[string]struct{})
	for i := len(messages) - 1; i >= 0; i-- {
		_, act, n := parseCommitMessage(key, messages[i])
		if len(activation) == 0 && len(act) > 0 {
			activation = append(activation, act...)
		}
		for _, item := range n {
			if _, ok := seen[item]; ok {
				continue
			}
			seen[item] = struct{}{}
			notes = append(notes, item)
		}
	}
	return summary, append(activation, notes...)
}

func commitSummary(key, message string) (string, []string) {
	s, act, notes := parseCommitMessage(key, message)
	return s, append(act, notes...)
}

func parseCommitMessage(key, message string) (string, []string, []string) {
	if len(message) > 64*1024 || !utf8.ValidString(message) {
		return "", nil, nil
	}
	message = strings.TrimSpace(normalizeLineEndings(message))
	if message == "" || unsafeMessage.MatchString(message) || hasOpaqueToken(message) {
		return "", nil, nil
	}
	subject, body, _ := strings.Cut(message, "\n")
	var summary, activation, notes []string
	var openList *[]string
	for raw := range strings.SplitSeq(body, "\n") {
		indented := strings.HasPrefix(raw, " ") || strings.HasPrefix(raw, "\t")
		line := strings.TrimSpace(raw)
		if line == "" {
			openList = nil
			continue
		}
		if indented && openList != nil && len(*openList) > 0 {
			idx := len(*openList) - 1
			joined := (*openList)[idx] + " " + line
			if len(joined) <= 512 {
				(*openList)[idx] = joined
			}
			continue
		}
		openList = nil
		switch {
		case line == "Refs "+key:
		case strings.HasPrefix(line, "Refs "), strings.HasPrefix(line, "Closes "):
			if _, ref, _ := strings.Cut(line, " "); len(ref) <= 64 && deliveryKey.MatchString(ref) {
				notes = append(notes, line)
			}
		case strings.HasPrefix(line, "Activation:"):
			if len(line) <= 512 {
				activation = append(activation, line)
				openList = &activation
			}
		case deliveryNote.MatchString(line):
			if len(line) <= 512 {
				notes = append(notes, line)
				openList = &notes
			}
		default:
			summary = append(summary, line)
		}
	}
	if len(summary) == 0 {
		summary = append(summary, subject)
	}
	return boundedSummary(strings.Join(summary, " ")), activation, notes
}

func boundedSummary(prose string) string {
	if len(prose) <= 1500 {
		return prose
	}
	short := prose[:1497]
	if space := strings.LastIndexByte(short, ' '); space > 0 {
		short = short[:space]
	}
	return strings.ToValidUTF8(short, "") + "…"
}
