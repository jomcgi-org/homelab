package itsaplan

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// The Area label group and the Factory page field in HOME (HOME-965). The
// itsaplan bootstrap creates both from the chart's itsaplan.bootstrap values;
// keep these names equal to those values.
const (
	AreaGroup        = "Area"
	FactoryPageField = "Factory page"
)

// ProjectLabel is a project label. GroupID is null for a label in no group.
type ProjectLabel struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	GroupID *int64 `json:"groupId"`
}

// LabelGroup is a project's named group of labels.
type LabelGroup struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// CustomField is a project's custom issue field.
type CustomField struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	FieldType string `json:"fieldType"`
}

// SetIssueField sets one text-like custom field value on an issue as the
// coordinator. It needs work_items edit in the issue's project. Writing the
// same value again changes nothing.
func (c *Client) SetIssueField(ctx context.Context, issueID, fieldID int64, value string) error {
	return c.do(ctx, c.Coordinator, http.MethodPut,
		"/issues/"+strconv.FormatInt(issueID, 10)+"/fields/"+strconv.FormatInt(fieldID, 10),
		map[string]string{"value": value}, nil)
}

// AddIssueLabels adds labels to one issue as the coordinator and keeps the
// labels it already has. It needs work_items edit in the project.
func (c *Client) AddIssueLabels(ctx context.Context, project string, issueID int64, labelIDs ...int64) error {
	return c.do(ctx, c.Coordinator, http.MethodPost, "/projects/"+url.PathEscape(project)+"/issues/bulk/labels",
		map[string][]int64{"ids": {issueID}, "add": labelIDs}, nil)
}

// ChangedFile is one file of a merged pull request and its changed lines
// (additions plus deletions).
type ChangedFile struct {
	Path  string
	Lines int
}

// areaOrder breaks a tie in changed lines.
var areaOrder = []string{
	"Factory", "Sandboxes", "Cluster", "Site", "Build", "Docs", "Hindsight",
	"Home Assistant", "Grimoire", "Scotland", "Forecasts", "Trips",
}

// areaOf maps a directory under projects/, or a top-level file or directory,
// to its Area label. Joe's table in HOME-965.
var areaOf = map[string]string{
	"factory":              "Factory",
	"factory-public":       "Factory",
	"factory-storyboard":   "Factory",
	"factory-explore":      "Factory",
	"factory-explore-site": "Factory",
	"factory-landing":      "Factory",
	"mcp":                  "Factory",
	"REVIEW.md":            "Factory",
	"AGENTS.md":            "Factory",
	"platform-factory":     "Sandboxes",
	"firecracker":          "Sandboxes",
	"home-cluster":         "Cluster",
	"factory-cluster":      "Cluster",
	"platform":             "Cluster",
	"operators":            "Cluster",
	"jomcgi-site":          "Site",
	"bazel":                "Build",
	"MODULE.bazel":         "Build",
	".github":              "Build",
	"shared":               "Build",
	"tools":                "Build",
	"BUILD":                "Build",
	"package.json":         "Build",
	"docs":                 "Docs",
	"hindsight":            "Hindsight",
	"hindsight-discord":    "Hindsight",
	"home-assistant":       "Home Assistant",
	"grimoire":             "Grimoire",
	"scotland-connector":   "Scotland",
	"capacity-forecast":    "Forecasts",
	"stars-forecast":       "Forecasts",
	"trips":                "Trips",
	"hikes":                "Trips",
}

// PathArea is the Area label for one repository path, or "" for a path no
// area covers (pnpm-lock.yaml among them).
func PathArea(path string) string {
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	key := parts[0]
	if key == "projects" && len(parts) > 1 {
		key = parts[1]
	}
	if area, ok := areaOf[key]; ok {
		return area
	}
	if strings.HasPrefix(key, "factory") {
		return "Factory"
	}
	return ""
}

// ChooseArea is the area with the most changed lines among the files, or ""
// when no file maps to an area. A tie goes to the area listed first.
func ChooseArea(files []ChangedFile) string {
	lines := map[string]int{}
	for _, f := range files {
		if area := PathArea(f.Path); area != "" {
			lines[area] += f.Lines
		}
	}
	best := ""
	for _, area := range areaOrder {
		if n, ok := lines[area]; ok && (best == "" || n > lines[best]) {
			best = area
		}
	}
	return best
}
