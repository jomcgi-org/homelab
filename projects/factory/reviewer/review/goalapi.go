package review

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// The goal reasons API gives the delivery owner the goal check's private
// reasons for a head (HOME-251). Only the connector reaches it: it listens
// apart from /metrics, and its network policy admits the connector alone.
// The connector posts the reasons on the private issue and quotes them, as
// untrusted data, in the coder's next revision prompt. No reason reaches a
// check, a PR comment or a log.

// GoalReasonsPath is the API's one route.
const GoalReasonsPath = "/v1/goal-reasons"

// maxGoalReasons bounds the reasons one answer carries.
const maxGoalReasons = 4000

// GoalReasons is the selected goal check reply for one head: the reasons
// before its JSON answer, with the issue and evidence digest it judged.
type GoalReasons struct {
	ReplyRevision int64    `json:"replyRevision,omitempty"`
	Repository    string   `json:"repository"`
	PullRequest   int      `json:"pullRequest"`
	Head          string   `json:"head"`
	Issue         string   `json:"issue"`
	Digest        string   `json:"digest"`
	Phase         string   `json:"phase"`
	Findings      []string `json:"findings,omitempty"`
	Reasons       string   `json:"reasons"`
}

var (
	narrationOpening = regexp.MustCompile(`(?i)^(?:(?:(?:i|we)(?:[’']ll| will| am going to| are going to)|let me)\s+(?:verify|trace|check|inspect|review|read|look|examine)\b[^.!?:;,—–]*[.!?:;,—–]?|i read the issue\.)\s*`)
	auditHash        = regexp.MustCompile(`^[0-9a-f]{64}$`)
	headSHA          = regexp.MustCompile(`^[0-9a-f]{40}$`)
	repoName         = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
)

// invariant: FACT-302
// reasons is the saved reply that the published check selected: the
// record named by its AuditID, for the same PR, head, issue and evidence
// digest. Its verdicts are the check's own, so a later or unused reply for
// the head never answers. An error means the audit could not be read.
func (s *FileGoalAudit) reasons(repo string, pr int, head, issue string, selected *GoalCheck) (GoalReasons, bool, error) {
	return selectedReasons(s, repo, pr, head, issue, selected)
}

// goalRecords reads one saved goal audit record. Every goal audit store
// implements it, so the API reads the same record from any store.
type goalRecords interface {
	record(repo string, pr int, head, issue, digest, id string) (GoalAuditRecord, bool, error)
}

func selectedReasons(s goalRecords, repo string, pr int, head, issue string, selected *GoalCheck) (GoalReasons, bool, error) {
	if selected == nil || !auditHash.MatchString(selected.AuditID) || selected.Digest == "" {
		return GoalReasons{}, false, nil
	}
	best, ok, err := s.record(repo, pr, head, issue, selected.Digest, selected.AuditID)
	if err != nil {
		return GoalReasons{}, false, err
	}
	if !ok || best.Repository != repo || best.PullRequest != pr || best.Head != head ||
		best.Issue != issue || best.Digest != selected.Digest || auditID(best.MessageID, best.TaskID) != selected.AuditID {
		return GoalReasons{}, false, nil
	}
	reply := replyReasons(best.Reply)
	if selected.Overall == goalNotMet {
		lines := strings.Split(reply, "\n")
		for i, line := range lines {
			detail, labelled := strings.CutPrefix(strings.TrimSpace(line), "Overall: ")
			if labelled {
				// A streamed reply can repeat the label after its preamble.
				if last := strings.LastIndex(detail, "Overall: "); last >= 0 {
					detail = detail[last+len("Overall: "):]
				}
			}
			clean := narrationOpening.ReplaceAllString(detail, "")
			if clean == detail && !labelled {
				continue
			}
			if clean == "" {
				clean = "stated goal not met."
			}
			lines[i] = "Overall: " + clean
		}
		reply = strings.Join(lines, "\n")
	}
	reasons := strings.TrimSpace(best.Ownership + best.InheritedEvidence + reply)
	var issueLines, roleLines []string
	for _, line := range strings.Split(reasons, "\n") {
		if id, _, _, ok := parseRoleLine(line); ok && selected.RoleVerdicts[id] != "" {
			if _, stored := best.RoleReasons[id]; !stored {
				roleLines = append(roleLines, line)
			}
			continue
		}
		issueLines = append(issueLines, line)
	}
	reasons = strings.TrimSpace(strings.Join(issueLines, "\n"))
	if reasons == "" && len(roleLines) == 0 && best.ReplyRevision == 0 && len(best.RoleReasons) == 0 {
		return GoalReasons{}, false, nil
	}
	var findings []string
	effective := selected
	if reasons == "" {
		var summary strings.Builder
		fmt.Fprintf(&summary, "Stated goal: %s.\n", strings.ReplaceAll(effective.Overall, "_", " "))
		for _, c := range effective.Criteria {
			fmt.Fprintf(&summary, "Criterion %d: %s.\n", c.Criterion, strings.ReplaceAll(c.Verdict, "_", " "))
		}
		reasons = strings.TrimSpace(summary.String())
	}
	if effective.Overall == goalNotMet {
		var overall string
		for _, line := range strings.Split(reasons, "\n") {
			line = strings.TrimSpace(line)
			detail, labelled := strings.CutPrefix(line, "Overall: ")
			if detail == "" || strings.HasPrefix(line, "Criterion ") || (!labelled && overall != "") {
				continue
			}
			overall = "Overall: " + clip(detail, 400)
			if labelled && detail != "stated goal not met." {
				break
			}
		}
		if overall != "" {
			findings = append(findings, overall)
		}
	}
	for _, c := range effective.Criteria {
		if c.Verdict != "not_met" {
			continue
		}
		prefix := "Criterion " + strconv.Itoa(c.Criterion) + ": "
		reason := "The implementation does not demonstrate this criterion."
		for _, line := range strings.Split(reasons, "\n") {
			if detail, ok := strings.CutPrefix(strings.TrimSpace(line), prefix); ok && detail != "" {
				reason = clip(detail, 400)
				break
			}
		}
		findings = append(findings, prefix+reason)
	}
	if len(best.RoleReasons) > 0 {
		for _, id := range slices.Sorted(maps.Keys(best.RoleReasons)) {
			reason := best.RoleReasons[id]
			findings = append(findings, clip(reason, 400))
			roleLines = append(roleLines, reason)
		}
	} else {
		// Records written before role explanations were stored separately.
		for _, line := range roleLines {
			if id, verdict, reason, ok := parseRoleLine(line); ok && verdict == goalNotMet && reason != "" && effective.RoleVerdicts[id] == goalNotMet {
				findings = append(findings, clip(strings.TrimSpace(line), 400))
			}
		}
	}
	reasons = strings.TrimSpace(strings.Join(append([]string{reasons}, roleLines...), "\n"))
	if reasons == "" {
		return GoalReasons{}, false, nil
	}
	return GoalReasons{
		Findings: findings, ReplyRevision: best.ReplyRevision, Repository: best.Repository, PullRequest: best.PullRequest, Head: best.Head,
		Issue: best.Issue, Digest: best.Digest, Phase: best.Phase, Reasons: clip(reasons, maxGoalReasons),
	}, true, nil
}

// replyReasons is a reply without its last fenced block, the answer.
func replyReasons(reply string) string {
	if m := fence.FindAllStringIndex(reply, -1); len(m) > 0 {
		last := m[len(m)-1]
		reply = reply[:last[0]] + reply[last[1]:]
	}
	return reply
}

// GoalReasonsSource is what the API reads.
type GoalReasonsSource interface {
	Reasons(ctx context.Context, repo string, pr int, head string) (GoalReasons, bool, error)
}

// GoalReasonsHandler serves GET GoalReasonsPath?repository=o/r&pullRequest=N&head=SHA.
// It answers 404 when no published check selects a kept reply for that
// head, 503 when it cannot read the check, issue or audit, and never logs a
// query's answer.
func GoalReasonsHandler(src GoalReasonsSource) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != GoalReasonsPath {
			http.NotFound(w, r)
			return
		}
		q := r.URL.Query()
		repo, head := q.Get("repository"), q.Get("head")
		pr, err := strconv.Atoi(q.Get("pullRequest"))
		if err != nil || pr <= 0 || !repoName.MatchString(repo) || !headSHA.MatchString(head) {
			http.Error(w, "bad query", http.StatusBadRequest)
			return
		}
		got, ok, err := src.Reasons(r.Context(), repo, pr, head)
		if err != nil {
			http.Error(w, "goal reasons unavailable", http.StatusServiceUnavailable)
			return
		}
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(got)
	})
}
