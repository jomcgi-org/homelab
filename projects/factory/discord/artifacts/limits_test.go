package artifacts

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jomcgi/homelab/projects/factory/discord/turnplace"
)

const (
	openFolder    = guild + "/"
	privateFolder = "private/" + guild + "/"
)

var (
	openPlace    = turnplace.Place{Server: guild, Channel: channel}
	privatePlace = turnplace.Place{Server: guild, Channel: channel, Private: true}
	otherPlace   = turnplace.Place{Server: otherGuild, Channel: channel}
)

// limited is a store with small limits. No call leaves the process.
type limited struct {
	*Store
	t    *testing.T
	fake *fakeS3
	url  string
	log  bytes.Buffer

	mu    sync.Mutex
	calls []string
	// answer replaces the answer of the store, when it returns true.
	answer func(w http.ResponseWriter, r *http.Request) bool
}

func newLimited(t *testing.T, limits Limits) *limited {
	t.Helper()
	l := &limited{t: t, fake: &fakeS3{objects: map[string]stored{}}}
	s3, err := NewS3("http://s3.test", "garage", "bosun-artifacts", "GKtest", "secret")
	if err != nil {
		t.Fatal(err)
	}
	s3.http.Transport = inMemory(func(w http.ResponseWriter, r *http.Request) {
		l.mu.Lock()
		l.calls = append(l.calls, l.name(r))
		answer := l.answer
		l.mu.Unlock()
		if answer == nil || !answer(w, r) {
			l.fake.ServeHTTP(w, r)
		}
	})
	l.Store = &Store{S3: s3, BaseURL: artifactHost, Servers: map[string]bool{guild: true, otherGuild: true}, Limits: limits}
	return l
}

// name is LIST, the prefix and the size of the page, or the method and the key.
func (l *limited) name(r *http.Request) string {
	if q := r.URL.Query(); q.Has("list-type") {
		return "LIST " + q.Get("prefix") + " " + q.Get("max-keys")
	}
	return r.Method + " " + strings.TrimPrefix(r.URL.Path, "/bosun-artifacts/")
}

// serve starts the MCP server for callAs.
func (l *limited) serve() {
	srv := httptest.NewServer(&Handler{Store: l.Store, Verifier: fakeVerifier{}, Log: slog.New(slog.NewTextHandler(&l.log, nil))})
	l.t.Cleanup(srv.Close)
	l.url = srv.URL
}

// fill puts n files of size bytes into a folder of the store, behind the service.
func (l *limited) fill(folder string, n, size int) {
	for i := range n {
		l.fake.objects[fmt.Sprintf("%s%s/f%05d.txt", folder, otherChannel, i)] = stored{body: make([]byte, size)}
	}
}

func (l *limited) put(p turnplace.Place, path string, size int) error {
	ctx, cancel := context.WithTimeout(l.t.Context(), 10*time.Second)
	defer cancel()
	_, err := l.Put(ctx, p, PutArgs{Path: path, Content: strings.Repeat("x", size)})
	return err
}

func isFull(err error) bool {
	var full *fullError
	return errors.As(err, &full) && full.reason == "folder_full"
}

// Each limit at its edge, for both folders of a server.
// invariant: HOME-2678-1
func TestAPutThatGrowsAFolderOverItsLimitIsRefused(t *testing.T) {
	limit := Limit{Bytes: 1000, Files: 10}
	for _, c := range []struct {
		name        string
		files, size int // The other files of the folder.
		old, new    int // The size of the file at the path, 0 for none.
		full        bool
	}{
		{"a new file, exactly the limit of bytes", 9, 100, 0, 100, false},
		{"a new file, one byte over", 9, 100, 0, 101, true},
		{"a new file, exactly the limit of files", 9, 1, 0, 1, false},
		{"a new file, one file over", 10, 1, 0, 1, true},
		{"a replace that grows to the limit of bytes", 5, 100, 100, 500, false},
		{"a replace that grows one byte over", 5, 100, 100, 501, true},
		{"a replace that grows at the limit of files", 9, 1, 1, 2, false},
		{"a smaller file at the limit of bytes", 5, 100, 500, 499, false},
		{"a file of the same size at the limit of bytes", 5, 100, 500, 500, false},
		{"a smaller file over the limit of bytes", 5, 300, 500, 499, false},
		{"a file of the same size over the limit of bytes", 5, 300, 500, 500, false},
		{"a replace that grows over the limit of bytes", 5, 300, 1, 2, true},
		{"a new file over the limit of bytes", 5, 300, 0, 1, true},
		{"a smaller file over the limit of files", 15, 1, 2, 1, false},
		{"a file of the same size over the limit of files", 15, 1, 2, 2, false},
		{"a replace that grows over the limit of files", 15, 1, 2, 3, true},
		{"a new file over the limit of files", 15, 1, 0, 1, true},
	} {
		for folder, place := range map[string]turnplace.Place{openFolder: openPlace, privateFolder: privatePlace} {
			t.Run(c.name+" in "+folder, func(t *testing.T) {
				l := newLimited(t, Limits{Server: limit, Private: limit})
				l.fill(folder, c.files, c.size)
				key := place.Prefix() + "a.txt"
				if c.old > 0 {
					l.fake.objects[key] = stored{body: make([]byte, c.old)}
				}
				before := len(l.fake.objects)
				err := l.put(place, "a.txt", c.new)
				if isFull(err) != c.full || !c.full && err != nil {
					t.Fatalf("error %v, want full %t", err, c.full)
				}
				want, files := c.new, before
				if c.full {
					want = c.old
				} else if c.old == 0 {
					files++
				}
				if got := len(l.fake.objects[key].body); got != want || len(l.fake.objects) != files {
					t.Errorf("%d bytes at the path, want %d; %d files, want %d", got, want, len(l.fake.objects), files)
				}
			})
		}
	}
}

// A full folder stops no put into another folder: of another server, or the other
// folder of the same server.
// invariant: HOME-2678-1
func TestAFullFolderStopsNoOtherFolder(t *testing.T) {
	otherPrivate := otherPlace
	otherPrivate.Private = true
	places := []turnplace.Place{openPlace, privatePlace, otherPlace, otherPrivate}
	for _, full := range places {
		for name, size := range map[string]int{"bytes": 100, "files": 1} {
			l := newLimited(t, Limits{Server: Limit{Bytes: 1000, Files: 10}, Private: Limit{Bytes: 1000, Files: 10}})
			l.fill(full.Folder(), 10, size)
			for _, p := range places {
				if err := l.put(p, "a.txt", 1); isFull(err) != (p == full) || p != full && err != nil {
					t.Errorf("%s of %s are full: put into %s: %v", name, full.Folder(), p.Folder(), err)
				}
			}
		}
	}
}

// Each folder has the limit of its kind.
func TestTheOpenAndThePrivateFolderHaveTheirOwnLimits(t *testing.T) {
	l := newLimited(t, Limits{Server: Limit{Bytes: 10, Files: 10}, Private: Limit{Bytes: 5, Files: 10}})
	for _, c := range []struct {
		place turnplace.Place
		size  int
		full  bool
	}{
		{openPlace, 11, true}, {openPlace, 10, false}, {privatePlace, 6, true}, {privatePlace, 5, false},
	} {
		if err := l.put(c.place, "a.txt", c.size); isFull(err) != c.full || !c.full && err != nil {
			t.Errorf("%d bytes into %s: %v", c.size, c.place.Folder(), err)
		}
	}
	// A store with no limits stores nothing.
	if err := newLimited(t, Limits{}).put(openPlace, "a.txt", 1); !isFull(err) {
		t.Errorf("no limits: %v", err)
	}
}

// The service keeps no count, so room that comes back is there at the next put.
func TestRoomComesBack(t *testing.T) {
	l := newLimited(t, Limits{Server: Limit{Bytes: 1000, Files: 3}})
	for _, path := range []string{"a.txt", "b.txt", "c.txt"} {
		if err := l.put(openPlace, path, 1); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.put(openPlace, "d.txt", 1); !isFull(err) {
		t.Fatalf("a full folder: %v", err)
	}
	if _, err := l.Delete(t.Context(), openPlace, DeleteArgs{Path: "a.txt"}); err != nil {
		t.Fatal(err)
	}
	if err := l.put(openPlace, "d.txt", 1); err != nil {
		t.Errorf("after a delete: %v", err)
	}
	if err := l.put(openPlace, "e.txt", 1); !isFull(err) {
		t.Fatalf("full again: %v", err)
	}
	// An operator removes a file, and the service does not see it.
	delete(l.fake.objects, openPlace.Prefix()+"b.txt")
	if err := l.put(openPlace, "e.txt", 1); err != nil {
		t.Errorf("after a file is gone: %v", err)
	}
	// A delete works over the limit too.
	l.fill(openFolder, 5, 1000)
	if _, err := l.Delete(t.Context(), openPlace, DeleteArgs{Path: "c.txt"}); err != nil {
		t.Errorf("a delete over the limit: %v", err)
	}
}

// The calls to the store. A folder is counted over the pages of its listing, and a
// listing ends after the first file over the limit.
func TestTheCallsOfOnePut(t *testing.T) {
	key := openPlace.Prefix() + "a.txt"
	list := func(prefix string, limit int) string { return fmt.Sprintf("LIST %s %d", prefix, limit) }
	for _, c := range []struct {
		name  string
		files int // The other files of the folder, of one byte.
		old   int // The size of the file at the path, 0 for none.
		limit Limit
		full  bool
		calls []string
	}{
		{"a small folder", 3, 0, Limit{5000, 2000}, false, []string{list(openFolder, 1000), "PUT " + key}},
		{"over the pages", 1998, 0, Limit{5000, 2000}, false, []string{list(openFolder, 1000), list(openFolder, 1000), "PUT " + key}},
		{"over the pages, one byte over", 1500, 0, Limit{1500, 2000}, true, []string{list(openFolder, 1000), list(openFolder, 1000)}},
		{"over the pages, exactly the bytes", 1500, 0, Limit{1501, 2000}, false, []string{list(openFolder, 1000), list(openFolder, 1000), "PUT " + key}},
		{"a full folder", 2000, 0, Limit{5000, 2000}, true, []string{list(openFolder, 1000), list(openFolder, 1000)}},
		{"a full folder, a replace", 1999, 5, Limit{5000, 2000}, false, []string{list(openFolder, 1000), list(openFolder, 1000), "PUT " + key}},
		{"over the limit of files", 4500, 0, Limit{5000, 2000}, true,
			[]string{list(openFolder, 1000), list(openFolder, 1000), list(openFolder, 1), list(key, 1)}},
		{"over the limit of files, a smaller file", 4500, 5, Limit{5000, 2000}, false,
			[]string{list(openFolder, 1000), list(openFolder, 1000), list(openFolder, 1), list(key, 1), "PUT " + key}},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := newLimited(t, Limits{Server: c.limit})
			l.fill(openFolder, c.files, 1)
			if c.old > 0 {
				l.fake.objects[key] = stored{body: make([]byte, c.old)}
			}
			if err := l.put(openPlace, "a.txt", 1); isFull(err) != c.full || !c.full && err != nil {
				t.Errorf("error %v, want full %t", err, c.full)
			}
			if !slices.Equal(l.calls, c.calls) {
				t.Errorf("calls %q, want %q", l.calls, c.calls)
			}
		})
	}

	t.Run("private, from an open channel", func(t *testing.T) {
		l := newLimited(t, roomy)
		private := privatePlace.Prefix() + "a.txt"
		args := PutArgs{Visibility: Visibility{Private: true}, Path: "a.txt", Content: "x"}
		if _, err := l.Put(t.Context(), openPlace, args); err != nil {
			t.Fatal(err)
		}
		if want := []string{list(private, 1), list(privateFolder, 1000), "PUT " + private}; !slices.Equal(l.calls, want) {
			t.Errorf("calls %q, want %q", l.calls, want)
		}
	})
	t.Run("delete", func(t *testing.T) {
		l := newLimited(t, roomy)
		l.fake.objects[key] = stored{}
		if _, err := l.Delete(t.Context(), openPlace, DeleteArgs{Path: "a.txt"}); err != nil {
			t.Fatal(err)
		}
		if want := []string{list(key, 1), "DELETE " + key}; !slices.Equal(l.calls, want) {
			t.Errorf("calls %q, want %q", l.calls, want)
		}
	})
}

// When the service cannot count, it stores nothing. A listing that is wrong is an
// error too, and it ends.
func TestAPutNeedsTheListing(t *testing.T) {
	const more = `<ListBucketResult><IsTruncated>true</IsTruncated><NextContinuationToken>x</NextContinuationToken>`
	for name, c := range map[string]struct {
		page  int // The page that has the answer.
		calls int
		write func(w http.ResponseWriter)
	}{
		"an error":                    {1, 1, func(w http.ResponseWriter) { w.WriteHeader(http.StatusInternalServerError) }},
		"an error of the second page": {2, 2, func(w http.ResponseWriter) { w.WriteHeader(http.StatusInternalServerError) }},
		"an empty page":               {1, 1, func(w http.ResponseWriter) { fmt.Fprint(w, more+`</ListBucketResult>`) }},
		"a key of another folder": {1, 1, func(w http.ResponseWriter) {
			fmt.Fprint(w, `<ListBucketResult><Contents><Key>`+otherGuild+`/a.txt</Key><Size>1</Size></Contents></ListBucketResult>`)
		}},
	} {
		l := newLimited(t, roomy)
		l.fill(openFolder, 1500, 1)
		lists := 0
		l.answer = func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method == http.MethodGet {
				lists++
			}
			if lists == c.page {
				c.write(w)
				return true
			}
			return false
		}
		if err := l.put(openPlace, "a.txt", 1); err == nil || isFull(err) || len(l.calls) != c.calls || len(l.fake.objects) != 1500 {
			t.Errorf("%s: error %v, calls %q", name, err, l.calls)
		}
		// The lock is free again.
		l.answer = nil
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		if _, err := l.Put(ctx, openPlace, PutArgs{Path: "a.txt", Content: "x"}); err != nil {
			t.Errorf("%s: the next put: %v", name, err)
		}
		cancel()
	}
}

// Two puts at the same moment cannot both take the last room. A slow listing gives
// the second put time to list too, if no lock stops it.
// invariant: HOME-2678-1
func TestTwoPutsCannotBothTakeTheLastRoom(t *testing.T) {
	for name, limit := range map[string]Limit{"files": {Bytes: 1000, Files: 3}, "bytes": {Bytes: 21, Files: 10}} {
		synctest.Test(t, func(t *testing.T) {
			l := newLimited(t, Limits{Server: limit, Private: limit})
			l.fill(openFolder, 2, 8)
			l.answer = func(w http.ResponseWriter, r *http.Request) bool {
				if r.Method != http.MethodGet {
					return false
				}
				l.fake.ServeHTTP(w, r)
				time.Sleep(time.Second)
				return true
			}
			errs := make([]error, 4)
			var wg sync.WaitGroup
			for i := range errs {
				wg.Go(func() { errs[i] = l.put(openPlace, fmt.Sprintf("%d.txt", i), 5) })
			}
			wg.Wait()
			stored := 0
			for _, err := range errs {
				if err == nil {
					stored++
				} else if !isFull(err) {
					t.Errorf("%s: %v", name, err)
				}
			}
			if stored != 1 || len(l.fake.objects) != 3 {
				t.Errorf("%s: %d puts passed, %d files", name, stored, len(l.fake.objects))
			}
		})
	}
}

// A lock is for one folder. A put that waits for it ends with its context.
func TestALockHoldsOneFolder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLimited(t, roomy)
		unlock, err := l.lock(t.Context(), openPlace)
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		for _, p := range []turnplace.Place{privatePlace, otherPlace} {
			if err := l.put(p, "a.txt", 1); err != nil || time.Since(start) != 0 {
				t.Errorf("%s: %v after %s", p.Folder(), err, time.Since(start))
			}
		}
		l.calls = nil
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		// Another channel of the server shares the folder.
		other := turnplace.Place{Server: guild, Channel: otherChannel}
		if _, err := l.Put(ctx, other, PutArgs{Path: "a.txt", Content: "x"}); !errors.Is(err, context.DeadlineExceeded) || len(l.calls) != 0 {
			t.Errorf("a put that waits: %v, calls %q", err, l.calls)
		}
		// A delete takes no lock.
		l.fake.objects[openPlace.Prefix()+"a.txt"] = stored{}
		if _, err := l.Delete(t.Context(), openPlace, DeleteArgs{Path: "a.txt"}); err != nil {
			t.Errorf("a delete: %v", err)
		}
		unlock()
		if err := l.put(other, "a.txt", 1); err != nil {
			t.Errorf("after the lock: %v", err)
		}

		// A private put from an open channel writes into the private folder, so
		// it waits for the lock of that folder before it reads the store.
		unlock, err = l.lock(t.Context(), privatePlace)
		if err != nil {
			t.Fatal(err)
		}
		l.calls = nil
		wait, stop := context.WithTimeout(t.Context(), 5*time.Second)
		defer stop()
		private := PutArgs{Visibility: Visibility{Private: true}, Path: "b.txt", Content: "x"}
		if _, err := l.Put(wait, openPlace, private); !errors.Is(err, context.DeadlineExceeded) || len(l.calls) != 0 {
			t.Errorf("a private put from an open channel that waits: %v, calls %q", err, l.calls)
		}
		unlock()
		if _, err := l.Put(t.Context(), openPlace, private); err != nil {
			t.Errorf("after the lock of the private folder: %v", err)
		}
	})
}

// Each put gives its lock back, also when it stores nothing.
func TestEachPutGivesItsLockBack(t *testing.T) {
	small := Limits{Server: Limit{Bytes: 10, Files: 10}, Private: Limit{Bytes: 10, Files: 10}}
	for name, c := range map[string]struct {
		place   turnplace.Place
		args    PutArgs
		refused bool // The store refuses the write.
	}{
		"stored":             {openPlace, PutArgs{Path: "b.txt", Content: "x"}, false},
		"full":               {openPlace, PutArgs{Path: "b.txt", Content: strings.Repeat("x", 11)}, false},
		"a private file":     {openPlace, PutArgs{Visibility: Visibility{Private: true}, Path: "a.txt", Content: "x"}, false},
		"a write that fails": {openPlace, PutArgs{Path: "b.txt", Content: "x"}, true},
	} {
		synctest.Test(t, func(t *testing.T) {
			l := newLimited(t, small)
			l.fake.objects[privatePlace.Prefix()+"a.txt"] = stored{}
			l.answer = func(w http.ResponseWriter, r *http.Request) bool {
				if c.refused && r.Method == http.MethodPut {
					w.WriteHeader(http.StatusInternalServerError)
					return true
				}
				return false
			}
			_, _ = l.Put(t.Context(), c.place, c.args)
			for _, p := range []turnplace.Place{openPlace, privatePlace} {
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				unlock, err := l.lock(ctx, p)
				if err != nil {
					t.Fatalf("%s: the lock of %s: %v", name, p.Folder(), err)
				}
				unlock()
				cancel()
			}
		})
	}
}

// A page that the lint or the gate refuses takes no lock and makes no listing. Here
// another put holds the lock.
func TestARefusedPageTakesNoLock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newGated(t, inMemory(answers(http.StatusOK, report(1))))
		calls := 0
		g.handler.Store.S3.http.Transport = inMemory(func(w http.ResponseWriter, r *http.Request) {
			calls++
			g.fake.ServeHTTP(w, r)
		})
		unlock, err := g.handler.Store.lock(t.Context(), openPlace)
		if err != nil {
			t.Fatal(err)
		}
		defer unlock()
		start := time.Now()
		if a := g.putPage(goodPage); !strings.HasPrefix(a.text(), "NOT STORED") || g.asked != 1 {
			t.Errorf("the gate: %s", a.text())
		}
		if a := g.putPage(kitPageWith(`<p style="color:red">x</p>`)); !a.IsError || g.asked != 1 {
			t.Errorf("the lint: %s", a.text())
		}
		if calls != 0 || time.Since(start) != 0 {
			t.Errorf("%d calls to the store in %s", calls, time.Since(start))
		}
	})
}

// A refusal names the kind of folder and the limits, and never the use. The log
// line has the use, for a file that was stored too.
func TestARefusalNamesTheLimitsAndNotTheUse(t *testing.T) {
	const mib = 1 << 20
	limits := Limits{Server: Limit{Bytes: 3 * mib, Files: 40}, Private: Limit{Bytes: 2 * mib, Files: 30}}
	private := map[string]any{"private": true}
	for _, c := range []struct {
		name, token string
		args        map[string]any
		folder      string
		text, log   string // log is the end of the line.
	}{
		{
			"open", placeToken(guild, channel), nil, openFolder,
			"Not stored. The files of this server that every member can open are at their limit: 3 MiB and 40 files. " +
				"To get room, delete a file of this channel or put a smaller file.",
			" reason=folder_full folder=server server=" + guild + " bytes=3140000 files=5 more=false maxBytes=3145728 maxFiles=40\n",
		},
		{
			"closed", placeToken("private/"+guild, channel), nil, privateFolder,
			"Not stored. The private files of this server are at their limit: 2 MiB and 30 files. " +
				"To get room, delete a file of this channel or put a smaller file.",
			" reason=folder_full folder=private server=" + guild + " bytes=2090000 files=5 more=false maxBytes=2097152 maxFiles=30\n",
		},
		{
			"private from open", placeToken(guild, channel), private, privateFolder,
			"Not stored. The private files of this server are at their limit: 2 MiB and 30 files. " +
				"No tool of this channel can give room. Tell Joe that Joe must remove private files. " +
				"Do not put this file without private: every member could then open it.",
			" reason=folder_full folder=private server=" + guild + " bytes=2090000 files=5 more=false maxBytes=2097152 maxFiles=30\n",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := newLimited(t, limits)
			l.serve()
			size := 3140000 / 5
			if c.folder == privateFolder {
				size = 2090000 / 5
			}
			l.fill(c.folder, 5, size)
			args := map[string]any{"path": "a.txt", "content": strings.Repeat("x", 10000)}
			for k, v := range c.args {
				args[k] = v
			}
			res := callAs(t, l.url, c.token, "put", args)
			text := res["content"].([]any)[0].(map[string]any)["text"].(string)
			if res["isError"] != true || text != c.text {
				t.Errorf("text %q, want %q", text, c.text)
			}
			if got := regexp.MustCompile(`[0-9]+`).FindAllString(text, -1); len(got) != 2 {
				t.Errorf("numbers %q, want the two limits", got)
			}
			if got := l.log.String(); !strings.Contains(got, `msg="tool refused" tool=put `) || !strings.HasSuffix(got, c.log) {
				t.Errorf("log %q, want the end %q", got, c.log)
			}

			// A file for which there is room. The line has the use after the call.
			l.log.Reset()
			args["content"] = "x"
			if res := callAs(t, l.url, c.token, "put", args); res["isError"] != false || strings.Contains(fmt.Sprint(res), "maxBytes") {
				t.Fatalf("a small file: %v", res)
			}
			want := strings.NewReplacer(" reason=folder_full", "", "0000 files=5", "0001 files=6").Replace(c.log)
			if got := l.log.String(); !strings.Contains(got, `msg="tool ok" tool=put `) || !strings.HasSuffix(got, want) {
				t.Errorf("log %q, want the end %q", got, want)
			}
		})
	}
}

// The log line after a replace, and of a folder whose listing stopped.
func TestTheLogHasTheUseAfterTheCall(t *testing.T) {
	l := newLimited(t, Limits{Server: Limit{Bytes: 1 << 20, Files: 3}})
	l.serve()
	key := openPlace.Prefix() + "a.txt"
	l.fake.objects[key] = stored{body: make([]byte, 50)}
	l.fill(openFolder, 1, 7)
	put := map[string]any{"path": "a.txt", "content": strings.Repeat("x", 20)}
	callAs(t, l.url, "good", "put", put)
	if got := l.log.String(); !strings.Contains(got, " bytes=27 files=2 more=false ") {
		t.Errorf("a replace: %q", got)
	}
	l.fill(openFolder, 9, 7)
	l.log.Reset()
	put["content"] = "x"
	callAs(t, l.url, "good", "put", put)
	if got := l.log.String(); !strings.Contains(got, `msg="tool ok"`) || !strings.Contains(got, " files=4 more=true ") {
		t.Errorf("over the limit of files: %q", got)
	}
}

// Garage refuses a write over the quota of the bucket with the status and the code
// of a key with no permission. Only its message says which one it is.
func TestAFullBucketIsNoStorageErrorToTryAgain(t *testing.T) {
	const full = "Not stored. The store of all servers is full, so another try does not help. Tell Joe that the store is full and that Joe must make room."
	const again = "Storage error; try again."
	body := func(message string) string {
		return `<?xml version="1.0" encoding="UTF-8"?><Error><Code>AccessDenied</Code><Message>Forbidden: ` + message +
			`</Message><Resource>/bosun-artifacts/x</Resource><Region>garage</Region></Error>`
	}
	for _, c := range []struct {
		name         string
		status       int
		body, answer string
	}{
		{"bytes", 403, body("Bucket size quota is reached, maximum total size of objects for this bucket: 2147483648. The bucket is already 2147483000 bytes, and this object would add 1000 bytes."), full},
		{"files", 403, body("Object quota is reached, maximum objects for this bucket: 20000"), full},
		{"no permission", 403, body("Operation is not allowed for this key."), again},
		{"another status", 500, body("Object quota is reached"), again},
		{"no text", 403, "", again},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := newLimited(t, roomy)
			l.serve()
			l.answer = func(w http.ResponseWriter, r *http.Request) bool {
				if r.Method != http.MethodPut {
					return false
				}
				w.WriteHeader(c.status)
				fmt.Fprint(w, c.body)
				return true
			}
			res := callAs(t, l.url, "good", "put", map[string]any{"path": "a.txt", "content": "x"})
			if text := res["content"].([]any)[0].(map[string]any)["text"]; res["isError"] != true || text != c.answer {
				t.Errorf("answer %q, want %q", text, c.answer)
			}
			if got := l.log.String(); strings.Contains(got, " reason=bucket_full ") != (c.answer == full) || !strings.Contains(got, "level=ERROR") {
				t.Errorf("log %q", got)
			}
		})
	}
}
