package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/jomcgi/homelab/projects/factory/v2/evaluation"
	"gopkg.in/yaml.v3"
)

// Only Gate 1 runs here. Keep the reviewed exceptions outside the strict
// experiment_contract_v1 schema and out of the oracle's command line.
type contract struct {
	Schema    string   `yaml:"schema"`
	Editable  []string `yaml:"editable_paths"`
	Immutable []string `yaml:"immutable_paths"`
	Gate      gate     `yaml:"correctness_gate"`
	Evaluator struct {
		Mode string `yaml:"mode"`
	} `yaml:"evaluator"`
}

type gate struct {
	Timeout int                `yaml:"timeout_s"`
	Checks  []evaluation.Check `yaml:"checks"`
}

type exception struct {
	ID     string `yaml:"id" json:"id"`
	Reason string `yaml:"reason" json:"reason"`
}

func readYAML(root *os.Root, path string, dest any, strict bool) error {
	f, err := root.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	d := yaml.NewDecoder(f)
	d.KnownFields(strict)
	if err := d.Decode(dest); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if !errors.Is(d.Decode(new(yaml.Node)), io.EOF) {
		return fmt.Errorf("%s: expected one YAML document", path)
	}
	return nil
}

func loadContract(root *os.Root, path string) (contract, error) {
	var c contract
	if err := readYAML(root, path, &c, false); err != nil {
		return c, err
	}
	if c.Schema != "experiment_contract_v1" || (c.Evaluator.Mode != "" && c.Evaluator.Mode != "offline") {
		return c, errors.New("expected an offline experiment_contract_v1")
	}
	if len(c.Editable) == 0 || len(c.Gate.Checks) == 0 || c.Gate.Timeout <= 0 || c.Gate.Timeout > 3000 {
		return c, errors.New("need editable_paths, correctness_gate.checks and timeout_s in [1, 3000]")
	}
	for _, check := range c.Gate.Checks {
		if strings.TrimSpace(check.Name) == "" || strings.TrimSpace(check.Cmd) == "" {
			return c, errors.New("each check needs a name and cmd")
		}
	}
	return c, nil
}

func loadExceptions(root *os.Root, path string) (map[string]string, error) {
	accepted := map[string]string{}
	if path == "" {
		return accepted, nil
	}
	var list []exception
	if err := readYAML(root, path, &list, true); err != nil {
		return nil, err
	}
	for _, entry := range list {
		if strings.TrimSpace(entry.ID) == "" || strings.TrimSpace(entry.Reason) == "" || accepted[entry.ID] != "" {
			return nil, fmt.Errorf("%s: each survivor needs a unique id and a reason", path)
		}
		accepted[entry.ID] = entry.Reason
	}
	return accepted, nil
}

// Match worker/experiment/paths.go. Only * and the full segment ** are
// special. Immutable paths also protect all their descendants.
func patterns(paths []string, immutable bool) ([]*regexp.Regexp, error) {
	var result []*regexp.Regexp
	for _, p := range paths {
		if !fs.ValidPath(p) || p == "." || strings.ContainsAny(p, "\\\n\r\t") {
			return nil, fmt.Errorf("expected a clean relative path: %q", p)
		}
		expr := "^"
		// Prefix every segment with /, including the first. Then ** can
		// consume zero segments in any position, including at the end.
		for _, s := range strings.Split(p, "/") {
			if s == "**" {
				expr += "(?:/[^/]+)*"
				continue
			}
			if strings.Contains(s, "**") {
				return nil, fmt.Errorf("** must be a full segment: %q", p)
			}
			expr += "/" + strings.ReplaceAll(regexp.QuoteMeta(s), `\*`, "[^/]*")
		}
		if immutable {
			expr += "(?:/.*)?"
		}
		re, err := regexp.Compile(expr + "$")
		if err != nil {
			return nil, err
		}
		result = append(result, re)
	}
	return result, nil
}

type source struct {
	path string
	data []byte
	mode fs.FileMode
}

type snapshot struct {
	files    []source
	editable []source
}

// Take one snapshot of regular files. Never follow a directory link or
// recreate a link that a gate could write through into the checkout.
func capture(root *os.Root, c contract) (snapshot, error) {
	var tree snapshot
	edit, err := patterns(c.Editable, false)
	if err != nil {
		return tree, err
	}
	// The evaluator, the experiment implementation and specs are immutable
	// in every contract (worker/experiment/paths.go).
	protected, err := patterns(append(c.Immutable, "**/specs/**", "**/*_test.go",
		"projects/factory/v2/evaluation", "projects/factory/v2/turn-agent",
		"projects/factory/v2/worker/experiment"), true)
	if err != nil {
		return tree, err
	}
	matched := make([]bool, len(edit))
	err = fs.WalkDir(root.FS(), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Name() == ".git" {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		candidate := "/" + path
		selected := false
		for i, re := range edit {
			if re.MatchString(candidate) {
				matched[i] = true
				selected = true
			}
		}
		if !d.Type().IsRegular() {
			if selected {
				return fmt.Errorf("%s: editable input is not a regular file", path)
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		b, err := root.ReadFile(path)
		if err != nil {
			return err
		}
		f := source{path, b, info.Mode().Perm()}
		tree.files = append(tree.files, f)
		if !selected || slices.ContainsFunc(protected, func(re *regexp.Regexp) bool { return re.MatchString(candidate) }) {
			return nil
		}
		if filepath.Ext(path) == ".go" || filepath.Ext(path) == ".rs" {
			tree.editable = append(tree.editable, f)
		}
		return nil
	})
	if err != nil {
		return tree, err
	}
	for i, ok := range matched {
		if !ok {
			return tree, fmt.Errorf("editable_paths: %q matched no files", c.Editable[i])
		}
	}
	if len(tree.editable) == 0 {
		return tree, errors.New("no editable Go or Rust files")
	}
	slices.SortFunc(tree.editable, func(a, b source) int { return strings.Compare(a.path, b.path) })
	return tree, nil
}
