package review

import (
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

const (
	maxSkillBytes  = 2 * 1024 // One file, including front matter.
	maxSkillsBytes = 4 * 1024 // All selected sections, including headings.
)

// Both the prompt and its fingerprint use the files built into the worker.
//
//go:embed skills/*.md precheck_*.go
var moduleFiles embed.FS

var modules, moduleErr = loadModules(moduleFiles)

type promptModules struct {
	skills []skill
	digest string
}

type skill struct {
	Name        string   `yaml:"name"`
	Description string   `yaml:"description"`
	Paths       []string `yaml:"paths"`
	body        string
}

// loadModules keeps valid skills available for live reviews. TestEmbeddedModules
// reports every invalid file. Hash the sources even when no fixture selects them.
func loadModules(source fs.FS) (promptModules, error) {
	var m promptModules
	var problems []error
	files := make(map[string][]byte)
	err := fs.WalkDir(source, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		data, err := fs.ReadFile(source, name)
		if err != nil {
			return err
		}
		files[name] = data
		if strings.HasSuffix(name, ".md") {
			s, err := parseSkill(data)
			if err != nil {
				problems = append(problems, fmt.Errorf("%s: %w", name, err))
			} else {
				m.skills = append(m.skills, s)
			}
		}
		return nil
	})
	m.digest = ComputeDigest(files)
	// WalkDir visits files in path order. Keep that order for equal names.
	slices.SortStableFunc(m.skills, func(a, b skill) int { return strings.Compare(a.Name, b.Name) })
	return m, errors.Join(append(problems, err)...)
}

func parseSkill(data []byte) (skill, error) {
	var s skill
	if len(data) > maxSkillBytes || !utf8.Valid(data) {
		return s, fmt.Errorf("expected UTF-8 and at most %d bytes", maxSkillBytes)
	}
	text, start := strings.CutPrefix(normalizeLineEndings(string(data)), "---\n")
	header, body, end := strings.Cut(text, "\n---\n")
	if !start || !end || strings.TrimSpace(body) == "" {
		return s, errors.New("expected YAML front matter and a skill body")
	}
	dec := yaml.NewDecoder(strings.NewReader(header))
	dec.KnownFields(true)
	if err := dec.Decode(&s); err != nil {
		return s, err
	}
	s.Name, s.Description = strings.TrimSpace(s.Name), strings.TrimSpace(s.Description)
	if s.Name == "" || s.Description == "" || strings.ContainsAny(s.Name+s.Description, "\r\n") || len(s.Paths) == 0 {
		return s, errors.New("expected a name, a one-line description and path globs")
	}
	for _, glob := range s.Paths {
		if _, err := path.Match(glob, ""); err != nil || strings.TrimSpace(glob) == "" || !isGitPath(glob) {
			return s, fmt.Errorf("invalid path glob %q", glob)
		}
	}
	s.body = strings.TrimSpace(body)
	return s, nil
}

func writeSkills(b *strings.Builder, skills []skill, paths []string) {
	left := maxSkillsBytes
	for _, s := range skills {
		if !slices.ContainsFunc(paths, func(p string) bool { return matchAnyGlob(s.Paths, p) }) {
			continue
		}
		section := "\n## " + s.Name + "\n\n" + s.body + "\n"
		if len(section) <= left {
			b.WriteString(section)
			left -= len(section)
		}
	}
}
