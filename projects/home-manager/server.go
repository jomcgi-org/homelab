package homemanager

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"time"
)

const (
	maxBody = 256 << 10

	contentSecurityPolicy = "default-src 'self'; script-src 'self'; style-src 'self'; connect-src 'self'; " +
		"img-src 'self' data:; font-src 'self'; frame-ancestors 'none'; base-uri 'self'"
)

// User is the person that Envoy Gateway signed in.
type User struct {
	Sub    string   `json:"sub"`
	Name   string   `json:"name"`
	Email  string   `json:"email"`
	Groups []string `json:"groups"`
}

func (u User) actor() Actor { return Actor{Sub: u.Sub, Name: u.Name} }

// Server is the HTTP side: the page, the API and the calendar feed.
type Server struct {
	cfg     Config
	service *Service
	chat    *Chat
	files   fs.FS
}

func NewServer(cfg Config, service *Service, chat *Chat) *Server {
	return &Server{cfg: cfg, service: service, chat: chat, files: os.DirFS(cfg.WebDir)}
}

// Handler serves LISTEN_ADDR.
func (s *Server) Handler() http.Handler {
	api := http.NewServeMux()
	handle := func(pattern string, h func(*http.Request, User) (any, error)) {
		api.Handle(pattern, s.api(h))
	}
	handle("GET /api/me", s.getMe)
	handle("GET /api/summary", s.getSummary)
	handle("GET /api/areas", s.getAreas)
	handle("POST /api/areas", s.postArea)
	handle("PATCH /api/areas/{id}", s.patchArea)
	handle("DELETE /api/areas/{id}", s.deleteArea)
	handle("GET /api/tasks", s.getTasks)
	handle("POST /api/tasks", s.postTask)
	handle("GET /api/tasks/{id}", s.getTask)
	handle("PATCH /api/tasks/{id}", s.patchTask)
	handle("DELETE /api/tasks/{id}", s.deleteTask)
	handle("POST /api/tasks/{id}/complete", s.completeTask)
	handle("GET /api/reminders", s.getReminders)
	handle("POST /api/reminders/{id}/snooze", s.snooze)
	handle("GET /api/activity", s.getActivity)
	handle("POST /api/activity/{id}/undo", s.undoActivity)
	handle("POST /api/activity/batch/{id}/undo", s.undoBatch)
	handle("GET /api/calendar/tokens", s.getCalendarTokens)
	handle("POST /api/calendar/tokens", s.postCalendarToken)
	handle("DELETE /api/calendar/tokens/{id}", s.deleteCalendarToken)
	handle("GET /api/calendar.ics", s.getCalendar)
	handle("GET /api/chat/messages", s.getChat)
	handle("POST /api/chat/messages", s.postChat)
	handle("DELETE /api/chat/messages", s.deleteChat)
	handle("/api/", func(*http.Request, User) (any, error) { return nil, notFound("address") })

	root := http.NewServeMux()
	root.Handle("/api/", s.guard(api))
	root.HandleFunc("GET /cal/{file}", s.publicCalendar)
	root.HandleFunc("/cal/", feedNotFound)
	root.HandleFunc("/", s.page)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", contentSecurityPolicy)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Frame-Options", "DENY")
		root.ServeHTTP(w, r)
	})
}

// ProbeHandler serves PROBE_ADDR.
func ProbeHandler(ping func(context.Context) error) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := ping(ctx); err != nil {
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ready\n"))
	})
	return mux
}

type userKey struct{}

// guard admits only a request with the identity that Envoy Gateway verified,
// and only a change that comes from this site.
func (s *Server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		user, ok := userOf(r.Header)
		if !ok {
			writeError(w, r, &Error{http.StatusUnauthorized, "sign in first"})
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if !s.sameOrigin(r) {
				writeError(w, r, &Error{http.StatusForbidden, "this request comes from another site"})
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), userKey{}, user)))
	})
}

func userOf(h http.Header) (User, bool) {
	subs := h.Values("X-Home-User")
	if len(subs) != 1 || strings.TrimSpace(subs[0]) == "" {
		return User{}, false
	}
	u := User{
		Sub:    strings.TrimSpace(subs[0]),
		Name:   strings.TrimSpace(h.Get("X-Home-Name")),
		Email:  strings.TrimSpace(h.Get("X-Home-Email")),
		Groups: groupsOf(h.Get("X-Home-Groups")),
	}
	if u.Name == "" {
		u.Name, _, _ = strings.Cut(u.Email, "@")
	}
	if u.Name == "" {
		u.Name = "Someone"
	}
	return u, true
}

// groupsOf reads a claim that Envoy wrote as a JSON list or with commas.
func groupsOf(raw string) []string {
	groups := []string{}
	if json.Unmarshal([]byte(raw), &groups) == nil && groups != nil {
		return groups
	}
	groups = []string{}
	for g := range strings.SplitSeq(raw, ",") {
		if g = strings.TrimSpace(g); g != "" {
			groups = append(groups, g)
		}
	}
	return groups
}

// sameOrigin also refuses a sibling host of jomcgi.dev, which sends same-site.
func (s *Server) sameOrigin(r *http.Request) bool {
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
		return false
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	o, err := url.Parse(origin)
	if err != nil || o.Host == "" {
		return false
	}
	if public, err := url.Parse(s.cfg.PublicBaseURL); err == nil && o.Scheme == public.Scheme && o.Host == public.Host {
		return true
	}
	return o.Host == r.Host
}

// calendarBody is an answer that is not JSON.
type calendarBody []byte

type created struct{ body any }

func (s *Server) api(h func(*http.Request, User) (any, error)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user := r.Context().Value(userKey{}).(User)
		out, err := h(r, user)
		if err != nil {
			writeError(w, r, err)
			return
		}
		switch v := out.(type) {
		case calendarBody:
			w.Header().Set("Content-Disposition", `attachment; filename="home.ics"`)
			writeCalendar(w, v)
		case created:
			writeJSON(w, http.StatusCreated, v.body)
		default:
			writeJSON(w, http.StatusOK, out)
		}
	})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	raw, err := json.Marshal(body)
	if err != nil {
		slog.Error("encode answer", "error", err)
		status, raw = http.StatusInternalServerError, []byte(`{"error":"internal error"}`)
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

func writeError(w http.ResponseWriter, r *http.Request, err error) {
	status, message := http.StatusInternalServerError, "Something went wrong on the server"
	var known *Error
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &known):
		status, message = known.Status, known.Message
	case errors.As(err, &tooLarge):
		status, message = http.StatusRequestEntityTooLarge, "the request is too large"
	case r.Context().Err() != nil: // the caller went away
	default:
		slog.Error("request failed", "method", r.Method, "route", r.Pattern, "error", err)
	}
	writeJSON(w, status, map[string]string{"error": message})
}

// readBody decodes a JSON body. An empty body leaves into as it is.
func readBody(r *http.Request, into any) error {
	var raw json.RawMessage
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(&raw); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return err
		}
		if r.ContentLength == 0 {
			return nil
		}
		return badRequest("the body is not JSON")
	}
	if kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); kind != "application/json" {
		return &Error{http.StatusUnsupportedMediaType, "send application/json"}
	}
	if dec.More() {
		return badRequest("the body has more than one value")
	}
	return strictJSON(raw, into)
}

func pathID(r *http.Request, what string) (string, error) {
	id := strings.ToLower(r.PathValue("id"))
	if !isUUID(id) {
		return "", notFound(what)
	}
	return id, nil
}

type object = map[string]any

func (s *Server) getMe(_ *http.Request, u User) (any, error) {
	return object{
		"user":  u,
		"links": object{"homeAssistantUrl": s.cfg.HomeAssistantURL, "publicBaseUrl": s.cfg.PublicBaseURL},
		"ai":    object{"enabled": s.chat.model != nil, "model": s.cfg.Model},
	}, nil
}

func (s *Server) getSummary(r *http.Request, _ User) (any, error) {
	return s.service.Summary(r.Context())
}

func (s *Server) getAreas(r *http.Request, _ User) (any, error) {
	areas, err := s.service.Areas(r.Context())
	return object{"areas": areas}, err
}

func (s *Server) postArea(r *http.Request, u User) (any, error) {
	var in struct {
		Name string `json:"name"`
	}
	if err := readBody(r, &in); err != nil {
		return nil, err
	}
	area, activityID, _, err := s.service.CreateArea(r.Context(), u.actor(), in.Name)
	return created{object{"area": area, "activityId": activityID}}, err
}

func (s *Server) patchArea(r *http.Request, u User) (any, error) {
	id, err := pathID(r, "area")
	if err != nil {
		return nil, err
	}
	var in AreaPatch
	if err := readBody(r, &in); err != nil {
		return nil, err
	}
	area, activityID, err := s.service.UpdateArea(r.Context(), u.actor(), id, in)
	return object{"area": area, "activityId": activityID}, err
}

func (s *Server) deleteArea(r *http.Request, u User) (any, error) {
	id, err := pathID(r, "area")
	if err != nil {
		return nil, err
	}
	activityID, err := s.service.DeleteArea(r.Context(), u.actor(), id)
	return object{"activityId": activityID}, err
}

func (s *Server) getTasks(r *http.Request, _ User) (any, error) {
	views, _, err := s.service.Views(r.Context())
	return object{"tasks": views}, err
}

func (s *Server) getTask(r *http.Request, _ User) (any, error) {
	id, err := pathID(r, "task")
	if err != nil {
		return nil, err
	}
	view, err := s.service.View(r.Context(), id)
	return object{"task": view}, err
}

func (s *Server) postTask(r *http.Request, u User) (any, error) {
	var in TaskPatch
	if err := readBody(r, &in); err != nil {
		return nil, err
	}
	changes, err := s.service.CreateTasks(r.Context(), u.actor(), []NewTask{{Patch: in}})
	if err != nil {
		return nil, err
	}
	return created{object{"task": changes[0].Task, "activityId": changes[0].ActivityID}}, nil
}

func (s *Server) patchTask(r *http.Request, u User) (any, error) {
	id, err := pathID(r, "task")
	if err != nil {
		return nil, err
	}
	var in TaskPatch
	if err := readBody(r, &in); err != nil {
		return nil, err
	}
	c, err := s.service.UpdateTask(r.Context(), u.actor(), id, in)
	return object{"task": c.Task, "nextTask": c.Next, "activityId": c.ActivityID}, err
}

func (s *Server) deleteTask(r *http.Request, u User) (any, error) {
	id, err := pathID(r, "task")
	if err != nil {
		return nil, err
	}
	c, err := s.service.DeleteTask(r.Context(), u.actor(), id)
	return object{"activityId": c.ActivityID}, err
}

func (s *Server) completeTask(r *http.Request, u User) (any, error) {
	id, err := pathID(r, "task")
	if err != nil {
		return nil, err
	}
	var in TaskPatch
	if err := readBody(r, &in); err != nil {
		return nil, err
	}
	c, err := s.service.CompleteTask(r.Context(), u.actor(), id, in)
	return object{"completed": c.Task, "nextTask": c.Next, "activityId": c.ActivityID}, err
}

func (s *Server) getReminders(r *http.Request, _ User) (any, error) {
	return s.service.Reminders(r.Context())
}

func (s *Server) snooze(r *http.Request, u User) (any, error) {
	id, err := pathID(r, "task")
	if err != nil {
		return nil, err
	}
	var in struct {
		Days  *int   `json:"days"`
		Until string `json:"until"`
	}
	if err := readBody(r, &in); err != nil {
		return nil, err
	}
	until, err := s.service.SnoozeUntil(in.Days, in.Until)
	if err != nil {
		return nil, err
	}
	c, err := s.service.Snooze(r.Context(), u.actor(), id, until)
	return object{"task": c.Task, "activityId": c.ActivityID}, err
}

func (s *Server) getActivity(r *http.Request, _ User) (any, error) {
	limit := 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 200 {
			return nil, badRequest("limit must be 1 to 200")
		}
		limit = n
	}
	entries, err := s.service.Activities(r.Context(), limit)
	return object{"activity": entries}, err
}

func (s *Server) undoActivity(r *http.Request, u User) (any, error) {
	id, err := pathID(r, "change")
	if err != nil {
		return nil, err
	}
	return object{"undone": true}, s.service.Undo(r.Context(), u.actor(), id)
}

func (s *Server) undoBatch(r *http.Request, u User) (any, error) {
	id, err := pathID(r, "change")
	if err != nil {
		return nil, err
	}
	return object{"undone": true}, s.service.UndoBatch(r.Context(), u.actor(), id)
}

func (s *Server) getCalendarTokens(r *http.Request, _ User) (any, error) {
	tokens, err := s.service.CalendarTokens(r.Context())
	return object{"tokens": tokens}, err
}

func (s *Server) postCalendarToken(r *http.Request, u User) (any, error) {
	var in struct {
		Label string `json:"label"`
	}
	if err := readBody(r, &in); err != nil {
		return nil, err
	}
	token, secret, err := s.service.MintCalendarToken(r.Context(), u.actor(), in.Label)
	return created{object{"token": token, "url": s.cfg.PublicBaseURL + "/cal/" + secret + ".ics"}}, err
}

func (s *Server) deleteCalendarToken(r *http.Request, _ User) (any, error) {
	id, err := pathID(r, "calendar link")
	if err != nil {
		return nil, err
	}
	return object{"revoked": true}, s.service.RevokeCalendarToken(r.Context(), id)
}

func (s *Server) getCalendar(r *http.Request, _ User) (any, error) {
	views, _, err := s.service.Views(r.Context())
	return calendarBody(calendarFeed(views, s.cfg.PublicBaseURL)), err
}

func (s *Server) chatState(ctx context.Context) (any, error) {
	messages, err := s.service.Chat(ctx, 100)
	return object{"messages": messages, "busy": s.chat.busyWith()}, err
}

func (s *Server) getChat(r *http.Request, _ User) (any, error) { return s.chatState(r.Context()) }

func (s *Server) postChat(r *http.Request, u User) (any, error) {
	var in struct {
		Message string `json:"message"`
	}
	if err := readBody(r, &in); err != nil {
		return nil, err
	}
	if err := s.chat.Send(r.Context(), u, in.Message); err != nil {
		return nil, err
	}
	return s.chatState(r.Context())
}

func (s *Server) deleteChat(r *http.Request, u User) (any, error) {
	if err := s.chat.Reset(r.Context(), u); err != nil {
		return nil, err
	}
	return s.chatState(r.Context())
}

// publicCalendar needs no sign-in: the secret in the address is the credential.
// Each failure gives the same answer, and no log line has the address.
func (s *Server) publicCalendar(w http.ResponseWriter, r *http.Request) {
	secret, ok := strings.CutSuffix(r.PathValue("file"), ".ics")
	if !ok || len(secret) != 43 { // 32 bytes in base64
		feedNotFound(w, r)
		return
	}
	active, err := s.service.CalendarTokenActive(r.Context(), secret)
	if err != nil {
		slog.Error("calendar feed failed", "error", err)
	}
	if err != nil || !active {
		feedNotFound(w, r)
		return
	}
	views, _, err := s.service.Views(r.Context())
	if err != nil {
		slog.Error("calendar feed failed", "error", err)
		feedNotFound(w, r)
		return
	}
	feedHeaders(w)
	writeCalendar(w, calendarFeed(views, s.cfg.PublicBaseURL))
}

func feedHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
}

func feedNotFound(w http.ResponseWriter, _ *http.Request) {
	feedHeaders(w)
	http.Error(w, "not found", http.StatusNotFound)
}

func writeCalendar(w http.ResponseWriter, body []byte) {
	w.Header().Set("Content-Type", "text/calendar; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	_, _ = w.Write(body)
}

// page serves a file of the web build, or index.html for an address of the app.
func (s *Server) page(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	info, err := fs.Stat(s.files, name)
	if name == "" || err != nil || info.IsDir() {
		if path.Ext(name) != "" || strings.HasPrefix(name, "assets/") {
			http.NotFound(w, r)
			return
		}
		name = "index.html"
	}
	// Vite puts a hash in the name of each asset. All else must be fresh.
	cache := "no-cache"
	if strings.HasPrefix(name, "assets/") {
		cache = "public, max-age=31536000, immutable"
	}
	body, err := fs.ReadFile(s.files, name)
	if err != nil {
		slog.Error("read the web build", "file", name, "error", err)
		http.Error(w, "the web page is missing", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Cache-Control", cache)
	kind := mime.TypeByExtension(path.Ext(name))
	switch path.Ext(name) { // the image may have no MIME table
	case ".woff2":
		kind = "font/woff2"
	case ".ico":
		kind = "image/x-icon"
	}
	if kind != "" {
		w.Header().Set("Content-Type", kind)
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	_, _ = w.Write(body)
}
