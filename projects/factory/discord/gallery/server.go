// Package gallery serves the read-only Discord image gallery. The edge admits
// each server's group and Authentik admins to the same open-channel view.
package gallery

import (
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jomcgi/homelab/projects/factory/discord/archive"
	"github.com/jomcgi/homelab/projects/factory/discord/artifacts"
	"github.com/jomcgi/homelab/projects/factory/discord/hindsightview"
)

const (
	GroupsHeader = "X-Gallery-Groups"
	pageSize     = 24
)

type Store interface {
	SearchImages(context.Context, archive.ImageSearchArgs) ([]archive.ImageRecord, error)
	ImageTagChildren(context.Context, string, []string, string) ([]string, error)
	ImageChannelCounts(context.Context, string, []string) (map[string]int, error)
	OpenImage(context.Context, string, []string, int64) (archive.ImageRecord, error)
}

type Bucket interface {
	Open(context.Context, string) (io.ReadCloser, error)
}

type Handler struct {
	Servers []string
	Places  hindsightview.PlacesProvider
	Store   Store
	Bucket  Bucket
}

//go:embed root.html
var rootHTML string

var root = template.Must(template.New("root").Parse(rootHTML))

//go:embed gallery.html
var page string

//go:embed app.css
var css string

//go:embed app.js
var js string

//go:embed favicon.svg
var favicon string

func serve(w http.ResponseWriter, contentType, data string) {
	w.Header().Set("Content-Type", contentType+"; charset=utf-8")
	_, _ = io.WriteString(w, data)
}

func (h *Handler) guild(ctx context.Context, server string) hindsightview.GuildNames {
	if h.Places == nil {
		return hindsightview.GuildNames{}
	}
	return h.Places.Guild(ctx, server)
}

// ServeHTTP checks the literal server prefix that the edge authorized. No
// request parameter or header can change the server or grant a wider view.
// invariant: HOME-2855-1
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	hd := w.Header()
	hd.Set("Content-Security-Policy", hindsightview.CSP)
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("Referrer-Policy", "no-referrer")
	hd.Set("Cross-Origin-Resource-Policy", "same-origin")
	hd.Set("X-Frame-Options", "DENY")
	hd.Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		hd.Set("Allow", "GET, HEAD")
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	path := r.URL.EscapedPath()
	switch path {
	case "/healthz":
		w.WriteHeader(http.StatusNoContent)
		return
	case "/_static/app.css":
		serve(w, "text/css", css)
		return
	case "/_static/favicon.svg":
		serve(w, "image/svg+xml", favicon)
		return
	case "/":
		hd.Set("Vary", GroupsHeader)
		hd.Set("Content-Type", "text/html; charset=utf-8")
		ids, _ := hindsightview.VisibleServers(h.Servers, r.Header.Get(GroupsHeader))
		names := map[string]string{}
		for _, id := range ids {
			names[id] = cmp.Or(h.guild(r.Context(), id).Name, "Server "+id)
		}
		_ = root.Execute(w, names)
		return
	}
	server, route, slash := strings.Cut(strings.TrimPrefix(path, "/"), "/")
	if !slices.Contains(h.Servers, server) {
		http.NotFound(w, r)
		return
	}
	if !slash {
		target := path + "/"
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, target, http.StatusFound)
		return
	}
	if route == "_static/app.js" {
		serve(w, "text/javascript", js)
		return
	}
	raw, image := strings.CutPrefix(route, "image/")
	if route != "" && route != "api/images" && !image {
		http.NotFound(w, r)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	g := h.guild(ctx, server)
	// nil means unknown or expired. It must never reach SearchImages, where
	// nil would permit every channel. A known empty list is an empty gallery.
	if g.Open == nil {
		http.Error(w, "Open channels are unavailable. Try again shortly.", http.StatusServiceUnavailable)
		return
	}
	switch route {
	case "":
		serve(w, "text/html", page)
	case "api/images":
		h.search(w, r.WithContext(ctx), server, g)
	default:
		h.image(w, r.WithContext(ctx), server, g.Open, raw)
	}
}

type channel struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// compareChannels puts channels before threads, then sorts by name.
func compareChannels(a, b channel) int {
	rank := func(c channel) int {
		if strings.Contains(c.Name, " / ") {
			return 1
		}
		return 0
	}
	return cmp.Or(
		cmp.Compare(rank(a), rank(b)),
		cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)),
		cmp.Compare(a.ID, b.ID),
	)
}

// Never serialize an archive record. The client gets a same-origin path,
// not an object key, and Discord IDs stay strings even in JavaScript.
type photo struct {
	Src       string   `json:"src"`
	Jump      string   `json:"jump"`
	Channel   string   `json:"channel"`
	ChannelID string   `json:"channel_id"`
	Author    string   `json:"author"`
	Date      string   `json:"date"`
	Caption   string   `json:"caption"`
	Summary   string   `json:"summary"`
	Tags      []string `json:"tags"`
}

type results struct {
	Server   string    `json:"server"`
	Channels []channel `json:"channels"`
	Children []string  `json:"children"`
	Images   []photo   `json:"images"`
	Next     string    `json:"next,omitempty"`
}

func (h *Handler) search(w http.ResponseWriter, r *http.Request, server string, g hindsightview.GuildNames) {
	q := r.URL.Query()
	a := archive.ImageSearchArgs{
		GuildID:         server,
		AllowedChannels: []string{},
		Limit:           pageSize + 1,
		Query:           q.Get("q"),
		Tag:             q.Get("tag"),
		Author:          q.Get("author"),
		From:            q.Get("from"),
		To:              q.Get("to"),
	}
	filter := strings.TrimPrefix(strings.TrimSpace(q.Get("channel")), "#")
	if utf8.RuneCountInString(a.Query) > 500 || utf8.RuneCountInString(filter) > 100 || utf8.RuneCountInString(a.Author) > 100 ||
		len(a.Tag) > 98 || len(a.From) > 40 || len(a.To) > 40 {
		http.Error(w, "A search filter is too long.", http.StatusBadRequest)
		return
	}
	if before := q.Get("before"); before != "" {
		msg, id, _ := strings.Cut(before, ".")
		n, err := strconv.ParseInt(id, 10, 64)
		if err != nil || n <= 0 || !hindsightview.ValidServerID(msg) {
			http.Error(w, "Invalid page.", http.StatusBadRequest)
			return
		}
		a.BeforeMessage, a.BeforeID = msg, n
	}
	out := results{
		Server:   cmp.Or(g.Name, "Server "+server),
		Channels: []channel{},
		Images:   []photo{},
	}
	byID := len(filter) >= 15 && hindsightview.ValidServerID(filter)
	for _, id := range g.Open {
		name := cmp.Or(g.Channels[id], id)
		// A link from image_search can name a channel or a thread. /places
		// displays a thread as "parent / thread".
		_, thread, _ := strings.Cut(name, " / ")
		if filter == "" || filter == id || !byID && (strings.EqualFold(name, filter) || strings.EqualFold(thread, filter)) {
			a.AllowedChannels = append(a.AllowedChannels, id)
		}
	}
	// A filter for a closed or unknown channel never reaches the archive, not
	// even for the counts.
	if len(a.AllowedChannels) > 0 {
		err := h.loadResults(r.Context(), a, g, &out)
		if err == nil {
			err = h.loadChannels(r.Context(), a, g, filter != "", &out)
		}
		if err != nil {
			var param *archive.ParamError
			if errors.As(err, &param) {
				http.Error(w, "Invalid date or page.", http.StatusBadRequest)
			} else {
				http.Error(w, "Image search is unavailable.", http.StatusServiceUnavailable)
			}
			return
		}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(out)
}

// loadChannels lists the open channels that have images. A channel that the
// filter selects stays in the list without images.
func (h *Handler) loadChannels(ctx context.Context, a archive.ImageSearchArgs, g hindsightview.GuildNames, filtered bool, out *results) error {
	counts, err := h.Store.ImageChannelCounts(ctx, a.GuildID, g.Open)
	if err != nil {
		return err
	}
	for _, id := range g.Open {
		if n := counts[id]; n > 0 || filtered && slices.Contains(a.AllowedChannels, id) {
			out.Channels = append(out.Channels, channel{id, cmp.Or(g.Channels[id], id), n})
		}
	}
	slices.SortFunc(out.Channels, compareChannels)
	return nil
}

func (h *Handler) loadResults(ctx context.Context, a archive.ImageSearchArgs, g hindsightview.GuildNames, out *results) error {
	server := a.GuildID
	rows, err := h.Store.SearchImages(ctx, a)
	if err != nil {
		return err
	}
	out.Children, err = h.Store.ImageTagChildren(ctx, server, a.AllowedChannels, a.Tag)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if row.GuildID != server || !slices.Contains(a.AllowedChannels, row.ChannelID) {
			continue
		}
		out.Images = append(out.Images, photo{
			Src:       fmt.Sprintf("/%s/image/%d", server, row.ID),
			Jump:      "https://discord.com/channels/" + server + "/" + row.ChannelID + "/" + row.MessageID,
			Channel:   cmp.Or(g.Channels[row.ChannelID], row.ChannelID),
			ChannelID: row.ChannelID,
			Author:    cmp.Or(row.AuthorName, row.AuthorID),
			Date:      archive.SnowflakeTime(row.MessageID).UTC().Format("2 Jan 2006"),
			Caption:   row.Caption,
			Summary:   row.Summary,
			Tags:      row.Tags,
		})
		if len(out.Images) == pageSize {
			if len(rows) > pageSize {
				out.Next = fmt.Sprintf("%s.%d", row.MessageID, row.ID)
			}
			break
		}
	}
	return nil
}

// A bookmarked image must pass the same check as a new search. Only the
// bridge's guild/channel/message/attachment.jpg layout can reach Garage.
// invariant: HOME-2855-1
func (h *Handler) image(w http.ResponseWriter, r *http.Request, server string, open []string, raw string) {
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 || len(open) == 0 {
		http.NotFound(w, r)
		return
	}
	row, err := h.Store.OpenImage(r.Context(), server, open, id)
	if err != nil && !errors.Is(err, archive.ErrNotFound) {
		http.Error(w, "Image lookup is unavailable.", http.StatusServiceUnavailable)
		return
	}
	prefix := server + "/" + row.ChannelID + "/" + row.MessageID + "/"
	file, ok := strings.CutPrefix(row.ObjectKey, prefix)
	attachment, jpeg := strings.CutSuffix(file, ".jpg")
	if err != nil || row.ID != id || row.GuildID != server || !slices.Contains(open, row.ChannelID) ||
		!ok || !jpeg || !hindsightview.ValidServerID(attachment) {
		http.NotFound(w, r)
		return
	}
	body, err := h.Bucket.Open(r.Context(), row.ObjectKey)
	if errors.Is(err, artifacts.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, "Image storage is unavailable.", http.StatusBadGateway)
		return
	}
	defer body.Close()
	w.Header().Set("Content-Type", "image/jpeg")
	if r.Method == http.MethodGet {
		_, _ = io.Copy(w, io.LimitReader(body, 8<<20))
	}
}
