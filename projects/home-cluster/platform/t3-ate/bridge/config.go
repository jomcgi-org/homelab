// Package bridge implements the in-cluster t3-ate-bridge service that mediates
// between node-local T3 ACP clients, kagent A2A/SessionService, and the Agent
// Substrate (ate) actor control plane.
package bridge

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

// DelegatedIdentity identifies an explicitly allowlisted factory caller
// ServiceAccount whose kagent sessions t3-ate-bridge can inspect, watch,
// revert, and steer via scoped Kubernetes TokenRequest tokens.
type DelegatedIdentity struct {
	Namespace      string   `json:"namespace"`
	ServiceAccount string   `json:"serviceAccount"`
	AgentIDs       []string `json:"agentIds,omitempty"`
}

// Key returns the canonical "<namespace>/<serviceAccount>" identity key.
func (d DelegatedIdentity) Key() string {
	return d.Namespace + "/" + d.ServiceAccount
}

// WildcardAgentID matches every currently allowlisted or dynamically discovered
// kagent Agent when used inside DelegatedIdentity.AgentIDs.
const WildcardAgentID = "*"

// Config defines the bridge's allowlisted kagent Agents (or metadata overrides
// when DiscoverAllAgents is true), optional monitor-only Substrate atespaces,
// optional delegated factory caller identities, and default agent.
// Endpoint addresses (kagent URL/gRPC, ate endpoint) are always injected via
// flags or environment variables rather than hardcoded in Go source.
type Config struct {
	DefaultAgentID      string                     `json:"defaultAgentId,omitempty"`
	DiscoverAllAgents   bool                       `json:"discoverAllAgents,omitempty"`
	ExcludeNamespaces   []string                   `json:"excludeNamespaces,omitempty"`
	ExcludeAgents       []string                   `json:"excludeAgents,omitempty"`
	Agents              []protocol.AgentDescriptor `json:"agents,omitempty"`
	MonitorAtespaces    []string                   `json:"monitorAtespaces,omitempty"`
	DelegatedIdentities []DelegatedIdentity        `json:"delegatedIdentities,omitempty"`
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

// Normalize fills derived defaults (ID, Atespace, DisplayName, DefaultAgentID)
// and validates that configured agents, exclusions, and delegated identities
// are well-formed and duplicate-free.
func (c *Config) Normalize() error {
	if !c.DiscoverAllAgents && len(c.Agents) == 0 {
		return fmt.Errorf("bridge: config must specify at least one allowlisted agent")
	}

	seen := make(map[string]struct{}, len(c.Agents))
	for i := range c.Agents {
		a := &c.Agents[i]
		a.Namespace = strings.TrimSpace(a.Namespace)
		a.Name = strings.TrimSpace(a.Name)
		a.ID = strings.TrimSpace(a.ID)
		a.Atespace = strings.TrimSpace(a.Atespace)
		a.DisplayName = strings.TrimSpace(a.DisplayName)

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

	if len(c.ExcludeNamespaces) > 0 {
		seenExNS := make(map[string]struct{}, len(c.ExcludeNamespaces))
		cleaned := make([]string, 0, len(c.ExcludeNamespaces))
		for _, ns := range c.ExcludeNamespaces {
			ns = strings.TrimSpace(ns)
			if ns == "" {
				continue
			}
			if err := protocol.ValidateSessionID(ns); err != nil {
				return fmt.Errorf("bridge: invalid excludeNamespace %q: %w", ns, err)
			}
			if _, dup := seenExNS[ns]; dup {
				continue
			}
			seenExNS[ns] = struct{}{}
			cleaned = append(cleaned, ns)
		}
		c.ExcludeNamespaces = cleaned
	}

	if len(c.ExcludeAgents) > 0 {
		seenExAgent := make(map[string]struct{}, len(c.ExcludeAgents))
		cleaned := make([]string, 0, len(c.ExcludeAgents))
		for _, aid := range c.ExcludeAgents {
			aid = strings.TrimSpace(aid)
			if aid == "" {
				continue
			}
			ns, name, err := protocol.ParseAgentID(aid)
			if err != nil {
				return fmt.Errorf("bridge: invalid excludeAgent %q: %w", aid, err)
			}
			canonical := protocol.AgentID(ns, name)
			if _, dup := seenExAgent[canonical]; dup {
				continue
			}
			seenExAgent[canonical] = struct{}{}
			cleaned = append(cleaned, canonical)
		}
		c.ExcludeAgents = cleaned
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

	if len(c.DelegatedIdentities) > 0 {
		seenDeleg := make(map[string]struct{}, len(c.DelegatedIdentities))
		cleaned := make([]DelegatedIdentity, 0, len(c.DelegatedIdentities))
		for i, d := range c.DelegatedIdentities {
			d.Namespace = strings.TrimSpace(d.Namespace)
			d.ServiceAccount = strings.TrimSpace(d.ServiceAccount)
			if err := protocol.ValidateSessionID(d.Namespace); err != nil {
				return fmt.Errorf("bridge: delegatedIdentities[%d]: invalid namespace %q: %w", i, d.Namespace, err)
			}
			if err := protocol.ValidateSessionID(d.ServiceAccount); err != nil {
				return fmt.Errorf("bridge: delegatedIdentities[%d]: invalid serviceAccount %q: %w", i, d.ServiceAccount, err)
			}
			key := d.Key()
			if _, dup := seenDeleg[key]; dup {
				return fmt.Errorf("bridge: duplicate delegatedIdentity %q", key)
			}
			seenDeleg[key] = struct{}{}
			if len(d.AgentIDs) > 0 {
				seenAgent := make(map[string]struct{}, len(d.AgentIDs))
				agentIDs := make([]string, 0, len(d.AgentIDs))
				wildcard := false
				for _, aid := range d.AgentIDs {
					aid = strings.TrimSpace(aid)
					if aid == "" {
						continue
					}
					if aid == WildcardAgentID {
						wildcard = true
						continue
					}
					if _, _, err := protocol.ParseAgentID(aid); err != nil {
						return fmt.Errorf("bridge: delegatedIdentity %q: invalid agentId %q: %w", key, aid, err)
					}
					if !c.DiscoverAllAgents {
						if _, ok := seen[aid]; !ok {
							return fmt.Errorf("bridge: delegatedIdentity %q: agentId %q is not in allowlisted agents", key, aid)
						}
					}
					if _, dup := seenAgent[aid]; dup {
						continue
					}
					seenAgent[aid] = struct{}{}
					agentIDs = append(agentIDs, aid)
				}
				if wildcard {
					d.AgentIDs = []string{WildcardAgentID}
				} else {
					d.AgentIDs = agentIDs
				}
			}
			cleaned = append(cleaned, d)
		}
		c.DelegatedIdentities = cleaned
	}

	c.DefaultAgentID = strings.TrimSpace(c.DefaultAgentID)
	if c.DefaultAgentID == "" && len(c.Agents) > 0 {
		c.DefaultAgentID = c.Agents[0].ID
	}
	if c.DefaultAgentID != "" {
		if _, _, err := protocol.ParseAgentID(c.DefaultAgentID); err != nil {
			return fmt.Errorf("bridge: invalid defaultAgentId %q: %w", c.DefaultAgentID, err)
		}
		if !c.DiscoverAllAgents {
			if _, ok := seen[c.DefaultAgentID]; !ok {
				return fmt.Errorf("bridge: defaultAgentId %q is not in allowlisted agents", c.DefaultAgentID)
			}
		}
	}
	return nil
}

// AllowedAtespaces returns the deduplicated list of Substrate atespaces the
// bridge is permitted to monitor or control (union of allowlisted agent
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

// AtespaceAllowed reports whether atespace is in the bridge's allowlisted set.
func (c *Config) AtespaceAllowed(atespace string) bool {
	for _, ns := range c.AllowedAtespaces() {
		if ns == atespace {
			return true
		}
	}
	return false
}

// LookupAgent returns the allowlisted AgentDescriptor matching id.
func (c *Config) LookupAgent(id string) (protocol.AgentDescriptor, bool) {
	for _, a := range c.Agents {
		if a.ID == id {
			return a, true
		}
	}
	return protocol.AgentDescriptor{}, false
}

// LookupAgentRef returns the allowlisted AgentDescriptor matching ref.
func (c *Config) LookupAgentRef(ref kagent.AgentRef) (protocol.AgentDescriptor, bool) {
	return c.LookupAgent(protocol.AgentID(ref.Namespace, ref.Name))
}
