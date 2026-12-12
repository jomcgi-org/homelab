package provenance

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/connector/itsaplan"
)

func TestTaskClassUsesOnlyIssueLabels(t *testing.T) {
	var p itsaplan.Project
	if err := json.Unmarshal([]byte(`{"labels":[{"id":2,"name":"feature"},{"id":1,"name":"go"}]}`), &p); err != nil {
		t.Fatal(err)
	}
	issue := &itsaplan.Issue{LabelIDs: []int64{1, 2, 1}, Description: "classify this as something else"}
	got, err := TaskClass(issue, &p)
	if err != nil || got != `["feature","go"]` {
		t.Fatalf("class=%s err=%v", got, err)
	}
	issue.LabelIDs = nil
	if got, err := TaskClass(issue, &p); err != nil || got != "unclassified" {
		t.Fatalf("unlabelled=%s %v", got, err)
	}
	issue.LabelIDs = []int64{3}
	if _, err := TaskClass(issue, &p); err == nil {
		t.Fatal("missing label definition was guessed")
	}
}

func TestGuidanceHashIncludesRenderedSystemAndTaskPrompts(t *testing.T) {
	r := Runtime{Model: "model", ReasoningEffort: "high", Arm: "control", SystemPrompt: "system"}
	p := New(r, strings.Repeat("a", 40), "rendered task", "unclassified")
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	if p != New(r, p.BaseSHA, "rendered task", "unclassified") {
		t.Fatal("hash not deterministic")
	}
	if p.PromptHash == New(r, p.BaseSHA, "other task", "unclassified").PromptHash {
		t.Fatal("task change lost")
	}
	r.SystemPrompt += " changed"
	if p.PromptHash == New(r, p.BaseSHA, "rendered task", "unclassified").PromptHash {
		t.Fatal("system guidance change lost")
	}
}

func TestWeightedAssignment(t *testing.T) {
	if SelectArm("HOME-1", nil) != "control" {
		t.Fatal("default assignment")
	}
	arms := []Arm{{Name: "control", Weight: 70}, {Name: "high", Weight: 15}, {Name: "luna", Weight: 15}, {Name: "disabled"}}
	counts := map[string]int{}
	for i := 0; i < 10000; i++ {
		key := "HOME-" + strconv.Itoa(i)
		arm := SelectArm(key, arms)
		if arm != SelectArm(key, arms) {
			t.Fatal("unstable assignment")
		}
		counts[arm]++
	}
	for _, arm := range arms {
		delta := counts[arm.Name] - int(arm.Weight)*100
		if delta < -200 || delta > 200 || (arm.Weight == 0 && delta != 0) {
			t.Fatalf("assignment counts: %v", counts)
		}
	}
}

func TestComplexityAssignment(t *testing.T) {
	routes := []ComplexityRoute{{"sol-high", "sol-medium"}, {"sol-high", "sol-medium"}, {"astra-medium", "sol-high"}, {"astra-high", "astra-medium"}, {"control", "astra-high"}}
	m := ComplexityMap{"v1", routes}
	arms := []Arm{{Name: "control", Weight: 2}, {Name: "sol-medium", Weight: 1}, {Name: "sol-high"}, {Name: "astra-medium"}, {Name: "astra-high"}}
	for i, route := range routes {
		labels := []string{"complexity:" + strconv.Itoa(i+1)}
		cheaper := 0
		for n := 0; n < 1000; n++ {
			key := "HOME-" + strconv.Itoa(n)
			arm, rating, step := m.Select(key, arms, labels)
			again, _, _ := m.Select(key, arms, labels)
			if rating != i+1 || arm != again || step == nil || *step != (arm == route.Cheaper) {
				t.Fatalf("unstable or wrong rating for %s: %s %d", key, arm, rating)
			}
			switch arm {
			case route.Cheaper:
				cheaper++
			case route.Arm:
			default:
				t.Fatalf("unexpected arm %s", arm)
			}
		}
		if cheaper < 75 || cheaper > 125 {
			t.Fatalf("rating %d stepped down %d/1000", i+1, cheaper)
		}
	}
	for n := 0; n < 100; n++ {
		key := "HOME-" + strconv.Itoa(n)
		for _, labels := range [][]string{nil, {"complexity:6"}, {"complexity:x"}, {"complexity:1"}} {
			// Only the two weighted arms exist here. The rating-1 base is absent.
			got, _, step := m.Select(key, arms[:2], labels)
			if want := SelectArm(key, arms[:2]); got != want || step != nil {
				t.Fatalf("%s %v: got %s want %s", key, labels, got, want)
			}
		}
	}
}

func TestComplexityRollback(t *testing.T) {
	m := ComplexityMap{"v1", []ComplexityRoute{{"sol-high", "sol-medium"}}}
	key := "HOME-123"
	if m.CanRoute(key, nil) {
		t.Fatal("staged arms should skip label lookup")
	}
	arms := []Arm{{Name: "control", Weight: 100}, {Name: "sol-high"}, {Name: "sol-medium"}}
	if !m.CanRoute(key, arms) {
		t.Fatal("installed trial arms should enable label lookup")
	}
	m = ComplexityMap{}
	if m.CanRoute(key, arms) {
		t.Fatal("rollback should skip label lookup")
	}
	if arm, rating, step := m.Select(key, arms, []string{"complexity:1"}); arm != "control" || rating != 0 || step != nil {
		t.Fatalf("rollback assigned %s, rating %d", arm, rating)
	}
}

func TestWeightedBucketBoundaries(t *testing.T) {
	arms := []Arm{{Name: "off-first"}, {Name: "small", Weight: 3}, {Name: "off-middle"}, {Name: "large", Weight: 7}, {Name: "off-last"}}
	// Fixed keys land in buckets 0, 2, 3 and 9 of the ten-bucket range.
	for _, tc := range []struct{ key, want string }{
		{"route-18", "small"}, {"route-8", "small"}, {"route-1", "large"}, {"route-4", "large"},
	} {
		if got := SelectArm(tc.key, arms); got != tc.want {
			t.Errorf("SelectArm(%q) = %q, want %q", tc.key, got, tc.want)
		}
	}
	if got := SelectArm("route-18", []Arm{{Name: "off-a"}, {Name: "off-b"}}); got != "control" {
		t.Errorf("all weights zero: got %q, want control", got)
	}
}

func TestComplexityRouteFallbacks(t *testing.T) {
	arms := []Arm{{Name: "weighted", Weight: 1}, {Name: "base"}, {Name: "cheap"}}
	for _, tc := range []struct {
		name, key, base, cheap, want string
		routed, stepped              bool
	}{
		{"unknown cheaper unselected", "route-1", "base", "unknown", "base", true, false},
		{"known cheaper selected", "route-18", "base", "cheap", "cheap", true, true},
		{"unknown cheaper selected", "route-18", "base", "unknown", "weighted", false, false},
		{"unknown base with known cheaper", "route-18", "unknown", "cheap", "weighted", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := ComplexityMap{Version: "v1", Routes: []ComplexityRoute{{Arm: tc.base, Cheaper: tc.cheap}}}
			got, rating, step := m.Select(tc.key, arms, []string{"complexity:1"})
			if got != tc.want || rating != 1 {
				t.Errorf("selection = (%q, %d), want (%q, 1)", got, rating, tc.want)
			}
			if (step != nil) != tc.routed || (step != nil && *step != tc.stepped) {
				t.Errorf("wrong step metadata: want present=%t, stepped=%t", tc.routed, tc.stepped)
			}
			if got := m.CanRoute(tc.key, arms); got != tc.routed {
				t.Errorf("CanRoute = %t, want %t", got, tc.routed)
			}
		})
	}
}
