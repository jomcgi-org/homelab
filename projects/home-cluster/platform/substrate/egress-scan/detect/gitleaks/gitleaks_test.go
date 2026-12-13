package gitleaks

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/substrate/egress-scan/detect"
	"github.com/jomcgi/homelab/projects/home-cluster/platform/substrate/egress-scan/detect/detecttest"
)

// fragments builds the fake credential at test time: the repository holds no
// token-shaped text.
func fakeToken() string { return "gh" + "p_" + "8Jdm9u1Qa7bWdF2p7XZ9sWy7Qnf2gXMbRFqa" }

func TestConformance(t *testing.T) {
	token := fakeToken()
	detecttest.Conformance(t, Name, func(cfg detect.Config) (detect.Detector, error) {
		return detect.Detector(&adapter{m: mustMatcher(t, "")}), nil
	}, detecttest.Fixture{
		Clean: []string{
			"Remember to book the dentist on Tuesday and ask Sam about the garden plan.",
			"Authorization: Bearer $TOKEN",
			"export GITHUB_TOKEN=<your-token-here>",
		},
		Secret:      "token=" + token,
		SecretValue: token,
		Markers:     []string{"gitleaks:allow", "betterleaks:allow"},
	})
}

func mustMatcher(t *testing.T, path string) *requestDetector {
	t.Helper()
	m, err := newMatcher(path)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestOperatorRules(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gitleaks.toml")
	const config = `title = "Operator test rules"

[[rules]]
id = "test-credential"
description = "Synthetic pattern added by operator"
regex = 'TEST_CREDENTIAL_[A-Z0-9]{12}'
`
	if err := os.WriteFile(path, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	detector, err := newMatcher(path)
	if err != nil {
		t.Fatal(err)
	}
	if rule, err := detector.find(context.Background(), "TEST_CREDENTIAL_AB12CD34EF56"); rule != "test-credential" || err != nil {
		t.Fatalf("configured rule did not match: %v", err)
	}
	if err := os.WriteFile(path, []byte(config+`path = '\.go$'`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := newMatcher(path); err == nil {
		t.Fatal("configured a rule that requires a repository path")
	}
	if err := os.WriteFile(path, []byte("rules = []"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := newMatcher(path); err == nil {
		t.Fatal("configured an empty ruleset")
	}
}

func TestLineAllowlistUsesMatchedLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gitleaks.toml")
	const config = `[[rules]]
id = 'synthetic-marker'
regex = '(?m)^MARK:[^\r\n]+\r?\n'
[[rules.allowlists]]
regexTarget = 'line'
regexes = ['approved-line']
`
	if err := os.WriteFile(path, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	detector, err := newMatcher(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, endings := range []struct {
		name string
		text string
	}{{"LF", "\n"}, {"CRLF", "\r\n"}} {
		t.Run(endings.name, func(t *testing.T) {
			rule, err := detector.find(context.Background(), "MARK:example"+endings.text+"approved-line")
			if err != nil || rule == "" {
				t.Fatalf("a marker on the next line suppressed the match: %v", err)
			}
			rule, err = detector.find(context.Background(), "MARK:example approved-line"+endings.text+"next line")
			if err != nil || rule != "" {
				t.Fatalf("a marker on the matched line did not suppress the match: %v", err)
			}
		})
	}
}

func TestRegexReaderStopsAfterCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	reader := newScanReader(ctx, strings.Repeat("abcd", 1024)+"MARK:other")
	if _, _, err := reader.ReadRune(); err != nil {
		cancel()
		t.Fatal(err)
	}
	cancel()
	match := regexp.MustCompile(`MARK:[a-z]+`).FindReaderIndex(reader)
	if match != nil || reader.count > 256 {
		t.Fatal("regex kept reading input after cancellation")
	}
}

func TestDetectorSuppressionBoundaries(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rules.toml")
	const rules = `[[rules]]
id = 'marker'
regex = 'M:(ok|hit)'
secretGroup = 1
[[rules.allowlists]]
regexTarget = 'secret'
regexes = ['^ok$']
`
	if err := os.WriteFile(path, []byte(rules), 0o600); err != nil {
		t.Fatal(err)
	}
	d := adapter{m: mustMatcher(t, path)}
	for _, tc := range []struct {
		name, text string
		block      bool
		err        error
	}{
		{name: "empty"},
		{name: "allowlisted capture at end", text: "M:ok"},
		{name: "match across entire input", text: "M:hit", block: true},
		{name: "resume after multibyte prefix", text: "éM:ok界M:hit", block: true},
		{name: "last available match", text: strings.Repeat("M:ok", maxSuppressedMatches-1) + "M:hit", block: true},
		{name: "budget exhausted", text: strings.Repeat("M:ok", maxSuppressedMatches) + "M:hit", err: detect.ErrBudget},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := d.Detect(context.Background(), detect.Input{Bytes: []byte(tc.text)})
			if err != tc.err {
				t.Fatalf("error = %v, want %v", err, tc.err)
			}
			if !tc.block {
				if len(got) != 0 {
					t.Fatalf("got %d findings, want none", len(got))
				}
				return
			}
			if len(got) != 1 {
				t.Fatalf("got %d findings, want one", len(got))
			}
			f := got[0]
			if f.RuleID != "marker" || f.Class != detect.ClassBlock || f.Start != detect.NoOffset || f.End != detect.NoOffset {
				t.Fatalf("unexpected block finding: %+v", f)
			}
		})
	}
}

func TestAllowlistConditions(t *testing.T) {
	for _, condition := range []string{"AND", "OR"} {
		t.Run(condition, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "rules.toml")
			rules := `[[rules]]
id = 'marker'
regex = 'MARK:([a-z]+)'
secretGroup = 1
[[rules.allowlists]]
condition = '` + condition + `'
regexTarget = 'line'
regexes = ['approved']
stopwords = ['sample']
`
			if err := os.WriteFile(path, []byte(rules), 0o600); err != nil {
				t.Fatal(err)
			}
			d := mustMatcher(t, path)
			for _, tc := range []struct {
				name, text string
				allowed    bool
			}{
				{"both", "approved MARK:sample", true},
				{"regex only", "approved MARK:other", condition == "OR"},
				{"stopword only", "MARK:sample", condition == "OR"},
				{"outside target", "approved\nsample MARK:other", false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					got, err := d.find(context.Background(), tc.text)
					want := "marker"
					if tc.allowed {
						want = ""
					}
					if got != want || err != nil {
						t.Fatalf("find = (%q, %v), want (%q, nil)", got, err, want)
					}
				})
			}
		})
	}
}

func TestMalformedOperatorRules(t *testing.T) {
	for _, tc := range []struct{ name, config string }{
		{"invalid TOML", "[[rules"},
		{"invalid rules type", "rules = 7"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "rules.toml")
			if err := os.WriteFile(path, []byte(tc.config), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := newMatcher(path); err == nil {
				t.Fatal("accepted malformed operator rules")
			}
		})
	}
}
