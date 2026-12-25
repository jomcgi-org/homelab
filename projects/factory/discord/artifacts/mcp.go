package artifacts

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
	"github.com/jomcgi/homelab/projects/factory/discord/turnplace"
)

// Versions are the MCP revisions served, newest first. The server is
// stateless: it answers initialize and never mints an Mcp-Session-Id, which
// these revisions allow. Each answer is one application/json object.
var Versions = []string{"2025-11-25", "2025-06-18", "2025-03-26"}

// maxBody bounds a request: a 2 MiB artifact in base64 or escaped JSON.
const maxBody = 8 << 20

const (
	codeParse          = -32700
	codeInvalidRequest = -32600
	codeMethodNotFound = -32601
	codeInvalidParams  = -32602
)

// Verifier checks the actor JWT Substrate's egress gateway injects, and returns
// its audiences. One of them names the place of the turn (turnplace).
type Verifier interface {
	VerifyAudiences(ctx context.Context, raw string) (actorjwt.Identity, []string, error)
}

// Handler serves the MCP endpoint.
type Handler struct {
	Store    *Store
	Verifier Verifier
	Log      *slog.Logger
}

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// pageRule says what a page can load. The policy header of the edge and the lint
// enforce it.
const pageRule = "HTML runs sandboxed with an opaque origin and no network. Scripts, styles and fonts load only from /_lib/, as in " +
	"the pages of the template tool. Everything else is in the page itself, an image as a data: URL. No other address " +
	"loads: no CDN, no other artifact and no remote URL. "

const instructions = "Publish files for Joe and give him the link. put writes one file and returns its https://artifact.jomcgi.dev URL. " +
	"put, list and delete work in the place of the current message: its Discord server and channel. The service knows that place, " +
	"so give no ID. A thread is its own place: a page that was made in the channel is not in the list of a thread of that channel, " +
	"and the other way round. Every member of the server can open a file. With private true, only Joe can open it. Use private true when " +
	"Joe asks for a private file, or when the file holds text that some members of the server cannot read. " +
	"In a channel that every member can read, private true makes a new private file. Such a file cannot be listed, deleted or " +
	"replaced from that channel, so give each one a new path. To make a public file private, put it again with private true, then " +
	"delete the public file. When not every member can read the current channel, the service keeps each " +
	"new file private by itself, and list and delete find the private files with or without private true. A file from the time when " +
	"every member could read the channel stays open to them, and cannot be listed or deleted from the channel now. " +
	pageRule + "A page cannot keep cookies or storage. " +
	"Only when Joe asks for a share link for people outside the server, end your answer with a fenced share block, for example " +
	"```share\n{\"path\": \"report.html\", \"ttl\": \"24h\"}\n``` (a file of this channel; ttl 1m to 7d, 24h by default). To share a private file, give the URL that put returned as the path. " +
	"You cannot make the link: the bridge asks Joe to confirm with a reaction, then posts it."

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	// Browsers never call this service; only the egress gateway does.
	if r.Header.Get("Origin") != "" {
		h.write(w, http.StatusForbidden, response{JSONRPC: "2.0", Error: &rpcError{codeInvalidRequest, "origin not allowed"}})
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	raw, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		w.Header().Set("WWW-Authenticate", "Bearer")
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	id, audiences, err := h.Verifier.VerifyAudiences(r.Context(), raw)
	if err != nil {
		reason := "invalid"
		var je *actorjwt.Error
		if errors.As(err, &je) {
			reason = je.Reason
		}
		h.Log.Warn("caller rejected", "reason", reason)
		w.Header().Set("WWW-Authenticate", "Bearer")
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	place, err := h.place(audiences)
	if err != nil {
		h.Log.Warn("caller rejected", "reason", err.Error())
		h.write(w, http.StatusForbidden, response{JSONRPC: "2.0", Error: &rpcError{codeInvalidRequest, "the token names no place of this service"}})
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err != nil || len(body) > maxBody {
		h.write(w, http.StatusRequestEntityTooLarge, response{JSONRPC: "2.0", Error: &rpcError{codeInvalidRequest, "request too large"}})
		return
	}
	body = bytes.TrimSpace(body)
	if len(body) > 0 && body[0] == '[' {
		h.write(w, http.StatusBadRequest, response{JSONRPC: "2.0", Error: &rpcError{codeInvalidRequest, "batch requests are not supported"}})
		return
	}
	var req request
	if err := json.Unmarshal(body, &req); err != nil {
		h.write(w, http.StatusBadRequest, response{JSONRPC: "2.0", Error: &rpcError{codeParse, "parse error"}})
		return
	}
	if req.JSONRPC != "2.0" || req.Method == "" {
		h.write(w, http.StatusBadRequest, response{JSONRPC: "2.0", Error: &rpcError{codeInvalidRequest, "not a JSON-RPC 2.0 request"}})
		return
	}
	if req.ID == nil {
		// A notification, such as notifications/initialized: no state to keep.
		w.WriteHeader(http.StatusAccepted)
		return
	}
	result, rerr := h.dispatch(r.Context(), id, place, req)
	if rerr != nil {
		h.write(w, http.StatusOK, response{JSONRPC: "2.0", ID: req.ID, Error: rerr})
		return
	}
	h.write(w, http.StatusOK, response{JSONRPC: "2.0", ID: req.ID, Result: result})
}

// errServer refuses a place whose server is not allowed. Like the reasons of
// turnplace, it is a fixed word for the log.
var errServer = errors.New("server_not_allowed")

// place returns the place that a verified token names. Nothing else gives a
// call its server and channel.
// invariant: HOME-2675-1
func (h *Handler) place(audiences []string) (turnplace.Place, error) {
	p, err := turnplace.FromAudiences(audiences)
	if err != nil {
		return turnplace.Place{}, err
	}
	if !h.Store.serves(p) {
		return turnplace.Place{}, errServer
	}
	return p, nil
}

func (h *Handler) dispatch(ctx context.Context, id actorjwt.Identity, place turnplace.Place, req request) (any, *rpcError) {
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &p)
		version := Versions[0]
		for _, v := range Versions {
			if v == p.ProtocolVersion {
				version = v
			}
		}
		return map[string]any{
			"protocolVersion": version,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]string{"name": "bosun-artifacts", "version": "1"},
			"instructions":    instructions,
		}, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		return map[string]any{"tools": Tools}, nil
	case "tools/call":
		return h.call(ctx, id, place, req.Params), nil
	}
	return nil, &rpcError{codeMethodNotFound, "Method not found: " + req.Method}
}

func (h *Handler) call(ctx context.Context, id actorjwt.Identity, place turnplace.Place, raw json.RawMessage) any {
	var p struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return toolError("tools/call needs a tool name and arguments")
	}
	var (
		out any
		err error
		key string
	)
	switch p.Name {
	case "put":
		var a PutArgs
		if err = strictDecode(p.Arguments, &a); err == nil {
			key = a.in(place).Prefix() + a.Path
			out, err = h.Store.Put(ctx, place, a)
		}
	case "template":
		var a struct {
			Example string `json:"example"`
		}
		if err = strictDecode(p.Arguments, &a); err == nil {
			out, err = templateResult(a.Example)
		}
	case "list":
		var a Visibility
		if err = strictDecode(p.Arguments, &a); err == nil {
			key = a.in(place).Prefix()
			out, err = h.Store.List(ctx, place, a)
		}
	case "delete":
		var a DeleteArgs
		if err = strictDecode(p.Arguments, &a); err == nil {
			key = a.in(place).Prefix() + a.Path
			out, err = h.Store.Delete(ctx, place, a)
		}
	default:
		return toolError("Unknown tool: " + p.Name)
	}
	var pe *ParamError
	var le lintError
	var ge *gateError
	var fe *fullError
	switch {
	case errors.As(err, &le):
		h.Log.Info("page refused", "tool", p.Name, "actor", id.Subject, "key", key, "rules", le.rules())
		return toolError(le.Error())
	case errors.As(err, &ge):
		h.Log.Error("page not checked", "tool", p.Name, "actor", id.Subject, "key", key, "status", ge.status, "reason", ge.reason)
		return toolError(ge.Error())
	case errors.As(err, &fe) && fe.usage != nil:
		h.Log.Info("tool refused", append([]any{"tool", p.Name, "actor", id.Subject, "key", key, "reason", fe.reason}, fe.usage.attrs()...)...)
		return toolError(fe.Error())
	case errors.As(err, &fe):
		h.Log.Error("tool refused", "tool", p.Name, "actor", id.Subject, "key", key, "reason", fe.reason, "err", fe.err)
		return toolError(fe.Error())
	case errors.As(err, &pe):
		h.Log.Info("tool refused", "tool", p.Name, "actor", id.Subject, "param", pe.Param)
		return toolError("Invalid " + pe.Error())
	case err != nil:
		h.Log.Error("tool failed", "tool", p.Name, "actor", id.Subject, "key", key, "err", err)
		return toolError("Storage error; try again.")
	}
	put, _ := out.(PutResult)
	if put.report != nil && put.report.refused() {
		h.Log.Info("page refused", "tool", p.Name, "actor", id.Subject, "key", key, "faults", put.report.found)
		return put.report.result(put)
	}
	h.Log.Info("tool ok", append([]any{"tool", p.Name, "actor", id.Subject, "key", key}, put.usage.attrs()...)...)
	if put.report != nil {
		return put.report.result(put)
	}
	text, _ := json.Marshal(out)
	return map[string]any{
		"content":           []map[string]any{{"type": "text", "text": string(text)}},
		"structuredContent": out,
		"isError":           false,
	}
}

func toolError(msg string) map[string]any {
	return map[string]any{"content": []map[string]any{{"type": "text", "text": msg}}, "isError": true}
}

// strictDecode rejects unknown argument names so a typo reaches the model.
func strictDecode(args json.RawMessage, v any) error {
	if len(args) == 0 {
		args = json.RawMessage("{}")
	}
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return &ParamError{"arguments", strings.TrimPrefix(err.Error(), "json: ")}
	}
	return nil
}

func (h *Handler) write(w http.ResponseWriter, status int, resp response) {
	b, err := json.Marshal(resp)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	w.WriteHeader(status)
	_, _ = w.Write(b)
}

// Tool is one MCP tool definition.
type Tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
	Annotations map[string]any  `json:"annotations"`
}

const putPrivateSchema = `"private":{"type":"boolean","default":false,"description":"True makes a file that only Joe can open. In a channel that every member can read, the path must be new: a private file cannot be listed, deleted or replaced from there. When not every member can read this channel, each new file is private, and a call finds the private files with or without private. A file from the time when every member could read the channel stays where it is and cannot be listed or deleted from here."}`

const findPrivateSchema = `"private":{"type":"boolean","default":false,"description":"Leave it out. When not every member can read this channel, each new file is private, and a call finds the private files with or without private. A file from the time when every member could read the channel stays where it is and cannot be listed or deleted from here. In a channel that every member can read, true is refused: a private file cannot be listed or deleted from there."}`

const pathSchema = `"path":{"type":"string","maxLength":200,"description":"File path under the channel, e.g. report.html or charts/q3.png. Letters, digits, '.', '_', '-'; up to 5 segments; extension .html .md .txt .csv .json .svg or .png."}`

// pageTemplate is the house HTML page Bosun starts an artifact from. It
// loads the house design system (house-2.css and house-2.js) and the pinned
// libraries from /_lib/ (projects/factory/discord/libs).
//
//go:embed template.html
var pageTemplate string

// designBrief tells the model how to use the design system.
//
//go:embed brief.md
var designBrief string

// examplePages are whole pages the model can adapt, by name.
//
//go:embed examples/*.html
var examplePages embed.FS

// exampleNames lists the example pages in the order the brief names them.
var exampleNames = []string{"explainer", "report", "comparison"}

// houseNote states the current house version and that its tags are fixed.
func houseNote() string {
	return fmt.Sprintf("The current house version is house-%d. Use the link and script tags in html exactly, with their versions and integrity hashes; a page written from memory can link an old version.", newestHouse)
}

// templateResult returns the brief, the base page and the example names, or
// one example page.
func templateResult(example string) (any, error) {
	if example == "" {
		return map[string]any{"house": houseNote(), "brief": designBrief, "html": pageTemplate, "examples": exampleNames}, nil
	}
	for _, name := range exampleNames {
		if name == example {
			page, err := examplePages.ReadFile("examples/" + name + ".html")
			if err != nil {
				return nil, err
			}
			return map[string]any{"house": houseNote(), "example": name, "html": string(page)}, nil
		}
	}
	return nil, &ParamError{"example", "must be one of " + strings.Join(exampleNames, ", ")}
}

// Tools is the fixed tool list.
var Tools = []Tool{
	{
		Name: "put",
		Description: fmt.Sprintf("Publish one file of this Discord channel and return its URL for Joe. Every member of the server can open it; with private true, only Joe can. Replaces a file at the same path, but in a channel that every member can read it never replaces a private file. To make a public file private, put it again with private true, then delete the public file. At most %d bytes. "+
			pageRule+"Start each new HTML page from the template tool and follow its brief. put checks an HTML page for faults: a missing /_lib/house-N.css link, an old house version, emoji, a :root rule with its own colour variables, or colour literals (hex or rgb()) in styles or chart specs. A page with a fault can be refused: the answer is then an error that names each fault, and the page is not stored. A page that is stored with a fault has warnings in its result. Fix each fault and put the page again. "+
			"With the render gate on, put also opens a page of the design kit in a browser and measures it at 390 and 1360 px, light and dark. A page with a fault is not stored: the answer starts with NOT STORED, and each line has the state, the check, the element, the measured value and the limit. The answer has pictures of the page. Look at each picture before you post the link. "+
			"PNG content is base64 with encoding base64; other types are UTF-8 text.", MaxBytes),
		InputSchema: json.RawMessage(`{"type":"object","properties":{` + pathSchema + `,` + putPrivateSchema + `,` +
			`"content":{"type":"string","description":"File content."},` +
			`"encoding":{"type":"string","enum":["utf-8","base64"],"default":"utf-8"}},` +
			`"required":["path","content"],"additionalProperties":false}`),
		Annotations: map[string]any{"title": "Publish an artifact", "readOnlyHint": false, "destructiveHint": true, "idempotentHint": true, "openWorldHint": false},
	},
	{
		Name:        "template",
		Description: "Return the house design system for an artifact page: the current house version, a design brief (read it first), the base page, and the names of example pages. Call it before each new HTML page; the house version changes. Pass example to get one example page (an explainer, a report or a comparison) to adapt. Pages load the design system and Mermaid, Vega-Lite and Lucide icons from /_lib/. Fill a page in and publish it with put.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"example":{"type":"string","enum":["explainer","report","comparison"],"description":"An example page to return instead of the brief and the base page."}},"additionalProperties":false}`),
		Annotations: map[string]any{"title": "Get the page template", "readOnlyHint": true, "destructiveHint": false, "idempotentHint": true, "openWorldHint": false},
	},
	{
		Name:        "list",
		Description: "List the files published in this Discord channel, with their URLs. In a channel that every member can read, the list leaves out the private files. When not every member can read the channel, the list has only its private files. A thread and its channel each have their own list.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{` + findPrivateSchema + `},"additionalProperties":false}`),
		Annotations: map[string]any{"title": "List artifacts", "readOnlyHint": true, "destructiveHint": false, "idempotentHint": true, "openWorldHint": false},
	},
	{
		Name:        "delete",
		Description: "Delete one published file in this Discord channel. In a channel that every member can read, a call without private reaches only the files that every member can open, and private true is refused. When not every member can read the channel, a call reaches only its private files, with or without private. When no file is at the path, the answer says so. A thread and its channel each have their own files.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{` + pathSchema + `,` + findPrivateSchema + `},"required":["path"],"additionalProperties":false}`),
		Annotations: map[string]any{"title": "Delete an artifact", "readOnlyHint": false, "destructiveHint": true, "idempotentHint": true, "openWorldHint": false},
	},
}
