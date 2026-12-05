// Package holdruling is the Arbiter's ruling on a coder hold: its answer
// shape, the hard limits that make a hold Joe's alone, and the issue
// comment marker that the connector writes and the reviewer reads.
//
// A coder turn that ends with `Factory-blocked: CLASS` holds its work item.
// When the held round pushed nothing, the connector asks the Arbiter first
// (projects/factory/ARCHITECTURE.md "Arbiter first on coder holds"). The
// Arbiter answers relax, narrow or escalate. Only relax carries authority
// outside the coder's prompt: the connector posts it on the issue with the
// marker below, and the reviewer's goal check reads that marker as a
// trusted decision for the named criteria only.
package holdruling

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Contract is the Arbiter's whole instruction for a hold. It comes from the
// connector's own build, never from the PR or the issue.
//
//go:embed contract.md
var Contract string

// Decisions.
const (
	Relax    = "relax"
	Narrow   = "narrow"
	Escalate = "escalate"
)

// Where a relaxed criterion goes.
const (
	ToFollowUp   = "follow_up"
	ToActivation = "activation"
)

// Fixed reasons for an answer the connector rejects. They reach logs and
// the audit row, never a decision.
const (
	BadShape       = "shape"
	BadDecision    = "decision"
	BadMoves       = "moves"
	BadCriterion   = "criterion"
	BadInstruction = "instruction"
	BadReason      = "reason"
)

// Bounds.
const (
	MaxMoves       = 20
	MaxInstruction = 2000
	MaxReason      = 2000
	// maxReply bounds the reply text that Parse reads, from its end.
	maxReply = 64 << 10
)

// Hard limits: the hold goes to Joe with no Arbiter session. The connector
// checks each one in code before it asks (Limits), whatever the prompt says.
const (
	LimitCIUnreadable = "ci_unreadable"
	LimitNoPR         = "no_pull_request"
	LimitHoldLabel    = "hold_label"
	LimitHumanGate    = "human_gate"
	LimitInvariants   = "invariants"
	LimitSecurity     = "security"
	// LimitOwnRuling is a hold on a follow-up that an earlier ruling made.
	// The Arbiter never rules on its own outcome, so a criterion it moved
	// cannot move again without Joe.
	LimitOwnRuling = "own_ruling"
	// LimitReview is a held head whose completed reviewer check has no
	// readable persisted state, or an incomplete review: the connector
	// cannot see which findings block. A review still in progress is no
	// limit: the connector asks on a later poll.
	LimitReview = "review_state"
	// LimitIssueChanged is an issue description that changed after the
	// connector built the Arbiter's prompt: the ruling's criterion numbers
	// may no longer match the text.
	LimitIssueChanged = "issue_changed"
)

// FollowUpMark starts the reviewer's detail for a criterion that a ruling
// moved. The connector copies that detail into the follow-up issue it files
// after the merge, so the mark identifies a ruling's follow-up.
const FollowUpMark = "An Arbiter ruling on "

// Move is one goal criterion that a relax moves out of the PR.
type Move struct {
	Criterion int    `json:"criterion"`
	To        string `json:"to"`
}

// Ruling is a valid answer.
type Ruling struct {
	Decision    string `json:"decision"`
	Moves       []Move `json:"moves"`
	Instruction string `json:"instruction"`
	Reason      string `json:"reason"`
}

var fence = regexp.MustCompile("(?s)```[ \t]*([A-Za-z0-9_+-]*)[ \t]*\r?\n(.*?)\r?\n[ \t]*```")

// Parse reads the answer in the reply's last fenced block and checks it
// against the criteria the hold may relax: the open goal criterion
// findings of the held head. invalid is empty for a valid answer, else a
// fixed reason. The caller turns an invalid answer into escalate.
func Parse(reply string, relaxable []int) (r Ruling, invalid string) {
	if len(reply) > maxReply {
		reply = reply[len(reply)-maxReply:]
	}
	blocks := fence.FindAllStringSubmatch(reply, -1)
	if len(blocks) == 0 {
		return Ruling{}, BadShape
	}
	last := blocks[len(blocks)-1]
	if lang := strings.ToLower(last[1]); lang != "" && lang != "json" {
		return Ruling{}, BadShape
	}
	dec := json.NewDecoder(strings.NewReader(last[2]))
	dec.DisallowUnknownFields()
	var a struct {
		Decision    *string `json:"decision"`
		Moves       *[]Move `json:"moves"`
		Instruction *string `json:"instruction"`
		Reason      *string `json:"reason"`
	}
	if dec.Decode(&a) != nil || dec.More() || a.Decision == nil || a.Moves == nil || a.Instruction == nil || a.Reason == nil {
		return Ruling{}, BadShape
	}
	r = Ruling{Decision: *a.Decision, Moves: *a.Moves, Instruction: strings.TrimSpace(*a.Instruction), Reason: strings.TrimSpace(*a.Reason)}
	if invalid := r.check(relaxable); invalid != "" {
		return Ruling{}, invalid
	}
	return r, ""
}

func (r Ruling) check(relaxable []int) string {
	switch r.Decision {
	case Relax, Narrow, Escalate:
	default:
		return BadDecision
	}
	if r.Reason == "" || len(r.Reason) > MaxReason {
		return BadReason
	}
	switch {
	case r.Decision == Relax && (len(r.Moves) == 0 || len(r.Moves) > MaxMoves):
		return BadMoves
	case r.Decision != Relax && len(r.Moves) > 0:
		return BadMoves
	case r.Decision == Narrow && (r.Instruction == "" || len(r.Instruction) > MaxInstruction):
		return BadInstruction
	case r.Decision != Narrow && r.Instruction != "":
		return BadInstruction
	}
	seen := map[int]bool{}
	for _, m := range r.Moves {
		// Only an open goal criterion finding of the held head moves: never
		// the stated problem, a code finding or a security finding.
		if !slices.Contains(relaxable, m.Criterion) || seen[m.Criterion] || (m.To != ToFollowUp && m.To != ToActivation) {
			return BadCriterion
		}
		seen[m.Criterion] = true
	}
	return ""
}

// Relaxable lists the goal criteria of issue key that block the held head:
// each blocking finding ID that is exactly `KEY:goal:criterion-N`. blocking
// comes from the reviewer's persisted state, which holds no met, fixed,
// advisory, optional or deferred finding, and no model prose.
func Relaxable(blocking []string, key string) []int {
	if key == "" {
		return nil
	}
	re := regexp.MustCompile(`^` + regexp.QuoteMeta(key) + `:goal:criterion-([1-9][0-9]{0,2})$`)
	var out []int
	for _, id := range blocking {
		if m := re.FindStringSubmatch(id); m != nil {
			n, _ := strconv.Atoi(m[1])
			if !slices.Contains(out, n) {
				out = append(out, n)
			}
		}
	}
	slices.Sort(out)
	return out
}

// securitySegments are the rule segments that make a finding Joe's.
var securitySegments = []string{"security", "exposure", "boundary", "invariant", "invariants"}

// ReviewLimit reports a hard limit in the reviewer's persisted state of the
// held head: the human gate, an incomplete review, or a blocking security,
// exposure, boundary, invariant or Semgrep finding. It returns "" when none
// applies.
func ReviewLimit(blocking []string, gated, incomplete bool) string {
	if gated {
		return LimitHumanGate
	}
	if incomplete {
		return LimitReview
	}
	for _, id := range blocking {
		parts := strings.Split(strings.ToLower(id), ":")
		if parts[0] == "semgrep" {
			return LimitSecurity
		}
		for _, p := range parts[1:] {
			if slices.Contains(securitySegments, strings.TrimSpace(p)) {
				return LimitSecurity
			}
		}
	}
	return ""
}

// PathLimit reports a hard limit in a changed path: the review gate's own
// files and the invariant and threat model catalogues.
func PathLimit(path string) string {
	base := path[strings.LastIndexByte(path, '/')+1:]
	switch {
	case base == "REVIEW.md" || path == ".github/CODEOWNERS" || path == "AGENTS.md":
		return LimitHumanGate
	case base == "INVARIANTS.yaml" || path == "docs/THREAT-MODEL.md":
		return LimitInvariants
	}
	return ""
}

// TextDigest binds a ruling to the issue text it numbered criteria in. An
// edit of the description voids the ruling.
func TextDigest(description string) string {
	sum := sha256.Sum256([]byte(description))
	return hex.EncodeToString(sum[:])
}

// MarkerPrefix starts a relax comment. The reviewer trusts a comment only
// when it starts with this prefix, the factory coordinator account posted
// it, and nobody edited it.
const MarkerPrefix = "<!-- factory-arbiter-ruling v1 "

var markerLine = regexp.MustCompile(`^<!-- factory-arbiter-ruling v1 issue=([A-Z][A-Z0-9]*-[1-9][0-9]*) digest=([0-9a-f]{64}) moves=([0-9a-z_:,]{1,400}) -->$`)

// Marker is what a relax comment's first line binds.
type Marker struct {
	Issue  string
	Digest string
	Moves  []Move
}

// MarkerLine is the first line of a relax comment.
func MarkerLine(issue, digest string, moves []Move) string {
	parts := make([]string, 0, len(moves))
	for _, m := range moves {
		parts = append(parts, fmt.Sprintf("%d:%s", m.Criterion, m.To))
	}
	return fmt.Sprintf("%sissue=%s digest=%s moves=%s -->", MarkerPrefix, issue, digest, strings.Join(parts, ","))
}

// ParseMarker reads a relax comment's first line. Any other shape is no
// marker.
func ParseMarker(body string) (Marker, bool) {
	line, _, _ := strings.Cut(body, "\n")
	m := markerLine.FindStringSubmatch(line)
	if m == nil {
		return Marker{}, false
	}
	out := Marker{Issue: m[1], Digest: m[2]}
	seen := map[int]bool{}
	for _, part := range strings.Split(m[3], ",") {
		n, to, ok := strings.Cut(part, ":")
		c, err := strconv.Atoi(n)
		if !ok || err != nil || c < 1 || c > 999 || strconv.Itoa(c) != n || seen[c] || (to != ToFollowUp && to != ToActivation) {
			return Marker{}, false
		}
		seen[c] = true
		out.Moves = append(out.Moves, Move{Criterion: c, To: to})
	}
	if len(out.Moves) == 0 || len(out.Moves) > MaxMoves {
		return Marker{}, false
	}
	return out, true
}

// Neutralize breaks the marker in a comment that is not a ruling, so text
// that a coder or a model wrote can never pose as one.
func Neutralize(body string) string {
	return strings.ReplaceAll(body, "<!-- factory-arbiter-ruling", "&lt;!-- factory-arbiter-ruling")
}
