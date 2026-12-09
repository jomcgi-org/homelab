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
// for a Substrate actor.
func FormatActorSessionTitle(a protocol.ActorSummary) string {
	state := strings.ToUpper(strings.TrimSpace(a.State))
	if state == "" {
		state = "UNKNOWN"
	}
	icon := actorStateIcon(state)
	shortName := shortenActorName(a.Name)
	return fmt.Sprintf("%s %s · %s (%s)", icon, a.Atespace, shortName, state)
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
// ("<icon> <atespace> · <shortName> (<STATE>)"). Returns ok=false if the user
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
	b.WriteString("**Factory actor controls** (type directly in this thread or use `/ate-*`):\n")
	b.WriteString("- `status` — refresh live actor state, node placement, snapshots, and egress policy\n")
	b.WriteString("- `suspend` or `suspend sync` — suspend the actor to free worker compute\n")
	b.WriteString("- `revert` — recover a crashed actor from its last durable snapshot\n")
	b.WriteString("- `/ate-factory` — view all cluster and factory Substrate actors")
	return b.String()
}

func (s *Server) handleActorPrompt(ctx context.Context, atespace, actorName, promptText string) (string, error) {
	fields := strings.Fields(strings.TrimSpace(stripPromptWrappers(promptText)))
	if len(fields) == 0 {
		detail, err := s.bridge.GetActor(ctx, atespace, actorName)
		if err != nil {
			return "", err
		}
		return formatActorSessionOverview(detail), nil
	}

	verb := strings.ToLower(fields[0])
	switch verb {
	case "status", "refresh", "inspect", "info":
		detail, err := s.bridge.GetActor(ctx, atespace, actorName)
		if err != nil {
			return "", err
		}
		return formatActorSessionOverview(detail), nil

	case "suspend":
		mode := "async"
		if len(fields) > 1 {
			switch strings.ToLower(fields[1]) {
			case "sync":
				mode = "sync"
			case "async":
				mode = "async"
			default:
				return "Usage: `suspend [async|sync]`", nil
			}
		}
		res, err := s.bridge.SuspendActor(ctx, atespace, actorName, mode)
		if err != nil {
			return "", err
		}
		return formatActionMarkdown(fmt.Sprintf("Suspend `%s/%s`", atespace, actorName), mode, res), nil

	case "revert", "recover":
		res, err := s.bridge.RevertActor(ctx, atespace, actorName)
		if err != nil {
			return "", err
		}
		return formatActionMarkdown(fmt.Sprintf("Revert `%s/%s`", atespace, actorName), "", res), nil

	case "help", "?":
		return fmt.Sprintf(
			"This thread monitors Substrate actor `%s/%s`.\n\n"+
				"Available commands:\n"+
				"- `status` (or `/ate-status`) — refresh actor status, node/worker placement, crash message, and egress\n"+
				"- `suspend [async|sync]` (or `/ate-suspend`) — suspend the actor\n"+
				"- `revert` (or `/ate-revert`) — recover a crashed actor from its last snapshot\n"+
				"- `/ate-egress` — show this actor's Substrate EgressPolicy\n"+
				"- `/ate-factory` — list all cluster and factory Substrate actors",
			atespace, actorName,
		), nil

	default:
		return fmt.Sprintf(
			"This thread is attached to factory Substrate actor `%s/%s` in monitor/control mode (kagent chat turns are owned by the factory caller identity).\n\n"+
				"Use `status`, `suspend [async|sync]`, `revert`, `/ate-egress`, or `/ate-factory`.",
			atespace, actorName,
		), nil
	}
}
