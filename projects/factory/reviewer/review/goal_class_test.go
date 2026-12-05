package review

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/connector/github"
	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
)

// Goal classes (HOME-1127): on a docs, test or spike head a criterion finding
// advises; on every other head it blocks as before.

func classFiles(paths ...string) []github.PullRequestFile {
	var out []github.PullRequestFile
	for _, p := range paths {
		out = append(out, github.PullRequestFile{Path: p, Status: "modified", Additions: 1, Patch: "+changed"})
	}
	return out
}

func TestGoalClassFromPathsAndTrustedTitle(t *testing.T) {
	trusted := func(title string) *IssueEvidence { return &IssueEvidence{Key: "HOME-58", Title: title, Trusted: true} }
	full := make([]github.PullRequestFile, github.MaxFilePages*github.MaxListed)
	for i := range full {
		full[i].Path = "docs/page.md"
	}
	for _, tc := range []struct {
		name  string
		issue *IssueEvidence
		files []github.PullRequestFile
		want  string
	}{
		{"markdown and a docs directory", trusted("Read the issue"), classFiles("README.md", "docs/agents/review.md", "projects/x/docs/figure.svg", "NOTES.MD", "a.markdown"), goalClassDocs},
		{"test files and a tests directory", trusted("Read the issue"), classFiles("pkg/a_test.go", "pkg/test_a.py", "a_test.py", "projects/factory/tests/itsaplan/fixture.sql"), goalClassTest},
		{"code with docs stays code", trusted("Read the issue"), classFiles("README.md", "main.go"), ""},
		{"code with tests stays code", trusted("Read the issue"), classFiles("pkg/a.go", "pkg/a_test.go"), ""},
		{"docs with tests has no class", trusted("Read the issue"), classFiles("README.md", "pkg/a_test.go"), ""},
		{"no files", trusted("Read the issue"), nil, ""},
		{"a full file list may be cut", trusted("Read the issue"), full, ""},
		{"code renamed into docs", nil, []github.PullRequestFile{{Path: "docs/a.md", PreviousPath: "pkg/a.go", Status: "renamed"}}, ""},
		{"docs renamed within docs", nil, []github.PullRequestFile{{Path: "docs/b.md", PreviousPath: "docs/a.md", Status: "renamed"}}, goalClassDocs},
		{"a rendered chart test template", nil, classFiles("projects/x/chart/templates/tests/job.yaml"), ""},
		{"a rendered chart file named Markdown", nil, classFiles("projects/x/chart/templates/extra.md"), ""},
		{"names that only look like docs", nil, classFiles("pkg/docs.go", "mydocs/a.go", "a.md.go"), ""},
		{"names that only look like tests", nil, classFiles("pkg/test_helpers.go", "testing/a.go", "a_test.go.txt", "a.test.ts"), ""},
		{"spike by trusted title", trusted("Spike: try the scan"), classFiles("main.go"), goalClassSpike},
		{"spike in any case, by first word", trusted("  spike steering a session"), classFiles("main.go"), goalClassSpike},
		{"spike with no files", trusted("Spike"), nil, goalClassSpike},
		{"paths name the class of a spike's docs head", trusted("Spike: try the scan"), classFiles("README.md"), goalClassDocs},
		{"a longer first word is no spike", trusted("Spikes in review latency"), classFiles("main.go"), ""},
		{"spike later in the title", trusted("Report on the Spike"), classFiles("main.go"), ""},
		{"untrusted title", &IssueEvidence{Key: "HOME-58", Title: "Spike: try the scan"}, classFiles("main.go"), ""},
		{"clipped issue", &IssueEvidence{Key: "HOME-58", Title: "Spike: try the scan", Trusted: true, Clipped: true}, classFiles("main.go"), ""},
		{"no issue", nil, classFiles("main.go"), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := goalClass(tc.issue, tc.files); got != tc.want {
				t.Fatalf("class = %q, want %q", got, tc.want)
			}
		})
	}
}

// The published words of an advisory finding are fixed text with the class.
// Only not_met and unclear criteria change; the overall finding does not.
func TestGoalFindingsAdviseOnDocsTestAndSpikeHeads(t *testing.T) {
	criteria := []GoalVerdict{{1, goalMet}, {2, goalNotMet}, {3, goalUnclear}, {4, goalLive}, {5, goalOwned}}
	for _, class := range []string{goalClassDocs, goalClassTest, goalClassSpike} {
		t.Run(class, func(t *testing.T) {
			got := goalFindings("HOME-58", &GoalCheck{Overall: goalNotMet, Criteria: criteria, Class: class})
			want := []Finding{
				{
					ID: "HOME-58:goal", Severity: SeverityHigh, Verdict: goalNotMet, Title: "HOME-58: stated problem not addressed",
					Detail: "The goal check found that the PR does not address the stated problem of HOME-58. " +
						"The goal check's reasons are private, because the issue is: docs/agents/reference.md \"Private goal reasons\" says how to read them.",
				},
				{
					ID: "HOME-58:goal:criterion-2", Severity: SeverityLow, Verdict: goalNotMet, Advisory: true, Title: "HOME-58 criterion 2: not met (advisory)",
					Detail: "Advisory on a " + class + " PR: a criterion finding does not block. " +
						"The goal check found that the diff does not meet criterion 2 of HOME-58. Meet it in the diff, or move it to another issue in the issue text or a linked trusted decision. " +
						"The goal check's reasons are private, because the issue is: docs/agents/reference.md \"Private goal reasons\" says how to read them.",
				},
				{
					ID: "HOME-58:goal:criterion-3", Severity: SeverityLow, Verdict: goalUnclear, Advisory: true, Kind: KindEvidence, Title: "HOME-58 criterion 3: unverified (advisory)",
					Detail: "Advisory on a " + class + " PR: a criterion finding does not block. " +
						"Missing evidence, not a confirmed defect: the goal check cannot verify the PR against criterion 3 of HOME-58 from the diff and the issue evidence. " +
						"Make the diff show it, or restate it in the issue so that the diff can. Test results are not the missing evidence: required CI checks them.",
				},
				{
					ID: "HOME-58:goal:criterion-4", Severity: SeverityLow, Verdict: goalLive, Title: "HOME-58 criterion 4: to check after rollout",
					Detail: "The goal check found that only a rollout or live use can verify the PR against criterion 4 of HOME-58. The delivery owner checks it after rollout.",
				},
				{
					ID: "HOME-58:goal:criterion-5", Severity: SeverityLow, Verdict: goalOwned, Title: "HOME-58 criterion 5: owned by a follow-up",
					Detail: "An open follow-up owns criterion 5 of HOME-58.",
				},
			}
			if len(got) != len(want) {
				t.Fatalf("findings = %+v", got)
			}
			for i := range want {
				if got[i] != want[i] {
					t.Errorf("finding %d = %+v, want %+v", i, got[i], want[i])
				}
			}
			// The overall finding keeps its severity for every verdict.
			for verdict, severity := range map[string]string{goalUnclear: SeverityMedium, goalLive: SeverityLow} {
				f := goalFindings("HOME-58", &GoalCheck{Overall: verdict, Criteria: []GoalVerdict{}, Class: class})
				if len(f) != 1 || f[0].ID != "HOME-58:goal" || f[0].Severity != severity || f[0].Advisory || strings.Contains(f[0].Title, "advisory") {
					t.Errorf("overall %s = %+v", verdict, f)
				}
			}
		})
	}
	// Any other class value, such as one a damaged record holds, blocks.
	for _, class := range []string{"", "code", "Docs", "docs "} {
		for _, f := range goalFindings("HOME-58", &GoalCheck{Overall: goalMet, Criteria: criteria, Class: class}) {
			if f.Advisory || strings.Contains(f.Title+f.Detail, "dvisory") || (f.Verdict == goalNotMet || f.Verdict == goalUnclear) && f.Severity != SeverityMedium {
				t.Errorf("class %q: %+v", class, f)
			}
		}
	}
	// An unavailable goal check is low on every head (HOME-1793).
	if u := goalFindings("HOME-58", nil); len(u) != 1 || u[0].Severity != SeverityLow {
		t.Fatalf("unavailable = %+v", u)
	}
	// The State keeps the class, so a replay renders the same findings.
	data, _ := json.Marshal(GoalCheck{Head: shaA, Overall: goalMet, Criteria: criteria, Class: goalClassDocs})
	var stored GoalCheck
	if err := json.Unmarshal(data, &stored); err != nil || stored.Class != goalClassDocs {
		t.Fatalf("stored class = %q, %v", stored.Class, err)
	}
}

// A criterion that blocked an earlier code head advises on a later docs head:
// the head's class decides, and no earlier severity returns. The overall
// finding and every other finding block as on a code head.
func TestAdvisoryCriteriaNeverBlockAndTheRestStillDoes(t *testing.T) {
	prior := []Finding{
		{ID: "HOME-58:goal:criterion-2", Severity: SeverityMedium},
		{ID: "HOME-58:goal:criterion-3", Severity: SeverityMedium},
	}
	run := func(class, overall string, extra ...Finding) Assessment {
		r := &Report{Findings: extra}
		applyGoal(r, prior, "HOME", "HOME-58", &GoalCheck{Overall: overall, Class: class, Counted: 3, Criteria: []GoalVerdict{{1, goalMet}, {2, goalNotMet}, {3, goalUnclear}}})
		return Assess(r, prior)
	}
	ids := func(bs []Blocked) string {
		var out []string
		for _, b := range bs {
			out = append(out, b.Severity+" "+b.ID)
		}
		return strings.Join(out, ", ")
	}
	for _, class := range []string{goalClassDocs, goalClassTest, goalClassSpike} {
		a := run(class, goalMet)
		if a.Conclusion != ConclusionSuccess || len(a.Blocking) != 0 || len(a.Optional) != 2 || len(a.Deferred) != 0 {
			t.Fatalf("%s: conclusion %s, blocking %s, optional %+v", class, a.Conclusion, ids(a.Blocking), a.Optional)
		}
		for _, f := range a.Optional {
			if f.Severity != SeverityLow || !strings.HasSuffix(f.Title, "(advisory)") {
				t.Fatalf("%s: optional = %+v", class, f)
			}
		}
		// The stated problem is not addressed: high, on every class.
		if a := run(class, goalNotMet); a.Conclusion != ConclusionFailure || ids(a.Blocking) != "high HOME-58:goal" {
			t.Fatalf("%s: overall not_met: %s, blocking %s", class, a.Conclusion, ids(a.Blocking))
		}
		// The stated problem is unverified: medium, on every class.
		if a := run(class, goalUnclear); a.Conclusion != ConclusionFailure || ids(a.Blocking) != "medium HOME-58:goal" {
			t.Fatalf("%s: overall unclear: %s, blocking %s", class, a.Conclusion, ids(a.Blocking))
		}
		// A code review finding blocks beside advisory criteria.
		if a := run(class, goalMet, Finding{ID: "README.md:correctness", Severity: SeverityMedium, Path: "README.md", Title: "The command fails"}); a.Conclusion != ConclusionFailure || ids(a.Blocking) != "medium README.md:correctness" {
			t.Fatalf("%s: code finding: %s, blocking %s", class, a.Conclusion, ids(a.Blocking))
		}
	}
	// A code head: both criteria block at their earlier severity.
	if a := run("", goalMet); a.Conclusion != ConclusionFailure || ids(a.Blocking) != "medium HOME-58:goal:criterion-2, medium HOME-58:goal:criterion-3" {
		t.Fatalf("code head: %s, blocking %s", a.Conclusion, ids(a.Blocking))
	}
	// The agent cannot mark its own finding advisory: the field is not read.
	r, err := ParseReport("```json\n" + `{"summary":"s","findings":[{"id":"x.go:correctness","severity":"medium","path":"x.go","line":1,"title":"t","detail":"d","advisory":true,"Advisory":true}]}` + "\n```")
	if err != nil || len(r.Findings) != 1 || r.Findings[0].Advisory {
		t.Fatalf("a report set Advisory: %+v, %v", r, err)
	}
}

// classReply judges criterion 2 not met and criterion 3 unclear.
const classReply = "Criterion 2: PRIVATE-TWO is missing.\nCriterion 3: Searched manifest.yaml; missing PRIVATE-THREE image digest.\n\n```json\n" +
	`{"criteria": [{"criterion": 1, "verdict": "met"}, {"criterion": 2, "verdict": "not_met"}, {"criterion": 3, "verdict": "unclear"}], "overall": "met"}` + "\n```"

// The check and the comment of each class: what blocks, and the words.
func TestGoalClassDecidesTheCheckAndItsWording(t *testing.T) {
	for _, tc := range []struct {
		name, title string
		authors     []string
		files       []github.PullRequestFile
		class       string
	}{
		{"docs", "Read the issue", nil, classFiles("README.md", "docs/agents/review.md"), goalClassDocs},
		{"test", "Read the issue", nil, classFiles("pkg/a_test.go", "projects/factory/tests/itsaplan/fixture.sql"), goalClassTest},
		{"spike", "Spike: try the scan", nil, classFiles("main.go"), goalClassSpike},
		{"spike title by an untrusted editor", "Spike: try the scan", []string{"human", "bot"}, classFiles("main.go"), ""},
		{"code and docs", "Read the issue", nil, classFiles("README.md", "main.go"), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, api := issueHarness(t)
			withComments(h)
			api.issue.Title = tc.title
			api.issue.Description = "Done when\n1. PRIVATE-ONE\n2. PRIVATE-TWO\n3. PRIVATE-THREE"
			if tc.authors != nil {
				api.textAuthors = tc.authors
			}
			h.gh.withLock(func() { h.gh.prs[7].Files = tc.files })
			h.k.goal = classReply
			e, ctx, _ := h.start()
			task := runReview(t, h, e, ctx, 7, shaA)
			h.k.finish(task, kagent.StateCompleted, report(t, passing))
			e.Wait()
			c := h.gh.check(shaA)
			st, _ := LoadState(c.Text)
			out := published(t, h)
			if strings.Contains(out, "PRIVATE") || st.Goal == nil || st.Goal.Class != tc.class {
				t.Fatalf("goal = %+v, published = %q", st.Goal, out)
			}
			if tc.class == "" {
				if c.Conclusion != ConclusionFailure || c.Title != "2 blocking findings (2 medium)" || len(st.Blocking) != 2 || strings.Contains(out, "dvisory") ||
					!strings.Contains(c.Summary, "- **medium** HOME-58 criterion 2: not met (`HOME-58:goal:criterion-2`)") ||
					!strings.Contains(c.Summary, "- **medium** HOME-58 criterion 3: unverified (`HOME-58:goal:criterion-3`)") {
					t.Fatalf("check = %s %q, blocking %+v: %s", c.Conclusion, c.Title, st.Blocking, c.Summary)
				}
				return
			}
			// The low finding of the code review is the third optional one.
			if c.Conclusion != ConclusionSuccess || c.Title != "No blocking findings, 3 optional" || len(st.Blocking) != 0 {
				t.Fatalf("check = %s %q, blocking %+v: %s", c.Conclusion, c.Title, st.Blocking, c.Summary)
			}
			advice := "Advisory on a " + tc.class + " PR: a criterion finding does not block. "
			for _, want := range []string{
				"### Optional\n\n",
				"- **low** HOME-58 criterion 2: not met (advisory) (`HOME-58:goal:criterion-2`): " + advice + "The goal check found that the diff does not meet criterion 2 of HOME-58.",
				"- **low** HOME-58 criterion 3: unverified (advisory) (`HOME-58:goal:criterion-3`): " + advice + "Missing evidence, not a confirmed defect:",
			} {
				if !strings.Contains(c.Summary, want) {
					t.Errorf("check summary lacks %q: %s", want, c.Summary)
				}
			}
			body := onlyComment(t, h, 7).Body
			for _, want := range []string{
				"No blocking findings · 3 optional",
				"Acceptance check at `aaaaaaa` verified 1 of 3 criteria.",
				"| ⚪ Low | HOME-58 criterion 2: not met (advisory) | — |",
				"| ⚪ Low | HOME-58 criterion 3: unverified (advisory) | — |",
				"<summary>⚪ Low · HOME-58 criterion 2: not met (advisory)</summary>\n\n" + advice,
			} {
				if !strings.Contains(body, want) {
					t.Errorf("comment lacks %q: %s", want, body)
				}
			}
			if strings.Contains(c.Summary, "### Blocking") || strings.Contains(body, "Changes requested") {
				t.Errorf("an advisory head shows a blocker: %s\n%s", c.Summary, body)
			}
		})
	}
}

// The class is the head's: a criterion that blocked a code head advises once
// the head holds only docs, and blocks again when a later head adds code.
func TestGoalClassFollowsEachHead(t *testing.T) {
	h, api := issueHarness(t)
	api.issue.Description = "Done when\n1. PRIVATE-ONE\n2. PRIVATE-TWO\n3. PRIVATE-THREE"
	h.k.goal = classReply
	e, ctx, _ := h.start()
	review := func(sha string, files []github.PullRequestFile) (*fakeCheck, State) {
		t.Helper()
		h.gh.withLock(func() { h.gh.prs[7].Files = files })
		if sha != shaA {
			h.gh.push(7, sha)
		}
		task := runReview(t, h, e, ctx, 7, sha)
		h.k.finish(task, kagent.StateCompleted, report(t, passing))
		e.Wait()
		c := h.gh.check(sha)
		st, _ := LoadState(c.Text)
		return c, st
	}
	blocked := func(st State) map[string]string {
		out := map[string]string{}
		for _, f := range st.Blocking {
			out[f.ID] = f.Severity
		}
		return out
	}
	c, st := review(shaA, classFiles("README.md", "main.go"))
	if b := blocked(st); c.Conclusion != ConclusionFailure || len(b) != 2 || b["HOME-58:goal:criterion-2"] != SeverityMedium || b["HOME-58:goal:criterion-3"] != SeverityMedium {
		t.Fatalf("code head = %s, blocking %v", c.Conclusion, b)
	}
	c, st = review(strings.Repeat("b", 40), classFiles("README.md"))
	if c.Conclusion != ConclusionSuccess || len(st.Blocking) != 0 || st.Goal == nil || st.Goal.Class != goalClassDocs ||
		!strings.Contains(c.Summary, "HOME-58 criterion 2: not met (advisory)") || strings.Contains(c.Summary, "keeps its earlier severity") {
		t.Fatalf("docs head = %s, blocking %v: %s", c.Conclusion, blocked(st), c.Summary)
	}
	c, st = review(strings.Repeat("c", 40), classFiles("README.md", "main.go"))
	if b := blocked(st); c.Conclusion != ConclusionFailure || len(b) != 2 || b["HOME-58:goal:criterion-2"] != SeverityMedium || st.Goal == nil || st.Goal.Class != "" ||
		strings.Contains(c.Summary, "dvisory") {
		t.Fatalf("later code head = %s, blocking %v: %s", c.Conclusion, b, c.Summary)
	}
}
