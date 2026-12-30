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
// The rules run on the standard regexp package. A DFA in front of it proves for
// most long texts that a rule has no match (see engine).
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
	eager := map[string]*rule{}
	cache := &dfaCache{}
	a := &adapter{}
	for _, r := range cfg.Rules {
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
	if len(text) >= minEagerText {
		defer func() {
			for _, r := range a.eager {
				r.forget(text)
			}
		}()
		for _, r := range a.eager {
			excluded, err := r.dfa.excludes(ctx, text)
			if err != nil {
				return nil, err
			}
			r.remember(text, excluded)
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
	// minDFAText is the shortest text that uses the DFA. The standard engine is
	// fast enough below it.
	minDFAText = 1 << 10
	// maxDFABytes caps the states of all rules together (the pod has 256 MiB).
	// The states of all rules go away when they reach it.
	maxDFABytes = 24 << 20
	// A search stops after len(text)/dfaMissRatio + dfaMinMisses new
	// transitions. A text that finds no known states then costs little more
	// than the standard engine alone.
	dfaMissRatio = 32
	dfaMinMisses = 256
)

// withEngine gives a new engine to option, which is blscan.WithRegexEngine. The
// engine uses the rules of eager for their patterns. The compiler infers the
// interface types E and R of the library from option, so this package needs no
// import of the regexp package of the library.
func withEngine[E interface {
	Compile(string) (R, error)
	Version() string
}, R, O any](option func(E) O, eager map[string]*rule, cache *dfaCache) O {
	return option(any(&engine[R]{eager: eager, cache: cache}).(E))
}

// engine is the standard regexp package with a DFA in front of the two searches
// that the scanner runs on a text. The standard package simulates an NFA there,
// and almost all of these searches find nothing. The DFA says only whether a
// match exists. When one does, or when the DFA gives up, the standard package
// does the search, so the matches are always its matches.
type engine[R any] struct {
	eager map[string]*rule // by pattern
	cache *dfaCache
}

func (e *engine[R]) Version() string { return "stdlib-dfa" }

func (e *engine[R]) Compile(pattern string) (R, error) {
	compiled := e.eager[pattern]
	if compiled == nil {
		var err error
		if compiled, err = newRule(pattern, e.cache); err != nil {
			var none R
			return none, err
		}
	}
	return any(compiled).(R), nil
}

type rule struct {
	*regexp.Regexp
	dfa dfa

	mu    sync.Mutex
	known []knownText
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
	return &rule{Regexp: re, dfa: dfa{pattern: pattern, literal: requiredLiteral(parsed), cache: cache}}, nil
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

func (r *rule) remember(s string, excluded bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.known = append(r.known, knownText{unsafe.StringData(s), len(s), excluded})
}

func (r *rule) forget(s string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.known = slices.DeleteFunc(r.known, func(k knownText) bool { return k.data == unsafe.StringData(s) })
}

// excludes says that the rule has no match in s. False says nothing.
func (r *rule) excludes(s string) bool {
	if len(s) >= minEagerText {
		r.mu.Lock()
		for _, k := range r.known {
			if k.data == unsafe.StringData(s) && k.size == len(s) {
				r.mu.Unlock()
				return k.excluded
			}
		}
		r.mu.Unlock()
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

// dfa is a lazy DFA for one pattern: a state is a set of NFA instructions, and a
// search builds the states that its text needs. It reads runes, as the standard
// package does, and groups the runes that no instruction tells apart.
type dfa struct {
	pattern string
	literal string // see requiredLiteral
	cache   *dfaCache
	ready   atomic.Bool
	start   atomic.Pointer[dfaState]

	// These fields do not change after ready.
	prog    *syntax.Prog
	bounds  []rune  // the first rune of each range, sorted
	classOf []uint8 // the class of each range
	ascii   [utf8.RuneSelf]uint8
	sample  []rune   // a rune of each class, then -1 for the end of the text
	matches [][]bool // [instruction][class], nil if it reads no rune

	// cache.mu guards these fields.
	states  map[string]*dfaState
	seen    []uint32 // the pass that last visited an instruction
	pass    uint32
	matched bool // the closure reached a match
}

type dfaState struct {
	// bytes repeats next for each ASCII byte, so that a search needs one load for
	// most bytes. All other entries are unknown.
	bytes [256]atomic.Pointer[dfaState]
	// next has one entry for each class and one for the end of the text. It is
	// nil until a search needs it.
	next []atomic.Pointer[dfaState]
	// insts are the instructions that read a rune or test a position, sorted.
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

// excludes says that the pattern has no match in s. False says nothing. The
// error is that of the context.
func (d *dfa) excludes(ctx context.Context, s string) (bool, error) {
	if !strings.Contains(s, d.literal) {
		return true, nil
	}
	if len(s) < minDFAText {
		return false, nil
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
	misses := len(s)/dfaMissRatio + dfaMinMisses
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

// prepare compiles the program and the rune classes at the first search. A
// pattern with too many classes gets no program and no DFA.
func (d *dfa) prepare() {
	d.cache.mu.Lock()
	defer d.cache.mu.Unlock()
	if d.ready.Load() {
		return
	}
	defer d.ready.Store(true)
	parsed, err := syntax.Parse(d.pattern, syntax.Perl)
	if err != nil {
		return
	}
	prog, err := syntax.Compile(parsed.Simplify())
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
}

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

// build returns the state after from reads a rune of the class, and the start
// state when from is nil. It returns nil when the pattern matches there or when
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

	d.matched = false
	var insts []uint32
	if from == nil {
		d.newPass()
	} else {
		// Pass the position tests that hold between the two runes. Each can
		// lead to more instructions of the same position.
		now := slices.Clone(from.insts)
		d.newPass()
		for _, pc := range now {
			d.seen[pc] = d.pass
		}
		holds := syntax.EmptyOpContext(from.prev, d.sample[class])
		for i := 0; i < len(now); i++ {
			inst := &d.prog.Inst[now[i]]
			if inst.Op == syntax.InstEmptyWidth && syntax.EmptyOp(inst.Arg)&^holds == 0 {
				now = d.follow(now, inst.Out)
			}
		}
		if d.matched {
			return nil
		}
		d.newPass()
		if d.sample[class] >= 0 {
			for _, pc := range now {
				if m := d.matches[pc]; m != nil && m[class] {
					insts = d.follow(insts, d.prog.Inst[pc].Out)
				}
			}
			prev = runeKind(d.sample[class])
		}
	}
	// A match can start at each position.
	insts = d.follow(insts, uint32(d.prog.Start))
	if d.matched {
		return nil
	}
	slices.Sort(insts)
	if !slices.ContainsFunc(insts, func(pc uint32) bool { return d.prog.Inst[pc].Op == syntax.InstEmptyWidth }) {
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
