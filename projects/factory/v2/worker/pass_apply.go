package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"go.temporal.io/sdk/temporal"

	"github.com/jomcgi/homelab/projects/factory/v2/outcome"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/conflict"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/schedules"
)

func passLimit(spec schedules.PassSpec, st outcome.PassState) string {
	if spec.MaxPerDay > 0 && st.Created24h >= spec.MaxPerDay {
		return "max_per_day"
	}
	if spec.MaxPerWeek > 0 && st.Created7d >= spec.MaxPerWeek {
		return "max_per_week"
	}
	return ""
}

func (b *liveAgentPassBackend) verifiedText(ctx context.Context, in schedules.ApplyAgentPassInput) (string, string, error) {
	if b.Artifacts == nil || strings.TrimSpace(in.TurnID) == "" {
		return "", "", errors.New("missing pass artifacts")
	}
	read := func(name string) ([]byte, error) {
		raw, err := b.Artifacts.GetBlob(ctx, in.TurnID, name)
		if errors.Is(err, conflict.ErrRefused) {
			return nil, nil
		}
		return raw, err
	}
	raw, err := read("manifest.json")
	if err != nil {
		return "", "", err
	}
	var manifest review.TurnManifest
	if in.ManifestSHA256 == "" || !strings.EqualFold(digest(raw), in.ManifestSHA256) ||
		!utf8.Valid(raw) || json.Unmarshal(raw, &manifest) != nil || manifest.TurnID != in.TurnID {
		return "", "invalid_manifest", nil
	}
	if manifest.TimedOut || in.Outcome == "timed_out" {
		return "", "timed_out", nil
	}
	if manifest.Aborted || manifest.ExitCode != 0 || !slices.Contains([]string{"", "completed", "succeeded"}, in.Outcome) {
		return "", "unsuccessful_turn", nil
	}
	var resultEntry *review.ArtifactEntry
	for i := range manifest.Artifacts {
		entry := &manifest.Artifacts[i]
		if entry.Name == "result.json" {
			if resultEntry != nil {
				return "", "invalid_result_digest", nil
			}
			resultEntry = entry
		}
	}
	if resultEntry == nil {
		return "", "missing_result_digest", nil
	}
	raw, err = read("result.json")
	if err != nil {
		return "", "", err
	}
	if resultEntry.Size != int64(len(raw)) || !strings.EqualFold(resultEntry.SHA256, digest(raw)) {
		return "", "invalid_result_digest", nil
	}
	var result struct {
		review.TurnResult
		Aborted bool `json:"aborted"`
	}
	if !utf8.Valid(raw) || json.Unmarshal(raw, &result) != nil || result.TurnID != in.TurnID {
		return "", "invalid_result", nil
	}
	if result.TimedOut {
		return "", "timed_out", nil
	}
	if result.ExitCode != 0 || result.Aborted || !slices.Contains([]string{"", "completed", "succeeded"}, result.Status) {
		return "", "unsuccessful_result", nil
	}
	return result.FinalText, "", nil
}

func passReceipt(run *outcome.PassRun) schedules.ApplyAgentPassResult {
	return schedules.ApplyAgentPassResult{Status: run.Status, ItemsProcessed: run.ItemsProcessed, ItemsSkipped: run.ItemsSkipped, ItemsCreated: run.ItemsCreated}
}

func (b *liveAgentPassBackend) ApplyOutcome(ctx context.Context, spec schedules.PassSpec, in schedules.ApplyAgentPassInput) (schedules.ApplyAgentPassResult, error) {
	var empty schedules.ApplyAgentPassResult
	r := outcome.PassRun{TurnID: in.TurnID, PassName: spec.Name, Bucket: in.Bucket, Status: "completed"}
	var staged *outcome.PassRun
	var err error
	if b.Outcome != nil {
		staged, err = b.Outcome.getRun(ctx, in.TurnID)
		if err != nil {
			return empty, err
		}
		if staged == nil || staged.PassName != spec.Name || staged.Bucket != in.Bucket {
			return empty, temporal.NewNonRetryableApplicationError("missing or mismatched pass evidence", "InvalidPassEvidence", nil)
		}
		if staged.Status != "staged" {
			return passReceipt(staged), nil
		}
		raw, err := canonicalEvidence(staged.Evidence)
		if err != nil || digest(raw) != staged.InputDigest {
			return empty, errors.New("invalid frozen evidence")
		}
	}
	final, why, err := b.verifiedText(ctx, in)
	if err != nil {
		return empty, err
	}
	if why != "" {
		r.Status = "failed"
		if why == "timed_out" {
			r.Status = why
		}
		r.Outcome, _ = json.Marshal(map[string]string{"reason": why})
	} else if staged == nil || spec.DefaultPaused {
		return empty, errors.New("cannot apply unstaged or paused pass")
	} else if spec.Name == schedules.PassDeliveryRetrospective {
		err = b.applyDelivery(ctx, &r, staged.Evidence, final)
	} else {
		err = b.applyProposals(ctx, spec, &r, staged, final)
	}
	if err != nil {
		return empty, err
	}
	if err := b.record(ctx, r); err != nil {
		return empty, err
	}
	return passReceipt(&r), nil
}

type proposalResults struct {
	Rejected map[string]int     `json:"rejections"`
	Filed    []outcome.Proposal `json:"filed,omitempty"`
}

// Keep historical verdicts readable until the worker can measure rebases.
func unsupportedMetric(metric string) bool { return metric == "rebase_rounds_mean" }

// GitHub's Contents API can follow a symlink to a regular file. Check
// the Git mode against one main tree shared by all targets of the pass.
type deletionChecks struct {
	regular   map[string]string
	remaining int
}

func (c *deletionChecks) valid(ctx context.Context, gh *liveGitHubREST, targets []string) (bool, error) {
	if gh == nil || len(targets) > c.remaining {
		return false, nil
	}
	const prefix = "/repos/" + defaultRepoFull
	for _, target := range targets {
		c.remaining--
		parts := strings.Split(target, "/")
		for i := range parts {
			parts[i] = url.PathEscape(parts[i])
		}
		var raw json.RawMessage
		err := gh.doJSON(ctx, defaultRepoFull, http.MethodGet, prefix+"/contents/"+strings.Join(parts, "/")+"?ref=main", &raw)
		if errors.Is(err, conflict.ErrNotFound) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		var file struct{ Type, SHA string }
		if json.Unmarshal(raw, &file) != nil || file.Type != "file" || file.SHA == "" {
			return false, nil
		}
		if c.regular == nil {
			var tree struct {
				Truncated bool
				Tree      []struct{ Path, Mode, SHA string }
			}
			if err := gh.doJSON(ctx, defaultRepoFull, http.MethodGet, prefix+"/git/trees/main?recursive=1", &tree); err != nil {
				return false, err
			}
			if tree.Truncated || tree.Tree == nil {
				return false, errors.New("incomplete main tree for deletion checks")
			}
			c.regular = map[string]string{}
			for _, entry := range tree.Tree {
				if entry.Mode == "100644" || entry.Mode == "100755" {
					c.regular[entry.Path] = entry.SHA
				}
			}
		}
		if c.regular[target] != file.SHA {
			return false, nil
		}
	}
	return true, nil
}

func (b *liveAgentPassBackend) applyProposals(ctx context.Context, spec schedules.PassSpec, r, staged *outcome.PassRun, final string) error {
	parsed, err := schedules.ParseProposals([]byte(final), spec)
	reasons := parsed.Reasons
	r.ItemsProcessed = len(parsed.Proposals) + parsed.Dropped
	r.ItemsSkipped = parsed.Dropped
	if err != nil {
		r.Status = "failed"
	}
	if spec.Name == schedules.PassDeliveryMetrics && r.Status == "completed" {
		var data struct {
			Summary outcome.Summary `json:"outcome_auditor"`
		}
		if err := json.Unmarshal(staged.Evidence, &data); err != nil {
			return err
		}
		for _, d := range data.Summary.ToJudge {
			r.ShownEscapeKeys = append(r.ShownEscapeKeys, d.Key)
		}
	}
	var state outcome.PassState
	if len(parsed.Proposals) > 0 {
		state, err = b.Outcome.GetPassState(ctx, spec.Name)
		if err != nil {
			return err
		}
	}
	checks := deletionChecks{remaining: spec.PerRun * 10}
	seen := map[string]bool{}
	reject := func(reason string) { reasons[reason]++; r.ItemsSkipped++ }
	for i, p := range parsed.Proposals {
		if spec.FixVerdicts && unsupportedMetric(p.Metric) {
			reject("unsupported_metric")
			continue
		}
		if seen[p.Fingerprint] {
			reject("duplicate")
			continue
		}
		seen[p.Fingerprint] = true
		if spec.ReproGate && p.Verdict != "CONFIRMED_BUG" {
			reject(p.Verdict)
			continue
		}
		if r.ItemsCreated >= spec.PerRun {
			reject("per_run")
			continue
		}
		if why := passLimit(spec, state); why != "" {
			reject(why)
			continue
		}
		if at, ok := state.Fingerprints[p.Fingerprint]; ok && time.Since(at) < spec.Cooldown {
			reject("cooldown")
			continue
		}
		disposition := "backlog"
		if spec.Ceiling == "delegate" && p.Fix == "agent" {
			if spec.MaxDelegatedPerDay > 0 && state.Delegated24h >= spec.MaxDelegatedPerDay {
				reject("max_delegated_per_day")
				continue
			}
			disposition = "delegate"
		}
		if spec.NetDeletionGate {
			valid, err := checks.valid(ctx, b.GitHub, p.Deletion.Targets)
			if err != nil {
				return err
			}
			if !valid {
				reject("invalid_deletion_target")
				continue
			}
		}
		proposal := outcome.Proposal{Fingerprint: p.Fingerprint, Disposition: disposition}
		if spec.FixVerdicts {
			if key, ok := strings.CutPrefix(p.Fingerprint, schedules.EscapeFingerprintPrefix); ok {
				if !slices.Contains(r.ShownEscapeKeys, key) {
					reject("unknown_escape")
					continue
				}
			}
			previous, err := b.Outcome.listFixes(ctx, url.Values{"fingerprint": {p.Fingerprint}})
			if err != nil {
				return err
			}
			if len(previous) >= 500 || schedules.ValidateFixProposal(p.Metric, p.Cause, previous) != nil {
				reject("fix_refiling")
				continue
			}
			to := time.Now().UTC()
			from := to.Add(-72 * time.Hour)
			base, err := b.Outcome.MeasureMetric(ctx, defaultHomeProject, p.Metric, from, to)
			if err != nil {
				return err
			}
			proposal.Fix = &outcome.FixRecord{Project: defaultHomeProject, Metric: p.Metric, Cause: p.Cause, Fingerprint: p.Fingerprint, State: schedules.FixStateFiled, Baseline: base.Value, BaselineSample: base.Sample, BaselineFrom: from, BaselineTo: to, FiledAt: to}
		}
		if b.Keyed == nil || spec.IssueTitle == "" || spec.Instructions == "" {
			return errors.New("missing keyed proposal client or reviewed issue template")
		}
		req := author.ProposalRequest{Title: spec.IssueTitle, Description: schedules.FormatProposalIssueBody(spec, p), Priority: &p.Priority}
		if disposition == "delegate" {
			project, err := b.Keyed.GetProject(ctx, defaultHomeProject)
			if err != nil {
				return err
			}
			for _, a := range project.Assignees {
				if a.UserID != "" && (a.Username == "task-agent" || a.Username == "homelab-codex") {
					req.DelegateUserID = &a.UserID
					break
				}
			}
			for _, col := range project.Columns {
				if strings.EqualFold(col.Name, "Todo") {
					req.ColumnID = &col.ID
					break
				}
			}
			if req.DelegateUserID == nil || req.ColumnID == nil {
				return errors.New("no HOME coder or Todo column")
			}
		}
		key := "scheduled-" + digest([]byte(r.TurnID+"\n"+p.Fingerprint))
		resp, err := b.Keyed.PutProposal(ctx, defaultHomeProject, key, req)
		if conflict.IsConflict(err) {
			reject("proposal_conflict")
			// Finish this activity without a retry, including when more entries remain.
			if n := len(parsed.Proposals) - i - 1; n > 0 {
				reasons["after_conflict"] += n
				r.ItemsSkipped += n
			}
			break
		}
		if err != nil {
			return err
		}
		issue, err := b.Keyed.GetTrackerIssue(ctx, resp.ID)
		if err != nil {
			return err
		}
		if issue.ID != resp.ID || !strings.HasPrefix(issue.Identifier, "HOME-") {
			return errors.New("invalid HOME proposal receipt")
		}
		proposal.IssueID = resp.ID
		proposal.IssueKey = issue.Identifier
		if proposal.Fix != nil {
			proposal.Fix.IssueID = resp.ID
			proposal.Fix.IssueKey = issue.Identifier
		}
		r.Proposals = append(r.Proposals, proposal)
		r.ItemsCreated++
		state.Created24h++
		state.Created7d++
		if disposition == "delegate" {
			state.Delegated24h++
		}
	}
	r.Outcome, err = json.Marshal(proposalResults{Rejected: reasons, Filed: r.Proposals})
	return err
}

type publicDelivery struct {
	Day              string
	Merges, NeedsJoe int
	JoeLink          string
	Items            []publicSelection
}
type publicSelection struct{ Project, Outcome, Link string }

var publicLine = regexp.MustCompile(`^[\pL\pN][\pL\pN ,’'()/+-]*\.?$`)

func validateDelivery(w deliveryWindow, final string) (publicDelivery, bool) {
	report := publicDelivery{Day: w.Day, Merges: w.Merges, NeedsJoe: w.NeedsJoe, JoeLink: "https://factory-plan.jomcgi.dev/factory/HOME"}
	var selected []struct {
		Index            *int
		Project, Outcome string
	}
	d := json.NewDecoder(strings.NewReader(final))
	d.DisallowUnknownFields()
	if len(final) > 64<<10 || !utf8.ValidString(final) || d.Decode(&selected) != nil || d.Decode(new(any)) != io.EOF || selected == nil || len(selected) > 10 || (w.Merges == 0) != (len(selected) == 0) {
		return report, false
	}
	seen := map[int]bool{}
	for _, s := range selected {
		if s.Index == nil || *s.Index < 0 || *s.Index >= len(w.Items) || seen[*s.Index] || len(s.Project) > 48 || len(s.Outcome) > 180 || !publicLine.MatchString(s.Project) || !publicLine.MatchString(s.Outcome) || withheldText.MatchString(s.Project+" "+s.Outcome) {
			return publicDelivery{}, false
		}
		seen[*s.Index] = true
		report.Items = append(report.Items, publicSelection{s.Project, s.Outcome, w.Items[*s.Index].Link})
	}
	return report, true
}

func (b *liveAgentPassBackend) applyDelivery(ctx context.Context, r *outcome.PassRun, raw []byte, final string) error {
	var window deliveryWindow
	if err := json.Unmarshal(raw, &window); err != nil {
		return err
	}
	report, valid := validateDelivery(window, final)
	if !valid {
		r.Status = "failed"
		r.Outcome = json.RawMessage(`{"reason":"invalid_public_selection"}`)
		return nil
	}
	r.ItemsProcessed = len(window.Items)
	r.ItemsSkipped = len(window.Items) - len(report.Items)
	r.Outcome, _ = json.Marshal(report)
	if b.BosunNotifyURL == "" {
		return nil
	}
	client := httpOutcomeAuditorClient{BaseURL: strings.TrimSuffix(strings.TrimRight(b.BosunNotifyURL, "/"), "/notify"), TokenFile: "/var/run/bosun-notify/token"}
	body := map[string]any{"Channel": "homelab", "Level": "info", "Text": map[string]any{"Key": "factory/" + report.Day + "/delivery", "Title": "Daily delivery", "Delivery": report}}
	encoded, err := json.Marshal(body)
	if err != nil {
		return err
	}
	if len(encoded) > 4096 {
		return errors.New("delivery exceeds Bosun notification limit")
	}
	return client.request(ctx, "/notify", json.RawMessage(encoded), nil)
}
