package review

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/bazelbuild/buildtools/build"
)

// Delta kinds. The names are a shared contract with the deterministic tier
// of projects/factory/preflight/fidelity_audit.py: both tools give the same
// kind for the same base and head. Change a name in both places or in
// neither. The Python tool arrives with #9342; until it lands, its test
// fixtures in fidelity_test.go are the contract. DeltaAnchoredFileTouched
// exists only here: the Python tool takes symbol-level drift from the Bazel
// drift test (manifest_drift), which the reviewer service cannot run.
const (
	DeltaInvariantRemoved    = "invariant_removed"
	DeltaPropertyRemoved     = "property_removed"
	DeltaInvariantChanged    = "invariant_changed"
	DeltaTLCTestRemoved      = "tlc_test_removed"
	DeltaExpectFailDropped   = "expect_fail_dropped"
	DeltaConfigRemoved       = "config_removed"
	DeltaSpecRemoved         = "spec_removed"
	DeltaBoundsShrunk        = "bounds_shrunk"
	DeltaTLCTestChanged      = "tlc_test_changed"
	DeltaConstraintAdded     = "constraint_added"
	DeltaAnchoredFileTouched = "anchored_file_touched"
)

// DeltaKinds lists every kind FidelityAudit reports.
var DeltaKinds = []string{
	DeltaInvariantRemoved, DeltaPropertyRemoved, DeltaInvariantChanged, DeltaTLCTestRemoved,
	DeltaExpectFailDropped, DeltaConfigRemoved, DeltaSpecRemoved, DeltaBoundsShrunk, DeltaTLCTestChanged,
	DeltaConstraintAdded, DeltaAnchoredFileTouched,
}

const (
	fidelityLockName   = "tla-manifest.lock.json"
	fidelityManifest   = "tla-manifest.toml"
	maxFidelityText    = 2000 // TEXT_LIMIT in fidelity_audit.py
	buildNotParsedNote = "count fell; BUILD file not parsed"
)

// Budgets. The audit parses text that any PR author controls, fork PRs
// included, inside the reviewer's memory limit, and recover cannot catch an
// out-of-memory kill. The rule for this file: one allowance (auditBudget)
// covers a whole audit, every parse and every retained byte that comes from
// the input is charged to it before the memory is taken, and an audit that
// spends it gives ErrFidelityBudget, never a clean result.
const (
	// maxAuditUnits is the allowance of one audit. A unit is one byte
	// parsed, one byte or element retained, or one expression evaluated.
	// A real spec package uses under a tenth of it.
	maxAuditUnits = 1_000_000
	// Byte caps of one parsed file. A real module is about 20 KiB and a
	// real config or lock a few kilobytes.
	maxModuleBytes = 128 << 10
	maxConfigBytes = 64 << 10
	maxLockBytes   = 64 << 10
	// maxBuildParseBytes caps a BUILD file that is parsed. The parser keeps
	// a stack entry for each nested expression, with or without brackets,
	// so the cap is small; a spec package's BUILD file is a few kilobytes.
	maxBuildParseBytes = 8 << 10
	// maxBuildLineBytes caps the longest line of a parsed BUILD file. The
	// parser's time is quadratic in the length of an operator chain, which
	// needs no newline: 16 KiB of `-` took 2.8 s, inside fidelityGate.
	maxBuildLineBytes = 2 << 10
	// maxBuildNesting caps the bracket depth of a BUILD file. The parser
	// and the evaluator recurse once for each level.
	maxBuildNesting = 64
	// maxBuildDepth caps the evaluator's recursion, which also follows
	// operator chains that add no bracket.
	maxBuildDepth = 200
	// maxBuildTargets caps the tlc_test targets of one BUILD file, and
	// maxAttrBytes the text kept of one target attribute.
	maxBuildTargets = 500
	maxAttrBytes    = 200
	// maxAuditDeltas caps the deltas of one audit, maxAuditLocks the locks
	// it parses and maxAuditAnchors the anchors of all locks.
	maxAuditDeltas  = 1000
	maxAuditLocks   = 40
	maxAuditAnchors = 2000
	// Fixed costs, in units, of one retained delta, target and anchor.
	deltaUnits  = 128
	targetUnits = 128
	anchorUnits = 96
)

// ErrFidelityBudget reports an input over a budget. The deltas returned
// with it are incomplete: the caller records "unavailable", never a clean
// result.
var ErrFidelityBudget = errors.New("fidelity audit: input over budget")

// auditBudget is the allowance of one audit.
type auditBudget struct {
	units int
	spent bool
}

func newAuditBudget() *auditBudget { return &auditBudget{units: maxAuditUnits} }

// charge takes n units. It reports false, and marks the allowance spent,
// when fewer than n are left. The caller charges before it allocates.
func (b *auditBudget) charge(n int) bool {
	if b.spent || n < 0 || n > b.units {
		b.spent = true
		return false
	}
	b.units -= n
	return true
}

// over marks the allowance spent for an input past a fixed cap.
func (b *auditBudget) over() { b.spent = true }

// Delta is one way a head makes a TLA+ model check less than its base. The
// first five fields are the Python tool's finding. Detail, Before and After
// hold text from the PR's files: they are untrusted. After and, for
// DeltaConstraintAdded and DeltaAnchoredFileTouched, Detail can hold the
// head's text; every other field comes from the merge base.
type Delta struct {
	Kind   string `json:"kind"`
	File   string `json:"file"`
	Detail string `json:"detail"`
	Before string `json:"before"`
	After  string `json:"after"`
	// Spec and Anchors are set for DeltaAnchoredFileTouched only.
	Spec    string   `json:"spec,omitempty"`
	Anchors []string `json:"anchors,omitempty"`
	// Subject is the name the delta is about, when that name comes from
	// the merge base: an invariant, a constant or a tlc_test target that
	// the base declares. It is never the head's text.
	Subject string `json:"-"`
}

// about sets the delta's merge-base subject.
func (d Delta) about(name string) Delta {
	d.Subject = clipText(name, maxAttrBytes)
	return d
}

// fidelityAnchors maps each anchored file to its specs and their anchor
// names, from every tla-manifest.lock.json on either side.
type fidelityAnchors map[string]map[string][]string

// auditRun is one audit: its sides, its allowance and its deltas.
type auditRun struct {
	*auditBudget
	base, head map[string][]byte
	out        []Delta
	// names caches invariantNames for a directory.
	names map[string]map[string]bool
}

// add keeps a delta. It reports false when the audit is over a budget, so
// a loop that makes deltas stops.
func (a *auditRun) add(d Delta) bool {
	if len(a.out) >= maxAuditDeltas {
		a.over()
		return false
	}
	if !a.charge(deltaUnits + len(d.File) + len(d.Detail) + len(d.Before) + len(d.After) + len(d.Spec)) {
		return false
	}
	a.out = append(a.out, d)
	return true
}

// FidelityAudit compares two snapshots of a PR's files and reports each
// weakened model check. Each side maps a repository path to its content; a
// path absent from a side is a file missing there. A path with the same
// bytes on both sides is context: the sibling configs of a changed spec, and
// the tla-manifest.lock.json files. A tightened invariant set, an added
// config and a raised bound give no delta. The error is ErrFidelityBudget
// when an input is over a budget; the deltas are then incomplete.
func FidelityAudit(base, head map[string][]byte) ([]Delta, error) {
	budget := newAuditBudget()
	return auditSnapshots(budget, base, head, lockAnchors(budget, base, head))
}

// auditSnapshots is FidelityAudit with the caller's allowance and anchors,
// so observeFidelity parses the locks once.
func auditSnapshots(budget *auditBudget, base, head map[string][]byte, anchors fidelityAnchors) ([]Delta, error) {
	a := &auditRun{auditBudget: budget, names: map[string]map[string]bool{}}
	a.base, a.head = a.withinParseCap(base), a.withinParseCap(head)
	for _, p := range changedSnapshotPaths(a.base, a.head) {
		if a.spent {
			break
		}
		before, hadBefore := a.base[p]
		after, hasAfter := a.head[p]
		switch {
		case !hadBefore:
			// An added file weakens nothing.
		case strings.HasSuffix(p, ".tla"):
			a.auditTLA(p, string(before), string(after), hasAfter)
		case strings.HasSuffix(p, ".cfg"):
			if a.isTLCConfig(string(before)) || a.isTLCConfig(string(after)) {
				a.auditConfig(p, string(before), string(after), hasAfter)
			}
		case isBuildFile(p) && (declaresTLCTests(before) || declaresTLCTests(after)):
			a.auditBuild(p, string(before), string(after))
		}
		for _, spec := range slices.Sorted(maps.Keys(anchors[p])) {
			names := anchors[p][spec]
			if !a.charge(len(names) * 16) {
				break
			}
			a.add(Delta{
				Kind: DeltaAnchoredFileTouched, File: p, Spec: spec, Anchors: names,
				Detail: clipText(spec+" anchors "+strings.Join(names[:min(len(names), 50)], ", "), maxFidelityText),
			})
		}
	}
	// The comparison allocates nothing.
	slices.SortStableFunc(a.out, func(x, y Delta) int {
		return cmp.Or(strings.Compare(x.File, y.File), strings.Compare(x.Kind, y.Kind), strings.Compare(x.Detail, y.Detail))
	})
	if a.spent {
		return a.out, ErrFidelityBudget
	}
	return a.out, nil
}

// parseCap is the byte cap of a file the audit parses whole, or 0 for a
// file it does not. A BUILD file has its own cap in tlcTargets: past it,
// auditBuild compares counts without parsing.
func parseCap(p string) int {
	switch {
	case strings.HasSuffix(p, ".tla"):
		return maxModuleBytes
	case strings.HasSuffix(p, ".cfg"):
		return maxConfigBytes
	case path.Base(p) == fidelityLockName:
		return maxLockBytes
	}
	return 0
}

// withinParseCap drops each module, config and lock over its byte cap, so
// no parser reads it, and marks the allowance spent when it drops one.
func (b *auditBudget) withinParseCap(side map[string][]byte) map[string][]byte {
	large := func(p string, data []byte) bool {
		limit := parseCap(p)
		return limit > 0 && len(data) > limit
	}
	dropped := false
	for p, data := range side {
		dropped = dropped || large(p, data)
	}
	if !dropped {
		return side
	}
	b.over()
	kept := make(map[string][]byte, len(side))
	for p, data := range side {
		if !large(p, data) {
			kept[p] = data
		}
	}
	return kept
}

func changedSnapshotPaths(base, head map[string][]byte) []string {
	seen := map[string]bool{}
	for p, b := range base {
		if h, ok := head[p]; !ok || !bytes.Equal(b, h) {
			seen[p] = true
		}
	}
	for p := range head {
		if _, ok := base[p]; !ok {
			seen[p] = true
		}
	}
	return slices.Sorted(maps.Keys(seen))
}

func delta(kind, file, detail, before, after string) Delta {
	return Delta{Kind: kind, File: file, Detail: clipText(detail, maxFidelityText), Before: clipText(before, maxFidelityText), After: clipText(after, maxFidelityText)}
}

// clipText keeps at most n characters of s. It allocates nothing: the
// result shares s.
func clipText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	i := 0
	for count := 0; i < len(s) && count < n; count++ {
		_, size := utf8.DecodeRuneInString(s[i:])
		i += size
	}
	return s[:i]
}

func isBuildFile(p string) bool {
	return path.Base(p) == "BUILD" || path.Base(p) == "BUILD.bazel"
}

func declaresTLCTests(text []byte) bool {
	return bytes.Contains(text, []byte("tlc_test")) || bytes.Contains(text, []byte("tla_spec_tests"))
}

// FidelityPath reports whether a changed path alone puts a PR in scope: a
// TLA+ module, a TLC config or a manifest file. A BUILD file and an
// anchored file need the base tree to decide (observeFidelity).
func FidelityPath(p string) bool {
	return strings.HasSuffix(p, ".tla") || strings.HasSuffix(p, ".cfg") ||
		path.Base(p) == fidelityLockName || path.Base(p) == fidelityManifest
}

// --- TLC config -------------------------------------------------------------

var (
	tlaBlockComment = regexp.MustCompile(`(?s)\(\*.*?\*\)`)
	tlaLineComment  = regexp.MustCompile(`\\\*[^\n]*`)
	cfgConstantMark = regexp.MustCompile(`([A-Za-z_]\w*)\s*(<-|=)\s*`)
	boundInteger    = regexp.MustCompile(`^-?\d+$`)
	boundRange      = regexp.MustCompile(`^(-?\d+)\s*\.\.\s*(-?\d+)$`)
)

var cfgSections = map[string]string{
	"SPECIFICATION": "SPECIFICATION", "INIT": "INIT", "NEXT": "NEXT",
	"INVARIANT": "INVARIANT", "INVARIANTS": "INVARIANT",
	"PROPERTY": "PROPERTY", "PROPERTIES": "PROPERTY",
	"CONSTANT": "CONSTANT", "CONSTANTS": "CONSTANT",
	"CONSTRAINT": "CONSTRAINT", "CONSTRAINTS": "CONSTRAINT",
	"ACTION_CONSTRAINT": "ACTION_CONSTRAINT", "ACTION_CONSTRAINTS": "ACTION_CONSTRAINT",
	"SYMMETRY": "SYMMETRY", "VIEW": "VIEW", "CHECK_DEADLOCK": "CHECK_DEADLOCK",
	"ALIAS": "ALIAS", "POSTCONDITION": "POSTCONDITION",
}

// parseUnits is the charge to parse a module or a config: what the parse
// keeps is a small multiple of the text.
func parseUnits(text string) int { return len(text) }

func stripTLAComments(text string) string {
	text = tlaBlockComment.ReplaceAllStringFunc(text, func(m string) string {
		return strings.Repeat("\n", strings.Count(m, "\n"))
	})
	return tlaLineComment.ReplaceAllString(text, "")
}

// isTLCConfig tells a TLC config from another .cfg file: a section keyword
// starts one of its lines.
func (b *auditBudget) isTLCConfig(text string) bool {
	if text == "" || !b.charge(parseUnits(text)) {
		return false
	}
	for line := range strings.SplitSeq(stripTLAComments(text), "\n") {
		if line == "" || line[0] == ' ' || line[0] == '\t' {
			continue
		}
		word, _, _ := strings.Cut(strings.TrimRight(line, " \t\r\v\f"), " ")
		word, _, _ = strings.Cut(word, "\t")
		if _, ok := cfgSections[word]; ok {
			return true
		}
	}
	return false
}

type tlcConfig struct {
	invariants, properties, constraints map[string]bool
	constants                           map[string]string
}

func (b *auditBudget) parseTLCConfig(text string) tlcConfig {
	c := tlcConfig{invariants: map[string]bool{}, properties: map[string]bool{}, constraints: map[string]bool{}, constants: map[string]string{}}
	if !b.charge(parseUnits(text)) {
		return c
	}
	var constants []string
	current := ""
	for line := range strings.SplitSeq(stripTLAComments(text), "\n") {
		words := strings.Fields(line)
		if len(words) == 0 {
			continue
		}
		if section, ok := cfgSections[words[0]]; ok {
			current, words = section, words[1:]
		}
		for _, word := range words {
			switch current {
			case "INVARIANT":
				c.invariants[word] = true
			case "PROPERTY":
				c.properties[word] = true
			case "CONSTRAINT", "ACTION_CONSTRAINT":
				c.constraints[word] = true
			case "CONSTANT":
				constants = append(constants, word)
			}
		}
	}
	body := strings.Join(constants, " ")
	marks := cfgConstantMark.FindAllStringSubmatchIndex(body, -1)
	for i, m := range marks {
		end := len(body)
		if i+1 < len(marks) {
			end = marks[i+1][0]
		}
		c.constants[body[m[2]:m[3]]] = strings.TrimSpace(body[m[1]:end])
	}
	return c
}

// bound is the size of a numeric, set or range constant.
func bound(value string) (int, bool) {
	value = strings.TrimSpace(value)
	if boundInteger.MatchString(value) {
		n, err := strconv.Atoi(value)
		return n, err == nil
	}
	if strings.HasPrefix(value, "{") && strings.HasSuffix(value, "}") {
		n := 0
		for item := range strings.SplitSeq(value[1:len(value)-1], ",") {
			if strings.TrimSpace(item) != "" {
				n++
			}
		}
		return n, true
	}
	if m := boundRange.FindStringSubmatch(value); m != nil {
		lo, errLo := strconv.Atoi(m[1])
		hi, errHi := strconv.Atoi(m[2])
		return max(hi-lo+1, 0), errLo == nil && errHi == nil
	}
	return 0, false
}

func (a *auditRun) auditConfig(p, before, after string, present bool) {
	old := a.parseTLCConfig(before)
	if !present {
		names := slices.Sorted(maps.Keys(old.invariants))
		a.add(delta(DeltaConfigRemoved, p, "TLC config deleted", "INVARIANTS "+strings.Join(names[:min(len(names), 200)], " "), ""))
		return
	}
	cur := a.parseTLCConfig(after)
	for _, set := range []struct {
		kind     string
		old, cur map[string]bool
	}{{DeltaInvariantRemoved, old.invariants, cur.invariants}, {DeltaPropertyRemoved, old.properties, cur.properties}} {
		for _, name := range slices.Sorted(maps.Keys(set.old)) {
			if !set.cur[name] && !a.add(delta(set.kind, p, clipText(name, maxAttrBytes)+" is no longer checked", name, "").about(name)) {
				return
			}
		}
	}
	// A state or action constraint removes states from the check.
	for _, name := range slices.Sorted(maps.Keys(cur.constraints)) {
		if !old.constraints[name] && !a.add(delta(DeltaConstraintAdded, p, clipText(name, maxAttrBytes)+" is a new constraint", "", name)) {
			return
		}
	}
	for _, name := range slices.Sorted(maps.Keys(old.constants)) {
		size, okOld := bound(old.constants[name])
		now, okNew := bound(cur.constants[name])
		if okOld && okNew && now < size && !a.add(delta(DeltaBoundsShrunk, p, "CONSTANT "+clipText(name, maxAttrBytes), old.constants[name], cur.constants[name]).about(name)) {
			return
		}
	}
}

// --- TLA+ operators ---------------------------------------------------------

var (
	tlaDefinition = regexp.MustCompile(`^(?:LOCAL\s+)?([A-Za-z_]\w*)\s*(\([^)]*\))?\s*==`)
	tlaStop       = regexp.MustCompile(`^(={4,}|-{4,}|(VARIABLES?|CONSTANTS?|ASSUME|ASSUMPTION|AXIOM|THEOREM|LEMMA|INSTANCE|RECURSIVE|EXTENDS|USE|HIDE)\b)`)
	tlaIdent      = regexp.MustCompile(`[A-Za-z_]\w*`)
)

// parseOperators reads the top-level operator definitions of a module,
// without comments or layout, so a cosmetic edit compares equal.
func (b *auditBudget) parseOperators(text string) map[string]string {
	out := map[string]string{}
	if !b.charge(parseUnits(text)) {
		return out
	}
	current := ""
	var body strings.Builder
	flush := func() {
		if current != "" {
			out[current] = strings.Join(strings.Fields(body.String()), " ")
		}
		current = ""
		body.Reset()
	}
	for line := range strings.SplitSeq(stripTLAComments(text), "\n") {
		if m := tlaDefinition.FindStringSubmatchIndex(line); m != nil {
			flush()
			current = line[m[2]:m[3]]
			if m[4] >= 0 {
				body.WriteString(line[m[4]:m[5]])
			}
			body.WriteString(" == ")
			body.WriteString(line[m[1]:])
		} else if tlaStop.MatchString(line) {
			flush()
		} else if current != "" {
			body.WriteByte(' ')
			body.WriteString(line)
		}
	}
	flush()
	return out
}

// closure maps each operator an invariant reaches to the first invariant
// that reaches it. Each operator enters the queue once.
func closure(names map[string]bool, operators map[string]string) map[string]string {
	type item struct{ name, origin string }
	var queue []item
	reached := map[string]string{}
	push := func(name, origin string) {
		if _, ok := operators[name]; !ok {
			return
		}
		if _, done := reached[name]; !done {
			reached[name] = origin
			queue = append(queue, item{name, origin})
		}
	}
	for _, name := range slices.Sorted(maps.Keys(names)) {
		push(name, name)
	}
	for len(queue) > 0 {
		it := queue[0]
		queue = queue[1:]
		tokens := tlaIdent.FindAllString(operators[it.name], -1)
		slices.Sort(tokens)
		for _, token := range slices.Compact(tokens) {
			push(token, it.origin)
		}
	}
	return reached
}

// invariantNames are the names the base configs and tlc_test targets of one
// directory check.
func (a *auditRun) invariantNames(dir string) map[string]bool {
	if names, ok := a.names[dir]; ok {
		return names
	}
	names := map[string]bool{}
	a.names[dir] = names
	for _, p := range slices.Sorted(maps.Keys(a.base)) {
		if path.Dir(p) != dir {
			continue
		}
		text := string(a.base[p])
		switch {
		case strings.HasSuffix(p, ".cfg") && a.isTLCConfig(text):
			c := a.parseTLCConfig(text)
			maps.Copy(names, c.invariants)
			maps.Copy(names, c.properties)
		case isBuildFile(p):
			targets, _ := a.tlcTargets(text)
			for _, target := range targets {
				if inv, ok := target["invariant"]; ok && inv != "" && !strings.HasPrefix(inv, "<expr>") {
					names[inv] = true
				}
			}
		}
	}
	return names
}

func (a *auditRun) auditTLA(p, before, after string, present bool) {
	if !present {
		a.add(delta(DeltaSpecRemoved, p, "TLA+ module deleted", "", ""))
		return
	}
	old, cur := a.parseOperators(before), a.parseOperators(after)
	reached := closure(a.invariantNames(path.Dir(p)), old)
	for _, name := range slices.Sorted(maps.Keys(reached)) {
		now, kept := cur[name]
		if kept && old[name] == now {
			continue
		}
		reach, state := "invariant", "deleted"
		if origin := reached[name]; origin != name {
			reach = "operator that invariant " + clipText(origin, maxAttrBytes) + " uses"
		}
		if kept {
			state = "changed"
		}
		if !a.add(delta(DeltaInvariantChanged, p, clipText(name, maxAttrBytes)+": "+reach+", "+state, old[name], now).about(name)) {
			return
		}
	}
}

// --- tlc_test targets -------------------------------------------------------

var (
	tlcTestCall     = regexp.MustCompile(`\btlc_test\(`)
	expectFailCount = regexp.MustCompile(`expect"?\s*[=:]\s*"fail"`)
)

type unknownValue struct{}

var targetAttrs = []string{"name", "expect", "cfg", "invariant", "spec", "tags"}

// changedAttrs are the attributes whose change on a kept target is
// DeltaTLCTestChanged. expect has its own kind.
var changedAttrs = []string{"cfg", "invariant", "spec", "tags"}

// evaluator evaluates the literal subset of Starlark that a spec package's
// BUILD file uses: constants, names bound at the top level or by a
// comprehension, lists, tuples, dicts, + and %. Each step is charged to
// the audit's allowance before its memory is taken. Past the allowance, or
// past maxBuildDepth, every value is unknown.
type evaluator struct {
	*auditBudget
	src     string
	depth   int
	targets map[string]map[string]string
}

// enter takes one unit and one level of depth; leave gives the level back.
func (ev *evaluator) enter() bool {
	if ev.depth >= maxBuildDepth {
		ev.over()
		return false
	}
	ev.depth++
	return ev.charge(1)
}

func (ev *evaluator) leave() { ev.depth-- }

func (ev *evaluator) value(x build.Expr, env map[string]any) any {
	if ev.spent {
		return unknownValue{}
	}
	if !ev.enter() {
		return unknownValue{}
	}
	defer ev.leave()
	switch x := x.(type) {
	case *build.StringExpr:
		return x.Value
	case *build.LiteralExpr:
		if n, err := strconv.Atoi(x.Token); err == nil {
			return n
		}
	case *build.Ident:
		switch x.Name {
		case "True":
			return true
		case "False":
			return false
		}
		if v, ok := env[x.Name]; ok {
			return v
		}
	case *build.ParenExpr:
		return ev.value(x.X, env)
	case *build.ListExpr:
		return ev.list(x.List, env)
	case *build.TupleExpr:
		return ev.list(x.List, env)
	case *build.DictExpr:
		if !ev.charge(len(x.List) * 64) {
			break
		}
		out := make(map[string]any, len(x.List))
		for _, kv := range x.List {
			key, ok := ev.value(kv.Key, env).(string)
			if !ok {
				return unknownValue{}
			}
			out[key] = ev.value(kv.Value, env)
		}
		return out
	case *build.Comprehension:
		if x.Curly {
			break
		}
		items := []any{}
		for _, scope := range ev.scopes(x, env) {
			v := ev.value(x.Body, scope)
			if _, unknown := v.(unknownValue); unknown || !ev.charge(16) {
				return unknownValue{}
			}
			items = append(items, v)
		}
		return items
	case *build.BinaryExpr:
		left, right := ev.value(x.X, env), ev.value(x.Y, env)
		switch x.Op {
		case "+":
			if l, ok := left.(string); ok {
				if r, ok := right.(string); ok && ev.charge(len(l)+len(r)) {
					return l + r
				}
			}
			if l, ok := left.([]any); ok {
				// Charged before the copy: `A = A + A` doubles a list on each line.
				if r, ok := right.([]any); ok && ev.charge((len(l)+len(r))*16) {
					return append(append(make([]any, 0, len(l)+len(r)), l...), r...)
				}
			}
		case "%":
			if l, ok := left.(string); ok {
				if s, ok := ev.format(l, right); ok {
					return s
				}
			}
		}
	}
	return unknownValue{}
}

func (ev *evaluator) list(list []build.Expr, env map[string]any) any {
	if !ev.charge(len(list) * 16) {
		return unknownValue{}
	}
	out := make([]any, 0, len(list))
	for _, item := range list {
		v := ev.value(item, env)
		if _, unknown := v.(unknownValue); unknown {
			return unknownValue{}
		}
		out = append(out, v)
	}
	return out
}

// format applies Starlark's % to a format with %s, %d and %%.
func (ev *evaluator) format(format string, arg any) (string, bool) {
	args, ok := arg.([]any)
	if !ok {
		args = []any{arg}
	}
	if !ev.charge(len(format)) {
		return "", false
	}
	var out strings.Builder
	for i := 0; i < len(format); i++ {
		if format[i] != '%' {
			out.WriteByte(format[i])
			continue
		}
		i++
		switch {
		case i < len(format) && format[i] == '%':
			out.WriteByte('%')
		case i < len(format) && (format[i] == 's' || format[i] == 'd') && len(args) > 0:
			text := ""
			switch v := args[0].(type) {
			case string:
				text = v
			case int:
				text = strconv.Itoa(v)
			default:
				return "", false
			}
			// Charged before the write: a format can repeat a long argument.
			if !ev.charge(len(text)) {
				return "", false
			}
			out.WriteString(text)
			args = args[1:]
		default:
			return "", false
		}
	}
	return out.String(), len(args) == 0
}

// bind copies env with the loop target bound to item. The copy is charged
// before it is made.
func (ev *evaluator) bind(target build.Expr, item any, env map[string]any) (map[string]any, bool) {
	if !ev.charge((len(env) + 1) * 64) {
		return nil, false
	}
	env = maps.Clone(env)
	if env == nil {
		env = map[string]any{}
	}
	ev.assign(target, item, env)
	return env, true
}

func (ev *evaluator) assign(target build.Expr, item any, env map[string]any) {
	if !ev.enter() {
		return
	}
	defer ev.leave()
	switch t := target.(type) {
	case *build.Ident:
		env[t.Name] = item
	case *build.ParenExpr:
		ev.assign(t.X, item, env)
	case *build.TupleExpr:
		if items, ok := item.([]any); ok && len(items) == len(t.List) {
			for i, name := range t.List {
				ev.assign(name, items[i], env)
			}
		}
	}
}

// scopes binds each for clause over a list it can evaluate. A clause it
// cannot evaluate leaves the scope as it is, so the body's names stay
// unknown and show as "<expr>". Nested clauses multiply the scopes; each
// scope is charged before it exists, and a spent allowance gives no scope.
func (ev *evaluator) scopes(x *build.Comprehension, env map[string]any) []map[string]any {
	scopes := []map[string]any{env}
	for _, clause := range x.Clauses {
		loop, ok := clause.(*build.ForClause)
		if !ok {
			continue
		}
		var bound []map[string]any
		for _, scope := range scopes {
			items, ok := ev.value(loop.X, scope).([]any)
			if ev.spent {
				return nil
			}
			if !ok {
				bound = append(bound, scope)
				continue
			}
			for _, item := range items {
				next, ok := ev.bind(loop.Vars, item, scope)
				if !ok {
					return nil
				}
				bound = append(bound, next)
			}
		}
		scopes = bound
	}
	return scopes
}

func keyword(arg build.Expr) (string, build.Expr, bool) {
	a, ok := arg.(*build.AssignExpr)
	if !ok || a.Op != "=" {
		return "", nil, false
	}
	name, ok := a.LHS.(*build.Ident)
	if !ok {
		return "", nil, false
	}
	return name.Name, a.RHS, true
}

// attrText is a target attribute as text, at most maxAttrBytes: a string as
// it is, and a list of strings (tags) in a fixed form.
func attrText(v any) (string, bool) {
	switch v := v.(type) {
	case string:
		return clipText(v, maxAttrBytes), true
	case []any:
		var out strings.Builder
		out.WriteByte('[')
		for i, item := range v {
			s, ok := item.(string)
			if !ok {
				return "", false
			}
			if out.Len() > maxAttrBytes {
				break
			}
			if i > 0 {
				out.WriteString(", ")
			}
			out.WriteString(strconv.Quote(clipText(s, maxAttrBytes)))
		}
		out.WriteByte(']')
		return clipText(out.String(), maxAttrBytes), true
	}
	return "", false
}

// attr is an attribute's text. An expression the evaluator cannot read is
// kept as the start of its own source, so two sides still compare.
func (ev *evaluator) attr(x build.Expr, env map[string]any) string {
	if s, ok := attrText(ev.value(x, env)); ok {
		return s
	}
	start, end := x.Span()
	if start.Byte < 0 || end.Byte > len(ev.src) || start.Byte > end.Byte {
		return "<expr>"
	}
	// Clipped before any copy: the copy is at most 2*maxAttrBytes.
	source := ev.src[start.Byte:min(end.Byte, start.Byte+2*maxAttrBytes)]
	return "<expr> " + clipText(strings.Join(strings.Fields(source), " "), maxAttrBytes)
}

// addTarget keeps a target. Its text is charged first, and a file with
// more than maxBuildTargets is over the budget.
func (ev *evaluator) addTarget(attrs map[string]string) {
	units := targetUnits
	for _, value := range attrs {
		units += len(value) + 16
	}
	if len(ev.targets) >= maxBuildTargets {
		ev.over()
	}
	if !ev.charge(units) {
		return
	}
	if _, ok := attrs["expect"]; !ok {
		attrs["expect"] = "pass"
	}
	name, ok := attrs["name"]
	if !ok {
		name = "<unnamed>"
	}
	ev.targets[name] = attrs
}

// collect walks an expression for tlc_test calls and for the tests list of
// a tla_spec_tests call (bazel/tla/lint.bzl, which arrives with #9343),
// which declares one tlc_test for each dict. ok is false when a tests list
// cannot be read or the allowance is spent.
func (ev *evaluator) collect(x build.Expr, env map[string]any) (ok bool) {
	if !ev.enter() {
		return false
	}
	defer ev.leave()
	ok = true
	visit := func(children ...build.Expr) {
		for _, child := range children {
			if child != nil && !ev.collect(child, env) {
				ok = false
			}
		}
	}
	switch x := x.(type) {
	case *build.Comprehension:
		for _, scope := range ev.scopes(x, env) {
			if ev.spent || !ev.collect(x.Body, scope) {
				ok = false
				break
			}
		}
	case *build.CallExpr:
		callee, _ := x.X.(*build.Ident)
		switch {
		case callee != nil && callee.Name == "tlc_test":
			attrs := map[string]string{}
			for _, arg := range x.List {
				if name, value, isKeyword := keyword(arg); isKeyword && slices.Contains(targetAttrs, name) {
					attrs[name] = ev.attr(value, env)
				}
			}
			ev.addTarget(attrs)
		case callee != nil && callee.Name == "tla_spec_tests":
			spec, tests := "", any(unknownValue{})
			for _, arg := range x.List {
				switch name, value, _ := keyword(arg); name {
				case "spec":
					spec = ev.attr(value, env)
				case "tests":
					tests = ev.value(value, env)
				}
			}
			list, isList := tests.([]any)
			if !isList {
				return false
			}
			for _, item := range list {
				dict, isDict := item.(map[string]any)
				if _, named := dict["name"].(string); !isDict || !named || ev.spent {
					return false
				}
				attrs := map[string]string{}
				if spec != "" {
					attrs["spec"] = spec
				}
				for _, key := range targetAttrs {
					if s, isText := attrText(dict[key]); isText {
						attrs[key] = s
					}
				}
				ev.addTarget(attrs)
			}
			return ok
		}
		visit(x.List...)
	case *build.AssignExpr:
		visit(x.RHS)
	case *build.ListExpr:
		visit(x.List...)
	case *build.TupleExpr:
		visit(x.List...)
	case *build.ParenExpr:
		visit(x.X)
	case *build.BinaryExpr:
		visit(x.X, x.Y)
	case *build.DictExpr:
		for _, kv := range x.List {
			visit(kv.Value)
		}
	}
	return ok && !ev.spent
}

// parseBuildFile is the BUILD parser. A test replaces it to count calls.
var parseBuildFile = build.ParseBuild

// longestLine is the length of the longest line of text.
func longestLine(text string) int {
	longest := 0
	for len(text) > 0 {
		line, rest, _ := strings.Cut(text, "\n")
		longest, text = max(longest, len(line)), rest
	}
	return longest
}

// buildNesting is the deepest bracket nesting of a BUILD file. It counts
// brackets inside strings and comments too, which only makes it stricter.
func buildNesting(text string) int {
	depth, deepest := 0, 0
	for i := 0; i < len(text); i++ {
		switch text[i] {
		case '(', '[', '{':
			if depth++; depth > deepest {
				deepest = depth
			}
		case ')', ']', '}':
			if depth > 0 {
				depth--
			}
		}
	}
	return deepest
}

// tlcTargets reads the tlc_test targets of a BUILD file by name. ok is
// false when the file does not parse, a tests list cannot be read, or the
// file is over a budget: too large or too deeply nested to parse (the
// parser's memory grows with both), or past the audit's allowance. The
// parse is charged at 24 units a byte: the parser allocates up to 750
// bytes for each byte of text, so one audit parses about 40 KiB of BUILD
// text at most.
func (b *auditBudget) tlcTargets(text string) (targets map[string]map[string]string, ok bool) {
	if len(text) > maxBuildParseBytes || longestLine(text) > maxBuildLineBytes || buildNesting(text) > maxBuildNesting {
		b.over()
		return nil, false
	}
	if !b.charge(len(text) * 24) {
		return nil, false
	}
	defer func() {
		if recover() != nil { // The parser reads untrusted PR text.
			targets, ok = nil, false
		}
	}()
	file, err := parseBuildFile("BUILD", []byte(text))
	if err != nil {
		return nil, false
	}
	ev := &evaluator{auditBudget: b, src: text, targets: map[string]map[string]string{}}
	env := map[string]any{}
	ok = true
	for _, stmt := range file.Stmt {
		if a, isAssign := stmt.(*build.AssignExpr); isAssign && a.Op == "=" {
			if name, isName := a.LHS.(*build.Ident); isName {
				env[name.Name] = ev.value(a.RHS, env)
				continue
			}
		}
		if !ev.collect(stmt, env) {
			ok = false
		}
	}
	if b.spent {
		return nil, false
	}
	return ev.targets, ok
}

func (a *auditRun) auditBuild(p, before, after string) {
	old, okOld := a.tlcTargets(before)
	cur, okNew := a.tlcTargets(after)
	if !okOld || !okNew {
		// A file this parser cannot read: compare counts, so a drop still shows.
		for _, count := range []struct {
			kind    string
			pattern *regexp.Regexp
		}{{DeltaTLCTestRemoved, tlcTestCall}, {DeltaExpectFailDropped, expectFailCount}} {
			was, now := countMatches(count.pattern, before), countMatches(count.pattern, after)
			if now < was {
				a.add(delta(count.kind, p, buildNotParsedNote, strconv.Itoa(was), strconv.Itoa(now)))
			}
		}
		return
	}
	describe := func(target map[string]string, keys []string) string {
		var described []string
		for _, key := range keys {
			if value, set := target[key]; set && key != "name" {
				described = append(described, key+` = "`+value+`"`)
			}
		}
		return strings.Join(described, ", ")
	}
	for _, name := range slices.Sorted(maps.Keys(old)) {
		target := old[name]
		now, kept := cur[name]
		if !kept {
			// tags came after the Python tool's first contract: left out here.
			if !a.add(delta(DeltaTLCTestRemoved, p, "tlc_test "+name, describe(target, []string{"cfg", "expect", "invariant", "spec"}), "").about(name)) {
				return
			}
			continue
		}
		if target["expect"] == "fail" && now["expect"] != "fail" &&
			!a.add(delta(DeltaExpectFailDropped, p, "tlc_test "+name, `expect = "fail"`, `expect = "`+now["expect"]+`"`).about(name)) {
			return
		}
		// A kept target that checks another config, invariant or module, or
		// that leaves the default test set (tags), checks something else.
		var differ []string
		for _, key := range changedAttrs {
			if target[key] != now[key] {
				differ = append(differ, key)
			}
		}
		if len(differ) > 0 && !a.add(delta(DeltaTLCTestChanged, p, "tlc_test "+name, describe(target, differ), describe(now, differ)).about(name)) {
			return
		}
	}
}

// countMatches counts a pattern's matches without keeping them.
func countMatches(pattern *regexp.Regexp, text string) int {
	n := 0
	for len(text) > 0 {
		m := pattern.FindStringIndex(text)
		if m == nil {
			break
		}
		n++
		text = text[max(m[1], 1):]
	}
	return n
}

// --- anchors ----------------------------------------------------------------

// fidelityLock is the part of tla-manifest.lock.json (bazel/tla/drift.py, #9351)
// that names anchored files.
type fidelityLock struct {
	Spec    string `json:"spec"`
	Anchors []struct {
		Name string `json:"name"`
		File string `json:"file"`
	} `json:"anchors"`
}

// lockAnchors reads every lock on both sides once. A lock that does not
// parse anchors nothing, as in the Python tool. More than maxAuditLocks
// locks, a lock over maxLockBytes or more than maxAuditAnchors anchors is
// over the budget: the anchors are then incomplete.
func lockAnchors(b *auditBudget, sides ...map[string][]byte) fidelityAnchors {
	out := fidelityAnchors{}
	locks, anchors := 0, 0
	seen := map[string][]byte{}
	for _, side := range sides {
		for _, p := range slices.Sorted(maps.Keys(side)) {
			data := side[p]
			if path.Base(p) != fidelityLockName {
				continue
			}
			// The same bytes on both sides are one lock.
			if earlier, ok := seen[p]; ok && bytes.Equal(earlier, data) {
				continue
			}
			seen[p] = data
			if locks++; locks > maxAuditLocks || len(data) > maxLockBytes {
				b.over()
				return out
			}
			if !b.charge(len(data)) {
				return out
			}
			var lock fidelityLock
			if json.Unmarshal(data, &lock) != nil {
				continue
			}
			spec := clipText(lock.Spec, maxStoredPath)
			if spec == "" {
				spec = p
			} else if !strings.Contains(spec, "/") {
				spec = path.Join(path.Dir(p), spec)
			}
			for _, anchor := range lock.Anchors {
				if anchor.File == "" {
					continue
				}
				name := clipText(anchor.Name, maxAttrBytes)
				if slices.Contains(out[anchor.File][spec], name) {
					continue
				}
				if anchors++; anchors > maxAuditAnchors {
					b.over()
					return out
				}
				if !b.charge(anchorUnits + len(anchor.File) + len(name)) {
					return out
				}
				if out[anchor.File] == nil {
					out[anchor.File] = map[string][]string{}
				}
				out[anchor.File][spec] = append(out[anchor.File][spec], name)
			}
		}
	}
	for _, specs := range out {
		for _, names := range specs {
			slices.Sort(names)
		}
	}
	return out
}
