package publishrule

import (
	_ "embed"
	"encoding/json"
	"testing"
)

//go:embed cases.json
var casesJSON []byte

// TestCases runs the cases that publisher_test.py also runs against
// public_issue, so the connector's flag and the storyboard agree.
func TestCases(t *testing.T) {
	var cases []struct {
		Project  string   `json:"project"`
		Labels   []string `json:"labels"`
		Withheld bool     `json:"withheld"`
		Reason   string   `json:"reason"`
	}
	if err := json.Unmarshal(casesJSON, &cases); err != nil || len(cases) == 0 {
		t.Fatalf("cases.json: %v", err)
	}
	for _, c := range cases {
		withheld, reason := Withheld(c.Project, c.Labels)
		if withheld != c.Withheld || reason != c.Reason {
			t.Errorf("Withheld(%q, %q) = %v, %q; want %v, %q", c.Project, c.Labels, withheld, reason, c.Withheld, c.Reason)
		}
	}
}
