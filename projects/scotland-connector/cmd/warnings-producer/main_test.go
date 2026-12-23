package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/warnings"
)

type recorder struct {
	bucket, key, cache string
	body               []byte
	err                error
}

func (r *recorder) Put(_ context.Context, bucket, key string, body []byte, cache string) error {
	r.bucket, r.key, r.body, r.cache = bucket, key, body, cache
	return r.err
}

func snapshot(failed ...string) *warnings.Snapshot {
	at := time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)
	s := &warnings.Snapshot{Version: 1, CreatedAt: at.Add(time.Minute)}
	for _, code := range warnings.Regions {
		r := warnings.Region{Code: code, Complete: true, CheckedAt: at, Items: []warnings.Item{}}
		for _, f := range failed {
			if f == code {
				r = warnings.Region{Code: code, Failure: "HTTP 503"}
			}
		}
		s.Regions = append(s.Regions, r)
	}
	return s
}

func TestRunPublishesCompleteSnapshot(t *testing.T) {
	rec := &recorder{}
	if err := run(context.Background(), snapshot(), publication{client: rec, bucket: "weather-warnings", key: "warnings.json"}, true); err != nil {
		t.Fatal(err)
	}
	if rec.bucket != "weather-warnings" || rec.key != "warnings.json" || rec.cache != publishCache {
		t.Fatalf("put %s/%s cache %q", rec.bucket, rec.key, rec.cache)
	}
	if _, err := warnings.Parse(rec.body); err != nil {
		t.Fatalf("published body fails the reader contract: %v", err)
	}
}

func TestRunPublishesPartialSnapshotAndFails(t *testing.T) {
	rec := &recorder{}
	err := run(context.Background(), snapshot("he", "dg"), publication{client: rec, bucket: "b", key: "k"}, true)
	if err == nil || err.Error() != "incomplete regions he: HTTP 503; dg: HTTP 503" {
		t.Fatalf("want an incomplete-region error, got %v", err)
	}
	s, perr := warnings.Parse(rec.body)
	if perr != nil {
		t.Fatalf("partial body fails the reader contract: %v", perr)
	}
	for _, r := range s.Regions {
		if (r.Code == "he" || r.Code == "dg") == r.Complete {
			t.Fatalf("region %s complete=%v", r.Code, r.Complete)
		}
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// The feed can change before somebody repeats a failed run by hand, so the
// log of the run must say what each region answered.
func TestFailedRunSaysWhy(t *testing.T) {
	answer := func(status int, body string, header ...string) func() (*http.Response, error) {
		return func() (*http.Response, error) {
			h := http.Header{}
			if len(header) == 2 {
				h.Set(header[0], header[1])
			}
			return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(body))}, nil
		}
	}
	causes := []struct {
		code, want string
		reply      func() (*http.Response, error)
	}{
		{"os", "HTTP 503", answer(503, "busy")},
		{"he", "deadline exceeded", func() (*http.Response, error) { return nil, context.DeadlineExceeded }},
		{"gr", `"category" in "item"`, answer(200, `<rss version="2.0"><channel><item><category>wind</category></item></channel></rss>`)},
		{"st", `Age "60"`, answer(200, "", "Age", "60")},
		{"ta", "HTTP 302", answer(302, "", "Location", "https://example.invalid/")},
		{"dg", "syntax error", answer(200, `<rss version="2.0"></`+strings.Repeat("a", 1<<17)+`>`)},
	}
	at := time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)
	s := warnings.Collect(context.Background(), roundTrip(func(r *http.Request) (*http.Response, error) {
		for _, c := range causes {
			if strings.HasSuffix(r.URL.Path, "/"+c.code) {
				return c.reply()
			}
		}
		return nil, errors.New("unknown region")
	}), func() time.Time { return at })
	rec := &recorder{}
	err := run(context.Background(), s, publication{client: rec, bucket: "b", key: "k"}, true)
	if err == nil {
		t.Fatal("a run without one good region returned no error")
	}
	if len(err.Error()) > 2000 {
		t.Errorf("a feed put %d bytes in the log", len(err.Error()))
	}
	// Each cause stands after its own region and before the next one.
	rest := err.Error()
	for _, c := range causes {
		_, after, ok := strings.Cut(rest, c.code+": ")
		reason, _, _ := strings.Cut(after, "; ")
		if !ok || !strings.Contains(reason, c.want) {
			t.Errorf("region %s: got %q, want %q in %q", c.code, reason, c.want, err)
		}
		rest = after
	}
	// A connector refuses a document with a field that it does not know, so the
	// cause stays out of it.
	var doc struct {
		Regions []map[string]any `json:"regions"`
	}
	if err := json.Unmarshal(rec.body, &doc); err != nil || len(doc.Regions) != 6 {
		t.Fatalf("%d regions, %v", len(doc.Regions), err)
	}
	for _, r := range doc.Regions {
		for _, key := range []string{"code", "checked_at", "complete", "items"} {
			delete(r, key)
		}
		if len(r) != 0 {
			t.Errorf("the public document has new region fields: %v", r)
		}
	}
}

func TestFailureLogIsOneLineWithALevel(t *testing.T) {
	const want = `level=warn msg="incomplete regions he: unexpected \x1b[2J\nlevel=info"`
	if got := logLine(errors.New("incomplete regions he: unexpected \x1b[2J\nlevel=info")); got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

func TestRunRefusesInvalidSnapshot(t *testing.T) {
	rec := &recorder{}
	s := snapshot()
	s.Regions = s.Regions[:5]
	if err := run(context.Background(), s, publication{client: rec}, true); err == nil {
		t.Fatal("want a contract error")
	}
	if rec.body != nil {
		t.Fatal("an invalid snapshot reached storage")
	}
}

func TestRunReportsPutFailure(t *testing.T) {
	rec := &recorder{err: errors.New("denied")}
	err := run(context.Background(), snapshot("he"), publication{client: rec, bucket: "b", key: "k"}, true)
	if err == nil || err.Error() != "incomplete regions he: HTTP 503\npublish b/k: denied" {
		t.Fatalf("want the cause of the region and of the write, got %v", err)
	}
}

// storeEnv is the environment that the job gets for a store at the given URL.
func storeEnv(url string) map[string]string {
	return map[string]string{
		"BUCKET":                "weather-warnings",
		"AWS_ENDPOINT_URL":      url,
		"AWS_REGION":            "garage",
		"AWS_ACCESS_KEY_ID":     "id",
		"AWS_SECRET_ACCESS_KEY": "secret",
	}
}

func TestPublicationFromEnv(t *testing.T) {
	for _, tc := range []struct{ name, value, key, err string }{
		{"WARNINGS_KEY", "", "warnings.json", ""},
		{"WARNINGS_KEY", "other.json", "other.json", ""},
		{"BUCKET", " weather-warnings\n", "warnings.json", ""},
		{"BUCKET", "", "", "needs BUCKET"},
		{"AWS_ENDPOINT_URL", "", "", "AWS_ENDPOINT_URL"},
		{"AWS_ACCESS_KEY_ID", "", "", "access key id"},
		{"AWS_SECRET_ACCESS_KEY", "", "", "secret"},
	} {
		env := storeEnv("http://garage.example.invalid:3900")
		env[tc.name] = tc.value
		pub, err := publicationFromEnv(func(k string) string { return env[k] })
		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("%s=%q: error %v, want %q", tc.name, tc.value, err, tc.err)
			}
		} else if err != nil || pub.bucket != "weather-warnings" || pub.key != tc.key {
			t.Errorf("%s=%q: got %+v, %v", tc.name, tc.value, pub, err)
		}
	}
}

// Six feeds that hang leave 15 of the 75 seconds of a run. One write that hangs
// after them must not cost the run its snapshot.
func TestHungWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		previous := http.DefaultTransport
		defer func() { http.DefaultTransport = previous }()
		writes := 0
		http.DefaultTransport = roundTrip(func(r *http.Request) (*http.Response, error) {
			if writes++; writes == 1 {
				<-r.Context().Done()
				return nil, r.Context().Err()
			}
			return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
		})
		env := storeEnv("http://garage.example.invalid:3900")
		pub, err := publicationFromEnv(func(k string) string { return env[k] })
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		if err := run(ctx, snapshot(), pub, true); err != nil || writes != 2 {
			t.Fatalf("%d writes, %v", writes, err)
		}
	})
}

// TestMain is the command itself in a process that the function command starts.
func TestMain(m *testing.M) {
	if os.Getenv("RUN_COMMAND") != "" {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

type result struct {
	exit     int
	out, log string
	asked    []string // The requests that left the process.
	stored   string
}

// command runs main with the arguments. The process can reach one gateway only:
// it is a store, and a proxy that refuses each other host.
func command(t *testing.T, store bool, args ...string) (r result) {
	t.Helper()
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodConnect {
			r.asked = append(r.asked, "CONNECT "+req.Host)
			w.WriteHeader(http.StatusForbidden)
			return
		}
		body, _ := io.ReadAll(req.Body)
		r.asked, r.stored = append(r.asked, req.Method+" "+req.URL.Path), string(body)
	}))
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, args...)
	// Without GOCOVERDIR, a binary of go test -cover writes a warning to its log.
	cmd.Env = []string{"RUN_COMMAND=1", "HTTPS_PROXY=" + gateway.URL, "GOCOVERDIR=" + t.TempDir()}
	if store {
		for name, value := range storeEnv(gateway.URL) {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
	}
	var out, log strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &log
	if err := cmd.Run(); cmd.ProcessState == nil {
		t.Fatal(err)
	}
	gateway.Close()
	r.exit, r.out, r.log = cmd.ProcessState.ExitCode(), out.String(), log.String()
	return r
}

// complete returns the time of a printed document and its complete regions.
func complete(t *testing.T, out string) (created, regions string) {
	t.Helper()
	s, err := warnings.Parse([]byte(out))
	if err != nil {
		t.Fatalf("%v in %q", err, out)
	}
	for _, r := range s.Regions {
		if r.Complete {
			regions += r.Code + " "
		}
	}
	return s.CreatedAt.Format(time.RFC3339Nano), regions
}

// feeds writes the feeds of the six regions to a directory, without one of them.
func feeds(t *testing.T, without string) string {
	t.Helper()
	dir := t.TempDir()
	for code, name := range map[string]string{
		"os": "Orkney &amp; Shetland", "he": "Highlands &amp; Eilean Siar", "gr": "Grampian",
		"st": "Strathclyde", "ta": "Central, Tayside &amp; Fife", "dg": "Dumfries, Galloway, Lothian &amp; Borders",
	} {
		feed := fmt.Sprintf(`<rss version="2.0"><channel><title>Met Office warnings for %s</title><link>%s</link><description>Weather warnings of severe and extreme weather from the Met Office</description><pubDate>Tue, 10 Nov 2026 10:00:51 GMT</pubDate></channel></rss>`, name, warnings.OfficialURL)
		if code == without {
			continue
		}
		if err := os.WriteFile(filepath.Join(dir, code+".xml"), []byte(feed), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestRefusedArguments(t *testing.T) {
	dir := feeds(t, "")
	for _, tc := range []struct {
		args  []string
		store bool
		log   string
	}{
		{nil, true, "choose --fixtures DIR or --collect"},
		{[]string{"--collect", "--fixtures", dir}, true, "choose --fixtures DIR or --collect"},
		{[]string{"--publish", "--fixtures", dir}, true, "--publish needs --collect"},
		{[]string{"--collect", "--publish"}, false, "--publish needs BUCKET and AWS_ENDPOINT_URL"},
	} {
		r := command(t, tc.store, tc.args...)
		if r.exit != 2 || r.log != tc.log+"\n" || r.out != "" || r.asked != nil {
			t.Errorf("%q: %+v, want exit 2 and %q", tc.args, r, tc.log)
		}
	}
}

// A run with fixtures needs no store. Its clock is fixed, so it always prints the
// same document.
func TestFixtureRun(t *testing.T) {
	r := command(t, false, "--fixtures", feeds(t, ""))
	if created, regions := complete(t, r.out); r.exit != 0 || r.log != "" || r.asked != nil || created != "2026-11-13T12:00:07Z" || regions != "os he gr st ta dg " {
		t.Errorf("six feeds: %+v", r)
	}
	r = command(t, false, "--fixtures", feeds(t, "he"))
	if _, regions := complete(t, r.out); r.exit != 1 || !strings.HasPrefix(r.log, `level=warn msg="incomplete regions he: `) || !strings.Contains(r.log, "/he.xml: no such file") || r.asked != nil || regions != "os gr st ta dg " {
		t.Errorf("five feeds: %+v", r)
	}
}

// The job runs with these arguments. Without one answer it still replaces the
// snapshot, so that no person gets an old all-clear, and it fails.
func TestJobRun(t *testing.T) {
	r := command(t, true, "--collect", "--publish")
	asked := append(slices.Repeat([]string{"CONNECT www.metoffice.gov.uk:443"}, 6), "PUT /weather-warnings/warnings.json")
	if _, regions := complete(t, r.out); r.exit != 1 || !slices.Equal(r.asked, asked) || r.stored+"\n" != r.out || regions != "" {
		t.Errorf("%+v, want the requests %q", r, asked)
	}
	for _, want := range []string{"published weather-warnings/warnings.json", `level=warn msg="incomplete regions os: `} {
		if !strings.Contains(r.log, want) {
			t.Errorf("log %q has no %q", r.log, want)
		}
	}
}
