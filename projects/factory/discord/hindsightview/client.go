// Package hindsightview serves a read-only web viewer of each allowlisted
// Discord server's Hindsight memory bank (discord-<server-id>) behind the
// edge at hindsight.jomcgi.dev/<server-id>/.
package hindsightview

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"
)

// ErrUnknownServer reports a path segment that is not an allowlisted server ID.
var ErrUnknownServer = errors.New("hindsightview: server is not allowlisted")

const maxResponseBytes = 8 << 20 // 8 MiB upper bound on any single Hindsight response.

// BankStats summarizes a server's Hindsight memory bank.
type BankStats struct {
	ServerID        string            `json:"server_id"`
	ServerName      string            `json:"server_name,omitempty"`
	BankID          string            `json:"bank_id"`
	TotalMemories   int               `json:"total_memories"`
	TotalDocuments  int               `json:"total_documents"`
	TotalEntities   int               `json:"total_entities"`
	NodesByFactType map[string]int    `json:"nodes_by_fact_type"`
	Channels        map[string]string `json:"channels,omitempty"`
	LastUpdated     string            `json:"last_updated,omitempty"`
	Empty           bool              `json:"empty"`
}

// Memory is one normalized memory unit returned to the viewer UI.
type Memory struct {
	ID         string   `json:"id"`
	Text       string   `json:"text"`
	Type       string   `json:"type"`
	State      string   `json:"state,omitempty"`
	Context    string   `json:"context,omitempty"`
	DocumentID string   `json:"document_id,omitempty"`
	ChannelID  string   `json:"channel_id,omitempty"`
	Date       string   `json:"date,omitempty"`
	CreatedAt  string   `json:"created_at,omitempty"`
	Tags       []string `json:"tags"`
	Entities   []string `json:"entities"`
	Remembered bool     `json:"remembered"`
	Score      *float64 `json:"score,omitempty"`
}

// MemoriesPage is a paginated list of memories.
type MemoriesPage struct {
	Items  []Memory `json:"items"`
	Total  int      `json:"total"`
	Limit  int      `json:"limit"`
	Offset int      `json:"offset"`
}

// Entity is one extracted entity in a server's bank.
type Entity struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Kind         string `json:"kind,omitempty"`
	MentionCount int    `json:"mention_count"`
	Description  string `json:"description,omitempty"`
	FirstSeen    string `json:"first_seen,omitempty"`
	LastSeen     string `json:"last_seen,omitempty"`
}

// EntitiesPage is a paginated list of entities.
type EntitiesPage struct {
	Items  []Entity `json:"items"`
	Total  int      `json:"total"`
	Limit  int      `json:"limit"`
	Offset int      `json:"offset"`
}

// Document is one ingested source document in a server's bank.
type Document struct {
	ID              string   `json:"id"`
	ChannelID       string   `json:"channel_id,omitempty"`
	Kind            string   `json:"kind"`
	MemoryUnitCount int      `json:"memory_unit_count"`
	Tags            []string `json:"tags"`
	CreatedAt       string   `json:"created_at,omitempty"`
	UpdatedAt       string   `json:"updated_at,omitempty"`
}

// DocumentsPage is a paginated list of documents.
type DocumentsPage struct {
	Items  []Document `json:"items"`
	Total  int        `json:"total"`
	Limit  int        `json:"limit"`
	Offset int        `json:"offset"`
}

// RecallResult is the response of a read-only semantic recall test.
type RecallResult struct {
	Query   string   `json:"query"`
	Results []Memory `json:"results"`
}

// MemoryQuery holds the allowlisted query parameters for ListMemories.
type MemoryQuery struct {
	Type       string
	Query      string
	DocumentID string
	EntityID   string
	// Channel is the one channel to show. Empty shows each channel of the scope.
	Channel string
	Limit   int
	Offset  int
}

// Scope is the part of a server's bank that a page shows. The zero Scope shows
// nothing.
// invariant: HOME-2580-1
type Scope struct {
	// All shows the whole bank.
	All bool
	// Channels are the channels to show when All is false.
	Channels []string
}

// maxScopeTags bounds the channels in one URL. HTTP servers commonly refuse a
// request line and headers of more than 16 KiB.
const maxScopeTags = 400

// tags are the memory tags of the scope's channels.
func (s Scope) tags(limit int) []string {
	out := make([]string, 0, len(s.Channels))
	for _, id := range s.Channels[:min(len(s.Channels), limit)] {
		out = append(out, "channel:"+id)
	}
	return out
}

// channel is the scope that a list reads for one channel of s. It takes the ID of
// a member's channel from s, and only from the channels that a list of s reads.
// Each other channel gives the zero Scope, which sends no request. So one that is
// private and one that does not exist have the same answer.
// invariant: HOME-2580-1
func (s Scope) channel(id string) Scope {
	if s.All {
		return Scope{Channels: []string{id}}
	}
	listed := s.Channels[:min(len(s.Channels), maxScopeTags)]
	if i := slices.Index(listed, id); i >= 0 {
		return Scope{Channels: listed[i : i+1]}
	}
	return Scope{}
}

// shows reports whether an item with these tags is in the scope: it has a
// channel, and no channel outside the scope.
func (s Scope) shows(tags []string) bool {
	if s.All {
		return true
	}
	shown := false
	for _, t := range tags {
		if id, ok := strings.CutPrefix(t, "channel:"); ok {
			if !slices.Contains(s.Channels, id) {
				return false
			}
			shown = true
		}
	}
	return shown
}

// memory is r without what can come from outside the scope. Hindsight gives two
// similar entities one name, which can be from another channel.
func (s Scope) memory(r rawMemory) Memory {
	m := r.normalize()
	if !s.All {
		m.Entities = []string{}
	}
	return m
}

// Store is the read-only backend used by Handler. Each read returns only what
// its scope shows.
type Store interface {
	Allowed(server string) bool
	AllowedServers() []string
	ServerName(server string) string
	Stats(ctx context.Context, server string, scope Scope) (BankStats, error)
	ListMemories(ctx context.Context, server string, scope Scope, q MemoryQuery) (MemoriesPage, error)
	ListEntities(ctx context.Context, server string, scope Scope, limit, offset int) (EntitiesPage, error)
	ListDocuments(ctx context.Context, server string, scope Scope, limit, offset int) (DocumentsPage, error)
	Recall(ctx context.Context, server string, scope Scope, query string, maxTokens int) (RecallResult, error)
}

// Client calls hindsight-discord's read-only REST endpoints for allowlisted
// Discord servers. It never calls bank creation, retain, or delete endpoints.
type Client struct {
	BaseURL string
	Key     func() (string, error)
	// Servers maps each allowlisted Discord guild ID to an optional display
	// label (empty string means display the server ID).
	Servers map[string]string
	HTTP    *http.Client
}

// ValidServerID reports whether s is a non-empty ASCII digit string
// (Discord snowflake).
func ValidServerID(s string) bool {
	if s == "" || len(s) > 32 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// BankID returns the Hindsight bank ID for a validated Discord server ID.
func BankID(server string) string { return "discord-" + server }

// Allowed reports whether server is a valid, allowlisted guild ID.
func (c *Client) Allowed(server string) bool {
	if !ValidServerID(server) {
		return false
	}
	_, ok := c.Servers[server]
	return ok
}

// AllowedServers returns all allowlisted, valid server IDs in sorted order.
func (c *Client) AllowedServers() []string {
	out := make([]string, 0, len(c.Servers))
	for id := range c.Servers {
		if ValidServerID(id) {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

// ServerName returns the optional display label for server.
func (c *Client) ServerName(server string) string {
	return c.Servers[server]
}

// StatusError is a non-2xx Hindsight response. The viewer logs it, so it has
// neither the query nor the body, which can repeat what a person searched for.
type StatusError struct {
	Method string
	Path   string
	Status int
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("hindsight: %s %s: HTTP %d", e.Method, e.Path, e.Status)
}

func isNotFound(err error) bool {
	var se *StatusError
	return errors.As(err, &se) && se.Status == http.StatusNotFound
}

func (c *Client) call(ctx context.Context, method, reqPath string, in any) ([]byte, error) {
	if c.Key == nil {
		return nil, errors.New("hindsight: key function is nil")
	}
	key, err := c.Key()
	if err != nil {
		return nil, fmt.Errorf("hindsight: tenant key: %w", err)
	}
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(data)
	}
	base := strings.TrimRight(c.BaseURL, "/")
	req, err := http.NewRequestWithContext(ctx, method, base+reqPath, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	path, _, _ := strings.Cut(reqPath, "?")
	resp, err := hc.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // Without the URL, which has the query.
		}
		return nil, fmt.Errorf("hindsight: %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, &StatusError{Method: method, Path: path, Status: resp.StatusCode}
	}
	return data, nil
}

// list reads one of the bank's lists. Hindsight reads the whole bank when a
// request has no tags, so a scope without channels sends no request.
func (c *Client) list(ctx context.Context, server, list string, scope Scope, params url.Values) ([]byte, error) {
	if !scope.All {
		tags := scope.tags(maxScopeTags)
		if len(tags) == 0 {
			return []byte("{}"), nil
		}
		params["tags"] = tags
		params.Set("tags_match", "any_strict")
	}
	return c.call(ctx, http.MethodGet, "/v1/default/banks/"+BankID(server)+"/"+list+"?"+params.Encode(), nil)
}

// scopedStats counts what a scope shows. Hindsight's own statistics are for
// the whole bank.
func (c *Client) scopedStats(ctx context.Context, server string, scope Scope) (BankStats, error) {
	stats := BankStats{ServerID: server, ServerName: c.ServerName(server), BankID: BankID(server)}
	types := []string{"world", "experience", "observation"}
	counts := make([]int, len(types))
	g, ctx := errgroup.WithContext(ctx)
	for i, typ := range types {
		g.Go(func() error {
			page, err := c.ListMemories(ctx, server, scope, MemoryQuery{Type: typ, Limit: 1})
			counts[i] = page.Total
			return err
		})
	}
	g.Go(func() error {
		page, err := c.ListDocuments(ctx, server, scope, 1, 0)
		stats.TotalDocuments = page.Total
		if len(page.Items) > 0 {
			stats.LastUpdated = page.Items[0].UpdatedAt
		}
		return err
	})
	if err := g.Wait(); err != nil {
		return BankStats{}, err
	}
	stats.NodesByFactType = map[string]int{}
	for i, typ := range types {
		stats.NodesByFactType[typ] = counts[i]
		stats.TotalMemories += counts[i]
	}
	stats.Empty = stats.TotalMemories == 0 && stats.TotalDocuments == 0
	return stats, nil
}

// Stats returns bank summary statistics. A 404 from Hindsight means the server
// bank has no stored memories yet and returns an empty stats struct.
func (c *Client) Stats(ctx context.Context, server string, scope Scope) (BankStats, error) {
	if !c.Allowed(server) {
		return BankStats{}, ErrUnknownServer
	}
	if !scope.All {
		return c.scopedStats(ctx, server, scope)
	}
	bank := BankID(server)
	empty := BankStats{
		ServerID:        server,
		ServerName:      c.ServerName(server),
		BankID:          bank,
		NodesByFactType: map[string]int{"world": 0, "experience": 0, "observation": 0},
		Empty:           true,
	}
	data, err := c.call(ctx, http.MethodGet, "/v1/default/banks/"+bank+"/stats", nil)
	if err != nil {
		if isNotFound(err) {
			return empty, nil
		}
		return BankStats{}, err
	}
	var raw struct {
		TotalNodes        int            `json:"total_nodes"`
		MemoryCount       int            `json:"memory_count"`
		TotalMemories     int            `json:"total_memories"`
		TotalDocuments    int            `json:"total_documents"`
		DocumentCount     int            `json:"document_count"`
		TotalEntities     int            `json:"total_entities"`
		EntityCount       int            `json:"entity_count"`
		NodesByFactType   map[string]int `json:"nodes_by_fact_type"`
		LastMemoryWriteAt string         `json:"last_memory_write_at"`
		UpdatedAt         string         `json:"updated_at"`
		LastUpdated       string         `json:"last_updated"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return BankStats{}, fmt.Errorf("hindsight: decode stats: %w", err)
	}
	byType := map[string]int{
		"world":       0,
		"experience":  0,
		"observation": 0,
	}
	sumByType := 0
	for k, v := range raw.NodesByFactType {
		byType[k] = v
		sumByType += v
	}
	totalMem := firstPositive(raw.TotalNodes, raw.MemoryCount, raw.TotalMemories, sumByType)
	totalDoc := firstPositive(raw.TotalDocuments, raw.DocumentCount)
	totalEnt := firstPositive(raw.TotalEntities, raw.EntityCount)
	lastUpdated := firstNonEmpty(raw.LastMemoryWriteAt, raw.UpdatedAt, raw.LastUpdated)
	return BankStats{
		ServerID:        server,
		ServerName:      c.ServerName(server),
		BankID:          bank,
		TotalMemories:   totalMem,
		TotalDocuments:  totalDoc,
		TotalEntities:   totalEnt,
		NodesByFactType: byType,
		LastUpdated:     lastUpdated,
		Empty:           totalMem == 0 && totalDoc == 0,
	}, nil
}

// ListMemories queries Hindsight's /memories/list endpoint for the server's bank.
func (c *Client) ListMemories(ctx context.Context, server string, scope Scope, q MemoryQuery) (MemoriesPage, error) {
	if !c.Allowed(server) {
		return MemoriesPage{}, ErrUnknownServer
	}
	limit := clamp(q.Limit, 1, 200, 50)
	offset := clamp(q.Offset, 0, 10000, 0)
	params := url.Values{}
	params.Set("limit", strconv.Itoa(limit))
	params.Set("offset", strconv.Itoa(offset))
	if q.Type != "" {
		params.Set("type", q.Type)
	}
	if q.Query != "" {
		params.Set("q", q.Query)
	}
	if q.DocumentID != "" {
		params.Set("document_id", q.DocumentID)
	}
	if q.EntityID != "" && scope.All {
		params.Set("entity_id", q.EntityID)
	}
	read := scope
	if q.Channel != "" {
		read = scope.channel(q.Channel)
	}
	data, err := c.list(ctx, server, "memories/list", read, params)
	if err != nil {
		if isNotFound(err) {
			return MemoriesPage{Items: []Memory{}, Total: 0, Limit: limit, Offset: offset}, nil
		}
		return MemoriesPage{}, err
	}
	var raw struct {
		Items  []rawMemory `json:"items"`
		Total  int         `json:"total"`
		Limit  int         `json:"limit"`
		Offset int         `json:"offset"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		var bare []rawMemory
		if err2 := json.Unmarshal(data, &bare); err2 != nil {
			return MemoriesPage{}, fmt.Errorf("hindsight: decode memories: %w", err)
		}
		raw.Items = bare
		raw.Total = len(bare)
	}
	items := make([]Memory, 0, len(raw.Items))
	for _, r := range raw.Items {
		// The whole scope decides, because a memory can have two channels.
		if !scope.shows(r.Tags) {
			continue
		}
		m := scope.memory(r)
		if q.Channel != "" {
			if !slices.Contains(r.Tags, "channel:"+q.Channel) {
				continue
			}
			m.ChannelID = q.Channel
		}
		items = append(items, m)
	}
	total := raw.Total
	if total == 0 && len(items) > 0 {
		total = offset + len(items)
	}
	return MemoriesPage{
		Items:  items,
		Total:  total,
		Limit:  limit,
		Offset: offset,
	}, nil
}

// ListEntities queries Hindsight's /entities endpoint for the server's bank. The
// name of an entity can come from any channel, so only the whole bank has them.
func (c *Client) ListEntities(ctx context.Context, server string, scope Scope, limit, offset int) (EntitiesPage, error) {
	if !c.Allowed(server) {
		return EntitiesPage{}, ErrUnknownServer
	}
	limit = clamp(limit, 1, 200, 100)
	offset = clamp(offset, 0, 10000, 0)
	if !scope.All {
		return EntitiesPage{Items: []Entity{}, Limit: limit, Offset: offset}, nil
	}
	params := url.Values{}
	params.Set("limit", strconv.Itoa(limit))
	params.Set("offset", strconv.Itoa(offset))
	data, err := c.list(ctx, server, "entities", scope, params)
	if err != nil {
		if isNotFound(err) {
			return EntitiesPage{Items: []Entity{}, Total: 0, Limit: limit, Offset: offset}, nil
		}
		return EntitiesPage{}, err
	}
	var raw struct {
		Items    []rawEntity `json:"items"`
		Entities []rawEntity `json:"entities"`
		Total    int         `json:"total"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		var bare []rawEntity
		if err2 := json.Unmarshal(data, &bare); err2 != nil {
			return EntitiesPage{}, fmt.Errorf("hindsight: decode entities: %w", err)
		}
		raw.Items = bare
		raw.Total = len(bare)
	}
	src := raw.Items
	if len(src) == 0 && len(raw.Entities) > 0 {
		src = raw.Entities
	}
	items := make([]Entity, 0, len(src))
	for _, r := range src {
		items = append(items, Entity{
			ID:           r.ID,
			Name:         firstNonEmpty(r.CanonicalName, r.Name, r.ID),
			Kind:         firstNonEmpty(r.Type, r.Kind),
			MentionCount: firstPositive(r.MentionCount, r.Count),
			Description:  firstNonEmpty(r.Description, r.Summary),
			FirstSeen:    r.FirstSeen,
			LastSeen:     r.LastSeen,
		})
	}
	total := raw.Total
	if total == 0 && len(items) > 0 {
		total = offset + len(items)
	}
	return EntitiesPage{
		Items:  items,
		Total:  total,
		Limit:  limit,
		Offset: offset,
	}, nil
}

// ListDocuments queries Hindsight's /documents endpoint for the server's bank.
func (c *Client) ListDocuments(ctx context.Context, server string, scope Scope, limit, offset int) (DocumentsPage, error) {
	if !c.Allowed(server) {
		return DocumentsPage{}, ErrUnknownServer
	}
	limit = clamp(limit, 1, 200, 50)
	offset = clamp(offset, 0, 10000, 0)
	params := url.Values{}
	params.Set("limit", strconv.Itoa(limit))
	params.Set("offset", strconv.Itoa(offset))
	data, err := c.list(ctx, server, "documents", scope, params)
	if err != nil {
		if isNotFound(err) {
			return DocumentsPage{Items: []Document{}, Total: 0, Limit: limit, Offset: offset}, nil
		}
		return DocumentsPage{}, err
	}
	var raw struct {
		Items     []rawDocument `json:"items"`
		Documents []rawDocument `json:"documents"`
		Total     int           `json:"total"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		var bare []rawDocument
		if err2 := json.Unmarshal(data, &bare); err2 != nil {
			return DocumentsPage{}, fmt.Errorf("hindsight: decode documents: %w", err)
		}
		raw.Items = bare
		raw.Total = len(bare)
	}
	src := raw.Items
	if len(src) == 0 && len(raw.Documents) > 0 {
		src = raw.Documents
	}
	items := make([]Document, 0, len(src))
	for _, r := range src {
		if !scope.shows(r.Tags) {
			continue
		}
		tags := nonNilSlice(r.Tags)
		ch := extractChannelID(tags, r.ID)
		kind := classifyDocument(r.ID, tags)
		items = append(items, Document{
			ID:              r.ID,
			ChannelID:       ch,
			Kind:            kind,
			MemoryUnitCount: firstPositive(r.MemoryUnitCount, r.FactCount),
			Tags:            tags,
			CreatedAt:       r.CreatedAt,
			UpdatedAt:       firstNonEmpty(r.UpdatedAt, r.CreatedAt),
		})
	}
	total := raw.Total
	if total == 0 && len(items) > 0 {
		total = offset + len(items)
	}
	return DocumentsPage{
		Items:  items,
		Total:  total,
		Limit:  limit,
		Offset: offset,
	}, nil
}

// Recall calls Hindsight's read-only /memories/recall endpoint to show what a
// recall of the scope finds for query. The scope of Bosun's own recall follows
// the channel of its turn (Places.turnScope in the bridge).
func (c *Client) Recall(ctx context.Context, server string, scope Scope, query string, maxTokens int) (RecallResult, error) {
	if !c.Allowed(server) {
		return RecallResult{}, ErrUnknownServer
	}
	if maxTokens <= 0 {
		maxTokens = 4096
	}
	body := map[string]any{
		"query":      query,
		"max_tokens": maxTokens,
	}
	if !scope.All {
		tags := scope.tags(len(scope.Channels))
		if len(tags) == 0 {
			return RecallResult{Query: query, Results: []Memory{}}, nil
		}
		body["tags"], body["tags_match"] = tags, "any_strict"
	}
	data, err := c.call(ctx, http.MethodPost, "/v1/default/banks/"+BankID(server)+"/memories/recall", body)
	if err != nil {
		if isNotFound(err) {
			return RecallResult{Query: query, Results: []Memory{}}, nil
		}
		return RecallResult{}, err
	}
	var raw struct {
		Results []rawMemory `json:"results"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return RecallResult{}, fmt.Errorf("hindsight: decode recall: %w", err)
	}
	results := make([]Memory, 0, len(raw.Results))
	for _, r := range raw.Results {
		if scope.shows(r.Tags) {
			results = append(results, scope.memory(r))
		}
	}
	return RecallResult{Query: query, Results: results}, nil
}

type rawMemory struct {
	ID            string          `json:"id"`
	Text          string          `json:"text"`
	Content       string          `json:"content"`
	FactType      string          `json:"fact_type"`
	Type          string          `json:"type"`
	State         string          `json:"state"`
	Context       string          `json:"context"`
	DocumentID    string          `json:"document_id"`
	Date          string          `json:"date"`
	OccurredStart string          `json:"occurred_start"`
	MentionedAt   string          `json:"mentioned_at"`
	CreatedAt     string          `json:"created_at"`
	Timestamp     string          `json:"timestamp"`
	Tags          []string        `json:"tags"`
	Entities      json.RawMessage `json:"entities"`
	Score         *float64        `json:"score"`
}

func (r rawMemory) normalize() Memory {
	tags := nonNilSlice(r.Tags)
	entities := parseEntityNames(r.Entities)
	typ := firstNonEmpty(r.FactType, r.Type, "world")
	date := firstNonEmpty(r.Date, r.OccurredStart, r.MentionedAt, r.CreatedAt, r.Timestamp)
	remembered := isRemembered(tags, r.DocumentID)
	ch := extractChannelID(tags, r.DocumentID)
	return Memory{
		ID:         r.ID,
		Text:       firstNonEmpty(r.Text, r.Content),
		Type:       typ,
		State:      r.State,
		Context:    r.Context,
		DocumentID: r.DocumentID,
		ChannelID:  ch,
		Date:       date,
		CreatedAt:  r.CreatedAt,
		Tags:       tags,
		Entities:   entities,
		Remembered: remembered,
		Score:      r.Score,
	}
}

type rawEntity struct {
	ID            string `json:"id"`
	CanonicalName string `json:"canonical_name"`
	Name          string `json:"name"`
	Type          string `json:"type"`
	Kind          string `json:"kind"`
	MentionCount  int    `json:"mention_count"`
	Count         int    `json:"count"`
	Description   string `json:"description"`
	Summary       string `json:"summary"`
	FirstSeen     string `json:"first_seen"`
	LastSeen      string `json:"last_seen"`
}

type rawDocument struct {
	ID              string   `json:"id"`
	MemoryUnitCount int      `json:"memory_unit_count"`
	FactCount       int      `json:"fact_count"`
	Tags            []string `json:"tags"`
	CreatedAt       string   `json:"created_at"`
	UpdatedAt       string   `json:"updated_at"`
}

// parseEntityNames accepts either ["Alice", "Bob"] or [{"canonical_name":"Alice"}].
func parseEntityNames(raw json.RawMessage) []string {
	if len(raw) == 0 || string(raw) == "null" {
		return []string{}
	}
	var names []string
	if err := json.Unmarshal(raw, &names); err == nil {
		return nonNilSlice(names)
	}
	var objs []struct {
		CanonicalName string `json:"canonical_name"`
		Name          string `json:"name"`
	}
	if err := json.Unmarshal(raw, &objs); err == nil {
		out := make([]string, 0, len(objs))
		for _, o := range objs {
			if n := firstNonEmpty(o.CanonicalName, o.Name); n != "" {
				out = append(out, n)
			}
		}
		return out
	}
	return []string{}
}

func isRemembered(tags []string, docID string) bool {
	for _, t := range tags {
		if t == "kind:remembered" {
			return true
		}
	}
	return strings.Contains(docID, ":remembered:")
}

func extractChannelID(tags []string, docID string) string {
	for _, t := range tags {
		if ch, ok := strings.CutPrefix(t, "channel:"); ok && ch != "" {
			return ch
		}
	}
	if rest, ok := strings.CutPrefix(docID, "discord:"); ok {
		if ch, _, found := strings.Cut(rest, ":"); found && ch != "" {
			return ch
		}
	}
	return ""
}

func classifyDocument(docID string, tags []string) string {
	if isRemembered(tags, docID) {
		return "Remembered"
	}
	if strings.HasPrefix(docID, "discord:") {
		return "Daily log"
	}
	return "Document"
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func firstPositive(vals ...int) int {
	for _, v := range vals {
		if v > 0 {
			return v
		}
	}
	return 0
}

func nonNilSlice(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func clamp(v, lo, hi, def int) int {
	if v == 0 && lo > 0 {
		return def
	}
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
