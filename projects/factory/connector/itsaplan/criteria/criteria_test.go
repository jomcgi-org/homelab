package criteria

import "testing"

func TestCountOnlyEligibleItems(t *testing.T) {
	got := Parse("Done when:\n1.\t\tfirst\n   continuation\n2.\tsecond\n3.     third\n   continuation", false)
	if len(got) != 1 || got[0] != "second" {
		t.Fatalf("counted items = %q, want [second]", got)
	}
}
