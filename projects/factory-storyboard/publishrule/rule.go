// Package publishrule is the storyboard's publish rule for an issue, read
// from rule.json. The publisher (publisher.py) and the connector, which
// records the result for factory-db row security (HOME-1163), both read
// that one file. cases.json holds the cases both implementations must
// agree on.
package publishrule

import (
	_ "embed"
	"encoding/json"
	"slices"
	"strings"
)

//go:embed rule.json
var raw []byte

type rule struct {
	Projects       []string `json:"projects"`
	WithheldLabels []string `json:"withheldLabels"`
}

var published = mustParse(raw)

func mustParse(b []byte) rule {
	var r rule
	if err := json.Unmarshal(b, &r); err != nil || len(r.Projects) == 0 || len(r.WithheldLabels) == 0 {
		panic("publishrule: invalid rule.json")
	}
	return r
}

// Withheld reports whether the storyboard withholds an issue of project
// with these label names, and why: "project:<key>" for a project it does
// not publish, or "label:<name>" for the first withheld label. Label names
// compare case-insensitively; project keys compare exactly.
func Withheld(project string, labels []string) (bool, string) {
	if !slices.Contains(published.Projects, project) {
		return true, "project:" + project
	}
	for _, label := range labels {
		for _, w := range published.WithheldLabels {
			if strings.EqualFold(label, w) {
				return true, "label:" + label
			}
		}
	}
	return false, ""
}
