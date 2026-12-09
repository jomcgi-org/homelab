package acp

import (
	"context"
	"fmt"
	"sort"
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
const ActorStateDeleted = "DELETED"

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
	trimmed := strings.TrimSpace(name)
	// Compact UUID-suffixed session actor names like
	// "session-01a238bc-42ec-7cbe-9624-2bc7e50f8c5b" -> "session-01a238bc".
	if strings.HasPrefix(trimmed, "session-") && len(trimmed) > len("session-")+8 {
		rest := trimmed[len("session-"):]
		if idx := strings.IndexByte(rest, '-'); idx >= 8 {
			return "session-" + rest[:idx]
		}
	}
	if len(trimmed) > 32 {
		return trimmed[:32]
	}
	return trimmed
}

func formatActorSessionOverview(d *protocol.ActorDetailResponse) string {
	var b strings.Builder
	b.WriteString(formatActorDetailMarkdown(d))
	b.WriteString("\n\n---\n")
	if d != nil && d.Interactive && d.SessionID != "" {
		b.WriteString("**Interactive factory session** (type guidance directly to continue or steer mid-run, or use shortcuts / `/ate-*`):\n")
		b.WriteString("- **Any message** — sends guidance to this kagent session (auto-cancels an active task to steer mid-session, or auto-reverts if crashed)\n")
		b.WriteString("- `history [N]` (or `/ate-history`) — show conversation transcript from kagent\n")
		b.WriteString("- `watch` (or `/ate-watch`) — attach read-only to the live running task (cancelling watch won't stop the agent)\n")
		b.WriteString("- `steer <msg>` (or `/ate-steer <msg>`) — explicitly interrupt any active run and steer with new guidance\n")
		b.WriteString("- `restart [prompt]` (or `/ate-restart [prompt]`) — recover/restart the session and optionally send a prompt\n")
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

type actorActionKind int

const (
	actorActionReply actorActionKind = iota
	actorActionWatch
	actorActionSendTurn
)

type actorPromptAction struct {
	kind            actorActionKind
	reply           string
	kagentSessionID string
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

func (s *Server) planActorPrompt(ctx context.Context, acpSessionID, atespace, actorName string, turnReq protocol.TurnRequest) (actorPromptAction, error) {
	cleaned := strings.TrimSpace(stripPromptWrappers(turnReq.Text))
	fields := strings.Fields(cleaned)

	if len(fields) == 0 && len(turnReq.Images) == 0 {
		detail, err := s.bridge.GetActor(ctx, atespace, actorName)
		if err != nil {
			return actorPromptAction{}, err
		}
		return actorPromptAction{kind: actorActionReply, reply: formatActorSessionOverview(detail)}, nil
	}

	if len(turnReq.Images) == 0 && len(fields) > 0 {
		verb := strings.ToLower(fields[0])
		argStr := strings.TrimSpace(cleaned[len(fields[0]):])

		switch verb {
		case "status", "refresh", "inspect", "info":
			kagentID, detail, err := s.resolveActorInteractiveSession(ctx, acpSessionID, atespace, actorName)
			if err != nil {
				return actorPromptAction{}, err
			}
			out := formatActorSessionOverview(detail)
			if kagentID != "" {
				if td, terr := s.bridge.GetThread(ctx, kagentID); terr == nil && td != nil && td.ActiveTaskID != "" {
					out = fmt.Sprintf("**Active kagent task:** `%s` (`%s`) — run `watch` to stream live or type guidance to steer.\n\n%s",
						td.ActiveTaskID, fallback(td.ActiveTaskState, "WORKING"), out)
				}
			}
			return actorPromptAction{kind: actorActionReply, reply: out}, nil

		case "history":
			kagentID, _, err := s.resolveActorInteractiveSession(ctx, acpSessionID, atespace, actorName)
			if err != nil {
				return actorPromptAction{}, err
			}
			if kagentID == "" {
				return actorPromptAction{
					kind:  actorActionReply,
					reply: fmt.Sprintf("Session history is unavailable for `%s/%s`: this actor is currently in monitor/control mode (no delegated kagent identity configured).", atespace, actorName),
				}, nil
			}
			reply, err := s.cmdHistory(ctx, kagentID, argStr)
			if err != nil {
				return actorPromptAction{}, err
			}
			return actorPromptAction{kind: actorActionReply, reply: reply}, nil

		case "watch", "tail", "attach":
			if len(fields) == 1 {
				kagentID, _, err := s.resolveActorInteractiveSession(ctx, acpSessionID, atespace, actorName)
				if err != nil {
					return actorPromptAction{}, err
				}
				if kagentID == "" {
					return actorPromptAction{
						kind:  actorActionReply,
						reply: fmt.Sprintf("Live watch is unavailable for `%s/%s`: this actor is currently in monitor/control mode (no delegated kagent identity configured).", atespace, actorName),
					}, nil
				}
				return actorPromptAction{
					kind:            actorActionWatch,
					kagentSessionID: kagentID,
				}, nil
			}

		case "steer":
			if argStr == "" {
				return actorPromptAction{kind: actorActionReply, reply: "Usage: `steer <guidance message>`"}, nil
			}
			kagentID, _, err := s.resolveActorInteractiveSession(ctx, acpSessionID, atespace, actorName)
			if err != nil {
				return actorPromptAction{}, err
			}
			if kagentID == "" {
				return actorPromptAction{
					kind:  actorActionReply,
					reply: fmt.Sprintf("Cannot steer `%s/%s`: no delegated kagent identity is configured for this actor.", atespace, actorName),
				}, nil
			}
			return actorPromptAction{
				kind:            actorActionSendTurn,
				kagentSessionID: kagentID,
				turnReq: protocol.TurnRequest{
					MessageID:       turnReq.MessageID,
					Text:            argStr,
					InterruptActive: true,
				},
			}, nil

		case "restart":
			kagentID, _, err := s.resolveActorInteractiveSession(ctx, acpSessionID, atespace, actorName)
			if err != nil {
				return actorPromptAction{}, err
			}
			if kagentID == "" {
				// Monitor-only fallback: revert the Substrate actor directly.
				res, rerr := s.bridge.RevertActor(ctx, atespace, actorName)
				if rerr != nil {
					return actorPromptAction{}, rerr
				}
				return actorPromptAction{
					kind:  actorActionReply,
					reply: formatActionMarkdown(fmt.Sprintf("Restart / Revert `%s/%s`", atespace, actorName), "", res),
				}, nil
			}
			return s.planRestart(ctx, kagentID, turnReq.MessageID, argStr)

		case "suspend":
			if len(fields) <= 2 {
				mode := "async"
				if len(fields) == 2 {
					switch strings.ToLower(fields[1]) {
					case "sync":
						mode = "sync"
					case "async":
						mode = "async"
					default:
						return actorPromptAction{kind: actorActionReply, reply: "Usage: `suspend [async|sync]`"}, nil
					}
				}
				res, err := s.bridge.SuspendActor(ctx, atespace, actorName, mode)
				if err != nil {
					return actorPromptAction{}, err
				}
				return actorPromptAction{
					kind:  actorActionReply,
					reply: formatActionMarkdown(fmt.Sprintf("Suspend `%s/%s`", atespace, actorName), mode, res),
				}, nil
			}

		case "revert", "recover":
			if len(fields) == 1 {
				kagentID, _, _ := s.resolveActorInteractiveSession(ctx, acpSessionID, atespace, actorName)
				if kagentID != "" {
					res, err := s.bridge.RevertThread(ctx, kagentID)
					if err != nil {
						return actorPromptAction{}, err
					}
					return actorPromptAction{
						kind:  actorActionReply,
						reply: formatActionMarkdown(fmt.Sprintf("Revert `%s/%s`", atespace, actorName), "", res),
					}, nil
				}
				res, err := s.bridge.RevertActor(ctx, atespace, actorName)
				if err != nil {
					return actorPromptAction{}, err
				}
				return actorPromptAction{
					kind:  actorActionReply,
					reply: formatActionMarkdown(fmt.Sprintf("Revert `%s/%s`", atespace, actorName), "", res),
				}, nil
			}

		case "help", "?":
			if len(fields) == 1 {
				_, detail, err := s.resolveActorInteractiveSession(ctx, acpSessionID, atespace, actorName)
				if err == nil && detail != nil {
					return actorPromptAction{kind: actorActionReply, reply: formatActorSessionOverview(detail)}, nil
				}
				return actorPromptAction{
					kind: actorActionReply,
					reply: fmt.Sprintf(
						"This thread is attached to Substrate actor `%s/%s`.\n\n"+
							"Available commands:\n"+
							"- `status` (or `/ate-status`) — refresh actor status, active task, node/worker placement, and egress\n"+
							"- `history [N]` (or `/ate-history`) — show conversation transcript\n"+
							"- `watch` (or `/ate-watch`) — attach read-only to the live running task\n"+
							"- `steer <msg>` (or `/ate-steer <msg>`) — interrupt an active run and send guidance\n"+
							"- `restart [prompt]` (or `/ate-restart [prompt]`) — recover/restart the session\n"+
							"- `suspend [async|sync]` (or `/ate-suspend`) — suspend the actor\n"+
							"- `revert` (or `/ate-revert`) — recover a crashed actor from its last snapshot\n"+
							"- `/ate-egress` · `/ate-factory`",
						atespace, actorName,
					),
				}, nil
			}
		}
	}

	// Default for non-command text or image attachments: if this factory actor has
	// a backing interactive kagent session, send the message directly (auto-steering
	// any active run and auto-reverting if crashed).
	kagentID, _ := s.sessionSnapshot(acpSessionID)
	if kagentID == "" {
		resolvedID, _, err := s.resolveActorInteractiveSession(ctx, acpSessionID, atespace, actorName)
		if err != nil {
			return actorPromptAction{}, err
		}
		kagentID = resolvedID
	}
	if kagentID != "" {
		req := protocol.TurnRequest{
			MessageID:       turnReq.MessageID,
			Text:            cleaned,
			Images:          turnReq.Images,
			InterruptActive: true,
		}
		return actorPromptAction{
			kind:            actorActionSendTurn,
			kagentSessionID: kagentID,
			turnReq:         req,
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

func (s *Server) planRestart(ctx context.Context, kagentID, messageID, prompt string) (actorPromptAction, error) {
	detail, err := s.bridge.GetThread(ctx, kagentID)
	if err != nil {
		return actorPromptAction{}, err
	}
	revertedMsg := ""
	if detail.Crashed {
		res, rerr := s.bridge.RevertThread(ctx, kagentID)
		if rerr != nil {
			return actorPromptAction{}, rerr
		}
		revertedMsg = res.Message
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
