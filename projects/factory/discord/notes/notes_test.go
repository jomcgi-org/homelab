package notes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
	"github.com/jomcgi/homelab/projects/factory/discord/artifacts"
)

const (
	guild   = "1501965852042330302"
	other   = "1512814732392927463"
	channel = "1501965852042330999"
)

// fakeS3 keeps objects in memory and checks each request is signed. down
// makes every request fail.
type fakeS3 struct {
	mu      sync.Mutex
	objects map[string]string
	down    bool
}

func (f *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=GKtest/") {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	key, isObject := strings.CutPrefix(r.URL.Path, "/bosun-notes/")
	switch {
	case r.Method == http.MethodPut && isObject:
		body, _ := io.ReadAll(r.Body)
		f.objects[key] = string(body)
	case r.Method == http.MethodGet && isObject:
		body, ok := f.objects[key]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `<Error><Code>NoSuchKey</Code></Error>`)
			return
		}
		fmt.Fprint(w, body)
	case r.Method == http.MethodDelete && isObject:
		delete(f.objects, key)
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodGet && r.URL.Path == "/bosun-notes" && r.URL.Query().Get("list-type") == "2":
		// Pages of max-keys; the continuation token is the last key sent.
		prefix, after := r.URL.Query().Get("prefix"), r.URL.Query().Get("continuation-token")
		limit, _ := strconv.Atoi(r.URL.Query().Get("max-keys"))
		var keys []string
		for k := range f.objects {
			if strings.HasPrefix(k, prefix) && k > after {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		truncated := len(keys) > limit
		if truncated {
			keys = keys[:limit]
		}
		fmt.Fprintf(w, `<ListBucketResult><IsTruncated>%v</IsTruncated>`, truncated)
		if truncated {
			fmt.Fprintf(w, `<NextContinuationToken>%s</NextContinuationToken>`, keys[len(keys)-1])
		}
		for _, k := range keys {
			fmt.Fprintf(w, `<Contents><Key>%s</Key><Size>%d</Size></Contents>`, k, len(f.objects[k]))
		}
		fmt.Fprint(w, `</ListBucketResult>`)
	default:
		w.WriteHeader(http.StatusBadRequest)
	}
}

func (f *fakeS3) keys() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for k := range f.objects {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

type fakeVerifier struct{}

// Verify admits "good-<session>" as the homelab agent and
// "gloves-<session>" as the gloves-off agent.
func (fakeVerifier) Verify(_ context.Context, raw string) (actorjwt.Identity, error) {
	atespace := "discord-" + guild
	session, ok := strings.CutPrefix(raw, "good-")
	if !ok {
		atespace = glovesAtespace
		session, ok = strings.CutPrefix(raw, "gloves-")
	}
	if !ok {
		return actorjwt.Identity{}, &actorjwt.Error{Reason: actorjwt.ReasonSignature}
	}
	return actorjwt.Identity{Subject: "actor/" + atespace + "/session-" + session, Atespace: atespace, ActorName: "session-" + session}, nil
}

const glovesAtespace = "discord-unsafe"

func newStore(t *testing.T) (*Store, *fakeS3) {
	t.Helper()
	fake := &fakeS3{objects: map[string]string{}}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	client, err := artifacts.NewS3(srv.URL, "garage", "bosun-notes", "GKtest", "secret")
	if err != nil {
		t.Fatal(err)
	}
	clock := time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)
	return &Store{
		Bucket:  client,
		Servers: map[string]bool{guild: true, other: true},
		Now:     func() time.Time { clock = clock.Add(time.Second); return clock },
	}, fake
}

// setup serves the tools behind a fake bridge that knows session "s1" in
// guild and "s2" in other.
func setup(t *testing.T) (string, *fakeS3) {
	t.Helper()
	store, fake := newStore(t)
	bridge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sessions/s1":
			fmt.Fprintf(w, `{"server_id":%q,"channel_id":%q}`, guild, channel)
		case "/sessions/s2":
			fmt.Fprintf(w, `{"server_id":%q,"channel_id":%q}`, other, channel)
		case "/sessions/g1":
			fmt.Fprintf(w, `{"server_id":%q,"channel_id":%q}`, guild, channel)
		case "/sessions/s3":
			fmt.Fprintf(w, `{"server_id":"999999999999999999","channel_id":%q}`, channel)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(bridge.Close)
	h := &Handler{
		Store:     store,
		Places:    &BridgePlaces{URL: bridge.URL},
		Verifier:  fakeVerifier{},
		Log:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		GlovesOff: map[string]bool{glovesAtespace: true},
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv.URL, fake
}

func rpc(t *testing.T, url, token, method string, params any) (int, map[string]any) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	req, _ := http.NewRequest(http.MethodPost, url, strings.NewReader(string(body)))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

// call runs a tool as session and returns its structured result, or its
// error text with ok false.
func call(t *testing.T, url, session, tool string, args map[string]any) (map[string]any, string, bool) {
	t.Helper()
	return callAs(t, url, "good-"+session, tool, args)
}

// callAs is call with the caller's token: "good-<session>" or
// "gloves-<session>".
func callAs(t *testing.T, url, token, tool string, args map[string]any) (map[string]any, string, bool) {
	t.Helper()
	status, out := rpc(t, url, token, "tools/call", map[string]any{"name": tool, "arguments": args})
	if status != http.StatusOK {
		t.Fatalf("status %d", status)
	}
	res := out["result"].(map[string]any)
	if res["isError"] == true {
		return nil, res["content"].([]any)[0].(map[string]any)["text"].(string), false
	}
	return res["structuredContent"].(map[string]any), "", true
}

func mustCall(t *testing.T, url, session, tool string, args map[string]any) map[string]any {
	t.Helper()
	out, msg, ok := call(t, url, session, tool, args)
	if !ok {
		t.Fatalf("%s: %s", tool, msg)
	}
	return out
}

func TestRejectsCallersWithoutAValidActorJWT(t *testing.T) {
	url, _ := setup(t)
	for _, token := range []string{"", "bad"} {
		if status, _ := rpc(t, url, token, "tools/list", nil); status != http.StatusUnauthorized {
			t.Errorf("token %q: status %d, want 401", token, status)
		}
	}
}

func TestToolsListNamesNoServerArgument(t *testing.T) {
	url, _ := setup(t)
	_, out := rpc(t, url, "good-s1", "tools/list", nil)
	tools := out["result"].(map[string]any)["tools"].([]any)
	var names []string
	for _, raw := range tools {
		tool := raw.(map[string]any)
		names = append(names, tool["name"].(string))
		props := tool["inputSchema"].(map[string]any)["properties"].(map[string]any)
		for _, p := range []string{"server", "server_id", "guild"} {
			if _, ok := props[p]; ok {
				t.Errorf("%s takes %s", tool["name"], p)
			}
		}
	}
	want := "notes_list notes_read notes_search notes_write notes_append notes_delete memory_read memory_write handoff_read handoff_write"
	if strings.Join(names, " ") != want {
		t.Errorf("tools = %v", names)
	}
}

// The server comes from the session the bridge recorded, and an argument
// naming another server is refused.
func TestEachSessionWorksInItsOwnServersVault(t *testing.T) {
	url, fake := setup(t)
	mustCall(t, url, "s1", "notes_write", map[string]any{"path": "Groceries", "content": "- milk"})
	mustCall(t, url, "s2", "notes_write", map[string]any{"path": "Groceries", "content": "- tea"})
	if got := fake.keys(); strings.Join(got, " ") != guild+"/Groceries.md "+other+"/Groceries.md" && strings.Join(got, " ") != other+"/Groceries.md "+guild+"/Groceries.md" {
		t.Fatalf("keys = %v", got)
	}
	if r := mustCall(t, url, "s1", "notes_read", map[string]any{"path": "Groceries.md"}); r["content"] != "- milk" {
		t.Errorf("s1 read %v", r)
	}
	if _, msg, ok := call(t, url, "s1", "notes_read", map[string]any{"path": "Groceries", "server": other}); ok || !strings.Contains(msg, "unknown field") {
		t.Errorf("server argument: ok=%v %q", ok, msg)
	}
	if _, msg, ok := call(t, url, "s1", "notes_read", map[string]any{"path": "../" + other + "/Groceries"}); ok || !strings.Contains(msg, "path") {
		t.Errorf("path escape: ok=%v %q", ok, msg)
	}
	// A session the bridge does not know, or a server off the allowlist,
	// gets no vault.
	for _, s := range []string{"unknown", "s3"} {
		if _, _, ok := call(t, url, s, "notes_list", map[string]any{}); ok {
			t.Errorf("session %s listed a vault", s)
		}
	}
}

func TestWriteAppendListSearch(t *testing.T) {
	url, fake := setup(t)
	mustCall(t, url, "s1", "notes_write", map[string]any{"path": "Trips/Skye 2027", "content": "Ferry from [[Mallaig]].\nBook early."})
	if _, msg, ok := call(t, url, "s1", "notes_write", map[string]any{"path": "Trips/Skye 2027.md", "content": "x"}); ok || !strings.Contains(msg, "exists") {
		t.Errorf("overwrite without replace: ok=%v %q", ok, msg)
	}
	r := mustCall(t, url, "s1", "notes_write", map[string]any{"path": "Trips/Skye 2027.md", "content": "Ferry from [[Mallaig]].", "replace": true})
	if r["replaced"] != true {
		t.Errorf("replace = %v", r)
	}
	mustCall(t, url, "s1", "notes_append", map[string]any{"path": "Trips/Skye 2027", "content": "Midges in June."})
	mustCall(t, url, "s1", "notes_append", map[string]any{"path": "Mallaig", "content": "Port town."})
	got := mustCall(t, url, "s1", "notes_read", map[string]any{"path": "Trips/Skye 2027"})["content"]
	if got != "Ferry from [[Mallaig]].\nMidges in June." {
		t.Errorf("after append: %q", got)
	}
	// The replaced version is kept.
	var history []string
	for _, k := range fake.keys() {
		if strings.HasPrefix(k, guild+"/.history/Trips/Skye 2027/") {
			history = append(history, fake.objects[k])
		}
	}
	if len(history) != 1 || history[0] != "Ferry from [[Mallaig]].\nBook early." {
		t.Errorf("history = %q", history)
	}
	list := mustCall(t, url, "s1", "notes_list", map[string]any{})["notes"].([]any)
	if len(list) != 2 {
		t.Errorf("list = %v, want two notes without .history", list)
	}
	trips := mustCall(t, url, "s1", "notes_list", map[string]any{"folder": "Trips"})["notes"].([]any)
	if len(trips) != 1 || trips[0].(map[string]any)["path"] != "Trips/Skye 2027.md" {
		t.Errorf("folder list = %v", trips)
	}
	hits := mustCall(t, url, "s1", "notes_search", map[string]any{"query": "MIDGES"})["hits"].([]any)
	if len(hits) != 1 || !strings.Contains(hits[0].(map[string]any)["snippet"].(string), "Midges in June") {
		t.Errorf("search = %v", hits)
	}
	if hits := mustCall(t, url, "s1", "notes_search", map[string]any{"query": "mallaig"})["hits"].([]any); len(hits) != 2 {
		t.Errorf("search by name and text = %v", hits)
	}
	if hits := mustCall(t, url, "s2", "notes_search", map[string]any{"query": "midges"})["hits"].([]any); len(hits) != 0 {
		t.Errorf("other server found %v", hits)
	}
}

func TestReservedFoldersAreReadOnly(t *testing.T) {
	url, _ := setup(t)
	for _, p := range []string{"_hermes/MEMORY.md", ".trash/x", ".history/x/y", "_hermes/new"} {
		for _, tool := range []string{"notes_write", "notes_append"} {
			if _, _, ok := call(t, url, "s1", tool, map[string]any{"path": p, "content": "x"}); ok {
				t.Errorf("%s %s succeeded", tool, p)
			}
		}
		if _, _, ok := call(t, url, "s1", "notes_delete", map[string]any{"path": p}); ok {
			t.Errorf("delete %s succeeded", p)
		}
	}
}

// Delete moves a note to .trash/, adds a time to a taken name, and hides it
// from list and search unless asked.
func TestDeleteMovesToTrash(t *testing.T) {
	url, fake := setup(t)
	mustCall(t, url, "s1", "notes_write", map[string]any{"path": "Ideas", "content": "first idea"})
	r := mustCall(t, url, "s1", "notes_delete", map[string]any{"path": "Ideas"})
	if r["trashedAs"] != ".trash/Ideas.md" {
		t.Errorf("first delete = %v", r)
	}
	mustCall(t, url, "s1", "notes_write", map[string]any{"path": "Ideas", "content": "second idea"})
	r = mustCall(t, url, "s1", "notes_delete", map[string]any{"path": "Ideas"})
	second, _ := r["trashedAs"].(string)
	if !strings.HasPrefix(second, ".trash/Ideas.2026") || !strings.HasSuffix(second, "Z.md") {
		t.Errorf("second delete = %v", r)
	}
	fake.mu.Lock()
	first, kept := fake.objects[guild+"/.trash/Ideas.md"], fake.objects[guild+"/"+second]
	_, live := fake.objects[guild+"/Ideas.md"]
	fake.mu.Unlock()
	if first != "first idea" || kept != "second idea" || live {
		t.Errorf("trash = %q %q, live %v", first, kept, live)
	}
	if n := mustCall(t, url, "s1", "notes_list", map[string]any{})["notes"].([]any); len(n) != 0 {
		t.Errorf("list shows trash: %v", n)
	}
	if n := mustCall(t, url, "s1", "notes_list", map[string]any{"include_trash": true})["notes"].([]any); len(n) != 2 {
		t.Errorf("list with trash = %v", n)
	}
	if h := mustCall(t, url, "s1", "notes_search", map[string]any{"query": "idea"})["hits"].([]any); len(h) != 0 {
		t.Errorf("search shows trash: %v", h)
	}
	if h := mustCall(t, url, "s1", "notes_search", map[string]any{"query": "idea", "include_trash": true})["hits"].([]any); len(h) != 2 {
		t.Errorf("search with trash = %v", h)
	}
	if r := mustCall(t, url, "s1", "notes_read", map[string]any{"path": ".trash/Ideas.md"}); r["content"] != "first idea" {
		t.Errorf("read trash = %v", r)
	}
	if _, _, ok := call(t, url, "s1", "notes_delete", map[string]any{"path": "Ideas"}); ok {
		t.Error("deleting a missing note succeeded")
	}
}

// memory_write replaces a file only from its current version; a stale base
// changes nothing and returns the newer copy.
func TestMemoryWriteChecksTheVersion(t *testing.T) {
	url, fake := setup(t)
	r := mustCall(t, url, "s1", "memory_read", map[string]any{"file": "MEMORY.md"})
	if r["content"] != "" || r["version"] != "" {
		t.Fatalf("missing file = %v", r)
	}
	w := mustCall(t, url, "s1", "memory_write", map[string]any{"file": "MEMORY.md", "content": "a", "base_version": ""})
	v1 := w["version"].(string)
	if v1 != Version("a", true) {
		t.Fatalf("version = %v", w)
	}
	stale := mustCall(t, url, "s1", "memory_write", map[string]any{"file": "MEMORY.md", "content": "b", "base_version": ""})
	if stale["conflict"] != true || stale["content"] != "a" || stale["version"] != v1 {
		t.Fatalf("stale write = %v", stale)
	}
	mustCall(t, url, "s1", "memory_write", map[string]any{"file": "MEMORY.md", "content": "a\nb", "base_version": v1})
	fake.mu.Lock()
	current := fake.objects[guild+"/_hermes/MEMORY.md"]
	var kept int
	for k := range fake.objects {
		if strings.HasPrefix(k, guild+"/.history/_hermes/MEMORY/") {
			kept++
		}
	}
	fake.mu.Unlock()
	if current != "a\nb" || kept != 1 {
		t.Errorf("current %q, kept %d", current, kept)
	}
	if _, _, ok := call(t, url, "s1", "memory_read", map[string]any{"file": "SOUL.md"}); ok {
		t.Error("read SOUL.md")
	}
	// Members read the files as notes.
	if r := mustCall(t, url, "s1", "notes_read", map[string]any{"path": "_hermes/MEMORY.md"}); r["content"] != "a\nb" {
		t.Errorf("notes_read memory = %v", r)
	}
}

// Concurrent appends to one note lose nothing: one replica, one lock a key.
func TestConcurrentAppendsKeepEveryLine(t *testing.T) {
	store, _ := newStore(t)
	ctx := context.Background()
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := store.Append(ctx, guild, "Log", fmt.Sprintf("line %d", i)); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	r, err := store.Read(ctx, guild, "Log")
	if err != nil {
		t.Fatal(err)
	}
	if n := len(strings.Split(r.Content, "\n")); n != 20 {
		t.Errorf("%d lines, want 20", n)
	}
}

func TestStorageErrorsReachTheCallerAsAToolError(t *testing.T) {
	url, fake := setup(t)
	fake.mu.Lock()
	fake.down = true
	fake.mu.Unlock()
	if _, msg, ok := call(t, url, "s1", "notes_list", map[string]any{}); ok || msg != "Storage error; try again." {
		t.Errorf("outage: ok=%v %q", ok, msg)
	}
}

func TestCleanPath(t *testing.T) {
	for in, want := range map[string]string{
		"Groceries":           "Groceries.md",
		"Trips/Skye 2027.MD":  "Trips/Skye 2027.md",
		"/Ideas.md":           "Ideas.md",
		"v1.2 notes":          "v1.2 notes.md",
		"Café (old)":          "Café (old).md",
		"_hermes/USER.md":     "_hermes/USER.md",
		".trash/Ideas.md|res": "",
	} {
		reserved := strings.HasSuffix(in, "|res")
		got, err := CleanPath(strings.TrimSuffix(in, "|res"), reserved)
		if reserved {
			want = ".trash/Ideas.md"
		}
		if err != nil || got != want {
			t.Errorf("CleanPath(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "../x", "a/../b", ".trash/x", "a//b", "a/ lead", "a/b/c/d/e/f/g/h/i", strings.Repeat("a", 201), "x\x00y", ".hidden"} {
		var pe *ParamError
		if _, err := CleanPath(in, false); !errors.As(err, &pe) {
			t.Errorf("CleanPath(%q) err = %v, want a ParamError", in, err)
		}
	}
}

// Many trash and history objects sort before the notes; a listing pages
// past them.
func TestListPagesPastHiddenFolders(t *testing.T) {
	url, fake := setup(t)
	fake.mu.Lock()
	for i := range 2500 {
		fake.objects[fmt.Sprintf("%s/.history/Log/%05d.md", guild, i)] = "old"
	}
	fake.mu.Unlock()
	mustCall(t, url, "s1", "notes_write", map[string]any{"path": "Groceries", "content": "milk"})
	list := mustCall(t, url, "s1", "notes_list", map[string]any{})
	if n := list["notes"].([]any); len(n) != 1 || list["truncated"] == true {
		t.Fatalf("list = %v", list)
	}
	if h := mustCall(t, url, "s1", "notes_search", map[string]any{"query": "milk"})["hits"].([]any); len(h) != 1 {
		t.Errorf("search = %v", h)
	}
}

// A bridge that fails is a storage error, not a missing vault.
func TestABridgeFailureIsAStorageError(t *testing.T) {
	store, _ := newStore(t)
	bridge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	t.Cleanup(bridge.Close)
	h := &Handler{Store: store, Places: &BridgePlaces{URL: bridge.URL}, Verifier: fakeVerifier{}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	if _, msg, ok := call(t, srv.URL, "s1", "notes_list", map[string]any{}); ok || msg != "Storage error; try again." {
		t.Errorf("bridge down: ok=%v %q", ok, msg)
	}
}

// A deep note's trash and history copies can still be read back.
func TestDeepNotesCanBeReadBackFromTrashAndHistory(t *testing.T) {
	url, _ := setup(t)
	// 8 segments, 194 characters with .md: the most a note may have.
	seg := strings.Repeat("n", 23)
	deep := strings.Repeat(seg+"/", 7) + seg
	mustCall(t, url, "s1", "notes_write", map[string]any{"path": deep, "content": "one"})
	mustCall(t, url, "s1", "notes_write", map[string]any{"path": deep, "content": "two", "replace": true})
	mustCall(t, url, "s1", "notes_delete", map[string]any{"path": deep})
	mustCall(t, url, "s1", "notes_write", map[string]any{"path": deep, "content": "three"})
	trashed := mustCall(t, url, "s1", "notes_delete", map[string]any{"path": deep})["trashedAs"].(string)
	all := mustCall(t, url, "s1", "notes_list", map[string]any{"include_trash": true})["notes"].([]any)
	if len(all) != 3 {
		t.Fatalf("list = %v", all)
	}
	for _, n := range all {
		p := n.(map[string]any)["path"].(string)
		if _, msg, ok := call(t, url, "s1", "notes_read", map[string]any{"path": p}); !ok {
			t.Errorf("read %s: %s", p, msg)
		}
	}
	if !strings.HasPrefix(trashed, ".trash/") {
		t.Errorf("trashed as %q", trashed)
	}
}

// A channel's handoff note (HOME-944) is at _hermes/channels/<channel>.md:
// the channel and server come from the bridge's record of the session, the
// newest write replaces it, and members read it as a note.
func TestHandoffNoteIsPerChannelAndOverwritten(t *testing.T) {
	url, fake := setup(t)
	if r := mustCall(t, url, "s1", "handoff_read", map[string]any{}); r["content"] != "" || r["channel_id"] != channel {
		t.Fatalf("missing note = %v", r)
	}
	mustCall(t, url, "s1", "handoff_write", map[string]any{"content": "first summary"})
	mustCall(t, url, "s1", "handoff_write", map[string]any{"content": "second summary"})
	if r := mustCall(t, url, "s1", "handoff_read", map[string]any{}); r["content"] != "second summary" {
		t.Fatalf("note = %v", r)
	}
	fake.mu.Lock()
	got := fake.objects[guild+"/_hermes/channels/"+channel+".md"]
	var kept int
	for k := range fake.objects {
		if strings.Contains(k, ".history/") {
			kept++
		}
	}
	fake.mu.Unlock()
	if got != "second summary" || kept != 0 {
		t.Errorf("stored %q, %d old versions", got, kept)
	}
	// Another server's session reads its own server's note, not this one.
	if r := mustCall(t, url, "s2", "handoff_read", map[string]any{}); r["content"] != "" {
		t.Errorf("other server read %v", r)
	}
	if r := mustCall(t, url, "s1", "notes_read", map[string]any{"path": "_hermes/channels/" + channel + ".md"}); r["content"] != "second summary" {
		t.Errorf("notes_read handoff = %v", r)
	}
	for _, bad := range []map[string]any{
		{"content": ""},
		{"content": strings.Repeat("x", MaxHandoffBytes+1)},
		{"content": "x", "channel_id": "1"},
	} {
		if _, _, ok := call(t, url, "s1", "handoff_write", bad); ok {
			t.Errorf("accepted handoff_write %v", bad)
		}
	}
}

// Gloves-off is one-way (HOME-938): the gloves-off agent reads the vault but
// writes only under gloves-off/, and the homelab agent never sees, reads or
// changes that folder, its trash or its history.
func TestGlovesOffNotesNeverReachTheNormalAgent(t *testing.T) {
	url, fake := setup(t)
	mustCall(t, url, "s1", "notes_write", map[string]any{"path": "Trips/Skye", "content": "Ferry from Mallaig."})
	if got, _, ok := callAs(t, url, "gloves-g1", "notes_read", map[string]any{"path": "Trips/Skye"}); !ok || got["content"] != "Ferry from Mallaig." {
		t.Errorf("gloves-off read of a normal note = %v, %v", got, ok)
	}
	for tool, args := range map[string]map[string]any{
		"notes_write":  {"path": "Trips/Skye", "content": "spicy", "replace": true},
		"notes_append": {"path": "Trips/Skye", "content": "spicy"},
	} {
		if _, msg, ok := callAs(t, url, "gloves-g1", tool, args); ok || !strings.Contains(msg, "only under gloves-off/") {
			t.Errorf("gloves-off %s outside its folder: ok=%v %q", tool, ok, msg)
		}
	}
	if _, _, ok := callAs(t, url, "gloves-g1", "notes_delete", map[string]any{"path": "Trips/Skye"}); ok {
		t.Error("gloves-off deleted a normal note")
	}
	if _, msg, ok := callAs(t, url, "gloves-g1", "notes_write", map[string]any{"path": "gloves-off/joke", "content": "the spicy joke"}); !ok {
		t.Fatalf("gloves-off write: %s", msg)
	}
	mustCallAs := func(tool string, args map[string]any) map[string]any {
		out, msg, ok := callAs(t, url, "gloves-g1", tool, args)
		if !ok {
			t.Fatalf("gloves-off %s: %s", tool, msg)
		}
		return out
	}
	mustCallAs("notes_write", map[string]any{"path": "gloves-off/joke", "content": "the spicier joke", "replace": true})
	mustCallAs("notes_write", map[string]any{"path": "gloves-off/gone", "content": "spicy and gone"})
	mustCallAs("notes_delete", map[string]any{"path": "gloves-off/gone"})
	if hits := mustCallAs("notes_search", map[string]any{"query": "spic"})["hits"].([]any); len(hits) != 1 {
		t.Errorf("gloves-off search = %v, want its own note", hits)
	}
	// The homelab agent: no list entry, search hit, read or write, trash
	// and history included.
	for _, trash := range []bool{false, true} {
		for _, n := range mustCall(t, url, "s1", "notes_list", map[string]any{"include_trash": trash})["notes"].([]any) {
			if p := n.(map[string]any)["path"].(string); strings.Contains(p, GlovesOff) {
				t.Errorf("normal list (trash %v) shows %s", trash, p)
			}
		}
		if hits := mustCall(t, url, "s1", "notes_search", map[string]any{"query": "spic", "include_trash": trash})["hits"].([]any); len(hits) != 0 {
			t.Errorf("normal search (trash %v) found %v", trash, hits)
		}
	}
	if list := mustCall(t, url, "s1", "notes_list", map[string]any{"folder": GlovesOff})["notes"].([]any); len(list) != 0 {
		t.Errorf("normal list of gloves-off/ = %v", list)
	}
	var copies []string
	for _, k := range fake.keys() {
		if rel := strings.TrimPrefix(k, guild+"/"); GlovesPath(rel) && rel != GlovesOff+"/joke.md" {
			copies = append(copies, rel)
		}
	}
	if len(copies) != 2 {
		t.Fatalf("trash and history copies = %v", copies)
	}
	for _, p := range append(copies, GlovesOff+"/joke") {
		if _, msg, ok := call(t, url, "s1", "notes_read", map[string]any{"path": p}); ok || !strings.Contains(msg, "no note") {
			t.Errorf("normal read %s: ok=%v %q", p, ok, msg)
		}
	}
	for _, tool := range []string{"notes_write", "notes_append", "notes_delete"} {
		if _, _, ok := call(t, url, "s1", tool, map[string]any{"path": GlovesOff + "/joke", "content": "x"}); ok {
			t.Errorf("normal %s in gloves-off/ succeeded", tool)
		}
	}
}

// The gloves-off agent has no Hermes memory or handoff note: either would
// seed the normal agent's next session.
func TestGlovesOffHasNoMemoryOrHandoff(t *testing.T) {
	url, fake := setup(t)
	for tool, args := range map[string]map[string]any{
		"memory_read":   {"file": "MEMORY.md"},
		"memory_write":  {"file": "MEMORY.md", "content": "spicy", "base_version": ""},
		"handoff_read":  {},
		"handoff_write": {"content": "spicy"},
	} {
		if _, msg, ok := callAs(t, url, "gloves-g1", tool, args); ok || !strings.Contains(msg, "no Hermes memory") {
			t.Errorf("gloves-off %s: ok=%v %q", tool, ok, msg)
		}
	}
	for _, k := range fake.keys() {
		if strings.Contains(fake.objects[k], "spicy") {
			t.Errorf("stored %s", k)
		}
	}
}

func TestAppendAtNoteLimit(t *testing.T) {
	for _, tc := range []struct {
		name     string
		initial  string
		overflow bool
	}{
		{"exact limit including separator", strings.Repeat("x", MaxNoteBytes-2), false},
		{"existing newline at limit", strings.Repeat("x", MaxNoteBytes-2) + "\n", false},
		{"separator exceeds limit", strings.Repeat("x", MaxNoteBytes-1), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := newStore(t)
			ctx := context.Background()
			if _, err := s.Write(ctx, guild, "limit.md", tc.initial, false); err != nil {
				t.Fatal(err)
			}
			_, err := s.Append(ctx, guild, "limit.md", "y")
			want := tc.initial
			if tc.overflow {
				var pe *ParamError
				if !errors.As(err, &pe) || pe.Param != "content" {
					t.Fatalf("append error = %v, want content error", err)
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				want = strings.TrimSuffix(want, "\n") + "\ny"
			}
			got, err := s.Read(ctx, guild, "limit.md")
			if err != nil || got.Content != want {
				t.Fatalf("read returned %d bytes, want expected %d-byte content, err = %v", len(got.Content), len(want), err)
			}
		})
	}
}

func TestLiteralSearch(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	if _, err := s.Write(ctx, guild, "example.md", `a.*b aXXb C:\notes "quoted" 100%_`, false); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		query   string
		matches int
	}{
		{`a.*b`, 1}, {`C:\NOTES`, 1}, {`"quoted"`, 1}, {`%_`, 1}, {`a.+b`, 0},
	} {
		t.Run(tc.query, func(t *testing.T) {
			got, err := s.Search(ctx, guild, tc.query, false, false)
			if err != nil {
				t.Fatal(err)
			}
			if tc.matches == 0 {
				if got.Hits == nil || len(got.Hits) != 0 || got.Truncated {
					t.Fatalf("expected empty results, got %+v", got)
				}
				return
			}
			if len(got.Hits) != 1 || got.Hits[0].Path != "example.md" || got.Hits[0].Matches != tc.matches {
				t.Fatalf("unexpected results: %+v", got)
			}
		})
	}
}

func TestDeleteEmptyNote(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	if _, err := s.Write(ctx, guild, "empty.md", "", false); err != nil {
		t.Fatal(err)
	}
	deleted, err := s.Delete(ctx, guild, "empty.md")
	if err != nil {
		t.Fatal(err)
	}
	trash, err := s.Read(ctx, guild, deleted.TrashAt)
	if err != nil || trash.Content != "" {
		t.Fatalf("trash = %+v, err = %v", trash, err)
	}
	list, err := s.List(ctx, guild, "", false, false)
	if err != nil || list.Notes == nil || len(list.Notes) != 0 || list.Truncated {
		t.Fatalf("visible notes = %+v, err = %v", list, err)
	}
}
