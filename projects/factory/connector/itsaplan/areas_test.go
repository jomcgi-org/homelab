package itsaplan

import (
	"context"
	"reflect"
	"testing"
)

func TestPathArea(t *testing.T) {
	for path, want := range map[string]string{
		"projects/factory/connector/dispatch/engine.go":   "Factory",
		"projects/factory-storyboard/main.go":             "Factory",
		"projects/factory-explore-site/index.html":        "Factory",
		"projects/factory-something-new/x":                "Factory",
		"projects/mcp/server.go":                          "Factory",
		"REVIEW.md":                                       "Factory",
		"AGENTS.md":                                       "Factory",
		"projects/factory-cluster/README.md":              "Cluster",
		"projects/home-cluster/values.yaml":               "Cluster",
		"projects/platform/x":                             "Cluster",
		"projects/operators/x":                            "Cluster",
		"projects/platform-factory/x":                     "Sandboxes",
		"projects/firecracker/x":                          "Sandboxes",
		"projects/jomcgi-site/src/page.tsx":               "Site",
		"bazel/tools/x.bzl":                               "Build",
		"MODULE.bazel":                                    "Build",
		".github/workflows/ci.yaml":                       "Build",
		"projects/shared/x":                               "Build",
		"tools/x":                                         "Build",
		"BUILD":                                           "Build",
		"package.json":                                    "Build",
		"pnpm-lock.yaml":                                  "",
		"docs/writing.md":                                 "Docs",
		"projects/hindsight-discord/x":                    "Hindsight",
		"projects/home-assistant/x":                       "Home Assistant",
		"projects/grimoire/x":                             "Grimoire",
		"projects/scotland-connector/x":                   "Scotland",
		"projects/stars-forecast/x":                       "Forecasts",
		"projects/capacity-forecast/x":                    "Forecasts",
		"projects/hikes/x":                                "Trips",
		"projects/trips/x":                                "Trips",
		"projects/design-system/x":                        "",
		"README.md":                                       "",
		"projects/BUILD":                                  "Build",
		"projects/factory/chart/files/itsaplan/bootstrap": "Factory",
	} {
		if got := PathArea(path); got != want {
			t.Errorf("PathArea(%q) = %q, want %q", path, got, want)
		}
	}
}

func TestChooseAreaCountsChangedLines(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files []ChangedFile
		want  string
	}{
		{"none", nil, ""},
		{"unmapped only", []ChangedFile{{"pnpm-lock.yaml", 5000}, {"README.md", 3}}, ""},
		{"most lines win over most files", []ChangedFile{
			{"docs/a.md", 1},
			{"docs/b.md", 1},
			{"docs/c.md", 1},
			{"projects/jomcgi-site/x.tsx", 10},
		}, "Site"},
		{"lock file ignored", []ChangedFile{{"pnpm-lock.yaml", 9000}, {"projects/hindsight/x.py", 2}}, "Hindsight"},
		{"lines summed per area", []ChangedFile{
			{"projects/factory/a.go", 6}, {"AGENTS.md", 6}, {"projects/home-cluster/v.yaml", 10},
		}, "Factory"},
		{"tie goes to the earlier area", []ChangedFile{{"docs/a.md", 4}, {"projects/factory/a.go", 4}}, "Factory"},
		{"zero-line rename still counts", []ChangedFile{{"projects/grimoire/x", 0}}, "Grimoire"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ChooseArea(tc.files); got != tc.want {
				t.Fatalf("ChooseArea = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestIssueTagWritesUseTheCoordinator(t *testing.T) {
	var got seen
	c := server(t, 200, `{"ok":true}`, &got)
	if err := c.SetIssueField(context.Background(), 41, 1, "https://jomcgi.dev/factory/issues/HOME-41"); err != nil {
		t.Fatal(err)
	}
	if got.method != "PUT" || got.path != "/issues/41/fields/1" || got.key != "k-coord" ||
		!reflect.DeepEqual(got.body, map[string]any{"value": "https://jomcgi.dev/factory/issues/HOME-41"}) {
		t.Fatalf("field request = %+v", got)
	}
	c = server(t, 200, `{"updated":1}`, &got)
	if err := c.AddIssueLabels(context.Background(), "HOME", 41, 9); err != nil {
		t.Fatal(err)
	}
	if got.method != "POST" || got.path != "/projects/HOME/issues/bulk/labels" || got.key != "k-coord" ||
		!reflect.DeepEqual(got.body, map[string]any{"ids": []any{41.0}, "add": []any{9.0}}) {
		t.Fatalf("label request = %+v", got)
	}
}

func TestProjectDecodesAreaGroupAndFields(t *testing.T) {
	var got seen
	c := server(t, 200, `{"labels":[{"id":9,"name":"Factory","groupId":1,"color":"#fff"},{"id":4,"name":"deferred","groupId":null}],
		"labelGroups":[{"id":1,"name":"Area","color":"#000"}],
		"customFields":[{"id":1,"name":"Factory page","fieldType":"url","showInBody":false}]}`, &got)
	p, err := c.GetProject(context.Background(), "HOME")
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Labels) != 2 || p.Labels[0].GroupID == nil || *p.Labels[0].GroupID != 1 || p.Labels[1].GroupID != nil ||
		!reflect.DeepEqual(p.LabelGroups, []LabelGroup{{1, "Area"}}) ||
		!reflect.DeepEqual(p.CustomFields, []CustomField{{1, "Factory page", "url"}}) {
		t.Fatalf("project = %+v", p)
	}
}
