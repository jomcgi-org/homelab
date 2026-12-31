package discord

import (
	"cmp"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"sync"

	"github.com/jomcgi/homelab/projects/factory/discord/turnplace"
)

// maxPlaceChannels bounds the channels and threads cached for one server. Only
// a thread can be left out: Discord allows 500 channels in a server.
const maxPlaceChannels = 5000

// Server is the part of a server that a turn's prompt carries.
type Server struct {
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
	// MemberCount is the count from the last GUILD_CREATE. The bridge has no
	// member intent, so the count does not change until the next connection.
	MemberCount int `json:"member_count,omitempty"`
}

// ChannelPlace is the part of a channel that a turn's prompt carries.
// Parent is a thread's parent channel.
type ChannelPlace struct {
	Name   string `json:"name,omitempty"`
	Parent string `json:"parent,omitempty"`
}

// Place is where a message was sent.
type Place struct {
	Server  Server
	Channel ChannelPlace
}

// Places caches servers and their channels from gateway events: GUILD_CREATE,
// GUILD_UPDATE, GUILD_DELETE and the CHANNEL_ and THREAD_ events. A turn reads
// it, so a turn makes no Discord API call for its place.
type Places struct {
	// Keep reports whether to cache a server; nil keeps every server.
	Keep func(guildID string) bool
	// Hidden reports a channel that no list of open channels may name, such as an
	// operator ticket thread (TicketThreads.Hides); nil hides none. Places calls it
	// with its lock held.
	Hidden func(Channel) bool

	mu     sync.RWMutex
	guilds map[string]*placeGuild
	// live is whether a gateway session sends each change.
	live bool
}

type placeGuild struct {
	server   Server
	channels map[string]placeChannel
	// deleted holds channel and thread IDs whose deletion was confirmed by
	// CHANNEL_DELETE, THREAD_DELETE or Discord REST 404 Unknown Channel, for the
	// ID or for the parent channel of a thread.
	deleted map[string]struct{}
	// everyone is the permissions of @everyone, the role of each member.
	everyone string
	// sent is whether the current gateway session has sent the server with
	// GUILD_CREATE. Before that, the permissions of its channels can be old.
	sent bool
	// roles maps a role ID to its name; users holds the users seen in the
	// server's messages (Learn).
	roles map[string]string
	users map[string]User
}

type placeChannel struct {
	Channel
	GuildID string `json:"guild_id"`
	// NSFW is an age-restricted channel. Discord shows it to adults only.
	NSFW bool `json:"nsfw"`
	// Overwrites change what a role or a member may do in the channel. Nil is
	// not known: Discord sends a list for each channel, and none for a thread.
	Overwrites []overwrite `json:"permission_overwrites"`
}

// overwrite holds permissions as Discord sends them: a bit set in decimal.
type overwrite struct {
	ID    string `json:"id"` // A role or a member.
	Allow string `json:"allow"`
	Deny  string `json:"deny"`
}

// The permissions that a member needs to read a channel's messages. A voice or
// stage channel also needs permConnect.
const (
	permView    = 1 << 10
	permHistory = 1 << 16
	permConnect = 1 << 20
)

// privateThread is the type of a thread that only its members can read.
const privateThread = 12

// Apply reads one gateway dispatch. Other event types and bad data change
// nothing.
func (p *Places) Apply(event string, data json.RawMessage) {
	switch event {
	case "READY":
		// A new session sends each server again. A change since the last
		// session is not known until then.
		p.mu.Lock()
		defer p.mu.Unlock()
		p.live = true
		for _, pg := range p.guilds {
			pg.sent = false
		}
	case "RESUMED":
		p.mu.Lock()
		p.live = true
		p.mu.Unlock()
	case "GUILD_CREATE", "GUILD_UPDATE":
		var g struct {
			ID          string         `json:"id"`
			Name        string         `json:"name"`
			Description *string        `json:"description"`
			MemberCount int            `json:"member_count"`
			Unavailable bool           `json:"unavailable"`
			Channels    []placeChannel `json:"channels"`
			Threads     []placeChannel `json:"threads"`
			Roles       []Role         `json:"roles"`
		}
		if json.Unmarshal(data, &g) != nil || g.ID == "" || g.Unavailable || !p.keep(g.ID) {
			return
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		pg := p.guild(g.ID)
		pg.server.Name = g.Name
		pg.server.Description = ""
		if g.Description != nil {
			pg.server.Description = *g.Description
		}
		pg.roles = map[string]string{}
		pg.everyone = ""
		for _, r := range g.Roles {
			pg.roles[r.ID] = r.Name
			if r.ID == g.ID {
				pg.everyone = r.Permissions
			}
		}
		if event == "GUILD_UPDATE" {
			return // No member count and no channels.
		}
		pg.sent = true
		pg.server.MemberCount = g.MemberCount
		old := pg.channels
		pg.channels = map[string]placeChannel{}
		for _, c := range append(g.Channels, g.Threads...) {
			pg.put(c)
		}
		// Discord sends only the active threads (AddThreads).
		for id, c := range old {
			if _, ok := pg.channels[id]; !ok && threadTypes[c.Type] && pg.channels[c.ParentID].ID != "" {
				pg.put(c)
			}
		}
	case "GUILD_DELETE":
		var g struct {
			ID          string `json:"id"`
			Unavailable bool   `json:"unavailable"`
		}
		if json.Unmarshal(data, &g) != nil {
			return
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		if !g.Unavailable {
			delete(p.guilds, g.ID)
		} else if pg, ok := p.guilds[g.ID]; ok {
			pg.sent = false // An outage: the server comes back with GUILD_CREATE.
		}
	case "GUILD_ROLE_CREATE", "GUILD_ROLE_UPDATE", "GUILD_ROLE_DELETE":
		var e struct {
			GuildID string `json:"guild_id"`
			Role    Role   `json:"role"`
			RoleID  string `json:"role_id"`
		}
		if json.Unmarshal(data, &e) != nil || e.GuildID == "" {
			return
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		pg, ok := p.guilds[e.GuildID]
		if !ok {
			return
		}
		if pg.roles == nil {
			pg.roles = map[string]string{}
		}
		if event == "GUILD_ROLE_DELETE" {
			delete(pg.roles, e.RoleID)
		} else if e.Role.ID != "" && (len(pg.roles) < maxPlaceChannels || pg.roles[e.Role.ID] != "") {
			pg.roles[e.Role.ID] = e.Role.Name
			if e.Role.ID == e.GuildID {
				pg.everyone = e.Role.Permissions
			}
		}
	case "CHANNEL_CREATE", "CHANNEL_UPDATE", "THREAD_CREATE", "THREAD_UPDATE", "CHANNEL_DELETE", "THREAD_DELETE":
		var c placeChannel
		if json.Unmarshal(data, &c) != nil || c.ID == "" || c.GuildID == "" {
			return
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		pg, ok := p.guilds[c.GuildID]
		if !ok {
			return // Not cached, or not kept.
		}
		if event == "CHANNEL_DELETE" || event == "THREAD_DELETE" {
			pg.drop(c.ID)
			return
		}
		delete(pg.deleted, c.ID)
		pg.put(c)
	}
}

// disconnected notes that the gateway sends no more changes.
func (p *Places) disconnected() {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.live = false
	p.mu.Unlock()
}

// AddThreads caches threads that the gateway does not send, because they are
// archived.
func (p *Places) AddThreads(guildID string, threads []Channel) {
	if p == nil || !p.keep(guildID) {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	pg := p.guild(guildID)
	for _, c := range threads {
		pg.put(placeChannel{Channel: c})
	}
}

// Lookup returns the place of a channel in a server. An unknown server or
// channel gives empty fields.
func (p *Places) Lookup(guildID, channelID string) Place {
	if p == nil {
		return Place{}
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	pg, ok := p.guilds[guildID]
	if !ok {
		return Place{}
	}
	c := pg.channels[channelID]
	place := Place{Server: pg.server, Channel: ChannelPlace{Name: c.Name}}
	if c.ParentID != "" && threadTypes[c.Type] {
		place.Channel.Parent = pg.channels[c.ParentID].Name
	}
	return place
}

// Cached reports whether a server's GUILD_CREATE has arrived. Before it, a
// mention of a channel or a role has no name. A nil Places waits for none.
func (p *Places) Cached(guildID string) bool {
	if p == nil {
		return true
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	pg, ok := p.guilds[guildID]
	return ok && pg.server.Name != ""
}

func (p *Places) keep(guildID string) bool { return p.Keep == nil || p.Keep(guildID) }

// guild returns a server's entry, made if new. p.mu is held.
func (p *Places) guild(id string) *placeGuild {
	if p.guilds == nil {
		p.guilds = map[string]*placeGuild{}
	}
	pg, ok := p.guilds[id]
	if !ok {
		pg = &placeGuild{channels: map[string]placeChannel{}}
		p.guilds[id] = pg
	}
	return pg
}

// put caches a channel's name, type and permissions; past the bound, it adds no
// thread. p.mu is held.
func (pg *placeGuild) put(c placeChannel) {
	if _, ok := pg.channels[c.ID]; !ok && threadTypes[c.Type] && len(pg.channels) >= maxPlaceChannels {
		return
	}
	delete(pg.deleted, c.ID)
	pg.channels[c.ID] = placeChannel{
		Channel:    Channel{ID: c.ID, Name: c.Name, Type: c.Type, ParentID: c.ParentID, LastMessageID: c.LastMessageID},
		NSFW:       c.NSFW,
		Overwrites: c.Overwrites,
	}
}

// readers is who can read a channel, by its permissions as the current gateway
// session sent them. The bridge does not know which members have a role.
type readers int

const (
	readersUnknown readers = iota
	someMembers            // The permissions do not let every member read it.
	allMembers
)

// readers decides who can read c, a channel of the cache. It guesses nothing: a
// permission that is missing or does not parse gives readersUnknown. p.mu is
// held.
func (pg *placeGuild) readers(guildID string, c placeChannel) readers {
	if !pg.sent {
		return readersUnknown
	}
	if threadTypes[c.Type] {
		if c.Type == privateThread {
			return someMembers
		}
		// A public thread has the permissions of its channel.
		parent, ok := pg.channels[c.ParentID]
		if !ok || threadTypes[parent.Type] {
			return readersUnknown
		}
		return pg.readers(guildID, parent)
	}
	have, err := strconv.ParseUint(pg.everyone, 10, 64)
	if err != nil || c.Overwrites == nil {
		return readersUnknown
	}
	need := uint64(permView | permHistory)
	if c.Type == 2 || c.Type == 13 {
		need |= permConnect
	}
	refused := c.NSFW
	for _, o := range c.Overwrites {
		deny, derr := strconv.ParseUint(o.Deny, 10, 64)
		allow, aerr := strconv.ParseUint(o.Allow, 10, 64)
		switch {
		case derr != nil || aerr != nil:
			return readersUnknown
		case o.ID == guildID: // The ID of @everyone is the server's.
			have = have&^deny | allow
		case deny&need != 0:
			refused = true
		}
	}
	if refused || have&need != need {
		return someMembers
	}
	return allMembers
}

// open reports whether every member of the server can read a channel's
// messages: the role @everyone can, and no other role or member is refused.
// What the bridge does not know is closed. p.mu is held.
// invariant: HOME-2580-2
func (pg *placeGuild) open(guildID string, c placeChannel) bool {
	return pg.readers(guildID, c) == allMembers
}

// The reasons why a turn has no place. Each is a fixed word for the log.
const (
	unknownSession = "no_session"
	unknownServer  = "server_not_sent"
	unknownChannel = "channel_not_known"
	unknownRoles   = "roles_not_known" // The permissions of @everyone.
)

// turnPlace is where the files of a turn in a channel go: the folder of the
// server when each member can read the channel, and the private folder of the
// server when its permissions do not let every member read it, as the gateway
// last said. When the bridge does not know the permissions, the turn has no
// place, and unknown is the reason. It is not private then: a private place can
// list, replace and delete the private files of the channel, and text of every
// member can reach a turn in a channel that is open.
//
// A change can be missing: a dead connection counts as live for up to about two
// heartbeat intervals (Gateway). p.mu is held.
// invariant: HOME-2675-1
// invariant: HOME-2675-2
func (p *Places) turnPlace(guildID, channelID string) (place turnplace.Place, unknown string) {
	if p == nil || !p.live {
		return turnplace.Place{}, unknownSession
	}
	pg, ok := p.guilds[guildID]
	if guildID == "" || !ok || !pg.sent {
		return turnplace.Place{}, unknownServer
	}
	c, ok := pg.channels[channelID]
	if !ok {
		return turnplace.Place{}, unknownChannel
	}
	switch pg.readers(guildID, c) {
	case allMembers:
		return turnplace.Place{Server: guildID, Channel: channelID}, ""
	case someMembers:
		return turnplace.Place{Server: guildID, Channel: channelID, Private: true}, ""
	}
	return turnplace.Place{}, unknownChannel
}

// turnScope returns the place of a turn (turnPlace) and what the turn recalls,
// from one read of the cache:
//
//   - In an open or private place: the turn's own channel, then the other
//     channels and threads that every member can read. A thread has its own ID.
//   - With no place: only the turn's own channel.
//   - Without a channel ID: nothing.
//
// invariant: HOME-2681-1
func (p *Places) turnScope(guildID, channelID string) (place turnplace.Place, scope RecallScope, unknown string) {
	if p != nil {
		p.mu.RLock()
		defer p.mu.RUnlock()
	}
	place, unknown = p.turnPlace(guildID, channelID)
	scope.kind = scopeOwn
	if channelID == "" {
		return place, scope, unknown
	}
	scope.channels = []string{channelID}
	if unknown != "" {
		return place, scope, unknown
	}
	scope.kind = scopeOpen
	if place.Private {
		scope.kind = scopePrivate
	}
	for _, id := range p.openChannels(p.guilds[guildID], guildID) {
		if id != "" && id != channelID {
			scope.channels = append(scope.channels, id)
		}
	}
	return place, scope, unknown
}

func (pg *placeGuild) markDeleted(channelID string) {
	if channelID == "" {
		return
	}
	if pg.deleted == nil {
		pg.deleted = map[string]struct{}{}
	}
	if _, exists := pg.deleted[channelID]; !exists && len(pg.deleted) >= maxPlaceChannels {
		return
	}
	pg.deleted[channelID] = struct{}{}
}

// drop removes a deleted channel or thread from the cache. The threads of a
// deleted channel go with it: Discord sends no THREAD_DELETE for them. The
// channels of a deleted category stay. p.mu is held.
func (pg *placeGuild) drop(channelID string) {
	if channelID == "" {
		return
	}
	delete(pg.channels, channelID)
	pg.markDeleted(channelID)
	for id, c := range pg.channels {
		if threadTypes[c.Type] && c.ParentID == channelID {
			delete(pg.channels, id)
			pg.markDeleted(id)
		}
	}
}

// markChannelDeleted records a REST-confirmed deletion of channelID in guildID.
func (p *Places) markChannelDeleted(guildID, channelID string) {
	if p == nil || guildID == "" || channelID == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if pg, ok := p.guilds[guildID]; ok {
		pg.drop(channelID)
	}
}

type channelState int

const (
	channelStateUnknown channelState = iota
	channelStateUncached
	channelStateDeleted
	channelStateOpen
	channelStatePrivate
)

// channelStateOf reports whether channelID is confirmed deleted, open, private,
// uncached in a live snapshot (for example an archived thread omitted by
// GUILD_CREATE), or unresolved. Uncached channels and channels with missing
// permission data never count as deleted without confirmation.
// invariant: HOME-2798-2
func (p *Places) channelStateOf(guildID, channelID string) channelState {
	if p == nil {
		return channelStateUnknown
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	if !p.live {
		return channelStateUnknown
	}
	pg, ok := p.guilds[guildID]
	if guildID == "" || !ok || !pg.sent {
		return channelStateUnknown
	}
	if _, gone := pg.deleted[channelID]; gone {
		return channelStateDeleted
	}
	c, ok := pg.channels[channelID]
	if !ok {
		return channelStateUncached
	}
	// A late event or AddThreads can cache a thread after its channel is gone.
	if _, gone := pg.deleted[c.ParentID]; gone && threadTypes[c.Type] {
		return channelStateDeleted
	}
	switch pg.readers(guildID, c) {
	case allMembers:
		return channelStateOpen
	case someMembers:
		return channelStatePrivate
	}
	return channelStateUnknown
}

// OpenScope returns what another server may recall of a server: only the channels
// and threads that every member can read. When the bridge does not know the
// permissions, the scope reads nothing, and unknown is the reason.
// invariant: HOME-2791-2
func (p *Places) OpenScope(guildID string) (scope RecallScope, unknown string) {
	scope.kind = scopeOpen
	if p == nil {
		return scope, unknownSession
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	pg, ok := p.guilds[guildID]
	switch {
	case !p.live:
		return scope, unknownSession
	case guildID == "" || !ok || !pg.sent:
		return scope, unknownServer
	case pg.everyone == "":
		return scope, unknownRoles
	}
	for _, id := range p.openChannels(pg, guildID) {
		if id != "" {
			scope.channels = append(scope.channels, id)
		}
	}
	return scope, ""
}

// OpenPostChannels returns the channels and public threads of a server that
// every member can read and that accept text messages. Without a live gateway
// session that has sent the server and its @everyone permissions, it returns
// none and the reason.
// invariant: HOME-2791-2
func (p *Places) OpenPostChannels(guildID string) (channels []Channel, unknown string) {
	if p == nil {
		return nil, unknownSession
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	pg, ok := p.guilds[guildID]
	switch {
	case !p.live:
		return nil, unknownSession
	case guildID == "" || !ok || !pg.sent:
		return nil, unknownServer
	case pg.everyone == "":
		return nil, unknownRoles
	}
	for _, c := range pg.channels {
		if c.ID != "" && historyChannelTypes[c.Type] && c.Type != privateThread && !p.hidden(c) && pg.open(guildID, c) {
			channels = append(channels, c.Channel)
		}
	}
	return channels, ""
}

// channelIn returns a channel of a server's cache. sent is whether the current
// gateway session sent the server, and known whether the server has the channel.
func (p *Places) channelIn(guildID, channelID string) (c Channel, sent, known bool) {
	if p == nil {
		return Channel{}, false, false
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	pg, ok := p.guilds[guildID]
	if !ok {
		return Channel{}, false, false
	}
	pc, known := pg.channels[channelID]
	return pc.Channel, pg.sent, known
}

// GuildNames is the public display name of one Discord server and its current
// channels (threads include their parent channel name as "parent / thread").
type GuildNames struct {
	Name     string            `json:"name,omitempty"`
	Channels map[string]string `json:"channels,omitempty"`
	// Open lists the channels that every member of the server can read, then
	// the threads in them, each from new to old. It is null when the bridge
	// does not know: before the gateway session has sent the server, and
	// without a session.
	Open []string `json:"open"`
}

// PlacesSnapshot is the read-only payload served by GET /places.
type PlacesSnapshot struct {
	Guilds map[string]GuildNames `json:"guilds"`
}

// Snapshot returns a copy of current guild and channel display names, and of
// which channels are open (no users, roles, or messages).
func (p *Places) Snapshot() PlacesSnapshot {
	out := PlacesSnapshot{Guilds: map[string]GuildNames{}}
	if p == nil {
		return out
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	for gid, pg := range p.guilds {
		chans := make(map[string]string, len(pg.channels))
		for cid, c := range pg.channels {
			if c.Name == "" || p.hidden(c) {
				continue
			}
			label := c.Name
			if c.ParentID != "" && threadTypes[c.Type] {
				if parent := pg.channels[c.ParentID].Name; parent != "" {
					label = parent + " / " + c.Name
				}
			}
			chans[cid] = label
		}
		names := GuildNames{Name: pg.server.Name, Channels: chans}
		if p.live && pg.sent && pg.everyone != "" {
			names.Open = p.openChannels(pg, gid)
		}
		out.Guilds[gid] = names
	}
	return out
}

// hidden reports a channel that Hidden keeps out of the lists.
// invariant: HOME-2862-1
func (p *Places) hidden(c placeChannel) bool { return p.Hidden != nil && p.Hidden(c.Channel) }

// openChannels lists the channels that every member can read, then the threads
// in them, each from new to old, without the hidden ones. p.mu is held.
func (p *Places) openChannels(pg *placeGuild, guildID string) []string {
	out := []string{}
	for id, c := range pg.channels {
		if !p.hidden(c) && pg.open(guildID, c) {
			out = append(out, id)
		}
	}
	thread := func(id string) int {
		if threadTypes[pg.channels[id].Type] {
			return 1
		}
		return 0
	}
	slices.SortFunc(out, func(a, b string) int {
		return cmp.Or(thread(a)-thread(b), len(b)-len(a), cmp.Compare(b, a))
	})
	return out
}

// ServeNames serves GET /places with the current guild and channel display
// names for in-cluster read-only viewers.
func (p *Places) ServeNames(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(p.Snapshot())
}
