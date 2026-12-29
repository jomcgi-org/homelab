package review

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestFeedbackHasThePlaceAndTheDetail(t *testing.T) {
	const fence = "\x60\x60\x60"
	findings := []Finding{
		{ID: "b:style", Severity: SeverityMedium, Path: "b.go", Title: "Whole file"},
		{ID: "low", Severity: SeverityLow, Path: "c.go", Line: 1, Title: "Does not block"},
		{ID: "a:race", Severity: SeverityHigh, Path: "pkg/@x/a.go", Line: 12, Title: "Lost\nupdate", Detail: "  Two writers.\r\n\n" + fence + "go\nx++\n" + fence + "\n"},
		{ID: "none", Severity: SeverityMedium, Title: "No place", Detail: " \n"},
	}
	want := []string{
		"[high] a:race (pkg/@x/a.go:12): Lost update\n  Two writers.\n  " + fence + "go\n  x++\n  " + fence,
		"[medium] b:style (b.go): Whole file",
		"[medium] none: No place",
	}
	if got := BlockingNotes(findings); fmt.Sprintf("%q", got) != fmt.Sprintf("%q", want) {
		t.Errorf("notes\n%q, want\n%q", got, want)
	}
	const summary = "- [high] `a:race` `pkg/@x/a.go:12`: Lost update\n  > Two writers.\n  > " + fence + "go\n  > x++\n  > " + fence + "\n- [medium] `b:style` `b.go`: Whole file"
	if got := formatBlockingSummary([]Finding{findings[2], findings[0]}); got != summary {
		t.Errorf("summary\n%s\nwant\n%s", got, summary)
	}
	if BlockingNotes(nil) != nil || formatBlockingSummary(nil) != "" {
		t.Error("text without a finding")
	}
}

// CheckVerdict reads HTML comments in the summary, so a model cannot write one.
func TestFeedbackHasNoMarkerAndNoMention(t *testing.T) {
	f := Finding{ID: "x`" + v1GateOnlyMarker, Severity: SeverityHigh, Path: "a`" + v1RetryMarker, Title: "ask @joe " + v1GateOnlyMarker, Detail: "<!-<!--- @joe\x00\u2028" + v1RetryMarker}
	got := formatBlockingSummary([]Finding{f})
	if strings.Contains(got, "<!--") || strings.Contains(got, "@") || strings.Contains(got, "\x00") || strings.Count(got, "`") != 4 {
		t.Errorf("summary %q", got)
	}
}

func TestFeedbackIsBounded(t *testing.T) {
	for name, detail := range map[string]string{
		"text": strings.Repeat("long text ", 2000), "lines": strings.Repeat("a\n", 9000),
		"JSON escapes": strings.Repeat("<\"\\", 5000), "runes": strings.Repeat("界", 9000), "not UTF-8": strings.Repeat("\xff界", 9000),
	} {
		for _, count := range []int{1, 5, 400} {
			var findings []Finding
			for i := range count {
				findings = append(findings, Finding{
					ID: fmt.Sprintf("id-%d", i), Severity: SeverityHigh, Path: strings.Repeat("p/", i%300) + "a.go", Line: i + 1, Title: "title " + detail, Detail: detail,
				})
			}
			notes, summary := BlockingNotes(findings), formatBlockingSummary(findings)
			raw, _ := json.Marshal(notes)
			if len(raw) > maxNotesBytes || len(summary) > maxSummaryBytes || strings.Contains(string(raw)+summary, "\ufffd") {
				t.Errorf("%s of %d findings: %d bytes of notes and %d of summary", name, count, len(raw), len(summary))
			}
			if count > 5 {
				if last := notes[len(notes)-1]; last != fmt.Sprintf("%d more blocking finding(s) did not fit here.", count-len(notes)+1) {
					t.Errorf("%s: the last note is %q", name, last)
				}
				continue
			}
			for i, note := range notes {
				if !strings.HasPrefix(note, fmt.Sprintf("[high] id-%d (", i)) || !strings.Contains(note, "\n  ") || len(notes) != count {
					t.Errorf("%s: note %d of %d is %.80q, want a headline and a detail", name, i, len(notes), note)
				}
			}
			if again := formatBlockingSummary(findings); again != summary || strings.TrimSpace(summary) != summary {
				t.Errorf("%s: the summary changes", name)
			}
		}
	}
}
