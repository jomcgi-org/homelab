package run

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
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
//
// Flavors names catalog flavors to compose into the policy. Catalog.Validate
// resolves them into WorkersAI and Endpoints, so readers need only those two.
type CallerPolicy struct {
	Flavors   []string   `yaml:"flavors,omitempty" json:"flavors,omitempty"`
	WorkersAI bool       `yaml:"workers_ai" json:"workers_ai"`
	Endpoints []Endpoint `yaml:"endpoints" json:"endpoints"`

	flavorsResolved bool
}

// Flavor is a named, reusable set of MCP endpoints and built-in helpers.
type Flavor struct {
	Description string     `yaml:"description,omitempty" json:"description,omitempty"`
	WorkersAI   bool       `yaml:"workers_ai" json:"workers_ai"`
	Endpoints   []Endpoint `yaml:"endpoints" json:"endpoints"`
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
	Flavors map[string]*Flavor       `yaml:"flavors,omitempty" json:"flavors,omitempty"`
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

// Validate checks catalog invariants, resolves caller flavors and builds fast
// lookup maps. A second call does not resolve the flavors again.
func (c *Catalog) Validate() error {
	if c == nil || len(c.Callers) == 0 {
		return errors.New("catalog must configure at least one caller atespace")
	}
	for name, flavor := range c.Flavors {
		if strings.TrimSpace(name) == "" {
			return errors.New("catalog contains an empty flavor name")
		}
		if flavor == nil {
			return fmt.Errorf("flavor %q has nil definition", name)
		}
		if err := validateEndpoints(fmt.Sprintf("flavor %q", name), flavor.Endpoints); err != nil {
			return err
		}
	}
	for atespace, policy := range c.Callers {
		if strings.TrimSpace(atespace) == "" {
			return errors.New("catalog contains an empty caller atespace")
		}
		if policy == nil {
			return fmt.Errorf("caller %q has nil policy", atespace)
		}
		owner := fmt.Sprintf("caller %q", atespace)
		if err := c.resolveFlavors(owner, policy); err != nil {
			return err
		}
		if err := validateEndpoints(owner, policy.Endpoints); err != nil {
			return err
		}
		if err := rejectAmbiguousTools(owner, policy.Endpoints); err != nil {
			return err
		}
	}
	return nil
}

// resolveFlavors puts copies of the flavor endpoints, in listed order, before
// the caller's own endpoints. It changes the policy only when every name resolves.
func (c *Catalog) resolveFlavors(owner string, policy *CallerPolicy) error {
	if policy.flavorsResolved || len(policy.Flavors) == 0 {
		return nil
	}
	workersAI := policy.WorkersAI
	var endpoints []Endpoint
	for i, name := range policy.Flavors {
		if strings.TrimSpace(name) == "" {
			return fmt.Errorf("%s flavor %d has empty name", owner, i)
		}
		flavor, ok := c.Flavors[name]
		if !ok {
			return fmt.Errorf("%s names unknown flavor %q", owner, name)
		}
		workersAI = workersAI || flavor.WorkersAI
		for _, ep := range flavor.Endpoints {
			endpoints = append(endpoints, ep.clone())
		}
	}
	policy.WorkersAI = workersAI
	policy.Endpoints = append(endpoints, policy.Endpoints...)
	policy.flavorsResolved = true
	return nil
}

// clone returns a copy that shares no mutable state with e. validateEndpoints
// builds the copy's allowSet.
func (e Endpoint) clone() Endpoint {
	e.ToolsAllowlist = slices.Clone(e.ToolsAllowlist)
	e.StaticTools = slices.Clone(e.StaticTools)
	for i := range e.StaticTools {
		e.StaticTools[i].InputSchema = slices.Clone(e.StaticTools[i].InputSchema)
	}
	e.allowSet = nil
	return e
}

// rejectAmbiguousTools refuses a static tool that two endpoints both expose.
// The code-runner worker refuses the same case with "ambiguous tool name", so
// a tool outside an endpoint's allowlist does not count.
func rejectAmbiguousTools(owner string, endpoints []Endpoint) error {
	exposedBy := map[string]string{}
	for _, ep := range endpoints {
		for _, st := range ep.StaticTools {
			if !ep.AllowsTool(st.Name) {
				continue
			}
			if other, ok := exposedBy[st.Name]; ok && other != ep.Name {
				return fmt.Errorf("%s has ambiguous tool name %q on endpoints %q and %q", owner, st.Name, other, ep.Name)
			}
			exposedBy[st.Name] = ep.Name
		}
	}
	return nil
}

func validateEndpoints(owner string, endpoints []Endpoint) error {
	seen := make(map[string]bool, len(endpoints))
	for i := range endpoints {
		ep := &endpoints[i]
		if strings.TrimSpace(ep.Name) == "" {
			return fmt.Errorf("%s endpoint %d has empty name", owner, i)
		}
		if seen[ep.Name] {
			return fmt.Errorf("%s duplicates endpoint name %q", owner, ep.Name)
		}
		seen[ep.Name] = true
		u, err := url.Parse(ep.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
			return fmt.Errorf("%s endpoint %q has invalid URL", owner, ep.Name)
		}
		switch ep.Auth {
		case "", AuthNone:
			ep.Auth = AuthNone
			if ep.BearerFile != "" {
				return fmt.Errorf("%s endpoint %q sets bearer_file without auth: bearer_file", owner, ep.Name)
			}
		case AuthForwardBearer:
			if ep.BearerFile != "" {
				return fmt.Errorf("%s endpoint %q sets bearer_file with auth: forward_bearer", owner, ep.Name)
			}
		case AuthBearerFile:
			if strings.TrimSpace(ep.BearerFile) == "" {
				return fmt.Errorf("%s endpoint %q requires bearer_file with auth: bearer_file", owner, ep.Name)
			}
		default:
			return fmt.Errorf("%s endpoint %q has unsupported auth mode %q", owner, ep.Name, ep.Auth)
		}
		if len(ep.ToolsAllowlist) > 0 {
			ep.allowSet = make(map[string]bool, len(ep.ToolsAllowlist))
			for _, t := range ep.ToolsAllowlist {
				if strings.TrimSpace(t) == "" {
					return fmt.Errorf("%s endpoint %q has empty tool name in tools_allowlist", owner, ep.Name)
				}
				ep.allowSet[t] = true
			}
		}
		for j, st := range ep.StaticTools {
			if strings.TrimSpace(st.Name) == "" {
				return fmt.Errorf("%s endpoint %q static tool %d has empty name", owner, ep.Name, j)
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
