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
		"[high] a:race (pkg/@x/a.go:12): Lost update\n  Two writers.\n\n  " + fence + "go\n  x++\n  " + fence,
		"[medium] b:style (b.go): Whole file",
		"[medium] none: No place",
	}
	if got := BlockingNotes(findings); fmt.Sprintf("%q", got) != fmt.Sprintf("%q", want) {
		t.Errorf("notes\n%q, want\n%q", got, want)
	}
	const summary = "- [high] `a:race` `pkg/@x/a.go:12`: Lost update\n\n  Two writers.\n\n  " + fence + "go\n  x++\n  " + fence + "\n- [medium] `b:style` `b.go`: Whole file"
	if got := formatBlockingSummary([]Finding{findings[2], findings[0]}); got != summary {
		t.Errorf("summary\n%s\nwant\n%s", got, summary)
	}
	if BlockingNotes(nil) != nil || formatBlockingSummary(nil) != "" {
		t.Error("text without a finding")
	}
}

func TestFeedbackKeepsParagraphsAndLists(t *testing.T) {
	f := Finding{
		ID: "a:race", Severity: SeverityHigh, Path: "a.go", Line: 12, Title: "Lost update",
		Detail: "\n\nTwo writers.\n \n\n\t\nTo fix it:\n\n- Take the lock.\n  - Or use a queue.\n- Add a test.\n\n",
	}
	const summary = "- [high] `a:race` `a.go:12`: Lost update\n\n  Two writers.\n\n  To fix it:\n\n  - Take the lock.\n    - Or use a queue.\n  - Add a test."
	if got := formatBlockingSummary([]Finding{f}); got != summary {
		t.Errorf("summary\n%s\nwant\n%s", got, summary)
	}
	const line = "**[high]** Lost update\n\nTwo writers.\n\nTo fix it:\n\n- Take the lock.\n  - Or use a queue.\n- Add a test.\n\n<sub>`a:race`</sub>"
	if got := lineBody(f, false); got != line {
		t.Errorf("line comment\n%s\nwant\n%s", got, line)
	}
	f.Detail = " \n"
	if got := lineBody(f, false); got != "**[high]** Lost update\n\n<sub>`a:race`</sub>" {
		t.Errorf("line comment without a detail\n%s", got)
	}
}

func TestUnconfirmedEvidenceFitsTheFinding(t *testing.T) {
	f := Finding{
		ID: "a:race", Severity: SeverityHigh, Title: "Lost update", Detail: strings.Repeat("detail ", 2000),
		Unconfirmed: "  No reply\nfrom @owner.  ",
	}
	const note = "Unconfirmed: No reply from ＠owner."
	line := lineBody(f, false)
	if !strings.Contains(line, "\n\n"+note+"\n\ndetail") || len(line) > maxLineBodyBytes || !strings.HasSuffix(line, "<sub>`a:race`</sub>") {
		t.Errorf("line comment = %q", line)
	}
	verdict := ComputeVerdict(VerdictInput{Findings: []Finding{f}})
	for name, text := range map[string]string{
		"check":    verdict.Summary,
		"comment":  reviewText{verdict: verdict, findings: []Finding{f}}.format(maxCommentBytes),
		"advisory": formatAdvisorySummary([]Finding{f}),
	} {
		if !strings.Contains(text, "\n  "+note+"\n") || len(text) > maxSummaryBytes {
			t.Errorf("%s = %q", name, text)
		}
	}
	f.Unconfirmed = strings.Repeat("@owner ", 2000)
	if got := lineBody(f, false); len(got) > maxLineBodyBytes || !strings.Contains(got, cutMark+"\n\ndetail") {
		t.Error("a long uncertainty line displaced the detail")
	}
}

// An open code block would take the ID at the end of a line comment.
func TestALineCommentClosesItsCodeBlock(t *testing.T) {
	const fence = "\x60\x60\x60"
	for detail, want := range map[string]string{
		"a\n" + fence + "go\nx":                      "\nx\n" + fence,
		"- a\n  " + fence + "\n  x":                  "\n  x\n  " + fence,
		"- " + fence + "\n  x":                       "\n  x\n  " + fence,
		"- " + fence + "\n  x\n  " + fence:           "\n  x\n  " + fence,
		"~~~~\n" + fence + "\n~~~\nx":                "\nx\n~~~~",
		fence + "\nx\n" + fence + "`":                "\nx\n" + fence + "`",
		fence + "go`` is inline":                     fence + "go`` is inline",
		fence + "\n" + strings.Repeat("long ", 2000): cutMark + "\n" + fence,
	} {
		text, _, _ := strings.Cut(lineBody(Finding{ID: "a", Severity: SeverityLow, Title: "T", Detail: detail}, false), "\n\n<sub>`a`</sub>")
		if !strings.HasSuffix(text, want) || strings.HasSuffix(text, "\n"+fence+"\n"+fence) {
			t.Errorf("%.40q gives %q, want the end %q", detail, text[max(0, len(text)-60):], want)
		}
	}
	if n := len(lineBody(Finding{ID: strings.Repeat("i", 512), Title: strings.Repeat("t", 900), Detail: strings.Repeat("`", 9000)}, false)); n > maxLineBodyBytes {
		t.Errorf("a line comment has %d bytes", n)
	}
}

// PR #11239 showed the gate finding as advisory after the approval.
func TestAClearedGateFindingIsNotAdvisory(t *testing.T) {
	gate := Finding{ID: "AGENTS.md:human-gate", Severity: SeverityHigh, Path: "AGENTS.md", Line: 3, Title: "Needs an approval", Detail: "The gate detail"}
	defect := Finding{ID: "a.go:bug", Severity: SeverityHigh, Path: "a.go", Line: 1, Title: "Bug"}
	hint := Finding{ID: "a.go:hint", Severity: SeverityLow, Path: "a.go", Line: 2, Title: "Hint"}
	const clearedLine = "### Fixed and closed findings\n\n- **Human gate cleared:** [high] `AGENTS.md:human-gate` `AGENTS.md:3`: Needs an approval"
	approved := GateEvalResult{Needed: true, Cleared: true, JoeExactHeadApproved: true, Approver: "jomcgi"}
	authored := GateEvalResult{Needed: true, Cleared: true, ClearedByAuthorship: true, AuthorshipReason: "author jomcgi"}
	for name, tc := range map[string]struct {
		gate     GateEvalResult
		findings []Finding
		status   string
		cleared  bool
	}{
		"an approval":              {approved, []Finding{gate}, "**Open:** 0 blocking, 0 advisory.", true},
		"the authorship":           {authored, []Finding{gate, hint}, "**Open:** 0 blocking, 1 advisory.", true},
		"an approval and a defect": {approved, []Finding{gate, defect}, "**Open:** 1 blocking, 0 advisory.", true},
		"no approval":              {GateEvalResult{Needed: true}, []Finding{gate, hint}, "**Open:** 1 blocking, 1 advisory.", false},
	} {
		t.Run(name, func(t *testing.T) {
			verdict := ComputeVerdict(VerdictInput{Findings: tc.findings, Gate: tc.gate, RequiredChecksGreen: true})
			text := reviewText{verdict: verdict, findings: tc.findings}.format(maxCommentBytes)
			if !strings.HasPrefix(text, tc.status) || strings.Contains(text, clearedLine) != tc.cleared || strings.Contains(text, gate.Detail) == tc.cleared {
				t.Errorf("the comment is\n%s", text)
			}
			_, advisory, _ := strings.Cut(text, "### Advisory findings")
			advisory, _, _ = strings.Cut(advisory, "### Fixed and closed")
			if strings.Contains(advisory, gate.ID) {
				t.Errorf("the gate finding is advisory in\n%s", text)
			}
		})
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
				if last := notes[len(notes)-1]; last != fmt.Sprintf("%d more finding(s) did not fit here.", count-len(notes)+1) {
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
