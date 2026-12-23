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

const (
	cmdAteStatus   = "ate-status"
	cmdAteEgress   = "ate-egress"
	cmdAteHistory  = "ate-history"
	cmdAteWatch    = "ate-watch"
	cmdAteSteer    = "ate-steer"
	cmdAteRestart  = "ate-restart"
	cmdAteSuspend  = "ate-suspend"
	cmdAteRevert   = "ate-revert"
	cmdAteDelete   = "ate-delete"
	cmdAteAgents   = "ate-agents"
	cmdAteFactory  = "ate-factory"
	cmdAteActors   = "ate-actors"
	cmdAteWorkflow = "ate-workflow"
	cmdSteer       = "steer"
	cmdDecide      = "decide"
)

func availableCommands() []AvailableCommand {
	return []AvailableCommand{
		{
			Name:        cmdAteStatus,
			Description: "Show kagent session state, active task, Substrate actor state/node/worker/snapshots, git context, and egress summary",
		},
		{
			Name:        cmdAteHistory,
			Description: "Show conversation transcript from kagent (optional: number of recent messages or 'all')",
			Input:       &CommandInput{Hint: "[N|all]"},
		},
		{
			Name:        cmdAteWatch,
			Description: "Attach read-only to the live running task on this session (cancelling watch does not stop the agent)",
		},
		{
			Name:        cmdAteSteer,
			Description: "Interrupt an active task (if running) and interject with additional guidance mid-session",
			Input:       &CommandInput{Hint: "<guidance message>"},
		},
		{
			Name:        cmdAteRestart,
			Description: "Recover/restart a crashed or suspended session and optionally send a new prompt",
			Input:       &CommandInput{Hint: "[prompt]"},
		},
		{
			Name:        cmdAteEgress,
			Description: "Show full Substrate EgressPolicy allowlist (protocols, hostnames, ports, credential injection)",
		},
		{
			Name:        cmdAteSuspend,
			Description: "Suspend the Substrate actor now (async or sync) to free worker compute",
			Input:       &CommandInput{Hint: "[async|sync]"},
		},
		{
			Name:        cmdAteRevert,
			Description: "Recover a crashed kagent session / Substrate actor from its last durable snapshot",
		},
		{
			Name:        cmdAteDelete,
			Description: "Delete the kagent session and Substrate actor (optional: force) so the next turn starts fresh",
			Input:       &CommandInput{Hint: "[force]"},
		},
		{
			Name:        cmdAteAgents,
			Description: "List all allowlisted kagent Agents and their atespaces",
		},
		{
			Name:        cmdAteFactory,
			Description: "View, inspect, suspend, or revert live factory and T3 Substrate actors across cluster atespaces",
			Input:       &CommandInput{Hint: "[atespace | inspect|suspend|revert <atespace>/<actor>]"},
		},
		{
			Name:        cmdAteWorkflow,
			Description: "Attach to and inspect a Factory v2 Temporal workflow execution",
			Input:       &CommandInput{Hint: "<workflowId>"},
		},
		{
			Name:        cmdSteer,
			Description: "Send an authenticated Temporal /steer UpdateWorkflow to a running Factory v2 workflow",
			Input:       &CommandInput{Hint: "<workflowId> <message>"},
		},
		{
			Name:        cmdDecide,
			Description: "Send an authenticated Temporal /decide UpdateWorkflow to a Factory v2 workflow",
			Input:       &CommandInput{Hint: "<workflowId> <decision> [reason]"},
		},
	}
}

func parseSlashCommand(text string) (name, args string, ok bool) {
	trimmed := strings.TrimSpace(stripPromptWrappers(text))
	if !strings.HasPrefix(trimmed, "/") {
		return "", "", false
	}
	rest := trimmed[1:]
	if rest == "" || rest[0] == ' ' || rest[0] == '\t' || rest[0] == '\n' || rest[0] == '\r' {
		return "", "", false
	}
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		return "", "", false
	}
	cmd := strings.ToLower(fields[0])
	switch cmd {
	case cmdAteStatus, cmdAteEgress, cmdAteHistory, cmdAteWatch, cmdAteSteer, cmdAteRestart,
		cmdAteSuspend, cmdAteRevert, cmdAteDelete, cmdAteAgents, cmdAteFactory, cmdAteActors,
		cmdAteWorkflow, cmdSteer, cmdDecide:
		argStr := strings.TrimSpace(rest[len(fields[0]):])
		return cmd, argStr, true
	default:
		return "", "", false
	}
}

func (s *Server) planSlashCommand(ctx context.Context, acpSessionID, messageID, cmd, args string) (actorPromptAction, error) {
	if atespace, actorName, isActor := s.sessionActorRef(acpSessionID); isActor {
		switch cmd {
		case cmdAteStatus:
			return s.planActorPrompt(ctx, acpSessionID, atespace, actorName, protocol.TurnRequest{
				MessageID: messageID,
				Text:      "status",
			})
		case cmdAteEgress:
			detail, err := s.bridge.GetActor(ctx, atespace, actorName)
			if err != nil {
				return actorPromptAction{}, err
			}
			return actorPromptAction{
				kind: actorActionReply,
				reply: formatEgressPolicyMarkdown(&protocol.ThreadDetail{
					ThreadSummary: protocol.ThreadSummary{
						SessionID: fallback(detail.SessionID, atespace+"/"+actorName),
						AgentID:   fallback(detail.AgentID, atespace),
					},
					EgressPolicy: detail.EgressPolicy,
				}),
			}, nil
		case cmdAteHistory:
			return s.planActorPrompt(ctx, acpSessionID, atespace, actorName, protocol.TurnRequest{
				MessageID: messageID,
				Text:      strings.TrimSpace("history " + args),
			})
		case cmdAteWatch:
			return s.planActorPrompt(ctx, acpSessionID, atespace, actorName, protocol.TurnRequest{
				MessageID: messageID,
				Text:      "watch",
			})
		case cmdAteSteer:
			guidance := strings.TrimSpace(args)
			if guidance == "" {
				return actorPromptAction{kind: actorActionReply, reply: "Usage: `/ate-steer <guidance message>`"}, nil
			}
			return s.planActorPrompt(ctx, acpSessionID, atespace, actorName, protocol.TurnRequest{
				MessageID: messageID,
				Text:      "steer " + guidance,
			})
		case cmdAteRestart:
			return s.planActorPrompt(ctx, acpSessionID, atespace, actorName, protocol.TurnRequest{
				MessageID: messageID,
				Text:      strings.TrimSpace("restart " + args),
			})
		case cmdAteSuspend:
			return s.planActorPrompt(ctx, acpSessionID, atespace, actorName, protocol.TurnRequest{
				MessageID: messageID,
				Text:      strings.TrimSpace("suspend " + args),
			})
		case cmdAteRevert:
			return s.planActorPrompt(ctx, acpSessionID, atespace, actorName, protocol.TurnRequest{
				MessageID: messageID,
				Text:      "revert",
			})
		case cmdAteDelete:
			return actorPromptAction{
				kind:  actorActionReply,
				reply: fmt.Sprintf("Cannot delete external factory actor `%s/%s` from a T3 thread. Use `/ate-suspend` or `/ate-revert` instead.", atespace, actorName),
			}, nil
		}
	}

	kagentSessionID, agentID := s.sessionSnapshot(acpSessionID)

	var (
		reply string
		err   error
	)
	switch cmd {
	case cmdAteStatus:
		reply, err = s.cmdStatus(ctx, acpSessionID, kagentSessionID, agentID)
	case cmdAteEgress:
		reply, err = s.cmdEgress(ctx, kagentSessionID, agentID)
	case cmdAteHistory:
		reply, err = s.cmdHistory(ctx, kagentSessionID, args)
	case cmdAteWatch:
		if kagentSessionID == "" {
			return actorPromptAction{kind: actorActionReply, reply: "No kagent session exists yet for this thread."}, nil
		}
		return actorPromptAction{
			kind:            actorActionWatch,
			kagentSessionID: kagentSessionID,
		}, nil
	case cmdAteSteer:
		guidance := strings.TrimSpace(args)
		if guidance == "" {
			return actorPromptAction{kind: actorActionReply, reply: "Usage: `/ate-steer <guidance message>`"}, nil
		}
		if kagentSessionID == "" {
			return actorPromptAction{kind: actorActionReply, reply: "No kagent session exists yet for this thread. Send a message first to create one."}, nil
		}
		return actorPromptAction{
			kind:            actorActionSendTurn,
			kagentSessionID: kagentSessionID,
			turnReq: protocol.TurnRequest{
				MessageID:       messageID,
				Text:            guidance,
				InterruptActive: true,
			},
		}, nil
	case cmdAteRestart:
		if kagentSessionID == "" {
			return actorPromptAction{kind: actorActionReply, reply: "No kagent session exists yet for this thread. Send a message first to create one."}, nil
		}
		return s.planRestart(ctx, kagentSessionID, messageID, args)
	case cmdAteSuspend:
		reply, err = s.cmdSuspend(ctx, kagentSessionID, args)
	case cmdAteRevert:
		reply, err = s.cmdRevert(ctx, kagentSessionID)
	case cmdAteDelete:
		reply, err = s.cmdDelete(ctx, acpSessionID, kagentSessionID, args)
	case cmdAteAgents:
		reply, err = s.cmdAgents(ctx, agentID)
	case cmdAteFactory, cmdAteActors:
		reply, err = s.cmdFactory(ctx, args)
	case cmdAteWorkflow:
		reply, err = s.cmdTemporalWorkflow(ctx, args)
	case cmdSteer:
		reply, err = s.cmdTemporalSteer(ctx, messageID, args)
	case cmdDecide:
		reply, err = s.cmdTemporalDecide(ctx, messageID, args)
	default:
		reply = fmt.Sprintf("Unknown command `/%s`.", cmd)
	}
	if err != nil {
		return actorPromptAction{}, err
	}
	return actorPromptAction{kind: actorActionReply, reply: reply}, nil
}

func (s *Server) cmdHistory(ctx context.Context, kagentSessionID, args string) (string, error) {
	if kagentSessionID == "" {
		return "No kagent session exists yet for this thread.", nil
	}
	limit := 20
	showAll := false
	trimmed := strings.TrimSpace(args)
	if trimmed != "" {
		if strings.EqualFold(trimmed, "all") {
			showAll = true
		} else {
			n, err := strconv.Atoi(trimmed)
			if err != nil || n <= 0 {
				return "Usage: `/ate-history [N|all]`", nil
			}
			if n > 200 {
				n = 200
			}
			limit = n
		}
	}

	hist, err := s.bridge.GetHistory(ctx, kagentSessionID)
	if err != nil {
		return "", err
	}
	if hist == nil || len(hist.Messages) == 0 {
		return fmt.Sprintf("### Session History (`%s`)\n\nNo messages recorded in this kagent session yet.", kagentSessionID), nil
	}

	msgs := hist.Messages
	total := len(msgs)
	start := 0
	if !showAll && len(msgs) > limit {
		start = len(msgs) - limit
		msgs = msgs[start:]
	}

	var b strings.Builder
	b.WriteString(fmt.Sprintf("### Session History (`%s`)\n\n", kagentSessionID))
	if start > 0 {
		b.WriteString(fmt.Sprintf("*Showing last %d of %d messages (run `/ate-history all` for full transcript).*\n\n", len(msgs), total))
	} else {
		b.WriteString(fmt.Sprintf("*%d message(s).*\n\n", total))
	}

	for i, m := range msgs {
		roleLabel := "Agent"
		if strings.EqualFold(m.Role, "user") {
			roleLabel = "User"
		} else if strings.TrimSpace(m.Role) != "" && !strings.EqualFold(m.Role, "agent") && !strings.EqualFold(m.Role, "assistant") {
			roleLabel = m.Role
		}
		header := fmt.Sprintf("#### %d. %s", start+i+1, roleLabel)
		if ts := strings.TrimSpace(m.Timestamp); ts != "" {
			header += fmt.Sprintf(" · `%s`", ts)
		}
		b.WriteString(header + "\n")
		text := strings.TrimSpace(m.Text)
		if text == "" {
			text = "*(empty message)*"
		} else if !showAll && len([]rune(text)) > 3000 {
			text = strings.TrimSpace(truncateRunes(text, 3000)) + "\n\n*(truncated — run `/ate-history all` for full text)*"
		}
		b.WriteString(text + "\n\n")
	}
	return strings.TrimRight(b.String(), "\n"), nil
}

func (s *Server) cmdStatus(ctx context.Context, acpSessionID, kagentSessionID, agentID string) (string, error) {
	gitCtx := s.sessionGitContext(acpSessionID)
	if kagentSessionID == "" {
		var b strings.Builder
		b.WriteString("### ate.dev Session Status\n\n")
		b.WriteString("- **State:** Not materialized yet (will be created on your first message)\n")
		b.WriteString(fmt.Sprintf("- **Selected Agent:** `%s`\n", agentID))
		if agents, err := s.bridge.Agents(ctx); err == nil {
			for _, a := range agents.Agents {
				if a.ID == agentID {
					if a.Atespace != "" {
						b.WriteString(fmt.Sprintf("- **Atespace:** `%s`\n", a.Atespace))
					}
					if a.EgressSummary != "" {
						b.WriteString(fmt.Sprintf("- **Egress Summary:** %s\n", a.EgressSummary))
					}
					break
				}
			}
		}
		if gitSection := formatGitContextSection(gitCtx); gitSection != "" {
			b.WriteString("\n")
			b.WriteString(gitSection)
		}
		return strings.TrimRight(b.String(), "\n"), nil
	}

	detail, err := s.bridge.GetThread(ctx, kagentSessionID)
	if err != nil {
		return "", err
	}
	out := formatThreadStatusMarkdown(detail)
	if gitSection := formatGitContextSection(gitCtx); gitSection != "" {
		out += "\n\n" + strings.TrimRight(gitSection, "\n")
	}
	return out, nil
}

func (s *Server) cmdEgress(ctx context.Context, kagentSessionID, agentID string) (string, error) {
	if kagentSessionID == "" {
		var b strings.Builder
		b.WriteString("### Substrate EgressPolicy\n\n")
		b.WriteString(fmt.Sprintf("Session for `%s` has not been materialized yet.\n", agentID))
		if agents, err := s.bridge.Agents(ctx); err == nil {
			for _, a := range agents.Agents {
				if a.ID == agentID && a.EgressSummary != "" {
					b.WriteString(fmt.Sprintf("\n**Agent egress summary:** %s\n", a.EgressSummary))
					break
				}
			}
		}
		b.WriteString("\nSend a message first, then run `/ate-egress` to inspect the live Substrate `EgressPolicy`.")
		return b.String(), nil
	}

	detail, err := s.bridge.GetThread(ctx, kagentSessionID)
	if err != nil {
		return "", err
	}
	return formatEgressPolicyMarkdown(detail), nil
}

func (s *Server) cmdSuspend(ctx context.Context, kagentSessionID, args string) (string, error) {
	mode := protocol.SuspendAsync
	if args != "" {
		switch strings.ToLower(strings.TrimSpace(args)) {
		case protocol.SuspendAsync:
			mode = protocol.SuspendAsync
		case protocol.SuspendSync:
			mode = protocol.SuspendSync
		default:
			return "Usage: `/ate-suspend [async|sync]`", nil
		}
	}

	if kagentSessionID == "" {
		return "No active kagent session or Substrate actor exists yet for this thread.", nil
	}

	resp, err := s.bridge.SuspendThread(ctx, kagentSessionID, mode)
	if err != nil {
		return "", err
	}
	return formatActionMarkdown("Substrate Actor Suspended", mode, resp), nil
}

func (s *Server) cmdRevert(ctx context.Context, kagentSessionID string) (string, error) {
	if kagentSessionID == "" {
		return "No active kagent session or Substrate actor exists yet for this thread.", nil
	}

	resp, err := s.bridge.RevertThread(ctx, kagentSessionID)
	if err != nil {
		return "", err
	}
	return formatActionMarkdown("Substrate Actor Reverted", "", resp), nil
}

func (s *Server) cmdDelete(ctx context.Context, acpSessionID, kagentSessionID, args string) (string, error) {
	force := false
	if args != "" {
		arg := strings.ToLower(strings.TrimSpace(args))
		switch arg {
		case "force", "--force":
			force = true
		default:
			return "Usage: `/ate-delete [force]`", nil
		}
	}

	if kagentSessionID == "" {
		return "No materialized kagent session exists for this thread; the next turn will already start fresh.", nil
	}

	resp, err := s.bridge.DeleteThread(ctx, kagentSessionID, force)
	if bridgeStatus(err) == http.StatusNotFound {
		resp, err = &protocol.ActionResponse{SessionID: kagentSessionID, Message: "the bridge did not have this session any more"}, nil
	}
	if err != nil {
		return "", err
	}

	// Unbind so the next turn creates a brand new kagent session and Substrate actor.
	s.unbindSession(acpSessionID)

	var b strings.Builder
	b.WriteString("### Session Deleted\n\n")
	b.WriteString(fmt.Sprintf("- **Deleted Session:** `%s`\n", resp.SessionID))
	if force {
		b.WriteString("- **Mode:** force\n")
	}
	if resp.Message != "" {
		b.WriteString(fmt.Sprintf("- **Detail:** %s\n", resp.Message))
	}
	b.WriteString("\nYour next message will start a fresh kagent session and Substrate actor (you may also switch agents before sending).")
	return b.String(), nil
}

func (s *Server) cmdAgents(ctx context.Context, currentAgentID string) (string, error) {
	resp, err := s.bridge.Agents(ctx)
	if err != nil {
		return "", err
	}
	return formatAgentsMarkdown(resp, currentAgentID), nil
}

func formatThreadStatusMarkdown(d *protocol.ThreadDetail) string {
	var b strings.Builder
	b.WriteString("### ate.dev Session Status\n\n")
	b.WriteString(fmt.Sprintf("- **Session:** `%s`\n", d.SessionID))
	b.WriteString(fmt.Sprintf("- **Agent:** `%s`\n", d.AgentID))
	if d.Owner != "" {
		if d.Delegated {
			b.WriteString(fmt.Sprintf("- **Owner:** `%s` *(delegated)*\n", d.Owner))
		} else {
			b.WriteString(fmt.Sprintf("- **Owner:** `%s`\n", d.Owner))
		}
	}
	if d.RuntimeState != "" {
		b.WriteString(fmt.Sprintf("- **Runtime State:** `%s`\n", d.RuntimeState))
	}
	if d.ActiveTaskID != "" {
		b.WriteString(fmt.Sprintf("- **Active Task:** `%s` (`%s`)\n", d.ActiveTaskID, fallback(d.ActiveTaskState, "WORKING")))
	}
	if d.PreparedRevision != "" {
		b.WriteString(fmt.Sprintf("- **Prepared Revision:** `%s`\n", d.PreparedRevision))
	}
	if d.Crashed {
		b.WriteString("- **Crashed:** **yes** (run `/ate-revert` to recover from snapshot)\n")
	}
	if d.FailureReason != "" || d.FailureMsg != "" {
		reason := strings.TrimSpace(strings.Join(nonEmpty(d.FailureReason, d.FailureMsg), ": "))
		b.WriteString(fmt.Sprintf("- **Failure:** %s\n", reason))
	}

	b.WriteString("\n#### Substrate Actor\n")
	if d.Actor == nil {
		b.WriteString(fmt.Sprintf("- **Actor:** `%s` *(details unavailable)*\n", d.ActorName))
	} else if !d.Actor.Available {
		b.WriteString(fmt.Sprintf("- **Actor:** `%s`\n", fallback(d.Actor.Name, d.ActorName)))
		if d.Actor.Atespace != "" {
			b.WriteString(fmt.Sprintf("- **Atespace:** `%s`\n", d.Actor.Atespace))
		}
		if d.Actor.Error != "" {
			b.WriteString(fmt.Sprintf("- **Status:** unavailable (%s)\n", d.Actor.Error))
		} else {
			b.WriteString("- **Status:** unavailable\n")
		}
	} else {
		b.WriteString(fmt.Sprintf("- **Actor:** `%s`\n", fallback(d.Actor.Name, d.ActorName)))
		if d.Actor.Atespace != "" {
			b.WriteString(fmt.Sprintf("- **Atespace:** `%s`\n", d.Actor.Atespace))
		}
		if d.Actor.State != "" {
			b.WriteString(fmt.Sprintf("- **State:** `%s`\n", d.Actor.State))
		}
		if d.Actor.AssignedNode != "" {
			b.WriteString(fmt.Sprintf("- **Node:** `%s`\n", d.Actor.AssignedNode))
		}
		if d.Actor.WorkerPool != "" || d.Actor.WorkerPod != "" {
			worker := strings.Join(nonEmpty(d.Actor.WorkerPool, d.Actor.WorkerPod), " / ")
			b.WriteString(fmt.Sprintf("- **Worker:** `%s`\n", worker))
		}
		b.WriteString(fmt.Sprintf("- **Snapshots:** %d\n", d.Actor.SnapshotCount))
		if d.Actor.CrashMessage != "" {
			b.WriteString(fmt.Sprintf("- **Crash Message:** %s\n", d.Actor.CrashMessage))
		}
	}

	b.WriteString("\n#### Egress Policy\n")
	if d.EgressPolicy == nil {
		b.WriteString("- No egress policy metadata returned.\n")
	} else if !d.EgressPolicy.Available {
		if d.EgressPolicy.Name != "" {
			b.WriteString(fmt.Sprintf("- **Policy:** `%s`\n", d.EgressPolicy.Name))
		}
		if d.EgressPolicy.Error != "" {
			b.WriteString(fmt.Sprintf("- **Status:** unavailable (%s)\n", d.EgressPolicy.Error))
		} else {
			b.WriteString("- **Status:** unavailable\n")
		}
	} else {
		b.WriteString(fmt.Sprintf("- **Policy:** `%s` (%d rules)\n", fallback(d.EgressPolicy.Name, "default"), len(d.EgressPolicy.Rules)))
		if len(d.EgressPolicy.Rules) > 0 {
			var hosts []string
			for _, r := range d.EgressPolicy.Rules {
				hosts = append(hosts, r.Hostnames...)
			}
			if len(hosts) > 0 {
				if len(hosts) > 6 {
					b.WriteString(fmt.Sprintf("- **Allowed Hosts:** `%s` (+%d more — run `/ate-egress`)\n", strings.Join(hosts[:6], "`, `"), len(hosts)-6))
				} else {
					b.WriteString(fmt.Sprintf("- **Allowed Hosts:** `%s`\n", strings.Join(hosts, "`, `")))
				}
			}
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

func formatEgressPolicyMarkdown(d *protocol.ThreadDetail) string {
	var b strings.Builder
	b.WriteString("### Substrate EgressPolicy\n\n")
	b.WriteString(fmt.Sprintf("- **Session:** `%s`\n", d.SessionID))
	b.WriteString(fmt.Sprintf("- **Agent:** `%s`\n", d.AgentID))

	ep := d.EgressPolicy
	if ep == nil {
		b.WriteString("\nNo `EgressPolicy` details returned for this session.")
		return b.String()
	}
	if ep.Name != "" {
		b.WriteString(fmt.Sprintf("- **Policy:** `%s`\n", ep.Name))
	}
	if !ep.Available {
		if ep.Error != "" {
			b.WriteString(fmt.Sprintf("\nEgressPolicy unavailable: %s", ep.Error))
		} else {
			b.WriteString("\nEgressPolicy is currently unavailable.")
		}
		return b.String()
	}
	if len(ep.Rules) == 0 {
		b.WriteString("\nNo egress allow rules configured (default-deny).")
		return b.String()
	}

	b.WriteString("\n#### Allowlist Rules\n")
	for i, r := range ep.Rules {
		proto := strings.ToUpper(fallback(r.Protocol, "tcp"))
		hosts := strings.Join(r.Hostnames, ", ")
		if hosts == "" {
			hosts = "*"
		}
		ports := formatPorts(r.Ports, r.AllPorts)
		effects := "none"
		if r.HasEffects {
			effects = "credential injection"
		}
		b.WriteString(fmt.Sprintf("%d. **%s** `%s` — ports: `%s` — effects: %s\n", i+1, proto, hosts, ports, effects))
	}
	return strings.TrimRight(b.String(), "\n")
}

func formatActionMarkdown(title, mode string, resp *protocol.ActionResponse) string {
	var b strings.Builder
	b.WriteString(fmt.Sprintf("### %s\n\n", title))
	if resp.SessionID != "" {
		b.WriteString(fmt.Sprintf("- **Session:** `%s`\n", resp.SessionID))
	}
	if mode != "" {
		b.WriteString(fmt.Sprintf("- **Mode:** `%s`\n", mode))
	}
	if resp.Actor != nil {
		if resp.Actor.Name != "" {
			b.WriteString(fmt.Sprintf("- **Actor:** `%s`\n", resp.Actor.Name))
		}
		if resp.Actor.State != "" {
			b.WriteString(fmt.Sprintf("- **Actor State:** `%s`\n", resp.Actor.State))
		}
		if resp.Actor.SnapshotCount > 0 {
			b.WriteString(fmt.Sprintf("- **Snapshots:** %d\n", resp.Actor.SnapshotCount))
		}
	}
	if resp.Message != "" {
		b.WriteString(fmt.Sprintf("- **Detail:** %s\n", resp.Message))
	}
	return strings.TrimRight(b.String(), "\n")
}

func formatAgentsMarkdown(resp *protocol.AgentsResponse, currentAgentID string) string {
	var b strings.Builder
	b.WriteString("### Allowlisted kagent Agents\n\n")
	if len(resp.Agents) == 0 {
		b.WriteString("No kagent agents are currently allowlisted.")
		return b.String()
	}

	for _, a := range resp.Agents {
		var badges []string
		if a.ID == currentAgentID {
			badges = append(badges, "current")
		}
		if a.ID == resp.DefaultAgentID {
			badges = append(badges, "default")
		}
		badgeStr := ""
		if len(badges) > 0 {
			badgeStr = " *(" + strings.Join(badges, ", ") + ")*"
		}
		name := fallback(a.DisplayName, a.ID)
		b.WriteString(fmt.Sprintf("- **%s** (`%s`)%s\n", name, a.ID, badgeStr))
		if a.Description != "" {
			b.WriteString(fmt.Sprintf("  - %s\n", a.Description))
		}
		meta := []string{fmt.Sprintf("atespace: `%s`", fallback(a.Atespace, a.Namespace))}
		if a.Harness != "" {
			meta = append(meta, fmt.Sprintf("harness: `%s`", a.Harness))
		}
		if a.Model != "" {
			meta = append(meta, fmt.Sprintf("model: `%s`", a.Model))
		}
		b.WriteString("  - " + strings.Join(meta, " · ") + "\n")
		if a.EgressSummary != "" {
			b.WriteString(fmt.Sprintf("  - egress: %s\n", a.EgressSummary))
		}
		if len(a.RepoPatterns) > 0 {
			b.WriteString(fmt.Sprintf("  - auto-match repos: `%s`\n", strings.Join(a.RepoPatterns, "`, `")))
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

const factoryUsage = "Usage:\n" +
	"- `/ate-factory` — list all live Substrate actors across allowlisted & monitored atespaces\n" +
	"- `/ate-factory <atespace>` — filter actors by atespace\n" +
	"- `/ate-factory inspect <atespace>/<actor>` — inspect one actor's full status and egress policy\n" +
	"- `/ate-factory suspend <atespace>/<actor> [async|sync]` — suspend a running actor\n" +
	"- `/ate-factory revert <atespace>/<actor>` — recover a crashed actor from its last snapshot"

func (s *Server) cmdFactory(ctx context.Context, args string) (string, error) {
	fields := strings.Fields(args)
	if len(fields) == 0 {
		resp, err := s.bridge.ListActors(ctx, "")
		if err != nil {
			return "", err
		}
		return formatActorsMarkdown(resp, ""), nil
	}

	sub := strings.ToLower(fields[0])
	switch sub {
	case "help", "-h", "--help":
		return factoryUsage, nil
	case "inspect", "show", "status", "get":
		atespace, actor, rest, ok := parseActorRefArgs(fields[1:])
		if !ok || len(rest) > 0 {
			return "Usage: `/ate-factory inspect <atespace>/<actor>`", nil
		}
		detail, err := s.bridge.GetActor(ctx, atespace, actor)
		if err != nil {
			return "", err
		}
		return formatActorDetailMarkdown(detail), nil
	case "suspend":
		atespace, actor, rest, ok := parseActorRefArgs(fields[1:])
		if !ok || len(rest) > 1 {
			return "Usage: `/ate-factory suspend <atespace>/<actor> [async|sync]`", nil
		}
		mode := protocol.SuspendAsync
		if len(rest) == 1 {
			switch strings.ToLower(rest[0]) {
			case protocol.SuspendAsync:
				mode = protocol.SuspendAsync
			case protocol.SuspendSync:
				mode = protocol.SuspendSync
			default:
				return "Usage: `/ate-factory suspend <atespace>/<actor> [async|sync]`", nil
			}
		}
		resp, err := s.bridge.SuspendActor(ctx, atespace, actor, mode)
		if err != nil {
			return "", err
		}
		return formatActionMarkdown(fmt.Sprintf("Substrate Actor Suspended (`%s/%s`)", atespace, actor), mode, resp), nil
	case "revert":
		atespace, actor, rest, ok := parseActorRefArgs(fields[1:])
		if !ok || len(rest) > 0 {
			return "Usage: `/ate-factory revert <atespace>/<actor>`", nil
		}
		resp, err := s.bridge.RevertActor(ctx, atespace, actor)
		if err != nil {
			return "", err
		}
		return formatActionMarkdown(fmt.Sprintf("Substrate Actor Reverted (`%s/%s`)", atespace, actor), "", resp), nil
	default:
		// Shorthand: `/ate-factory <atespace>/<actor>` inspects that actor directly;
		// `/ate-factory <atespace>` lists actors in that atespace.
		if len(fields) == 1 {
			if atespace, actor, ok := splitActorRef(fields[0]); ok {
				detail, err := s.bridge.GetActor(ctx, atespace, actor)
				if err != nil {
					return "", err
				}
				return formatActorDetailMarkdown(detail), nil
			}
			resp, err := s.bridge.ListActors(ctx, fields[0])
			if err != nil {
				return "", err
			}
			return formatActorsMarkdown(resp, fields[0]), nil
		}
		return factoryUsage, nil
	}
}

func parseActorRefArgs(args []string) (atespace, actor string, rest []string, ok bool) {
	if len(args) == 0 {
		return "", "", nil, false
	}
	if a, n, splitOK := splitActorRef(args[0]); splitOK {
		return a, n, args[1:], true
	}
	if len(args) >= 2 && strings.TrimSpace(args[0]) != "" && strings.TrimSpace(args[1]) != "" {
		return strings.TrimSpace(args[0]), strings.TrimSpace(args[1]), args[2:], true
	}
	return "", "", nil, false
}

func splitActorRef(ref string) (atespace, actor string, ok bool) {
	parts := strings.Split(strings.TrimSpace(ref), "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", false
	}
	return parts[0], parts[1], true
}

func formatActorsMarkdown(resp *protocol.ActorsResponse, filter string) string {
	var b strings.Builder
	if filter != "" {
		b.WriteString(fmt.Sprintf("### Substrate Actors (`%s`)\n\n", filter))
	} else {
		b.WriteString("### Cluster & Factory Substrate Actors\n\n")
	}

	var running, crashed, suspended, other int
	for _, a := range resp.Actors {
		switch strings.ToUpper(strings.TrimSpace(a.State)) {
		case "RUNNING":
			running++
		case "CRASHED":
			crashed++
		case "SUSPENDED":
			suspended++
		default:
			other++
		}
	}

	b.WriteString(fmt.Sprintf("**Total:** %d · **Running:** %d · **Crashed:** %d · **Suspended:** %d", len(resp.Actors), running, crashed, suspended))
	if other > 0 {
		b.WriteString(fmt.Sprintf(" · **Other:** %d", other))
	}
	b.WriteString("\n")

	if len(resp.Actors) == 0 {
		b.WriteString("\nNo live Substrate actors found.")
	} else {
		b.WriteString("\n| Atespace | Actor | State | Owner | Placement | Snapshots |\n")
		b.WriteString("| --- | --- | --- | --- | --- | ---: |\n")
		for _, a := range resp.Actors {
			owner := "factory/external"
			if a.OwnedByBridge {
				if a.AgentID != "" {
					owner = fmt.Sprintf("t3-ate (`%s`)", a.AgentID)
				} else {
					owner = "t3-ate"
				}
			} else if a.Owner != "" {
				if a.Interactive {
					owner = fmt.Sprintf("`%s` *(interactive)*", a.Owner)
				} else {
					owner = fmt.Sprintf("`%s`", a.Owner)
				}
			} else if a.AgentID != "" {
				owner = fmt.Sprintf("factory (`%s`)", a.AgentID)
			}
			placement := strings.Join(nonEmpty(a.AssignedNode, a.WorkerPool), " / ")
			if placement == "" {
				placement = "—"
			}
			state := fallback(a.State, "UNKNOWN")
			if strings.EqualFold(state, "CRASHED") {
				state = "**CRASHED**"
			}
			actorCol := fmt.Sprintf("`%s`", a.Name)
			if label := formatActorSessionLabel(a.SessionName); label != "" {
				actorCol = fmt.Sprintf("`%s` · %s", a.Name, strings.ReplaceAll(label, "|", "\\|"))
			}
			b.WriteString(fmt.Sprintf("| `%s` | %s | %s | %s | `%s` | %d |\n",
				a.Atespace, actorCol, state, owner, placement, a.SnapshotCount))
		}

		// Surface crash messages explicitly underneath the table so operators spot failures immediately.
		var crashLines []string
		for _, a := range resp.Actors {
			if a.CrashMessage != "" {
				crashLines = append(crashLines, fmt.Sprintf("- `%s/%s`: %s", a.Atespace, a.Name, a.CrashMessage))
			}
		}
		if len(crashLines) > 0 {
			b.WriteString("\n#### Crashed Actor Details\n")
			b.WriteString(strings.Join(crashLines, "\n") + "\n")
		}
	}

	if len(resp.AtespaceErrors) > 0 {
		keys := make([]string, 0, len(resp.AtespaceErrors))
		for k := range resp.AtespaceErrors {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		b.WriteString("\n#### Warnings\n")
		for _, k := range keys {
			b.WriteString(fmt.Sprintf("- `%s`: %s\n", k, resp.AtespaceErrors[k]))
		}
	}

	b.WriteString("\n*Tip: `/ate-factory inspect <atespace>/<actor>` · `/ate-factory suspend <atespace>/<actor>` · `/ate-factory revert <atespace>/<actor>`*")
	return strings.TrimRight(b.String(), "\n")
}

func formatActorDetailMarkdown(d *protocol.ActorDetailResponse) string {
	var b strings.Builder
	b.WriteString(fmt.Sprintf("### Substrate Actor `%s/%s`\n\n", d.Atespace, d.Name))
	if label := formatActorSessionLabel(d.SessionName); label != "" {
		b.WriteString(fmt.Sprintf("- **Session Name:** %s\n", label))
	}
	switch {
	case d.OwnedByBridge:
		b.WriteString("- **Owner:** `t3-ate` (this bridge)\n")
	case d.Owner != "":
		if d.Interactive {
			b.WriteString(fmt.Sprintf("- **Owner:** `%s` *(delegated · interactive)*\n", d.Owner))
		} else {
			b.WriteString(fmt.Sprintf("- **Owner:** `%s`\n", d.Owner))
		}
	default:
		b.WriteString("- **Owner:** `factory/external`\n")
	}
	if d.AgentID != "" {
		b.WriteString(fmt.Sprintf("- **Agent:** `%s`\n", d.AgentID))
	}
	if d.SessionID != "" {
		b.WriteString(fmt.Sprintf("- **Session:** `%s`\n", d.SessionID))
	}
	if d.State != "" {
		b.WriteString(fmt.Sprintf("- **State:** `%s`\n", d.State))
	}
	if d.AssignedNode != "" {
		b.WriteString(fmt.Sprintf("- **Node:** `%s`\n", d.AssignedNode))
	}
	if d.WorkerPool != "" || d.WorkerPod != "" {
		worker := strings.Join(nonEmpty(d.WorkerPool, d.WorkerPod), " / ")
		b.WriteString(fmt.Sprintf("- **Worker:** `%s`\n", worker))
	}
	b.WriteString(fmt.Sprintf("- **Snapshots:** %d\n", d.SnapshotCount))
	if d.CrashMessage != "" {
		b.WriteString(fmt.Sprintf("- **Crash Message:** %s\n", d.CrashMessage))
	}
	if d.Error != "" {
		b.WriteString(fmt.Sprintf("- **Actor Error:** %s\n", d.Error))
	}

	if d.EgressPolicy != nil {
		b.WriteString("\n#### Egress Policy\n")
		if !d.EgressPolicy.Available {
			b.WriteString(fmt.Sprintf("- **Policy:** `%s` (unavailable", fallback(d.EgressPolicy.Name, "default")))
			if d.EgressPolicy.Error != "" {
				b.WriteString(": " + d.EgressPolicy.Error)
			}
			b.WriteString(")\n")
		} else {
			b.WriteString(fmt.Sprintf("- **Policy:** `%s` (%d rules)\n", fallback(d.EgressPolicy.Name, "default"), len(d.EgressPolicy.Rules)))
			for i, r := range d.EgressPolicy.Rules {
				proto := strings.ToUpper(fallback(r.Protocol, "tcp"))
				hosts := strings.Join(r.Hostnames, ", ")
				if hosts == "" {
					hosts = "*"
				}
				ports := formatPorts(r.Ports, r.AllPorts)
				effects := "none"
				if r.HasEffects {
					effects = "credential injection"
				}
				b.WriteString(fmt.Sprintf("%d. **%s** `%s` — ports: `%s` — effects: %s\n", i+1, proto, hosts, ports, effects))
			}
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

func formatGitContextSection(gc *GitContext) string {
	if gc == nil || (gc.RemoteURL == "" && gc.Branch == "" && gc.CommitSHA == "") {
		return ""
	}
	var b strings.Builder
	b.WriteString("#### Local Workspace Git Context\n")
	if gc.RemoteURL != "" {
		b.WriteString(fmt.Sprintf("- **Remote:** `%s`\n", gc.RemoteURL))
	}
	if gc.Branch != "" {
		b.WriteString(fmt.Sprintf("- **Branch:** `%s`\n", gc.Branch))
	} else if gc.CommitSHA != "" {
		b.WriteString("- **Branch:** *(detached HEAD)*\n")
	}
	if gc.CommitSHA != "" {
		b.WriteString(fmt.Sprintf("- **HEAD:** `%s`\n", gc.CommitSHA))
	}
	if gc.Dirty {
		b.WriteString("- **Working Tree:** dirty *(local uncommitted changes are not synced to the remote sandbox)*\n")
	} else {
		b.WriteString("- **Working Tree:** clean\n")
	}
	return b.String()
}

func formatPorts(ports []int32, allPorts bool) string {
	if allPorts {
		return "all"
	}
	if len(ports) == 0 {
		return "default"
	}
	out := make([]string, len(ports))
	for i, p := range ports {
		out[i] = strconv.FormatInt(int64(p), 10)
	}
	return strings.Join(out, ", ")
}

func fallback(val, def string) string {
	if strings.TrimSpace(val) != "" {
		return val
	}
	return def
}

func nonEmpty(vals ...string) []string {
	var out []string
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			out = append(out, v)
		}
	}
	return out
}

func (s *Server) cmdTemporalWorkflow(ctx context.Context, args string) (string, error) {
	wfID := strings.TrimSpace(args)
	if wfID == "" {
		return "Usage: `/ate-workflow <workflowId>`", nil
	}
	tc, ok := s.bridge.(TemporalBridgeClient)
	if !ok {
		return "Temporal workflow attach is not enabled on this bridge client.", nil
	}
	status, err := tc.DescribeWorkflow(ctx, wfID)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString("### Temporal Workflow Status\n\n")
	b.WriteString(fmt.Sprintf("- **Workflow:** `%s`\n", status.WorkflowID))
	b.WriteString(fmt.Sprintf("- **Namespace:** `%s`\n", status.Namespace))
	if status.WorkflowType != "" {
		b.WriteString(fmt.Sprintf("- **Type:** `%s`\n", status.WorkflowType))
	}
	b.WriteString(fmt.Sprintf("- **Status:** `%s`\n", status.Status))
	if status.TaskQueue != "" {
		b.WriteString(fmt.Sprintf("- **Task Queue:** `%s`\n", status.TaskQueue))
	}
	if status.ActiveTurnID != "" {
		b.WriteString(fmt.Sprintf("- **Active Turn:** `%s`\n", status.ActiveTurnID))
	}
	return strings.TrimRight(b.String(), "\n"), nil
}

func (s *Server) cmdTemporalSteer(ctx context.Context, messageID, args string) (string, error) {
	fields := strings.Fields(args)
	if len(fields) < 2 {
		return "Usage: `/steer <workflowId> <message>`", nil
	}
	tc, ok := s.bridge.(TemporalBridgeClient)
	if !ok {
		return "Temporal /steer is not enabled on this bridge client.", nil
	}
	wfID := fields[0]
	msg := strings.TrimSpace(args[len(wfID):])
	resp, err := tc.SteerWorkflow(ctx, protocol.WorkflowSteerRequest{
		WorkflowID:     wfID,
		Operator:       "joe",
		IdempotencyKey: fallback(messageID, "steer-"+wfID),
		Action:         "steer",
		Message:        msg,
	})
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("### Temporal `/steer` Accepted\n\n- **Workflow:** `%s`\n- **Accepted:** `%v`\n- **Idempotency Key:** `%s`", resp.WorkflowID, resp.Accepted, resp.IdempotencyKey), nil
}

func (s *Server) cmdTemporalDecide(ctx context.Context, messageID, args string) (string, error) {
	fields := strings.Fields(args)
	if len(fields) < 2 {
		return "Usage: `/decide <workflowId> <decision> [reason]`", nil
	}
	tc, ok := s.bridge.(TemporalBridgeClient)
	if !ok {
		return "Temporal /decide is not enabled on this bridge client.", nil
	}
	wfID := fields[0]
	decision := fields[1]
	reason := strings.TrimSpace(strings.Join(fields[2:], " "))
	resp, err := tc.DecideWorkflow(ctx, protocol.WorkflowDecideRequest{
		WorkflowID:     wfID,
		Operator:       "joe",
		IdempotencyKey: fallback(messageID, "decide-"+wfID),
		Decision:       decision,
		Reason:         reason,
	})
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("### Temporal `/decide` Accepted\n\n- **Workflow:** `%s`\n- **Decision:** `%s`\n- **Accepted:** `%v`\n- **Idempotency Key:** `%s`", resp.WorkflowID, decision, resp.Accepted, resp.IdempotencyKey), nil
}
