// Package betterleaks is the Betterleaks detector of the egress scanner. It
// embeds the Betterleaks library (module pinned in go.mod), loads its default
// rules plus extra_rules.toml, and makes no network call: the scan packages do
// none, and the validation and analysis packages are not imported.
//
// Three settings matter for a deny path, and a test pins each:
//
//   - the allow markers ("betterleaks:allow", "gitleaks:allow") are off, because
//     the input is untrusted and a marker next to a secret must not hide it;
//   - the decode depth is 3 and the host caps the input size, so decoding cannot
//     grow memory without a bound;
//   - the call takes the request context, which the library checks between rules,
//     but not in its keyword pass. So for a long text the slow rules go first
//     (see eagerRules).
//
// One DFA for all rules first looks for a match, and a text without one needs no
// scan by the library (see probe). For another text, the rules run on the standard
// regexp package. A DFA in front of it proves for most long texts that a rule has
// no match (see engine).
package betterleaks

import (
	"context"
	_ "embed"
	"encoding/binary"
	"errors"
	"regexp"
	"regexp/syntax"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"unicode"
	"unicode/utf8"
	"unsafe"

	blconfig "github.com/betterleaks/betterleaks/v2/config"
	"github.com/betterleaks/betterleaks/v2/report"
	blscan "github.com/betterleaks/betterleaks/v2/scan"
	"github.com/betterleaks/betterleaks/v2/sources"
	"github.com/jomcgi/homelab/projects/home-cluster/platform/substrate/egress-scan/detect"
)

// Name is the registered name of the detector.
const Name = "betterleaks"

// MaxDecodeDepth is the number of decoding passes (base64, hex, percent,
// Unicode) that the detector allows. Zero would turn decoding off.
const MaxDecodeDepth = 3

//go:embed extra_rules.toml
var extraRules string

func init() {
	detect.Register(Name, func(detect.Config) (detect.Detector, error) { return New() })
}

// New builds the detector. It loads the rules, compiles every regex up front
// and scans a warm-up text, so that the first request after start does not pay
// for the compile and the tokenizer inside its deadline (about 1 s in all).
func New() (detect.Detector, error) {
	cfg, err := blconfig.ParseTOMLString(extraRules, "")
	if err != nil {
		return nil, err
	}
	eager := map[string]any{}
	cache := &dfaCache{}
	a := &adapter{}
	var patterns []string // of the rules that can give a finding
	for _, r := range cfg.Rules {
		// A component alone gives no finding, and no input has a path.
		if r.Regex != "" && !r.SkipReport && r.Path == "" {
			patterns = append(patterns, r.Regex)
		}
		if slices.Contains(eagerRules, r.ID) && r.Regex != "" {
			compiled, err := newRule(r.Regex, cache)
			if err != nil {
				return nil, err
			}
			eager[r.Regex] = compiled
			a.eager = append(a.eager, compiled)
		}
	}
	a.s, err = blscan.New(cfg,
		blscan.WithMaxDecodeDepth(MaxDecodeDepth),
		// No signature: nothing in the input can ask the scanner to skip a line.
		blscan.WithAllowSignatures(),
		blscan.WithPrecompile(),
		withEngine(blscan.WithRegexEngine, eager, cache),
	)
	if err != nil {
		return nil, err
	}
	a.probe, err = newProbe(patterns, cache)
	if err != nil {
		return nil, err
	}
	_ = a.s.ScanString(warmUp)
	return a, nil
}

// warmUp makes every keyword group match once, so the lazy parts of the library
// (the tokenizer, the keyword matcher) are ready before the first request.
const warmUp = "token secret password key auth bearer credential authorization postgres://u:p@h/d curl -H"

// reportTag on a rule makes its findings class report: counted, never denied.
const reportTag = "egress:report"

func classOf(tags []string) detect.Class {
	for _, t := range tags {
		if t == reportTag {
			return detect.ClassReport
		}
	}
	return detect.ClassBlock
}

type adapter struct {
	s     *blscan.Scanner
	eager []*rule
	probe *probe
}

// whole yields the input as one fragment. sources.Reader cuts a stream into
// chunks of about 100,000 bytes and scans each alone, so a secret that crosses a
// cut is missed, and a body of padding decides where the cuts fall. The input
// is already capped by the host, so one fragment is bounded.
type whole struct{ text string }

func (w whole) Fragments(ctx context.Context, yield sources.FragmentsFunc) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return yield(sources.Fragment{Raw: w.text}, nil)
}

func (a *adapter) Name() string { return Name }

var errFound = errors.New("finding")

func (a *adapter) Detect(ctx context.Context, in detect.Input) ([]detect.Finding, error) {
	var found []detect.Finding
	text := string(in.Bytes)
	if clean, err := a.probe.clean(ctx, text); clean || err != nil {
		return nil, err
	}
	if len(text) >= minEagerText {
		defer func() {
			for _, r := range a.eager {
				r.known.forget(text)
			}
		}()
		for _, r := range a.eager {
			excluded, err := r.dfa.excludes(ctx, text)
			if err != nil {
				return nil, err
			}
			r.known.add(text, excluded)
		}
	}
	_, err := a.s.Scan(ctx, whole{text: text}, func(f report.Finding) error {
		// Only the rule ID and the class leave this function: not the match, not
		// the line.
		class := classOf(f.Tags)
		found = append(found, detect.Finding{RuleID: f.RuleID, Class: class, Start: detect.NoOffset, End: detect.NoOffset})
		if class == detect.ClassBlock {
			return errFound // the host denies on this one: stop
		}
		return nil // a report finding: keep looking for a block finding
	})
	for _, f := range found {
		if f.Class == detect.ClassBlock {
			return found, nil // a block finding is a verdict, whatever else happened
		}
	}
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return found, ctxErr
		}
		return found, errors.New("betterleaks scan failed")
	}
	return found, nil
}

// probe looks for the patterns of all rules at once, in a text and in the texts
// that the library decodes from it. Most texts have no match. Then the keyword
// pass of the library and the search of each rule are not necessary.
//
// The library decodes only inside a scan. So the probe has a scanner that decodes
// as the scanner of the rules does, with one rule in place of all of them. The
// probe is the regex of that rule.
type probe struct {
	*regexp.Regexp
	s     *blscan.Scanner
	dfa   *dfa
	known knownTexts
}

func newProbe(patterns []string, cache *dfaCache) (*probe, error) {
	const pattern = "()"
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, err
	}
	p := &probe{Regexp: re, dfa: &dfa{patterns: patterns, budget: probeMisses, cache: cache}}
	p.dfa.prepare()
	cfg := &blconfig.Config{Rules: []blconfig.Rule{
		{ID: "probe", Regex: pattern, ValueGroup: 1},
		// The keyword pass skips through a text when all keywords are rare. With
		// no keyword at all, it reads each byte.
		{ID: "rare", Regex: `\x00{3}`, Keywords: []string{"\x00\x00\x00"}},
	}}
	p.s, err = blscan.New(cfg,
		blscan.WithMaxDecodeDepth(MaxDecodeDepth),
		blscan.WithAllowSignatures(),
		blscan.WithPrecompile(),
		withEngine(blscan.WithRegexEngine, map[string]any{pattern: p}, cache),
	)
	if err != nil {
		return nil, err
	}
	return p, nil
}

// clean says that no rule has a match in text or in a text decoded from it. False
// says nothing. The error is that of the context.
func (p *probe) clean(ctx context.Context, text string) (bool, error) {
	excluded, err := p.dfa.excludes(ctx, text)
	if !excluded || err != nil {
		return false, err
	}
	p.known.add(text, true)
	defer p.known.forget(text)
	_, err = p.s.Scan(ctx, whole{text: text}, stopAtFinding)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return false, ctxErr
	}
	return err == nil, nil
}

// stopAtFinding makes Scan return an error when it has a finding.
func stopAtFinding(report.Finding) error { return errFound }

// FindAllStringSubmatchIndex returns the whole text as a match, because the
// library drops a match that touches no decoded part. The group is empty, so the
// library has no secret to hash.
func (p *probe) FindAllStringSubmatchIndex(s string, _ int) [][]int {
	excluded, ok := p.known.get(s)
	if !ok {
		excluded, _ = p.dfa.excludes(context.Background(), s)
	}
	if excluded {
		return nil
	}
	return [][]int{{0, len(s), 0, 0}}
}

// eagerRules search a whole text, and the common words of their keywords select
// them for most long texts. Detect runs their DFA before the library starts,
// because the DFA stops when the context ends and the keyword pass of the
// library does not. The library then gets the result and does not search again.
var eagerRules = []string{"generic-api-key", "octopus-deploy-api-key"}

const (
	// minEagerText is the shortest text for eagerRules. The keyword pass of a
	// shorter one takes less than a few milliseconds.
	minEagerText = 64 << 10
	// contextInterval is the number of bytes between two looks at the context.
	contextInterval = 32 << 10
	// minDFAText is the shortest text that uses the DFA of one rule. The standard
	// engine is fast enough below it.
	minDFAText = 1 << 10
	// maxDFABytes caps the states of all rules together (the pod has 256 MiB).
	// The states of all rules go away when they reach it.
	maxDFABytes = 24 << 20
	// contextMisses is the number of new transitions that count as one interval.
	contextMisses = 64
)

// missBudget is the number of new transitions after which a search gives up. A
// text that finds no known states then costs little more than the library alone.
type missBudget struct{ least, bytesPerMiss int }

func (b missBudget) of(s string) int { return b.least + len(s)/b.bytesPerMiss }

var (
	ruleMisses = missBudget{least: 256, bytesPerMiss: 32}
	// A new transition of the probe takes some microseconds. A first session of
	// 512 KiB needs about 2,000 of them, and the next one needs few.
	probeMisses = missBudget{least: 1024, bytesPerMiss: 256}
)

// withEngine gives a new engine to option, which is blscan.WithRegexEngine. The
// engine uses the regexes of eager for their patterns. The compiler infers the
// interface types E and R of the library from option, so this package needs no
// import of the regexp package of the library.
func withEngine[E interface {
	Compile(string) (R, error)
	Version() string
}, R, O any](option func(E) O, eager map[string]any, cache *dfaCache) O {
	return option(any(&engine[R]{eager: eager, cache: cache}).(E))
}

// engine is the standard regexp package with a DFA in front of the two searches
// that the scanner runs on a text. The standard package simulates an NFA there,
// and almost all of these searches find nothing. The DFA says only whether a
// match exists. When one does, or when the DFA gives up, the standard package
// does the search, so the matches are always its matches.
type engine[R any] struct {
	eager map[string]any // by pattern
	cache *dfaCache
}

func (e *engine[R]) Version() string { return "stdlib-dfa" }

func (e *engine[R]) Compile(pattern string) (R, error) {
	if compiled := e.eager[pattern]; compiled != nil {
		return compiled.(R), nil
	}
	compiled, err := newRule(pattern, e.cache)
	if err != nil {
		var none R
		return none, err
	}
	return any(compiled).(R), nil
}

type rule struct {
	*regexp.Regexp
	dfa   *dfa
	known knownTexts
}

// knownTexts holds the results of the DFA for the texts of the calls that run.
type knownTexts struct {
	mu    sync.Mutex
	texts []knownText
}

// knownText is a result of the DFA for a text that a call of Detect holds. The
// address identifies the text, which cannot change or go away during the call.
type knownText struct {
	data     *byte
	size     int
	excluded bool
}

func newRule(pattern string, cache *dfaCache) (*rule, error) {
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, err
	}
	parsed, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil {
		return nil, err
	}
	return &rule{Regexp: re, dfa: &dfa{patterns: []string{pattern}, literal: requiredLiteral(parsed), budget: ruleMisses, cache: cache}}, nil
}

// requiredLiteral returns the longest ASCII text that this walk finds in each
// match of re with the same case, or "".
func requiredLiteral(re *syntax.Regexp) string {
	switch re.Op {
	case syntax.OpLiteral:
		if re.Flags&syntax.FoldCase != 0 || slices.ContainsFunc(re.Rune, func(r rune) bool { return r >= utf8.RuneSelf }) {
			return ""
		}
		return string(re.Rune)
	case syntax.OpRepeat:
		if re.Min == 0 {
			return ""
		}
	case syntax.OpCapture, syntax.OpConcat, syntax.OpPlus:
	default:
		return ""
	}
	longest := ""
	for _, sub := range re.Sub {
		if literal := requiredLiteral(sub); len(literal) > len(longest) {
			longest = literal
		}
	}
	return longest
}

func (k *knownTexts) add(s string, excluded bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.texts = append(k.texts, knownText{unsafe.StringData(s), len(s), excluded})
}

func (k *knownTexts) forget(s string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.texts = slices.DeleteFunc(k.texts, func(t knownText) bool { return t.data == unsafe.StringData(s) })
}

func (k *knownTexts) get(s string) (excluded, ok bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, t := range k.texts {
		if t.data == unsafe.StringData(s) && t.size == len(s) {
			return t.excluded, true
		}
	}
	return false, false
}

// excludes says that the rule has no match in s. False says nothing.
func (r *rule) excludes(s string) bool {
	if len(s) >= minEagerText {
		if excluded, ok := r.known.get(s); ok {
			return excluded
		}
	}
	if len(s) < minDFAText && strings.Contains(s, r.dfa.literal) {
		return false
	}
	excluded, _ := r.dfa.excludes(context.Background(), s)
	return excluded
}

func (r *rule) FindAllStringIndex(s string, n int) [][]int {
	if r.excludes(s) {
		return nil
	}
	return r.Regexp.FindAllStringIndex(s, n)
}

func (r *rule) FindAllStringSubmatchIndex(s string, n int) [][]int {
	if r.excludes(s) {
		return nil
	}
	return r.Regexp.FindAllStringSubmatchIndex(s, n)
}

// dfaCache guards the building of the states of all rules and counts their size.
// Searches read the finished transitions without the lock.
type dfaCache struct {
	mu   sync.Mutex
	size int
	dfas []*dfa // the rules that have states
}

// dfa is a lazy DFA that searches for some patterns at once: a state is a set of
// NFA instructions, and a search builds the states that its text needs. It reads
// runes, as the standard package does, and groups the runes that no instruction
// tells apart.
type dfa struct {
	patterns []string
	literal  string // see requiredLiteral
	budget   missBudget
	cache    *dfaCache
	ready    atomic.Bool
	start    atomic.Pointer[dfaState]

	// These fields do not change after ready.
	prog    *syntax.Prog
	bounds  []rune  // the first rune of each range, sorted
	classOf []uint8 // the class of each range
	ascii   [utf8.RuneSelf]uint8
	sample  []rune   // a rune of each class, then -1 for the end of the text
	matches [][]bool // [instruction][class], nil if it reads no rune
	// A match can start at each position, so each state contains these
	// instructions, and dfaState.insts leaves them out.
	first      []uint32
	isFirst    []bool
	firstTests bool // one of them tests a position

	// cache.mu guards these fields.
	states map[string]*dfaState
	// firstSteps has the result of step for first, by the rune before the
	// position and the class.
	firstSteps map[firstStep]stepResult
	seen       []uint32 // the pass that last visited an instruction
	pass       uint32
	matched    bool // the closure reached a match
}

type firstStep struct {
	prev  rune
	class int
}

type stepResult struct {
	insts   []uint32
	matched bool
}

type dfaState struct {
	// bytes repeats next for each ASCII byte, so that a search needs one load for
	// most bytes. All other entries are unknown.
	bytes [256]atomic.Pointer[dfaState]
	// next has one entry for each class and one for the end of the text. It is
	// nil until a search needs it.
	next []atomic.Pointer[dfaState]
	// insts are the instructions that read a rune or test a position, sorted,
	// without those of dfa.first.
	insts []uint32
	// prev stands for the rune before the position: -1, a newline, a word
	// character or another one.
	prev rune
}

// unknown stands for a transition in dfaState.bytes that a search must look up in
// next. It leads only to itself, so a search can take some steps before it looks.
var unknown = func() *dfaState {
	state := &dfaState{}
	state.forgetBytes(state)
	return state
}()

func (s *dfaState) forgetBytes(unknown *dfaState) {
	for b := range s.bytes {
		s.bytes[b].Store(unknown)
	}
}

// excludes says that no pattern has a match in s. False says nothing. The
// error is that of the context.
func (d *dfa) excludes(ctx context.Context, s string) (bool, error) {
	if !strings.Contains(s, d.literal) {
		return true, nil
	}
	if !d.ready.Load() {
		d.prepare()
	}
	if d.prog == nil {
		return false, nil
	}
	state := d.start.Load()
	if state == nil {
		if state = d.build(nil, 0); state == nil {
			return false, nil
		}
	}
	unknown := unknown // a register in the loop, not a global
	misses := d.budget.of(s)
	for i := 0; i < len(s); {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		for stop := min(i+contextInterval, len(s)); i < stop; {
			for ; i+8 <= stop; i += 8 {
				b := s[i : i+8]
				next := state.bytes[b[0]].Load()
				next = next.bytes[b[1]].Load()
				next = next.bytes[b[2]].Load()
				next = next.bytes[b[3]].Load()
				next = next.bytes[b[4]].Load()
				next = next.bytes[b[5]].Load()
				next = next.bytes[b[6]].Load()
				next = next.bytes[b[7]].Load()
				if next == unknown {
					break
				}
				state = next
			}
			for i < stop {
				next := state.bytes[s[i]].Load()
				if next == unknown {
					break
				}
				state = next
				i++
			}
			if i == stop {
				break
			}
			var class uint8
			if b := s[i]; b < utf8.RuneSelf {
				class = d.ascii[b]
				i++
			} else {
				r, size := utf8.DecodeRuneInString(s[i:])
				class = d.class(r)
				i += size
			}
			next := state.next[class].Load()
			if next == nil {
				if misses--; misses < 0 {
					return false, nil
				}
				if misses%contextMisses == 0 {
					if err := ctx.Err(); err != nil {
						return false, err
					}
				}
				if next = d.build(state, int(class)); next == nil {
					return false, nil
				}
			}
			state = next
		}
	}
	end := len(d.sample) - 1
	return state.next[end].Load() != nil || d.build(state, end) != nil, nil
}

func (d *dfa) class(r rune) uint8 {
	i, found := slices.BinarySearch(d.bounds, r)
	if !found {
		i--
	}
	return d.classOf[i]
}

// prepare compiles the program and the rune classes at the first search.
// Patterns with too many classes get no program and no DFA.
func (d *dfa) prepare() {
	d.cache.mu.Lock()
	defer d.cache.mu.Unlock()
	if d.ready.Load() {
		return
	}
	defer d.ready.Store(true)
	union := &syntax.Regexp{Op: syntax.OpAlternate}
	for _, pattern := range d.patterns {
		parsed, err := syntax.Parse(pattern, syntax.Perl)
		if err != nil {
			return
		}
		union.Sub = append(union.Sub, parsed)
	}
	prog, err := syntax.Compile(union.Simplify())
	if err != nil {
		return
	}

	// Each range between two bounds is the same for all instructions and for
	// the position tests, which know word characters and the newline.
	bounds := []rune{0, '\n', '\n' + 1, '0', '9' + 1, 'A', 'Z' + 1, '_', '_' + 1, 'a', 'z' + 1}
	var readers []*syntax.Inst // one instruction for each different rune set
	reader := make([]int, len(prog.Inst))
	index := map[string]int{}
	for pc := range prog.Inst {
		inst := &prog.Inst[pc]
		reader[pc] = -1
		switch inst.Op {
		case syntax.InstRune, syntax.InstRune1, syntax.InstRuneAny, syntax.InstRuneAnyNotNL:
		default:
			continue
		}
		fold := len(inst.Rune) == 1 && syntax.Flags(inst.Arg)&syntax.FoldCase != 0
		key := string(inst.Rune)
		if fold {
			key += "/i"
		}
		id, ok := index[key]
		if !ok {
			id = len(readers)
			index[key] = id
			readers = append(readers, inst)
			if len(inst.Rune) == 1 {
				first := inst.Rune[0]
				bounds = append(bounds, first, first+1)
				for r := unicode.SimpleFold(first); fold && r != first; r = unicode.SimpleFold(r) {
					bounds = append(bounds, r, r+1)
				}
			}
			for i := 0; i+1 < len(inst.Rune); i += 2 {
				bounds = append(bounds, inst.Rune[i], inst.Rune[i+1]+1)
			}
		}
		reader[pc] = id
	}
	slices.Sort(bounds)
	bounds = slices.Compact(bounds)

	// Ranges that all instructions treat alike share a class.
	classOf := make([]uint8, len(bounds))
	matches := make([][]bool, len(readers))
	var sample []rune
	classes := map[string]int{}
	signature := make([]byte, len(readers)+1)
	for i, r := range bounds {
		for id, inst := range readers {
			signature[id] = 0
			if inst.MatchRune(r) {
				signature[id] = 1
			}
		}
		signature[len(readers)] = byte(runeKind(r))
		class, ok := classes[string(signature)]
		if !ok {
			class = len(sample)
			if class > 255 {
				return
			}
			classes[string(signature)] = class
			sample = append(sample, r)
			for id := range readers {
				matches[id] = append(matches[id], signature[id] == 1)
			}
		}
		classOf[i] = uint8(class)
	}
	d.bounds, d.classOf, d.sample = bounds, classOf, append(sample, -1)
	for b := range d.ascii {
		d.ascii[b] = d.class(rune(b))
	}
	d.matches = make([][]bool, len(prog.Inst))
	for pc, id := range reader {
		if id >= 0 {
			d.matches[pc] = matches[id]
		}
	}
	d.seen = make([]uint32, len(prog.Inst))
	d.prog = prog
	d.firstSteps = map[firstStep]stepResult{}
	d.newPass()
	d.first = d.follow(nil, uint32(prog.Start))
	if d.matched {
		d.prog = nil // a pattern matches each text
		return
	}
	d.isFirst = make([]bool, len(prog.Inst))
	for _, pc := range d.first {
		d.isFirst[pc] = true
	}
	d.firstTests = slices.ContainsFunc(d.first, d.isTest)
}

// isTest says that the instruction tests a position and reads no rune.
func (d *dfa) isTest(pc uint32) bool { return d.prog.Inst[pc].Op == syntax.InstEmptyWidth }

// runeKind reduces a rune to what a position test can see of it.
func runeKind(r rune) rune {
	switch {
	case r == '\n':
		return '\n'
	case syntax.IsWordChar(r):
		return 'a'
	}
	return ' '
}

// step returns the instructions after insts read a rune of the class behind the
// rune prev. It sets matched when a pattern matches between the two runes or
// after the second one.
func (d *dfa) step(insts []uint32, prev rune, class int) []uint32 {
	d.matched = false
	// Pass the position tests that hold between the two runes. Each can lead to
	// more instructions of the same position.
	now := slices.Clone(insts)
	d.newPass()
	for _, pc := range now {
		d.seen[pc] = d.pass
	}
	holds := syntax.EmptyOpContext(prev, d.sample[class])
	for i := 0; i < len(now); i++ {
		inst := &d.prog.Inst[now[i]]
		if inst.Op == syntax.InstEmptyWidth && syntax.EmptyOp(inst.Arg)&^holds == 0 {
			now = d.follow(now, inst.Out)
		}
	}
	d.newPass()
	var next []uint32
	if d.sample[class] >= 0 {
		for _, pc := range now {
			if m := d.matches[pc]; m != nil && m[class] {
				next = d.follow(next, d.prog.Inst[pc].Out)
			}
		}
	}
	return next
}

// build returns the state after from reads a rune of the class, and the start
// state when from is nil. It returns nil when a pattern matches there or when
// the cache was full.
func (d *dfa) build(from *dfaState, class int) *dfaState {
	d.cache.mu.Lock()
	defer d.cache.mu.Unlock()
	link, prev := &d.start, rune(-1)
	if from != nil {
		link = &from.next[class]
	}
	if state := link.Load(); state != nil {
		return state // another search was first
	}

	var insts []uint32
	if from != nil {
		at := firstStep{from.prev, class}
		first, ok := d.firstSteps[at]
		if !ok {
			first.insts = d.step(d.first, from.prev, class)
			first.matched = d.matched
			first.insts = slices.DeleteFunc(first.insts, func(pc uint32) bool { return d.isFirst[pc] })
			d.firstSteps[at] = first
		}
		insts = d.step(from.insts, from.prev, class)
		if d.matched || first.matched {
			return nil
		}
		insts = slices.DeleteFunc(insts, func(pc uint32) bool { return d.isFirst[pc] })
		for _, pc := range first.insts {
			if d.seen[pc] != d.pass {
				insts = append(insts, pc)
			}
		}
		if d.sample[class] >= 0 {
			prev = runeKind(d.sample[class])
		}
	}
	slices.Sort(insts)
	if !d.firstTests && !slices.ContainsFunc(insts, d.isTest) {
		prev = ' ' // no test looks at it
	}

	key := make([]byte, 0, 4*len(insts)+4)
	key = binary.LittleEndian.AppendUint32(key, uint32(prev))
	for _, pc := range insts {
		key = binary.LittleEndian.AppendUint32(key, pc)
	}
	state := d.states[string(key)]
	if state == nil {
		size := int(unsafe.Sizeof(dfaState{})) + 8*len(d.sample) + 2*len(key) + 128
		if d.cache.size+size > maxDFABytes {
			d.cache.clear()
			return nil
		}
		d.cache.size += size
		if d.states == nil {
			d.states = map[string]*dfaState{}
			d.cache.dfas = append(d.cache.dfas, d)
		}
		state = &dfaState{next: make([]atomic.Pointer[dfaState], len(d.sample)), insts: slices.Clip(insts), prev: prev}
		state.forgetBytes(unknown)
		d.states[string(key)] = state
	}
	if from != nil {
		for b, c := range d.ascii {
			if int(c) == class {
				from.bytes[b].Store(state)
			}
		}
	}
	link.Store(state)
	return state
}

// clear drops all states. A search that runs keeps its own until it ends.
func (c *dfaCache) clear() {
	for _, d := range c.dfas {
		d.states = nil
		d.start.Store(nil)
	}
	c.dfas, c.size = nil, 0
}

func (d *dfa) newPass() {
	d.pass++
	if d.pass == 0 {
		clear(d.seen)
		d.pass = 1
	}
}

// follow appends the instructions that pc reaches without a rune or a test.
func (d *dfa) follow(insts []uint32, pc uint32) []uint32 {
	for d.seen[pc] != d.pass {
		d.seen[pc] = d.pass
		inst := &d.prog.Inst[pc]
		switch inst.Op {
		case syntax.InstAlt, syntax.InstAltMatch:
			insts = d.follow(insts, inst.Out)
			pc = inst.Arg
		case syntax.InstCapture, syntax.InstNop:
			pc = inst.Out
		case syntax.InstMatch:
			d.matched = true
		case syntax.InstFail:
		default:
			return append(insts, pc)
		}
	}
	return insts
}
