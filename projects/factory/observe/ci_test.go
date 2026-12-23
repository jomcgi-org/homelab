package observe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const testInvocation = "58fa4b87-5459-4c09-815d-b171ba56a95e"

// fakeBuildBuddy serves pages in order from token "0"; with no token it
// serves only the last page, as BuildBuddy's GetLog does.
func fakeBuildBuddy(t *testing.T, pages []string) (*CI, *[]string) {
	t.Helper()
	var tokens []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/GetLog" || r.Header.Get("x-buildbuddy-api-key") != "test-key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var req struct {
			Selector struct {
				InvocationID string `json:"invocation_id"`
			} `json:"selector"`
			PageToken string `json:"page_token"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Selector.InvocationID != testInvocation {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		tokens = append(tokens, req.PageToken)
		i := len(pages) - 1
		if req.PageToken != "" {
			i = 0
			for _, c := range req.PageToken {
				i = i*10 + int(c-'0')
			}
		}
		next := ""
		if i+1 < len(pages) {
			next = strings.Repeat("0", 3) + string(rune('0'+i+1))
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"log": map[string]string{"contents": pages[i]}, "nextPageToken": next})
	}))
	t.Cleanup(srv.Close)
	key := filepath.Join(t.TempDir(), "api-key")
	if err := os.WriteFile(key, []byte("test-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return &CI{APIURL: srv.URL, KeyFile: key, Client: srv.Client()}, &tokens
}

var ciPages = []string{
	"Streaming workflow logs\nerror: 'projects/a/admission.yaml': cluster node name\nCommand ",
	"failed: exit status 1\nINFO: Analyzed 4 targets\n\x1b[31m--- FAIL: TestX (0.1s)\x1b[0m\n    x_test.go:41: got 2, want 3\n" +
		"    detail line\nnoise 1\nnoise 2\nnoise 3\nnoise 4\nAuthorization: Bearer abcDEF123456789xyz\n",
	"//pkg:x_test FAILED in 1s\nRemote run completed",
}

func TestCILogReadsTheWholeLogFromItsStart(t *testing.T) {
	ci, tokens := fakeBuildBuddy(t, ciPages)
	r := &Reader{CI: ci}
	got, err := r.CILog(context.Background(), CILogArgs{Invocation: testInvocation})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(*tokens, ",") != "0,0001,0002" || got.Pages != 3 || got.Truncated {
		t.Fatalf("tokens = %q, result = %+v", *tokens, got)
	}
	want := []string{
		"error: 'projects/a/admission.yaml': cluster node name",
		"Command failed: exit status 1",
		"INFO: Analyzed 4 targets",
		"--- FAIL: TestX (0.1s)",
		"    x_test.go:41: got 2, want 3",
		"    detail line",
		"noise 1",
		"noise 2",
		"//pkg:x_test FAILED in 1s",
		"Remote run completed",
	}
	if strings.Join(got.Lines, "\n") != strings.Join(want, "\n") {
		t.Fatalf("lines =\n%s\nwant\n%s", strings.Join(got.Lines, "\n"), strings.Join(want, "\n"))
	}
	if got.LinesRead != 14 {
		t.Errorf("lines_read = %d", got.LinesRead)
	}
}

func TestCILogGrepAllAndTail(t *testing.T) {
	ci, _ := fakeBuildBuddy(t, ciPages)
	r := &Reader{CI: ci}
	got, err := r.CILog(context.Background(), CILogArgs{Invocation: testInvocation, Grep: "NOISE", Tail: 2})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got.Lines, "|") != "noise 3|noise 4" || got.Matched != 4 {
		t.Fatalf("grep = %+v", got)
	}
	got, err = r.CILog(context.Background(), CILogArgs{Invocation: testInvocation, All: true, Tail: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if got.Matched != 14 || got.Lines[0] != "Streaming workflow logs" {
		t.Fatalf("all = %+v", got)
	}
}

func TestCILogRedactsBeforeTheSearchAndTheCut(t *testing.T) {
	dots := strings.Repeat(".", ciMaxLine-6)
	const cut = " [line cut]"
	for _, tc := range []struct {
		name  string
		pages []string
		grep  string
		want  []string
	}{
		{"empty lines", []string{"a\n\n\x1b[0m\r\nb"}, "", []string{"a", "b"}},
		{"hidden value", []string{"retry password=synthetic-marker"}, "marker", nil},
		{"text beside it", []string{"retry password=synthetic-marker"}, "RETRY", []string{"retry password=" + Redacted}},
		{"token at the cut", []string{dots + "ghp_" + strings.Repeat("x", 24)}, "", []string{dots + Redacted[:6] + cut}},
		{
			"token at the scan limit",
			[]string{"github_pat_" + strings.Repeat("a", ciScanLine-27) + ";github_pat_" + strings.Repeat("b", 30)},
			"",
			[]string{Redacted + cut},
		},
		{"text past the scan limit", []string{strings.Repeat("a ", ciScanLine/2) + "marker"}, "marker", nil},
		{"line at the scan limit", []string{strings.Repeat("x", ciScanLine)}, "", []string{strings.Repeat("x", ciMaxLine) + cut}},
		{"one long word", []string{strings.Repeat("x", ciScanLine+1)}, "", []string{cut}},
		{"long line that ends with its page", []string{"head " + strings.Repeat("y", ciScanLine), "\nlast"}, "", []string{"head" + cut, "last"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ci, _ := fakeBuildBuddy(t, tc.pages)
			got, err := (&Reader{CI: ci}).CILog(t.Context(), CILogArgs{Invocation: testInvocation, Grep: tc.grep, All: tc.grep == ""})
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got.Lines, tc.want) || got.Matched != len(tc.want) {
				t.Errorf("matched %d, lines = %q, want %q", got.Matched, got.Lines, tc.want)
			}
			unread := slices.ContainsFunc(strings.Split(strings.Join(tc.pages, ""), "\n"), func(l string) bool { return len(l) > ciScanLine })
			if got.Truncated != unread {
				t.Errorf("truncated = %v, want %v", got.Truncated, unread)
			}
		})
	}
}

func TestCILogSaysThatTheLogIsLonger(t *testing.T) {
	pages := slices.Repeat([]string{"error: x\n"}, ciMaxPages+1)
	for _, n := range []int{ciMaxPages, ciMaxPages + 1} {
		ci, _ := fakeBuildBuddy(t, pages[:n])
		got, err := (&Reader{CI: ci}).CILog(t.Context(), CILogArgs{Invocation: testInvocation})
		if err != nil {
			t.Fatal(err)
		}
		if longer := n > ciMaxPages; got.Pages != ciMaxPages || got.Truncated != longer {
			t.Errorf("log of %d pages: read %d, truncated = %v, want %v", n, got.Pages, got.Truncated, longer)
		}
	}
}

func TestCILogKeepsAnErrorThatTheRedactionHides(t *testing.T) {
	ci, _ := fakeBuildBuddy(t, []string{"ok\nrefresh token: timeout after 30s\n"})
	got, err := (&Reader{CI: ci}).CILog(t.Context(), CILogArgs{Invocation: testInvocation})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"refresh token: " + Redacted + " after 30s"}; !slices.Equal(got.Lines, want) {
		t.Errorf("lines = %q, want %q", got.Lines, want)
	}
}

func TestCILogKeepsOnlyTheStartOfALongLineBetweenPages(t *testing.T) {
	f := &ciFilter{tail: 1}
	f.write(strings.Repeat("x", 4*ciScanLine))
	if len(f.partial) > ciScanLine+1 {
		t.Errorf("the filter holds %d bytes of an unfinished line", len(f.partial))
	}
}

func TestCILogAnswerKeepsTheNewestLines(t *testing.T) {
	var log strings.Builder
	for i := range MaxCILines {
		fmt.Fprintf(&log, "ERROR %d in \"a\", \"b\", \"c\" and \"d\": %s\n", i, strings.Repeat("x y ", 20))
	}
	log.WriteString("ERROR: Build did NOT complete successfully\n")
	ci, _ := fakeBuildBuddy(t, []string{log.String()})
	text, got := answer(t, &Reader{CI: ci}, "ci_log", fmt.Sprintf(`{"invocation":%q,"tail":%d}`, testInvocation, MaxCILines))
	if got == nil || len(text) > DefaultMaxResponse || len(text) < DefaultMaxResponse*9/10 {
		t.Fatalf("answer of %d bytes, structured %v", len(text), got != nil)
	}
	lines := got["lines"].([]any)
	if lines[len(lines)-1] != "ERROR: Build did NOT complete successfully" || got["matched"] != float64(MaxCILines+1) {
		t.Errorf("newest line %q, matched %v", lines[len(lines)-1], got["matched"])
	}
}

func TestCILogRefusesBadArguments(t *testing.T) {
	ci, tokens := fakeBuildBuddy(t, ciPages)
	r := &Reader{CI: ci}
	var pe *ParamError
	for _, a := range []CILogArgs{
		{Invocation: "../GetLog"},
		{Invocation: strings.ToUpper(testInvocation)},
		{Invocation: testInvocation, Tail: MaxCILines + 1},
		{Invocation: testInvocation, Grep: strings.Repeat("x", 201)},
	} {
		if _, err := r.CILog(context.Background(), a); !errors.As(err, &pe) {
			t.Errorf("%+v: err = %v", a, err)
		}
	}
	if len(*tokens) != 0 {
		t.Errorf("a refused call read the log: %q", *tokens)
	}
	if _, err := r.CILog(context.Background(), CILogArgs{Invocation: "00000000-0000-0000-0000-000000000000"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown invocation: %v", err)
	}
}

func TestCILogToolRedactsAndIsListedOnlyWithAKey(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	h := &Handler{Reader: &Reader{}, Verifier: fakeVerifier{}, Log: log}
	_, out := call(t, h, "Bearer x", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"ci_log","arguments":{"invocation":"`+testInvocation+`"}}}`)
	if out["result"].(map[string]any)["isError"] != true {
		t.Fatalf("ci_log without a key = %v", out)
	}
	ci, _ := fakeBuildBuddy(t, ciPages)
	h.Reader.CI = ci
	_, out = call(t, h, "Bearer x", `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	listed := false
	for _, tool := range out["result"].(map[string]any)["tools"].([]any) {
		listed = listed || tool.(map[string]any)["name"] == "ci_log"
	}
	if !listed {
		t.Fatal("ci_log is not listed with a key")
	}
	_, out = call(t, h, "Bearer x", `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"ci_log","arguments":{"invocation":"`+testInvocation+`","all":true}}}`)
	text := out["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(text, "x_test.go:41") || strings.Contains(text, "abcDEF123456789xyz") {
		t.Fatalf("ci_log text = %s", text)
	}
}

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestCILogInvalidUUIDShape(t *testing.T) {
	r := Reader{CI: &CI{}}
	for _, id := range []string{testInvocation[:35], testInvocation + "0", "g" + testInvocation[1:], strings.Replace(testInvocation, "-", "", 1)} {
		_, err := r.CILog(t.Context(), CILogArgs{Invocation: id})
		var pe *ParamError
		if !errors.As(err, &pe) || pe.Param != "invocation" {
			t.Errorf("invocation %q: %v", id, err)
		}
	}
}

func TestGetLogPageByteLimit(t *testing.T) {
	const page = `{"log":{"contents":"line"},"nextPageToken":"1"}`
	for _, extra := range []int{0, 1} {
		body := page + strings.Repeat(" ", ciMaxPageBytes-len(page)+extra)
		client := &http.Client{Transport: transportFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
		})}
		ci := CI{APIURL: "https://ci.example"}
		got, next, err := ci.page(t.Context(), client, nil, testInvocation, "0")
		if extra == 0 {
			if err != nil || got != "line" || next != "1" {
				t.Fatalf("at limit: got %q, %q, %v", got, next, err)
			}
		} else if err == nil || got != "" || next != "" {
			t.Fatalf("over limit: got %q, %q, %v", got, next, err)
		}
	}
}
