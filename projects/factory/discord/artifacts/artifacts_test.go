package artifacts

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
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

// Every page the template tool returns loads only the house design system
// and the pinned libraries from /_lib/, so it works under the artifact CSP.
func TestTemplatePagesLoadOnlyFromLib(t *testing.T) {
	srv, _ := setup(t)
	res := call(t, srv.URL, "template", map[string]any{})
	got := res["structuredContent"].(map[string]any)
	if !strings.Contains(got["brief"].(string), "Never use emoji as icons") {
		t.Fatalf("brief %.80q", got["brief"])
	}
	house := fmt.Sprintf("The current house version is house-%d. Use the link and script tags in html exactly", newestHouse)
	if !strings.Contains(got["house"].(string), house) {
		t.Errorf("house %q", got["house"])
	}
	pages := map[string]string{"template": got["html"].(string)}
	for _, name := range got["examples"].([]any) {
		res := call(t, srv.URL, "template", map[string]any{"example": name})
		pages[name.(string)] = res["structuredContent"].(map[string]any)["html"].(string)
	}
	if len(pages) != 4 {
		t.Fatalf("pages %v", len(pages))
	}
	ref := regexp.MustCompile(`(?:src|href)\s*=\s*["']([^"']*)`)
	for name, html := range pages {
		if !strings.HasPrefix(html, "<!doctype html>") {
			t.Errorf("%s: not a whole page", name)
		}
		for _, m := range ref.FindAllStringSubmatch(html, -1) {
			if !strings.HasPrefix(m[1], "/_lib/") && !strings.HasPrefix(m[1], "#") {
				t.Errorf("%s loads %q", name, m[1])
			}
		}
		for _, external := range []string{"@import", "url("} {
			if strings.Contains(html, external) {
				t.Errorf("%s uses %q", name, external)
			}
		}
		if n := len(regexp.MustCompile(`<script\s+src="/_lib/`).FindAllString(html, -1)); n != 6 {
			t.Errorf("%s loads %d library scripts, want 6", name, n)
		}
	}
	for _, args := range []map[string]any{{"name": "x"}, {"example": "poster"}} {
		if res := call(t, srv.URL, "template", args); res["isError"] != true {
			t.Errorf("template took %v: %v", args, res)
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
