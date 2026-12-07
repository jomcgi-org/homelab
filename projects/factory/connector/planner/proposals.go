// Package planner validates final messages before proposal admission.
package planner

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

type Proposal struct {
	MemoryIDs   map[string][]string `json:"memoryIds,omitempty"`
	Title       string
	Body        string
	Evidence    []string
	Fingerprint string
	Priority    string
	Fix         string
	// Verdict and Repro are set only for a schedule with reproGate.
	Verdict string `json:",omitempty"`
	Repro   *Repro `json:",omitempty"`
	// Metric and Cause are set only for a schedule with fixVerdicts.
	Metric string `json:",omitempty"`
	Cause  string `json:",omitempty"`
}

var (
	auditBinding = regexp.MustCompile(`^binding:[A-Z_][A-Z0-9_]{0,127}$`)
	auditID      = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	fingerprint  = regexp.MustCompile(`^[a-z0-9._/-]+(:[a-z0-9._/-]+){3}$`)
	invalid      = errors.New("invalid planner output")
)

// MaxMessageBytes bounds one planner final message. The connector keeps
// up to this many bytes of the session's answer, so a longer answer fails
// the envelope check as a whole.
const MaxMessageBytes = 64 << 10

// ActionFormat is the fixed output contract the connector sends to a
// schedule with actions. The planner session has no repository checkout, so
// the reviewed schedule prompt cannot point it at triage.md. Without this
// text the model omitted the reason field, and the connector dropped every
// action of the first four triage runs (HOME-386).
const ActionFormat = `Return only one JSON object, with no prose and no code fence: {"actions":[],"proposals":[],"cards":[]}. ` +
	`Each action has exactly four fields: {"op":"<allowed operation>","target":"<issue key, or HOME for rank>","args":{},"reason":"<one line of evidence>"}. ` +
	`The connector drops an action with a missing or extra field, or an empty reason. Args by op: ` +
	`set_priority {"priority":"low|medium|high"}; move {"position":<number>}; split {"partition":[[1,2],[3]]} (Done when item numbers, from 1); ` +
	`index {"summary":"<one line, at most 320 bytes>","size":"S|M|L"}; rank {"order":["HOME-1","HOME-2"]}; every other op {}. ` +
	`A set_priority against Joe's latest decision adds "overrides":<decision id> and its reason answers his rationale; ` +
	`a rank that moves a pin adds "overrides":[{"decision":<decision id>,"answer":"<answer to his rationale>"}]. ` +
	`At most 10 set_priority and move actions in total. The final boolean in each Index row marks human ownership. Skip human-owned targets for delegate, set_priority, move, cancel and split. For grant_round and recut, target Delivery.key only when its ops array includes the operation. Live checks still apply. ` +
	`Use proposals for factory faults and cards for findings requiring Joe. Each card is exactly {"pr":<PR number from PRs>,"findings":["<finding id>"],"recommendation":"<one line>"}. ` +
	`Each proposal is exactly {"title":"","body":"","fingerprint":"<namespace>:<a>:<b>","fix":"agent|human","priority":"low|medium|high|urgent","evidence":["https://..."]}. ` +
	`Keep the whole message under 60 KiB.`

// Parse rejects malformed envelopes and counts invalid individual proposals.
func Parse(message []byte, namespace string) ([]Proposal, int, error) {
	return parse(message, namespace, parsePlain)
}

// ParseGuidance checks the evidence summary before a proposal can be reserved.
func ParseGuidance(message []byte, namespace string) ([]Proposal, int, error) {
	items, dropped, err := Parse(message, namespace)
	items = slices.DeleteFunc(items, func(p Proposal) bool {
		if guidanceThreshold(p.Body) {
			return false
		}
		dropped++
		return true
	})
	return items, dropped, err
}

func guidanceThreshold(body string) bool {
	summary, edit, ok := strings.Cut(body, "\n")
	var counts struct {
		Calls     *uint64  `json:"calls"`
		LessonIDs []string `json:"lessonIds"`
	}
	if !ok || strings.TrimSpace(edit) == "" || json.Unmarshal([]byte(summary), &counts) != nil || counts.Calls == nil || counts.LessonIDs == nil {
		return false
	}
	seen := map[string]bool{}
	for _, id := range counts.LessonIDs {
		if strings.TrimSpace(id) != id || id == "" || seen[id] {
			return false
		}
		seen[id] = true
	}
	return *counts.Calls >= 5 || len(seen) >= 3
}

// ParseGated is Parse for a schedule with reproGate. It also drops a
// proposal with a missing or unknown verdict, a CONFIRMED_BUG without a
// valid Bazel test label and 40-hex commit, and another verdict with a
// repro.
func ParseGated(message []byte, namespace string) ([]Proposal, int, error) {
	return parse(message, namespace, parseGated)
}

// ParseMetric is Parse for a schedule with fixVerdicts. It also drops a
// proposal with a missing or unknown metric, or an empty or long cause.
func ParseMetric(message []byte, namespace string) ([]Proposal, int, error) {
	return parse(message, namespace, parseMetric)
}

type parseMode int

const (
	parsePlain parseMode = iota
	parseGated
	parseMetric
)

func parse(message []byte, namespace string, mode parseMode) ([]Proposal, int, error) {
	var items []json.RawMessage
	if len(message) > MaxMessageBytes || !utf8.Valid(message) || json.Unmarshal(message, &items) != nil || items == nil {
		return nil, 0, invalid
	}
	var accepted []Proposal
	dropped := 0
	for _, item := range items {
		p, ok := parseProposal(item, namespace, mode)
		if !ok {
			dropped++
			continue
		}
		accepted = append(accepted, p)
	}
	return accepted, dropped, nil
}

func parseItem(raw []byte, namespace string) (Proposal, bool) {
	return parseProposal(raw, namespace, parsePlain)
}

// AuditProposals consumes the connector's authenticated archive snapshot.
func AuditProposals(raw []byte, namespace, run string) ([]Proposal, int, error) {
	var bindings map[string][]string
	if err := json.Unmarshal(raw, &bindings); err != nil {
		return nil, 0, err
	}
	qualifying := map[string][]string{}
	seen := map[string]bool{}
	for binding, ids := range bindings {
		if binding != "none" && !auditBinding.MatchString(binding) {
			return nil, 0, invalid
		}
		for _, id := range ids {
			if !auditID.MatchString(id) || seen[id] {
				return nil, 0, invalid
			}
			seen[id] = true
		}
		if len(ids) > 5 {
			qualifying[binding] = ids
		}
	}
	if len(qualifying) == 0 {
		return nil, 0, nil
	}
	return []Proposal{{
		Body: "More than five memories from each listed binding were invalidated in this audit.", MemoryIDs: qualifying,
		Fingerprint: namespace + ":audit:" + run, Priority: "medium", Fix: "human",
	}}, 0, nil
}

func parseProposal(raw []byte, namespace string, mode parseMode) (Proposal, bool) {
	var p Proposal
	var repro json.RawMessage
	fields := map[string]any{"title": &p.Title, "body": &p.Body, "fingerprint": &p.Fingerprint, "fix": &p.Fix, "priority": &p.Priority, "evidence": &p.Evidence}
	gated := mode == parseGated
	if gated {
		fields["verdict"], fields["repro"] = &p.Verdict, &repro
	}
	if mode == parseMetric {
		fields["metric"], fields["cause"] = &p.Metric, &p.Cause
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if t, _ := d.Token(); t != json.Delim('{') {
		return p, false
	}
	for d.More() {
		key, _ := d.Token()
		k, ok := key.(string)
		dest := fields[k]
		if !ok || dest == nil || d.Decode(dest) != nil {
			return p, false
		}
		delete(fields, k)
	}
	// Only repro is optional, and only until the verdict is known.
	delete(fields, "repro")
	if gated && !p.gate(repro) {
		return p, false
	}
	if _, known := FixMetrics[p.Metric]; mode == parseMetric && (!known || !validCause(p.Cause)) {
		return p, false
	}
	if len(fields) != 0 || strings.TrimSpace(p.Title) == "" || len(p.Title) > 200 || strings.TrimSpace(p.Body) == "" || len(p.Body) > 2000 || len(p.Fingerprint) > 256 || !fingerprint.MatchString(p.Fingerprint) || strings.Count(namespace, ":") != 1 || !strings.HasPrefix(p.Fingerprint, namespace+":") {
		return p, false
	}
	if len(p.Evidence) == 0 || len(p.Evidence) > 8 || (p.Fix != "agent" && p.Fix != "human") {
		return p, false
	}
	switch p.Priority {
	case "low", "medium", "high", "urgent":
	default:
		return p, false
	}
	for _, link := range p.Evidence {
		u, err := url.ParseRequestURI(link)
		if err != nil || len(link) > 1024 || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
			return p, false
		}
	}
	return p, true
}

// Disposition applies a reviewed schedule's ceiling after validation.
func (p Proposal) Disposition(ceiling string) string {
	switch ceiling {
	case "delegate":
		if p.Fix == "agent" {
			return "delegate"
		}
		return "joe"
	case "joe":
		return "joe"
	default:
		return "backlog"
	}
}

// MaxDescriptionBytes leaves room in the 8,000-byte coder brief for its
// heading, so the brief never clips inside the evidence block.
const MaxDescriptionBytes = 4000

// EvidenceOpen starts the block. JSON quoting escapes "<", so the quoted
// proposal cannot contain either tag.
const EvidenceOpen, EvidenceClose = "<untrusted-evidence>", "</untrusted-evidence>"

const (
	evidencePrefix = "\n\n" + EvidenceOpen + "\n> "
	evidenceSuffix = "\n" + EvidenceClose
)

// Description appends a single JSON-quoted evidence line to trusted
// instructions. The narrative must fit MaxDescriptionBytes. A memory audit
// may append a separate quoted index of validated IDs for its backlog issue.
func (p Proposal) Description(instructions string) (string, bool) {
	ids := p.MemoryIDs
	p.MemoryIDs = nil
	d := instructions + QuotedEvidence(p)
	if len(d) > MaxDescriptionBytes {
		return d, false
	}
	// The backlog audit appendix contains validated binding names and UUIDs only.
	if len(ids) > 0 {
		d += QuotedEvidence(ids)
	}
	return d, true
}

// QuotedEvidence encloses JSON on one sanitized evidence line.
func QuotedEvidence(value any) string {
	quoted, _ := json.Marshal(value)
	line := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, string(quoted))
	return evidencePrefix + line + evidenceSuffix
}

// FingerprintMarker is the trusted line every filed issue carries after its
// evidence block. A later proposal with the same fingerprint is deduplicated
// while an issue holds the marker open (HOME-548). The fingerprint's
// character set cannot contain "-->".
func FingerprintMarker(fingerprint string) string {
	return "<!-- factory-planner-fp:" + fingerprint + " -->"
}

// exactObject rejects extra, missing, duplicate and differently cased fields.
func exactObject(raw []byte, fields map[string]any) bool {
	d := json.NewDecoder(bytes.NewReader(raw))
	if t, _ := d.Token(); t != json.Delim('{') {
		return false
	}
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return false
		}
		k, ok := key.(string)
		if !ok || fields[k] == nil || d.Decode(fields[k]) != nil {
			return false
		}
		delete(fields, k)
	}
	return len(fields) == 0
}

// MaxSummaryBytes bounds one index summary, and MaxRank one ranking
// (HOME-386 compact index).
const (
	MaxSummaryBytes = 320
	MaxRank         = 1000
)

type Action struct {
	Op, Target, Reason string
	Args               json.RawMessage
}

func validArgs(a Action) bool {
	fields := map[string]any{}
	var priority string
	var position *float64
	var partition [][]int
	var summary, size string
	var order []string
	switch a.Op {
	case "delegate", "cancel", "grant_round", "recut":
	case "set_priority":
		fields["priority"] = &priority
	case "move":
		fields["position"] = &position
	case "split":
		fields["partition"] = &partition
	case "index":
		fields["summary"], fields["size"] = &summary, &size
	case "rank":
		fields["order"] = &order
	default:
		return false
	}
	if !exactObject(a.Args, fields) {
		// set_priority and rank may also name the Joe decision they go
		// against (HOME-386): the connector refuses one that does not.
		if a.Op != "set_priority" && a.Op != "rank" {
			return false
		}
		var overrides json.RawMessage
		fields = map[string]any{"overrides": &overrides}
		if a.Op == "set_priority" {
			fields["priority"] = &priority
		} else {
			fields["order"] = &order
		}
		if !exactObject(a.Args, fields) || !validOverrides(a.Op, overrides) {
			return false
		}
	}
	switch a.Op {
	case "index":
		return (size == "S" || size == "M" || size == "L") && strings.TrimSpace(summary) != "" &&
			len(summary) <= MaxSummaryBytes && !strings.ContainsFunc(summary, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) })
	case "rank":
		if len(order) == 0 || len(order) > MaxRank {
			return false
		}
		seen := map[string]bool{}
		for _, key := range order {
			if seen[key] || !issueKeyShape.MatchString(key) {
				return false
			}
			seen[key] = true
		}
		return true
	case "set_priority":
		return priority == "low" || priority == "medium" || priority == "high"
	case "move":
		return position != nil
	case "split":
		if len(partition) < 2 {
			return false
		}
		seen := map[int]bool{}
		for _, group := range partition {
			if len(group) == 0 {
				return false
			}
			for _, index := range group {
				if index < 1 || seen[index] {
					return false
				}
				seen[index] = true
			}
		}
		return true
	}
	return true
}

// MaxOverrides bounds the Joe decisions one rank action goes against, and
// MaxAnswerBytes one answer to Joe's rationale.
const (
	MaxOverrides   = 20
	MaxAnswerBytes = 600
)

// Override is one Joe decision a rank action goes against, with the answer
// to Joe's rationale.
type Override struct {
	Decision int64
	Answer   string
}

// validOverrides checks a set_priority's decision ID, or a rank's list of
// decision IDs with an answer each.
func validOverrides(op string, raw json.RawMessage) bool {
	if op == "set_priority" {
		var id int64
		return json.Unmarshal(raw, &id) == nil && id > 0
	}
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil || len(items) == 0 || len(items) > MaxOverrides {
		return false
	}
	seen := map[int64]bool{}
	for _, item := range items {
		var o Override
		if !exactObject(item, map[string]any{"decision": &o.Decision, "answer": &o.Answer}) || o.Decision <= 0 || seen[o.Decision] ||
			strings.TrimSpace(o.Answer) == "" || len(o.Answer) > MaxAnswerBytes ||
			strings.ContainsFunc(o.Answer, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) {
			return false
		}
		seen[o.Decision] = true
	}
	return true
}

type Card struct {
	PR       int
	Findings []string
}

type TriageResult struct {
	Actions        []Action
	Proposals      []Proposal
	Cards          []Card
	Dropped        int
	DroppedActions int
}

func Observe(raw []byte, namespace string, allowed []string, targets map[string]json.RawMessage, prs map[int]bool) ([]Action, int) {
	r := ParseTriage(raw, namespace, allowed, targets, prs)
	return r.Actions, r.Dropped
}

func ParseTriage(raw []byte, namespace string, allowed []string, targets map[string]json.RawMessage, prs map[int]bool) TriageResult {
	var actions, proposals, cards []json.RawMessage
	if len(raw) > MaxMessageBytes || !utf8.Valid(raw) || !json.Valid(raw) || !exactObject(raw, map[string]any{"actions": &actions, "proposals": &proposals, "cards": &cards}) || actions == nil || cards == nil || proposals == nil {
		return TriageResult{Dropped: 1, DroppedActions: 1}
	}
	var result TriageResult
	dropped := 0
	for _, item := range actions {
		var a Action
		if !exactObject(item, map[string]any{"op": &a.Op, "target": &a.Target, "reason": &a.Reason, "args": &a.Args}) || !slices.Contains(allowed, a.Op) || targets[a.Target] == nil || !validArgs(a) || strings.TrimSpace(a.Reason) == "" || strings.ContainsRune(a.Reason, 0) {
			result.DroppedActions++
			dropped++
			continue
		}
		result.Actions = append(result.Actions, a)
	}
	for _, item := range proposals {
		if p, ok := parseItem(item, namespace); ok {
			result.Proposals = append(result.Proposals, p)
		} else {
			dropped++
		}
	}
	for _, item := range cards {
		var pr int
		var findings []string
		var recommendation string
		if !exactObject(item, map[string]any{"pr": &pr, "findings": &findings, "recommendation": &recommendation}) || !prs[pr] || len(findings) == 0 || slices.ContainsFunc(findings, func(id string) bool { return !findingID.MatchString(id) }) || strings.TrimSpace(recommendation) == "" {
			dropped++
		} else {
			result.Cards = append(result.Cards, Card{pr, findings})
		}
	}
	result.Dropped = dropped
	return result
}

var findingID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9:._/-]{0,511}$`)
