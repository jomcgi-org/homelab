package discord

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
	"github.com/jomcgi/homelab/projects/factory/discord/archive"
)

// policyFile is the bridge's policy as values render it.
type policyFile struct {
	NotificationChannels map[string]string `json:"notificationChannels"`
	Guilds               map[string]Guild  `json:"guilds"`
	UserLimit            limitFile         `json:"userLimit"`
	GuildLimit           limitFile         `json:"guildLimit"`
	GlobalLimit          limitFile         `json:"globalLimit"`
	QueueDepth           int               `json:"queueDepth"`
	Operator             *operatorFile     `json:"operator"`
	// ServerAgents maps a guild ID to its agent, "namespace/name" (HOME-909).
	ServerAgents map[string]string `json:"serverAgents"`
	// Users is who may start a turn: "all" (or absent) or "operator", Joe
	// alone (HOME-909).
	Users string `json:"users"`
	// Explore turns on research of public GitHub repositories (HOME-909).
	Explore *exploreFile `json:"explore"`
	// SessionEpoch is a manual override on the channel session epoch,
	// which follows the server Agent's revision: a new value starts new
	// sessions without a new revision (HOME-915, HOME-944).
	SessionEpoch string `json:"sessionEpoch"`
	// Unsafe turns on Joe's unsafe mode (HOME-938, unsafe.go).
	Unsafe *unsafeFile `json:"unsafe"`
	// DirectAte holds standalone Bosun direct-ATE pool routing.
	DirectAte *DirectAteConfig `json:"directAte"`
	// PeerGroups, PeerLinks and the two limits set which servers' Bosuns may
	// ask or message each other (HOME-2791, peers.go).
	PeerGroups    map[string][]string `json:"peerGroups,omitempty"`
	PeerLinks     []PeerLink          `json:"peerLinks,omitempty"`
	PeerAskLimit  *limitFile          `json:"peerAskLimit,omitempty"`
	PeerPostLimit *limitFile          `json:"peerPostLimit,omitempty"`
	// OpenRouter answers the default agent's turns with direct model calls
	// (HOME-2799, openrouter.go); absent, direct-ATE turns answer them.
	OpenRouter *OpenRouterConfig `json:"openrouter"`
	// UserCostLimit and GlobalCostLimit bound what turns cost (cost_quota.go).
	UserCostLimit   *costLimitFile `json:"userCostLimit"`
	GlobalCostLimit *costLimitFile `json:"globalCostLimit"`
}

// costLimitFile allows a cost, in millionths of a US dollar, per window.
type costLimitFile struct {
	Micros int64  `json:"micros"`
	Window string `json:"window"`
}

// limit reads an optional cost limit; an absent one limits nothing.
func (l *costLimitFile) limit(name string) (CostLimit, error) {
	if l == nil {
		return CostLimit{}, nil
	}
	if l.Micros <= 0 {
		return CostLimit{}, fmt.Errorf("%s: micros must be positive", name)
	}
	w, err := time.ParseDuration(l.Window)
	if err != nil || w <= 0 {
		return CostLimit{}, fmt.Errorf("%s: bad window %q", name, l.Window)
	}
	if w > archive.UsageRetention {
		return CostLimit{}, fmt.Errorf("%s: window %q is longer than the %s that usage is kept", name, l.Window, archive.UsageRetention)
	}
	return CostLimit{Micros: l.Micros, Window: w}, nil
}

// unsafeFile places unsafe mode. Both fields are required.
type unsafeFile struct {
	// Agent is the tool-free agent, "namespace/name".
	Agent string `json:"agent"`
	// Duration is how long gloves off lasts when Joe names no time, and
	// MaxDuration caps a time he names: each 1m to 24h.
	Duration    string `json:"duration"`
	MaxDuration string `json:"maxDuration"`
}

// exploreFile bounds research (explore.go). Every field is required.
type exploreFile struct {
	Agent       string    `json:"agent"`
	Limit       limitFile `json:"limit"`
	Concurrency int       `json:"concurrency"`
	Timeout     string    `json:"timeout"`
	MaxSessions int       `json:"maxSessions"`
	TTL         string    `json:"ttl"`
	MaxRepoMB   int64     `json:"maxRepoMB"`
}

func (e exploreFile) config() (ExploreConfig, error) {
	ns, name, ok := strings.Cut(e.Agent, "/")
	if !ok || ns == "" || name == "" || strings.Contains(name, "/") {
		return ExploreConfig{}, fmt.Errorf("explore: agent %q is not namespace/name", e.Agent)
	}
	lim, err := e.Limit.limit("explore.limit")
	if err != nil {
		return ExploreConfig{}, err
	}
	timeout, err := time.ParseDuration(e.Timeout)
	if err != nil || timeout < time.Minute || timeout > time.Hour {
		return ExploreConfig{}, fmt.Errorf("explore: timeout %q is not 1m to 1h", e.Timeout)
	}
	ttl, err := time.ParseDuration(e.TTL)
	if err != nil || ttl < time.Hour {
		return ExploreConfig{}, fmt.Errorf("explore: ttl %q is under 1h", e.TTL)
	}
	if e.Concurrency < 1 || e.MaxSessions < 1 || e.MaxRepoMB < 1 {
		return ExploreConfig{}, fmt.Errorf("explore: concurrency, maxSessions and maxRepoMB must be positive")
	}
	return ExploreConfig{
		Agent: kagent.AgentRef{Namespace: ns, Name: name}, Limit: lim, Concurrency: e.Concurrency,
		Timeout: timeout, MaxSessions: e.MaxSessions, TTL: ttl, MaxRepoKB: e.MaxRepoMB * 1024,
	}, nil
}

var sessionEpoch = regexp.MustCompile(`^[a-z0-9]{0,16}$`)

// operatorFile places the operator channels, which stay out of the shared
// memory (HOME-2526). Joe's user ID is not in the policy: it comes from a
// Secret file.
type operatorFile struct {
	Guild    string   `json:"guild"`
	Channels []string `json:"channels"`
	// Session answers Joe in the channels' threads (HOME-314).
	Session bool `json:"session"`
}

type limitFile struct {
	Count  int    `json:"count"`
	Window string `json:"window"`
}

func (l limitFile) limit(name string) (Limit, error) {
	if l.Count <= 0 {
		return Limit{}, fmt.Errorf("%s: count must be positive", name)
	}
	w, err := time.ParseDuration(l.Window)
	if err != nil || w <= 0 {
		return Limit{}, fmt.Errorf("%s: bad window %q", name, l.Window)
	}
	return Limit{Count: l.Count, Window: w}, nil
}

// ParsePolicy reads the policy file. Every limit is required, so a missing
// value cannot leave spend unbounded (HOME-162 contract rule 7).
func ParsePolicy(data []byte) (Config, error) {
	var p policyFile
	if err := json.Unmarshal(data, &p); err != nil {
		return Config{}, fmt.Errorf("policy: %w", err)
	}
	var c Config
	var err error
	if c.UserLimit, err = p.UserLimit.limit("userLimit"); err != nil {
		return Config{}, err
	}
	if c.GuildLimit, err = p.GuildLimit.limit("guildLimit"); err != nil {
		return Config{}, err
	}
	if c.GlobalLimit, err = p.GlobalLimit.limit("globalLimit"); err != nil {
		return Config{}, err
	}
	if c.UserCostLimit, err = p.UserCostLimit.limit("userCostLimit"); err != nil {
		return Config{}, err
	}
	if c.GlobalCostLimit, err = p.GlobalCostLimit.limit("globalCostLimit"); err != nil {
		return Config{}, err
	}
	if p.OpenRouter != nil {
		if err := p.OpenRouter.validate(); err != nil {
			return Config{}, err
		}
		c.OpenRouter = p.OpenRouter
	}
	c.NotificationChannels = p.NotificationChannels
	c.Guilds = p.Guilds
	for id, g := range c.Guilds {
		if g.IngestSince == "" {
			continue
		}
		if _, err := time.Parse(time.DateOnly, g.IngestSince); err != nil {
			return Config{}, fmt.Errorf("guild %s: ingestSince %q is not YYYY-MM-DD", id, g.IngestSince)
		}
	}
	if c.Guilds == nil {
		c.Guilds = map[string]Guild{}
	}
	c.QueueDepth = max(p.QueueDepth, 1)
	if o := p.Operator; o != nil {
		if o.Guild == "" || len(o.Channels) == 0 {
			return Config{}, fmt.Errorf("operator: guild and channels are required")
		}
		if _, ok := c.Guilds[o.Guild]; !ok {
			return Config{}, fmt.Errorf("operator: guild %s is not allowlisted", o.Guild)
		}
		for _, ch := range o.Channels {
			if ch == "" {
				return Config{}, fmt.Errorf("operator: empty channel ID")
			}
		}
		c.Operator = Operator{Guild: o.Guild, Channels: o.Channels, Session: o.Session}
	}
	if err := p.peers(&c); err != nil {
		return Config{}, err
	}
	for guild, ref := range p.ServerAgents {
		if _, ok := c.Guilds[guild]; !ok {
			return Config{}, fmt.Errorf("serverAgents: guild %s is not allowlisted", guild)
		}
		ns, name, ok := strings.Cut(ref, "/")
		if !ok || ns == "" || name == "" || strings.Contains(name, "/") {
			return Config{}, fmt.Errorf("serverAgents: guild %s: %q is not namespace/name", guild, ref)
		}
		if c.ServerAgents == nil {
			c.ServerAgents = map[string]kagent.AgentRef{}
		}
		c.ServerAgents[guild] = kagent.AgentRef{Namespace: ns, Name: name}
	}
	if p.Explore != nil {
		if c.Explore, err = p.Explore.config(); err != nil {
			return Config{}, err
		}
	}
	if !sessionEpoch.MatchString(p.SessionEpoch) {
		return Config{}, fmt.Errorf("sessionEpoch: %q must be at most 16 lower-case letters and digits", p.SessionEpoch)
	}
	c.SessionEpoch = p.SessionEpoch
	if u := p.Unsafe; u != nil {
		ns, name, ok := strings.Cut(u.Agent, "/")
		if !ok || ns == "" || name == "" || strings.Contains(name, "/") {
			return Config{}, fmt.Errorf("unsafe: agent %q is not namespace/name", u.Agent)
		}
		d, err := time.ParseDuration(u.Duration)
		if err != nil || d < time.Minute || d > 24*time.Hour {
			return Config{}, fmt.Errorf("unsafe: duration %q is not 1m to 24h", u.Duration)
		}
		for _, ref := range c.ServerAgents {
			if ref.Namespace == ns && ref.Name == name {
				return Config{}, fmt.Errorf("unsafe: agent %s also answers normal turns", u.Agent)
			}
		}
		limit, err := time.ParseDuration(u.MaxDuration)
		if err != nil || limit < d || limit > 24*time.Hour {
			return Config{}, fmt.Errorf("unsafe: maxDuration %q is not duration to 24h", u.MaxDuration)
		}
		c.Unsafe = UnsafeConfig{Agent: kagent.AgentRef{Namespace: ns, Name: name}, Duration: d, MaxDuration: limit}
	}
	switch p.Users {
	case "", "all":
	case "operator":
		c.OperatorOnly = true
	default:
		return Config{}, fmt.Errorf("users: %q is not all or operator", p.Users)
	}
	if p.DirectAte != nil {
		for name, pool := range p.DirectAte.Pools {
			if strings.TrimSpace(pool.Atespace) == "" || strings.TrimSpace(pool.Pool) == "" {
				return Config{}, fmt.Errorf("directAte: pool %q requires atespace and pool", name)
			}
			if (pool.Model == "") != (pool.Effort == "") || (pool.Model == "") != (strings.TrimSpace(pool.SystemPrompt) == "") {
				return Config{}, fmt.Errorf("directAte: pool %q needs a model, an effort and a system prompt together", name)
			}
			for _, server := range pool.MCPServers {
				if _, ok := mcpServers[server]; !ok {
					return Config{}, fmt.Errorf("directAte: pool %q names unknown MCP server %q", name, server)
				}
			}
		}
		c.DirectAte = p.DirectAte
	}
	return c, nil
}
