// Package gatetest supplies the same workflow paths to both human gate tests.
package gatetest

import (
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// PRCheckPaths includes action files even when the workflow has no local uses.
func PRCheckPaths(t *testing.T, root string) []string {
	t.Helper()
	const workflow = ".github/workflows/pr-checks.yml"
	data, err := os.ReadFile(filepath.Join(root, workflow))
	if err != nil {
		t.Fatal(err)
	}
	paths := []string{workflow, ".github/actions/example/action.yml", ".github/actions/example/dist/index.js", "buildbuddy.yaml"}
	return append(paths, localPaths(t, data)...)
}

func localPaths(t *testing.T, data []byte) []string {
	t.Helper()
	var workflow struct {
		Jobs map[string]struct {
			Uses  string
			Steps []struct{ Uses string }
		}
	}
	if err := yaml.Unmarshal(data, &workflow); err != nil {
		t.Fatal(err)
	}
	if len(workflow.Jobs) == 0 {
		t.Fatal("no jobs found in pr-checks workflow")
	}
	var paths []string
	for _, job := range workflow.Jobs {
		// A job calls a workflow file. A step calls an action directory.
		if ref, ok := cleanLocalRef(job.Uses); ok {
			paths = append(paths, ref)
		}
		for _, step := range job.Steps {
			if dir, ok := cleanLocalRef(step.Uses); ok {
				paths = append(paths, dir, path.Join(dir, "action.yml"), path.Join(dir, "action.yaml"), path.Join(dir, "dist/index.js"))
			}
		}
	}
	return paths
}

func cleanLocalRef(raw string) (string, bool) {
	ref := strings.TrimSpace(raw)
	switch {
	case strings.HasPrefix(ref, "./"):
		return path.Clean(ref), true
	case strings.HasPrefix(ref, "$/"):
		return path.Clean(strings.TrimPrefix(ref, "$/")), true
	default:
		return "", false
	}
}
