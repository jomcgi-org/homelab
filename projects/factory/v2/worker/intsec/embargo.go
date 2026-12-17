// invariant: HOME-392-1
package intsec

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	VerdictReal          = "real"
	VerdictFalsePositive = "false_positive"
	VerdictSecret        = "secret"

	OutcomeFiled           = "filed"
	OutcomeRotate          = "rotate"
	OutcomeIgnored         = "ignored"
	OutcomeDismissed       = "dismissed"
	OutcomeNeedsDismissal  = "needs-dismissal"
	RecordMarkerPrefix     = "INTSEC triage v1 "
	IntentMarkerPrefix     = "INTSEC triage intent v1 "
	ResultLinePrefix       = "INTSEC-TRIAGE "
	FailedAnswerSentinel   = "INTSEC-TRIAGE-FAILED"
	MaxNoteBytes           = 1000
	MinNeutralTitleRunes   = 8
	MaxNeutralTitleRunes   = 70
	MaxDependabotNoteRunes = 277
)

var (
	findingMarkerRE = regexp.MustCompile(`^Semgrep finding ID: ((sast|sca)/([0-9]+)|(secrets)/([A-Za-z0-9._~%-]+)|(dependabot)/(GHSA(?:-[23456789cfghjmpqrvwx]{4}){3}))\n`)
	neutralTitleRE  = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9 /_-]*$`)
	wordSplitRE     = regexp.MustCompile(`[^a-z0-9]+`)
	intsecKeyRE     = regexp.MustCompile(`\bINTSEC-[0-9]+\b`)
	ghsaCVEPattern  = regexp.MustCompile(`(?i)\b(GHSA-[a-z0-9]{4}-[a-z0-9]{4}-[a-z0-9]{4}|CVE-[0-9]{4}-[0-9]{4,}|CWE-[0-9]+)\b`)
	secretTokenRE   = regexp.MustCompile(`(ghp_[A-Za-z0-9]{20,}|ghs_[A-Za-z0-9]{20,}|sk-[A-Za-z0-9_-]{20,}|AKIA[0-9A-Z]{16}|-----BEGIN [A-Z ]+PRIVATE KEY-----)`)
	syncRouteRE     = regexp.MustCompile(`^(/api)?(/projects/[A-Z][A-Z0-9]{0,15}/(semgrep-findings|factory-semgrep)|/issues/[0-9]+/factory-semgrep)$`)

	allowedTitlePathRoots = []string{"projects/", "bazel/", "tools/", "docs/"}

	bannedNeutralWords = map[string]bool{
		"ghsa": true, "cve": true, "cwe": true, "xss": true, "ssrf": true, "csrf": true,
		"rce": true, "sqli": true, "semgrep": true, "dependabot": true, "secret": true,
		"secrets": true, "credential": true, "credentials": true, "password": true,
		"line": true, "lines": true, "intsec": true,
	}

	bannedNeutralStems = []string{
		"vulnerab", "exploit", "inject", "travers", "attack", "bypass", "payload",
		"malicious", "unsafe", "insecure", "leak", "sanitiz", "escap", "parameteriz",
		"deserializ", "sql",
	}

	allowedVerdictsByProduct = map[string][]string{
		"sast":       {VerdictReal, VerdictFalsePositive, VerdictSecret},
		"sca":        {VerdictReal, VerdictFalsePositive},
		"secrets":    {VerdictSecret, VerdictFalsePositive},
		"dependabot": {VerdictReal, VerdictFalsePositive},
	}

	allowedFalsePositiveReasons = map[string][]string{
		"sast":       {"false_positive", "acceptable_risk"},
		"sca":        {"false_positive", "acceptable_risk"},
		"secrets":    {"false_positive", "acceptable_risk"},
		"dependabot": {"false_positive", "acceptable_risk", "not_used"},
	}

	dependabotReasonMap = map[string]string{
		"false_positive":  "inaccurate",
		"acceptable_risk": "tolerable_risk",
		"not_used":        "not_used",
	}
)

// EnforceSemgrepSyncRoute enforces HOME-392-1: the INTSEC sync key may create
// findings ONLY via the dedicated Semgrep finding route, never generic /issues.
func EnforceSemgrepSyncRoute(route string) error {
	clean := strings.TrimSpace(route)
	if !syncRouteRE.MatchString(clean) {
		return fmt.Errorf("HOME-392-1 violation: intsec-sync route %q refused; only dedicated /projects/<PROJECT>/semgrep-findings route is permitted", route)
	}
	return nil
}

// CheckPublicChannelEmbargo enforces security-label and INTSEC withholding:
// refuses publishing any item labeled "security", originating from project
// INTSEC or atespace factory-intsec, or containing raw finding/exploit markers
// into public channels, storyboard narratives, or non-intsec artifacts.
func CheckPublicChannelEmbargo(sourceProject, sourceAtespace string, labels []string, text string) error {
	if strings.EqualFold(strings.TrimSpace(sourceProject), "INTSEC") {
		return errors.New("embargo violation: INTSEC project content is withheld from public channels")
	}
	if strings.EqualFold(strings.TrimSpace(sourceAtespace), Atespace) {
		return errors.New("embargo violation: factory-intsec content is withheld from public channels")
	}
	for _, lbl := range labels {
		if strings.EqualFold(strings.TrimSpace(lbl), SecurityLabel) {
			return errors.New("embargo violation: security-labeled issue is withheld from public channels and storyboard")
		}
	}
	if strings.Contains(text, "Semgrep finding ID:") || intsecKeyRE.MatchString(text) || secretTokenRE.MatchString(text) {
		return errors.New("embargo violation: raw INTSEC finding marker or secret material detected in public payload")
	}
	return nil
}

// Finding is one parsed INTSEC issue owned by semgrep-sync.
type Finding struct {
	IssueID        int64
	Identifier     string
	Key            string
	Product        string
	SemgrepID      int64
	GHSA           string
	Alerts         []int64
	Data           json.RawMessage
	SensitiveNames []string
}

// ParseFinding extracts the sync finding marker, structured finding JSON, and
// sensitive rule/file/package names from an INTSEC issue description.
func ParseFinding(issueID int64, identifier, description string) (Finding, bool) {
	m := findingMarkerRE.FindStringSubmatch(description)
	if m == nil {
		return Finding{}, false
	}
	f := Finding{
		IssueID:    issueID,
		Identifier: identifier,
		Key:        m[1],
		Data:       json.RawMessage("null"),
	}
	switch {
	case m[2] != "":
		f.Product = m[2]
		id, err := strconv.ParseInt(m[3], 10, 64)
		if err != nil || id <= 0 {
			return Finding{}, false
		}
		f.SemgrepID = id
	case m[4] != "":
		f.Product = m[4]
		if id, err := strconv.ParseInt(m[5], 10, 64); err == nil && id > 0 {
			f.SemgrepID = id
		}
	default:
		f.Product = m[6]
		f.GHSA = m[7]
	}

	for _, line := range strings.Split(description, "\n") {
		raw, ok := strings.CutPrefix(line, "    ")
		if !ok {
			continue
		}
		var v any
		if json.Unmarshal([]byte(raw), &v) == nil {
			b, _ := json.Marshal(v)
			f.Data = b
			f.SensitiveNames = extractSensitiveNames(v)
			if f.Product == "dependabot" {
				f.Alerts = extractAlertNumbers(raw)
			}
		}
		break
	}
	return f, true
}

func extractAlertNumbers(raw string) []int64 {
	var rows []struct {
		Alert int64 `json:"alert"`
	}
	if json.Unmarshal([]byte(raw), &rows) != nil {
		return nil
	}
	var out []int64
	for _, r := range rows {
		if r.Alert <= 0 {
			return nil
		}
		if !slices.Contains(out, r.Alert) {
			out = append(out, r.Alert)
		}
	}
	return out
}

func extractSensitiveNames(v any) []string {
	var out []string
	add := func(s string) {
		s = strings.ToLower(strings.TrimSpace(s))
		if len(s) >= 3 && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	var walk func(any)
	walk = func(node any) {
		switch t := node.(type) {
		case []any:
			for _, elem := range t {
				walk(elem)
			}
		case map[string]any:
			for k, val := range t {
				s, ok := val.(string)
				if !ok {
					continue
				}
				switch k {
				case "rule":
					add(s)
					last := s[strings.LastIndex(s, ".")+1:]
					add(last)
					for _, w := range strings.FieldsFunc(last, func(r rune) bool { return r == '-' || r == '_' }) {
						if len(w) >= 4 {
							add(w)
						}
					}
				case "location", "manifest", "file":
					file, _, _ := strings.Cut(s, ":")
					add(file)
					add(path.Base(file))
				case "package":
					add(s)
				}
			}
		}
	}
	walk(v)
	return out
}

// ValidateNeutralTitle enforces neutral HOME ticket title rules: short
// hardening description with zero rule/file/package names, bug classes,
// advisories, scanner names, or dots/version strings.
func ValidateNeutralTitle(title string, f Finding) error {
	n := utf8.RuneCountInString(title)
	switch {
	case n < MinNeutralTitleRunes || n > MaxNeutralTitleRunes:
		return fmt.Errorf("neutral title length %d outside [%d, %d]", n, MinNeutralTitleRunes, MaxNeutralTitleRunes)
	case !neutralTitleRE.MatchString(title) || strings.Contains(title, "  "):
		return errors.New("neutral title contains disallowed characters or double spaces")
	}
	lower := strings.ToLower(title)
	for _, w := range strings.Fields(lower) {
		if strings.Contains(w, "/") && !slices.ContainsFunc(allowedTitlePathRoots, func(root string) bool {
			return strings.HasPrefix(w, root)
		}) {
			return errors.New("neutral title contains a path outside repository roots")
		}
	}
	for _, w := range wordSplitRE.Split(lower, -1) {
		if bannedNeutralWords[w] {
			return fmt.Errorf("neutral title names banned word %q", w)
		}
	}
	for _, stem := range bannedNeutralStems {
		if strings.Contains(lower, stem) {
			return fmt.Errorf("neutral title contains banned stem %q", stem)
		}
	}
	for _, sensitive := range f.SensitiveNames {
		if strings.Contains(lower, sensitive) {
			return fmt.Errorf("neutral title leaks finding identifier %q", sensitive)
		}
	}
	return nil
}

// ValidateNeutralHomeTicket verifies BOTH the title and body of a HOME ticket
// created from INTSEC triage so raw vulnerability payloads, exploit paths,
// advisories, INTSEC issue references, and secret material never leak.
func ValidateNeutralHomeTicket(title, body string, f Finding) error {
	if err := ValidateNeutralTitle(title, f); err != nil {
		return err
	}
	if strings.TrimSpace(body) == "" {
		return errors.New("neutral HOME ticket body is empty")
	}
	if strings.Contains(body, "Semgrep finding ID:") {
		return errors.New("neutral HOME ticket body leaks Semgrep finding marker")
	}
	if intsecKeyRE.MatchString(body) {
		return errors.New("neutral HOME ticket body leaks INTSEC issue key")
	}
	if ghsaCVEPattern.MatchString(body) {
		return errors.New("neutral HOME ticket body leaks advisory identifier (GHSA/CVE/CWE)")
	}
	if secretTokenRE.MatchString(body) {
		return errors.New("neutral HOME ticket body leaks credential material")
	}
	lowerBody := strings.ToLower(body)
	for _, stem := range []string{"exploit", "payload", "proof of concept", "poc:"} {
		if strings.Contains(lowerBody, stem) {
			return fmt.Errorf("neutral HOME ticket body leaks prohibited term %q", stem)
		}
	}
	if len(f.Data) > 0 && string(f.Data) != "null" && strings.Contains(body, string(f.Data)) {
		return errors.New("neutral HOME ticket body leaks raw finding JSON")
	}
	return nil
}

// NeutralHomeTicket is the sanitized HOME issue payload filed by intsec-apply.
type NeutralHomeTicket struct {
	Project  string
	Title    string
	Body     string
	Labels   []string
	Assignee string
	Ref      string
}

// BuildNeutralHomeTicket constructs and validates a strictly neutral HOME fix
// or rotation ticket carrying the `security` withholding label and an opaque
// idempotency reference only.
func BuildNeutralHomeTicket(homeProject string, f Finding, verdict TriageVerdict, ref, assignee string) (NeutralHomeTicket, error) {
	title := strings.TrimSpace(verdict.Title)
	var body string
	var assign string
	switch verdict.Verdict {
	case VerdictReal:
		body = fmt.Sprintf("Harden the affected component per the private INTSEC triage record.\n\nReference: `%s`\n", ref)
	case VerdictSecret:
		title = "Rotate exposed homelab credential"
		assign = strings.TrimSpace(assignee)
		body = fmt.Sprintf("Rotate the credential identified in the private INTSEC triage record and confirm revocation.\n\nReference: `%s`\n", ref)
	default:
		return NeutralHomeTicket{}, fmt.Errorf("cannot build HOME ticket for verdict %q", verdict.Verdict)
	}

	if verdict.Verdict == VerdictReal {
		if err := ValidateNeutralHomeTicket(title, body, f); err != nil {
			return NeutralHomeTicket{}, err
		}
	} else {
		// For rotation tasks, body still must pass raw-leak checks (title is fixed static text).
		if strings.Contains(body, "Semgrep finding ID:") || intsecKeyRE.MatchString(body) || secretTokenRE.MatchString(body) {
			return NeutralHomeTicket{}, errors.New("rotation ticket body failed embargo check")
		}
	}

	return NeutralHomeTicket{
		Project:  homeProject,
		Title:    title,
		Body:     body,
		Labels:   []string{SecurityLabel},
		Assignee: assign,
		Ref:      ref,
	}, nil
}

// TriageVerdict is one structured model verdict for an INTSEC finding.
type TriageVerdict struct {
	Issue   int64  `json:"issue"`
	Verdict string `json:"verdict"`
	Title   string `json:"title,omitempty"`
	Reason  string `json:"reason,omitempty"`
	Note    string `json:"note"`
}

// Validate checks verdict allowlists, note bounds, reason allowlists, and
// neutral title compliance for real findings.
func (v TriageVerdict) Validate(f Finding) error {
	if !slices.Contains(allowedVerdictsByProduct[f.Product], v.Verdict) {
		return fmt.Errorf("verdict %q not allowed for product %q", v.Verdict, f.Product)
	}
	note := strings.TrimSpace(v.Note)
	if note == "" || len(note) > MaxNoteBytes || !utf8.ValidString(note) {
		return errors.New("verdict note must be non-empty UTF-8 <= 1000 bytes")
	}
	if v.Verdict == VerdictFalsePositive {
		if !slices.Contains(allowedFalsePositiveReasons[f.Product], v.Reason) {
			return fmt.Errorf("false_positive reason %q not allowed for product %q", v.Reason, f.Product)
		}
	} else if v.Reason != "" {
		return errors.New("reason is only permitted for false_positive verdicts")
	}
	if v.Verdict == VerdictReal {
		return ValidateNeutralTitle(v.Title, f)
	}
	return nil
}

// DependabotDismissReason maps a validated false_positive reason to GitHub's API enum.
func DependabotDismissReason(reason string) (string, bool) {
	mapped, ok := dependabotReasonMap[reason]
	return mapped, ok
}
