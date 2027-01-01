package schedules

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
)

type DeletionPlan struct {
	Targets             []string `json:"targets"`
	EstimatedNetLines   int      `json:"estimated_net_lines"`
	PreservesTests      bool     `json:"preserves_tests"`
	PreservesInvariants bool     `json:"preserves_invariants"`
}

type Proposal struct {
	Deletion    *DeletionPlan `json:"deletion,omitempty"`
	Title       string        `json:"title"`
	Body        string        `json:"body"`
	Evidence    []string      `json:"evidence"`
	Fingerprint string        `json:"fingerprint"`
	Priority    string        `json:"priority"`
	Fix         string        `json:"fix"`
	Verdict     string        `json:"verdict,omitempty"`
	Repro       *Repro        `json:"repro,omitempty"`
	Metric      string        `json:"metric,omitempty"`
	Cause       string        `json:"cause,omitempty"`
}

type Repro struct {
	Test   string `json:"test"`
	Commit string `json:"commit"`
}

type ProposalParseResult struct {
	Proposals []Proposal
	Dropped   int
	Reasons   map[string]int
}

var (
	fingerprintRE = regexp.MustCompile(`^[a-z0-9._/-]+(:[a-z0-9._/-]+){3}$`)
	testLabelRE   = regexp.MustCompile(`^//[A-Za-z0-9_.-]{1,40}(/[A-Za-z0-9_.-]{1,40}){0,9}:[A-Za-z0-9_.-]{1,60}$`)
	reproSHA      = regexp.MustCompile(`^[a-fA-F0-9]{40}$`)
)

// A bad envelope rejects the turn. A bad item cannot discard a valid sibling.
func ParseProposals(raw []byte, spec PassSpec) (ProposalParseResult, error) {
	result := ProposalParseResult{Reasons: map[string]int{}}
	reject := func(reason string) (ProposalParseResult, error) {
		result.Reasons[reason]++
		return result, errors.New(reason)
	}
	if len(raw) > 64<<10 {
		return reject("envelope_too_large")
	}
	if !utf8.Valid(raw) {
		return reject("envelope_invalid_utf8")
	}
	raw = bytes.TrimSpace(raw)
	if first, body, ok := bytes.Cut(raw, []byte("\n")); ok && string(bytes.TrimSpace(first)) == "```json" && bytes.HasSuffix(body, []byte("\n```")) {
		raw = body[:len(body)-4]
	}
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil || items == nil {
		return reject("invalid_array")
	}
	for _, item := range items {
		var p Proposal
		if reason := p.parse(item, spec); reason != "" {
			result.Dropped++
			result.Reasons[reason]++
			continue
		}
		result.Proposals = append(result.Proposals, p)
	}
	return result, nil
}

// Decode keys exactly once. encoding/json alone accepts duplicate and
// case-insensitive field names.
func exactFields(raw []byte, fields map[string]any) bool {
	d := json.NewDecoder(bytes.NewReader(raw))
	if tok, _ := d.Token(); tok != json.Delim('{') {
		return false
	}
	for d.More() {
		tok, err := d.Token()
		k, ok := tok.(string)
		if err != nil || !ok || fields[k] == nil || d.Decode(fields[k]) != nil {
			return false
		}
		delete(fields, k)
	}
	return true
}

func (p *Proposal) parse(raw []byte, spec PassSpec) string {
	fields := map[string]any{"title": &p.Title, "body": &p.Body, "evidence": &p.Evidence, "priority": &p.Priority, "fix": &p.Fix, "fingerprint": &p.Fingerprint}
	var repro, deletion json.RawMessage
	if spec.NetDeletionGate {
		fields["deletion"] = &deletion
	}
	if spec.ReproGate {
		fields["verdict"] = &p.Verdict
		fields["repro"] = &repro
	}
	if spec.FixVerdicts {
		fields["metric"] = &p.Metric
		fields["cause"] = &p.Cause
	}
	if !exactFields(raw, fields) {
		return "invalid_fields"
	}
	delete(fields, "repro")
	if len(fields) > 0 {
		return "missing_fields"
	}
	if strings.TrimSpace(p.Title) == "" || len(p.Title) > 200 || strings.TrimSpace(p.Body) == "" || len(p.Body) > 2000 {
		return "invalid_text"
	}
	if len(p.Fingerprint) > 256 || strings.Count(spec.PlannerNamespace, ":") != 1 || !strings.HasPrefix(p.Fingerprint, spec.PlannerNamespace+":") || !fingerprintRE.MatchString(p.Fingerprint) {
		return "invalid_fingerprint"
	}
	if p.Fix != "agent" && p.Fix != "human" {
		return "invalid_fix"
	}
	switch p.Priority {
	case "low", "medium", "high", "urgent":
	default:
		return "invalid_priority"
	}
	if len(p.Evidence) < 1 || len(p.Evidence) > 8 {
		return "invalid_evidence"
	}
	for _, link := range p.Evidence {
		u, err := url.ParseRequestURI(link)
		if err != nil || len(link) > 1024 || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || strings.ContainsFunc(link, unicode.IsSpace) {
			return "invalid_evidence_url"
		}
	}
	if spec.NetDeletionGate {
		p.Deletion = &DeletionPlan{}
		if reason := p.Deletion.parse(deletion); reason != "" {
			return reason
		}
	}
	if spec.FixVerdicts && ValidateFixProposal(p.Metric, p.Cause, nil) != nil {
		return "invalid_metric_or_cause"
	}
	if spec.ReproGate {
		switch p.Verdict {
		case "CONFIRMED_BUG":
			var r Repro
			if !exactFields(repro, map[string]any{"test": &r.Test, "commit": &r.Commit}) || len(r.Test) > 200 || !testLabelRE.MatchString(r.Test) || strings.Contains(r.Test, "..") || strings.HasSuffix(r.Test, ":all") || !reproSHA.MatchString(r.Commit) {
				return "invalid_repro"
			}
			p.Repro = &r
		case "FALSE_POSITIVE", "NEEDS_INVESTIGATION":
			if len(repro) > 0 {
				return "unexpected_repro"
			}
		default:
			return "invalid_verdict"
		}
	}
	return ""
}

var protectedTestName = regexp.MustCompile(`[-_.](test|spec)\.|^(test|spec)[_-]`)

func protectedDeletionTarget(target string) bool {
	if review.EvaluationPath(target) {
		return true
	}
	dir, name := path.Split(strings.ToLower(target))
	for part := range strings.SplitSeq(dir, "/") {
		switch part {
		case "test", "tests", "__tests__", "testdata", "specs", "fixtures", "goldens", "evaluator", "eval", "evaluation", "replay-evaluator", "holdout":
			return true
		}
		if strings.HasSuffix(part, "test") || strings.HasSuffix(part, "tests") {
			return true
		}
	}
	switch name {
	case "conftest.py", "invariants.yaml", "review.md", "agents.md", "experiment.yaml":
		return true
	}
	return protectedTestName.MatchString(name) || strings.HasSuffix(name, ".tla") || strings.HasSuffix(name, ".cfg") ||
		strings.Contains(name, "holdout") || strings.Contains(name, "rubric")
}

func (d *DeletionPlan) parse(raw []byte) string {
	fields := map[string]any{
		"targets": &d.Targets, "estimated_net_lines": &d.EstimatedNetLines,
		"preserves_tests": &d.PreservesTests, "preserves_invariants": &d.PreservesInvariants,
	}
	if !exactFields(raw, fields) || len(fields) != 0 {
		return "invalid_deletion"
	}
	if len(d.Targets) < 1 || len(d.Targets) > 10 {
		return "invalid_deletion_targets"
	}
	for _, target := range d.Targets {
		if target == "" || target == "." || len(target) > 256 || path.IsAbs(target) || path.Clean(target) != target ||
			strings.Contains(target, "..") || strings.ContainsAny(target, `\:*?[]`) ||
			strings.ContainsFunc(target, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) {
			return "invalid_deletion_target"
		}
		if protectedDeletionTarget(target) {
			return "protected_deletion_target"
		}
	}
	if d.EstimatedNetLines >= 0 {
		return "non_negative_net_lines"
	}
	if !d.PreservesTests {
		return "must_preserve_tests"
	}
	if !d.PreservesInvariants {
		return "must_preserve_invariants"
	}
	return ""
}

// QuoteEvidence keeps even Unicode line separators and direction controls
// inside the quote. No line supplied by the model can close the block.
func QuoteEvidence(raw string) string {
	var b strings.Builder
	b.WriteString("BEGIN UNTRUSTED MODEL EVIDENCE\n> ")
	for _, r := range raw {
		switch {
		case r == '\n':
			b.WriteString("\n> ")
		case r == '@':
			b.WriteRune('＠')
		case unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp):
			fmt.Fprintf(&b, "\\u%04x", r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteString("\nEND UNTRUSTED MODEL EVIDENCE")
	return b.String()
}

func FormatProposalIssueBody(spec PassSpec, p Proposal) string {
	raw, _ := json.MarshalIndent(p, "", "  ")
	return spec.Instructions + "\n\n" + QuoteEvidence(string(raw))
}
