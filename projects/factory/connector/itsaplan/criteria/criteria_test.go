package criteria

import "testing"

func TestAdmissionCountsOnlyEligibleItems(t *testing.T) {
	got := parse("Done when:\n1.\t\tfirst\n   continuation\n2.\tsecond\n3.     third\n   continuation", false, true)
	if len(got) != 1 || got[0] != "second" {
		t.Fatalf("admission items = %q, want [second]", got)
	}
}
