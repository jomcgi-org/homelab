package intsecaudit

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

const (
	base = "1111111111111111111111111111111111111111"
	head = "2222222222222222222222222222222222222222"
)

func testConfig() Config {
	return Config{
		AgentNamespace: "factory-intsec",
		AgentName:      "intsec-audit",
		AgentKey:       "homelab-intsec",
		Project:        "INTSEC",
		Label:          "intsec",
		Repository:     "https://github.com/jomcgi-org/homelab",
		Branch:         "main",
		Model:          "claude-mythos-5-2",
		DiffRoots:      []string{"projects", ".github"},
		Rotation:       []string{"projects/factory/broker", "projects/factory/connector"},
		RunTimeout:     "8h",
		MaxNewIssues:   2,
	}
}

func record(fp, severity string) map[string]any {
	return map[string]any{
		"fingerprint": fp, "title": "Ping @joe now", "severity": severity, "function": "Serve",
		"confidence": "high", "bug_class": "authz", "location": "projects/a.go:12",
		"commit": head, "range": base + ".." + head, "subsystem": "projects/factory/broker",
		"trace":        []string{"a.go:12 - x"},
		"verification": map[string]any{"test_command": "go test ./x"},
	}
}

func resultLine(t *testing.T, records ...map[string]any) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"version": 1, "base": base, "head": head, "dropped": 0,
		"toolchain_ok": true, "toolchain_problems": []string{},
		"subsystem": "projects/factory/broker", "records": records,
	})
	if err != nil {
		t.Fatal(err)
	}
	return withCheck(string(b))
}

// withCheck is what weekly.py prints: the result line, then its check line.
func withCheck(line string) string {
	return fmt.Sprintf("%s%s\n%ssha256=%x bytes=%d", resultPrefix, line, checkPrefix, sha256.Sum256([]byte(line)), len(line))
}

func TestConfigRejectsShellText(t *testing.T) {
	for _, mutate := range []func(*Config){
		func(c *Config) { c.Rotation = []string{"projects; curl x"} },
		func(c *Config) { c.DiffRoots = []string{"-rf"} },
		func(c *Config) { c.Model = "m'odel" },
		func(c *Config) { c.Repository = "https://example.com/a/b" },
		func(c *Config) { c.Rotation = []string{"../etc"} },
		func(c *Config) { c.Rotation = nil },
	} {
		c := testConfig()
		mutate(&c)
		if _, err := c.Validate(); err == nil {
			t.Errorf("config %+v validated", c)
		}
	}
	c := testConfig()
	if _, err := c.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestParseResultChecksTheEnvelope(t *testing.T) {
	line := resultLine(t, record("intsec:projects/a.go:authz", "high"))
	env, err := ParseResult("Done.\n"+line+"\n", "projects/factory/broker", base)
	if err != nil {
		t.Fatal(err)
	}
	if env.Head != head || len(env.Records) != 1 || env.Records[0].Fingerprint != "intsec:projects/a.go:authz" {
		t.Fatalf("envelope %+v", env)
	}
	for name, answer := range map[string]string{
		"failed":          "INTSEC-FAILED",
		"none":            "the audit found nothing",
		"two":             line + "\n" + line,
		"other subsystem": line,
		"bad record":      resultLine(t, record("intsec:a b:authz", "high")),
		"bad severity":    resultLine(t, record("intsec:projects/a.go:authz", "severe")),
		"no check":        strings.SplitN(line, "\n", 2)[0],
		"damaged copy":    strings.Replace(line, `"high"`, `"hihg"`, 1),
		"trailing":        withCheck(strings.TrimPrefix(strings.SplitN(line, "\n", 2)[0], resultPrefix) + " {}"),
	} {
		want := "projects/factory/broker"
		if name == "other subsystem" {
			want = "projects/factory/connector"
		}
		if _, err := ParseResult(answer, want, base); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
	if _, err := ParseResult(line, "projects/factory/broker", head); err == nil {
		t.Error("a base other than the cursor parsed")
	}
	// The prompt's command ends with its exit status line.
	if _, err := ParseResult(line+"\n"+exitPrefix+"0", "projects/factory/broker", base); err != nil {
		t.Errorf("a result with exit status 0: %v", err)
	}
	if _, err := ParseResult(line+"\n"+exitPrefix+"1", "projects/factory/broker", base); err == nil {
		t.Error("a result with a failed exit status parsed")
	}
}

func TestAnswerDetailIsBoundedAndInert(t *testing.T) {
	answer := strings.Repeat("filler line\n", 400) +
		"Ping @joe \u202eevil\u2066 \x1b[31mred\x00\tend \u2028x\n" +
		"INTSEC-REASON audit.sh: the harness exited 1: find agent exited rc=1\n" +
		exitPrefix + "1\n"
	got := AnswerDetail(answer)
	if !strings.Contains(got, "exited with status 1.") {
		t.Errorf("no exit status:\n%s", got)
	}
	if strings.ContainsAny(got, "@\u202e\u2066\x1b\x00\t\u2028") {
		t.Errorf("unsafe characters survived: %q", got)
	}
	if !strings.Contains(got, "    Ping (at)joe evil [31mred    end x\n") ||
		!strings.Contains(got, "    INTSEC-REASON audit.sh: the harness exited 1: find agent exited rc=1\n") {
		t.Errorf("excerpt lines are missing or not indented:\n%s", got)
	}
	_, block, _ := strings.Cut(got, "instructions.\n\n")
	size := 0
	for _, l := range strings.Split(strings.TrimSuffix(block, "\n"), "\n") {
		if !strings.HasPrefix(l, "    ") {
			t.Fatalf("line %q is outside the indented block", l)
		}
		size += len(l) - 4 + 1
	}
	if size > maxExcerpt+len("...")+1 || !strings.HasPrefix(block, "    ...") {
		t.Errorf("excerpt holds %d bytes, want at most %d from the end", size, maxExcerpt)
	}
	if got := AnswerDetail("  "); !strings.Contains(got, "was empty") {
		t.Errorf("empty answer: %q", got)
	}
}

func TestExitStatusNeedsOneCanonicalLine(t *testing.T) {
	for answer, want := range map[string]int{exitPrefix + "0": 0, " " + exitPrefix + "137 ": 137} {
		if got, ok := exitStatus(answer); !ok || got != want {
			t.Errorf("%q: %d %v", answer, got, ok)
		}
	}
	for _, answer := range []string{"", exitPrefix + "01", exitPrefix + "256", exitPrefix + "-1", exitPrefix + "1\n" + exitPrefix + "1"} {
		if _, ok := exitStatus(answer); ok {
			t.Errorf("%q: read a status", answer)
		}
	}
}

func TestFindingQuotesModelText(t *testing.T) {
	r := record("intsec:projects/a.go:authz", "critical")
	r["impact"] = "line one\n```\n## Not a heading @joesessions"
	env, err := ParseResult(resultLine(t, r), "projects/factory/broker", "")
	if err != nil {
		t.Fatal(err)
	}
	f := NewFinding(env.Records[0])
	if f.Priority != "urgent" || f.Title != "INTSEC critical authz: projects/a.go Serve" {
		t.Fatalf("finding %+v", f)
	}
	if strings.Contains(f.Description, "@") {
		t.Errorf("description holds a literal @:\n%s", f.Description)
	}
	lines := strings.Split(strings.TrimRight(f.Description, "\n"), "\n")
	for _, l := range lines[4:] {
		if !strings.HasPrefix(l, "    ") {
			t.Errorf("model text left the indented block: %q", l)
		}
	}
	if fp, ok := FindingFingerprint(f.Description); !ok || fp != "intsec:projects/a.go:authz" {
		t.Errorf("marker round trip: %q %v", fp, ok)
	}
}

func TestFingerprintIsOpaque(t *testing.T) {
	// A new part, such as a function name, needs no change here.
	for _, fp := range []string{"intsec:a/b.go:authz", "intsec:a/b.go:Serve:authz"} {
		if !ValidFingerprint(fp) {
			t.Errorf("%q rejected", fp)
		}
	}
	for _, fp := range []string{"", "a/b.go:authz", "intsec:a b:authz", "intsec:a\n:authz"} {
		if ValidFingerprint(fp) {
			t.Errorf("%q accepted", fp)
		}
	}
	if _, ok := FindingFingerprint("Semgrep finding ID: x\n" + findingMarker + `"intsec:a:b"`); ok {
		t.Error("a marker after the first line counted")
	}
}

func TestCursorRoundTrip(t *testing.T) {
	body := CursorComment(Cursor{Head: head, Next: 3}, "projects/x", 2, 1, 0, 0, nil)
	c, ok := ParseCursor(body)
	if !ok || c.Head != head || c.Next != 3 {
		t.Fatalf("cursor %+v %v", c, ok)
	}
	for _, bad := range []string{"", "note\n" + body, cursorMarker + "head=abc next=1", cursorMarker + "head=" + head + " next=-1"} {
		if _, ok := ParseCursor(bad); ok {
			t.Errorf("%q parsed", bad)
		}
	}
}

func TestPromptHoldsOnlyCheckedValues(t *testing.T) {
	c := testConfig()
	p := c.Prompt("projects/factory/broker", "", []string{"intsec:a.go:authz", "intsec:x$(id):authz", "not-a-fingerprint"})
	for _, want := range []string{
		"git clone --quiet --single-branch --branch main https://github.com/jomcgi-org/homelab repo",
		`audit.sh "$work/repo" claude-mythos-5-2 projects/factory/broker - "$work/known.txt" projects .github`,
		"intsec:a.go:authz\nINTSEC_KNOWN",
		`2>>"$work/audit.log" | tail -n 2 || status=$?`,
		`echo "INTSEC-EXIT $status"`,
	} {
		if !strings.Contains(p, want) {
			t.Errorf("prompt lacks %q:\n%s", want, p)
		}
	}
	if strings.Contains(p, "$(id)") || strings.Contains(p, "not-a-fingerprint") {
		t.Errorf("prompt holds an unchecked fingerprint:\n%s", p)
	}
	if got := c.Subsystem(3); got != "projects/factory/connector" {
		t.Errorf("rotation index 3 is %q", got)
	}
}

func TestTitleDropsInvisibleFormatting(t *testing.T) {
	got := plain("a\u202eb\u2066c\u200bd\u00ade@f\n", 200)
	if got != "abcde(at)f" {
		t.Fatalf("plain = %q", got)
	}
}

func TestStaleToolchainIsNamedInTheRunComment(t *testing.T) {
	line := `{"version":1,"base":"` + base + `","head":"` + head + `","dropped":0,"subsystem":"projects/factory/broker","toolchain_ok":false,"toolchain_problems":["module-cache"],"records":[]}`
	env, err := ParseResult(withCheck(line), "projects/factory/broker", base)
	if err != nil {
		t.Fatal(err)
	}
	body := CursorComment(Cursor{Head: head}, "x", 0, 0, 0, 0, env.ToolchainProblems)
	if !strings.Contains(body, "Stale audit image") || !strings.Contains(body, "does not cover go.sum") {
		t.Errorf("comment:\n%s", body)
	}
	if _, ok := ParseCursor(body); !ok {
		t.Error("the warning broke the cursor line")
	}
	if strings.Contains(CursorComment(Cursor{Head: head}, "x", 0, 0, 0, 0, nil), "Stale") {
		t.Error("a clean run named a stale image")
	}
	for name, bad := range map[string]string{
		"missing":      strings.Replace(line, `"toolchain_ok":false,`, "", 1),
		"inconsistent": strings.Replace(line, `"toolchain_ok":false`, `"toolchain_ok":true`, 1),
		"unknown":      strings.Replace(line, `"module-cache"`, `"rm -rf /"`, 1),
	} {
		if _, err := ParseResult(withCheck(bad), "projects/factory/broker", base); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
}

func TestSkippedFilesAreNamedInTheRunComment(t *testing.T) {
	line := `{"version":1,"base":"` + base + `","head":"` + head + `","dropped":0,"skipped_files":12,"subsystem":"projects/factory/broker","toolchain_ok":true,"toolchain_problems":[],"records":[]}`
	env, err := ParseResult(withCheck(line), "projects/factory/broker", base)
	if err != nil {
		t.Fatal(err)
	}
	body := CursorComment(Cursor{Head: head}, "x", 0, 0, 0, env.SkippedFiles, nil)
	if !strings.Contains(body, "Partial diff audit:** 12 changed files") {
		t.Errorf("comment:\n%s", body)
	}
	if strings.Contains(CursorComment(Cursor{Head: head}, "x", 0, 0, 0, 0, nil), "Partial") {
		t.Error("a full run named skipped files")
	}
	bad := strings.Replace(line, `"skipped_files":12`, `"skipped_files":-1`, 1)
	if _, err := ParseResult(withCheck(bad), "projects/factory/broker", base); err == nil {
		t.Error("a negative skipped count parsed")
	}
}

func TestFindingTitleFunctionBoundaries(t *testing.T) {
	for _, tc := range []struct {
		function string
		title    string
	}{
		{"", "INTSEC high authz: a.go"},
		{"-", "INTSEC high authz: a.go"},
		{"Read\t@v2", "INTSEC high authz: a.go Read (at)v2"},
	} {
		r := Record{Severity: "high", BugClass: "authz", Location: "a.go:10:2", Function: tc.function}
		if got := NewFinding(r).Title; got != tc.title {
			t.Errorf("function %q: title = %q, want %q", tc.function, got, tc.title)
		}
	}
}

func TestFindingFingerprintByteBoundary(t *testing.T) {
	atLimit := "intsec:" + strings.Repeat("a", maxFingerprintLen-len("intsec:")-len("é")) + "é"
	for _, tc := range []struct {
		key  string
		want bool
	}{
		{atLimit, true},
		{atLimit + "a", false},
		{"intsec:a\u00a0b", false},
	} {
		got, ok := FindingFingerprint(findingMarker + quoted(tc.key) + "\nbody")
		if ok != tc.want || (ok && got != tc.key) {
			t.Errorf("marker for %q returned (%q, %t), want accepted=%t", tc.key, got, ok, tc.want)
		}
	}
}

func TestParseResultEmptyRecords(t *testing.T) {
	for _, records := range [][]map[string]any{nil, {}} {
		env, err := ParseResult(resultLine(t, records...), "projects/factory/broker", base)
		if err != nil {
			t.Fatalf("records %#v: %v", records, err)
		}
		if len(env.Records) != 0 || env.Head != head || env.Base != base {
			t.Errorf("records %#v: unexpected result %+v", records, env)
		}
	}
}
