package review

import (
	"io/fs"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

func TestEmbeddedModules(t *testing.T) {
	if moduleErr != nil {
		t.Fatal(moduleErr)
	}
}

const sampleSkill = `---
name: Sample
description: Review sample changes.
paths:
  - "**/sample/*.go"
  - "sample.yaml"
---

Check the sample.
`

func TestReviewSkillSelection(t *testing.T) {
	m, err := loadModules(fstest.MapFS{
		"skills/a.md": {Data: []byte(sampleSkill)},
		"skills/b.md": {Data: []byte(strings.Replace(sampleSkill, "Sample", "Another", 1))},
	})
	if err != nil {
		t.Fatal(err)
	}
	render := func(files []PullRequestFile) string {
		var b strings.Builder
		writeSkills(&b, m.skills, extractChangedPaths(files))
		return b.String()
	}
	files := []PullRequestFile{{Path: "other.go", Patch: "+sample.yaml"}, {Path: "sample/nested/test.go"}}
	if got := render(files); got != "" {
		t.Errorf("unrelated paths selected skills: %q", got)
	}
	const want = "\n## Another\n\nCheck the sample.\n\n## Sample\n\nCheck the sample.\n"
	files[0].PreviousPath = "sample.yaml"
	if got := render(files); got != want {
		t.Errorf("rename selected %q, want %q", got, want)
	}
	files = append(files, PullRequestFile{Path: "src/sample/a.go"}, PullRequestFile{Path: "sample/b.go"})
	slices.Reverse(files)
	if got := render(files); got != want {
		t.Errorf("multiple matches selected %q, want %q", got, want)
	}
}

func TestInvalidSkillsFailValidationAndStayOutOfPrompts(t *testing.T) {
	for _, bad := range []string{
		"no front matter",
		strings.Replace(sampleSkill, "name: Sample", "name:", 1),
		strings.Replace(sampleSkill, "description: Review sample changes.", "description: |\n  one\n  two", 1),
		strings.Replace(sampleSkill, "paths:", "unknown:", 1),
		strings.Replace(sampleSkill, "sample.yaml", "[", 1),
		strings.Replace(sampleSkill, "Check the sample.", "", 1),
		sampleSkill + strings.Repeat("x", maxSkillBytes),
	} {
		m, err := loadModules(fstest.MapFS{
			"skills/bad.md":  {Data: []byte(bad)},
			"skills/good.md": {Data: []byte(sampleSkill)},
		})
		if err == nil || !strings.Contains(err.Error(), "skills/bad.md") || len(m.skills) != 1 || m.skills[0].Name != "Sample" {
			t.Errorf("bad skill %q: skills=%v, error=%v", bad, m.skills, err)
		}
	}
}

func TestReviewSkillsFitAsWholeSections(t *testing.T) {
	s, err := parseSkill([]byte(sampleSkill + strings.Repeat("x", maxSkillBytes-len(sampleSkill))))
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	writeSkills(&b, []skill{s, s, s}, []string{"sample.yaml"})
	if b.Len() > maxSkillsBytes || strings.Count(b.String(), s.body) != 2 || !strings.HasSuffix(b.String(), s.body+"\n") {
		t.Errorf("expected two complete skills, got %d bytes", b.Len())
	}
}

// Changing only whitespace leaves the canonical prompts unchanged. Every
// module source must still invalidate the fingerprint, including the list.
func TestPromptFingerprintCoversAllModules(t *testing.T) {
	files := make(map[string][]byte)
	for _, pattern := range []string{"skills/*.md", "precheck_*.go"} {
		names, err := fs.Glob(moduleFiles, pattern)
		if err != nil {
			t.Fatal(err)
		}
		before := len(files)
		for _, name := range names {
			if strings.HasSuffix(name, "_test.go") {
				continue
			}
			files[name], err = moduleFiles.ReadFile(name)
			if err != nil {
				t.Fatal(err)
			}
		}
		if len(files) == before {
			t.Fatalf("no embedded module matches %s", pattern)
		}
	}
	if promptFingerprint(ComputeDigest(files)) != PromptFingerprint() {
		t.Fatal("the worker fingerprint does not cover exactly the embedded modules")
	}
	for name, original := range files {
		files[name] = append(original, '\n')
		if promptFingerprint(ComputeDigest(files)) == PromptFingerprint() {
			t.Errorf("changing %s did not change the fingerprint", name)
		}
		files[name] = original
	}
}
