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

// Config defines the bridge's allowlisted kagent Agents and default agent.
// Endpoint addresses (kagent URL/gRPC, ate endpoint) are always injected via
// flags or environment variables rather than hardcoded in Go source.
type Config struct {
	DefaultAgentID string                     `json:"defaultAgentId,omitempty"`
	Agents         []protocol.AgentDescriptor `json:"agents"`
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
// and validates that the allowlist is non-empty, well-formed, and duplicate-free.
func (c *Config) Normalize() error {
	if len(c.Agents) == 0 {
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
	}

	c.DefaultAgentID = strings.TrimSpace(c.DefaultAgentID)
	if c.DefaultAgentID == "" {
		c.DefaultAgentID = c.Agents[0].ID
	}
	if _, ok := seen[c.DefaultAgentID]; !ok {
		return fmt.Errorf("bridge: defaultAgentId %q is not in allowlisted agents", c.DefaultAgentID)
	}
	return nil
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
