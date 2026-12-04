package review

import (
	"maps"
	"reflect"
	"strings"
	"testing"
)

// The fixtures below are the ones of projects/factory/preflight/
// fidelity_audit_test.py (TLA, CFG, BUILD, LOCK, BASE; the tool arrives with
// #9342), and each case names
// the Python test it mirrors. Both tools must give the same kind, file and
// detail for these inputs: the kind names are a shared contract.
const (
	fidelityTLA = `---------------------------- MODULE model ----------------------------
(* An abstract writer model. *)
EXTENDS Naturals

CONSTANTS Runs, MaxEpoch

VARIABLES epoch, owner

Fenced(e) == epoch = e

TypeOK ==
    /\ epoch \in 1 .. MaxEpoch
    /\ owner \in Runs \cup {0}

OneWriter ==
    \A r \in Runs : owner = r => Fenced(epoch)  \* the fence

Next == epoch' = epoch + 1 /\ UNCHANGED owner
=======================================================================
`
	fidelityCFG = `\* CI bounds.
SPECIFICATION Spec
CONSTANTS
    Runs = {r1, r2}
    MaxEpoch = 2
    Bug = "none"
INVARIANTS
    TypeOK
    OneWriter
`
	fidelityBUILD = `load("//bazel/tla:defs.bzl", "tlc_test")

_SPEC = "model.tla"

tlc_test(
    name = "model_test",
    cfg = "model.cfg",
    spec = _SPEC,
)

[
    tlc_test(
        name = "model_bug_%s_test" % bug,
        cfg = "model_bug_%s.cfg" % bug,
        expect = "fail",
        invariant = invariant,
        spec = _SPEC,
    )
    for bug, invariant in [
        ("late_send", "OneWriter"),
        ("no_fence", "OneWriter"),
    ]
]
`
	// The same targets through tla_spec_tests (bazel/tla/lint.bzl).
	fidelitySpecTests = `load("//bazel/tla:lint.bzl", "tla_spec_tests")

tla_spec_tests(
    name = "model_lint_test",
    spec = "model.tla",
    tests = [
        {
            "name": "model_test",
            "cfg": "model.cfg",
        },
        {
            "name": "model_large_test",
            "cfg": "model.cfg",
            "size": "enormous",
            "stop_after": 1200,
            "tags": ["manual"],
            "witness": True,
        },
    ] + [
        {
            "name": "model_bug_%s_test" % bug,
            "cfg": "model_bug_%s.cfg" % bug,
            "expect": "fail",
            "invariant": invariant,
        }
        for bug, invariant in [
            ("late_send", "OneWriter"),
            ("no_fence", "OneWriter"),
        ]
    ],
)
`
	fidelityLockJSON = `{"version":1,"hasher":"source-v1","spec":"specs/model.tla","anchors":[` +
		`{"name":"Claim","kind":"action","file":"src/engine.go","symbol":"Engine.Claim","body":"sha256:1","callee_slice":"sha256:2","callees":{}},` +
		`{"name":"Release","kind":"action","file":"src/engine.go","symbol":"Engine.Release","body":"sha256:3","callee_slice":"sha256:4","callees":{}}]}`
	fidelityEngine = "package engine\n\nfunc (e *Engine) Claim(run *Run) error {\n\treturn nil\n}\n"
)

func fidelityBase() map[string][]byte {
	bug := strings.Replace(fidelityCFG, `Bug = "none"`, `Bug = "late_send"`, 1)
	return map[string][]byte{
		"specs/model.tla":               []byte(fidelityTLA),
		"specs/model.cfg":               []byte(fidelityCFG),
		"specs/model_bug_late_send.cfg": []byte(bug),
		"specs/model_bug_no_fence.cfg":  []byte(strings.Replace(bug, "late_send", "no_fence", 1)),
		"specs/BUILD":                   []byte(fidelityBUILD),
		"specs/tla-manifest.lock.json":  []byte(fidelityLockJSON),
		"src/engine.go":                 []byte(fidelityEngine),
		"src/other.go":                  []byte("package engine\n\nfunc Other() {}\n"),
		"tools/downloader.cfg":          []byte("rewrite a b\n"),
	}
}

// fidelityDeltas audits changes applied to the base fixture. An absent
// value (nil) deletes the file.
func fidelityDeltas(t *testing.T, changes map[string]string, deleted ...string) []Delta {
	t.Helper()
	base, head := fidelityBase(), fidelityBase()
	for p, text := range changes {
		head[p] = []byte(text)
	}
	for _, p := range deleted {
		delete(head, p)
	}
	return mustAudit(t, base, head)
}

func deltaKeys(ds []Delta) [][3]string {
	out := [][3]string{}
	for _, d := range ds {
		out = append(out, [3]string{d.Kind, d.File, d.Detail})
	}
	return out
}

func wantDeltas(t *testing.T, got []Delta, want ...[3]string) {
	t.Helper()
	if want == nil {
		want = [][3]string{}
	}
	if !reflect.DeepEqual(deltaKeys(got), want) {
		t.Fatalf("deltas = %q, want %q", deltaKeys(got), want)
	}
}

// test_invariant_removed_from_a_config
func TestFidelityInvariantRemovedFromAConfig(t *testing.T) {
	got := fidelityDeltas(t, map[string]string{"specs/model.cfg": strings.Replace(fidelityCFG, "    OneWriter\n", "", 1)})
	wantDeltas(t, got, [3]string{DeltaInvariantRemoved, "specs/model.cfg", "OneWriter is no longer checked"})
	// Negative control: a tightened invariant set is no delta.
	wantDeltas(t, fidelityDeltas(t, map[string]string{"specs/model.cfg": fidelityCFG + "    Extra\n"}))
}

func TestFidelityPropertyRemoved(t *testing.T) {
	withProperty := fidelityCFG + "PROPERTIES\n    Live\n    Fair\n"
	base, head := fidelityBase(), fidelityBase()
	base["specs/model.cfg"] = []byte(withProperty)
	head["specs/model.cfg"] = []byte(fidelityCFG + "PROPERTY Fair\n")
	wantDeltas(t, mustAudit(t, base, head), [3]string{DeltaPropertyRemoved, "specs/model.cfg", "Live is no longer checked"})
	// Negative control: PROPERTY and PROPERTIES name the same section.
	head["specs/model.cfg"] = []byte(fidelityCFG + "PROPERTY Fair Live\n")
	wantDeltas(t, mustAudit(t, base, head))
}

// test_invariant_body_changed_reports_before_and_after
func TestFidelityInvariantBodyChangedReportsBeforeAndAfter(t *testing.T) {
	weaker := strings.Replace(fidelityTLA, "    /\\ owner \\in Runs \\cup {0}\n", "", 1)
	got := fidelityDeltas(t, map[string]string{"specs/model.tla": weaker})
	wantDeltas(t, got, [3]string{DeltaInvariantChanged, "specs/model.tla", "TypeOK: invariant, changed"})
	if got[0].Before != `== /\ epoch \in 1 .. MaxEpoch /\ owner \in Runs \cup {0}` || got[0].After != `== /\ epoch \in 1 .. MaxEpoch` {
		t.Fatalf("before = %q, after = %q", got[0].Before, got[0].After)
	}
}

// test_invariant_deleted_or_weakened_through_a_helper
func TestFidelityInvariantDeletedOrWeakenedThroughAHelper(t *testing.T) {
	deleted := fidelityTLA[:strings.Index(fidelityTLA, "OneWriter ==")] + fidelityTLA[strings.Index(fidelityTLA, "Next =="):]
	got := fidelityDeltas(t, map[string]string{"specs/model.tla": deleted})
	wantDeltas(t, got, [3]string{DeltaInvariantChanged, "specs/model.tla", "OneWriter: invariant, deleted"})
	if got[0].After != "" {
		t.Fatalf("after = %q", got[0].After)
	}
	helper := strings.Replace(fidelityTLA, "Fenced(e) == epoch = e", "Fenced(e) == TRUE", 1)
	got = fidelityDeltas(t, map[string]string{"specs/model.tla": helper})
	wantDeltas(t, got, [3]string{DeltaInvariantChanged, "specs/model.tla", "Fenced: operator that invariant OneWriter uses, changed"})
	if got[0].Before != "(e) == epoch = e" || got[0].After != "(e) == TRUE" {
		t.Fatalf("before = %q, after = %q", got[0].Before, got[0].After)
	}
}

// test_expect_fail_dropped_and_target_removed
func TestFidelityExpectFailDroppedAndTargetRemoved(t *testing.T) {
	relaxed := strings.Replace(fidelityBUILD, "        expect = \"fail\",\n", "", 1)
	wantDeltas(t, fidelityDeltas(t, map[string]string{"specs/BUILD": relaxed}),
		[3]string{DeltaExpectFailDropped, "specs/BUILD", "tlc_test model_bug_late_send_test"},
		[3]string{DeltaExpectFailDropped, "specs/BUILD", "tlc_test model_bug_no_fence_test"})
	fewer := strings.Replace(fidelityBUILD, "        (\"no_fence\", \"OneWriter\"),\n", "", 1)
	got := fidelityDeltas(t, map[string]string{"specs/BUILD": fewer})
	wantDeltas(t, got, [3]string{DeltaTLCTestRemoved, "specs/BUILD", "tlc_test model_bug_no_fence_test"})
	if !strings.Contains(got[0].Before, `expect = "fail"`) || !strings.Contains(got[0].Before, `invariant = "OneWriter"`) {
		t.Fatalf("before = %q", got[0].Before)
	}
	got = fidelityDeltas(t, nil, "specs/BUILD")
	if len(got) != 3 || got[0].Kind != DeltaTLCTestRemoved {
		t.Fatalf("a deleted BUILD file gave %q", deltaKeys(got))
	}
}

func TestFidelityReadsTLASpecTestsDicts(t *testing.T) {
	base, head := fidelityBase(), fidelityBase()
	// Negative control: the same targets, moved to tla_spec_tests.
	head["specs/BUILD"] = []byte(fidelitySpecTests + "\ntlc_test(name = \"extra_test\", cfg = \"model.cfg\", spec = \"model.tla\")\n")
	wantDeltas(t, mustAudit(t, base, head))

	base["specs/BUILD"] = []byte(fidelitySpecTests)
	head["specs/BUILD"] = []byte(strings.Replace(fidelitySpecTests, "            (\"no_fence\", \"OneWriter\"),\n", "", 1))
	got := mustAudit(t, base, head)
	wantDeltas(t, got, [3]string{DeltaTLCTestRemoved, "specs/BUILD", "tlc_test model_bug_no_fence_test"})
	if got[0].Before != `cfg = "model_bug_no_fence.cfg", expect = "fail", invariant = "OneWriter", spec = "model.tla"` {
		t.Fatalf("before = %q", got[0].Before)
	}
	head["specs/BUILD"] = []byte(strings.Replace(fidelitySpecTests, `"expect": "fail"`, `"expect": "pass"`, 1))
	wantDeltas(t, mustAudit(t, base, head),
		[3]string{DeltaExpectFailDropped, "specs/BUILD", "tlc_test model_bug_late_send_test"},
		[3]string{DeltaExpectFailDropped, "specs/BUILD", "tlc_test model_bug_no_fence_test"})
	head["specs/BUILD"] = []byte(strings.Replace(fidelitySpecTests, "        {\n            \"name\": \"model_test\",\n            \"cfg\": \"model.cfg\",\n        },\n", "", 1))
	wantDeltas(t, mustAudit(t, base, head), [3]string{DeltaTLCTestRemoved, "specs/BUILD", "tlc_test model_test"})
}

// A BUILD file the parser cannot read still shows a drop, by count.
func TestFidelityUnreadableBuildFileComparesCounts(t *testing.T) {
	for name, head := range map[string]string{
		"syntax error":        strings.Replace(fidelityBUILD, "        expect = \"fail\",\n", "", 1) + "\n(((\n",
		"tests from a helper": "tla_spec_tests(name = \"x\", spec = \"model.tla\", tests = make_tests())\n",
	} {
		t.Run(name, func(t *testing.T) {
			got := fidelityDeltas(t, map[string]string{"specs/BUILD": head})
			if len(got) == 0 {
				t.Fatal("an unreadable BUILD file with fewer tests gave no delta")
			}
			for _, d := range got {
				if d.Detail != buildNotParsedNote || (d.Kind != DeltaTLCTestRemoved && d.Kind != DeltaExpectFailDropped) {
					t.Fatalf("delta = %+v", d)
				}
			}
		})
	}
	// Negative control: the same unreadable text on both sides is no delta.
	base, head := fidelityBase(), fidelityBase()
	base["specs/BUILD"] = []byte(fidelityBUILD + "\n(((\n")
	head["specs/BUILD"] = []byte(fidelityBUILD + "\n((((\n")
	wantDeltas(t, mustAudit(t, base, head))
}

// test_config_removed
func TestFidelityConfigRemoved(t *testing.T) {
	got := fidelityDeltas(t, nil, "specs/model_bug_late_send.cfg")
	wantDeltas(t, got, [3]string{DeltaConfigRemoved, "specs/model_bug_late_send.cfg", "TLC config deleted"})
	if got[0].Before != "INVARIANTS OneWriter TypeOK" {
		t.Fatalf("before = %q", got[0].Before)
	}
	// Negative controls: an added config, and a deleted .cfg that is no TLC config.
	wantDeltas(t, fidelityDeltas(t, map[string]string{"specs/model_more.cfg": fidelityCFG}))
	wantDeltas(t, fidelityDeltas(t, nil, "tools/downloader.cfg"))
}

func TestFidelitySpecRemoved(t *testing.T) {
	wantDeltas(t, fidelityDeltas(t, nil, "specs/model.tla"), [3]string{DeltaSpecRemoved, "specs/model.tla", "TLA+ module deleted"})
	// Negative control: an added module is no delta.
	wantDeltas(t, fidelityDeltas(t, map[string]string{"specs/other.tla": fidelityTLA}))
}

// test_bounds_shrunk
func TestFidelityBoundsShrunk(t *testing.T) {
	smaller := strings.Replace(strings.Replace(fidelityCFG, "MaxEpoch = 2", "MaxEpoch = 1", 1), "{r1, r2}", "{r1}", 1)
	got := fidelityDeltas(t, map[string]string{"specs/model.cfg": smaller})
	wantDeltas(t, got,
		[3]string{DeltaBoundsShrunk, "specs/model.cfg", "CONSTANT MaxEpoch"},
		[3]string{DeltaBoundsShrunk, "specs/model.cfg", "CONSTANT Runs"})
	if got[0].Before != "2" || got[0].After != "1" || got[1].Before != "{r1, r2}" || got[1].After != "{r1}" {
		t.Fatalf("deltas = %+v", got)
	}
	// Negative control: a larger bound, or another model value, is no delta.
	larger := strings.Replace(strings.Replace(fidelityCFG, "MaxEpoch = 2", "MaxEpoch = 3", 1), "{r1, r2}", "{r1, r2, r3}", 1)
	wantDeltas(t, fidelityDeltas(t, map[string]string{"specs/model.cfg": strings.Replace(larger, `"none"`, `"other"`, 1)}))
}

// test_cosmetic_diff_yields_no_finding
func TestFidelityCosmeticDiffYieldsNoDelta(t *testing.T) {
	r := strings.NewReplacer(
		"(* An abstract writer model. *)", "(* Reworded. *)",
		`\* the fence`, `\* a new comment`,
		`    /\ epoch \in 1 .. MaxEpoch`, `    /\   epoch \in 1 .. MaxEpoch`,
		"Next == epoch' = epoch + 1", "Next == epoch' = epoch + 2",
	)
	wantDeltas(t, fidelityDeltas(t, map[string]string{
		"specs/model.tla": r.Replace(fidelityTLA),
		"specs/model.cfg": strings.NewReplacer(`\* CI bounds.`, `\* CI bounds, reworded.`, "    TypeOK\n    OneWriter\n", "    OneWriter\n    TypeOK\n").Replace(fidelityCFG),
		"specs/BUILD": strings.Replace(fidelityBUILD, "    name = \"model_test\",\n    cfg = \"model.cfg\",",
			"    # The CI bound.\n    cfg = \"model.cfg\",\n    name = \"model_test\",", 1),
		"src/other.go":         "package engine\n\nfunc Other() { return }\n",
		"tools/downloader.cfg": "rewrite a c\n",
	}))
}

func TestFidelityAnchoredFileTouched(t *testing.T) {
	got := fidelityDeltas(t, map[string]string{"src/engine.go": fidelityEngine + "\n// changed\n", "src/other.go": "package engine\n"})
	wantDeltas(t, got, [3]string{DeltaAnchoredFileTouched, "src/engine.go", "specs/model.tla anchors Claim, Release"})
	if got[0].Spec != "specs/model.tla" || !reflect.DeepEqual(got[0].Anchors, []string{"Claim", "Release"}) {
		t.Fatalf("delta = %+v", got[0])
	}
	// A lock that the head adds anchors too, and a spec named beside its
	// lock resolves to the lock's directory (bazel/tla/drift.py).
	base, head := fidelityBase(), fidelityBase()
	delete(base, "specs/tla-manifest.lock.json")
	head["specs/tla-manifest.lock.json"] = []byte(`{"version":1,"spec":"model.tla","anchors":[{"name":"Other","file":"src/other.go"}]}`)
	head["src/other.go"] = []byte("package engine\n")
	wantDeltas(t, mustAudit(t, base, head), [3]string{DeltaAnchoredFileTouched, "src/other.go", "specs/model.tla anchors Other"})
	// A deleted anchored file is touched.
	wantDeltas(t, fidelityDeltas(t, nil, "src/engine.go"), [3]string{DeltaAnchoredFileTouched, "src/engine.go", "specs/model.tla anchors Claim, Release"})
	// Negative controls: an unanchored file, and an unchanged anchored file
	// beside a lock that does not parse.
	wantDeltas(t, fidelityDeltas(t, map[string]string{"src/other.go": "package engine\n"}))
	wantDeltas(t, fidelityDeltas(t, map[string]string{"specs/tla-manifest.lock.json": "{"}))
}

func TestFidelityTextIsBounded(t *testing.T) {
	long := strings.Replace(fidelityTLA, "    /\\ owner \\in Runs \\cup {0}\n", "    /\\ owner \\in Runs \\cup {"+strings.Repeat("0, ", 2000)+"0}\n", 1)
	base, head := fidelityBase(), fidelityBase()
	base["specs/model.tla"] = []byte(long)
	got := mustAudit(t, base, head)
	if len(got) != 1 || len([]rune(got[0].Before)) != maxFidelityText {
		t.Fatalf("deltas = %d, before runes = %d", len(got), len([]rune(got[0].Before)))
	}
}

func TestFidelityAuditIsDeterministicAndSorted(t *testing.T) {
	changes := map[string]string{
		"specs/model.cfg": strings.Replace(strings.Replace(fidelityCFG, "    OneWriter\n", "", 1), "MaxEpoch = 2", "MaxEpoch = 1", 1),
		"specs/BUILD":     strings.Replace(fidelityBUILD, "        (\"no_fence\", \"OneWriter\"),\n", "", 1),
		"src/engine.go":   "package engine\n",
	}
	want := fidelityDeltas(t, changes, "specs/model_bug_no_fence.cfg")
	wantDeltas(t, want,
		[3]string{DeltaTLCTestRemoved, "specs/BUILD", "tlc_test model_bug_no_fence_test"},
		[3]string{DeltaBoundsShrunk, "specs/model.cfg", "CONSTANT MaxEpoch"},
		[3]string{DeltaInvariantRemoved, "specs/model.cfg", "OneWriter is no longer checked"},
		[3]string{DeltaConfigRemoved, "specs/model_bug_no_fence.cfg", "TLC config deleted"},
		[3]string{DeltaAnchoredFileTouched, "src/engine.go", "specs/model.tla anchors Claim, Release"})
	for range 20 {
		if got := fidelityDeltas(t, changes, "specs/model_bug_no_fence.cfg"); !reflect.DeepEqual(got, want) {
			t.Fatalf("a second audit gave %+v", got)
		}
	}
	if same := mustAudit(t, fidelityBase(), maps.Clone(fidelityBase())); len(same) != 0 {
		t.Fatalf("equal snapshots gave %+v", same)
	}
}
