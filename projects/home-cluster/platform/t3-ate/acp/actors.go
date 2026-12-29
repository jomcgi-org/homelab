package acp

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

// ActorSessionPrefix namespaces Substrate factory/cluster actor sessions in
// ACP session/list, session/load, and session/resume so they never collide with
// bridge-owned kagent session IDs.
const ActorSessionPrefix = "actor:"

// maxListedSessions matches T3 Code's AcpRegistryListSessionsResult schema cap.
const maxListedSessions = 256

// FormatActorSessionID builds the ACP sessionId for a Substrate actor.
func FormatActorSessionID(atespace, name string) string {
	return ActorSessionPrefix + strings.TrimSpace(atespace) + "/" + strings.TrimSpace(name)
}

// ParseActorSessionID parses an ACP actor sessionId ("actor:<atespace>/<name>").
func ParseActorSessionID(sessionID string) (atespace, name string, ok bool) {
	if !strings.HasPrefix(sessionID, ActorSessionPrefix) {
		return "", "", false
	}
	rest := strings.TrimPrefix(sessionID, ActorSessionPrefix)
	a, n, splitOK := splitActorRef(rest)
	if !splitOK {
		return "", "", false
	}
	if strings.ContainsAny(a, " \t\r\n") || strings.ContainsAny(n, " \t\r\n") {
		return "", "", false
	}
	if a == "." || a == ".." || n == "." || n == ".." {
		return "", "", false
	}
	return a, n, true
}

// ActorStatePriority orders actors for session listing and sync selection:
// active actors first, crashed actors next, unknown states next, suspended last.
func ActorStatePriority(state string) int {
	switch strings.ToUpper(strings.TrimSpace(state)) {
	case "RUNNING", "BOOTING", "STARTING", "RESUMING", "SUSPENDING":
		return 0
	case "CRASHED":
		return 1
	case "SUSPENDED":
		return 3
	default:
		return 2
	}
}

// IsActiveActorState reports whether an actor state represents a live/in-flight actor.
func IsActiveActorState(state string) bool {
	return ActorStatePriority(state) == 0
}

// SortActorsForSessionList orders actors with live & crashed runs first and
// newest UUIDv7 session names first within each state bucket.
func SortActorsForSessionList(actors []protocol.ActorSummary) {
	sort.SliceStable(actors, func(i, j int) bool {
		pi := ActorStatePriority(actors[i].State)
		pj := ActorStatePriority(actors[j].State)
		if pi != pj {
			return pi < pj
		}
		if actors[i].Atespace != actors[j].Atespace {
			return actors[i].Atespace < actors[j].Atespace
		}
		// UUIDv7-based actor names (e.g. session-01a259c8-...) sort newest-first in reverse order.
		return actors[i].Name > actors[j].Name
	})
}

// FormatActorSessionTitle formats a compact, scannable T3 sidebar thread title
// for a Substrate actor, preferring the kagent session's real name when present.
func FormatActorSessionTitle(a protocol.ActorSummary) string {
	state := strings.ToUpper(strings.TrimSpace(a.State))
	if state == "" {
		state = "UNKNOWN"
	}
	icon := actorStateIcon(state)
	label := formatActorSessionLabel(a.SessionName)
	if label == "" {
		label = shortenActorName(a.Name)
	}
	return fmt.Sprintf("%s %s · %s (%s)", icon, a.Atespace, label, state)
}

func formatActorSessionLabel(sessionName string) string {
	s := strings.TrimSpace(sessionName)
	if s == "" {
		return ""
	}
	// Strip internal "[t3:<id>]" tag prefix if present.
	if strings.HasPrefix(s, "[t3:") {
		if end := strings.IndexByte(s, ']'); end > 0 && end < len(s)-1 {
			s = strings.TrimSpace(s[end+1:])
		}
	}
	// Collapse whitespace/newlines so the sidebar title stays single-line.
	s = strings.Join(strings.Fields(s), " ")
	if s == "" {
		return ""
	}
	if len([]rune(s)) > 48 {
		return strings.TrimSpace(truncateRunes(s, 47)) + "…"
	}
	return s
}

// ActorStateDeleted represents a previously imported Substrate actor that no
// longer exists in the cluster.
const ActorStateDeleted = protocol.ActorStateDeleted

// ActorShouldBeSettled reports whether an actor state maps to a settled
// (inactive/done) T3 thread rather than an active thread needing attention.
// Active/in-flight actors and CRASHED actors stay active; SUSPENDED and DELETED
// actors settle.
func ActorShouldBeSettled(state string) bool {
	switch strings.ToUpper(strings.TrimSpace(state)) {
	case "SUSPENDED", ActorStateDeleted:
		return true
	default:
		return false
	}
}

// ParseManagedActorTitle parses a title formatted by FormatActorSessionTitle
// ("<icon> <atespace> · <label> (<STATE>)"). Returns ok=false if the user
// manually renamed the thread to a custom title.
func ParseManagedActorTitle(title string) (atespace, shortName, state string, ok bool) {
	trimmed := strings.TrimSpace(title)
	var rest string
	for _, icon := range []string{"🟢 ", "🔴 ", "🟡 ", "⏸ ", "⚪ ", "⚫ "} {
		if strings.HasPrefix(trimmed, icon) {
			rest = strings.TrimPrefix(trimmed, icon)
			break
		}
	}
	if rest == "" {
		return "", "", "", false
	}
	a, afterDot, found := strings.Cut(rest, " · ")
	if !found || strings.TrimSpace(a) == "" {
		return "", "", "", false
	}
	openIdx := strings.LastIndex(afterDot, " (")
	if openIdx <= 0 || !strings.HasSuffix(afterDot, ")") {
		return "", "", "", false
	}
	sn := strings.TrimSpace(afterDot[:openIdx])
	st := strings.ToUpper(strings.TrimSpace(afterDot[openIdx+2 : len(afterDot)-1]))
	if sn == "" || st == "" {
		return "", "", "", false
	}
	return strings.TrimSpace(a), sn, st, true
}

func actorStateIcon(state string) string {
	switch state {
	case "RUNNING", "BOOTING", "STARTING", "RESUMING":
		return "🟢"
	case "CRASHED":
		return "🔴"
	case "SUSPENDING":
		return "🟡"
	case "SUSPENDED":
		return "⏸"
	case ActorStateDeleted:
		return "⚫"
	default:
		return "⚪"
	}
}

func shortenActorName(name string) string {
	trimmed := protocol.ShortActorName(name)
	if len(trimmed) > 32 {
		return trimmed[:32]
	}
	return trimmed
}

func formatActorSessionOverview(d *protocol.ActorDetailResponse) string {
	var b strings.Builder
	b.WriteString(formatActorDetailMarkdown(d))
	b.WriteString("\n\n---\n")
	if d != nil && !d.Interactive && d.State != ActorStateDeleted && protocol.MeshActor(d.Atespace, d.Name) {
		b.WriteString("Send text to ask this actor through the operator mesh.\n\n")
	}
	if d != nil && d.TurnID != "" {
		b.WriteString("**Factory v2 turn** (send one of these commands as the whole message):\n")
		b.WriteString("- `watch` (or `/ate-watch`): follow the turn read-only until it ends\n")
		b.WriteString("- `history [N|all]` (or `/ate-history`): show the prompt and what the agent wrote\n")
		if hint := steerHint(d.ActorSummary); hint != "" {
			b.WriteString("- " + hint + "\n")
		}
		b.WriteString("- `status` · `suspend [async|sync]` · `revert` · `/ate-egress` · `/ate-factory`")
	} else if d != nil && d.Interactive && d.SessionID != "" {
		b.WriteString("**Interactive factory session** (send a message, or one of these commands as the whole message):\n")
		b.WriteString("- **Any message** — sends guidance to this kagent session (auto-cancels an active task to steer mid-session, or auto-reverts if crashed)\n")
		b.WriteString("- `history [N|all]` (or `/ate-history`) — show conversation transcript from kagent\n")
		b.WriteString("- `watch` (or `/ate-watch`) — attach read-only to the live running task (cancelling watch won't stop the agent)\n")
		b.WriteString("- `restart` (or `/ate-restart [prompt]`) — recover/restart the session and optionally send a prompt\n")
		b.WriteString("- `status` · `suspend [async|sync]` · `revert` · `/ate-egress` · `/ate-factory`")
	} else {
		b.WriteString("**Factory actor controls** (type directly in this thread or use `/ate-*`):\n")
		b.WriteString("- `status` — refresh live actor state, node placement, snapshots, and egress policy\n")
		b.WriteString("- `suspend` or `suspend sync` — suspend the actor to free worker compute\n")
		b.WriteString("- `revert` — recover a crashed actor from its last durable snapshot\n")
		b.WriteString("- `/ate-factory` — view all cluster and factory Substrate actors")
	}
	return b.String()
}

// steerHint names the command that updates the workflow of a work item.
func steerHint(a protocol.ActorSummary) string {
	if !strings.HasPrefix(a.WorkflowID, "wi/") {
		return ""
	}
	return fmt.Sprintf("`/steer %s <message>`: give guidance for the next turn of this work item", a.WorkflowID)
}

// actorHistory reads what the agent of an actor wrote. It is nil for an actor without a transcript.
// The bridge names no turn for the actor of one of its own sessions.
func (s *Server) actorHistory(ctx context.Context, a protocol.ActorSummary) (*protocol.HistoryResponse, error) {
	switch {
	case a.TurnID != "":
		return s.bridge.GetActorHistory(ctx, a.Atespace, a.Name)
	case a.Interactive && a.SessionID != "":
		return s.bridge.GetHistory(ctx, a.SessionID)
	}
	return nil, nil
}

type actorActionKind int

const (
	actorActionReply actorActionKind = iota
	actorActionWatch
	actorActionMessage
	actorActionSendTurn
)

type actorPromptAction struct {
	kind            actorActionKind
	reply           string
	kagentSessionID string // empty for the watch of an actor without a session
	actorAtespace   string
	actorName       string
	turnReq         protocol.TurnRequest
}

func (s *Server) resolveActorInteractiveSession(ctx context.Context, acpSessionID, atespace, actorName string) (kagentSessionID string, detail *protocol.ActorDetailResponse, err error) {
	detail, err = s.bridge.GetActor(ctx, atespace, actorName)
	if err != nil {
		return "", nil, err
	}
	if detail != nil && detail.Interactive && detail.SessionID != "" {
		kagentSessionID = detail.SessionID
		s.mu.Lock()
		if sess, ok := s.sessions[acpSessionID]; ok {
			sess.kagentSessionID = kagentSessionID
			if detail.AgentID != "" {
				sess.agentID = detail.AgentID
			}
		}
		s.mu.Unlock()
	}
	return kagentSessionID, detail, nil
}

// plainCommand reads a whole message as one of the commands that need no slash in the session of a
// factory actor. Any other message is for the agent, also when it starts with such a word.
func plainCommand(message string) (cmd, args string, ok bool) {
	words := strings.Fields(strings.ToLower(message))
	if len(words) == 0 {
		return cmdAteStatus, "", true
	}
	args = strings.Join(words[1:], " ")
	switch words[0] {
	case "status", "refresh", "inspect", "info", "help", "?":
		return cmdAteStatus, args, args == ""
	case "watch", "tail", "attach":
		return cmdAteWatch, args, args == ""
	case "restart":
		return cmdAteRestart, args, args == ""
	case "revert", "recover":
		return cmdAteRevert, args, args == ""
	case "suspend":
		return cmdAteSuspend, args, args == "" || args == protocol.SuspendAsync || args == protocol.SuspendSync
	case "history":
		_, err := strconv.Atoi(args)
		return cmdAteHistory, args, args == "" || args == "all" || err == nil
	}
	return "", "", false
}

func (s *Server) planActorPrompt(ctx context.Context, acpSessionID, atespace, actorName string, prompt promptInput) (actorPromptAction, error) {
	if len(prompt.turn.Images) == 0 {
		if cmd, args, ok := plainCommand(prompt.message); ok {
			return s.planActorCommand(ctx, acpSessionID, atespace, actorName, prompt.turn.MessageID, cmd, args)
		}
	}

	// If this factory actor has a backing interactive kagent session, send the
	// message directly (auto-steering any active run and auto-reverting if crashed).
	kagentID, _ := s.sessionSnapshot(acpSessionID)
	if kagentID == "" {
		resolvedID, detail, err := s.resolveActorInteractiveSession(ctx, acpSessionID, atespace, actorName)
		if err != nil {
			return actorPromptAction{}, err
		}
		if resolvedID == "" && detail != nil && detail.State != ActorStateDeleted && protocol.MeshActor(atespace, actorName) {
			if len(prompt.turn.Images) > 0 {
				return actorPromptAction{kind: actorActionReply, reply: "Factory mesh messages support text only."}, nil
			}
			return actorPromptAction{kind: actorActionMessage, actorAtespace: atespace, actorName: actorName, turnReq: protocol.TurnRequest{Text: prompt.message}}, nil
		}
		if detail != nil && detail.TurnID != "" {
			reply := fmt.Sprintf("The agent did not get this message: `%s/%s` runs one Factory v2 turn. Use `watch`, `history [N|all]` or `status`.", atespace, actorName)
			if hint := steerHint(detail.ActorSummary); hint != "" {
				reply += "\n\n- " + hint
			}
			return actorPromptAction{kind: actorActionReply, reply: reply}, nil
		}
		kagentID = resolvedID
	}
	if kagentID != "" {
		return actorPromptAction{
			kind:            actorActionSendTurn,
			kagentSessionID: kagentID,
			turnReq: protocol.TurnRequest{
				MessageID:       prompt.turn.MessageID,
				Text:            strings.Join(nonEmpty(prompt.appContext, prompt.message), "\n\n"),
				Images:          prompt.turn.Images,
				InterruptActive: true,
			},
		}, nil
	}

	return actorPromptAction{
		kind: actorActionReply,
		reply: fmt.Sprintf(
			"This thread is attached to factory Substrate actor `%s/%s` in monitor/control mode (no delegated kagent identity is currently available on the bridge).\n\n"+
				"Use `status`, `suspend [async|sync]`, `revert`, `/ate-egress`, or `/ate-factory`.",
			atespace, actorName,
		),
	}, nil
}

// planActorCommand runs a command in the session of a factory actor.
func (s *Server) planActorCommand(ctx context.Context, acpSessionID, atespace, actorName, messageID, cmd, args string) (actorPromptAction, error) {
	reply := func(text string, err error) (actorPromptAction, error) {
		return actorPromptAction{kind: actorActionReply, reply: text}, err
	}
	ref := atespace + "/" + actorName
	switch cmd {
	case cmdAteDelete:
		return reply(fmt.Sprintf("Cannot delete external factory actor `%s` from a T3 thread. Use `/ate-suspend` or `/ate-revert` instead.", ref), nil)
	case cmdAteSuspend:
		mode := strings.ToLower(fallback(args, protocol.SuspendAsync))
		if mode != protocol.SuspendAsync && mode != protocol.SuspendSync {
			return reply("Usage: `/ate-suspend [async|sync]`", nil)
		}
		res, err := s.bridge.SuspendActor(ctx, atespace, actorName, mode)
		if err != nil {
			return actorPromptAction{}, err
		}
		return reply(formatActionMarkdown(fmt.Sprintf("Suspend `%s`", ref), mode, res), nil)
	case cmdAteSteer:
		if args == "" {
			return reply("Usage: `/ate-steer <guidance message>`", nil)
		}
	}

	kagentID, detail, err := s.resolveActorInteractiveSession(ctx, acpSessionID, atespace, actorName)
	if err != nil {
		return actorPromptAction{}, err
	}
	switch cmd {
	case cmdAteStatus:
		out := formatActorSessionOverview(detail)
		if kagentID != "" {
			if td, terr := s.bridge.GetThread(ctx, kagentID); terr == nil && td != nil && td.ActiveTaskID != "" {
				out = fmt.Sprintf("**Active kagent task:** `%s` (`%s`) — run `watch` to stream live or type guidance to steer.\n\n%s",
					td.ActiveTaskID, fallback(td.ActiveTaskState, "WORKING"), out)
			}
		}
		return reply(out, nil)
	case cmdAteEgress:
		return reply(formatEgressPolicyMarkdown(&protocol.ThreadDetail{
			ThreadSummary: protocol.ThreadSummary{
				SessionID: fallback(detail.SessionID, ref),
				AgentID:   fallback(detail.AgentID, atespace),
			},
			EgressPolicy: detail.EgressPolicy,
		}), nil)
	case cmdAteRevert:
		return reply(s.revertActor(ctx, atespace, actorName, detail))
	case cmdAteRestart:
		if kagentID == "" || args == "" && isCrashed(detail.State) {
			return reply(s.revertActor(ctx, atespace, actorName, detail))
		}
		return s.planRestart(ctx, kagentID, messageID, args)
	}

	if detail.TurnID != "" {
		switch cmd {
		case cmdAteHistory:
			return reply(formatHistory(detail.TurnID, args, func() (*protocol.HistoryResponse, error) {
				return s.bridge.GetActorHistory(ctx, atespace, actorName)
			}))
		case cmdAteWatch:
			return actorPromptAction{kind: actorActionWatch, actorAtespace: atespace, actorName: actorName}, nil
		}
	}
	if kagentID == "" {
		return reply(fmt.Sprintf("`/%s` is unavailable for `%s`: this actor is currently in monitor/control mode (no delegated kagent identity configured).", cmd, ref), nil)
	}
	switch cmd {
	case cmdAteHistory:
		return reply(s.cmdHistory(ctx, kagentID, args))
	case cmdAteWatch:
		return actorPromptAction{kind: actorActionWatch, kagentSessionID: kagentID}, nil
	default: // cmdAteSteer
		return actorPromptAction{
			kind:            actorActionSendTurn,
			kagentSessionID: kagentID,
			turnReq:         protocol.TurnRequest{MessageID: messageID, Text: args, InterruptActive: true},
		}, nil
	}
}

// revertActor restores a crashed actor from its last snapshot. Substrate also reverts a running
// actor, which drops all work since that snapshot.
func (s *Server) revertActor(ctx context.Context, atespace, actorName string, detail *protocol.ActorDetailResponse) (string, error) {
	return revertCrashed(atespace+"/"+actorName, detail.State, func() (*protocol.ActionResponse, error) {
		return s.bridge.RevertActor(ctx, atespace, actorName)
	})
}

func revertCrashed(ref, state string, revert func() (*protocol.ActionResponse, error)) (string, error) {
	if !isCrashed(state) {
		return fmt.Sprintf("Nothing changed: `%s` is in state `%s`. A revert needs a crashed actor, because it drops all work since the last snapshot.", ref, fallback(state, "unknown")), nil
	}
	res, err := revert()
	if err != nil {
		return "", err
	}
	return formatActionMarkdown(fmt.Sprintf("Substrate Actor Reverted (`%s`)", ref), "", res), nil
}

func isCrashed(state string) bool {
	return strings.EqualFold(state, "CRASHED")
}

// threadState returns the state of the actor of a thread. The bridge does not mark a thread as crashed.
func threadState(d *protocol.ThreadDetail) string {
	if d.Actor != nil {
		return d.Actor.State
	}
	return d.RuntimeState
}

func (s *Server) planRestart(ctx context.Context, kagentID, messageID, prompt string) (actorPromptAction, error) {
	detail, err := s.bridge.GetThread(ctx, kagentID)
	if err != nil {
		return actorPromptAction{}, err
	}
	revertedMsg := ""
	if isCrashed(threadState(detail)) {
		res, rerr := s.bridge.RevertThread(ctx, kagentID)
		switch {
		case rerr == nil:
			revertedMsg = res.Message
		case bridgeStatus(rerr) != http.StatusConflict: // the restart ends an active turn
			return actorPromptAction{}, rerr
		}
	}
	prompt = strings.TrimSpace(prompt)
	if prompt != "" {
		return actorPromptAction{
			kind:            actorActionSendTurn,
			kagentSessionID: kagentID,
			turnReq: protocol.TurnRequest{
				MessageID:       messageID,
				Text:            prompt,
				InterruptActive: true,
			},
		}, nil
	}
	var b strings.Builder
	b.WriteString("### Session Restart Ready\n\n")
	b.WriteString(fmt.Sprintf("- **Session:** `%s`\n", kagentID))
	if detail.AgentID != "" {
		b.WriteString(fmt.Sprintf("- **Agent:** `%s`\n", detail.AgentID))
	}
	if revertedMsg != "" {
		b.WriteString(fmt.Sprintf("- **Recovery:** %s\n", revertedMsg))
	} else {
		b.WriteString(fmt.Sprintf("- **Runtime State:** `%s`\n", fallback(detail.RuntimeState, "ready")))
	}
	if detail.ActiveTaskID != "" {
		if _, cerr := s.bridge.CancelTurn(ctx, kagentID, detail.ActiveTaskID); cerr == nil {
			b.WriteString(fmt.Sprintf("- **Active Task:** cancelled `%s`\n", detail.ActiveTaskID))
		}
	}
	b.WriteString("\nSend any message here (or `/ate-restart <prompt>`) to wake and continue this session from its durable snapshot.")
	return actorPromptAction{kind: actorActionReply, reply: b.String()}, nil
}
