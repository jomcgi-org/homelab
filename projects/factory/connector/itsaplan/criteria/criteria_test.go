package criteria

import "testing"

func TestCountOnlyEligibleItems(t *testing.T) {
	const description = "Done when:\n1.\t\tfirst\n   continuation\n2.\tsecond\n3.     third\n   continuation"
	got := Count(description)
	if got != 1 {
		t.Fatalf("count = %d, want 1", got)
	}
	if items := Parse(description, false); len(items) != 0 {
		t.Fatalf("whole-list parser accepted %q", items)
	}
}
