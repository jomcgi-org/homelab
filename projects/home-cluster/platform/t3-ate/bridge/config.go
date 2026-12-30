// Package bridge implements the in-cluster t3-ate-bridge service that mediates
// between node-local T3 ACP clients, direct Agent Substrate (ate.dev) turns
// streaming live SSE from factory-artifacts, and the Factory v2 Temporal server.
package bridge

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

const (
	defaultTemporalNamespace = "factory"

	// intsecAtespace never gets session-mesh, T3 Code tools or the Bazel session server.
	intsecAtespace = "factory-intsec"

	// evaluatorAtespace holds no credential (OPT-1), so it never gets the Bazel session server.
	evaluatorAtespace = "factory-r-homelab-evaluator"

	// replayEvaluatorAtespace gets factory-artifacts and factory-broker only (HOME-2829-1).
	replayEvaluatorAtespace = "factory-r-homelab-replay-evaluator"

	defaultRemoteExecPort = 8080
)

// ParseT3MCPAtespaces reads a comma-separated allowlist of atespaces whose
// actors can call T3 Code tools. An empty list turns the relay off.
func ParseT3MCPAtespaces(csv string) ([]string, error) {
	var out []string
	for _, part := range strings.Split(csv, ",") {
		atespace := strings.TrimSpace(part)
		if atespace == "" {
			continue
		}
		if atespace == intsecAtespace {
			return nil, fmt.Errorf("t3-mcp-atespaces forbids %s", intsecAtespace)
		}
		if err := protocol.ValidateSessionID(atespace); err != nil {
			return nil, fmt.Errorf("t3-mcp-atespaces: invalid atespace %q", atespace)
		}
		out = append(out, atespace)
	}
	return out, nil
}

// ParseRemoteExecAtespaces reads a comma-separated allowlist of atespaces whose
// actors can call factory-bazel-remote. An empty list opens it for no actor.
func ParseRemoteExecAtespaces(csv string) ([]string, error) {
	var out []string
	for _, part := range strings.Split(csv, ",") {
		atespace := strings.TrimSpace(part)
		if atespace == "" {
			continue
		}
		if remoteExecForbidden(atespace) {
			return nil, fmt.Errorf("remote-exec-atespaces forbids %s", atespace)
		}
		out = append(out, atespace)
	}
	return out, nil
}

func remoteExecForbidden(atespace string) bool {
	return atespace == intsecAtespace || atespace == evaluatorAtespace || atespace == replayEvaluatorAtespace
}

// Config defines the bridge's config-driven authorized agent registry of
// direct-ATE / Temporal targets, optional monitor-only Substrate atespaces,
// default agent ID, and Temporal namespace.
// Endpoint addresses (factory-artifacts URL, Temporal host:port, ate endpoint)
// are always injected via flags or environment variables rather than hardcoded
// in Go source.
type Config struct {
	DefaultAgentID    string                     `json:"defaultAgentId,omitempty"`
	TemporalNamespace string                     `json:"temporalNamespace,omitempty"`
	Agents            []protocol.AgentDescriptor `json:"agents"`
	MonitorAtespaces  []string                   `json:"monitorAtespaces,omitempty"`
}

// LoadConfig reads, parses, normalizes, and validates a JSON Config file.
func LoadConfig(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("bridge: read config %q: %w", path, err)
	}
	return ParseConfig(data)
}

// ParseConfig decodes, normalizes, and validates JSON Config bytes.
func ParseConfig(data []byte) (*Config, error) {
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("bridge: parse config: %w", err)
	}
	if err := cfg.Normalize(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// Normalize fills derived defaults (ID, Atespace, PoolNamespace, Pool,
// ActorTemplate, PoolClass, TemporalNamespace, DisplayName, DefaultAgentID)
// and validates that the authorized agent registry is non-empty, well-formed,
// and unique. Each agent must name its model.
func (c *Config) Normalize() error {
	c.TemporalNamespace = strings.TrimSpace(c.TemporalNamespace)
	if c.TemporalNamespace == "" {
		c.TemporalNamespace = defaultTemporalNamespace
	}

	if len(c.Agents) == 0 {
		return fmt.Errorf("bridge: config must specify at least one authorized agent")
	}

	seen := make(map[string]struct{}, len(c.Agents))
	for i := range c.Agents {
		a := &c.Agents[i]
		a.Namespace = strings.TrimSpace(a.Namespace)
		a.Name = strings.TrimSpace(a.Name)
		a.ID = strings.TrimSpace(a.ID)
		a.Atespace = strings.TrimSpace(a.Atespace)
		a.PoolNamespace = strings.TrimSpace(a.PoolNamespace)
		a.Pool = strings.TrimSpace(a.Pool)
		a.ActorTemplate = strings.TrimSpace(a.ActorTemplate)
		a.PoolClass = strings.ToLower(strings.TrimSpace(a.PoolClass))
		a.TemporalNamespace = strings.TrimSpace(a.TemporalNamespace)
		a.TaskQueue = strings.TrimSpace(a.TaskQueue)
		a.DisplayName = strings.TrimSpace(a.DisplayName)
		a.Model = strings.TrimSpace(a.Model)

		if a.Namespace == "" && a.Name == "" && a.ID != "" {
			ns, name, err := protocol.ParseAgentID(a.ID)
			if err != nil {
				return fmt.Errorf("bridge: agent[%d]: %w", i, err)
			}
			a.Namespace = ns
			a.Name = name
		}

		canonicalID := protocol.AgentID(a.Namespace, a.Name)
		if _, _, err := protocol.ParseAgentID(canonicalID); err != nil {
			return fmt.Errorf("bridge: agent[%d]: invalid namespace/name (%q/%q): %w", i, a.Namespace, a.Name, err)
		}
		if a.ID != "" && a.ID != canonicalID {
			return fmt.Errorf("bridge: agent[%d]: id %q does not match %q", i, a.ID, canonicalID)
		}
		a.ID = canonicalID

		if _, dup := seen[a.ID]; dup {
			return fmt.Errorf("bridge: duplicate agent id %q", a.ID)
		}
		seen[a.ID] = struct{}{}

		if a.Atespace == "" {
			a.Atespace = a.Namespace
		} else if err := protocol.ValidateSessionID(a.Atespace); err != nil {
			return fmt.Errorf("bridge: agent %q: invalid atespace %q", a.ID, a.Atespace)
		}
		// factory-broker refuses each Claude call of a grant without a model.
		if a.Model == "" {
			return fmt.Errorf("bridge: agent %q: model is required", a.ID)
		}

		// The autoscaler of a pool reads the demand of this namespace only.
		if a.PoolNamespace == "" {
			a.PoolNamespace = a.Atespace
		} else if err := protocol.ValidateSessionID(a.PoolNamespace); err != nil {
			return fmt.Errorf("bridge: agent %q: invalid poolNamespace %q", a.ID, a.PoolNamespace)
		}
		if a.Pool == "" {
			a.Pool = a.Name
		}
		if a.ActorTemplate == "" {
			a.ActorTemplate = a.Name
		}
		if a.PoolClass == "" {
			a.PoolClass = protocol.PoolClassSystrap
		}
		if a.PoolClass != protocol.PoolClassSystrap && a.PoolClass != protocol.PoolClassKVM {
			return fmt.Errorf("bridge: agent %q: invalid poolClass %q (must be %q or %q)", a.ID, a.PoolClass, protocol.PoolClassSystrap, protocol.PoolClassKVM)
		}
		if a.TemporalNamespace == "" {
			a.TemporalNamespace = c.TemporalNamespace
		}
		if a.DisplayName == "" {
			a.DisplayName = a.ID
		}

		if len(a.RepoPatterns) > 0 {
			cleaned := make([]string, 0, len(a.RepoPatterns))
			for _, pat := range a.RepoPatterns {
				pat = strings.ToLower(strings.TrimSpace(pat))
				pat = strings.TrimSuffix(pat, ".git")
				if pat != "" {
					cleaned = append(cleaned, pat)
				}
			}
			a.RepoPatterns = cleaned
		}
	}

	if len(c.MonitorAtespaces) > 0 {
		seenMon := make(map[string]struct{}, len(c.MonitorAtespaces))
		cleaned := make([]string, 0, len(c.MonitorAtespaces))
		for _, ns := range c.MonitorAtespaces {
			ns = strings.TrimSpace(ns)
			if ns == "" {
				continue
			}
			if err := protocol.ValidateSessionID(ns); err != nil {
				return fmt.Errorf("bridge: invalid monitorAtespace %q: %w", ns, err)
			}
			if _, dup := seenMon[ns]; dup {
				continue
			}
			seenMon[ns] = struct{}{}
			cleaned = append(cleaned, ns)
		}
		c.MonitorAtespaces = cleaned
	}

	c.DefaultAgentID = strings.TrimSpace(c.DefaultAgentID)
	if c.DefaultAgentID == "" && len(c.Agents) > 0 {
		c.DefaultAgentID = c.Agents[0].ID
	}
	if c.DefaultAgentID != "" {
		if _, _, err := protocol.ParseAgentID(c.DefaultAgentID); err != nil {
			return fmt.Errorf("bridge: invalid defaultAgentId %q: %w", c.DefaultAgentID, err)
		}
		if _, ok := seen[c.DefaultAgentID]; !ok {
			return fmt.Errorf("bridge: defaultAgentId %q is not in authorized agent registry", c.DefaultAgentID)
		}
	}
	return nil
}

// AllowedAtespaces returns the deduplicated list of Substrate atespaces the
// bridge is permitted to monitor or control (union of authorized agent
// atespaces and MonitorAtespaces, preserving config order).
func (c *Config) AllowedAtespaces() []string {
	seen := make(map[string]struct{}, len(c.Agents)+len(c.MonitorAtespaces))
	out := make([]string, 0, len(c.Agents)+len(c.MonitorAtespaces))
	for _, a := range c.Agents {
		if a.Atespace == "" {
			continue
		}
		if _, ok := seen[a.Atespace]; !ok {
			seen[a.Atespace] = struct{}{}
			out = append(out, a.Atespace)
		}
	}
	for _, ns := range c.MonitorAtespaces {
		if ns == "" {
			continue
		}
		if _, ok := seen[ns]; !ok {
			seen[ns] = struct{}{}
			out = append(out, ns)
		}
	}
	return out
}

// AtespaceAllowed reports whether atespace is in the bridge's authorized set.
func (c *Config) AtespaceAllowed(atespace string) bool {
	for _, ns := range c.AllowedAtespaces() {
		if ns == atespace {
			return true
		}
	}
	return false
}

// LookupAgent returns the authorized AgentDescriptor matching id.
func (c *Config) LookupAgent(id string) (protocol.AgentDescriptor, bool) {
	for _, a := range c.Agents {
		if a.ID == id {
			return a, true
		}
	}
	return protocol.AgentDescriptor{}, false
}
