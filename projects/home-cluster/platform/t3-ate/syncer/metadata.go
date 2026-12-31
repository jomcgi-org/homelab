package syncer

import (
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/acp"
	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

// ProjectRoute maps an atespace or agentId glob pattern (e.g.
// "factory-r-homelab", "discord-*", "factory-r-homelab-review/*") to a target
// T3 Code projectId.
type ProjectRoute struct {
	Pattern   string
	ProjectID string
}

// ParseProjectRoute parses a "<pattern>=<projectId>" routing rule.
func ParseProjectRoute(raw string) (ProjectRoute, error) {
	pat, proj, ok := strings.Cut(strings.TrimSpace(raw), "=")
	pat = strings.TrimSpace(pat)
	proj = strings.TrimSpace(proj)
	if !ok || pat == "" || proj == "" {
		return ProjectRoute{}, fmt.Errorf("invalid project route %q: expected <pattern>=<projectId>", raw)
	}
	return ProjectRoute{Pattern: pat, ProjectID: proj}, nil
}

// ResolveProjectID picks the first matching ProjectRoute for (atespace, agentID),
// falling back to defaultProjectID when no route matches.
func ResolveProjectID(routes []ProjectRoute, defaultProjectID, atespace, agentID string) string {
	atespace = strings.TrimSpace(atespace)
	agentID = strings.TrimSpace(agentID)
	for _, r := range routes {
		if r.Pattern == "" || r.ProjectID == "" {
			continue
		}
		if matchRoutePattern(r.Pattern, agentID) || matchRoutePattern(r.Pattern, atespace) {
			return r.ProjectID
		}
	}
	return strings.TrimSpace(defaultProjectID)
}

// GroupRoute maps an atespace or agentId glob pattern (e.g.
// "factory-r-homelab", "discord-*") to a T3 Code ThreadGroup (collapsible
// sub-folder inside a project).
type GroupRoute struct {
	Pattern string
	Group   ThreadGroup
}

var reGroupID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

// ParseThreadGroup parses a "<groupId>:<groupName>" spec.
func ParseThreadGroup(raw string) (ThreadGroup, error) {
	id, name, ok := strings.Cut(strings.TrimSpace(raw), ":")
	id = strings.TrimSpace(id)
	name = strings.TrimSpace(name)
	if !ok || id == "" || name == "" {
		return ThreadGroup{}, fmt.Errorf("invalid thread group %q: expected <groupId>:<groupName>", raw)
	}
	if !reGroupID.MatchString(id) {
		return ThreadGroup{}, fmt.Errorf("invalid thread group id %q: must match ^[a-zA-Z0-9_-]{1,64}$", id)
	}
	if len([]rune(name)) > 80 {
		return ThreadGroup{}, fmt.Errorf("invalid thread group name %q: max 80 characters", name)
	}
	return ThreadGroup{ID: id, Name: name}, nil
}

// ParseGroupRoute parses a "<pattern>=<groupId>:<groupName>" routing rule.
func ParseGroupRoute(raw string) (GroupRoute, error) {
	pat, groupRaw, ok := strings.Cut(strings.TrimSpace(raw), "=")
	pat = strings.TrimSpace(pat)
	if !ok || pat == "" {
		return GroupRoute{}, fmt.Errorf("invalid group route %q: expected <pattern>=<groupId>:<groupName>", raw)
	}
	grp, err := ParseThreadGroup(groupRaw)
	if err != nil {
		return GroupRoute{}, fmt.Errorf("invalid group route %q: %w", raw, err)
	}
	return GroupRoute{Pattern: pat, Group: grp}, nil
}

// ResolveGroup picks the first matching GroupRoute for (atespace, agentID),
// falling back to defaultGroup when no route matches.
func ResolveGroup(routes []GroupRoute, defaultGroup *ThreadGroup, atespace, agentID string) *ThreadGroup {
	atespace = strings.TrimSpace(atespace)
	agentID = strings.TrimSpace(agentID)
	for _, r := range routes {
		if r.Pattern == "" || r.Group.ID == "" {
			continue
		}
		if matchRoutePattern(r.Pattern, agentID) || matchRoutePattern(r.Pattern, atespace) {
			g := r.Group
			return &g
		}
	}
	if defaultGroup != nil && defaultGroup.ID != "" {
		g := *defaultGroup
		return &g
	}
	return nil
}

func matchRoutePattern(pattern, value string) bool {
	if value == "" {
		return false
	}
	if pattern == value {
		return true
	}
	if strings.HasSuffix(pattern, "*") && !strings.ContainsAny(pattern[:len(pattern)-1], "*?[") {
		return strings.HasPrefix(value, pattern[:len(pattern)-1])
	}
	matched, err := path.Match(pattern, value)
	return err == nil && matched
}

// SessionMetadata holds structured title, issue, and PR metadata extracted from
// a kagent session's prompt history or session name.
type SessionMetadata struct {
	Label        string
	role         string // that the prompt or the actor names, or empty
	IssueTracker string
	IssueHost    string
	IssueScope   string
	IssueKey     string
	IssueTitle   string
	IssueURL     string
	PRHost       string
	PRRepo       string
	PRNumber     int
	PRURL        string
}

var (
	reIssueQuoted    = regexp.MustCompile(`\bIssue\s+([A-Z][A-Z0-9]+-\d+)\s+"([^"\r\n]+)"`)
	reRecutIssue     = regexp.MustCompile(`\bRe-cut\s+(\d+)\s+for\s+([A-Z][A-Z0-9]+-\d+)\b`)
	reRebaseIssue    = regexp.MustCompile(`\bRebase\s+round\s+(\d+)\s+for\s+([A-Z][A-Z0-9]+-\d+)\b`)
	reReviewRound    = regexp.MustCompile(`\bReview\s+round\s+(\d+)\s+for\s+([A-Z][A-Z0-9]+-\d+)\b`)
	reGoalCheck      = regexp.MustCompile(`(?i)pull\s+request\s+#(\d+)\s+in\s+([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+).*?meets\s+the\s+goal\s+of\s+its\s+issue\s+([A-Z][A-Z0-9]+-\d+)`)
	reReviewPR       = regexp.MustCompile(`(?i)Review\s+pull\s+request\s+#(\d+)\s+in\s+([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)`)
	reGitHubPRURL    = regexp.MustCompile(`https://github\.com/([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)/pull/(\d+)`)
	reFactoryRevName = regexp.MustCompile(`^factory-review/([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)/(\d+)$`)
	reFeaturePrompt    = regexp.MustCompile(`^# Feature Orchestrator: ([A-Z][A-Z0-9]+-\d+)[ \t]*(?:\r?\n\s*Title:[ \t]*([^\r\n]+))?`)
	reExperimentPrompt = regexp.MustCompile(`^# Experiment orchestrator: ([A-Z][A-Z0-9]+-\d+)\b`)
	reItemPrompt       = regexp.MustCompile(`^# Work Item Assignment: ([A-Z][A-Z0-9]+-\d+)[ \t]*(?:\r?\n\s*Title:[ \t]*([^\r\n]+))?`)
	reAnyHomeIssue   = regexp.MustCompile(`\b(HOME-\d+)\b`)
	reJSONChannel    = regexp.MustCompile(`"channel"\s*:\s*"([^"\\]+)"`)
	reJSONMessage    = regexp.MustCompile(`"(?:message|content)"\s*:\s*"([^"\\]{1,200})`)
)

// Roles of SessionMetadata that change the title of a thread in a folder.
const (
	roleFeature    = "feature orchestrator"
	roleExperiment = "experiment orchestrator"
	roleCoder      = "coder"
)

const (
	defaultIssueTracker = "itsaplan"
	defaultIssueHost    = "factory-plan.jomcgi.dev"
)

// ExtractSessionMetadata derives a concise sidebar label plus linked issue/PR
// metadata from a Substrate actor summary and its kagent conversation history.
func ExtractSessionMetadata(actor protocol.ActorSummary, msgs []protocol.HistoryMessage) SessionMetadata {
	firstUser := ""
	for _, msg := range msgs {
		if strings.EqualFold(strings.TrimSpace(msg.Role), "user") && strings.TrimSpace(msg.Text) != "" {
			firstUser = msg.Text
			break
		}
	}
	if meta, ok := orchestratorMetadata(actor, strings.TrimSpace(firstUser)); ok {
		meta.Label = truncateTitleRunes(cleanTitleText(meta.Label), 72)
		return meta
	}

	var meta SessionMetadata

	// 1. Check structured session name first (e.g. factory-review/jomcgi-org/homelab/9798).
	if m := reFactoryRevName.FindStringSubmatch(strings.TrimSpace(actor.SessionName)); len(m) == 3 {
		if num, err := strconv.Atoi(m[2]); err == nil && num > 0 {
			setPR(&meta, "github.com", m[1], num)
		}
	}

	if firstUser != "" {
		// Extract PR from URL or prose across all user messages (prefer first user message, then scan later rounds).
		if m := reGitHubPRURL.FindStringSubmatch(firstUser); len(m) == 3 {
			if num, err := strconv.Atoi(m[2]); err == nil && num > 0 {
				setPR(&meta, "github.com", m[1], num)
			}
		} else if m := reReviewPR.FindStringSubmatch(firstUser); len(m) == 3 {
			if num, err := strconv.Atoi(m[1]); err == nil && num > 0 {
				setPR(&meta, "github.com", m[2], num)
			}
		} else if m := reGoalCheck.FindStringSubmatch(firstUser); len(m) == 4 {
			if num, err := strconv.Atoi(m[1]); err == nil && num > 0 {
				setPR(&meta, "github.com", m[2], num)
			}
		}
		if meta.PRNumber == 0 {
			for _, msg := range msgs {
				if m := reGitHubPRURL.FindStringSubmatch(msg.Text); len(m) == 3 {
					if num, err := strconv.Atoi(m[2]); err == nil && num > 0 {
						setPR(&meta, "github.com", m[1], num)
						break
					}
				}
			}
		}

		// Extract issue + label from structured factory prompt shapes.
		item := reItemPrompt.FindStringSubmatch(strings.TrimSpace(firstUser))
		switch {
		case item != nil:
			meta.role = roleCoder
			setIssue(&meta, item[1], item[2])
			meta.Label = item[1]
			if meta.IssueTitle != "" {
				meta.Label += " - " + meta.IssueTitle
			}

		case reIssueQuoted.MatchString(firstUser):
			m := reIssueQuoted.FindStringSubmatch(firstUser)
			setIssue(&meta, m[1], m[2])
			meta.Label = fmt.Sprintf("%s - %s", m[1], cleanTitleText(m[2]))

		case reGoalCheck.MatchString(firstUser):
			m := reGoalCheck.FindStringSubmatch(firstUser)
			setIssue(&meta, m[3], "")
			meta.Label = fmt.Sprintf("%s - PR #%s (Goal check)", m[3], m[1])

		case reRecutIssue.MatchString(firstUser):
			m := reRecutIssue.FindStringSubmatch(firstUser)
			setIssue(&meta, m[2], "")
			if meta.PRNumber > 0 {
				meta.Label = fmt.Sprintf("%s - PR #%d (Re-cut %s)", m[2], meta.PRNumber, m[1])
			} else {
				meta.Label = fmt.Sprintf("%s - Re-cut %s", m[2], m[1])
			}

		case reRebaseIssue.MatchString(firstUser):
			m := reRebaseIssue.FindStringSubmatch(firstUser)
			setIssue(&meta, m[2], "")
			if meta.PRNumber > 0 {
				meta.Label = fmt.Sprintf("%s - PR #%d (Rebase %s)", m[2], meta.PRNumber, m[1])
			} else {
				meta.Label = fmt.Sprintf("%s - Rebase %s", m[2], m[1])
			}

		case reReviewRound.MatchString(firstUser):
			m := reReviewRound.FindStringSubmatch(firstUser)
			setIssue(&meta, m[2], "")
			if meta.PRNumber > 0 {
				meta.Label = fmt.Sprintf("%s - PR #%d (Review %s)", m[2], meta.PRNumber, m[1])
			} else {
				meta.Label = fmt.Sprintf("%s - Review %s", m[2], m[1])
			}

		case reReviewPR.MatchString(firstUser):
			m := reReviewPR.FindStringSubmatch(firstUser)
			kind := "Review"
			if strings.HasSuffix(actor.AgentID, "-interdiff") {
				kind = "Interdiff"
			}
			meta.Label = fmt.Sprintf("PR #%s - %s", m[1], kind)

		case strings.HasPrefix(strings.TrimSpace(firstUser), "Triage the HOME board"):
			meta.Label = "HOME board triage"

		case strings.Contains(firstUser, "most improve the factory's delivery metrics"):
			meta.Label = "Factory delivery metrics"

		case strings.HasPrefix(strings.TrimSpace(firstUser), "Find a documentation claim"):
			meta.Label = "Docs drift audit"

		case strings.HasPrefix(strings.TrimSpace(firstUser), "Find a factory delivery stage that fails"):
			meta.Label = "Delivery failure audit"

		case strings.HasPrefix(strings.TrimSpace(firstUser), "Compare the factory's trust rules"):
			meta.Label = "Trust rules audit"

		case strings.HasPrefix(strings.TrimSpace(actor.Atespace), "discord-"):
			meta.Label = extractDiscordLabel(firstUser)

		default:
			if im := reAnyHomeIssue.FindStringSubmatch(firstUser); len(im) == 2 {
				setIssue(&meta, im[1], "")
				if meta.PRNumber > 0 {
					meta.Label = fmt.Sprintf("%s - PR #%d", im[1], meta.PRNumber)
				} else {
					meta.Label = im[1]
				}
			} else {
				meta.Label = extractFallbackPromptLabel(firstUser)
			}
		}
	}

	if meta.Label == "" {
		if meta.PRNumber > 0 {
			kind := "Review"
			if strings.HasSuffix(actor.AgentID, "-interdiff") {
				kind = "Interdiff"
			}
			meta.Label = fmt.Sprintf("PR #%d - %s", meta.PRNumber, kind)
		} else if name := cleanSessionName(actor.SessionName); name != "" {
			meta.Label = name
		} else {
			meta.Label = protocol.ShortActorName(actor.Name)
		}
	}

	meta.Label = truncateTitleRunes(cleanTitleText(meta.Label), 72)
	return meta
}

// orchestratorMetadata names an orchestrator by its prompt, or by its actor
// while the prompt is not readable. The prompt lists many issues and pull
// requests, and only the feature of a feature orchestrator is its own.
func orchestratorMetadata(actor protocol.ActorSummary, prompt string) (meta SessionMetadata, ok bool) {
	feature := reFeaturePrompt.FindStringSubmatch(prompt)
	experiment := reExperimentPrompt.FindStringSubmatch(prompt)
	switch {
	case factoryRoot(actor), strings.HasPrefix(prompt, "# Factory Orchestrator"):
		meta.Label = "Factory Orchestrator"
	case strings.HasPrefix(prompt, "# Perf Orchestrator"), perfOrchestrator(actor):
		meta.Label = "Perf Orchestrator"
	case experiment != nil:
		setExperiment(&meta, experiment[1])
	case expOrchestratorKey(actor) != "":
		setExperiment(&meta, expOrchestratorKey(actor))
	case feature != nil:
		setFeature(&meta, feature[1], feature[2])
	case actor.Atespace == protocol.OrchestratorSpace && protocol.ValidFeatureKey(actor.FeatureKey):
		setFeature(&meta, actor.FeatureKey, actor.FeatureTitle)
	default:
		return meta, false
	}
	return meta, true
}

func setExperiment(meta *SessionMetadata, key string) {
	setIssue(meta, key, "")
	meta.role = roleExperiment
	meta.Label = "Experiment Orchestrator · " + key
}

func setFeature(meta *SessionMetadata, key, title string) {
	setIssue(meta, key, title)
	meta.role = roleFeature
	meta.Label = "Feature Orchestrator · " + key
	if meta.IssueTitle != "" {
		meta.Label = "Orchestrator · " + key + " - " + meta.IssueTitle
	}
}

func setPR(meta *SessionMetadata, host, repo string, number int) {
	meta.PRHost = host
	meta.PRRepo = repo
	meta.PRNumber = number
	meta.PRURL = fmt.Sprintf("https://%s/%s/pull/%d", host, repo, number)
}

func setIssue(meta *SessionMetadata, key, title string) {
	key = strings.TrimSpace(key)
	if key == "" {
		return
	}
	meta.IssueKey = key
	if strings.TrimSpace(title) != "" {
		meta.IssueTitle = cleanTitleText(title)
	}
	if scope, _, ok := strings.Cut(key, "-"); ok && scope != "" {
		meta.IssueScope = scope
	}
	if strings.HasPrefix(key, "HOME-") {
		meta.IssueTracker = defaultIssueTracker
		meta.IssueHost = defaultIssueHost
		meta.IssueURL = fmt.Sprintf("https://%s/factory/issue/%s", defaultIssueHost, key)
	}
}

func extractDiscordLabel(prompt string) string {
	ch := ""
	if m := reJSONChannel.FindStringSubmatch(prompt); len(m) == 2 {
		ch = strings.TrimPrefix(strings.TrimSpace(m[1]), "#")
	}
	snippet := ""
	if m := reJSONMessage.FindStringSubmatch(prompt); len(m) == 2 {
		snippet = cleanTitleText(m[1])
	}
	switch {
	case ch != "" && snippet != "":
		return fmt.Sprintf("#%s - %s", ch, snippet)
	case ch != "":
		return "#" + ch
	case snippet != "":
		return snippet
	default:
		return ""
	}
}

func extractFallbackPromptLabel(prompt string) string {
	trimmed := strings.TrimSpace(prompt)
	// Skip internal T3 instruction wrappers.
	if strings.HasPrefix(trimmed, "<t3_code_instructions>") {
		if idx := strings.Index(trimmed, "<user_request>"); idx >= 0 {
			rest := strings.TrimSpace(trimmed[idx+len("<user_request>"):])
			if end := strings.Index(rest, "</user_request>"); end >= 0 {
				rest = strings.TrimSpace(rest[:end])
			}
			trimmed = rest
		} else {
			return ""
		}
	}
	for _, line := range strings.Split(trimmed, "\n") {
		line = strings.TrimSpace(strings.TrimLeft(line, "#*- "))
		if line == "" || strings.HasPrefix(line, "<") {
			continue
		}
		return line
	}
	return ""
}

func cleanSessionName(sessionName string) string {
	s := strings.TrimSpace(sessionName)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "[t3:") {
		if end := strings.IndexByte(s, ']'); end > 0 && end < len(s)-1 {
			s = strings.TrimSpace(s[end+1:])
		}
	}
	if strings.HasPrefix(s, "<t3_code_instructions>") {
		return ""
	}
	return cleanTitleText(s)
}

func cleanTitleText(s string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
}

func truncateTitleRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	if max == 1 {
		return "…"
	}
	return strings.TrimSpace(string(runes[:max-1])) + "…"
}

// ActorStateEmoji maps a Substrate actor state to the compact leading state
// indicator used in T3 sidebar titles.
func ActorStateEmoji(state string) string {
	switch strings.ToUpper(strings.TrimSpace(state)) {
	case "RUNNING", "BOOTING", "STARTING", "RESUMING":
		return "🟢"
	case "SUSPENDING":
		return "🟡"
	case "SUSPENDED":
		return "⏸"
	case stateOrchestratorParked:
		return "💤"
	case "CRASHED":
		return "🔴"
	case acp.ActorStateDeleted:
		return "⚫"
	default:
		return "⚪"
	}
}

// FormatCompactActorTitle renders a clean sidebar title: "<emoji> <label>".
func FormatCompactActorTitle(state, label string) string {
	label = cleanTitleText(label)
	if label == "" {
		label = "actor"
	}
	return ActorStateEmoji(state) + " " + label
}

// ParseManagedCompactTitle recognizes both legacy FormatActorSessionTitle
// ("🟢 atespace · label (STATE)") and compact ("🟢 label") syncer-managed
// titles, returning ok=false if the user manually renamed the thread.
func ParseManagedCompactTitle(title, atespace string) (label, state string, isLegacy bool, ok bool) {
	if prevAtespace, prevLabel, prevState, legacyOK := acp.ParseManagedActorTitle(title); legacyOK {
		if atespace == "" || prevAtespace == atespace {
			return prevLabel, prevState, true, true
		}
		// Compact orchestrator titles ("🟢 Orchestrator · HOME-2511 - Foo (bar)")
		// also contain " · " and trailing parentheses; fall through when the
		// legacy atespace does not match.
	}

	trimmed := strings.TrimSpace(title)
	iconStates := []struct {
		prefix string
		state  string
	}{
		{"🟢 ", "RUNNING"},
		{"🟡 ", "SUSPENDING"},
		{"⏸ ", "SUSPENDED"},
		{"💤 ", stateOrchestratorParked},
		{"🔴 ", "CRASHED"},
		{"⚫ ", acp.ActorStateDeleted},
		{"⚪ ", "UNKNOWN"},
	}
	for _, entry := range iconStates {
		if entry.state == stateOrchestratorParked && atespace != "" &&
			atespace != protocol.FactoryOrchestratorSpace && atespace != protocol.OrchestratorSpace {
			continue
		}
		if strings.HasPrefix(trimmed, entry.prefix) {
			rest := strings.TrimSpace(strings.TrimPrefix(trimmed, entry.prefix))
			if rest != "" {
				return rest, entry.state, false, true
			}
		}
	}
	return "", "", false, false
}

func factoryRoot(a protocol.ActorSummary) bool {
	return a.Atespace == protocol.FactoryOrchestratorSpace || a.Role == "factory_orchestrator" || a.Zone == "factory_orchestrator"
}

var (
	reExpWorkflow = regexp.MustCompile(`^exp/[^/]+/[^/]+/([A-Z][A-Z0-9]+-\d+)\b`)
	reExpTurn     = regexp.MustCompile(`^exp-([A-Z][A-Z0-9]+-\d+)-`)
)

func expOrchestratorKey(a protocol.ActorSummary) string {
	if a.Atespace != protocol.OrchestratorSpace {
		return ""
	}
	for _, m := range [][]string{
		reExpWorkflow.FindStringSubmatch(a.WorkflowID),
		reExpTurn.FindStringSubmatch(a.TurnID),
	} {
		if m != nil {
			return m[1]
		}
	}
	return ""
}

// perfOrchestrator tells the perf orchestrator from the feature orchestrators in
// the same atespace.
func perfOrchestrator(a protocol.ActorSummary) bool {
	return a.Role == "perf_orchestrator" || a.Atespace == protocol.OrchestratorSpace &&
		(strings.HasPrefix(a.WorkflowID, "perf-orchestrator/") || strings.HasPrefix(a.TurnID, "perf-"))
}

// persistentOrchestrator reports whether the actor parks between its turns and
// wakes for a mesh message, so SUSPENDED does not mean that its work is over.
func persistentOrchestrator(a protocol.ActorSummary) bool {
	return factoryRoot(a) || perfOrchestrator(a) ||
		a.Atespace == protocol.OrchestratorSpace || a.Role == "orchestrator" || a.Zone == "orchestrator"
}

var (
	reExplorerTurn     = regexp.MustCompile(`^exp-(HOME-[0-9]+)-[a-z0-9]+-(e[0-9]+)-t[0-9]+`)
	reExplorerEnvelope = regexp.MustCompile(`\.exp\.(HOME-[0-9]+)\.explorer\.(e[0-9]+)$`)
	reCoderTurn        = regexp.MustCompile(`^wi-[A-Z][A-Z0-9]*-(HOME-[0-9]+)-`)
	rePrepushTurn      = regexp.MustCompile(`^prepush-[A-Z][A-Z0-9]*-(HOME-[0-9]+)-`)
	// The digits of a pull request, and then the 8 characters of its run.
	rePRReviewTurn = regexp.MustCompile(`^pr-review-.+?-([0-9]+)(?:-[a-z0-9]{8})?-r[0-9]+(?:\.|$)`)
)

// actorLabel names a thread by the role of its actor. The folder of the thread
// already names the work, so a label in it leaves that out.
func actorLabel(a protocol.ActorSummary, folder *ThreadGroup, meta SessionMetadata) string {
	id := ""
	if folder != nil && groupRank(folder) > 0 {
		id = folder.ID
	}
	key, label := meta.IssueKey, meta.Label
	explorer := reExplorerTurn.FindStringSubmatch(a.TurnID)
	if explorer == nil {
		explorer = reExplorerEnvelope.FindStringSubmatch(a.TurnID)
	}
	coder := reCoderTurn.FindStringSubmatch(a.TurnID)
	switch {
	case factoryRoot(a), perfOrchestrator(a):
	case explorer != nil:
		label = "Explorer " + explorer[2]
		if id == "" {
			label += " · " + explorer[1]
		}
	case meta.role == roleExperiment && id == protocol.ExperimentGroup+key:
		label = "Experiment Orchestrator"
	case meta.role == roleExperiment && id != "":
		label = "Experiment · " + key
	case meta.role == roleFeature && id == protocol.FeatureGroup+key:
		label = "Orchestrator"
	case meta.role == roleFeature && id != "":
		label = "Orchestrator · " + key
	case coder != nil && (meta.role != roleCoder || key != coder[1]):
		label = "Coder · " + coder[1]
	case meta.role == roleCoder:
		label = "Coder · " + label
	default:
		if m := rePrepushTurn.FindStringSubmatch(a.TurnID); m != nil {
			label = "Reviewer · " + m[1]
		} else if m := rePRReviewTurn.FindStringSubmatch(a.TurnID); m != nil {
			label = "Reviewer · PR #" + m[1]
		}
	}
	return truncateTitleRunes(label, 72)
}

// groupRank orders the folders by how closely they describe the work. It is zero
// for a folder of a static route or of the user.
func groupRank(g *ThreadGroup) int {
	switch {
	case g == nil:
		return 0
	case strings.HasPrefix(g.ID, protocol.NamedGroup):
		return 3
	case strings.HasPrefix(g.ID, protocol.FeatureGroup):
		return 2
	case strings.HasPrefix(g.ID, protocol.ExperimentGroup):
		return 1
	}
	return 0
}

// featureTitle returns the title of a feature. Without the mesh and the tracker,
// the prompt of the feature orchestrator still gives it.
func (s *Syncer) featureTitle(a protocol.ActorSummary) string {
	if title := cleanTitleText(a.FeatureTitle); title != "" {
		return title
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.featureTitles[a.FeatureKey]
}

func (s *Syncer) actorGroup(a protocol.ActorSummary) *ThreadGroup {
	if !s.cfg.DisableFeatureGrouping {
		if factoryRoot(a) {
			return nil
		}
		feature := protocol.ValidFeatureKey(a.FeatureKey)
		id, name := a.GroupKey, cleanTitleText(a.GroupTitle)
		switch {
		case feature && (!protocol.ValidGroupKey(id) || id == protocol.FeatureGroup+a.FeatureKey):
			id, name = protocol.FeatureGroup+a.FeatureKey, a.FeatureKey
			if title := s.featureTitle(a); title != "" {
				name += " · " + title
			}
		case !protocol.ValidGroupKey(id):
			id = ""
		case name == "":
			name = id
		}
		if id != "" {
			r := []rune(name)
			return &ThreadGroup{ID: id, Name: string(r[:min(len(r), 80)])}
		}
	}
	return ResolveGroup(s.cfg.GroupRoutes, s.cfg.DefaultGroup, a.Atespace, a.AgentID)
}

// changeGroup reports whether the thread moves to the desired folder. An outage
// of the mesh or of the factory orchestrator does not take a thread out of its
// folder. Leave a manually chosen folder alone when no route applies.
func (s *Syncer) changeGroup(actor protocol.ActorSummary, current, desired *ThreadGroup) bool {
	if !s.cfg.DisableFeatureGrouping && current != nil {
		if factoryRoot(actor) {
			return true
		}
		if rank := groupRank(current); rank > 0 {
			if groupRank(desired) < rank {
				if rank == groupRank(&ThreadGroup{ID: protocol.NamedGroup}) {
					return actor.GroupKnown
				}
				return actor.FeatureKnown
			}
			// Moving between two different named folders requires both mesh and
			// orchestrator group visibility so a mesh outage cannot jump a coder
			// from its feature's named folder to a different task-level folder.
			if desired != nil && desired.ID != current.ID && rank == groupRank(&ThreadGroup{ID: protocol.NamedGroup}) && (!actor.GroupKnown || !actor.FeatureKnown) {
				return false
			}
		}
	}
	// Without the mesh, the turn still names the work but not its title.
	if desired != nil && current != nil && desired.ID == current.ID && groupRank(current) > 0 &&
		cleanTitleText(actor.FeatureTitle+actor.GroupTitle) == "" &&
		current.Name != actor.FeatureKey && current.Name != current.ID {
		return false
	}
	return desired != nil && (current == nil || *desired != *current)
}
