// invariant: HOME-2829-2

package main

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/evaluation"
)

// Only tests replace this directory. No plan or environment variable names it.
var replayHoldoutDir = replayOracleDir + "/holdout"

var errHoldout = errors.New("private replay incomplete")

func hydrateHoldout(ctx context.Context, a *Assignment, fetcher InputFetcher) error {
	if a.Role != evaluation.Role || os.Getenv(replayEvaluatorEnv) != "true" {
		return errors.New("holdout.tar requires a replay evaluator turn")
	}
	// Each replay actor handles one assignment. Never reuse an earlier input.
	path := filepath.Join(replayHoldoutDir, evaluation.HoldoutInput)
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return errHoldout
	}
	dst := &limitedWriter{w: file, limit: evaluation.MaxHoldoutBytes + 1}
	found, err := fetcher.GetInput(ctx, evaluation.HoldoutInput, dst)
	if closeErr := file.Close(); err != nil || closeErr != nil || !found || dst.written == 0 || dst.written > evaluation.MaxHoldoutBytes {
		os.Remove(path)
		return errHoldout
	}
	return nil
}

var fixtureName = regexp.MustCompile(`^fixtures/[1-9][0-9]*\.json$`)

// unpackHoldout verifies the exact bytes that it extracts. It creates each
// directory itself and accepts no path, mode or link from the archive outside
// the list of regular files. The runner checks the case and bundle identities.
func unpackHoldout(plan evaluation.Plan) (string, error) {
	file, err := os.Open(filepath.Join(replayHoldoutDir, evaluation.HoldoutInput))
	if err != nil {
		return "", errHoldout
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, evaluation.MaxHoldoutBytes+1))
	if err != nil || len(raw) > evaluation.MaxHoldoutBytes || fmt.Sprintf("%x", sha256.Sum256(raw)) != plan.HoldoutSHA256 {
		return "", errHoldout
	}
	dir, err := os.MkdirTemp(replayHoldoutDir, "package-")
	if err != nil {
		return "", errHoldout
	}
	if err := extractHoldout(raw, dir, plan.HoldoutMaxPRs); err != nil {
		os.RemoveAll(dir)
		return "", errHoldout
	}
	return dir, nil
}

func extractHoldout(raw []byte, dir string, maxPRs int) error {
	if err := os.Mkdir(filepath.Join(dir, "fixtures"), 0o700); err != nil {
		return err
	}
	required := map[string]bool{
		"package.json": true, "cases.json": true, "rubrics.json": true,
		"replay-cases.bundle": true, "fixtures/manifest.json": true,
	}
	seen := make(map[string]bool)
	var manifest struct {
		Schema, Repository string
		Notes              []string
		Cases              []struct {
			File, SHA256, Base, Head string
			PR                       int
		}
	}
	fixtures := make(map[string]string)
	left := int64(evaluation.MaxHoldoutBytes)
	reader := tar.NewReader(bytes.NewReader(raw))
	for {
		h, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil || seen[h.Name] || h.Linkname != "" || h.Size > left {
			return errHoldout
		}
		seen[h.Name] = true
		if h.Typeflag == tar.TypeDir && (h.Name == "fixtures/" || h.Name == "fixtures") && h.Size == 0 {
			continue
		}
		if h.Typeflag != tar.TypeReg || h.Size <= 0 {
			return errHoldout
		}
		fixture := fixtureName.MatchString(h.Name)
		if !required[h.Name] && (!fixture || len(fixtures) >= maxPRs) {
			return errHoldout
		}
		delete(required, h.Name)
		left -= h.Size
		data, err := io.ReadAll(reader)
		if err != nil {
			return err
		}
		switch {
		case h.Name == "fixtures/manifest.json":
			if err := evaluation.DecodeStrict(data, &manifest); err != nil {
				return err
			}
		case fixture:
			if err := checkFixtureFields(h.Name, data); err != nil {
				return err
			}
			fixtures[filepath.Base(h.Name)] = fmt.Sprintf("%x", sha256.Sum256(data))
		}
		if err := os.WriteFile(filepath.Join(dir, h.Name), data, 0o600); err != nil {
			return err
		}
	}
	if len(required) != 0 || manifest.Schema != "reviewer_replay_fixture_v1" ||
		len(fixtures) < 2 || len(manifest.Cases) != len(fixtures) {
		return errHoldout
	}
	for _, entry := range manifest.Cases {
		if entry.File != fmt.Sprintf("%d.json", entry.PR) || entry.SHA256 == "" || fixtures[entry.File] != entry.SHA256 {
			return errHoldout
		}
		delete(fixtures, entry.File)
	}
	return nil
}

// Accept only the unlabelled fields from make_fixtures.py before a candidate
// can see the files. The candidate's own decoder cannot enforce this boundary.
func checkFixtureFields(name string, raw []byte) error {
	var fixture struct {
		PR                      int
		Base, Head, Title, Body string
		BaseRef                 string `json:"base_ref"`
		Rules                   map[string]string
		Files                   []struct {
			Path, Status, SHA, Patch string
			PreviousPath             string `json:"previous_path"`
			Additions, Deletions     int
		}
	}
	if err := evaluation.DecodeStrict(raw, &fixture); err != nil {
		return err
	}
	if name != fmt.Sprintf("fixtures/%d.json", fixture.PR) {
		return errHoldout
	}
	return nil
}

func (e *evaluator) copyHoldoutFixtures(tree string) error {
	fixtures := filepath.Join(tree, ".replay-holdout")
	// Mkdir refuses a tracked directory or symlink at the destination.
	if e.holdout == "" || os.Mkdir(fixtures, 0o755) != nil {
		return errHoldout
	}
	return os.CopyFS(fixtures, os.DirFS(filepath.Join(e.holdout, "fixtures")))
}

// Use a copy so both processes and all diagnostics go to the sink for this
// check only. Even an error can contain a file name chosen by the candidate.
func (e evaluator) privateReplay(ctx context.Context, tree, command string, limit time.Duration) (commandRun, error) {
	e.log = io.Discard
	if err := e.copyHoldoutFixtures(tree); err != nil {
		return commandRun{}, errHoldout
	}
	run, err := e.stageReplay(ctx, tree, command, limit, nil, true)
	if cleanup := os.RemoveAll(tree); err != nil || cleanup != nil || run.timedOut {
		return commandRun{}, errHoldout
	}
	return run, nil
}
