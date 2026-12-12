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

func TestWithheldBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name    string
		project string
		labels  []string
		reason  string
	}{
		{"empty project", "", nil, "project:"},
		{"padded project", "HOME ", nil, "project:HOME "},
		{"nil labels", "HOME", nil, ""},
		{"padded labels", "HOME", []string{" private", "security "}, ""},
		{"first matching input label", "HOME", []string{"", "INTSEC", "private"}, "label:INTSEC"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withheld, reason := Withheld(tc.project, tc.labels)
			if withheld != (tc.reason != "") || reason != tc.reason {
				t.Errorf("Withheld(%q, %q) = %v, %q; want %v, %q", tc.project, tc.labels, withheld, reason, tc.reason != "", tc.reason)
			}
		})
	}
}

func TestMustParseRejectsInvalidRule(t *testing.T) {
	for _, tc := range []struct{ name, input string }{
		{"malformed JSON", "{"},
		{"wrong label type", `{"projects":["HOME"],"withheldLabels":"private"}`},
		{"empty projects", `{"projects":[],"withheldLabels":["private"]}`},
		{"missing labels", `{"projects":["HOME"]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Error("mustParse accepted invalid rule")
				}
			}()
			mustParse([]byte(tc.input))
		})
	}
}
