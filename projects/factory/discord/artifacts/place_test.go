package artifacts

import (
	"bytes"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/discord/turnplace"
)

// Another allowed server, and another channel of the first one.
const (
	otherGuild   = "333333333333333333"
	otherChannel = "444444444444444444"
)

// placeSetup is the service with two allowed servers. It counts the calls to the
// store.
func placeSetup(t *testing.T) (url string, fake *fakeS3, calls *int, log *bytes.Buffer) {
	t.Helper()
	fake, calls, log = &fakeS3{objects: map[string]stored{}}, new(int), &bytes.Buffer{}
	s3, err := NewS3("http://s3.test", "garage", "bosun-artifacts", "GKtest", "secret")
	if err != nil {
		t.Fatal(err)
	}
	s3.http.Transport = inMemory(func(w http.ResponseWriter, r *http.Request) {
		*calls++
		fake.ServeHTTP(w, r)
	})
	srv := httptest.NewServer(&Handler{
		Store:    &Store{S3: s3, BaseURL: artifactHost, Servers: map[string]bool{guild: true, otherGuild: true}},
		Verifier: fakeVerifier{},
		Log:      slog.New(slog.NewTextHandler(log, nil)),
	})
	t.Cleanup(srv.Close)
	return srv.URL, fake, calls, log
}

func placeToken(folder, channel string) string {
	return tokenFor("bosun-place:" + folder + "/" + channel)
}

func paths(res map[string]any) []string {
	var out []string
	for _, a := range res["structuredContent"].(map[string]any)["artifacts"].([]any) {
		out = append(out, a.(map[string]any)["path"].(string))
	}
	return out
}

// Without exactly one good place in its token, a caller gets no tool.
func TestATokenWithoutOneGoodPlaceIsRefused(t *testing.T) {
	const unlisted = "555555555555555555"
	here := "bosun-place:" + guild + "/" + channel
	for name, c := range map[string]struct {
		token, reason string
	}{
		"no place":             {tokenFor(), "no_place"},
		"two places":           {tokenFor(here, "bosun-place:private/"+channel), "many_places"},
		"one place two times":  {tokenFor(here, here), "many_places"},
		"no channel":           {tokenFor("bosun-place:" + guild), "bad_place"},
		"a channel name":       {placeToken(guild, "general"), "bad_place"},
		"a path":               {placeToken(guild, channel+"/x"), "bad_place"},
		"the library folder":   {placeToken("_lib", channel), "bad_place"},
		"a server not allowed": {placeToken(unlisted, channel), "server_not_allowed"},
	} {
		t.Run(name, func(t *testing.T) {
			url, fake, calls, log := placeSetup(t)
			fake.objects[unlisted+"/"+channel+"/a.md"] = stored{}
			for _, request := range []struct {
				method string
				params any
			}{
				{"initialize", nil},
				{"tools/list", nil},
				{"tools/call", map[string]any{"name": "put", "arguments": map[string]any{"path": "a.md", "content": "x"}}},
				{"tools/call", map[string]any{"name": "put", "arguments": map[string]any{"path": "a.md", "content": "x", "private": true}}},
				{"tools/call", map[string]any{"name": "list"}},
				{"tools/call", map[string]any{"name": "delete", "arguments": map[string]any{"path": "a.md"}}},
				{"tools/call", map[string]any{"name": "template"}},
			} {
				log.Reset()
				status, out := rpc(t, url, c.token, request.method, request.params)
				if status != http.StatusForbidden || out["result"] != nil {
					t.Errorf("%s: status %d, %v", request.method, status, out)
				}
				// One line with the reason, and nothing of the token.
				if got := log.String(); strings.Count(got, "\n") != 1 || !strings.HasSuffix(got, `msg="caller rejected" reason=`+c.reason+"\n") {
					t.Errorf("%s: log %q, want reason %s", request.method, got, c.reason)
				}
			}
			if *calls != 0 {
				t.Errorf("%d calls to the store", *calls)
			}
		})
	}
}

// A call that names a server or a channel fails, whatever it names. The files
// of the other places stay, and a list does not show them.
func TestACallCannotLeaveThePlaceOfItsToken(t *testing.T) {
	url, fake, calls, _ := placeSetup(t)
	others := map[string]stored{}
	for _, place := range []string{otherGuild + "/" + channel, otherGuild + "/" + otherChannel, guild + "/" + otherChannel, "private/" + otherChannel} {
		others[place+"/a.md"] = stored{body: []byte("theirs"), contentType: "text/plain; charset=utf-8"}
	}
	maps.Copy(fake.objects, others)
	same := func(a, b stored) bool { return bytes.Equal(a.body, b.body) }

	for _, extra := range []map[string]any{
		{"server": otherGuild},
		{"server": otherGuild, "channel": otherChannel},
		{"channel": otherChannel},
		{"channel": otherChannel, "private": true},
		{"server": "private", "channel": otherChannel},
		{"server": guild, "channel": channel},
		{"Server": otherGuild},
		{"folder": otherGuild},
		{"place": map[string]any{"folder": otherGuild, "channel": channel}},
	} {
		for tool, args := range map[string]map[string]any{
			"put": {"path": "a.md", "content": "mine"}, "list": {}, "delete": {"path": "a.md"},
		} {
			maps.Copy(args, extra)
			res := callAs(t, url, "good", tool, args)
			text := res["content"].([]any)[0].(map[string]any)["text"].(string)
			if res["isError"] != true || !strings.HasPrefix(text, "Invalid arguments: unknown field ") {
				t.Errorf("%s %v: %v", tool, args, res)
			}
		}
	}
	// The path is the only other text of a call, and it stays in the place.
	for _, path := range []string{"../" + otherChannel + "/a.md", "../../" + otherGuild + "/" + channel + "/a.md", "/" + otherGuild + "/" + channel + "/a.md"} {
		for tool, args := range map[string]map[string]any{"put": {"path": path, "content": "mine"}, "delete": {"path": path}} {
			if res := callAs(t, url, "good", tool, args); res["isError"] != true {
				t.Errorf("%s %q: %v", tool, path, res)
			}
		}
	}
	if *calls != 0 || !maps.EqualFunc(fake.objects, others, same) {
		t.Fatalf("%d calls to the store, files %v", *calls, slices.Sorted(maps.Keys(fake.objects)))
	}

	// The calls that work touch only the place of the token.
	for _, folder := range []string{guild, "private"} {
		for tool, args := range map[string]map[string]any{"list": {}, "delete": {"path": "a.md"}} {
			args["private"] = folder == "private"
			res := callAs(t, url, placeToken(folder, channel), tool, args)
			if res["isError"] != false || tool == "list" && paths(res) != nil {
				t.Errorf("%s in %s: %v", tool, folder, res)
			}
		}
	}
	if !maps.EqualFunc(fake.objects, others, same) {
		t.Errorf("files %v", slices.Sorted(maps.Keys(fake.objects)))
	}
}

// The token names the folder. The argument private can only make a file less
// visible, and it changes nothing in a place that is private.
func TestPrivateIsTheOnlyChoiceOfACall(t *testing.T) {
	open, closed := placeToken(guild, channel), placeToken("private", channel)
	server, private := guild+"/"+channel+"/", "private/"+channel+"/"
	for _, c := range []struct {
		name, token string
		args        map[string]any
		folder      string
	}{
		{"an open channel", open, map[string]any{}, server},
		{"an open channel, private false", open, map[string]any{"private": false}, server},
		{"a closed channel", closed, map[string]any{}, private},
		{"a closed channel, private false", closed, map[string]any{"private": false}, private},
		{"a closed channel, private true", closed, map[string]any{"private": true}, private},
	} {
		t.Run(c.name, func(t *testing.T) {
			url, fake, _, _ := placeSetup(t)
			for _, folder := range []string{server, private} {
				fake.objects[folder+"from-"+strings.Split(folder, "/")[0]+".md"] = stored{}
			}
			before := len(fake.objects)
			do := func(tool string, args map[string]any) map[string]any {
				t.Helper()
				maps.Copy(args, c.args)
				res := callAs(t, url, c.token, tool, args)
				if res["isError"] != false {
					t.Fatalf("%s: %v", tool, res)
				}
				return res
			}
			res := do("put", map[string]any{"path": "a.md", "content": "x"})
			if got := res["structuredContent"].(map[string]any)["url"]; got != artifactHost+"/"+c.folder+"a.md" {
				t.Errorf("url %v", got)
			}
			if _, ok := fake.objects[c.folder+"a.md"]; !ok || len(fake.objects) != before+1 {
				t.Errorf("files %v", slices.Sorted(maps.Keys(fake.objects)))
			}
			if got, want := paths(do("list", map[string]any{})), []string{"a.md", "from-" + strings.Split(c.folder, "/")[0] + ".md"}; !slices.Equal(got, want) {
				t.Errorf("list %v, want %v", got, want)
			}
			do("delete", map[string]any{"path": "a.md"})
			if _, ok := fake.objects[c.folder+"a.md"]; ok || len(fake.objects) != before {
				t.Errorf("files after the delete %v", slices.Sorted(maps.Keys(fake.objects)))
			}
		})
	}
}

// Every member of a server can start a turn in an open channel. From there,
// private adds a file at a new path. It shows, deletes and replaces none.
func TestFromAnOpenChannelPrivateOnlyAddsAFile(t *testing.T) {
	url, fake, calls, _ := placeSetup(t)
	key := "private/" + channel + "/secret.md"
	fake.objects[key] = stored{body: []byte("for Joe")}
	// A longer key that starts with a new path does not take that path.
	fake.objects["private/"+channel+"/new.md.txt"] = stored{}
	open, closed := placeToken(guild, channel), placeToken("private", channel)
	const refusal = "Invalid private: a private file cannot be listed, deleted or replaced from a channel that every member can read. Use a new path."
	for _, c := range []struct {
		tool  string
		args  map[string]any
		calls int
	}{
		{"list", map[string]any{"private": true}, 0},
		{"delete", map[string]any{"private": true, "path": "secret.md"}, 0},
		// The same answer for a file that is not there.
		{"delete", map[string]any{"private": true, "path": "none.md"}, 0},
		{"put", map[string]any{"private": true, "path": "secret.md", "content": "mine"}, 1},
	} {
		*calls = 0
		res := callAs(t, url, open, c.tool, c.args)
		if text := res["content"].([]any)[0].(map[string]any)["text"]; res["isError"] != true || text != refusal {
			t.Errorf("%s %v: %v", c.tool, c.args, res)
		}
		if *calls != c.calls || string(fake.objects[key].body) != "for Joe" || len(fake.objects) != 2 {
			t.Fatalf("%s %v: %d calls to the store, files %v", c.tool, c.args, *calls, slices.Sorted(maps.Keys(fake.objects)))
		}
	}

	add := map[string]any{"private": true, "path": "new.md", "content": "first"}
	res := callAs(t, url, open, "put", add)
	if res["isError"] != false || res["structuredContent"].(map[string]any)["url"] != artifactHost+"/private/"+channel+"/new.md" {
		t.Fatalf("a new path: %v", res)
	}
	add["content"] = "second"
	if res := callAs(t, url, open, "put", add); res["isError"] != true || string(fake.objects["private/"+channel+"/new.md"].body) != "first" {
		t.Errorf("the same path again: %v", res)
	}

	// From a private place, each call works with the same files.
	for _, private := range []bool{false, true} {
		if got := paths(callAs(t, url, closed, "list", map[string]any{"private": private})); !slices.Equal(got, []string{"new.md", "new.md.txt", "secret.md"}) {
			t.Errorf("private %t: list %v", private, got)
		}
		if res := callAs(t, url, closed, "put", map[string]any{"private": private, "path": "secret.md", "content": "again"}); res["isError"] != false {
			t.Errorf("private %t: replace: %v", private, res)
		}
	}
	if string(fake.objects[key].body) != "again" {
		t.Error("a private place did not replace its own file")
	}
}

// Without an answer to the check, the file is not written.
func TestAPrivatePutNeedsTheAnswerOfTheStore(t *testing.T) {
	var methods []string
	s3, err := NewS3("http://s3.test", "garage", "bosun-artifacts", "GKtest", "secret")
	if err != nil {
		t.Fatal(err)
	}
	s3.http.Transport = inMemory(func(w http.ResponseWriter, r *http.Request) {
		methods = append(methods, r.Method)
		if r.Method == http.MethodGet {
			w.WriteHeader(http.StatusInternalServerError)
		}
	})
	s := &Store{S3: s3, BaseURL: artifactHost, Servers: map[string]bool{guild: true}}
	_, err = s.Put(t.Context(), turnplace.Place{Folder: guild, Channel: channel}, PutArgs{Visibility: Visibility{Private: true}, Path: "a.md", Content: "x"})
	if err == nil || !slices.Equal(methods, []string{http.MethodGet}) {
		t.Errorf("error %v, calls %v", err, methods)
	}
}

// The model reads no word about an ID, and its schemas have no place.
func TestTheToolsAskForNoPlace(t *testing.T) {
	url, _, _, _ := placeSetup(t)
	_, out := rpc(t, url, "good", "tools/list", nil)
	for _, tool := range out["result"].(map[string]any)["tools"].([]any) {
		tool := tool.(map[string]any)
		schema := tool["inputSchema"].(map[string]any)
		properties := slices.Sorted(maps.Keys(schema["properties"].(map[string]any)))
		want := map[string][]string{
			"put": {"content", "encoding", "path", "private"}, "template": {"example"}, "list": {"private"}, "delete": {"path", "private"},
		}[tool["name"].(string)]
		if !slices.Equal(properties, want) || schema["additionalProperties"] != false {
			t.Errorf("%s: arguments %v, want %v", tool["name"], properties, want)
		}
	}
	for _, words := range []string{"so give no ID", "With private true, only Joe can open it", "keeps each file private by itself",
		"private true makes a new private file", "To make a public file private", "A thread is its own place"} {
		if !strings.Contains(instructions, words) {
			t.Errorf("the instructions do not say %q", words)
		}
	}
	if strings.Contains(instructions, "server ID") {
		t.Error("the instructions name a server ID")
	}
}
