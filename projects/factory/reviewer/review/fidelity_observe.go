package review

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"path"
	"slices"
	"strings"
	"sync"

	"github.com/jomcgi/homelab/projects/factory/connector/github"
)

// The fidelity gate runs in observe mode (docs/agents/evolution.md,
// HOME-1459): the reviewer records what the gate would block and blocks
// nothing. A FidelityObservation never reaches humanGate, a finding or the
// check conclusion (TestFidelityObservationLeavesTheVerdictUnchanged). So a
// failed read here records "unavailable" and the review continues.
//
// Enforcement is a later, gated change. It must fail closed (REVIEW.md "The
// gate fails closed"): an unavailable observation then holds the head, and
// the head tree's file modes are read before a symlinked path is trusted,
// as invariantPolicy.weakened does.

// Observation statuses and the reasons for "unavailable". All are fixed
// names: they reach the public comment, the logs and a metric label.
const (
	FidelityClean       = "clean"
	FidelityDeltas      = "deltas"
	FidelityUnavailable = "unavailable"

	fidelityFetchFailed  = "fetch_failed"
	fidelityTooManyFiles = "too_many_files"
	fidelityTooManyBytes = "too_many_bytes"
	fidelityTooManyLocks = "too_many_locks"
	fidelityAuditFailed  = "audit_failed"
	fidelityOverBudget   = "over_budget"
)

// Bounds on one observation. Past a bound the observation is unavailable,
// never clean.
const (
	maxFidelityFiles  = 80      // file reads, both sides
	maxFidelityBytes  = 2 << 20 // bytes read, both sides
	maxFidelityLocks  = 20      // tla-manifest.lock.json files at the merge base
	maxFidelityStored = 20      // deltas kept in the review state and the comment
)

const observeGateFidelity = "fidelity"

// FidelityRef is the public part of a Delta: a fixed kind and a repository
// path. The review state and the PR comment keep only these.
type FidelityRef struct {
	Kind string `json:"kind"`
	File string `json:"file"`
}

// FidelityObservation is what the review state keeps of a head in scope.
type FidelityObservation struct {
	Status  string        `json:"status"`
	Reason  string        `json:"reason,omitempty"`
	Deltas  []FidelityRef `json:"deltas,omitempty"`
	Omitted int           `json:"omitted,omitempty"`
}

// fidelity is one head's observation with its full deltas. The deltas hold
// PR text (before and after), so they stay in the process.
type fidelity struct {
	FidelityObservation
	full []Delta
}

func (f *fidelity) observation() *FidelityObservation {
	if f == nil {
		return nil
	}
	return &f.FidelityObservation
}

func fidelityUnavailable(reason string) *fidelity {
	return &fidelity{FidelityObservation: FidelityObservation{Status: FidelityUnavailable, Reason: reason}}
}

// treeMemo answers a repeated tree read of one commit from the first
// answer, so the fidelity observation adds no tree read to gather.
type treeMemo struct {
	GitHub
	trees map[string]*github.Tree
}

func (m *treeMemo) Tree(ctx context.Context, repo, ref string) (*github.Tree, error) {
	if t, ok := m.trees[repo+"\x00"+ref]; ok {
		return t, nil
	}
	t, err := m.GitHub.Tree(ctx, repo, ref)
	if err != nil {
		return nil, err
	}
	if m.trees == nil {
		m.trees = map[string]*github.Tree{}
	}
	m.trees[repo+"\x00"+ref] = t
	return t, nil
}

var errFidelityBound = errors.New("fidelity bound")

// fidelityGate serializes the parse phases of the audits. The reviewer runs
// several reviews at once (reviewer.concurrency), and each audit has its
// own allowance: with the gate, one audit's worst case is the service's
// worst case. The file reads stay outside it.
var fidelityGate sync.Mutex

// gated runs f inside the gate and releases it when f panics too.
func gated[T any](f func() T) T {
	fidelityGate.Lock()
	defer fidelityGate.Unlock()
	return f()
}

// fidelityReads reads files within the bounds.
type fidelityReads struct {
	gh     RulesReader
	repo   string
	files  int
	bytes  int
	reason string
}

// read returns a file's bytes, or ok false when it is missing at ref.
func (r *fidelityReads) read(ctx context.Context, p, ref string) (data []byte, ok bool, err error) {
	if r.files++; r.files > maxFidelityFiles {
		r.reason = fidelityTooManyFiles
		return nil, false, errFidelityBound
	}
	data, err = r.gh.FileContent(ctx, r.repo, p, ref)
	switch {
	case errors.Is(err, github.ErrNotFound):
		return nil, false, nil
	case errors.Is(err, github.ErrTooLarge):
		r.reason = fidelityTooManyBytes
		return nil, false, errFidelityBound
	case err != nil:
		r.reason = fidelityFetchFailed
		return nil, false, err
	}
	if r.bytes += len(data); r.bytes > maxFidelityBytes {
		r.reason = fidelityTooManyBytes
		return nil, false, errFidelityBound
	}
	return data, true, nil
}

// observeFidelity audits a head whose changed paths touch a TLA+ model: a
// .tla or .cfg file, a BUILD file beside a .tla, a manifest or lock, or a
// file that a lock anchors. It returns nil for any other head. Both sides
// are read as gather reads INVARIANTS.yaml: the merge base and the head.
func (e *Engine) observeFidelity(ctx context.Context, gh RulesReader, b *Binding, base, head string, files []github.PullRequestFile, l *slog.Logger) (out *fidelity) {
	defer func() {
		if recover() != nil { // The audit parses untrusted PR text.
			out = fidelityUnavailable(fidelityAuditFailed)
		}
	}()
	fail := func(reason string, err error) *fidelity {
		if err != nil && !errors.Is(err, errFidelityBound) {
			e.ghError(ctx, l, b, "fidelity", err)
		}
		return fidelityUnavailable(reason)
	}
	tree, err := gh.Tree(ctx, b.repo(), base)
	if err != nil || tree.Truncated {
		return fail(fidelityFetchFailed, err)
	}
	reads := &fidelityReads{gh: gh, repo: b.repo()}
	baseSide, headSide := map[string][]byte{}, map[string][]byte{}

	// Scope by path: the changed paths that the audit reads.
	specDirs := map[string]bool{}
	for p := range tree.Files {
		if strings.HasSuffix(p, ".tla") {
			specDirs[path.Dir(p)] = true
		}
	}
	for _, p := range changedPaths(files) {
		if strings.HasSuffix(p, ".tla") {
			specDirs[path.Dir(p)] = true
		}
	}
	inScope := func(p string) bool {
		return FidelityPath(p) || (isBuildFile(p) && specDirs[path.Dir(p)])
	}
	// The locks decide whether a head with no model file is in scope. When
	// they cannot be read, such a head is not known to be in scope: log it
	// and keep no record, so an unrelated PR gets no public block.
	failLocks := func(reason string, err error) *fidelity {
		if slices.ContainsFunc(changedPaths(files), inScope) {
			return fail(reason, err)
		}
		l.WarnContext(ctx, "fidelity scope unknown: the locks could not be read", "gate", observeGateFidelity, "reason", reason)
		return nil
	}

	// Locks: every lock at the merge base, and each lock the head changes.
	changed := map[string]github.PullRequestFile{}
	for _, f := range files {
		changed[f.Path] = f
	}
	var locks []string
	for p := range tree.Files {
		if path.Base(p) == fidelityLockName {
			locks = append(locks, p)
		}
	}
	if len(locks) > maxFidelityLocks {
		return failLocks(fidelityTooManyLocks, nil)
	}
	slices.Sort(locks)
	for _, p := range locks {
		data, ok, err := reads.read(ctx, p, base)
		if err != nil {
			return failLocks(reads.reason, err)
		}
		if !ok {
			continue
		}
		baseSide[p] = data
		if _, touched := changed[p]; !touched && !slices.ContainsFunc(files, func(f github.PullRequestFile) bool { return f.PreviousPath == p }) {
			headSide[p] = data
		}
	}
	for _, f := range files {
		if path.Base(f.Path) != fidelityLockName || f.Status == "removed" {
			continue
		}
		data, ok, err := reads.read(ctx, f.Path, head)
		if err != nil || !ok {
			return fail(cmp.Or(reads.reason, fidelityFetchFailed), err)
		}
		headSide[f.Path] = data
	}
	// One allowance covers the locks and the audit, and the locks are
	// parsed once.
	budget := newAuditBudget()
	anchored := gated(func() fidelityAnchors { return lockAnchors(budget, baseSide, headSide) })
	if budget.spent {
		return failLocks(fidelityOverBudget, nil)
	}

	scoped := false
	for _, f := range files {
		// A rename is a removal of the old path and an addition of the new
		// one, as in the Python tool (git diff --no-renames).
		old := f.Path
		if f.PreviousPath != "" {
			old = f.PreviousPath
		}
		removes := f.Status != "added" && f.Status != "copied"
		adds := f.Status != "removed"
		for _, side := range []struct {
			p     string
			on    bool
			ref   string
			files map[string][]byte
		}{{old, removes, base, baseSide}, {f.Path, adds, head, headSide}} {
			if !side.on {
				continue
			}
			if path.Base(side.p) == fidelityLockName {
				scoped = true // Read above.
				continue
			}
			switch {
			case inScope(side.p):
				data, ok, err := reads.read(ctx, side.p, side.ref)
				if err != nil {
					return fail(reads.reason, err)
				}
				if ok {
					side.files[side.p] = data
				}
				scoped = true
			case anchored[side.p] != nil:
				// Only the change matters for an anchored file, so its
				// bytes are not read: each side gets a different marker.
				side.files[side.p] = []byte(side.ref)
				scoped = true
			}
		}
	}
	if !scoped {
		return nil
	}

	// Context: the configs and BUILD file beside a changed module name the
	// invariants whose operators the audit compares.
	beside := map[string]bool{}
	for _, p := range changedPaths(files) {
		if strings.HasSuffix(p, ".tla") {
			beside[path.Dir(p)] = true
		}
	}
	for _, p := range slices.Sorted(maps.Keys(tree.Files)) {
		_, read := baseSide[p]
		_, touched := headSide[p]
		if !beside[path.Dir(p)] || read || touched || !(strings.HasSuffix(p, ".cfg") || isBuildFile(p)) {
			continue
		}
		data, ok, err := reads.read(ctx, p, base)
		if err != nil {
			return fail(reads.reason, err)
		}
		if ok {
			baseSide[p], headSide[p] = data, data
		}
	}

	var auditErr error
	deltas := gated(func() (found []Delta) {
		found, auditErr = auditSnapshots(budget, baseSide, headSide, anchored)
		return found
	})
	if auditErr != nil {
		// A file over a parse budget: the deltas are incomplete, so the
		// record is unavailable, never clean.
		return fail(fidelityOverBudget, nil)
	}
	out = &fidelity{full: deltas}
	out.Status = FidelityClean
	if len(out.full) > 0 {
		out.Status = FidelityDeltas
	}
	for _, d := range out.full {
		if len(out.Deltas) == maxFidelityStored {
			out.Omitted = len(out.full) - maxFidelityStored
			break
		}
		out.Deltas = append(out.Deltas, FidelityRef{Kind: d.Kind, File: clip(d.File, maxStoredPath)})
	}
	return out
}

// weakening reports whether an observation holds a delta that weakens a
// model check. A touched anchored file alone weakens nothing: the Bazel
// drift test owns that question.
func (o *FidelityObservation) weakening() bool {
	return o != nil && slices.ContainsFunc(o.Deltas, func(d FidelityRef) bool { return d.Kind != DeltaAnchoredFileTouched })
}

// recordFidelity logs one line for a completed review of a head in scope
// and counts the head when an enforcing gate would hold it: a weakening
// delta, or an observation that enforcement must treat as a failure.
func (e *Engine) recordFidelity(ctx context.Context, b *Binding, f *fidelity, l *slog.Logger) {
	o := f.observation()
	if o == nil {
		return
	}
	var kinds, paths []string
	for _, d := range o.Deltas {
		kinds = append(kinds, d.Kind)
		paths = append(paths, d.File)
	}
	would := ""
	switch {
	case o.Status == FidelityUnavailable:
		would = FidelityUnavailable
	case o.weakening():
		would = FidelityDeltas
	}
	l.InfoContext(ctx, "observed gate", "gate", observeGateFidelity, "mode", "observe", "status", o.Status, "reason", o.Reason,
		"would_block", would != "", "deltas", len(o.Deltas)+o.Omitted, "kinds", kinds, "files", paths)
	if would != "" {
		e.m.ObservedBlocks.WithLabelValues(b.Name, observeGateFidelity, would).Inc()
	}
}

// fidelityComment is the collapsed block the PR comment shows for a head
// with deltas or an unavailable observation. It holds fixed names and
// repository paths only: no file text and no model text.
func fidelityComment(o *FidelityObservation) string {
	if o == nil || o.Status == FidelityClean {
		return ""
	}
	var s strings.Builder
	n := len(o.Deltas) + o.Omitted
	label := fmt.Sprintf("%d %s", n, plural(n, "delta"))
	if o.Status == FidelityUnavailable {
		label = "unavailable"
	}
	fmt.Fprintf(&s, "<details>\n<summary>Spec fidelity · observe only · %s</summary>\n\n", label)
	s.WriteString("The reviewer records these and blocks nothing: they do not change this review's result.\n\n")
	if o.Status == FidelityUnavailable {
		fmt.Fprintf(&s, "- `%s`: `%s`\n", FidelityUnavailable, codeText(o.Reason))
	}
	for _, d := range o.Deltas {
		fmt.Fprintf(&s, "- `%s` in `%s`\n", codeText(d.Kind), codeText(d.File))
	}
	if o.Omitted > 0 {
		fmt.Fprintf(&s, "- %d more\n", o.Omitted)
	}
	s.WriteString("\n</details>\n")
	return s.String()
}
