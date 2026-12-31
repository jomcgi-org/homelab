//go:build ignore

// Command stage_live writes the review prompts of a candidate for the pinned
// live fixtures or a holdout directory. Both gates build it against the review
// package of the candidate and run it without a network. The replay runner then
// gives the prompts to a model.
//
// It is a program of its own next to replay_eval.go. The gate names the file for the
// compiler, so the build constraint only hides it from the go command.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
)

const (
	fixtureSchema = "reviewer_replay_fixture_v1"
	promptsSchema = "reviewer_replay_prompts_v1"
)

type manifest struct {
	Schema     string   `json:"schema"`
	Repository string   `json:"repository"`
	Notes      []string `json:"notes"`
	Cases      []struct {
		File   string `json:"file"`
		SHA256 string `json:"sha256"`
		PR     int    `json:"pr"`
		Base   string `json:"base"`
		Head   string `json:"head"`
	} `json:"cases"`
}

// fixture has no answer: decode refuses each field that is not here.
type fixture struct {
	PR      int               `json:"pr"`
	Base    string            `json:"base"`
	Head    string            `json:"head"`
	Title   string            `json:"title"`
	Body    string            `json:"body"`
	BaseRef string            `json:"base_ref"`
	Rules   map[string]string `json:"rules"`
	Files   []struct {
		Path         string `json:"path"`
		PreviousPath string `json:"previous_path"`
		Status       string `json:"status"`
		Additions    int    `json:"additions"`
		Deletions    int    `json:"deletions"`
		SHA          string `json:"sha"`
		Patch        string `json:"patch"`
	} `json:"files"`
}

type stagedCase struct {
	PR          int    `json:"pr"`
	Base        string `json:"base"`
	Head        string `json:"head"`
	RulesDigest string `json:"rules_digest"`
	BasisHash   string `json:"basis_hash"`
	Prompt      string `json:"prompt"`
}

type stagedPrompts struct {
	Schema string       `json:"schema"`
	Cases  []stagedCase `json:"cases"`
}

// GetFileContent serves the rule files of the base commit. The fixtures have no
// INVARIANTS.yaml, because it changes only the basis hash and not the prompt.
func (f *fixture) GetFileContent(_ context.Context, _, _, name, ref string) ([]byte, error) {
	if ref != f.BaseRef && ref != f.Base {
		return nil, fmt.Errorf("read at the ref %s", ref)
	}
	text, ok := f.Rules[name]
	if !ok {
		return nil, os.ErrNotExist
	}
	return []byte(text), nil
}

func decode(raw []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	return d.Decode(v)
}

func stage(repository, model string, f *fixture) (stagedCase, error) {
	out := stagedCase{PR: f.PR, Base: f.Base, Head: f.Head}
	files := make([]review.PullRequestFile, 0, len(f.Files))
	for _, file := range f.Files {
		files = append(files, review.PullRequestFile(file))
	}
	rules, err := review.LoadBaseRules(context.Background(), f, review.RulesRequest{
		Repository: repository, BaseRef: f.BaseRef, MergeBase: f.Base, Files: files,
	})
	if err != nil {
		return out, err
	}
	out.RulesDigest = rules.RulesDigest
	out.Prompt = review.BuildReviewPrompt(review.PromptInput{
		Repository: repository, BaseRef: f.BaseRef, HeadSHA: f.Head, MergeBase: f.Base,
		Title: f.Title, Body: f.Body, RulesDigest: rules.RulesDigest, RulesExcerpts: rules.Excerpts,
		ChangedFiles: files,
	})
	if out.Prompt == "" {
		return out, errors.New("the prompt is empty")
	}
	basis := review.BasisInput{
		Repository: repository, ReviewerRole: "reviewer", Model: model, Effort: "high",
		PromptRevision: "replay-live", PromptFingerprint: fixtureSchema, ModelCheckConfig: review.BasisModelCheckConfig,
		Title: f.Title, Body: f.Body, RulesDigest: rules.RulesDigest, MergeBaseInvariantDigest: rules.InvariantDigest,
	}
	for _, file := range files {
		basis.ReviewScope = append(basis.ReviewScope, review.BasisScopeFile{
			Path: file.Path, PreviousPath: file.PreviousPath, Status: file.Status, SHA: file.SHA,
		})
	}
	out.BasisHash = review.ComputeBasisHash(basis)
	return out, nil
}

func run(mode, dir, model, out string) error {
	raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return err
	}
	var m manifest
	if err := decode(raw, &m); err != nil {
		return fmt.Errorf("manifest.json: %w", err)
	}
	if m.Schema != fixtureSchema || len(m.Cases) == 0 {
		return errors.New("manifest.json has the wrong schema or no case")
	}
	staged := stagedPrompts{Schema: promptsSchema}
	seen := map[string]bool{}
	for _, c := range m.Cases {
		raw, err := os.ReadFile(filepath.Join(dir, filepath.Base(c.File)))
		if err != nil {
			return err
		}
		if sum := sha256.Sum256(raw); hex.EncodeToString(sum[:]) != c.SHA256 {
			return fmt.Errorf("%s is not the file that manifest.json names", c.File)
		}
		var f fixture
		if err := decode(raw, &f); err != nil {
			return fmt.Errorf("%s: %w", c.File, err)
		}
		if f.PR != c.PR || f.Base != c.Base || f.Head != c.Head || len(f.Files) == 0 || seen[f.Head] {
			return fmt.Errorf("%s does not agree with manifest.json", c.File)
		}
		seen[f.Head] = true
		s, err := stage(m.Repository, model, &f)
		if err != nil {
			return fmt.Errorf("%s: %w", c.File, err)
		}
		staged.Cases = append(staged.Cases, s)
	}
	raw, err = json.Marshal(staged)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(out, raw, 0o644); err != nil {
		return err
	}
	fmt.Printf("%s: %d prompts\n", mode, len(staged.Cases))
	return nil
}

func main() {
	mode := flag.String("mode", "stage-live", "gate name in the log")
	fixtures := flag.String("fixtures", "", "the directory of manifest.json")
	model := flag.String("model", "replay-model", "the model in the basis hash")
	out := flag.String("out", ".replay-stage/prompts.json", "the file to write")
	flag.Parse()
	if err := run(*mode, *fixtures, *model, *out); err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", *mode, err)
		os.Exit(1)
	}
}
