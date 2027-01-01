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
//   - the detector checks the request context during the DFA search and the
//     library checks it between rules.
//
// A lazy DFA searches for all content rules at once. Only a proof that none
// can match the raw or decoded text lets Detect skip the full Betterleaks scan.
package betterleaks

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/binary"
	"errors"
	"math/bits"
	"regexp/syntax"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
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
	var patterns []string // of the rules that can give a finding
	for _, r := range cfg.Rules {
		// A component alone gives no finding, and no input has a path.
		if r.Regex != "" && !r.SkipReport && r.Path == "" {
			patterns = append(patterns, r.Regex)
		}
	}
	s, err := blscan.New(cfg,
		blscan.WithMaxDecodeDepth(MaxDecodeDepth),
		// No signature: nothing in the input can ask the scanner to skip a line.
		blscan.WithAllowSignatures(),
		blscan.WithPrecompile(),
	)
	if err != nil {
		return nil, err
	}
	probe := new(dfa)
	probe.prepare(patterns)
	_ = s.ScanString(warmUp)
	return &adapter{s: s, probe: probe}, nil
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
	probe *dfa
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
	if clean, err := a.probe.clean(ctx, in.Bytes); clean || err != nil {
		return nil, err
	}
	var found []detect.Finding
	_, err := a.s.Scan(ctx, whole{text: in.Text()}, func(f report.Finding) error {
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

// clean handles text with no encoding or only independent Unicode escapes.
// For any other encoding the library runs all three decoding passes itself.
func (d *dfa) clean(ctx context.Context, text []byte) (bool, error) {
	if err := ended(ctx); err != nil {
		return false, err
	}
	buf := escapeBuffers.Get().(*[]escape)
	escapes, ok := onlyEscapes(text, (*buf)[:0])
	var clean bool
	var err error
	if ok {
		clean, err = d.excludesDecoded(ctx, text, escapes)
	}
	clear(escapes)
	*buf = escapes[:0]
	escapeBuffers.Put(buf)
	if err == nil {
		err = ended(ctx)
	}
	return clean, err
}

// escape is a Unicode escape in a text and the character that it stands for.
type escape struct {
	start, end int32
	char       rune
}

var escapeBuffers = sync.Pool{New: func() any { return new([]escape) }}

const (
	minBase64Run = 16 // the library decodes no shorter run
	minHexRun    = 32
	notDigit     = 0xff
)

// base64Digits and hexDigits have the value of each digit, and notDigit for all
// other bytes. The first has the digits of the standard and the URL alphabet.
var base64Digits, hexDigits = func() (b64, hex [256]byte) {
	for i := range b64 {
		b64[i], hex[i] = notDigit, notDigit
	}
	for i, c := range "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/" {
		b64[c] = byte(i)
	}
	b64['-'], b64['_'] = 62, 63
	for i, c := range "0123456789abcdef" {
		hex[c] = byte(i)
	}
	for i, c := range "ABCDEF" {
		hex[c] = byte(10 + i)
	}
	return b64, hex
}()

// onlyEscapes says that Unicode escapes are all that the library decodes in text,
// and that it finds nothing more to decode in the result. It returns the escapes
// in their order. False says nothing.
//
// The library decodes \uXXXX and \\uXXXX, %XX, U+XXXX, and long runs of Base64 or
// hex digits. Here text has only the first two, and each stands for a character
// that is in no encoding. Such a character joins nothing around it, so the decoded
// text has only encodings that text has too, and those are gone. This follows the
// decoder of the library version in go.mod (internal/codec): compare the two when
// the version changes.
func onlyEscapes(text []byte, escapes []escape) ([]escape, bool) {
	for rest := text; ; {
		i := bytes.IndexByte(rest, '%')
		if i < 0 {
			break
		}
		rest = rest[i+1:]
		if len(rest) >= 2 && hexDigits[rest[0]] != notDigit && hexDigits[rest[1]] != notDigit {
			return escapes, false
		}
	}
	for rest := text; ; {
		i := bytes.Index(rest, []byte("U+"))
		if i < 0 {
			break
		}
		rest = rest[i+2:]
		if _, isHex := hex4(rest); isHex {
			return escapes, false
		}
	}
	if hasEncodedRun(text) {
		return escapes, false
	}
	for at := 0; ; {
		i := bytes.IndexByte(text[at:], '\\')
		if i < 0 {
			return escapes, true
		}
		at += i
		marker := at + 1 // of the u
		if marker < len(text) && text[marker] == '\\' {
			marker++
		}
		if marker == len(text) || text[marker]|0x20 != 'u' {
			at++
			continue
		}
		char, isHex := hex4(text[marker+1:])
		if !isHex {
			at++
			continue
		}
		end := marker + 5
		if char < utf8.RuneSelf && (base64Digits[char] != notDigit || strings.ContainsRune(`=%\`, char)) {
			return escapes, false
		}
		if marker == at+2 && end == len(text) {
			return escapes, false // the library reads this one in two ways
		}
		escapes = append(escapes, escape{int32(at), int32(end), char})
		at = end
	}
}

// hex4 reads the four hex digits at the start of s.
func hex4(s []byte) (value rune, ok bool) {
	if len(s) < 4 {
		return 0, false
	}
	for i := range 4 {
		digit := hexDigits[s[i]]
		if digit == notDigit {
			return 0, false
		}
		value = value<<4 | rune(digit)
	}
	return value, true
}

// A run that could decode as text needs the full scanner. Betterleaks
// requires at least 16 digits for Base64 and 32 for hex. All four Base64
// variants must produce printable bytes from the first complete quartet.
func hasEncodedRun(text []byte) bool {
	const (
		ones  = 0x0101010101010101
		highs = 0x80 * ones
		tail  = minBase64Run - 8
	)
	for i := 0; ; {
		// A delimiter rules out every start between i and the delimiter.
		// Check the last eight bytes for values below '+' or outside ASCII.
		// Set each high bit first so the subtraction cannot borrow across bytes.
		for {
			if uint(i+minBase64Run) > uint(len(text)) {
				return false
			}
			word := binary.LittleEndian.Uint64(text[i+tail : i+minBase64Run])
			delims := (^((word | highs) - '+'*ones) | word) & highs
			if delims == 0 {
				break
			}
			// In little-endian order, Len64/8 counts through the last marked byte.
			i += tail + bits.Len64(delims)/8
		}
		j := i + minBase64Run - 1
		for j >= i && base64Digits[text[j]] != notDigit {
			j--
		}
		if j >= i {
			i = j + 1
			continue
		}
		// An escape can move the start of a run.
		if i > 0 && text[i-1] == '\\' && text[i]|0x20 == 'u' {
			return true
		}
		end := i + minBase64Run
		for end < len(text) && base64Digits[text[end]] != notDigit {
			end++
		}
		if end-i >= minHexRun && hexDigits[text[i]] != notDigit && hexDigits[text[i+1]] != notDigit {
			return true
		}
		a, b := base64Digits[text[i]], base64Digits[text[i+1]]
		c, d := base64Digits[text[i+2]], base64Digits[text[i+3]]
		if isText(a<<2|b>>4) && isText(b<<4|c>>2) && isText(c<<6|d) {
			return true
		}
		i = end
	}
}

// isText follows the printable ASCII range in Betterleaks internal/codec.
func isText(b byte) bool { return 0x08 < b && b < 0x7f }

const (
	// contextInterval is the number of bytes between two looks at the context.
	contextInterval = 32 << 10
	// Bound the state cache in the 256 MiB scanner pod.
	maxDFABytes = 24 << 20
	// contextMisses is the number of new transitions that count as one interval.
	contextMisses = 64
)

// dfa is a lazy DFA that searches for some patterns at once: a state is a set of
// NFA instructions, and a search builds the states that its text needs. It reads
// runes, as the standard package does, and groups the runes that no instruction
// tells apart.
type dfa struct {
	start atomic.Pointer[dfaState]

	// These fields do not change after prepare.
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

	// mu protects construction. Readers only load published transitions.
	mu         sync.Mutex
	size       int
	work       []uint32
	out        []uint32
	key        []byte
	states     map[string]*dfaState
	freeStates []dfaState
	freeLinks  []atomic.Pointer[dfaState]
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
	// bytes repeats next for each nonzero ASCII byte. Slot zero stays unknown.
	bytes [utf8.RuneSelf]atomic.Pointer[dfaState]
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

// byteSlot sends non-ASCII bytes and NUL to the same unknown transition.
// The slow path reads the original byte and decodes a rune if needed.
var byteSlot = func() (slot [256]byte) {
	for b := range utf8.RuneSelf {
		slot[b] = byte(b)
	}
	return slot
}()

func (s *dfaState) stepByte(b byte) *dfaState {
	return s.bytes[byteSlot[b]&0x7f].Load()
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

// excludesDecoded says that no pattern has a match in s, nor in s with a character
// in place of each escape. False says nothing. The error is that of the context.
//
// The two texts differ only at the escapes. Some characters after one, the two
// searches are in the same state again, and then one search serves both texts.
func (d *dfa) excludesDecoded(ctx context.Context, s []byte, escapes []escape) (bool, error) {
	if d.prog == nil {
		return false, nil
	}
	// Limit work on unfamiliar input. Once the budget runs out the
	// library takes over, exactly as it does for a possible match.
	q := &search{ctx: ctx, misses: 1024 + len(s)/256}
	if len(escapes) > 0 {
		q.misses *= 2
	}
	raw := d.begin()
	decoded := raw
	at := 0
	for _, e := range escapes {
		raw, decoded = d.runBoth(q, raw, decoded, s[at:e.start])
		raw = d.run(q, raw, s[e.start:e.end])
		decoded = d.run(q, decoded, []byte(string(e.char)))
		if raw == nil || decoded == nil {
			return false, q.err
		}
		at = int(e.end)
	}
	raw, decoded = d.runBoth(q, raw, decoded, s[at:])
	return d.ends(raw) && d.ends(decoded), q.err
}

// runBoth is run from two states.
func (d *dfa) runBoth(q *search, a, b *dfaState, s []byte) (*dfaState, *dfaState) {
	const step = 16
	for a != b && len(s) > 0 {
		n := min(step, len(s))
		for n < len(s) && !utf8.RuneStart(s[n]) {
			n++
		}
		a, b = d.run(q, a, s[:n]), d.run(q, b, s[:n])
		if a == nil || b == nil {
			return nil, nil
		}
		s = s[n:]
	}
	if len(s) > 0 {
		a = d.run(q, a, s)
		b = a
	}
	return a, b
}

// search is the work that a search can still do.
type search struct {
	ctx    context.Context
	err    error // of ctx
	misses int   // new transitions
	bytes  int   // before the next look at ctx
}

// ended is ctx.Err, but it also reads the clock. The timer of a context can be more
// than 1 ms late, which is a large part of a scan.
func ended(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
		return context.DeadlineExceeded
	}
	return nil
}

// begin returns the state at the start of a text, or nil when a search cannot run.
func (d *dfa) begin() *dfaState {
	if state := d.start.Load(); state != nil {
		return state
	}
	return d.build(nil, 0)
}

// ends says that no pattern matches when the text ends in state.
func (d *dfa) ends(state *dfaState) bool {
	end := len(d.sample) - 1
	return state != nil && (state.next[end].Load() != nil || d.build(state, end) != nil)
}

// run returns the state after s. It returns nil when state is nil, when a pattern
// matches, and when the search must stop.
func (d *dfa) run(q *search, state *dfaState, s []byte) *dfaState {
	if state == nil {
		return nil
	}
	unknown := unknown // a register in the loop, not a global
	for i := 0; i < len(s); {
		if q.bytes <= 0 {
			if q.err = ended(q.ctx); q.err != nil {
				return nil
			}
			q.bytes = contextInterval
		}
		stop := min(i+q.bytes, len(s))
		q.bytes -= stop - i
		for i < stop {
			// Once a byte leads to unknown, the rest of the batch stays there.
			// Replay the batch one byte at a time to find that byte.
			for ; i+8 <= stop; i += 8 {
				b := s[i : i+8]
				next := state.stepByte(b[0])
				next = next.stepByte(b[1])
				next = next.stepByte(b[2])
				next = next.stepByte(b[3])
				next = next.stepByte(b[4])
				next = next.stepByte(b[5])
				next = next.stepByte(b[6])
				next = next.stepByte(b[7])
				if next == unknown {
					break
				}
				state = next
			}
			for i < stop && s[i] < utf8.RuneSelf {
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
				r, size := utf8.DecodeRune(s[i:])
				class = d.class(r)
				i += size
			}
			next := state.next[class].Load()
			if next == nil {
				if q.misses--; q.misses < 0 {
					return nil
				}
				if q.misses%contextMisses == 0 {
					if q.err = ended(q.ctx); q.err != nil {
						return nil
					}
				}
				if next = d.build(state, int(class)); next == nil {
					return nil
				}
			}
			state = next
		}
	}
	return state
}

func (d *dfa) class(r rune) uint8 {
	i, found := slices.BinarySearch(d.bounds, r)
	if !found {
		i--
	}
	return d.classOf[i]
}

// prepare compiles the program and the rune classes before the first search.
// Patterns with too many classes get no program and no DFA.
func (d *dfa) prepare(patterns []string) {
	union := &syntax.Regexp{Op: syntax.OpAlternate}
	for _, pattern := range patterns {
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
		// Keep every range endpoint distinct, including surrogate values
		// that conversion to a UTF-8 string would replace with U+FFFD.
		var encoded []byte
		for _, r := range inst.Rune {
			encoded = binary.LittleEndian.AppendUint32(encoded, uint32(r))
		}
		if fold {
			encoded = append(encoded, 1)
		}
		key := string(encoded)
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
	now := append(d.work[:0], insts...)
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
	d.work = now
	// build copies the result before publishing it or saving it in firstSteps.
	next := d.out[:0]
	if d.sample[class] >= 0 {
		for _, pc := range now {
			if m := d.matches[pc]; m != nil && m[class] {
				next = d.follow(next, d.prog.Inst[pc].Out)
			}
		}
	}
	d.out = next
	return next
}

// build returns the state after from reads a rune of the class, and the start
// state when from is nil. It returns nil when a pattern matches there or when
// the cache was full.
func (d *dfa) build(from *dfaState, class int) *dfaState {
	d.mu.Lock()
	defer d.mu.Unlock()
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
			first.insts = slices.Clone(first.insts)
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

	key := d.key[:0]
	key = binary.LittleEndian.AppendUint32(key, uint32(prev))
	for _, pc := range insts {
		key = binary.LittleEndian.AppendUint32(key, pc)
	}
	d.key = key
	state := d.states[string(key)]
	if state == nil {
		const batch = 128
		size := 2*len(key) + 128 // instructions, map key and overhead
		if len(d.freeStates) == 0 {
			size += batch * (int(unsafe.Sizeof(dfaState{})) + 8*len(d.sample))
		}
		if d.size+size > maxDFABytes {
			d.states, d.freeStates, d.freeLinks = nil, nil, nil
			d.start.Store(nil)
			d.size = 0
			return nil
		}
		d.size += size
		if d.states == nil {
			// The combined program reaches thousands of states on long
			// requests. Avoid splitting and rehashing its tables mid-scan.
			d.states = make(map[string]*dfaState, 4096)
		}
		// Allocate the combined program's transition tables in batches. This
		// keeps adjacent states close and avoids two allocations on every miss.
		if len(d.freeStates) == 0 {
			d.freeStates = make([]dfaState, batch)
			d.freeLinks = make([]atomic.Pointer[dfaState], batch*len(d.sample))
		}
		state, d.freeStates = &d.freeStates[0], d.freeStates[1:]
		state.next, d.freeLinks = d.freeLinks[:len(d.sample)], d.freeLinks[len(d.sample):]
		state.insts, state.prev = slices.Clone(insts), prev
		state.forgetBytes(unknown)
		d.states[string(key)] = state
	}
	if from != nil {
		for b, c := range d.ascii {
			if b != 0 && int(c) == class {
				from.bytes[b].Store(state)
			}
		}
	}
	link.Store(state)
	return state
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
