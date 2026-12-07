// invariant: FACT-11
package review

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/mail"
	"os/exec"
	"path"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/jomcgi/homelab/projects/factory/connector/github"
)

// matchGlob reports whether p matches pattern. Segments match with
// path.Match; a ** segment matches any number of directories, none
// included.
func matchGlob(pattern, p string) bool {
	return matchSegs(strings.Split(pattern, "/"), strings.Split(p, "/"))
}

func matchSegs(pat, segs []string) bool {
	for len(pat) > 0 {
		if pat[0] == "**" {
			for i := 0; i <= len(segs); i++ {
				if matchSegs(pat[1:], segs[i:]) {
					return true
				}
			}
			return false
		}
		if len(segs) == 0 {
			return false
		}
		if ok, _ := path.Match(pat[0], segs[0]); !ok {
			return false
		}
		pat, segs = pat[1:], segs[1:]
	}
	return len(segs) == 0
}

func matchAny(patterns []string, p string) bool {
	for _, g := range patterns {
		if matchGlob(g, p) {
			return true
		}
	}
	return false
}

// HumanGateID is the ID of the finding the service adds for the human gate.
const HumanGateID = "human-gate"

// maxGatePaths bounds the gated paths a check run lists and stores.
const maxGatePaths = 20

// Gate is why a head needs a human: the gated paths it touches, the gate
// labels its PR carries and the human-gate findings the agent reported.
type Gate struct {
	Paths    []string  `json:"paths,omitempty"`
	Labels   []string  `json:"labels,omitempty"`
	Findings []Finding `json:"findings,omitempty"`
	// SharedHead makes a recorded duplicate itself a sticky human hold.
	UnverifiedRow bool   `json:"unverified_row,omitempty"`
	SharedHead    bool   `json:"shared_head,omitempty"`
	RecoveryEpoch string `json:"recovery_epoch,omitempty"`
	RecoveryPR    int    `json:"recovery_pr,omitempty"`
	ContextToken  string `json:"context_token,omitempty"`
	// Approver is the human whose APPROVED review of the head cleared it.
	// It is revalidated every poll, never used as a cached authorization.
	Approver string `json:"approver,omitempty"`
	// Authorship is current evidence, never persisted or inherited as approval.
	Authorship string `json:"-"`
	// ObservedLabels detects re-additions; nil means a legacy state using sticky Labels as its baseline.
	ObservedLabels   []string        `json:"observed_labels"`
	ApprovalAfter    time.Time       `json:"approval_after,omitzero"`     // ApprovalAfter fences new holds; zero preserves legacy/initial gates.
	ApprovalSnapshot *ReviewSnapshot `json:"approval_snapshot,omitempty"` // ApprovalSnapshot records the first complete review read after a hold.
	ApprovalNonce    string          `json:"approval_nonce,omitempty"`    // ApprovalNonce allows authenticated acknowledgement of ambiguous timing.
	LabelHistory     string          `json:"label_history,omitempty"`     // LabelHistory identifies applied additions, including repeated labels.
}

// Snapshot membership supplies ordering; nil/Unavailable is unknown, empty IDs is known empty.
type ReviewSnapshot struct {
	IDs         []int64 `json:"ids"`
	Unavailable bool    `json:"unavailable,omitempty"`
	All         bool    `json:"all,omitempty"` // Recovery uses causal order, including when clocks differ.
}

const maxSnapshotReviews = 64

func snapshotReviews(reviews []github.PullRequestReview, after time.Time, all bool) *ReviewSnapshot {
	snapshot := &ReviewSnapshot{IDs: []int64{}, All: all}
	second := after.Truncate(time.Second)
	for _, r := range reviews {
		if r.ID <= 0 || (r.SubmittedAt.IsZero() && r.State != "PENDING") {
			return &ReviewSnapshot{Unavailable: true, All: all}
		}
		if !all && !r.SubmittedAt.Equal(second) {
			continue
		}
		if !slices.Contains(snapshot.IDs, r.ID) {
			if len(snapshot.IDs) == maxSnapshotReviews {
				return &ReviewSnapshot{Unavailable: true, All: all}
			}
			snapshot.IDs = append(snapshot.IDs, r.ID)
		}
	}
	return snapshot
}

func (g *Gate) resetApproval(now time.Time) {
	g.ApprovalAfter, g.Approver, g.ApprovalSnapshot = now.UTC(), "", nil
	g.ApprovalNonce = rand.Text()
}

// observeLabelEvents replays removed and older-head holds without ordering ties.
func (g *Gate) observeLabelEvents(b *Binding, events []github.LabelEvent) bool {
	var records []string
	var latest time.Time
	for _, event := range events {
		labels := gateLabels(b, []string{event.Label})
		if len(labels) == 0 {
			continue
		}
		label := labels[0]
		records = append(records, fmt.Sprintf("%d:%s:%s", event.ID, label, event.CreatedAt.UTC().Format(time.RFC3339Nano)))
		if event.CreatedAt.After(latest) {
			latest = event.CreatedAt
		}
		if !slices.Contains(g.Labels, label) {
			g.Labels = append(g.Labels, label)
		}
	}
	if len(records) == 0 && g.LabelHistory == "" {
		return false
	}
	sort.Strings(records)
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(slices.Compact(records), "\n"))))
	if digest == g.LabelHistory {
		return false
	}
	g.LabelHistory = digest
	if latest.Before(g.ApprovalAfter) {
		latest = g.ApprovalAfter // Keep a later duplicate/observed-label hold.
	}
	g.resetApproval(latest)
	return true
}

// Needed reports whether the gate applies.
func (g *Gate) Needed() bool {
	return g != nil && (g.held() || len(g.Findings) > 0)
}

func (g *Gate) approved() bool { return g.Approver != "" || g.Authorship != "" }

// reviewRequired holds cannot be cleared by authorship, even on Joe's PRs.
func (g *Gate) reviewRequired() bool {
	return g.UnverifiedRow || g.SharedHead || g.RecoveryEpoch != "" || len(g.Labels) > 0 || !g.ApprovalAfter.IsZero()
}

const (
	defaultRenovateEmail = "renovate@whitesourcesoftware.com"
	authorshipPrefix     = "Joe's approval by authorship: "
)

// projects/home-cluster/platform/renovate/chart/templates/apko-lock-script.yaml sets this
// identity independently of renovate.json's gitAuthor.
const maintenanceRenovateEmail = "renovate[bot]@users.noreply.github.com"

// authorshipApproval recomputes the waiver from GitHub on every evaluation.
// Renovate's identity comes from trusted base config, never the PR's version.
func (e *Engine) authorshipApproval(ctx context.Context, b *Binding, pr github.PullRequest) (string, error) {
	if pr.Author == "" || !containsFold(b.HumanApprovers, pr.Author) || pr.HeadRepo == "" || !strings.EqualFold(pr.HeadRepo, b.repo()) ||
		pr.HeadRef == "" || pr.HeadSHA == "" || strings.HasPrefix(strings.ToLower(pr.HeadRef), "renovate/") {
		return "", nil
	}
	base, err := e.gh.BranchHead(ctx, b.repo(), b.BaseBranch)
	if err != nil {
		return "", err
	}
	config, err := e.gh.FileContent(ctx, b.repo(), "renovate.json", base)
	if err != nil && !errors.Is(err, github.ErrNotFound) {
		return "", err
	}
	renovateEmail := defaultRenovateEmail
	if err == nil {
		var cfg struct {
			GitAuthor string `json:"gitAuthor"`
		}
		if err := json.Unmarshal(config, &cfg); err != nil {
			return "", err
		}
		if cfg.GitAuthor != "" {
			author, err := mail.ParseAddress(cfg.GitAuthor)
			if err != nil {
				return "", err
			}
			renovateEmail = author.Address
		}
	}
	commits, err := e.gh.PullRequestCommits(ctx, b.repo(), pr.Number, pr.HeadSHA)
	if err != nil {
		return "", err
	}
	for _, cm := range commits {
		if containsFold([]string{renovateEmail, defaultRenovateEmail, maintenanceRenovateEmail}, cm.Commit.Author.Email) {
			return "", nil
		}
	}
	events, err := e.gh.HeadRefActivity(ctx, b.repo(), pr.HeadRef)
	if err != nil {
		return "", err
	}
	return approvalByPushes(b, pr, events), nil
}

func approvalByPushes(b *Binding, pr github.PullRequest, events []github.RefActivity) string {
	if len(events) == 0 || len(events) > github.MaxListed {
		return ""
	}
	pushes := 0
	actors := []string{}
	expected := pr.HeadSHA
	for _, event := range events {
		if event.Ref != "refs/heads/"+pr.HeadRef || event.Actor.Login == "" || !containsFold(b.HumanApprovers, event.Actor.Login) || event.After == "" {
			return ""
		}
		switch event.Type {
		case "push", "force_push", "pr_merge", "merge_queue_merge":
			if event.After != expected || event.Before == "" {
				return "" // A newer head or a gap between pushes.
			}
			expected = event.Before
			pushes++
			if !containsFold(actors, event.Actor.Login) {
				actors = append(actors, event.Actor.Login)
			}
		case "branch_creation":
			if event.After != expected {
				return ""
			}
			// Creation is the first push to this incarnation of the ref.
			pushes++
			if !containsFold(actors, event.Actor.Login) {
				actors = append(actors, event.Actor.Login)
			}
			sort.Strings(actors)
			return fmt.Sprintf("%sauthor %s, %d %s, all by %s.", authorshipPrefix, pr.Author, pushes, plural(pushes, "push", "pushes"), strings.Join(actors, ", "))
		default:
			return "" // Deletion or unknown activity cannot prove an unbroken ref.
		}
	}
	return ""
}

// recoveryOnly reports a gate held only because a restart left its PR's
// context unconfirmed.
func (g *Gate) recoveryOnly() bool {
	return g != nil && g.RecoveryEpoch != "" && !g.SharedHead && len(g.Paths)+len(g.Labels)+len(g.Findings) == 0
}

// held reports whether the service itself holds the head, by path or label.
func (g *Gate) held() bool {
	return g != nil && (g.SharedHead || g.RecoveryEpoch != "" || len(g.Paths)+len(g.Labels) > 0)
}

// inherit carries service holds, never a cached old-head approver.
func (g *Gate) inherit(prior *Gate) {
	if prior.ContextToken != "" {
		g.ContextToken = prior.ContextToken
	}
	g.UnverifiedRow = g.UnverifiedRow || prior.UnverifiedRow
	g.SharedHead = g.SharedHead || prior.SharedHead
	for _, label := range prior.Labels {
		if !slices.Contains(g.Labels, label) {
			g.Labels = append(g.Labels, label)
		}
	}
	newRecovery := prior.RecoveryEpoch != "" && (prior.RecoveryEpoch != g.RecoveryEpoch || prior.RecoveryPR != g.RecoveryPR)
	if prior.RecoveryEpoch != "" {
		g.RecoveryEpoch, g.RecoveryPR = prior.RecoveryEpoch, prior.RecoveryPR
	}
	if newRecovery || prior.ApprovalAfter.After(g.ApprovalAfter) {
		g.ApprovalAfter, g.ApprovalNonce, g.ApprovalSnapshot = prior.ApprovalAfter, prior.ApprovalNonce, prior.ApprovalSnapshot
	}
}

// observeLabels retains holds and detects new labels against the last snapshot.
func (g *Gate) observeLabels(labels []string, now time.Time) bool {
	observed := g.ObservedLabels
	if observed == nil {
		observed = g.Labels
	}
	changed := !slices.Equal(observed, labels)
	for _, lb := range labels {
		if !slices.Contains(observed, lb) {
			g.resetApproval(now)
		}
		if !slices.Contains(g.Labels, lb) {
			g.Labels = append(g.Labels, lb)
		}
	}
	g.ObservedLabels = labels
	return changed
}

const invariantFile = "INVARIANTS.yaml"

// GitHub's Contents API returns inline file data up to 1 MiB.
const maxInvariantBytes = 1 << 20

// invariantPolicy holds each INVARIANTS.yaml at the base commit, so the gate
// can tell an added invariant from a removed or weakened one (HOME-755).
type invariantPolicy map[string][]byte

func loadInvariantPolicy(ctx context.Context, gh RulesReader, repo, commit string) (invariantPolicy, error) {
	return readInvariantPolicy(ctx, gh, repo, commit, nil)
}

// scopes contains the ancestor policy paths needed for added files. Fill them
// during the same base-tree read that loads the invariant policy.
func readInvariantPolicy(ctx context.Context, gh RulesReader, repo, commit string, scopes map[string]*RuleFile) (invariantPolicy, error) {
	tree, err := gh.Tree(ctx, repo, commit)
	if err != nil {
		return nil, err
	}
	if tree.Truncated {
		return nil, errors.New("cannot discover invariant files in a truncated tree")
	}
	policy := invariantPolicy{}
	budget := maxRules
	for _, file := range slices.Sorted(maps.Keys(tree.Files)) {
		if path.Base(file) != invariantFile {
			continue
		}
		if tree.Symlinks[file] {
			// CI rejects a symlinked policy file, so one on base is a repair
			// case: record it as present with no trusted content, so any PR
			// that touches it is gated and other reviews continue.
			policy[file] = nil
			continue
		}
		data, err := gh.FileContent(ctx, repo, file, commit)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", file, err)
		}
		if err := ParseMechanisms(file, data, map[string]bool{}); err != nil {
			return nil, err
		}
		policy[file] = data
		if _, wanted := scopes[file]; wanted {
			f := bounded(file, data, &budget, maxRuleFile)
			scopes[file] = &f
		}
	}
	return policy, nil
}

// ParseMechanisms validates one invariant file and collects its repository
// paths. Two invariants with the same ID in one file void it (HOME-758):
// parallel PRs that each take the next free number collide on merge.
func ParseMechanisms(file string, data []byte, paths map[string]bool) error {
	if len(data) > maxInvariantBytes {
		return fmt.Errorf("%s exceeds the 1 MiB GitHub Contents API limit: %w", file, github.ErrTooLarge)
	}
	var doc struct {
		Invariants []struct {
			ID        string
			Mechanism []string
		}
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&doc); err != nil {
		return fmt.Errorf("parse %s: %w", file, err)
	}
	if doc.Invariants == nil {
		return fmt.Errorf("%s requires an invariants list", file)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return fmt.Errorf("unexpected trailing YAML in %s", file)
	}
	ids := map[string]bool{}
	for _, inv := range doc.Invariants {
		if inv.ID != "" && ids[inv.ID] {
			return fmt.Errorf("duplicate invariant ID in %s: give a new invariant the ID <issue key>-<n>, such as HOME-123-1", file)
		}
		ids[inv.ID] = true
		for _, mechanism := range inv.Mechanism {
			p := strings.TrimSuffix(mechanism, "/")
			if _, ok := lookupPath(p); !ok {
				return fmt.Errorf("invalid mechanism path in %s", file)
			}
			paths[path.Clean(p)] = true
		}
	}
	return nil
}

// weakened returns the invariant files a head removes or weakens. Adding an
// invariant, naming the test of an unproven one and moving it to live,
// changing the test of one that stays unproven, adding a mechanism, or
// moving a mechanism with a file the PR renames gets normal review; any
// other change to an invariant that exists at base, a removed or renamed
// file, or a head file that does not parse, needs Joe (REVIEW.md "Joe
// decides", HOME-755, HOME-1769). Each file is compared with its copy at the PR's merge
// base, so invariants main added after the PR branched do not count.
// invariantReader reads the trees, files and merge base the gate compares.
type invariantReader interface {
	RulesReader
	CompareCommits(ctx context.Context, repo, base, head string) (*github.CommitComparison, error)
}

func (p invariantPolicy) weakened(ctx context.Context, gh invariantReader, repo, base, head string, files []github.PullRequestFile, window *rowWindow) ([]string, error) {
	var out []string
	var headTree *github.Tree
	mergeBase := ""
	renamed := map[string]string{}
	for _, f := range files {
		if f.Status == "renamed" && f.PreviousPath != "" {
			renamed[path.Clean(f.PreviousPath)] = path.Clean(f.Path)
		}
	}
	for _, f := range files {
		for _, name := range []string{f.Path, f.PreviousPath} {
			if name == "" || path.Base(name) != invariantFile || slices.Contains(out, name) {
				continue
			}
			if data, ok := p[name]; ok && data == nil {
				// The base copy is a symlink: gate any change to it, including a repair.
				out = append(out, name)
				continue
			}
			// Compare with the PR's merge base, not the base tip, so an
			// invariant main added after the PR branched is not read as
			// removed (HOME-755).
			if mergeBase == "" {
				cmp, err := gh.CompareCommits(ctx, repo, base, head)
				if err != nil {
					return nil, fmt.Errorf("read the merge base: %w", err)
				}
				if cmp.MergeBase == "" {
					return nil, errors.New("the comparison named no merge base")
				}
				mergeBase = cmp.MergeBase
			}
			old, err := gh.FileContent(ctx, repo, name, mergeBase)
			if errors.Is(err, github.ErrNotFound) {
				old = nil
			} else if err != nil {
				return nil, fmt.Errorf("read %s at the merge base: %w", name, err)
			}
			var next []byte
			if f.Status != "removed" && name == f.Path {
				// The Contents API follows a symlink, so read the head
				// tree's entry mode before trusting the returned text.
				if headTree == nil {
					t, err := gh.Tree(ctx, repo, head)
					if err != nil {
						return nil, fmt.Errorf("read the head tree: %w", err)
					}
					if t.Truncated {
						return nil, errors.New("cannot check invariant file modes in a truncated head tree")
					}
					headTree = t
				}
				if headTree.Symlinks[name] {
					out = append(out, name)
					continue
				}
				data, err := gh.FileContent(ctx, repo, name, head)
				if err != nil {
					return nil, fmt.Errorf("read %s at head: %w", name, err)
				}
				next = data
			}
			present := name == f.Path && f.Status != "removed"
			var exempt func(string, map[string]any) bool
			if window != nil && (f.Status == "modified" || f.Status == "removed") {
				exempt = window.exception(ctx, name, mergeBase)
			}
			if weakensInvariants(name, old, next, present, renamed, exempt) || (present && (f.Status == "renamed" || f.Status == "copied")) {
				out = append(out, name)
			}
		}
	}
	return out, nil
}

// weakensInvariants reports whether head removes or weakens an invariant of
// base. renamed maps each path the PR renames to its new path.
func weakensInvariants(name string, base, head []byte, present bool, renamed map[string]string, exception func(string, map[string]any) bool) bool {
	if !present {
		if base == nil {
			return false
		}
		rows, ok := invariantsByID(base)
		if !ok || len(rows) == 0 || exception == nil || ParseMechanisms(name, base, map[string]bool{}) != nil {
			return true
		}
		for id, row := range rows {
			if !exception(id, row) {
				return true
			}
		}
		return false
	}
	if ParseMechanisms(name, head, map[string]bool{}) != nil {
		return true
	}
	if base == nil {
		return false
	}
	before, okBefore := invariantsByID(base)
	after, okAfter := invariantsByID(head)
	if !okBefore || !okAfter {
		return true
	}
	for id, old := range before {
		baseRow := old
		exempt := func() bool { return exception != nil && exception(id, baseRow) }
		cur, ok := after[id]
		if !ok {
			if exempt() {
				continue
			}
			return true
		}
		old = maps.Clone(old)
		switch {
		case old["state"] == "unproven" && cur["state"] == "live":
			// Proving an invariant means naming its test, so the move to
			// live may add or change test; review checks that the test
			// proves the statement (HOME-755).
			old["state"] = "live"
			if t, ok := cur["test"]; ok {
				old["test"] = t
			}
		case notLive(old["state"]) && jsonEqual(old["state"], cur["state"]):
			// An invariant that is not live claims no proof, so its test
			// may change freely (HOME-1769).
			setTest(old, cur)
		}
		if keepsMechanisms(old["mechanism"], cur["mechanism"], renamed) {
			// Adding a mechanism, or following a file the PR renames,
			// removes no protection (HOME-1769).
			if m, ok := cur["mechanism"]; ok {
				old["mechanism"] = m
			} else {
				delete(old, "mechanism")
			}
		}
		if !jsonEqual(old, cur) && !exempt() {
			return true
		}
	}
	return false
}

// notLive reports whether a state is a string other than live. Any other
// value, such as a list, cannot relax the gate.
func notLive(state any) bool {
	s, ok := state.(string)
	return ok && s != "live"
}

// setTest gives want the test of got, or no test when got has none.
func setTest(want, got map[string]any) {
	if t, ok := got["test"]; ok {
		want["test"] = t
	} else {
		delete(want, "test")
	}
}

// keepsMechanisms reports whether every base mechanism is still in head,
// at its own path or at the path the PR renames it to. Head may add more.
func keepsMechanisms(base, head any, renamed map[string]string) bool {
	before, ok := mechanismPaths(base)
	if !ok {
		return false
	}
	after, ok := mechanismPaths(head)
	if !ok {
		return false
	}
	kept := map[string]bool{}
	for _, p := range after {
		kept[p] = true
	}
	for _, p := range before {
		if to, ok := renamed[p]; ok {
			p = to
		}
		if !kept[p] {
			return false
		}
	}
	return true
}

// mechanismPaths returns a mechanism list as clean paths. A missing list is
// empty; anything but a list of strings is not a mechanism list.
func mechanismPaths(v any) ([]string, bool) {
	if v == nil {
		return nil, true
	}
	list, ok := v.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		p, ok := item.(string)
		if !ok {
			return nil, false
		}
		out = append(out, path.Clean(strings.TrimSuffix(p, "/")))
	}
	return out, true
}

// invariantsByID indexes a file's invariants. An entry without a unique
// string id cannot be compared, so the caller treats the file as weakened.
func invariantsByID(data []byte) (map[string]map[string]any, bool) {
	var doc struct {
		Invariants []map[string]any `yaml:"invariants"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, false
	}
	out := make(map[string]map[string]any, len(doc.Invariants))
	for _, inv := range doc.Invariants {
		id, ok := inv["id"].(string)
		if !ok || id == "" || out[id] != nil {
			return nil, false
		}
		out[id] = inv
	}
	return out, true
}

func jsonEqual(a, b any) bool {
	x, errA := json.Marshal(a)
	y, errB := json.Marshal(b)
	return errA == nil && errB == nil && bytes.Equal(x, y)
}

// humanGate finds the gated paths among a head's changed paths (both sides
// of the diff) and the gate labels on its PR. A path of any characters is
// matched as it is; one with an empty or ".." segment, which no rule can be
// looked up for, is gated. weakened names the invariant files the head
// removes or weakens; other invariant edits get normal review (HOME-755).
func humanGate(b *Binding, paths, labels []string, weakened []string) *Gate {
	g := &Gate{}
	seen := map[string]bool{}
	for _, p := range paths {
		c, ok := lookupPath(p)
		if !ok {
			c = p
		}
		if !seen[c] && (!ok || slices.Contains(weakened, c) || matchAny(b.HumanGatePaths, c)) {
			seen[c] = true
			g.Paths = append(g.Paths, c)
		}
	}
	sort.Strings(g.Paths)
	if len(g.Paths) > maxGatePaths {
		g.Paths = g.Paths[:maxGatePaths]
	}
	g.Labels = gateLabels(b, labels)
	g.ObservedLabels = g.Labels
	if !g.held() {
		return nil
	}
	return g
}

func gateLabels(b *Binding, labels []string) []string {
	out := []string{}
	for _, l := range labels {
		for _, gl := range b.HumanGateLabels {
			if strings.EqualFold(l, gl) {
				out = append(out, gl)
			}
		}
	}
	sort.Strings(out)
	return slices.Compact(out)
}

// approvedBy is the configured human whose latest decision on the PR is an
// APPROVED review of exactly head, submitted after a nonzero cutoff, or empty.
func approvedBy(b *Binding, reviews []github.PullRequestReview, head string, after time.Time, snapshot *ReviewSnapshot, acknowledged map[int64]bool) string {
	latest := latestDecisions(reviews)
	for _, a := range b.HumanApprovers {
		if r, ok := latest[strings.ToLower(a)]; ok && r.State == "APPROVED" && r.CommitSHA == head &&
			approvalAfter(r, after, snapshot, acknowledged[r.ID]) {
			return a
		}
	}
	return ""
}

func latestDecisions(reviews []github.PullRequestReview) map[string]github.PullRequestReview {
	latest := map[string]github.PullRequestReview{}
	for _, r := range reviews { // oldest first
		switch r.State {
		case "APPROVED", "CHANGES_REQUESTED", "DISMISSED":
			latest[strings.ToLower(r.Author)] = r
		}
	}
	return latest
}

func approvalAfter(r github.PullRequestReview, after time.Time, snapshot *ReviewSnapshot, acknowledged bool) bool {
	if snapshot != nil && snapshot.All {
		return r.ID > 0 && (acknowledged || (snapshot.IDs != nil && !snapshot.Unavailable && !slices.Contains(snapshot.IDs, r.ID)))
	}
	if after.IsZero() || r.SubmittedAt.After(after) {
		return true
	}
	// Whole-second timestamps need a new post-snapshot ID or explicit acknowledgement.
	if !r.SubmittedAt.Equal(after.Truncate(time.Second)) {
		return false
	}
	// A pre-hold review cannot predict the acknowledgement token.
	if r.ID > 0 && acknowledged {
		return true
	}
	return r.ID > 0 && snapshot != nil && snapshot.IDs != nil && !snapshot.Unavailable && !slices.Contains(snapshot.IDs, r.ID)
}

func approvalAcknowledgement(nonce string) string { return "factory-review-ack:" + nonce }

func acknowledges(body, nonce string) bool {
	return nonce != "" && slices.Contains(strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n"), approvalAcknowledgement(nonce))
}

// gateFinding is the high finding the service adds while a gated head
// waits for its human.
func gateFinding(b *Binding, g *Gate) Finding {
	var why []string
	if g.RecoveryEpoch != "" {
		why = append(why, "needs its context confirmed after reviewer recovery")
	}
	if g.SharedHead {
		why = append(why, "shared its head with another ready PR")
	}
	if len(g.Paths) > 0 {
		quoted := make([]string, len(g.Paths))
		for i, p := range g.Paths {
			quoted[i] = quotePath(clip(p, maxStoredPath))
		}
		why = append(why, "touches "+strings.Join(quoted, ", "))
	}
	if len(g.Labels) > 0 {
		why = append(why, "carries "+strings.Join(g.Labels, ", "))
	}
	if len(g.Findings) > 0 {
		why = append(why, "has unresolved human-gate findings")
	}
	fresh := ""
	if !g.ApprovalAfter.IsZero() {
		fresh = " submitted after the hold was observed at " + g.ApprovalAfter.UTC().Format(time.RFC3339Nano)
	}
	if g.RecoveryEpoch != "" {
		fresh = " first seen after this hold's recorded review baseline"
	}
	ack := ""
	if g.ApprovalNonce != "" {
		ack = " If your approval predates this check or shares its timestamp second, acknowledge this hold with this exact line in that approving review: `" + approvalAcknowledgement(g.ApprovalNonce) + "`."
	}
	return Finding{
		ID: HumanGateID, Severity: SeverityHigh,
		Title: "Needs an approving review from " + strings.Join(b.HumanApprovers, " or ") + " on this head",
		Detail: fmt.Sprintf("Only an APPROVED review of this exact commit by %s%s clears this hold.%s This PR %s; no revision round fixes it.",
			strings.Join(b.HumanApprovers, " or "), fresh, ack, strings.Join(why, " and ")),
	}
}

// DiffSize is a PR's size without its generated files, whole-file
// deletions and unchanged renames.
type DiffSize struct {
	Lines     int
	Files     int
	Generated int
	// Removed counts whole-file deletions and Moved counts renames with no
	// content change. Neither counts toward the budget: the review still sees
	// them, but a deleted file or an unchanged move needs no line-by-line read.
	Removed int
	Moved   int
	// Capped is set when GitHub's file listing was cut off.
	Capped bool
}

// measure sizes the diff, leaving out files generated at their new path: a
// file renamed away from a generated path is reviewed like any other. A
// whole-file deletion and a rename with no content change leave the budget
// too (Joe, 2026-11-30): cleanup and layout PRs are mostly those.
func measure(b *Binding, files []github.PullRequestFile) DiffSize {
	var d DiffSize
	for _, f := range files {
		if matchAny(b.GeneratedPaths, f.Path) {
			d.Generated++
			continue
		}
		if f.Status == "removed" {
			d.Removed++
			continue
		}
		if f.Status == "renamed" && f.Additions == 0 && f.Deletions == 0 {
			d.Moved++
			continue
		}
		d.Files++
		d.Lines += f.Additions + f.Deletions
	}
	d.Capped = len(files) >= github.MaxFilePages*github.MaxListed
	return d
}

// over reports whether the diff exceeds the binding's budget.
func (d DiffSize) over(b *Binding) bool {
	return d.Capped || d.Lines > b.MaxDiffLines || d.Files > b.MaxDiffFiles
}

// SplitOutcome fails a PR over the diff budget; no task is sent for it.
func SplitOutcome(b *Binding, d DiffSize, footer string) Outcome {
	size := fmt.Sprintf("%d changed lines in %d files", d.Lines, d.Files)
	if d.Capped {
		size = "more files than GitHub lists"
	}
	return Outcome{
		Conclusion: ConclusionFailure,
		Output: github.CheckRunOutput{Title: "Split this PR", Summary: fmt.Sprintf(
			"This PR has %s, not counting %d generated files, %d deleted files and %d unchanged moves. "+
				"The review budget is %d lines in %d files, "+
				"and the reviewer never reviews part of a diff. Split this PR into smaller ones.\n\n%s",
			size, d.Generated, d.Removed, d.Moved, b.MaxDiffLines, b.MaxDiffFiles, footer)},
		Comment: &CommentUpdate{
			Verdict: VerdictChanges, Headline: "Split this PR",
			Note: fmt.Sprintf("%s; the budget is %d lines in %d files.", size, b.MaxDiffLines, b.MaxDiffFiles),
		},
	}
}

// A window candidate requires independent confirmation against the review checkout.
type windowRowRef struct {
	Path  string `json:"path"`
	ID    string `json:"id"`
	Merge string `json:"merge"`
}

func (g *Gate) requireRowEvidence(candidates, verified []windowRowRef) bool {
	changed := false
	for _, row := range candidates {
		if slices.Contains(verified, row) {
			continue
		}
		if !g.UnverifiedRow {
			changed = true
			g.UnverifiedRow = true
		}
		if !slices.Contains(g.Paths, row.Path) {
			g.Paths = append(g.Paths, row.Path)
			changed = true
		}
	}
	return changed
}

// The subprocess runs only the verifier installed in the service image.
func verifyRowHistory(ctx context.Context, repo, base, merge, id string) bool {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/python3.12", "-I", "/usr/local/lib/row-history.pyz", "--repository", repo, base, "--", merge, id)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	return cmd.Run() == nil
}

type rowWindow struct {
	verify     func(context.Context, string, string, string, string) bool
	rows       []windowRowRef
	gh         GitHub
	b          *Binding
	now        time.Time
	expiry     int64
	policyHead string
}

func (w *rowWindow) exception(ctx context.Context, name, base string) func(string, map[string]any) bool {
	return func(id string, row map[string]any) bool {
		repo := w.b.repo()
		threat, err := w.gh.FileContent(ctx, repo, "docs/THREAT-MODEL.md", base)
		if err != nil || securityRow(w.b, id, row, threat) {
			return false
		}
		if w.policyHead != base {
			current, err := w.gh.FileContent(ctx, repo, "docs/THREAT-MODEL.md", w.policyHead)
			if err != nil || securityRow(w.b, id, row, current) {
				return false
			}
			tipRow, _, ok := w.historyRow(ctx, name, w.policyHead, id)
			if !ok || !jsonEqual(tipRow, row) {
				return false
			}
		}
		ref := base
		for range 100 {
			step, err := w.gh.LatestPathCommit(ctx, repo, name, ref)
			if err != nil {
				return false
			}
			atStep, _, ok := w.historyRow(ctx, name, step.SHA, id)
			if !ok || !jsonEqual(atStep, row) {
				return false
			}
			parent := step.Parents[0].SHA
			before, _, ok := w.historyRow(ctx, name, parent, id)
			if !ok {
				return false
			}
			if jsonEqual(before, row) {
				ref = parent
				continue
			}
			prs, complete, err := w.gh.CommitPullRequests(ctx, repo, step.SHA)
			if err != nil || !complete || len(prs) != 1 {
				return false
			}
			pr := prs[0]
			if pr.BaseRef != w.b.BaseBranch || pr.MergeSHA == "" || !pr.Merged || pr.MergedAt.IsZero() || w.now.Before(pr.MergedAt) || !w.now.Before(pr.MergedAt.Add(30*24*time.Hour)) {
				return false
			}
			if pr.MergeSHA != step.SHA {
				cmp, err := w.gh.CompareCommits(ctx, repo, pr.MergeSHA, ref)
				if err != nil || cmp.MergeBase != pr.MergeSHA {
					return false
				}
				merge, err := w.gh.Commit(ctx, repo, pr.MergeSHA, nil)
				if err != nil || merge.SHA != pr.MergeSHA || merge.Parent == "" {
					return false
				}
				parent = merge.Parent
			}
			merged, _, ok := w.historyRow(ctx, name, pr.MergeSHA, id)
			if !ok || !jsonEqual(merged, row) {
				return false
			}
			prior, missing, ok := w.historyRow(ctx, name, parent, id)
			if !ok || (prior != nil && !jsonEqual(prior, before)) || !w.agentChange(ctx, pr, name, id, row, step.Commit.Author.Email) {
				return false
			}
			if prior != nil {
				ref, row = parent, prior
				continue
			}
			if missing {
				files, err := w.gh.PullRequestFiles(ctx, repo, pr.Number)
				if err != nil || !slices.ContainsFunc(files, func(f github.PullRequestFile) bool { return f.Path == name && f.Status == "added" }) {
					return false
				}
			}
			if !w.absentFromParent(ctx, parent, id) || !w.firstIntroduction(ctx, name, parent, id) {
				return false
			}
			if w.verify == nil || !w.verify(ctx, repo, base, pr.MergeSHA, id) {
				return false
			}
			w.rows = append(w.rows, windowRowRef{Path: name, ID: id, Merge: pr.MergeSHA})
			expiry := pr.MergedAt.Add(30 * 24 * time.Hour).Unix()
			if w.expiry == 0 || expiry < w.expiry {
				w.expiry = expiry
			}
			return true
		}
		return false
	}
}

// A path-local addition can be a move from another catalogue, including
// one deleted by the adding PR. Read the complete pre-merge catalogue.
func (w *rowWindow) absentFromParent(ctx context.Context, parent, id string) bool {
	catalogue, err := loadInvariantPolicy(ctx, w.gh, w.b.repo(), parent)
	if err != nil {
		return false
	}
	for _, data := range catalogue {
		rows, ok := invariantsByID(data)
		if data == nil || !ok || rows[id] != nil {
			return false
		}
	}
	return true
}

// Verify that no earlier path revision removed this permanent ID.
func (w *rowWindow) firstIntroduction(ctx context.Context, path, ref, id string) bool {
	for range 100 {
		step, err := w.gh.LatestPathCommit(ctx, w.b.repo(), path, ref)
		if errors.Is(err, github.ErrNoPathHistory) {
			return true
		}
		if err != nil {
			return false
		}
		ref = step.Parents[0].SHA
		row, _, ok := w.historyRow(ctx, path, ref, id)
		if !ok || row != nil {
			return false
		}
	}
	return false
}

func (w *rowWindow) historyRow(ctx context.Context, path, ref, id string) (map[string]any, bool, bool) {
	data, err := w.gh.FileContent(ctx, w.b.repo(), path, ref)
	if errors.Is(err, github.ErrNotFound) {
		return nil, true, true
	}
	if err != nil || ParseMechanisms(path, data, map[string]bool{}) != nil {
		return nil, false, false
	}
	rows, ok := invariantsByID(data)
	return rows[id], false, ok
}

func (w *rowWindow) agentChange(ctx context.Context, pr github.PullRequest, path, id string, row map[string]any, authorEmail string) bool {
	session := pr.Author == "jomcgi" && pr.HeadRepo == w.b.repo() &&
		(authorEmail == "codex@users.noreply.github.com" || authorEmail == "noreply@anthropic.com")
	if (!session && pr.Author != factoryAuthor) || pr.HeadSHA == "" {
		return false
	}
	atHead, _, ok := w.historyRow(ctx, path, pr.HeadSHA, id)
	return ok && jsonEqual(atHead, row)
}
