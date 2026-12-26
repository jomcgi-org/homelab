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

// Share links are off: the chart gives the bridge no share secret, so the bridge
// takes a share block out of an answer with no word to the person (HOME-2689).
// The change that turns sharing on brings the old sentences back.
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
	"Share links for people outside the server are off: do not write a share block, and say that they are off when someone asks."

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
			Name string `json:"name"`
		}
		if err = strictDecode(p.Arguments, &a); err == nil {
			out, err = templateResult(a.Name)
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
	if t, ok := out.(texts); ok {
		return t.result()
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

const (
	pathText = `"path":{"type":"string","maxLength":200,"description":"File path under the channel, e.g. report.html or charts/q3.png. Letters, digits, '.', '_', '-'; up to 5 segments; extension .html .md .txt .csv .json or .png.`

	putPathSchema    = pathText + `"}`
	deletePathSchema = pathText + ` The path of an old .svg file works here too."}`
)

// houseFiles are frozen with house-3: the brief, the list of the templates and
// the page of each one. The README of the kit has the rule of a freeze
// (projects/shared/design-system/kit).
//
//go:embed house-3/brief.md house-3/templates.json house-3/*.html
var houseFiles embed.FS

// template is a whole page that the model adapts, and the question of a reader
// that such a page answers.
type template struct {
	Name     string `json:"name"`
	Question string `json:"question"`
	page     string
}

var (
	designBrief = houseFile("brief.md")
	templates   = readTemplates()
)

func houseFile(name string) string {
	file, err := houseFiles.ReadFile("house-3/" + name)
	if err != nil {
		panic(err)
	}
	return string(file)
}

func readTemplates() []template {
	var list []template
	if err := json.Unmarshal([]byte(houseFile("templates.json")), &list); err != nil || len(list) == 0 {
		panic(fmt.Sprintf("templates.json has no template (%v)", err))
	}
	for i := range list {
		list[i].page = houseFile(list[i].Name + ".html")
	}
	return list
}

func templateNames() []string {
	var names []string
	for _, t := range templates {
		names = append(names, t.Name)
	}
	return names
}

// texts is an answer of plain texts. It has no structuredContent, which holds
// each text a second time: a page has up to 35 kB, and the model client has a
// limit for a result.
type texts []string

func (t texts) result() map[string]any {
	content := []map[string]any{}
	for _, text := range t {
		content = append(content, map[string]any{"type": "text", "text": text})
	}
	return map[string]any{"content": content, "isError": false}
}

// templateResult returns the brief and the list of the templates, or the page of
// one template. The first text of each answer names the house version.
func templateResult(name string) (texts, error) {
	house := fmt.Sprintf("The house version is house-%d. Keep the link tag and the script tag of the page exactly as they are, with their integrity hashes.", newestHouse)
	if name == "" {
		list := "The templates, each with the question that it answers. Call template again with one name to get its page:"
		for _, t := range templates {
			list += "\n- " + t.Name + ": " + t.Question
		}
		return texts{house, designBrief, list}, nil
	}
	for _, t := range templates {
		if t.Name == name {
			return texts{house, t.page}, nil
		}
	}
	return nil, &ParamError{"name", "must be one of " + strings.Join(templateNames(), ", ")}
}

// templateSchema has the names of the templates as an enum.
func templateSchema() json.RawMessage {
	names, err := json.Marshal(templateNames())
	if err != nil {
		panic(err)
	}
	return json.RawMessage(`{"type":"object","properties":{"name":{"type":"string","enum":` + string(names) +
		`,"description":"The template whose page to return. Leave it out to get the brief and the list of the names."}},"additionalProperties":false}`)
}

// Tools is the fixed tool list.
var Tools = []Tool{
	{
		Name: "put",
		Description: fmt.Sprintf("Publish one file of this Discord channel and return its URL for Joe. Every member of the server can open it; with private true, only Joe can. Replaces a file at the same path, but in a channel that every member can read it never replaces a private file. To make a public file private, put it again with private true, then delete the public file. At most %d bytes. "+
			pageRule+"Start each new HTML page from the template tool and follow its brief. put checks an HTML page for faults: a missing link to the house stylesheet, an old house version, emoji, a style, a script or a link element of its own, a class that the design kit does not have, a figure with no claim or no source line, or a state with no word. A page with a fault can be refused: the answer is then an error that names each fault, and the page is not stored. A page that is stored with a fault has warnings in its result. Fix each fault and put the page again. "+
			"With the render gate on, put also opens a page of the design kit in a browser and measures it at 390 and 1360 px, light and dark. A page with a fault is not stored: the answer starts with NOT STORED, and each line has the state, the check, the element, the measured value and the limit. The answer has pictures of the page. Look at each picture before you post the link. "+
			"PNG content is base64 with encoding base64; other types are UTF-8 text.", MaxBytes),
		InputSchema: json.RawMessage(`{"type":"object","properties":{` + putPathSchema + `,` + putPrivateSchema + `,` +
			`"content":{"type":"string","description":"File content."},` +
			`"encoding":{"type":"string","enum":["utf-8","base64"],"default":"utf-8"}},` +
			`"required":["path","content"],"additionalProperties":false}`),
		Annotations: map[string]any{"title": "Publish an artifact", "readOnlyHint": false, "destructiveHint": true, "idempotentHint": true, "openWorldHint": false},
	},
	{
		Name:        "template",
		Description: "Return the start of an artifact page. Call it before each new HTML page; the house version changes. With no name it returns the design brief (read it first) and the names of the templates, each with the question that it answers. With a name it returns the whole page of that template. A page loads one stylesheet and one script, the design kit, which draws the charts and the flows from tables and lists. Replace the content of the page and publish it with put.",
		InputSchema: templateSchema(),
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
		InputSchema: json.RawMessage(`{"type":"object","properties":{` + deletePathSchema + `,` + findPrivateSchema + `},"required":["path"],"additionalProperties":false}`),
		Annotations: map[string]any{"title": "Delete an artifact", "readOnlyHint": false, "destructiveHint": true, "idempotentHint": true, "openWorldHint": false},
	},
}
