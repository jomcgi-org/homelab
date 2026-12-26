package hindsightview

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// CSP is the viewer's Content-Security-Policy. Scripts, styles and fetch calls
// stay on this host; no inline scripts or inline styles run. The edge sets the
// same header (hindsight-route.yaml).
const CSP = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; font-src 'self'; connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"

const (
	// GroupsHeader is populated by Envoy Gateway's JWT claimToHeaders on the
	// root index route from the verified Authentik edge_groups claim.
	GroupsHeader = "X-Hindsight-Groups"
	adminGroup   = "authentik Admins"

	maxQueryBytes = 200
	maxParamBytes = 200
	defaultTokens = 4096
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

var pages = template.Must(template.New("").Funcs(template.FuncMap{"number": number}).ParseFS(templateFS, "templates/*.html"))

// Options configures a Handler.
type Options struct {
	// RecallRPM limits /api/recall per server (requests per minute). Zero uses 10.
	RecallRPM int
	// RecallBurst sets the token bucket burst for /api/recall. Zero uses 5.
	RecallBurst int
	// RecallMaxTokens bounds the token budget passed to Hindsight recall. Zero uses 4096.
	RecallMaxTokens int
	// Places resolves live Discord server and channel display names. Optional.
	Places PlacesProvider
	// Now overrides the clock in tests.
	Now func() time.Time
}

// Handler serves the read-only Hindsight memory viewer. The Discord server ID
// comes only from the path and must be allowlisted.
//
// /<server>/ is the members' view. It shows only the channels that every member
// of the server can read. /admin/<server>/ is the admins' view of the whole
// bank. The edge decides who reaches each path (hindsight-route.yaml).
type Handler struct {
	Store           Store
	Places          PlacesProvider
	Log             *slog.Logger
	recallMaxTokens int
	limiter         *rateLimiter
	now             func() time.Time
	mux             *http.ServeMux
}

// NewHandler wires the viewer routes.
func NewHandler(store Store, log *slog.Logger, opts Options) *Handler {
	if log == nil {
		log = slog.Default()
	}
	maxTokens := opts.RecallMaxTokens
	if maxTokens <= 0 {
		maxTokens = defaultTokens
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	h := &Handler{
		Store:           store,
		Places:          opts.Places,
		Log:             log,
		recallMaxTokens: maxTokens,
		limiter:         newRateLimiter(opts.RecallRPM, opts.RecallBurst, opts.Now),
		now:             now,
		mux:             http.NewServeMux(),
	}
	static, _ := fs.Sub(staticFS, "static")
	files := http.FileServerFS(static)

	h.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	h.mux.HandleFunc("GET /{$}", h.serveRoot)
	h.mux.HandleFunc("GET /_static/{file}", func(w http.ResponseWriter, r *http.Request) {
		file := r.PathValue("file")
		if file == "" || strings.Contains(file, "/") || strings.Contains(file, "..") {
			notFound(w)
			return
		}
		r2 := r.Clone(r.Context())
		r2.URL.Path = "/" + file
		w.Header().Set("Cache-Control", "public, max-age=300")
		files.ServeHTTP(w, r2)
	})
	for _, admin := range []bool{false, true} {
		base := "GET " + basePath("{server}", admin)
		h.mux.HandleFunc(base, h.withServer(func(w http.ResponseWriter, r *http.Request, server string) {
			http.Redirect(w, r, basePath(server, admin)+"/", http.StatusFound)
		}))
		h.mux.HandleFunc(base+"/{$}", h.withServer(func(w http.ResponseWriter, r *http.Request, server string) {
			h.serveIndex(w, r, server, admin)
		}))
		h.mux.HandleFunc(base+"/_static/{file}", h.withServer(func(w http.ResponseWriter, r *http.Request, _ string) {
			file := r.PathValue("file")
			if file == "" || strings.Contains(file, "/") || strings.Contains(file, "..") {
				notFound(w)
				return
			}
			r2 := r.Clone(r.Context())
			r2.URL.Path = "/" + file
			w.Header().Set("Cache-Control", "public, max-age=300")
			files.ServeHTTP(w, r2)
		}))
		h.mux.HandleFunc(base+"/api/stats", h.withScope(admin, h.apiStats))
		h.mux.HandleFunc(base+"/api/memories", h.withScope(admin, h.apiMemories))
		h.mux.HandleFunc(base+"/api/entities", h.withScope(admin, h.apiEntities))
		h.mux.HandleFunc(base+"/api/documents", h.withScope(admin, h.apiDocuments))
		h.mux.HandleFunc(base+"/api/recall", h.withScope(admin, h.apiRecall))
	}
	h.mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { notFound(w) })
	return h
}

// ServeHTTP sets security headers on every response and rejects non-read
// HTTP methods before routing.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	hd := w.Header()
	hd.Set("Content-Security-Policy", CSP)
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("Referrer-Policy", "no-referrer")
	hd.Set("Cross-Origin-Resource-Policy", "same-origin")
	hd.Set("X-Frame-Options", "DENY")
	hd.Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		hd.Set("Allow", "GET, HEAD")
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if strings.Contains(r.URL.Path, "..") {
		notFound(w)
		return
	}
	h.mux.ServeHTTP(w, r)
}

func (h *Handler) withServer(next func(http.ResponseWriter, *http.Request, string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		server := r.PathValue("server")
		if !h.Store.Allowed(server) {
			notFound(w)
			return
		}
		next(w, r, server)
	}
}

// basePath is where the members' or the admins' view of a server starts.
func basePath(server string, admin bool) string {
	if admin {
		return "/admin/" + server
	}
	return "/" + server
}

// errNoOpenChannels is a server whose open channels the viewer does not know.
var errNoOpenChannels = errors.New("hindsightview: the open channels are not known")

// scope is what the members' or the admins' view of a server shows.
// invariant: HOME-2580-1
func (h *Handler) scope(ctx context.Context, server string, admin bool) (Scope, error) {
	if admin {
		return Scope{All: true}, nil
	}
	if h.Places != nil {
		if open := h.Places.Guild(ctx, server).Open; open != nil {
			return Scope{Channels: open}, nil
		}
	}
	return Scope{}, errNoOpenChannels
}

func (h *Handler) withScope(admin bool, next func(http.ResponseWriter, *http.Request, string, Scope)) http.HandlerFunc {
	return h.withServer(func(w http.ResponseWriter, r *http.Request, server string) {
		scope, err := h.scope(r.Context(), server, admin)
		if err != nil {
			h.Log.Warn("no page for a member", "server", server, "err", err)
			writeJSONError(w, http.StatusServiceUnavailable, "the server's channel list is not available; try again shortly")
			return
		}
		next(w, r, server, scope)
	})
}

type rootServerCard struct {
	Path          string
	ServerName    string
	TotalMemories int
	LastChange    string
	Empty         bool
	StatsErr      bool
}

type rootData struct {
	IsAdmin bool
	Servers []rootServerCard
	ReadAt  string
}

// visibleServers returns the subset of allowlisted servers that groups may
// list on the root index page, plus whether the caller is an admin.
func (h *Handler) visibleServers(groupsHeader string) ([]string, bool) {
	all := h.Store.AllowedServers()
	if strings.TrimSpace(groupsHeader) == "" {
		return nil, false
	}
	allowedSet := make(map[string]bool, len(all))
	for _, id := range all {
		allowedSet[id] = true
	}
	isAdmin := false
	matched := make(map[string]bool)
	for _, raw := range strings.Split(groupsHeader, ",") {
		g := strings.TrimSpace(raw)
		if g == "" {
			continue
		}
		if g == adminGroup {
			isAdmin = true
			continue
		}
		if id, ok := strings.CutPrefix(g, "discord-"); ok && allowedSet[id] {
			matched[id] = true
		}
	}
	if isAdmin {
		return all, true
	}
	out := make([]string, 0, len(matched))
	for _, id := range all {
		if matched[id] {
			out = append(out, id)
		}
	}
	return out, false
}

// number writes a count with a comma at each thousand.
func number(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// dayOf is the day in UTC of a time from the store, or "" for a text that is
// no time. A day of another year than now has its year.
func dayOf(raw string, now time.Time) string {
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05"} {
		if at, err := time.Parse(layout, raw); err == nil {
			if at = at.UTC(); at.Year() != now.UTC().Year() {
				return at.Format("2 January 2006")
			}
			return at.Format("2 January")
		}
	}
	return ""
}

func (h *Handler) resolveServerName(ctx context.Context, server string) (string, map[string]string) {
	var live GuildNames
	if h.Places != nil {
		live = h.Places.Guild(ctx, server)
	}
	name := firstNonEmpty(live.Name, h.Store.ServerName(server), "Server "+server)
	return name, live.Channels
}

func (h *Handler) serveRoot(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Vary", GroupsHeader)
	servers, isAdmin := h.visibleServers(r.Header.Get(GroupsHeader))
	cards := make([]rootServerCard, len(servers))

	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()

	var wg sync.WaitGroup
	for i, id := range servers {
		name, _ := h.resolveServerName(ctx, id)
		cards[i] = rootServerCard{
			Path:       basePath(id, isAdmin) + "/",
			ServerName: name,
		}
		wg.Add(1)
		go func(idx int, serverID string) {
			defer wg.Done()
			scope, err := h.scope(ctx, serverID, isAdmin)
			var stats BankStats
			if err == nil {
				stats, err = h.Store.Stats(ctx, serverID, scope)
			}
			if err != nil {
				h.Log.Warn("root index stats failed", "server", serverID, "err", err)
				cards[idx].StatsErr = true
				return
			}
			cards[idx].TotalMemories = stats.TotalMemories
			cards[idx].LastChange = dayOf(stats.LastUpdated, h.now())
			cards[idx].Empty = stats.Empty
		}(i, id)
	}
	wg.Wait()

	if err := pages.ExecuteTemplate(w, "root.html", rootData{IsAdmin: isAdmin, Servers: cards, ReadAt: h.now().UTC().Format("2 January, 15:04 UTC")}); err != nil {
		h.Log.Error("render root", "err", err)
	}
}

type indexData struct {
	Server     string
	ServerName string
	BankID     string
	Base       string
	Admin      bool
	// Channels says which channels the page shows, and From says it in a
	// sentence with their number.
	Channels, From string
	// Partial is a page whose lists do not have all its channels.
	Partial bool
}

func (h *Handler) serveIndex(w http.ResponseWriter, r *http.Request, server string, admin bool) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	name, _ := h.resolveServerName(r.Context(), server)
	data := indexData{
		Server:     server,
		ServerName: name,
		BankID:     BankID(server),
		Base:       basePath(server, admin),
		Admin:      admin,
		Channels:   "All channels",
		From:       "all channels",
	}
	if !admin {
		data.Channels = "Channels that every member can read"
		data.From = "the channels that every member can read"
		scope, _ := h.scope(r.Context(), server, false)
		switch n := len(scope.Channels); {
		case n > maxScopeTags:
			data.Partial = true
			data.Channels += fmt.Sprintf(" (%d of %d)", maxScopeTags, n)
			data.From = fmt.Sprintf("%d of %s channels and threads that every member can read", maxScopeTags, number(n))
		case n > 1:
			data.From = number(n) + " channels and threads that every member can read"
		case n == 1:
			data.From = "1 channel that every member can read"
		}
	}
	if err := pages.ExecuteTemplate(w, "index.html", data); err != nil {
		h.Log.Error("render index", "server", server, "err", err)
	}
}

func (h *Handler) apiStats(w http.ResponseWriter, r *http.Request, server string, scope Scope) {
	stats, err := h.Store.Stats(r.Context(), server, scope)
	if err != nil {
		h.handleStoreError(w, "stats", server, err)
		return
	}
	name, channels := h.resolveServerName(r.Context(), server)
	stats.ServerName = name
	maps.DeleteFunc(channels, func(id, _ string) bool { return !scope.shows([]string{"channel:" + id}) })
	if len(channels) > 0 {
		stats.Channels = channels
	}
	writeJSON(w, http.StatusOK, stats)
}

func (h *Handler) apiMemories(w http.ResponseWriter, r *http.Request, server string, scope Scope) {
	qv := r.URL.Query()
	typ := strings.TrimSpace(qv.Get("type"))
	switch typ {
	case "", "world", "experience", "observation":
	default:
		writeJSONError(w, http.StatusBadRequest, "invalid type filter")
		return
	}
	limit, ok := parseBoundedInt(qv.Get("limit"), 1, 200, 50)
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "invalid limit")
		return
	}
	offset, ok := parseBoundedInt(qv.Get("offset"), 0, 10000, 0)
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "invalid offset")
		return
	}
	channel := qv.Get("channel")
	if channel != "" && !validChannelID(channel) {
		writeJSONError(w, http.StatusBadRequest, "invalid channel filter")
		return
	}
	mq := MemoryQuery{
		Type:       typ,
		Query:      trimUTF8(qv.Get("q"), maxQueryBytes),
		DocumentID: trimUTF8(qv.Get("document_id"), maxParamBytes),
		EntityID:   trimUTF8(qv.Get("entity_id"), maxParamBytes),
		Channel:    channel,
		Limit:      limit,
		Offset:     offset,
	}
	page, err := h.Store.ListMemories(r.Context(), server, scope, mq)
	if err != nil {
		h.handleStoreError(w, "memories", server, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func (h *Handler) apiEntities(w http.ResponseWriter, r *http.Request, server string, scope Scope) {
	qv := r.URL.Query()
	limit, ok := parseBoundedInt(qv.Get("limit"), 1, 200, 100)
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "invalid limit")
		return
	}
	offset, ok := parseBoundedInt(qv.Get("offset"), 0, 10000, 0)
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "invalid offset")
		return
	}
	page, err := h.Store.ListEntities(r.Context(), server, scope, limit, offset)
	if err != nil {
		h.handleStoreError(w, "entities", server, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func (h *Handler) apiDocuments(w http.ResponseWriter, r *http.Request, server string, scope Scope) {
	qv := r.URL.Query()
	limit, ok := parseBoundedInt(qv.Get("limit"), 1, 200, 50)
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "invalid limit")
		return
	}
	offset, ok := parseBoundedInt(qv.Get("offset"), 0, 10000, 0)
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "invalid offset")
		return
	}
	page, err := h.Store.ListDocuments(r.Context(), server, scope, limit, offset)
	if err != nil {
		h.handleStoreError(w, "documents", server, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func (h *Handler) apiRecall(w http.ResponseWriter, r *http.Request, server string, scope Scope) {
	q := trimUTF8(r.URL.Query().Get("q"), maxQueryBytes)
	if q == "" {
		writeJSONError(w, http.StatusBadRequest, "q is required")
		return
	}
	if ok, retryAfter := h.limiter.Allow(server); !ok {
		secs := max(1, int(math.Ceil(retryAfter.Seconds())))
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		writeJSONError(w, http.StatusTooManyRequests, "recall rate limit reached; try again shortly")
		return
	}
	res, err := h.Store.Recall(r.Context(), server, scope, q, h.recallMaxTokens)
	if err != nil {
		h.handleStoreError(w, "recall", server, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *Handler) handleStoreError(w http.ResponseWriter, op, server string, err error) {
	if errors.Is(err, ErrUnknownServer) {
		notFound(w)
		return
	}
	h.Log.Error("hindsight request failed", "op", op, "server", server, "err", err)
	writeJSONError(w, http.StatusBadGateway, "memory service is unavailable")
}

func notFound(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusNotFound)
	_, _ = w.Write([]byte("not found\n"))
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// validChannelID reports whether s can be the ID of a channel: 1 to 20 digits.
func validChannelID(s string) bool { return len(s) <= 20 && ValidServerID(s) }

func parseBoundedInt(raw string, lo, hi, def int) (int, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return def, true
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return 0, false
	}
	if n < lo {
		n = lo
	}
	if n > hi {
		n = hi
	}
	return n, true
}

func trimUTF8(s string, maxBytes int) string {
	s = strings.TrimSpace(s)
	if len(s) <= maxBytes {
		return s
	}
	return strings.ToValidUTF8(s[:maxBytes], "")
}
