package hindsightview

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

// GuildNames holds the current Discord display name of one server and its
// channels (channel ID -> display name).
type GuildNames struct {
	Name     string            `json:"name,omitempty"`
	Channels map[string]string `json:"channels,omitempty"`
}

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

	mu      sync.Mutex
	fetched time.Time
	guilds  map[string]GuildNames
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
	chans := make(map[string]string, len(g.Channels))
	for k, v := range g.Channels {
		chans[k] = v
	}
	return GuildNames{Name: g.Name, Channels: chans}
}

func (p *PlacesCache) refreshIfStale(ctx context.Context) {
	nowFn := p.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	ttl := p.TTL
	if ttl <= 0 {
		ttl = time.Minute
	}
	now := nowFn()

	p.mu.Lock()
	if !p.fetched.IsZero() && now.Sub(p.fetched) < ttl {
		p.mu.Unlock()
		return
	}
	p.mu.Unlock()

	reqCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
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
		p.markAttempt(nowFn())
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
		p.markAttempt(nowFn())
		return
	}
	var payload struct {
		Guilds map[string]GuildNames `json:"guilds"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		p.warn("decode places", err)
		p.markAttempt(nowFn())
		return
	}
	p.mu.Lock()
	p.guilds = payload.Guilds
	p.fetched = nowFn()
	p.mu.Unlock()
}

func (p *PlacesCache) markAttempt(at time.Time) {
	// Back off briefly (15s) after a failed fetch so traffic does not hammer
	// an unavailable bridge on every request.
	ttl := p.TTL
	if ttl <= 0 {
		ttl = time.Minute
	}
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
