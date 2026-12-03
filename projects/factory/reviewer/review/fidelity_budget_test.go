package review

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bazelbuild/buildtools/build"
	"github.com/jomcgi/homelab/projects/factory/connector/github"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

// Memory bounds of one audit, asserted for inputs that stay inside the
// allowance and for inputs that spend it. The reviewer's limit is 256Mi and
// audits run one at a time (fidelityGate).
const (
	maxAuditLive  = 8 << 20  // heap the audit's result keeps
	maxAuditTotal = 32 << 20 // heap the audit allocates in total, freed or not
)

// mustAudit audits two snapshots that are inside every budget.
func mustAudit(t *testing.T, base, head map[string][]byte) []Delta {
	t.Helper()
	got, err := FidelityAudit(base, head)
	if err != nil {
		t.Fatalf("FidelityAudit: %v", err)
	}
	return got
}

// targetsOf reads a BUILD file with a fresh allowance.
func targetsOf(text string) (targets map[string]map[string]string, ok, over bool) {
	b := newAuditBudget()
	targets, ok = b.tlcTargets(text)
	return targets, ok, b.spent
}

// measureHeap runs f and returns the heap it allocated in total and the heap
// its result still holds after a collection.
func measureHeap[T any](f func() T) (result T, total, live uint64) {
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	result = f()
	runtime.ReadMemStats(&after)
	total = after.TotalAlloc - before.TotalAlloc
	runtime.GC()
	runtime.ReadMemStats(&after)
	if after.HeapAlloc > before.HeapAlloc {
		live = after.HeapAlloc - before.HeapAlloc
	}
	runtime.KeepAlive(result)
	return result, total, live
}

func quietLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func observedBlocks(h *harness, reason string) float64 {
	return testutil.ToFloat64(h.m.ObservedBlocks.WithLabelValues("homelab", "fidelity", reason))
}

// name62 is a short distinct name for i.
func name62(i int) string {
	const digits = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_"
	s := ""
	for {
		s += string(digits[i%len(digits)])
		if i /= len(digits); i == 0 {
			return s
		}
	}
}

// retainBuild is a BUILD file of about 16 KiB: n names, and one tlc_test
// for each pair of names with an attribute the evaluator cannot read, as
// long as the file allows. Before the attribute text was clipped and
// charged, n = 74 kept 5,465 targets and 87 MiB.
func retainBuild(n int) string {
	var s strings.Builder
	s.WriteString("L=[")
	for i := range n {
		s.WriteString(`"` + name62(i) + `",`)
	}
	s.WriteString("]\n[tlc_test(name=a+b")
	tail := ") for a in L for b in L]\n"
	s.WriteString(",cfg=" + strings.Repeat("z", maxBuildParseBytes-s.Len()-len(tail)-45))
	s.WriteString(tail)
	return s.String()
}

// anchorLock is a lock of about size bytes that anchors distinct files.
func anchorLock(f, size int) string {
	var s strings.Builder
	s.WriteString(`{"anchors":[`)
	for i := 0; s.Len() < size-40; i++ {
		if i > 0 {
			s.WriteString(",")
		}
		s.WriteString(`{"file":"` + name62(i+f*100000) + `"}`)
	}
	s.WriteString("]}")
	return s.String()
}

// wordsConfig is a config of about size bytes: a section and distinct names.
func wordsConfig(section string, size int) string {
	var s strings.Builder
	s.WriteString(section + "\n")
	for i := 0; s.Len() < size-8; i++ {
		s.WriteString(name62(i) + " ")
	}
	return s.String()
}

// hostileBuilds are BUILD files that a PR can put beside a .tla file to
// exhaust the reviewer's memory. Each is a few hundred bytes to 400 KB.
func hostileBuilds() map[string]string {
	list := "L = [" + strings.Repeat(`"x", `, 100) + "]\n"
	return map[string]string{
		// Each line doubles the list: 40 lines are 2^40 elements.
		"doubling list": "A = [1]\n" + strings.Repeat("A = A + A\n", 40) + "tlc_test(name = \"x\", tags = A)\n",
		// Each line doubles the string.
		"doubling string": "S = \"x\"\n" + strings.Repeat("S = S + S\n", 40) + "tlc_test(name = S)\n",
		"doubling format": "S = \"x\"\n" + strings.Repeat("S = \"%s%s\" % (S, S)\n", 40) + "tlc_test(name = S)\n",
		// Four clauses over 100 items are 10^8 scopes.
		"nested comprehension": list + "[tlc_test(name = a + b + c + d) for a in L for b in L for c in L for d in L]\n",
		"comprehension value":  list + "T = [[a, b, c, d] for a in L for b in L for c in L for d in L]\ntlc_test(name = \"x\")\n",
		"tests comprehension":  list + "tla_spec_tests(name = \"l\", spec = \"m.tla\", tests = [{\"name\": a + b + c + d} for a in L for b in L for c in L for d in L])\n",
		// One copy of a long attribute for each target (review round 2).
		"retained attribute": retainBuild(74),
		// The parser keeps a frame for each level.
		"deep parentheses":          "X = " + strings.Repeat("(", 200_000) + "1" + strings.Repeat(")", 200_000) + "\ntlc_test(name = \"x\")\n",
		"deep lists inside the cap": "X = " + strings.Repeat("[", 100) + strings.Repeat("]", 100) + "\ntlc_test(name = \"x\")\n",
		// Nesting with no bracket: the evaluator follows an operator chain.
		"operator chain": "X = 1" + strings.Repeat(" + 1", 3_000) + "\ntlc_test(name = \"x\", cfg = X)\n",
		"large file":     "tlc_test(name = \"x\")\n" + strings.Repeat("# padding\n", maxBuildParseBytes/10+1),
	}
}

// A hostile BUILD file is over a budget: the evaluator stops before it
// takes the memory, the result is not a clean one, and the head's record
// is "unavailable". An out-of-memory kill cannot be recovered, so the
// allocation is asserted.
func TestFidelityBuildEvaluatorIsBounded(t *testing.T) {
	for name, text := range hostileBuilds() {
		t.Run(name, func(t *testing.T) {
			var over bool
			targets, total, live := measureHeap(func() map[string]map[string]string {
				var targets map[string]map[string]string
				targets, _, over = targetsOf(text)
				return targets
			})
			t.Logf("tlcTargets: %d KiB allocated, %d KiB live, %d targets", total>>10, live>>10, len(targets))
			if !over || len(targets) != 0 {
				t.Fatalf("a hostile BUILD file was read as inside the budget: %d targets", len(targets))
			}
			if total > maxAuditTotal || live > maxAuditLive {
				t.Fatalf("tlcTargets allocated %d MiB and kept %d MiB", total>>20, live>>20)
			}

			base, head := fidelityBase(), fidelityBase()
			head["specs/BUILD"] = []byte(text)
			var err error
			_, total, live = measureHeap(func() []Delta {
				var deltas []Delta
				deltas, err = FidelityAudit(base, head)
				return deltas
			})
			if !errors.Is(err, ErrFidelityBudget) || total > maxAuditTotal || live > maxAuditLive {
				t.Fatalf("FidelityAudit = %v after %d MiB, %d MiB live; want ErrFidelityBudget inside the bounds", err, total>>20, live>>20)
			}
			// Hostile at the merge base too: the context read of a changed module.
			base["specs/BUILD"] = []byte(text)
			head = maps.Clone(base)
			head["specs/model.tla"] = []byte(strings.Replace(fidelityTLA, "Fenced(e) == epoch = e", "Fenced(e) == TRUE", 1))
			if _, err := FidelityAudit(base, head); !errors.Is(err, ErrFidelityBudget) {
				t.Fatalf("FidelityAudit with a hostile sibling BUILD file = %v", err)
			}

			f := &fidelityFiles{base: fidelitySnapshot()}
			f.head = maps.Clone(f.base)
			f.head["specs/BUILD"] = text
			_, got := observeFiles(t, f, github.PullRequestFile{Path: "specs/BUILD", Status: "modified"})
			if got == nil || got.Status != FidelityUnavailable || got.Reason != fidelityOverBudget || len(got.Deltas) != 0 {
				t.Fatalf("observation = %+v, want unavailable (over_budget)", got)
			}
		})
	}
}

// Prefix operators nest with no bracket. The evaluator does not follow
// them, so the parser's memory is the cost: the BUILD byte cap and the
// parse charge bound it.
func TestFidelityUnbracketedNestingIsBounded(t *testing.T) {
	fill := maxBuildParseBytes - 100
	for name, text := range map[string]string{
		"minus chain":  "X = " + strings.Repeat("-", fill) + "1\ntlc_test(name = \"x\", cfg = X)\n",
		"not chain":    "tlc_test(name = \"x\", cfg = " + strings.Repeat("not ", fill/4) + "True)\n",
		"dot chain":    "tlc_test(name = \"x\", cfg = a" + strings.Repeat(".b", fill/2) + ")\n",
		"if chain":     "X = 1" + strings.Repeat(" if 1 else 1", fill/12) + "\ntlc_test(name=\"x\")\n",
		"lambda chain": "X = " + strings.Repeat("lambda:", fill/7) + "1\ntlc_test(name=\"x\")\n",
		"many calls":   strings.Repeat("tlc_test(name=1)\n", fill/17),
	} {
		if len(text) > maxBuildParseBytes {
			t.Fatalf("%s: fixture is %d bytes, over the cap", name, len(text))
		}
		targets, total, live := measureHeap(func() map[string]map[string]string {
			targets, _, _ := targetsOf(text)
			return targets
		})
		t.Logf("%s: %d KiB allocated, %d KiB live", name, total>>10, live>>10)
		if total > maxAuditTotal || live > maxAuditLive || len(targets) > 1 {
			t.Errorf("%s: tlcTargets allocated %d MiB, kept %d MiB, %d targets", name, total>>20, live>>20, len(targets))
		}
	}
}

// The inputs of review round 2. Each gave a clean result while it held 87
// to 305 MiB: one copy of an attribute for each target, an anchor map with
// no cap, and a delta for each word of a config. Each is now over the
// budget, inside the memory bounds.
func TestFidelityRetainedInputIsBounded(t *testing.T) {
	const oldCap = 256 << 10
	cases := map[string]func() (base, head map[string][]byte){
		"retained attributes in one BUILD file": func() (base, head map[string][]byte) {
			text := retainBuild(74)
			return map[string][]byte{"s/BUILD": []byte(text)}, map[string][]byte{"s/BUILD": []byte(strings.Replace(text, "zzzz", "zzzy", 1))}
		},
		"8 head-added locks of 256 KiB": func() (base, head map[string][]byte) {
			head = map[string][]byte{}
			for f := range 8 {
				head[fmt.Sprintf("s%d/tla-manifest.lock.json", f)] = []byte(anchorLock(f, oldCap))
			}
			return map[string][]byte{}, head
		},
		"8 head-added locks at the byte cap": func() (base, head map[string][]byte) {
			head = map[string][]byte{}
			for f := range 8 {
				head[fmt.Sprintf("s%d/tla-manifest.lock.json", f)] = []byte(anchorLock(f, maxLockBytes))
			}
			return map[string][]byte{}, head
		},
		"41 small locks": func() (base, head map[string][]byte) {
			head = map[string][]byte{}
			for f := range maxAuditLocks + 1 {
				head[fmt.Sprintf("s%d/tla-manifest.lock.json", f)] = []byte(anchorLock(f, 200))
			}
			return map[string][]byte{}, head
		},
		"7 configs of constraints at 256 KiB": func() (base, head map[string][]byte) {
			base, head = map[string][]byte{}, map[string][]byte{}
			for f := range 7 {
				base[fmt.Sprintf("s/%d.cfg", f)] = []byte("INVARIANT x\n")
				head[fmt.Sprintf("s/%d.cfg", f)] = []byte(wordsConfig("CONSTRAINT", oldCap))
			}
			return base, head
		},
		"7 configs of constraints at the byte cap": func() (base, head map[string][]byte) {
			base, head = map[string][]byte{}, map[string][]byte{}
			for f := range 7 {
				base[fmt.Sprintf("s/%d.cfg", f)] = []byte("INVARIANT x\n")
				head[fmt.Sprintf("s/%d.cfg", f)] = []byte(wordsConfig("CONSTRAINT", maxConfigBytes))
			}
			return base, head
		},
		"4 configs of removed invariants at the byte cap": func() (base, head map[string][]byte) {
			base, head = map[string][]byte{}, map[string][]byte{}
			for f := range 4 {
				base[fmt.Sprintf("s/%d.cfg", f)] = []byte(wordsConfig("INVARIANTS", maxConfigBytes))
				head[fmt.Sprintf("s/%d.cfg", f)] = []byte("INVARIANTS\n")
			}
			return base, head
		},
		// One PR inside the read bounds (80 reads, 2 MiB): 20 hostile BUILD
		// files beside new modules, and 6 locks. It reached 305 MiB.
		"one PR: 20 BUILD files and 6 locks": func() (base, head map[string][]byte) {
			base, head = map[string][]byte{}, map[string][]byte{}
			hostile := retainBuild(74)
			for i := range 20 {
				dir := fmt.Sprintf("d%d/", i)
				base[dir+"BUILD"] = []byte("go_library(name = \"x\")\n")
				head[dir+"BUILD"] = []byte(hostile)
				head[dir+"x.tla"] = []byte("A == 1\n")
			}
			for f := range 6 {
				head[fmt.Sprintf("s%d/tla-manifest.lock.json", f)] = []byte(anchorLock(f, oldCap))
			}
			return base, head
		},
		// The parser's worst case, in as many files as the read bounds allow.
		"prefix chains in 20 BUILD files": func() (base, head map[string][]byte) {
			base, head = map[string][]byte{}, map[string][]byte{}
			chain := "X = " + strings.Repeat("-", maxBuildParseBytes-100) + "1\ntlc_test(name = \"x\", cfg = X)\n"
			for i := range 20 {
				dir := fmt.Sprintf("d%d/", i)
				base[dir+"BUILD"], head[dir+"BUILD"] = []byte(chain), []byte(chain+"\n")
				base[dir+"x.tla"], head[dir+"x.tla"] = []byte("A == 1\n"), []byte("A == 2\n")
			}
			return base, head
		},
		"38 changed modules beside one hostile BUILD file": func() (base, head map[string][]byte) {
			base, head = map[string][]byte{}, map[string][]byte{}
			base["s/BUILD"], head["s/BUILD"] = []byte(retainBuild(90)), []byte(retainBuild(90))
			for i := range 38 {
				base[fmt.Sprintf("s/m%d.tla", i)], head[fmt.Sprintf("s/m%d.tla", i)] = []byte("A == 1\n"), []byte("A == 2\n")
			}
			return base, head
		},
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			base, head := input()
			var err error
			deltas, total, live := measureHeap(func() []Delta {
				var deltas []Delta
				deltas, err = FidelityAudit(base, head)
				return deltas
			})
			t.Logf("%d KiB allocated, %d KiB live, %d deltas, %v", total>>10, live>>10, len(deltas), err)
			if !errors.Is(err, ErrFidelityBudget) {
				t.Fatalf("FidelityAudit = %d deltas, %v; want ErrFidelityBudget", len(deltas), err)
			}
			if total > maxAuditTotal || live > maxAuditLive || len(deltas) > maxAuditDeltas {
				t.Fatalf("FidelityAudit allocated %d MiB and kept %d MiB in %d deltas", total>>20, live>>20, len(deltas))
			}
		})
	}
}

// Inputs that stay inside the allowance are bounded too: these are as
// large as an audit accepts and still returns a result for.
func TestFidelityLargestAcceptedInputsAreBounded(t *testing.T) {
	module := func(body string) string {
		var s strings.Builder
		for i := 0; s.Len() < maxModuleBytes-200; i++ {
			fmt.Fprintf(&s, "Op%s == %s /\\ x%d\n", name62(i), body, i)
		}
		return s.String()
	}
	manyTargets := func(cfg string) string {
		var s strings.Builder
		s.WriteString("L=[")
		for i := range 16 {
			s.WriteString(`"` + name62(i) + `",`)
		}
		s.WriteString("]\n[tlc_test(name=a+b")
		tail := ") for a in L for b in L]\n"
		s.WriteString(",cfg=" + strings.Repeat(cfg, 1500/len(cfg)))
		s.WriteString(tail)
		return s.String()
	}
	cases := map[string]func() (base, head map[string][]byte){
		// 256 targets, each with a clipped copy of a 1.5 KiB expression.
		"a BUILD file with 256 targets": func() (base, head map[string][]byte) {
			return map[string][]byte{"s/BUILD": []byte(manyTargets("z"))}, map[string][]byte{"s/BUILD": []byte(manyTargets("y"))}
		},
		"a module at the byte cap": func() (base, head map[string][]byte) {
			names := "INVARIANTS"
			for i := range 500 {
				names += " Op" + name62(i)
			}
			base = map[string][]byte{"s/m.tla": []byte(module("TRUE")), "s/m.cfg": []byte(names + "\n")}
			head = maps.Clone(base)
			head["s/m.tla"] = []byte(module("FALSE"))
			return base, head
		},
		"a lock with 2,000 anchors, all touched": func() (base, head map[string][]byte) {
			var s strings.Builder
			s.WriteString(`{"spec":"m.tla","anchors":[`)
			base, head = map[string][]byte{}, map[string][]byte{}
			for i := range maxAuditAnchors {
				if i > 0 {
					s.WriteString(",")
				}
				file := "src/" + name62(i) + ".go"
				s.WriteString(`{"name":"A","file":"` + file + `"}`)
				if i < 900 {
					base[file], head[file] = []byte("base"), []byte("head")
				}
			}
			s.WriteString("]}")
			base["s/tla-manifest.lock.json"] = []byte(s.String())
			head["s/tla-manifest.lock.json"] = []byte(s.String())
			return base, head
		},
		"a config that drops 1,000 invariants": func() (base, head map[string][]byte) {
			names := "INVARIANTS\n"
			for i := range maxAuditDeltas {
				names += "Inv" + name62(i) + "\n"
			}
			return map[string][]byte{"s/m.cfg": []byte(names)}, map[string][]byte{"s/m.cfg": []byte("INVARIANTS\n")}
		},
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			base, head := input()
			var err error
			deltas, total, live := measureHeap(func() []Delta {
				var deltas []Delta
				deltas, err = FidelityAudit(base, head)
				return deltas
			})
			t.Logf("%d KiB allocated, %d KiB live, %d deltas", total>>10, live>>10, len(deltas))
			if err != nil || len(deltas) == 0 {
				t.Fatalf("FidelityAudit = %d deltas, %v; the fixture must stay inside the allowance", len(deltas), err)
			}
			if total > maxAuditTotal || live > maxAuditLive {
				t.Fatalf("FidelityAudit allocated %d MiB and kept %d MiB", total>>20, live>>20)
			}
		})
	}
}

// Text kept from the input is clipped: a target attribute to maxAttrBytes,
// and the anchors and deltas to their counts.
func TestFidelityKeepsClippedText(t *testing.T) {
	long := strings.Repeat("n", 600)
	targets, ok, over := targetsOf("tlc_test(name = \"" + long + "\", cfg = f(" + long + "), tags = [\"" + long + "\"])\n")
	if !ok || over || len(targets) != 1 {
		t.Fatalf("targets = %d, ok = %v, over = %v", len(targets), ok, over)
	}
	for name, attrs := range targets {
		if len(name) > maxAttrBytes {
			t.Fatalf("target name kept %d bytes", len(name))
		}
		for key, value := range attrs {
			if len(value) > maxAttrBytes+len("<expr> ") {
				t.Fatalf("%s kept %d bytes", key, len(value))
			}
		}
		if !strings.HasPrefix(attrs["cfg"], "<expr> f(nnn") {
			t.Fatalf("cfg = %q", attrs["cfg"])
		}
	}
	if got := clipText("héllo", 2); got != "hé" {
		t.Fatalf("clipText = %q", got)
	}
}

// The parser's time is quadratic in an operator chain, and a chain needs no
// newline. A BUILD file with a long line, or over the byte cap, is never
// handed to the parser: the audit compares counts and reports the budget.
// The test counts parser calls, so it does not depend on timing.
func TestFidelityNeverParsesAHostileBuildShape(t *testing.T) {
	calls := 0
	real := parseBuildFile
	parseBuildFile = func(name string, data []byte) (*build.File, error) {
		calls++
		return real(name, data)
	}
	defer func() { parseBuildFile = real }()
	chain := func(unit string, n int) string { return strings.Repeat(unit, n/len(unit)+1) }
	for name, text := range map[string]string{
		"minus chain on one line":  "X = " + chain("-", maxBuildLineBytes) + "1\ntlc_test(name = \"x\")\n",
		"tilde chain":              "X = " + chain("~", maxBuildLineBytes) + "1\ntlc_test(name = \"x\")\n",
		"plus chain":               "X = 1" + chain("+1", maxBuildLineBytes) + "\ntlc_test(name = \"x\")\n",
		"dot chain":                "X = a" + chain(".b", maxBuildLineBytes) + "\ntlc_test(name = \"x\")\n",
		"call chain":               "X = a" + chain("()", maxBuildLineBytes) + "\ntlc_test(name = \"x\")\n",
		"a file over the byte cap": strings.Repeat("tlc_test(name = \"x\")\n", maxBuildParseBytes/20+1),
		"nested past the cap":      "X = " + strings.Repeat("[", maxBuildNesting+1) + strings.Repeat("]", maxBuildNesting+1) + "\ntlc_test(name = \"x\")\n",
	} {
		calls = 0
		targets, ok, over := targetsOf(text)
		if calls != 0 || ok || !over || targets != nil {
			t.Errorf("%s: parser calls = %d, ok = %v, over = %v", name, calls, ok, over)
		}
		base, head := fidelityBase(), fidelityBase()
		head["specs/BUILD"] = []byte(text)
		calls = 0
		deltas, err := FidelityAudit(base, head)
		// The base side parses; the hostile side never does.
		if calls != 1 || !errors.Is(err, ErrFidelityBudget) {
			t.Errorf("%s: parser calls = %d (want 1, for the base), err = %v, %d deltas", name, calls, err, len(deltas))
		}
	}
	// Negative control: the fixture package is parsed.
	calls = 0
	if _, ok, over := targetsOf(fidelityBUILD); calls != 1 || !ok || over {
		t.Fatalf("the fixture BUILD file: parser calls = %d, ok = %v, over = %v", calls, ok, over)
	}
	if longestLine("ab\ncdef\ng") != 4 || longestLine("") != 0 || longestLine("abc") != 3 {
		t.Fatal("longestLine")
	}
}

// The evaluator's allowance is far above what a real spec package needs.
func TestFidelityBudgetAdmitsRealBuildFiles(t *testing.T) {
	var tests strings.Builder
	for i := range 150 {
		fmt.Fprintf(&tests, "        (\"bug_%d\", \"Invariant%d\"),\n", i, i)
	}
	text := strings.Replace(fidelityBUILD, "        (\"late_send\", \"OneWriter\"),\n", tests.String(), 1)
	if len(text) > maxBuildParseBytes {
		t.Fatalf("fixture is %d bytes", len(text))
	}
	targets, ok, over := targetsOf(text)
	if !ok || over || len(targets) != 152 {
		t.Fatalf("targets = %d, ok = %v, over = %v", len(targets), ok, over)
	}
	// The fixture package uses under a tenth of the allowance, both sides.
	budget := newAuditBudget()
	base, head := fidelityBase(), fidelityBase()
	head["specs/model.tla"] = []byte(strings.Replace(fidelityTLA, "Fenced(e) == epoch = e", "Fenced(e) == TRUE", 1))
	head["specs/BUILD"] = []byte(fidelitySpecTests)
	head["specs/model.cfg"] = []byte(strings.Replace(fidelityCFG, "    OneWriter\n", "", 1))
	if _, err := auditSnapshots(budget, base, head, lockAnchors(budget, base, head)); err != nil || maxAuditUnits-budget.units > maxAuditUnits/10 {
		t.Fatalf("the fixture package used %d of %d units: %v", maxAuditUnits-budget.units, maxAuditUnits, err)
	}
}

// A module, config or lock over its byte cap is not parsed, and the audit
// reports the budget.
func TestFidelityOversizedFilesAreOverBudget(t *testing.T) {
	pad := func(n int) string { return strings.Repeat("\\* padding\n", n/11+1) }
	for name, change := range map[string]func(base, head map[string][]byte){
		"module at head": func(_, head map[string][]byte) { head["specs/model.tla"] = []byte(fidelityTLA + pad(maxModuleBytes)) },
		"module at base": func(base, _ map[string][]byte) { base["specs/model.tla"] = []byte(fidelityTLA + pad(maxModuleBytes)) },
		"config at head": func(_, head map[string][]byte) { head["specs/model.cfg"] = []byte(fidelityCFG + pad(maxConfigBytes)) },
		"sibling config": func(base, head map[string][]byte) {
			base["specs/big.cfg"], head["specs/big.cfg"] = []byte(fidelityCFG+pad(maxConfigBytes)), []byte(fidelityCFG+pad(maxConfigBytes))
			head["specs/model.tla"] = []byte(strings.Replace(fidelityTLA, "Fenced(e) == epoch = e", "Fenced(e) == TRUE", 1))
		},
		"lock at head": func(_, head map[string][]byte) {
			head["specs/tla-manifest.lock.json"] = []byte(`{"spec":"m.tla","anchors":[],"pad":"` + strings.Repeat("x", maxLockBytes) + `"}`)
		},
		"a lock nested 120,000 deep": func(_, head map[string][]byte) {
			head["specs/tla-manifest.lock.json"] = []byte(`{"x":` + strings.Repeat("[", 120000) + strings.Repeat("]", 120000) + "}")
		},
	} {
		base, head := fidelityBase(), fidelityBase()
		change(base, head)
		if _, err := FidelityAudit(base, head); !errors.Is(err, ErrFidelityBudget) {
			t.Errorf("%s: FidelityAudit = %v, want ErrFidelityBudget", name, err)
		}
	}
	// Negative control: a large file that the audit does not parse.
	base, head := fidelityBase(), fidelityBase()
	head["src/other.go"] = []byte(strings.Repeat("x", 4*maxModuleBytes))
	wantDeltas(t, mustAudit(t, base, head))
}

// The reviewer runs several reviews at once. Their audits take turns, so
// the service's worst case is one audit's, and a panic releases the gate.
func TestFidelityAuditsRunOneAtATime(t *testing.T) {
	var mu sync.Mutex
	running, most := 0, 0
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			gated(func() int {
				mu.Lock()
				running++
				most = max(most, running)
				mu.Unlock()
				time.Sleep(2 * time.Millisecond)
				mu.Lock()
				running--
				mu.Unlock()
				return 0
			})
		}()
	}
	wg.Wait()
	if most != 1 {
		t.Fatalf("%d audits ran at once", most)
	}
	func() {
		defer func() { _ = recover() }()
		gated(func() int { panic("parser bug") })
	}()
	done := make(chan int, 1)
	go func() { done <- gated(func() int { return 1 }) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a panic inside the gate left it locked")
	}
}

func TestFidelityTLCTestChanged(t *testing.T) {
	change := func(old, new string) []Delta {
		return fidelityDeltas(t, map[string]string{"specs/BUILD": strings.Replace(fidelityBUILD, old, new, 1)})
	}
	got := change(`    cfg = "model.cfg",`, `    cfg = "model_small.cfg",`)
	wantDeltas(t, got, [3]string{DeltaTLCTestChanged, "specs/BUILD", "tlc_test model_test"})
	if got[0].Before != `cfg = "model.cfg"` || got[0].After != `cfg = "model_small.cfg"` {
		t.Fatalf("delta = %+v", got[0])
	}
	// The invariant a broken config must violate, on kept targets.
	wantDeltas(t, change(`("no_fence", "OneWriter")`, `("no_fence", "TypeOK")`),
		[3]string{DeltaTLCTestChanged, "specs/BUILD", "tlc_test model_bug_no_fence_test"})
	// tags = ["manual"] takes a target out of //... .
	got = change("    name = \"model_test\",\n", "    name = \"model_test\",\n    tags = [\"manual\"],\n")
	wantDeltas(t, got, [3]string{DeltaTLCTestChanged, "specs/BUILD", "tlc_test model_test"})
	if got[0].Before != "" || got[0].After != `tags = "["manual"]"` {
		t.Fatalf("delta = %+v", got[0])
	}
	wantDeltas(t, change(`_SPEC = "model.tla"`, `_SPEC = "other.tla"`),
		[3]string{DeltaTLCTestChanged, "specs/BUILD", "tlc_test model_bug_late_send_test"},
		[3]string{DeltaTLCTestChanged, "specs/BUILD", "tlc_test model_bug_no_fence_test"},
		[3]string{DeltaTLCTestChanged, "specs/BUILD", "tlc_test model_test"})
	// The same through tla_spec_tests dicts.
	base, head := fidelityBase(), fidelityBase()
	base["specs/BUILD"] = []byte(fidelitySpecTests)
	head["specs/BUILD"] = []byte(strings.Replace(fidelitySpecTests, "            \"name\": \"model_test\",\n            \"cfg\": \"model.cfg\",\n", "            \"name\": \"model_test\",\n            \"cfg\": \"model.cfg\",\n            \"tags\": [\"manual\"],\n", 1))
	wantDeltas(t, mustAudit(t, base, head), [3]string{DeltaTLCTestChanged, "specs/BUILD", "tlc_test model_test"})
	// Negative controls: another attribute, and the same value written another way.
	wantDeltas(t, change("    name = \"model_test\",\n", "    name = \"model_test\",\n    size = \"large\",\n"))
	wantDeltas(t, change(`    cfg = "model.cfg",`, `    cfg = "model" + ".cfg",`))
}

func TestFidelityConstraintAdded(t *testing.T) {
	got := fidelityDeltas(t, map[string]string{"specs/model.cfg": fidelityCFG + "CONSTRAINT\n    SmallState\nACTION_CONSTRAINTS Slow\n"})
	wantDeltas(t, got,
		[3]string{DeltaConstraintAdded, "specs/model.cfg", "Slow is a new constraint"},
		[3]string{DeltaConstraintAdded, "specs/model.cfg", "SmallState is a new constraint"})
	if got[0].Before != "" || got[0].After != "Slow" {
		t.Fatalf("delta = %+v", got[0])
	}
	// Negative controls: a removed constraint, and one that only moves section spelling.
	base, head := fidelityBase(), fidelityBase()
	base["specs/model.cfg"] = []byte(fidelityCFG + "CONSTRAINT SmallState\n")
	wantDeltas(t, mustAudit(t, base, head))
	head["specs/model.cfg"] = []byte(fidelityCFG + "CONSTRAINTS\n    SmallState\n")
	wantDeltas(t, mustAudit(t, base, head))
}

// A head with no model file is not known to be in scope when the locks
// cannot be read: it gets a log line and no record, so an unrelated PR
// shows no public block. A head that changes a model file is unavailable.
func TestFidelityUnreadableLocksLeaveAnUnrelatedHeadUnrecorded(t *testing.T) {
	modified := func(p string) github.PullRequestFile { return github.PullRequestFile{Path: p, Status: "modified"} }
	for name, setup := range map[string]func(*fidelityFiles){
		"lock read fails": func(f *fidelityFiles) { f.fail["specs/tla-manifest.lock.json"] = errors.New("502") },
		"too many locks": func(f *fidelityFiles) {
			for i := range maxFidelityLocks {
				f.base[fmt.Sprintf("specs%d/tla-manifest.lock.json", i)] = fidelityLockJSON
			}
		},
		"a lock over the anchor cap": func(f *fidelityFiles) {
			f.base["big/tla-manifest.lock.json"] = anchorLock(0, maxLockBytes)
		},
	} {
		f := &fidelityFiles{base: fidelitySnapshot(), fail: map[string]error{}}
		setup(f)
		h, got := observeFiles(t, f, modified("src/other.go"), modified("other/BUILD"))
		if got != nil {
			t.Fatalf("%s: an unrelated head was recorded: %+v", name, got)
		}
		e := h.engine()
		e.recordFidelity(context.Background(), &e.cfg.Bindings[0], got, quietLog())
		if n := observedBlocks(h, "unavailable"); n != 0 {
			t.Fatalf("%s: observed blocks = %v, want 0", name, n)
		}
		for _, p := range []string{fidelityCfgPath, "specs/model.tla", "specs/BUILD", "specs/tla-manifest.toml"} {
			if _, got := observeFiles(t, f, modified(p)); got == nil || got.Status != FidelityUnavailable {
				t.Fatalf("%s: a head that changes %s was not unavailable: %+v", name, p, got)
			}
		}
	}
}

// The combined PR of review round 2 through observeFidelity: inside the
// read bounds, over the audit's budget, and so unavailable.
func TestFidelityObservationOfAHostilePRIsUnavailable(t *testing.T) {
	f := &fidelityFiles{base: map[string]string{}, head: map[string]string{}}
	var files []github.PullRequestFile
	hostile := retainBuild(74)
	for i := range 20 {
		dir := fmt.Sprintf("d%d/", i)
		f.base[dir+"BUILD"] = "go_library(name = \"x\")\n"
		f.head[dir+"BUILD"], f.head[dir+"x.tla"] = hostile, "A == 1\n"
		files = append(files, github.PullRequestFile{Path: dir + "BUILD", Status: "modified"}, github.PullRequestFile{Path: dir + "x.tla", Status: "added"})
	}
	for i := range 6 {
		p := fmt.Sprintf("s%d/tla-manifest.lock.json", i)
		f.head[p] = anchorLock(i, maxLockBytes)
		files = append(files, github.PullRequestFile{Path: p, Status: "added"})
	}
	var h *harness
	got, total, live := measureHeap(func() *fidelity {
		var got *fidelity
		h, got = observeFiles(t, f, files...)
		return got
	})
	t.Logf("%d KiB allocated, %d KiB live", total>>10, live>>10)
	if got == nil || got.Status != FidelityUnavailable || got.Reason != fidelityOverBudget || len(got.full) != 0 {
		t.Fatalf("observation = %+v, want unavailable (over_budget)", got)
	}
	_ = h
}
