package hindsightview

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"sync"
	"time"
)

// GuildNames holds the current Discord display name of one server and its
// channels (channel ID -> display name).
type GuildNames struct {
	Name     string            `json:"name,omitempty"`
	Channels map[string]string `json:"channels,omitempty"`
	// Open lists the channels that every member of the server can read. It is
	// nil when that is not known.
	Open []string `json:"open"`
}

// maxOpenAge is how long the viewer uses a server's open channels after the
// bridge last confirmed them. A deploy of the bridge takes up to 7 minutes.
// invariant: HOME-2580-1
// invariant: HOME-2855-1
const maxOpenAge = 15 * time.Minute

// PlacesProvider returns current Discord server and channel display names.
type PlacesProvider interface {
	Guild(ctx context.Context, server string) GuildNames
}

// PlacesCache fetches GET <URL> (discord-bridge's /places endpoint) with a
// bounded TTL and falls back to the last good snapshot if the bridge is
// temporarily unreachable.
type PlacesCache struct {
	URL  string
	TTL  time.Duration
	HTTP *http.Client
	Log  *slog.Logger
	Now  func() time.Time

	fetch   sync.Mutex // Held for one request to the bridge.
	mu      sync.Mutex
	fetched time.Time
	guilds  map[string]knownGuild
}

type knownGuild struct {
	GuildNames
	at time.Time
}

// Poll keeps a snapshot available during a bridge rollout even when nobody
// has visited the viewer recently. Guild also refreshes on demand.
func (p *PlacesCache) Poll(ctx context.Context) {
	for ctx.Err() == nil {
		p.refreshIfStale(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(p.ttl()):
		}
	}
}

func (p *PlacesCache) ttl() time.Duration {
	if p.TTL > 0 {
		return p.TTL
	}
	return time.Minute
}

// Guild returns the cached display name and channel map for server.
func (p *PlacesCache) Guild(ctx context.Context, server string) GuildNames {
	if p == nil || p.URL == "" {
		return GuildNames{}
	}
	p.refreshIfStale(ctx)
	p.mu.Lock()
	defer p.mu.Unlock()
	g, ok := p.guilds[server]
	if !ok {
		return GuildNames{}
	}
	out := GuildNames{Name: g.Name, Channels: maps.Clone(g.Channels)}
	if p.now().Sub(g.at) < maxOpenAge {
		out.Open = g.Open
	}
	return out
}

func (p *PlacesCache) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

func (p *PlacesCache) refreshIfStale(ctx context.Context) {
	p.fetch.Lock()
	defer p.fetch.Unlock()
	ttl := p.ttl()
	now := p.now()

	p.mu.Lock()
	if !p.fetched.IsZero() && now.Sub(p.fetched) < ttl {
		p.mu.Unlock()
		return
	}
	p.mu.Unlock()

	// The answer is for each request, so a person who goes away does not stop it.
	reqCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, p.URL, nil)
	if err != nil {
		p.warn("build places request", err)
		return
	}
	req.Header.Set("Accept", "application/json")
	hc := p.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 2 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		p.warn("fetch places", err)
		p.markAttempt(p.now())
		return
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil || resp.StatusCode != http.StatusOK {
		if err != nil {
			p.warn("read places", err)
		} else {
			p.warn("places non-200", &StatusError{Method: http.MethodGet, Path: p.URL, Status: resp.StatusCode})
		}
		p.markAttempt(p.now())
		return
	}
	var payload struct {
		Guilds map[string]GuildNames `json:"guilds"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		p.warn("decode places", err)
		p.markAttempt(p.now())
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.fetched = p.now()
	if p.guilds == nil {
		p.guilds = map[string]knownGuild{}
	}
	for id, g := range payload.Guilds {
		old := p.guilds[id]
		if g.Open == nil && old.Open != nil {
			continue // The bridge does not know them now.
		}
		if p.Log != nil && g.Open != nil && (old.Open == nil || len(g.Open) != len(old.Open)) {
			p.Log.Info("open channels", "server", id, "open", len(g.Open), "channels", len(g.Channels))
		}
		p.guilds[id] = knownGuild{g, p.fetched}
	}
}

func (p *PlacesCache) markAttempt(at time.Time) {
	// Back off briefly (15s) after a failed fetch so traffic does not hammer
	// an unavailable bridge on every request.
	ttl := p.ttl()
	retryIn := min(15*time.Second, ttl)
	p.mu.Lock()
	p.fetched = at.Add(-(ttl - retryIn))
	p.mu.Unlock()
}

func (p *PlacesCache) warn(msg string, err error) {
	if p.Log != nil {
		p.Log.Warn(msg, "err", err)
	}
}
