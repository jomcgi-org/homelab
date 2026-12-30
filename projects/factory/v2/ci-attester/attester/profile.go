package attester

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	profileList     = "bazel/tools/ci/ci_profile_files.txt"
	workflowFile    = ".github/workflows/pr-checks.yml"
	maxProfileFiles = 64

	stepSummaryFile = "/tmp/pr-checks-summary.md"
)

// profileNames reads the paths of ci_profile_files.txt.
func profileNames(list []byte) ([]string, error) {
	var names []string
	for line := range strings.Lines(string(list)) {
		name := strings.TrimSpace(line)
		if name == "" || strings.HasPrefix(name, "#") {
			continue
		}
		if path.IsAbs(name) || path.Clean(name) != name || strings.HasPrefix(name, "..") ||
			slices.Contains(names, name) || len(names) == maxProfileFiles {
			return nil, fmt.Errorf("%s: line %q is not valid", profileList, name)
		}
		names = append(names, name)
	}
	for _, name := range []string{profileList, workflowFile} {
		if !slices.Contains(names, name) {
			return nil, fmt.Errorf("%s does not name %s", profileList, name)
		}
	}
	return names, nil
}

// profileDigest hashes the files as bazel/tools/ci/ci_profile_digest.py and
// CIProfileDigest of the review worker do.
func profileDigest(files map[string][]byte) string {
	h := sha256.New()
	for _, name := range slices.Sorted(maps.Keys(files)) {
		h.Write([]byte(name))
		h.Write([]byte{0})
		h.Write(files[name])
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// workflow has the parts of pr-checks.yml that decide what a runner executes.
type workflow struct {
	Env      map[string]string         `yaml:"env"`
	Defaults map[string]any            `yaml:"defaults"`
	Jobs     map[string]map[string]any `yaml:"jobs"`
}

type step struct {
	Name            string            `yaml:"name"`
	ID              string            `yaml:"id"`
	If              string            `yaml:"if"`
	Uses            string            `yaml:"uses"`
	With            map[string]any    `yaml:"with"`
	Env             map[string]string `yaml:"env"`
	Run             string            `yaml:"run"`
	ContinueOnError bool              `yaml:"continue-on-error"`
}

var jobKeys = []string{"if", "name", "runs-on", "steps", "timeout-minutes"}

// prChecks returns the command and the environment of a full pr-checks run of c.
// The scripts are those of the merge base, so the caller cannot choose any part of
// the command. A workflow with another shape is an error: GitHub then runs the
// checks alone.
func prChecks(source []byte, c Commit) ([]string, map[string]string, error) {
	fail := func(format string, args ...any) ([]string, map[string]string, error) {
		return nil, nil, fmt.Errorf(workflowFile+": "+format, args...)
	}
	var w workflow
	if err := yaml.Unmarshal(source, &w); err != nil {
		return fail("%w", err)
	}
	job := w.Jobs["pr-checks"]
	if len(w.Jobs) != 1 || job == nil || len(w.Env) > 0 || len(w.Defaults) > 0 {
		return fail("want the job pr-checks alone, with no env and no defaults")
	}
	for key := range job {
		if !slices.Contains(jobKeys, key) {
			return fail("the job has the unknown key %q", key)
		}
	}
	raw, err := yaml.Marshal(job["steps"])
	if err != nil {
		return fail("%w", err)
	}
	var steps []step
	decoder := yaml.NewDecoder(strings.NewReader(string(raw)))
	decoder.KnownFields(true)
	if err := decoder.Decode(&steps); err != nil {
		return fail("steps: %w", err)
	}

	checksEnv := map[string]string{
		"EVENT_NAME":     "pull_request",
		"PR_NUMBER":      "",
		"PR_BASE_SHA":    c.MergeBase,
		"PR_HEAD_SHA":    c.HeadSHA,
		"INPUT_REF":      "",
		"INPUT_BASE_REF": "",
		"INPUT_TARGET":   "",
		// An attested run always runs all the checks.
		"CANDIDATE_CI_ENABLED": "false",
	}
	var ids, scripts []string
	for _, s := range steps {
		if s.Run == "" && s.ContinueOnError {
			continue // It cannot fail the job.
		}
		if s.Run == "" || s.If != "" || s.ContinueOnError || s.Uses != "" || s.With != nil || strings.Contains(s.Run, "${{") {
			return fail("step %q is not a plain script", s.Name)
		}
		names := []string{}
		if s.ID == "checks" {
			names = slices.Sorted(maps.Keys(checksEnv))
		}
		if !slices.Equal(slices.Sorted(maps.Keys(s.Env)), names) {
			return fail("step %q has another environment than the attester sets", s.Name)
		}
		ids = append(ids, s.ID)
		scripts = append(scripts, s.Run)
	}
	if !slices.Equal(ids, []string{"state", "checks"}) {
		return fail("want the steps state and checks, got %q", ids)
	}
	env := maps.Clone(checksEnv)
	env["GITHUB_REPOSITORY"] = c.Repository
	env["GITHUB_SHA"] = c.HeadSHA
	env["GITHUB_STEP_SUMMARY"] = stepSummaryFile

	// GitHub also runs each script with `bash -e`, in a process of its own.
	const each = `set -e; for script in "$@"; do bash -e -c "$script"; done`
	return append([]string{"bash", "-c", each, "pr-checks"}, scripts...), env, nil
}

var errNoProfile = errors.New("the merge base has no usable pr-checks profile")
