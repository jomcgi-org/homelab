package artifacts

import (
	"context"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
	"github.com/jomcgi/homelab/projects/factory/discord/turnplace"
)

const (
	guild   = "111111111111111111"
	channel = "222222222222222222"
)

// roomy are limits that no test reaches by accident.
var roomy = Limits{Server: Limit{Bytes: 1 << 30, Files: 10000}, Private: Limit{Bytes: 1 << 30, Files: 10000}}

// fakeS3 keeps objects in memory and checks each request is signed. As Garage does,
// it returns pages of at most 1,000 keys.
type fakeS3 struct {
	mu      sync.Mutex
	objects map[string]stored
}

type stored struct {
	body        []byte
	contentType string
}

func (f *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=GKtest/") ||
		r.Header.Get("X-Amz-Content-Sha256") == "" {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	key, isObject := strings.CutPrefix(r.URL.Path, "/bosun-artifacts/")
	switch {
	case r.Method == http.MethodPut && isObject:
		body, _ := io.ReadAll(r.Body)
		f.objects[key] = stored{body, r.Header.Get("Content-Type")}
	case r.Method == http.MethodDelete && isObject:
		delete(f.objects, key)
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodGet && r.URL.Path == "/bosun-artifacts" && r.URL.Query().Get("list-type") == "2":
		// The continuation token is the last key of the page before.
		prefix, after := r.URL.Query().Get("prefix"), r.URL.Query().Get("continuation-token")
		var keys []string
		for k := range f.objects {
			if strings.HasPrefix(k, prefix) && k > after {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		limit, err := strconv.Atoi(r.URL.Query().Get("max-keys"))
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		limit = min(limit, 1000)
		truncated := limit > 0 && len(keys) > limit
		keys = keys[:min(limit, len(keys))]
		fmt.Fprintf(w, `<ListBucketResult><IsTruncated>%t</IsTruncated>`, truncated)
		if truncated {
			fmt.Fprintf(w, `<NextContinuationToken>%s</NextContinuationToken>`, keys[limit-1])
		}
		for _, k := range keys {
			fmt.Fprintf(w, `<Contents><Key>%s</Key><Size>%d</Size></Contents>`, k, len(f.objects[k].body))
		}
		fmt.Fprint(w, `</ListBucketResult>`)
	default:
		w.WriteHeader(http.StatusBadRequest)
	}
}

// fakeVerifier accepts a token that lists its audiences (tokenFor), and "good",
// the token of a turn in an open channel.
type fakeVerifier struct{}

func tokenFor(audiences ...string) string {
	return "aud:" + strings.Join(append([]string{"bosun-artifacts"}, audiences...), ",")
}

func (fakeVerifier) VerifyAudiences(_ context.Context, raw string) (actorjwt.Identity, []string, error) {
	if raw == "good" {
		raw = tokenFor("bosun-place:" + guild + "/" + channel)
	}
	audiences, ok := strings.CutPrefix(raw, "aud:")
	if !ok {
		return actorjwt.Identity{}, nil, &actorjwt.Error{Reason: actorjwt.ReasonSignature}
	}
	return actorjwt.Identity{Subject: "actor/factory-discord-agent/session-x"}, strings.Split(audiences, ","), nil
}

func setup(t *testing.T) (*httptest.Server, *fakeS3) {
	t.Helper()
	fake := &fakeS3{objects: map[string]stored{}}
	s3srv := httptest.NewServer(fake)
	t.Cleanup(s3srv.Close)
	client, err := NewS3(s3srv.URL, "garage", "bosun-artifacts", "GKtest", "secret")
	if err != nil {
		t.Fatal(err)
	}
	h := &Handler{
		Store:    &Store{S3: client, BaseURL: "https://artifact.jomcgi.dev", Servers: map[string]bool{guild: true}, Limits: roomy},
		Verifier: fakeVerifier{},
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv, fake
}

func rpc(t *testing.T, url, token, method string, params any) (int, map[string]any) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	// A lock that is not given back fails one test, and not the whole package.
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(string(body)))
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

func call(t *testing.T, url, tool string, args map[string]any) map[string]any {
	t.Helper()
	return callAs(t, url, "good", tool, args)
}

func callAs(t *testing.T, url, token, tool string, args map[string]any) map[string]any {
	t.Helper()
	status, out := rpc(t, url, token, "tools/call", map[string]any{"name": tool, "arguments": args})
	if status != http.StatusOK {
		t.Fatalf("status %d", status)
	}
	return out["result"].(map[string]any)
}

func TestRejectsCallersWithoutAValidActorJWT(t *testing.T) {
	srv, fake := setup(t)
	for _, token := range []string{"", "bad"} {
		status, _ := rpc(t, srv.URL, token, "tools/call", map[string]any{"name": "put", "arguments": map[string]any{
			"path": "a.html", "content": "x",
		}})
		if status != http.StatusUnauthorized {
			t.Errorf("token %q: status %d, want 401", token, status)
		}
	}
	if len(fake.objects) != 0 {
		t.Fatalf("unauthenticated put stored %v", fake.objects)
	}
}

func TestRejectsBrowserOrigins(t *testing.T) {
	srv, _ := setup(t)
	req, _ := http.NewRequest(http.MethodPost, srv.URL, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	req.Header.Set("Authorization", "Bearer good")
	req.Header.Set("Origin", "https://artifact.jomcgi.dev")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status %d, want 403", resp.StatusCode)
	}
}

func TestInitializeAndToolsList(t *testing.T) {
	srv, _ := setup(t)
	_, out := rpc(t, srv.URL, "good", "initialize", map[string]any{"protocolVersion": "2025-06-18"})
	if v := out["result"].(map[string]any)["protocolVersion"]; v != "2025-06-18" {
		t.Fatalf("protocolVersion %v", v)
	}
	_, out = rpc(t, srv.URL, "good", "tools/list", nil)
	var names []string
	for _, tool := range out["result"].(map[string]any)["tools"].([]any) {
		names = append(names, tool.(map[string]any)["name"].(string))
	}
	if strings.Join(names, ",") != "put,template,list,delete" {
		t.Fatalf("tools %v", names)
	}
}

// textsOf returns the texts of a good answer that has only texts.
func textsOf(t *testing.T, res map[string]any) []string {
	t.Helper()
	if _, ok := res["structuredContent"]; ok || res["isError"] != false {
		t.Fatalf("not a plain answer: %.300v", res)
	}
	var texts []string
	for _, item := range res["content"].([]any) {
		item := item.(map[string]any)
		if item["type"] != "text" {
			t.Fatalf("content of type %v", item["type"])
		}
		texts = append(texts, item["text"].(string))
	}
	return texts
}

func TestTemplateGivesTheBriefAndEachPage(t *testing.T) {
	srv, _ := setup(t)
	got := textsOf(t, call(t, srv.URL, "template", map[string]any{}))
	if len(got) != 3 || got[1] != designBrief || !strings.HasPrefix(got[1], "Design brief for artifact pages (house-3)\n") {
		t.Fatalf("answer %.300q", got)
	}
	house := fmt.Sprintf("The house version is house-%d. ", newestHouse)
	if !strings.HasPrefix(got[0], house) || strings.Contains(got[0], "\n") {
		t.Errorf("house %q", got[0])
	}
	want := []string{"report", "explainer", "decision", "console", "charts"}
	if !slices.Equal(templateNames(), want) {
		t.Errorf("templates %q, want %q", templateNames(), want)
	}
	for _, c := range templates {
		if !strings.Contains(got[2], "\n- "+c.Name+": "+c.Question) {
			t.Errorf("the list does not have %s: %q", c.Name, got[2])
		}
		page := textsOf(t, call(t, srv.URL, "template", map[string]any{"name": c.Name}))
		if len(page) != 2 || page[0] != got[0] || page[1] != c.page || !strings.HasPrefix(c.page, "<!doctype html>") {
			t.Errorf("%s: answer %.300q", c.Name, page)
		}
	}

	_, out := rpc(t, srv.URL, "good", "tools/list", nil)
	for _, tool := range out["result"].(map[string]any)["tools"].([]any) {
		if tool := tool.(map[string]any); tool["name"] == "template" {
			name := tool["inputSchema"].(map[string]any)["properties"].(map[string]any)["name"].(map[string]any)
			if fmt.Sprint(name["enum"]) != fmt.Sprint(want) {
				t.Errorf("enum %v", name["enum"])
			}
		}
	}
	for text, args := range map[string]map[string]any{
		`Invalid arguments: unknown field "example"`:                                {"example": "report"},
		"Invalid name: must be one of report, explainer, decision, console, charts": {"name": "comparison"},
	} {
		res := call(t, srv.URL, "template", args)
		if got := res["content"].([]any)[0].(map[string]any)["text"]; res["isError"] != true || got != text {
			t.Errorf("template took %v: %v", args, res)
		}
	}
}

// The two tags of the kit are the only files that a page loads. So it works under
// the content policy, and each file is one that the service serves.
func TestATemplateLoadsOnlyTheHouseFiles(t *testing.T) {
	// LIB_NAMES is set only under Bazel.
	if served := strings.Fields(os.Getenv("LIB_NAMES")); len(served) > 0 &&
		(!slices.Contains(served, "house-3.css") || !slices.Contains(served, "house-3.js")) {
		t.Errorf("libs.bzl does not have the two files of house-3: %q", served)
	}
	want := []string{kitLinkTag, kitScriptTag}
	tags := regexp.MustCompile(`<link\b[^>]*>|<script\b[^>]*>(?:</script>)?`)
	for _, c := range templates {
		if got := tags.FindAllString(c.page, -1); !slices.Equal(got, want) {
			t.Errorf("%s: tags %q, want %q", c.Name, got, want)
		}
		for _, other := range []string{" src=", "@import", "url("} {
			if n := strings.Count(c.page, other); n != strings.Count(want[1], other) {
				t.Errorf("%s has %q %d times", c.Name, other, n)
			}
		}
	}
}

func sri(file []byte) string {
	sum := sha512.Sum384(file)
	return "sha384-" + base64.StdEncoding.EncodeToString(sum[:])
}

// Each template has the two tags with these hashes, so it pins the file that the
// service serves.
func TestTheHashesAreThoseOfTheHouseFiles(t *testing.T) {
	for name, hash := range map[string]string{"HOUSE_CSS": kitCSSHash, "HOUSE_JS": kitJSHash} {
		path := os.Getenv(name)
		if path == "" {
			t.Fatalf("%s names no file; the BUILD file sets it", name)
		}
		file, err := os.ReadFile(filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv("TEST_WORKSPACE"), path))
		if err != nil {
			t.Fatal(err)
		}
		if got := sri(file); got != hash {
			t.Errorf("%s has the hash %s, and the lint has %s", path, got, hash)
		}
	}
}

func TestTheWordsOfHouse3AreFrozen(t *testing.T) {
	const want = "sha384-pFIgwluR3QhcbrCYA86SYlvHU13EnE4GlmvALqGTv6sHHMHG7q5OqVXWURXat+A9"
	if got := sri(kitWordsFile); got != want {
		t.Errorf("house-3/kit-words.json has the hash %s, want %s. A file of house-3 never changes: make a new house version", got, want)
	}
}

// The frozen brief, words and pages agree. The living brief of the kit has a test
// of its own there.
func TestTheFrozenBriefAgreesWithTheFrozenFiles(t *testing.T) {
	find := func(pattern string) []string {
		t.Helper()
		m := regexp.MustCompile(pattern).FindStringSubmatch(designBrief)
		if m == nil {
			t.Fatalf("the brief has no %s", pattern)
		}
		return m[1:]
	}
	var named []string
	for _, m := range regexp.MustCompile(`(?m)^- "([^"]*)".* \((\w+)\)$`).FindAllStringSubmatch(designBrief, -1) {
		named = append(named, m[2]+": "+m[1])
	}
	named = append(named, find(`The template "(\w+)" shows each chart form`)[0])
	var want []string
	for _, c := range templates {
		if c.Name == "charts" {
			want = append(want, c.Name)
		} else {
			want = append(want, c.Name+": "+c.Question)
		}
	}
	if !slices.Equal(named, want) {
		t.Errorf("the brief names %q, want %q", named, want)
	}
	for _, m := range regexp.MustCompile(`(?m)^- [\w -]+: (\w+), with `).FindAllStringSubmatch(designBrief, -1) {
		if !slices.Contains(templateNames(), m[1]) {
			t.Errorf("the brief names the template %q", m[1])
		}
	}

	var states []string
	for _, word := range regexp.MustCompile(`, | or `).Split(find(`A state is a mark with its word: ([^.]*)\.`)[0], -1) {
		states = append(states, strings.TrimPrefix(strings.ToLower(word), "in "))
	}
	if values := strings.Split(find(`span\.state\[data-state="([\w|]+)"\]`)[0], "|"); !slices.Equal(states, values) {
		t.Errorf("the words %q and the values %q", states, values)
	}
	slices.Sort(states)
	if !slices.Equal(states, kitWords.states) {
		t.Errorf("the brief has the states %q, and the frozen words %q", states, kitWords.states)
	}
	steps := strings.Split(find(`ol\.steps > li\[data-state="([\w|]+)"\]`)[0], "|")
	if slices.Sort(steps); !slices.Equal(steps, kitWords.steps) {
		t.Errorf("the brief has the steps %q, and the frozen words %q", steps, kitWords.steps)
	}

	class := regexp.MustCompile(`\sclass="([^"]*)"`)
	for _, c := range templates {
		found := class.FindAllStringSubmatch(c.page, -1)
		if len(found) == 0 {
			t.Errorf("%s has no class", c.Name)
		}
		for _, m := range found {
			for name := range strings.FieldsSeq(m[1]) {
				if !kitWords.classes[name] {
					t.Errorf("%s has the class %q, which is not in the frozen words", c.Name, name)
				}
			}
		}
	}
}

func TestPutListDelete(t *testing.T) {
	srv, fake := setup(t)
	res := call(t, srv.URL, "put", map[string]any{
		"path": "reports/q3.html", "content": "<h1>Q3</h1>",
	})
	if res["isError"] != false {
		t.Fatalf("put failed: %v", res)
	}
	got := res["structuredContent"].(map[string]any)
	want := "https://artifact.jomcgi.dev/" + guild + "/" + channel + "/reports/q3.html"
	if got["url"] != want {
		t.Fatalf("url %v, want %v", got["url"], want)
	}
	obj := fake.objects[guild+"/"+channel+"/reports/q3.html"]
	if obj.contentType != "text/html; charset=utf-8" || string(obj.body) != "<h1>Q3</h1>" {
		t.Fatalf("stored %q as %q", obj.body, obj.contentType)
	}

	png := base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n\x1a\nrest"))
	res = call(t, srv.URL, "put", map[string]any{
		"path": "chart.png", "content": png, "encoding": "base64",
	})
	if res["isError"] != false || fake.objects[guild+"/"+channel+"/chart.png"].contentType != "image/png" {
		t.Fatalf("png put: %v", res)
	}

	res = call(t, srv.URL, "list", map[string]any{})
	listed := res["structuredContent"].(map[string]any)["artifacts"].([]any)
	if len(listed) != 2 || listed[0].(map[string]any)["path"] != "chart.png" {
		t.Fatalf("list %v", listed)
	}

	res = call(t, srv.URL, "delete", map[string]any{"path": "chart.png"})
	if res["isError"] != false {
		t.Fatalf("delete: %v", res)
	}
	if _, ok := fake.objects[guild+"/"+channel+"/chart.png"]; ok {
		t.Fatal("chart.png still stored")
	}
}

func TestPutRefusals(t *testing.T) {
	srv, fake := setup(t)
	base := func(over map[string]any) map[string]any {
		args := map[string]any{"path": "a.html", "content": "x"}
		for k, v := range over {
			args[k] = v
		}
		return args
	}
	cases := map[string]map[string]any{
		"a word as private":  {"private": "yes"},
		"traversal":          {"path": "../a.html"},
		"hidden segment":     {"path": ".well-known/a.html"},
		"absolute":           {"path": "/a.html"},
		"empty segment":      {"path": "a//b.html"},
		"extension":          {"path": "a.js"},
		"script":             {"path": "lib/mermaid.min.js"},
		"no extension":       {"path": "index"},
		"type from argument": {"contentType": "text/html"},
		"not png":            {"path": "a.png", "content": base64.StdEncoding.EncodeToString([]byte("<svg/>")), "encoding": "base64"},
		"bad base64":         {"content": "***", "encoding": "base64"},
		"not utf-8":          {"content": base64.StdEncoding.EncodeToString([]byte{0xff, 0xfe}), "encoding": "base64"},
		"empty":              {"content": ""},
		"too large":          {"content": strings.Repeat("a", MaxBytes+1)},
	}
	for name, over := range cases {
		res := call(t, srv.URL, "put", base(over))
		if res["isError"] != true {
			t.Errorf("%s: accepted: %v", name, res)
		}
	}
	if len(fake.objects) != 0 {
		t.Fatalf("refused puts stored %v", fake.objects)
	}
}

func TestPutStoresNoSVGFile(t *testing.T) {
	const drawing = `<svg xmlns="http://www.w3.org/2000/svg"/>`
	for _, mode := range []LintMode{LintBlock, LintWarn} {
		g := newGated(t, inMemory(answers(200, report(0))))
		g.handler.Store.Lint = mode
		want := g.put(map[string]any{"path": "a.js", "content": drawing}).text()
		if !strings.Contains(want, "extension must be one of .html .md .txt .csv .json .png") {
			t.Fatalf("%s: a.js: %q", mode, want)
		}
		for _, path := range []string{"a.svg", "A.SVG", "charts/q3.Svg"} {
			for _, args := range []map[string]any{
				{"path": path, "content": drawing},
				{"path": path, "content": drawing, "private": true},
				{"path": path, "content": base64.StdEncoding.EncodeToString([]byte(drawing)), "encoding": "base64"},
			} {
				if a := g.put(args); !a.IsError || a.text() != want || len(g.fake.objects) != 0 || g.asked != 0 {
					t.Errorf("%s: %v: %d objects, %+v", mode, args, len(g.fake.objects), a)
				}
			}
		}
	}
}

func TestAnOldSVGFileCanBeListedAndDeleted(t *testing.T) {
	srv, fake := setup(t)
	key := guild + "/" + channel + "/old.svg"
	fake.objects[key] = stored{[]byte("<svg/>"), "image/svg+xml"}
	if res := call(t, srv.URL, "put", map[string]any{"path": "old.svg", "content": "<svg></svg>"}); res["isError"] != true || string(fake.objects[key].body) != "<svg/>" {
		t.Fatalf("put replaced the old file: %v", res)
	}
	if got := paths(call(t, srv.URL, "list", map[string]any{})); !slices.Equal(got, []string{"old.svg"}) {
		t.Fatalf("list %q", got)
	}
	if res := call(t, srv.URL, "delete", map[string]any{"path": "old.svg"}); res["isError"] != false || len(fake.objects) != 0 {
		t.Fatalf("delete: %v, %d objects", res, len(fake.objects))
	}
}

func TestOnlyDeleteNamesAnOldSVGFile(t *testing.T) {
	for _, tool := range Tools {
		if names := strings.Contains(string(tool.InputSchema), ".svg"); names != (tool.Name == "delete") {
			t.Errorf("%s: its schema names .svg: %v", tool.Name, names)
		}
	}
}

func TestContentTypeComesFromTheExtension(t *testing.T) {
	for p, want := range map[string]string{
		"a.md": "text/plain; charset=utf-8", "A.HTML": "text/html; charset=utf-8",
		"d.csv": "text/csv; charset=utf-8", "e.svg": "image/svg+xml", "f.json": "application/json",
	} {
		got, err := CleanPath(p)
		if err != nil || got != want {
			t.Errorf("%s: %q %v, want %q", p, got, err, want)
		}
	}
}

// A private file goes under private/<server>/<channel>/, which the edge serves to
// authentik Admins only. A turn in an open channel does not see it again.
func TestPrivateFilesGoUnderPrivate(t *testing.T) {
	srv, fake := setup(t)
	res := call(t, srv.URL, "put", map[string]any{
		"private": true, "path": "notes.md", "content": "# mine",
	})
	key := "private/" + guild + "/" + channel + "/notes.md"
	if res["isError"] != false || res["structuredContent"].(map[string]any)["url"] != "https://artifact.jomcgi.dev/"+key {
		t.Fatalf("private put: %v", res)
	}
	if string(fake.objects[key].body) != "# mine" {
		t.Fatalf("stored %v", fake.objects)
	}
	res = call(t, srv.URL, "list", map[string]any{})
	if n := len(res["structuredContent"].(map[string]any)["artifacts"].([]any)); n != 0 {
		t.Fatalf("server folder lists %d private files", n)
	}
	closed := placeToken("private/"+guild, channel)
	res = callAs(t, srv.URL, closed, "list", map[string]any{"private": true})
	if got := paths(res); len(got) != 1 || got[0] != "notes.md" {
		t.Fatalf("list %v", got)
	}
	res = callAs(t, srv.URL, closed, "delete", map[string]any{"private": true, "path": "notes.md"})
	if res["isError"] != false || len(fake.objects) != 0 {
		t.Fatalf("delete: %v %v", res, fake.objects)
	}
}

func TestPutDecodedSize(t *testing.T) {
	for _, tc := range []struct {
		name  string
		size  int
		valid bool
	}{
		{"empty", 0, false},
		{"one byte", 1, true},
		{"at limit", MaxBytes, true},
		{"over limit", MaxBytes + 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s3, err := NewS3("https://example.invalid", "garage", "artifacts", "test", "test")
			if err != nil {
				t.Fatal(err)
			}
			wrote := false
			s3.http.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodGet {
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("<ListBucketResult/>"))}, nil
				}
				wrote = true
				if r.ContentLength != int64(tc.size) {
					t.Errorf("PUT length = %d, want %d", r.ContentLength, tc.size)
				}
				return &http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody}, nil
			})
			store := Store{S3: s3, Servers: map[string]bool{guild: true}, Limits: roomy}
			content := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("x", tc.size)))
			got, err := store.Put(context.Background(), turnplace.Place{Server: guild, Channel: channel, Private: true}, PutArgs{Path: "size.txt", Encoding: "base64", Content: content})
			if wrote != tc.valid {
				t.Errorf("sent PUT = %t, want %t", wrote, tc.valid)
			}
			if tc.valid {
				if err != nil || got.Bytes != tc.size {
					t.Fatalf("bytes = %d, err = %v, want %d bytes", got.Bytes, err, tc.size)
				}
			} else if pe, ok := err.(*ParamError); !ok || pe.Param != "content" {
				t.Fatalf("want content error, got %v", err)
			}
		})
	}
}

func TestCleanPathBoundaries(t *testing.T) {
	dir := strings.Repeat("a", 100)
	for _, tc := range []struct {
		name, path string
		valid      bool
	}{
		{"100 byte segment", dir + "/a.txt", true},
		{"101 byte segment", dir + "a/a.txt", false},
		{"200 byte path", dir + "/" + strings.Repeat("b", 95) + ".txt", true},
		{"201 byte path", dir + "/" + strings.Repeat("b", 96) + ".txt", false},
		{"five segments", "a/b/c/d/e.txt", true},
		{"six segments", "a/b/c/d/e/f.txt", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := CleanPath(tc.path)
			if (err == nil) != tc.valid {
				t.Errorf("CleanPath(%q) error = %v, want valid = %t", tc.path, err, tc.valid)
			}
		})
	}
}
