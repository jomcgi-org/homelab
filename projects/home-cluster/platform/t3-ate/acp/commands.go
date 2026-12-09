package acp

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

const (
	cmdAteStatus  = "ate-status"
	cmdAteEgress  = "ate-egress"
	cmdAteSuspend = "ate-suspend"
	cmdAteRevert  = "ate-revert"
	cmdAteDelete  = "ate-delete"
	cmdAteAgents  = "ate-agents"
)

func availableCommands() []AvailableCommand {
	return []AvailableCommand{
		{
			Name:        cmdAteStatus,
			Description: "Show kagent session state, Substrate actor state/node/worker/snapshots, and egress policy summary",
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
	}
}

func parseSlashCommand(text string) (name, args string, ok bool) {
	trimmed := strings.TrimSpace(text)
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
	case cmdAteStatus, cmdAteEgress, cmdAteSuspend, cmdAteRevert, cmdAteDelete, cmdAteAgents:
		argStr := strings.TrimSpace(rest[len(fields[0]):])
		return cmd, argStr, true
	default:
		return "", "", false
	}
}

func (s *Server) handleSlashCommand(ctx context.Context, acpSessionID, cmd, args string) (string, error) {
	kagentSessionID, agentID := s.sessionSnapshot(acpSessionID)

	switch cmd {
	case cmdAteStatus:
		return s.cmdStatus(ctx, kagentSessionID, agentID)
	case cmdAteEgress:
		return s.cmdEgress(ctx, kagentSessionID, agentID)
	case cmdAteSuspend:
		return s.cmdSuspend(ctx, kagentSessionID, args)
	case cmdAteRevert:
		return s.cmdRevert(ctx, kagentSessionID)
	case cmdAteDelete:
		return s.cmdDelete(ctx, acpSessionID, kagentSessionID, args)
	case cmdAteAgents:
		return s.cmdAgents(ctx, agentID)
	default:
		return fmt.Sprintf("Unknown command `/%s`.", cmd), nil
	}
}

func (s *Server) cmdStatus(ctx context.Context, kagentSessionID, agentID string) (string, error) {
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
		return b.String(), nil
	}

	detail, err := s.bridge.GetThread(ctx, kagentSessionID)
	if err != nil {
		return "", err
	}
	return formatThreadStatusMarkdown(detail), nil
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
	if d.RuntimeState != "" {
		b.WriteString(fmt.Sprintf("- **Runtime State:** `%s`\n", d.RuntimeState))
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
		b.WriteString("  - " + strings.Join(meta, " · ") + "\n")
		if a.EgressSummary != "" {
			b.WriteString(fmt.Sprintf("  - egress: %s\n", a.EgressSummary))
		}
	}
	return strings.TrimRight(b.String(), "\n")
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
