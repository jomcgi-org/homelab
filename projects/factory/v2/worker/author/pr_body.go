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
		`github_pat_|gh[pousr]_|\bsk-|AKIA[A-Z0-9]{16}|[a-z0-9_+]{32}|` +
		`bearer\s|\b(password|passwd|token|secret|api[_ -]?key)\s+\S*\d\S*|private[ _-](comment|note|key)|` +
		`(password|passwd|authorization|cookie|api[_ -]?key|token|secret|credentials?|private)["']?\s*:`)
	deliveryNote = regexp.MustCompile(`^(Validation|Tests?|Follow-up|Round-limit):`)
)

// deliveryBody uses only the commit that will be public, Git's aggregate
// counts and known check outcomes. Tracker text and turn output stay private.
func deliveryBody(key, message, stat, status string) string {
	key = strings.TrimSpace(key)
	if len(key) > 64 || !deliveryKey.MatchString(key) {
		return "Factory delivery.\n"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Factory delivery for %s.\n\n", key)
	summary, notes := commitSummary(key, message)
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

func commitSummary(key, message string) (string, []string) {
	if len(message) > 64*1024 || !utf8.ValidString(message) {
		return "", nil
	}
	message = strings.TrimSpace(normalizeLineEndings(message))
	if message == "" || unsafeMessage.MatchString(message) {
		return "", nil
	}
	subject, body, _ := strings.Cut(message, "\n")
	var summary, activation, notes []string
	for line := range strings.SplitSeq(body, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "", line == "Refs "+key:
		case strings.HasPrefix(line, "Refs "), strings.HasPrefix(line, "Closes "):
			if _, ref, _ := strings.Cut(line, " "); len(ref) <= 64 && deliveryKey.MatchString(ref) {
				notes = append(notes, line)
			}
		case strings.HasPrefix(line, "Activation:"):
			if len(line) <= 512 {
				activation = append(activation, line)
			}
		case deliveryNote.MatchString(line):
			if len(line) <= 512 {
				notes = append(notes, line)
			}
		default:
			summary = append(summary, line)
		}
	}
	if len(summary) == 0 {
		summary = append(summary, subject)
	}
	return boundedSummary(strings.Join(summary, " ")), append(activation, notes...)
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
