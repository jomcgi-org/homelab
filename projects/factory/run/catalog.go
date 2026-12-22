package run

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"

	"gopkg.in/yaml.v3"
)

// Auth modes supported when factory-run talks directly to an MCP endpoint for
// find_tools discovery or fallback call() execution.
const (
	AuthNone          = "none"
	AuthForwardBearer = "forward_bearer"
	AuthBearerFile    = "bearer_file"
)

// RawJSON holds a JSON document that can be unmarshaled from either YAML or
// JSON catalog files.
type RawJSON json.RawMessage

func (r *RawJSON) UnmarshalJSON(data []byte) error {
	if len(data) == 0 {
		*r = nil
		return nil
	}
	cp := make([]byte, len(data))
	copy(cp, data)
	*r = RawJSON(cp)
	return nil
}

func (r RawJSON) MarshalJSON() ([]byte, error) {
	if len(r) == 0 {
		return []byte("null"), nil
	}
	return []byte(r), nil
}

func (r *RawJSON) UnmarshalYAML(value *yaml.Node) error {
	var decoded any
	if err := value.Decode(&decoded); err != nil {
		return err
	}
	if decoded == nil {
		*r = nil
		return nil
	}
	b, err := json.Marshal(decoded)
	if err != nil {
		return err
	}
	*r = RawJSON(b)
	return nil
}

// ToolDescriptor describes one MCP tool from an upstream MCP server.
type ToolDescriptor struct {
	Name        string  `yaml:"name" json:"name"`
	Description string  `yaml:"description,omitempty" json:"description,omitempty"`
	InputSchema RawJSON `yaml:"input_schema,omitempty" json:"inputSchema,omitempty"`
}

// Endpoint configures one upstream MCP server that a caller atespace may reach.
type Endpoint struct {
	Name           string           `yaml:"name" json:"name"`
	URL            string           `yaml:"url" json:"url"`
	Description    string           `yaml:"description,omitempty" json:"description,omitempty"`
	ToolsAllowlist []string         `yaml:"tools_allowlist,omitempty" json:"tools_allowlist,omitempty"`
	Auth           string           `yaml:"auth,omitempty" json:"auth,omitempty"`
	BearerFile     string           `yaml:"bearer_file,omitempty" json:"bearer_file,omitempty"`
	StaticTools    []ToolDescriptor `yaml:"tools,omitempty" json:"tools,omitempty"`

	allowSet map[string]bool
}

// AllowsTool reports whether toolName is permitted on this endpoint. An empty
// ToolsAllowlist permits every tool advertised by the endpoint.
func (e Endpoint) AllowsTool(toolName string) bool {
	if toolName == "" {
		return false
	}
	if len(e.ToolsAllowlist) == 0 {
		return true
	}
	if e.allowSet != nil {
		return e.allowSet[toolName]
	}
	for _, allowed := range e.ToolsAllowlist {
		if allowed == toolName {
			return true
		}
	}
	return false
}

// CallerPolicy defines the MCP endpoints and built-in helpers allowed for one
// verified caller atespace.
type CallerPolicy struct {
	WorkersAI bool       `yaml:"workers_ai" json:"workers_ai"`
	Endpoints []Endpoint `yaml:"endpoints" json:"endpoints"`
}

type RunEndpoint struct {
	URL            string   `json:"url"`
	ToolsAllowlist []string `json:"tools_allowlist,omitempty"`
}

func (p *CallerPolicy) RunEndpoints() []RunEndpoint {
	// invariant: HOME-928-1
	out := make([]RunEndpoint, 0, len(p.Endpoints))
	for _, ep := range p.Endpoints {
		out = append(out, RunEndpoint{URL: ep.URL, ToolsAllowlist: ep.ToolsAllowlist})
	}
	return out
}

// HasEndpoint reports whether the caller has a configured endpoint with name.
func (p *CallerPolicy) HasEndpoint(name string) bool {
	for _, ep := range p.Endpoints {
		if ep.Name == name {
			return true
		}
	}
	return false
}

// Catalog maps each allowed caller atespace to its CallerPolicy. URLs always
// come from this operator-owned config, never from model arguments.
type Catalog struct {
	Callers map[string]*CallerPolicy `yaml:"callers" json:"callers"`
}

// LoadCatalogFile reads and validates a YAML or JSON catalog file.
func LoadCatalogFile(path string) (*Catalog, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("catalog file path is required")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read catalog file: %w", err)
	}
	return ParseCatalog(data)
}

// ParseCatalog parses and validates YAML or JSON catalog bytes.
func ParseCatalog(data []byte) (*Catalog, error) {
	var cat Catalog
	if err := yaml.Unmarshal(data, &cat); err != nil {
		return nil, fmt.Errorf("parse catalog: %w", err)
	}
	if err := cat.Validate(); err != nil {
		return nil, err
	}
	return &cat, nil
}

// Validate checks catalog invariants and builds fast lookup maps.
func (c *Catalog) Validate() error {
	if c == nil || len(c.Callers) == 0 {
		return errors.New("catalog must configure at least one caller atespace")
	}
	for atespace, policy := range c.Callers {
		if strings.TrimSpace(atespace) == "" {
			return errors.New("catalog contains an empty caller atespace")
		}
		if policy == nil {
			return fmt.Errorf("caller %q has nil policy", atespace)
		}
		seen := make(map[string]bool, len(policy.Endpoints))
		for i := range policy.Endpoints {
			ep := &policy.Endpoints[i]
			if strings.TrimSpace(ep.Name) == "" {
				return fmt.Errorf("caller %q endpoint %d has empty name", atespace, i)
			}
			if seen[ep.Name] {
				return fmt.Errorf("caller %q duplicates endpoint name %q", atespace, ep.Name)
			}
			seen[ep.Name] = true
			u, err := url.Parse(ep.URL)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
				return fmt.Errorf("caller %q endpoint %q has invalid URL", atespace, ep.Name)
			}
			switch ep.Auth {
			case "", AuthNone:
				ep.Auth = AuthNone
				if ep.BearerFile != "" {
					return fmt.Errorf("caller %q endpoint %q sets bearer_file without auth: bearer_file", atespace, ep.Name)
				}
			case AuthForwardBearer:
				if ep.BearerFile != "" {
					return fmt.Errorf("caller %q endpoint %q sets bearer_file with auth: forward_bearer", atespace, ep.Name)
				}
			case AuthBearerFile:
				if strings.TrimSpace(ep.BearerFile) == "" {
					return fmt.Errorf("caller %q endpoint %q requires bearer_file with auth: bearer_file", atespace, ep.Name)
				}
			default:
				return fmt.Errorf("caller %q endpoint %q has unsupported auth mode %q", atespace, ep.Name, ep.Auth)
			}
			if len(ep.ToolsAllowlist) > 0 {
				ep.allowSet = make(map[string]bool, len(ep.ToolsAllowlist))
				for _, t := range ep.ToolsAllowlist {
					if strings.TrimSpace(t) == "" {
						return fmt.Errorf("caller %q endpoint %q has empty tool name in tools_allowlist", atespace, ep.Name)
					}
					ep.allowSet[t] = true
				}
			}
			for j, st := range ep.StaticTools {
				if strings.TrimSpace(st.Name) == "" {
					return fmt.Errorf("caller %q endpoint %q static tool %d has empty name", atespace, ep.Name, j)
				}
			}
		}
	}
	return nil
}

// Caller returns the policy for atespace, if configured.
func (c *Catalog) Caller(atespace string) (*CallerPolicy, bool) {
	if c == nil {
		return nil, false
	}
	p, ok := c.Callers[atespace]
	return p, ok
}
