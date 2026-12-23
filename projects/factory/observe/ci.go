package observe

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
)

// Bounds on one ci_log read.
const (
	ciMaxPages     = 64
	ciMaxPageBytes = 4 << 20
	ciMaxBytes     = 32 << 20
	DefaultCILines = 100
	MaxCILines     = 1000
	ciMaxLine      = 2000
	// ciScanLine is how much of one line is searched.
	ciScanLine   = 64 << 10
	ciAfterLines = 3
)

// CI reads BuildBuddy invocation logs with a read-only API key. The key
// stays in this pod; callers see only filtered lines.
type CI struct {
	// APIURL is BuildBuddy's API origin, such as https://example.buildbuddy.io.
	APIURL  string
	KeyFile string
	Client  *http.Client
}

// CILogArgs are the ci_log tool's arguments.
type CILogArgs struct {
	Invocation string `json:"invocation"`
	Grep       string `json:"grep,omitempty"`
	// All returns every line; by default only error-shaped lines and the
	// few lines after each are kept.
	All  bool `json:"all,omitempty"`
	Tail int  `json:"tail,omitempty"`
}

// CILogResult is the newest matching lines of one invocation's log: at most
// tail, and only as many as fit in the answer.
type CILogResult struct {
	Invocation string   `json:"invocation"`
	Pages      int      `json:"pages"`
	LinesRead  int      `json:"lines_read"`
	Matched    int      `json:"matched"`
	Lines      []string `json:"lines"`
	// Truncated is set when the log was longer than one read covers, or one
	// of its lines longer than ciScanLine; the lines then miss that end.
	Truncated bool `json:"truncated,omitempty"`
}

var (
	ciInvocation = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	ciANSI       = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)
	// An error-shaped line: Bazel, Go, pytest, Python, shell and guard
	// failures. The match is broad; tail and the size cap bound the answer.
	ciError = regexp.MustCompile(`(?i)\b(error|errors|fail|failed|failure|failures|panic|fatal|exception|traceback|timeout|timed out)\b|^\s+\S+\.go:\d+: |^E\s{2,}|✗|max_lines`)
)

// CILog reads the whole log of a BuildBuddy invocation, oldest page first,
// and returns the newest tail lines that pass the filter.
func (r *Reader) CILog(ctx context.Context, a CILogArgs) (CILogResult, error) {
	if r.CI == nil {
		return CILogResult{}, ErrNotFound
	}
	if !ciInvocation.MatchString(a.Invocation) {
		return CILogResult{}, &ParamError{"invocation", "must be a BuildBuddy invocation ID (a lowercase UUID)"}
	}
	if len(a.Grep) > 200 {
		return CILogResult{}, &ParamError{"grep", "must be at most 200 characters"}
	}
	tail, err := bound("tail", a.Tail, DefaultCILines, MaxCILines)
	if err != nil {
		return CILogResult{}, err
	}
	key, err := os.ReadFile(r.CI.KeyFile)
	if err != nil || len(bytes.TrimSpace(key)) == 0 {
		return CILogResult{}, fmt.Errorf("buildbuddy key: %w", err)
	}
	client := r.CI.Client
	if client == nil {
		client = http.DefaultClient
	}
	// Never forward the key across a redirect.
	c := *client
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	res := CILogResult{Invocation: a.Invocation}
	f := &ciFilter{grep: strings.ToLower(a.Grep), all: a.All, tail: tail}
	// GetLog without a token starts at the newest chunk; chunk 0 is the start.
	token, total := "0", 0
	for {
		if res.Pages == ciMaxPages || total >= ciMaxBytes {
			res.Truncated = true
			break
		}
		contents, next, err := r.CI.page(ctx, &c, key, a.Invocation, token)
		if err != nil {
			return CILogResult{}, err
		}
		res.Pages++
		total += len(contents)
		f.write(contents)
		if next == "" || next == token {
			break
		}
		token = next
	}
	f.flush()
	res.Truncated = res.Truncated || f.cut
	res.LinesRead, res.Matched, res.Lines = f.read, f.matched, []string{}
	empty, _ := json.Marshal(res)
	lines, _ := newest(f.out, r.maxResponse()-len(empty))
	res.Lines = append(res.Lines, lines...)
	return res, nil
}

func (ci *CI) page(ctx context.Context, c *http.Client, key []byte, id, token string) (string, string, error) {
	body, _ := json.Marshal(map[string]any{"selector": map[string]string{"invocation_id": id}, "page_token": token})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(ci.APIURL, "/")+"/api/v1/GetLog", bytes.NewReader(body))
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-buildbuddy-api-key", string(bytes.TrimSpace(key)))
	resp, err := c.Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, ciMaxPageBytes+1))
	if err != nil {
		return "", "", err
	}
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return "", "", ErrNotFound
	case resp.StatusCode != http.StatusOK:
		// The body is BuildBuddy's text; only the status reaches the caller.
		return "", "", &APIError{Status: resp.StatusCode, Message: "BuildBuddy GetLog refused the read"}
	case len(raw) > ciMaxPageBytes:
		return "", "", fmt.Errorf("GetLog page over %d bytes", ciMaxPageBytes)
	}
	var out struct {
		Log struct {
			Contents string `json:"contents"`
		} `json:"log"`
		NextPageToken string `json:"nextPageToken"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", "", err
	}
	return out.Log.Contents, out.NextPageToken, nil
}

// ciFilter keeps the newest tail lines that pass grep and, unless all is
// set, are error-shaped or follow one closely.
type ciFilter struct {
	grep    string
	all     bool
	tail    int
	partial string
	after   int
	cut     bool // a line was longer than ciScanLine
	read    int
	matched int
	out     []string
}

func (f *ciFilter) write(chunk string) {
	lines := strings.Split(f.partial+chunk, "\n")
	f.partial = lines[len(lines)-1]
	// One byte over the limit, so that line knows it was cut.
	f.partial = f.partial[:min(len(f.partial), ciScanLine+1)]
	for _, l := range lines[:len(lines)-1] {
		f.line(l)
	}
}

func (f *ciFilter) flush() {
	if f.partial != "" {
		f.line(f.partial)
		f.partial = ""
	}
}

func (f *ciFilter) line(l string) {
	f.read++
	cut := len(l) > ciScanLine
	if cut {
		// End between two words: half a secret does not look like one.
		l = l[:max(0, strings.LastIndexAny(l[:ciScanLine], " \t\"',;&"))]
		f.cut = true
	}
	l = strings.TrimRight(ciANSI.ReplaceAllString(l, ""), "\r ")
	if l == "" && !cut {
		return
	}
	if !f.all && f.grep == "" {
		switch {
		// Before Redact, which hides the error word of "token: timeout after 30s".
		case ciError.MatchString(l):
			f.after = ciAfterLines
		case f.after > 0:
			f.after--
		default:
			return
		}
	}
	// Before the search and before the cut to ciMaxLine. The answer then
	// depends only on text that the caller may read.
	l = Redact(l)
	if f.grep != "" && !strings.Contains(strings.ToLower(l), f.grep) {
		return
	}
	if len(l) > ciMaxLine {
		l, cut = l[:ciMaxLine], true
	}
	if cut {
		l += " [line cut]"
	}
	f.matched++
	f.out = append(f.out, l)
	if len(f.out) > f.tail {
		f.out = f.out[len(f.out)-f.tail:]
	}
}
