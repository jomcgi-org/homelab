package criteria

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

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

func TestParseBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, description string
		want              []string
	}{
		{"different bullets", "Done when\n+ first\n* second", nil},
		{"different ordered delimiters", "Done when\n1) first\n2. second", nil},
		{"bullet then number", "Done when\n- first\n2. second", nil},
		{"CRLF", "Done when\r\n1) first\r\n   continued\r\n2) second", []string{"first continued", "second"}},
		{"CR", "Done when\r1) first\r   continued\r2) second", []string{"first continued", "second"}},
		{"continuation below code indent", "Done when\n- first\n     continued", []string{"first continued"}},
		{"continuation at code indent", "Done when\n- first\n      code", nil},
		{"comparison", "Done when\n- latency <200 ms", []string{"latency <200 ms"}},
		{"closing tag", "Done when\n- latency </em>", nil},
		{"equals underline", "Title\n=\nDone when\n- first", nil},
		{"short dash underline", "Title\n--\nDone when\n- first", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Parse(tc.description, true); !slices.Equal(got, tc.want) {
				t.Errorf("Parse = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestParseMaxItems(t *testing.T) {
	var description strings.Builder
	description.WriteString("Done when\n")
	var want []string
	for i := 1; i <= Max; i++ {
		item := fmt.Sprintf("item %d", i)
		fmt.Fprintf(&description, "%d. %s\n", i, item)
		want = append(want, item)
	}
	if got := Parse(description.String(), false); !slices.Equal(got, want) {
		t.Fatalf("Parse at Max = %q, want %q", got, want)
	}
	fmt.Fprintf(&description, "%d. extra", Max+1)
	if got := Parse(description.String(), false); len(got) != 0 {
		t.Errorf("Parse above Max = %q, want no criteria", got)
	}
}
