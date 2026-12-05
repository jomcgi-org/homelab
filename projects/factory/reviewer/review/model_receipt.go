package review

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/jomcgi/homelab/projects/factory/connector/github"
)

type modelRun struct {
	Head, Mode, Config, Input, Status, Trace, Invariant string
}

var (
	modelConfig = regexp.MustCompile(`^(work_item_writer|reaper_lease|pool_sweep)(_[a-z0-9_]+)?\.cfg$`)
	modelTrace  = regexp.MustCompile(`^[a-zA-Z0-9_-]+\.jsonl?$`)
)

// Each model declares these expected invariants in its specs/BUILD.
var expectedModelViolation = map[string]string{
	"reaper_lease_witness.cfg":                     "NoLeaseAfterRelease",
	"reaper_lease_bug_bare_close.cfg":              "IdleConnHoldsNoLock",
	"reaper_lease_bug_bare_close_stacked.cfg":      "LockDepthAtMostOne",
	"reaper_lease_bug_bare_close_unacquirable.cfg": "LeaseAcquirableWhenUnowned",
	"pool_sweep_witness.cfg":                       "NoOldChildDoomed",
	"pool_sweep_bug_prune_without_grace.cfg":       "NoLostChild",
	"pool_sweep_bug_prune_without_grace_swept.cfg": "NoFreshChildDoomed",
	"pool_sweep_bug_short_grace.cfg":               "NoLostChild",
	"work_item_writer_bug_close_on_timeout.cfg":    "ClosedMeansStopped",
	"work_item_writer_bug_expiry_without_scan.cfg": "ClosedMeansStopped",
	"work_item_writer_bug_no_cancel_fence.cfg":     "OneActiveWriter",
	"work_item_writer_bug_rerender_retry.cfg":      "RetransmitSameBytes",
	"work_item_writer_bug_late_send.cfg":           "OneActiveWriter",
	"work_item_writer_witness.cfg":                 "NoReassignedTurnAfterTakeover",
}

func modelKey(run modelRun) string {
	return run.Mode + "/" + run.Config + "/" + run.Input
}

// requiredModelRuns lists the runs a diff needs: check and simulate of each
// touched model's main configuration, check of each touched configuration,
// and conform of the main configuration with each touched trace. The service
// runs each one itself; nothing depends on the agent naming them.
func requiredModelRuns(head string, files []github.PullRequestFile) []modelRun {
	var runs []modelRun
	seen := map[string]bool{}
	add := func(run modelRun) {
		run.Head = head
		if !seen[modelKey(run)] {
			seen[modelKey(run)] = true
			runs = append(runs, run)
		}
	}
	for _, m := range reviewModels {
		if !m.touched(files) {
			continue
		}
		cfg := m.name + ".cfg"
		add(modelRun{Mode: "check", Config: cfg})
		add(modelRun{Mode: "simulate", Config: cfg})
		for _, f := range files {
			name, ok := strings.CutPrefix(f.Path, m.dir)
			if !ok || f.Status == "removed" {
				continue
			}
			if m.config(name) {
				add(modelRun{Mode: "check", Config: name})
			}
			if modelTrace.MatchString(name) {
				add(modelRun{Mode: "conform", Config: cfg, Input: name})
			}
		}
	}
	return runs
}

// serviceModelRuns keeps each run the agent reported as a cross-check and
// adds each required run it did not report, with no claimed result.
func serviceModelRuns(head string, files []github.PullRequestFile, reported []modelRun) []modelRun {
	have := map[string]bool{}
	for _, run := range reported {
		have[modelKey(run)] = true
	}
	runs := slices.Clone(reported)
	for _, run := range requiredModelRuns(head, files) {
		if !have[modelKey(run)] {
			runs = append(runs, run)
		}
	}
	return runs
}

// modelFindingsDigest binds the counterexample findings a state keeps.
// The prefix tells recovery the findings, not the reply, are the evidence.
func modelFindingsDigest(fs []Finding) string {
	if len(fs) == 0 {
		fs = nil // A stored empty list decodes as nil.
	}
	data, _ := json.Marshal(fs)
	return fmt.Sprintf("v2:%x", sha256.Sum256(data))
}

func (r *Report) applyModelRuns(head string, files []github.PullRequestFile) error {
	required := map[string]bool{}
	for _, run := range requiredModelRuns(head, files) {
		required[modelKey(run)] = true
	}
	var violated bool
	seen := map[string]bool{}
	for _, run := range r.ModelRuns {
		if !validModelRun(head, run) {
			return errors.New("invalid or stale model evidence")
		}
		key := modelKey(run)
		if seen[key] {
			return errors.New("duplicate model evidence")
		}
		seen[key] = true
		delete(required, key)
		expected := expectedModelViolation[run.Config]
		if run.Status == "violation" {
			trace, err := base64.StdEncoding.DecodeString(run.Trace)
			if err != nil || len(trace) == 0 || len(trace) > 32768 || !json.Valid(trace) {
				return errors.New("incomplete model counterexample")
			}
			if expected != "" && run.Invariant == expected && run.Mode == "check" {
				continue
			}
			replay := fmt.Sprintf("factory-model %s %s --config %s", head, run.Mode, run.Config)
			if run.Input != "" {
				replay += " --trace=" + run.Input
			}
			m := modelForConfig(run.Config)
			path := m.dir + m.name + ".tla"
			id := path + ":" + run.Mode + "-" + strings.TrimSuffix(run.Config, ".cfg")
			if run.Input != "" {
				id += "-" + run.Input
			}
			compact := fmt.Sprintf("Replay: %s. Verified JSON trace SHA-256 %x. Run the replay command to reproduce the trace.", replay, sha256.Sum256(trace))
			detail := "Replay: " + replay + ". JSON trace (base64): " + run.Trace
			if len(detail) > maxDetail {
				var zipped bytes.Buffer
				writer := gzip.NewWriter(&zipped)
				_, _ = writer.Write(trace)
				_ = writer.Close()
				detail = "Replay: " + replay + ". JSON trace (gzip+base64): " + base64.StdEncoding.EncodeToString(zipped.Bytes())
				if len(detail) > maxDetail {
					detail = compact
				}
			}
			f := Finding{ID: id, Path: path, Severity: SeverityHigh, Title: "Model counterexample", Detail: detail}
			r.Findings = append(r.Findings, f)
			f.Detail = compact
			r.modelFindings = append(r.modelFindings, f)
			violated = true
		} else if run.Status != "complete" || (expected != "" && run.Mode == "check") {
			return errors.New("incomplete model run")
		}
	}
	if !violated && (len(required) != 0 || r.SimulationHead != head) {
		return errors.New("missing completed head-bound model or simulation evidence")
	}
	return nil
}

// validModelRun checks a receipt's run identity before anything reads or
// runs it.
func validModelRun(head string, run modelRun) bool {
	return run.Head == head && modelConfig.MatchString(run.Config) &&
		(run.Mode == "check" || run.Mode == "simulate" || run.Mode == "conform") &&
		(run.Mode == "conform") == modelTrace.MatchString(run.Input) &&
		(run.Mode == "conform" || run.Input == "")
}

func modelForConfig(config string) reviewModel {
	for _, m := range reviewModels {
		if m.config(config) {
			return m
		}
	}
	return reviewModel{}
}
