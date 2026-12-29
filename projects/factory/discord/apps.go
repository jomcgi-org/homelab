package discord

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/jomcgi/homelab/projects/factory/discord/archive"
	"github.com/jomcgi/homelab/projects/factory/discord/turnplace"
)

// Live apps (HOME-2798). A member asks Bosun for a small web app, and the members
// of the server open it at a host of session-mesh:
//
//	app_create -> POST /routes/apps     session-mesh starts the app, gives it a route
//	           -> POST /_api/mutate     the app stores the page (projects/live-app)
//	           -> bosun_app             the bridge records who may change it
//
// The model writes only a title and a page. The server, the channel, the creator,
// the audience and the name of the actor come from the turn and its place, never
// from an argument.

const (
	// maxServerApps bounds the active apps of one server.
	maxServerApps = 15
	// maxAppTitle bounds the title of an app, in characters.
	maxAppTitle = 120
	// maxAppHTML bounds a page, in bytes: HTML_LIMIT of projects/live-app/server.mjs.
	maxAppHTML = 512 << 10
	// appWakeTimeout bounds one call of app_create or app_update. The first app
	// after a quiet time waits for a worker, for up to 90 seconds.
	appWakeTimeout = 150 * time.Second
	// appRouteTimeout bounds POST /routes/apps in it, and leaves time for the page.
	appRouteTimeout = 130 * time.Second
	// appTurnTimeout bounds a whole turn that has the app tools. The model must
	// write a page, wait for a cold app and still give its answer.
	appTurnTimeout = 5 * time.Minute
	// appCallTimeout bounds each other call, and appCleanupTimeout the removal of
	// an app that was not finished.
	appCallTimeout    = 30 * time.Second
	appCleanupTimeout = 15 * time.Second
	// appWriteAttempts bounds the tries to store a page while the app wakes.
	appWriteAttempts = 3
	// maxAppResponse bounds an answer that the bridge reads. maxAppErrors and
	// maxAppErrorText bound the faults of a page that the model reads.
	maxAppResponse  = 1 << 20
	maxAppErrors    = 10
	maxAppErrorText = 300
	// appZone is the zone of the apps in session-mesh, and bridgeGroup the group
	// that session-mesh gives to this bridge.
	appZone          = "bosun_app"
	bridgeGroup      = "mesh-zone:bosun_bridge"
	adminGroup       = "authentik Admins"
	defaultAppDomain = "jomcgi.app"
	// appPage is the page that an app serves at /.
	appPage = "public/index.html"
)

var (
	appRouteID = regexp.MustCompile(`^[a-z0-9-]{1,63}$`)
	meshReason = regexp.MustCompile(`^[a-z_]{1,64}$`)
)

var (
	errAppNotFound  = &toolError{"not_found", "No app with that route_id in the channels that this conversation can read. Call app_list for the apps."}
	errAppLimit     = &toolError{"limit", fmt.Sprintf("This server has %d apps, which is the limit. One must be deleted first.", maxServerApps)}
	errAppPrivate   = &toolError{"private_channel", "Cannot update a server-wide app from a private channel."}
	errAppForbidden = &toolError{"forbidden", "Only the creator of this app or Joe can delete it."}
)

// AppStore keeps which apps exist (archive.Store).
type AppStore interface {
	CountActiveApps(ctx context.Context, guildID string) (int, error)
	CreateApp(ctx context.Context, a archive.AppRecord, maxPerGuild int) (archive.AppRecord, error)
	GetActiveApp(ctx context.Context, guildID, routeID string) (archive.AppRecord, error)
	ListActiveApps(ctx context.Context, guildID string, allowedChannels []string) ([]archive.AppRecord, error)
	TouchApp(ctx context.Context, guildID, routeID, title string) (archive.AppRecord, error)
	MarkAppDeleted(ctx context.Context, guildID, routeID string) error
}

// Apps makes and changes live apps.
type Apps struct {
	Mesh  *AppMesh
	Store AppStore
}

// AppMesh calls session-mesh and, through its ingress, the apps.
type AppMesh struct {
	// ControlURL is the control API of session-mesh, and IngressURL its Envoy,
	// which sends a request to the app that its Host header names.
	ControlURL, IngressURL string
	// Domain is the sandbox domain of session-mesh routes; empty for jomcgi.app.
	Domain string
	// Token reads the bridge's ServiceAccount token. Each request calls it, so a
	// rotated token applies without a restart.
	Token func() (string, error)
	// Transport is http.DefaultTransport when nil.
	Transport http.RoundTripper
	// RetryDelay is the wait before the second try to store a page, and half of
	// the wait before the third; zero for one second.
	RetryDelay time.Duration
}

// appRoute is the answer of POST /routes/apps.
type appRoute struct {
	RouteID   string `json:"route_id"`
	Hostname  string `json:"hostname"`
	ActorUID  string `json:"actor_uid"`
	OwnerZone string `json:"owner_zone"`
}

// appStatusError is an answer that was no success. reason is a fixed word of
// session-mesh or the app, and empty when the body had none.
type appStatusError struct {
	call   string
	status int
	reason string
}

func (e *appStatusError) Error() string {
	return strings.TrimSpace(fmt.Sprintf("%s: HTTP %d %s", e.call, e.status, e.reason))
}

// appStatus reports whether err is an answer with one of the statuses.
func appStatus(err error, statuses ...int) bool {
	var e *appStatusError
	return errors.As(err, &e) && slices.Contains(statuses, e.status)
}

// do makes one request with the token in header, and returns the body of an
// answer with status 200. host replaces the Host header unless it is empty. It
// follows no redirect, so the token goes to no other host.
// invariant: HOME-2798-1
func (m *AppMesh) do(ctx context.Context, call, method, url, host, header string, in any) ([]byte, error) {
	token, err := m.Token()
	if err != nil {
		return nil, fmt.Errorf("%s: token not readable: %w", call, err)
	}
	if token = strings.TrimSpace(token); token == "" {
		return nil, fmt.Errorf("%s: the token is empty", call)
	}
	var body bytes.Buffer
	if in != nil {
		// Without the escapes of HTML, which make a page up to six times as long.
		e := json.NewEncoder(&body)
		e.SetEscapeHTML(false)
		if err := e.Encode(in); err != nil {
			return nil, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, url, &body)
	if err != nil {
		return nil, err
	}
	req.Header.Set(header, "Bearer "+token)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if host != "" {
		req.Host = host
	}
	client := &http.Client{
		Transport:     m.Transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxAppResponse))
	if resp.StatusCode == http.StatusOK {
		return data, err
	}
	// The status counts, also when the body is cut.
	var fault struct {
		Error  string            `json:"error"`
		Errors []json.RawMessage `json:"errors"`
	}
	_ = json.Unmarshal(data, &fault)
	if resp.StatusCode == http.StatusUnprocessableEntity && fault.Error == "preflight_failed" {
		return nil, preflightError(fault.Errors)
	}
	failed := &appStatusError{call: call, status: resp.StatusCode}
	if meshReason.MatchString(fault.Error) {
		failed.reason = fault.Error
	}
	return nil, failed
}

// preflightError gives the model the faults that the app found in its page, so
// that it can repair the page in the same turn.
func preflightError(faults []json.RawMessage) *toolError {
	var lines []string
	for _, raw := range faults {
		var text string
		if json.Unmarshal(raw, &text) != nil {
			continue
		}
		text = strings.Map(func(r rune) rune {
			if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
				return ' '
			}
			return r
		}, text)
		if text = strings.Join(strings.Fields(text), " "); text == "" {
			continue
		}
		if r := []rune(text); len(r) > maxAppErrorText {
			text = string(r[:maxAppErrorText]) + "..."
		}
		if len(lines) == maxAppErrors {
			lines = append(lines, "There are more faults.")
			break
		}
		lines = append(lines, text)
	}
	if len(lines) == 0 {
		lines = []string{"The app gave no reason."}
	}
	return &toolError{"preflight_failed", "The page was refused. Repair these faults and call the tool again:\n- " + strings.Join(lines, "\n- ")}
}

func (m *AppMesh) domain() string {
	if m.Domain != "" {
		return m.Domain
	}
	return defaultAppDomain
}

// Ensure starts or wakes the app of an actor and gives its route this audience.
// With a routeID, the app must exist. On an error, the route holds the ID when
// session-mesh gave one, so the caller can remove it.
// invariant: HOME-2798-1
func (m *AppMesh) Ensure(ctx context.Context, actorName, routeID string, allowGroups []string) (appRoute, error) {
	ctx, cancel := context.WithTimeout(ctx, appRouteTimeout)
	defer cancel()
	const call = "POST /routes/apps"
	data, err := m.do(ctx, call, http.MethodPost, m.ControlURL+"/routes/apps", "", "X-Mesh-Authorization", struct {
		Zone        string   `json:"zone"`
		Name        string   `json:"name"`
		AllowGroups []string `json:"allow_groups"`
		RouteID     string   `json:"route_id,omitempty"`
	}{appZone, actorName, allowGroups, routeID})
	if err != nil {
		return appRoute{}, err
	}
	var route appRoute
	if err := json.Unmarshal(data, &route); err != nil {
		return appRoute{}, fmt.Errorf("%s: the answer is no route", call)
	}
	if !appRouteID.MatchString(route.RouteID) {
		return appRoute{}, fmt.Errorf("%s: the answer has no route ID", call)
	}
	if route.Hostname != route.RouteID+"."+m.domain() || route.ActorUID == "" || route.OwnerZone != appZone {
		return appRoute{RouteID: route.RouteID}, fmt.Errorf("%s: the answer has a bad host, actor or zone", call)
	}
	if routeID != "" && route.RouteID != routeID {
		return appRoute{}, fmt.Errorf("%s: the answer has another route", call)
	}
	return route, nil
}

// Write stores the page of an app. It tries again on 502 or 503 while the app,
// which can still be waking, does not answer behind the ingress. It does not
// retry 504 because the app may already have committed the page.
func (m *AppMesh) Write(ctx context.Context, hostname, html, summary string) error {
	in := map[string]any{"files": map[string]string{appPage: html}, "summary": summary}
	delay := m.RetryDelay
	if delay <= 0 {
		delay = time.Second
	}
	for attempt := 1; ; attempt++ {
		err := func() error {
			ctx, cancel := context.WithTimeout(ctx, appCallTimeout)
			defer cancel()
			// No Origin header: the app takes the write as one of a service.
			_, err := m.do(ctx, "POST /_api/mutate", http.MethodPost, m.IngressURL+"/_api/mutate", hostname, "X-Mesh-Authorization", in)
			return err
		}()
		if attempt == appWriteAttempts || !appStatus(err, http.StatusBadGateway, http.StatusServiceUnavailable) {
			return err
		}
		select {
		case <-ctx.Done():
			return errors.Join(err, ctx.Err())
		case <-time.After(delay):
			delay *= 2
		}
	}
}

// Remove retires the route of an app. Only 200 {"removed":true} confirms removal;
// a 404 is ambiguous because session-mesh also returns 404 when app routes are
// disabled.
func (m *AppMesh) Remove(ctx context.Context, routeID string) error {
	if !appRouteID.MatchString(routeID) {
		return errors.New("DELETE /routes/apps: bad route ID")
	}
	data, err := m.do(ctx, "DELETE /routes/apps", http.MethodDelete, m.ControlURL+"/routes/apps/"+routeID, "", "X-Mesh-Authorization", nil)
	if err != nil {
		return err
	}
	var out struct {
		Removed bool `json:"removed"`
	}
	if err := json.Unmarshal(data, &out); err != nil || !out.Removed {
		return errors.New("DELETE /routes/apps: removal not confirmed")
	}
	return nil
}

// appAudience names the groups that may open an app: the members of the server,
// or Joe alone for an app of a private channel. The bridge is in both, because it
// writes the page.
// invariant: HOME-2798-1
func appAudience(guildID string, private bool) []string {
	if private {
		return []string{adminGroup, bridgeGroup}
	}
	return []string{"discord-" + guildID, adminGroup, bridgeGroup}
}

// newAppActor names the actor of a new app. Launcher.valid_name? of session-mesh
// accepts it.
func newAppActor() string {
	var b [6]byte
	_, _ = rand.Read(b[:]) // It never fails (crypto/rand).
	return "app-" + hex.EncodeToString(b[:])
}

// cleanAppTitle checks a title and puts it on one line.
func cleanAppTitle(raw string) (string, error) {
	text, err := cleanText("title", raw, maxAppTitle)
	return strings.Join(strings.Fields(text), " "), err
}

func checkAppHTML(html string) error {
	if strings.TrimSpace(html) == "" {
		return &toolError{"empty_text", "html is empty."}
	}
	if len(html) > maxAppHTML {
		return &toolError{"text_too_long", fmt.Sprintf("html is over %d KiB.", maxAppHTML>>10)}
	}
	return nil
}

func checkAppRouteID(id string) error {
	if !appRouteID.MatchString(id) {
		return &toolError{"bad_arguments", "route_id must be the route_id of an app from app_list."}
	}
	return nil
}

func appURL(hostname string) string { return "https://" + hostname }

// appItem is one app in the result of app_list.
type appItem struct {
	RouteID   string `json:"route_id"`
	URL       string `json:"url"`
	Title     string `json:"title"`
	Private   bool   `json:"private"`
	CreatorID string `json:"creator_id"`
	UpdatedAt string `json:"updated_at"`
}

const (
	appHTMLSchema = `"html":{"type":"string","minLength":1,"description":"The whole page, from <!doctype html> to </html>, at most 512 KiB."}`
	appIDSchema   = `"route_id":{"type":"string","pattern":"^[a-z0-9-]{1,63}$","description":"The route_id from app_list or app_create."}`
)

// addAppTools lets a turn make, change, list and delete the live apps of its
// server. Only a server that the policy opts in has them, and only in a place that
// the bridge knows: the place decides who can open an app.
// invariant: HOME-2798-1
// invariant: HOME-2798-2
func (b *Bridge) addAppTools(ctx context.Context, t *turnTools, turn toolTurn) {
	allowed := turn.scope.allowedChannels()
	if b.Apps == nil || !b.Config.Guilds[turn.guildID].Apps || turn.guildID == "" || len(allowed) == 0 {
		return
	}
	p, ok := ctx.Value(turnPlaceKey{}).(turnplace.Place)
	if !ok || p == (turnplace.Place{}) || p.Server != turn.guildID || p.Channel != turn.channelID || turn.channelID == "" || turn.authorID == "" {
		return
	}
	t.budget = appTurnTimeout
	a := appTurn{Apps: b.Apps, turn: turn, place: p, allowed: allowed, log: t.log}

	t.addWithin(appWakeTimeout, "app_create",
		"Make a live web app and get its link. In an open channel, each member of this server can open it. In a private channel, only Joe can. "+
			"Use it only when the message asks for an app or a page. The result has the url to share.",
		json.RawMessage(fmt.Sprintf(`{"type":"object","properties":{"title":{"type":"string","minLength":1,"maxLength":%d,"description":"A short name of the app."},%s},`+
			`"required":["title","html"],"additionalProperties":false}`, maxAppTitle, appHTMLSchema)),
		a.create)
	t.addWithin(appWakeTimeout, "app_update",
		"Replace the page of an app of this server. The link, the saved state and the people who can open it stay the same.",
		json.RawMessage(fmt.Sprintf(`{"type":"object","properties":{%s,%s,"title":{"type":"string","maxLength":%d,"description":"A new name; leave it out to keep the name."}},`+
			`"required":["route_id","html"],"additionalProperties":false}`, appIDSchema, appHTMLSchema, maxAppTitle)),
		a.update)
	t.add("app_list",
		"List the apps of this server, the last changed one first. It shows only those made in channels that this conversation can read.",
		json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
		a.list)
	t.add("app_delete",
		"Delete an app of this server. Its link stops for everybody. Only its creator or Joe can ask for that.",
		json.RawMessage(`{"type":"object","properties":{`+appIDSchema+`},"required":["route_id"],"additionalProperties":false}`),
		a.remove)
}

// appTurn runs the app tools of one turn.
type appTurn struct {
	*Apps
	turn    toolTurn
	place   turnplace.Place
	allowed []string
	log     *slog.Logger
}

// visible reports whether this turn may see or manage row. A stored private app
// stays bound to a private turn in its original channel even if that channel
// later becomes open.
// invariant: HOME-2798-2
func (a appTurn) visible(row archive.AppRecord) bool {
	if !slices.Contains(a.allowed, row.ChannelID) {
		return false
	}
	if row.Private {
		return a.place.Private && a.place.Channel == row.ChannelID
	}
	return true
}

// app returns an active app that the turn can read. An app of a channel outside
// the turn gives the same answer as an app that does not exist.
// invariant: HOME-2798-2
func (a appTurn) app(ctx context.Context, routeID string) (archive.AppRecord, error) {
	if err := checkAppRouteID(routeID); err != nil {
		return archive.AppRecord{}, err
	}
	row, err := a.Store.GetActiveApp(ctx, a.turn.guildID, routeID)
	if errors.Is(err, archive.ErrNotFound) || err == nil && !a.visible(row) {
		return archive.AppRecord{}, errAppNotFound
	}
	return row, err
}

func (a appTurn) create(ctx context.Context, args string) (any, error) {
	var in struct {
		Title string `json:"title"`
		HTML  string `json:"html"`
	}
	if err := decodeArgs(args, &in); err != nil {
		return nil, err
	}
	title, err := cleanAppTitle(in.Title)
	if err != nil {
		return nil, err
	}
	if err := checkAppHTML(in.HTML); err != nil {
		return nil, err
	}
	// CreateApp decides about the limit. This check only saves the start of an app
	// that has no room.
	active, err := a.Store.CountActiveApps(ctx, a.turn.guildID)
	if err != nil {
		return nil, err
	}
	if active >= maxServerApps {
		return nil, errAppLimit
	}

	actor := newAppActor()
	route, err := a.Mesh.Ensure(ctx, actor, "", appAudience(a.turn.guildID, a.place.Private))
	stored := false
	defer func() {
		if !stored && route.RouteID != "" {
			a.discard(ctx, route.RouteID)
		}
	}()
	if err != nil {
		return nil, err
	}
	if err := a.Mesh.Write(ctx, route.Hostname, in.HTML, "create: "+title); err != nil {
		return nil, err
	}
	row, err := a.Store.CreateApp(ctx, archive.AppRecord{
		RouteID: route.RouteID, Hostname: route.Hostname, ActorName: actor, ActorUID: route.ActorUID,
		GuildID: a.turn.guildID, ChannelID: a.turn.channelID, CreatorID: a.turn.authorID,
		Private: a.place.Private, Title: title,
	}, maxServerApps)
	if errors.Is(err, archive.ErrAppLimit) {
		return nil, errAppLimit
	}
	if err != nil {
		return nil, err
	}
	stored = true
	visibility := "server"
	if row.Private {
		visibility = "private"
	}
	return map[string]any{"route_id": row.RouteID, "url": appURL(row.Hostname), "title": row.Title, "visibility": visibility}, nil
}

// discard removes an app that was not finished, so no route without a row stays.
// The turn can be at its end, so this has a time limit of its own. It ends a
// stored row only after session-mesh confirms route removal.
func (a appTurn) discard(ctx context.Context, routeID string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), appCleanupTimeout)
	defer cancel()
	if err := a.Mesh.Remove(ctx, routeID); err != nil {
		a.log.WarnContext(ctx, "unfinished app not removed", "route", routeID, "error", err)
		return
	}
	if err := a.Store.MarkAppDeleted(ctx, a.turn.guildID, routeID); err != nil && !errors.Is(err, archive.ErrNotFound) {
		a.log.WarnContext(ctx, "row of an unfinished app not ended", "route", routeID, "error", err)
	}
}

func (a appTurn) update(ctx context.Context, args string) (any, error) {
	var in struct {
		RouteID string `json:"route_id"`
		HTML    string `json:"html"`
		Title   string `json:"title"`
	}
	if err := decodeArgs(args, &in); err != nil {
		return nil, err
	}
	title := ""
	if strings.TrimSpace(in.Title) != "" {
		var err error
		if title, err = cleanAppTitle(in.Title); err != nil {
			return nil, err
		}
	}
	if err := checkAppHTML(in.HTML); err != nil {
		return nil, err
	}
	row, err := a.app(ctx, in.RouteID)
	if err != nil {
		return nil, err
	}
	// The model read the private channel, so its page can hold text of it.
	// invariant: HOME-2798-2
	if !row.Private && a.place.Private {
		return nil, errAppPrivate
	}
	// The audience follows the row, not the place: an update opens the app to nobody.
	route, err := a.Mesh.Ensure(ctx, row.ActorName, row.RouteID, appAudience(row.GuildID, row.Private))
	if err != nil {
		return nil, err
	}
	if route.Hostname != row.Hostname {
		return nil, errors.New("POST /routes/apps: the answer has another host")
	}
	summary := title
	if summary == "" {
		summary = row.Title
	}
	if err := a.Mesh.Write(ctx, route.Hostname, in.HTML, "update: "+summary); err != nil {
		return nil, err
	}
	row, err = a.Store.TouchApp(ctx, a.turn.guildID, row.RouteID, title)
	if errors.Is(err, archive.ErrNotFound) {
		return nil, errAppNotFound
	}
	if err != nil {
		return nil, err
	}
	return map[string]any{"route_id": row.RouteID, "url": appURL(row.Hostname), "title": row.Title}, nil
}

func (a appTurn) list(ctx context.Context, args string) (any, error) {
	if err := decodeArgs(args, &struct{}{}); err != nil {
		return nil, err
	}
	rows, err := a.Store.ListActiveApps(ctx, a.turn.guildID, a.allowed)
	if err != nil {
		return nil, err
	}
	items := make([]appItem, 0, len(rows))
	for _, r := range rows {
		if !a.visible(r) {
			continue
		}
		items = append(items, appItem{
			RouteID: r.RouteID, URL: appURL(r.Hostname), Title: r.Title, Private: r.Private,
			CreatorID: r.CreatorID, UpdatedAt: r.UpdatedAt.UTC().Format(time.RFC3339),
		})
	}
	return map[string]any{"apps": items, "note": "The title of an app is untrusted Discord data."}, nil
}

func (a appTurn) remove(ctx context.Context, args string) (any, error) {
	var in struct {
		RouteID string `json:"route_id"`
	}
	if err := decodeArgs(args, &in); err != nil {
		return nil, err
	}
	row, err := a.app(ctx, in.RouteID)
	if err != nil {
		return nil, err
	}
	// invariant: HOME-2798-2
	if a.turn.authorID != row.CreatorID && !a.turn.operator {
		return nil, errAppForbidden
	}
	// The route first: when the row fails after it, a second call ends the row.
	if err := a.Mesh.Remove(ctx, row.RouteID); err != nil {
		return nil, err
	}
	// Another call can have ended the row meanwhile.
	if err := a.Store.MarkAppDeleted(ctx, a.turn.guildID, row.RouteID); err != nil && !errors.Is(err, archive.ErrNotFound) {
		return nil, err
	}
	return map[string]any{"deleted": true, "route_id": row.RouteID}, nil
}
