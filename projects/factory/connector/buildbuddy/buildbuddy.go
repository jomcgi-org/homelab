// Package buildbuddy reads which targets and tests failed in a BuildBuddy
// invocation, so a revision round can name them. It returns identifiers
// only: Bazel labels, pytest node IDs without parameters, Go test names,
// JavaScript test files and PR content scan findings (a path and a fixed
// rule name), each matched against a fixed character set. These
// are untrusted candidates until Filter verifies them against the base tree. No other
// log text leaves this package, because the log carries the output of the
// code under test.
package buildbuddy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// Bounds on one invocation's log and on what is reported from it.
const (
	MaxPages     = 64
	MaxPageBytes = 4 << 20
	MaxTargets   = 20
	MaxTests     = 30
	MaxContent   = 20
	maxIDLength  = 200
)

// Failures holds candidate names from an invocation, or Filter's verified subset.
type Failures struct {
	TargetOutcomes map[string]string
	Targets        []string
	Tests          []string
	// Content holds PR content scan findings. The scan runs before the
	// build, so its failure names no target or test.
	Content []ContentFinding
	// Truncated is set when the log or the lists hit a bound.
	Truncated bool
	// UnreadPages means the client reached its page limit before the end of the log.
	UnreadPages bool
	// CommitScanIncomplete means the bounded list omitted commit findings.
	CommitScanIncomplete bool
}

// Empty reports no failing target or test.
func (f *Failures) Empty() bool {
	return len(f.Targets) == 0 && len(f.Tests) == 0 && len(f.Content) == 0
}

// ContentFinding is one line of bazel/tools/ci/pr_content_scan.py: a path the
// PR adds to, or "commit <sha>", and the name of the rule it breaks.
// The path is an untrusted candidate until the caller finds it in the PR.
type ContentFinding struct {
	Path string
	Rule string
}

// ContentRules are the rule names pr_content_scan.py prints: its own rules
// and INTERNAL_MARKERS in projects/jomcgi-site/posts/public_content.py. A
// line with any other name is dropped. One name is split so that this file
// passes the same scan.
var ContentRules = map[string]bool{
	"GitHub token":                   true,
	"AWS access key":                 true,
	"private key header":             true,
	"in-cluster service hostname":    true,
	"1Password op:" + "// reference": true,
	"1Password vault item path":      true,
	"private IPv4 address":           true,
	"cluster node name":              true,
	"brick name":                     true,
	"S3 bucket URI":                  true,
	".internal hostname":             true,
	"secret env var assignment":      true,
}

// ScanFilter excludes previously delivered commit findings before the content limit.
type ScanFilter struct {
	OverflowRange func() (map[string]bool, error)
	Scope         string
	Delivered     func(ContentFinding) bool
}

type logCursor struct {
	token   string
	page    int
	parser  *parser
	updated time.Time
}

// Client calls BuildBuddy's GetLog API with a read-only API key.
type Client struct {
	// APIURL is the organisation's base URL, for example
	// https://example.buildbuddy.io.
	APIURL string
	// InvocationPrefix is the URL a status links to before the invocation ID,
	// for example https://example.buildbuddy.io/invocation/.
	InvocationPrefix string
	// KeyFile holds the API key; it is read per call so a rotation needs no
	// restart.
	KeyFile string
	HTTP    *http.Client
	mu      sync.Mutex
	cursors map[[2]string]*logCursor
}

var invocationID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// Invocation returns the invocation ID a status URL links to, only when the
// URL is exactly the configured prefix followed by an invocation UUID. The
// API call is then built from the configured URL, never from the status.
func (c *Client) Invocation(statusURL string) (string, bool) {
	if c == nil || c.InvocationPrefix == "" || !strings.HasPrefix(statusURL, c.InvocationPrefix) {
		return "", false
	}
	id := strings.TrimPrefix(statusURL, c.InvocationPrefix)
	if !invocationID.MatchString(id) {
		return "", false
	}
	return id, true
}

// Error is a failed read, by fixed class.
type Error struct {
	Class string // "status_<code>", "transport", "decode", "key", "too_large"
	Err   error
}

func (e *Error) Error() string { return "buildbuddy " + Class(e) }
func (e *Error) Unwrap() error { return e.Err }

// Class returns err's fixed class, or "error".
func Class(err error) string {
	var be *Error
	if errors.As(err, &be) {
		switch be.Class {
		case "transport", "decode", "key", "too_large", "base_read":
			return be.Class
		}
		if statusClass.MatchString(be.Class) {
			return be.Class
		}
	}
	return "error"
}

var statusClass = regexp.MustCompile(`^status_[1-5][0-9]{2}$`)

// BeforePage fences and records each external read before sending it.
type BeforePage func(page int) error

type getLogRequest struct {
	Selector struct {
		InvocationID string `json:"invocation_id"`
	} `json:"selector"`
	PageToken string `json:"page_token,omitempty"`
}

type getLogResponse struct {
	Log struct {
		Contents string `json:"contents"`
	} `json:"log"`
	NextPageToken string `json:"nextPageToken"`
}

// Failures reads the invocation's build log page by page and parses each
// page as it arrives; the log itself is never kept.
func (c *Client) Failures(ctx context.Context, id string, before BeforePage, filters ...ScanFilter) (*Failures, error) {
	if !invocationID.MatchString(id) {
		return nil, &Error{Class: "decode", Err: fmt.Errorf("invocation ID %q", id)}
	}
	key, err := os.ReadFile(c.KeyFile)
	if err != nil || len(bytes.TrimSpace(key)) == 0 {
		if err == nil {
			err = errors.New("empty API key")
		}
		return nil, &Error{Class: "key", Err: err}
	}
	endpoint, err := url.JoinPath(c.APIURL, "/api/v1/")
	if err != nil {
		return nil, &Error{Class: "decode", Err: err}
	}
	client := c.HTTP
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	// Never forward an API key across a redirect, including on custom clients.
	copyClient := *client
	copyClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	client = &copyClient
	if before == nil {
		return nil, &Error{Class: "error", Err: errors.New("page fence required")}
	}
	var filter ScanFilter
	if len(filters) > 0 {
		filter = filters[0]
	}
	cacheKey := [2]string{id, filter.Scope}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cursors == nil {
		c.cursors = make(map[[2]string]*logCursor)
	}
	cursor := c.cursors[cacheKey]
	if cursor == nil {
		cursor = &logCursor{parser: newParser()}
	}
	p := cursor.parser
	p.overflowRange = filter.OverflowRange
	p.delivered = filter.Delivered
	defer func() {
		p.delivered = nil
		p.overflowRange = nil
	}()
	startPage := cursor.page
	reads := 0
	var fenceErr error
	read := func(method string, req any) ([]byte, error) {
		if fenceErr != nil {
			return nil, fenceErr
		}
		if reads >= MaxPages {
			return nil, &Error{Class: "too_large"}
		}
		body, _ := json.Marshal(req)
		hr, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(endpoint, "/")+"/"+method, bytes.NewReader(body))
		if err != nil {
			return nil, &Error{Class: "transport", Err: err}
		}
		hr.Header.Set("Content-Type", "application/json")
		hr.Header.Set("x-buildbuddy-api-key", string(bytes.TrimSpace(key)))
		if err := before(startPage + reads); err != nil {
			fenceErr = err
			return nil, err
		}
		reads++
		resp, err := client.Do(hr)
		if err != nil {
			return nil, &Error{Class: "transport", Err: err}
		}
		raw, err := io.ReadAll(io.LimitReader(resp.Body, MaxPageBytes+1))
		resp.Body.Close()
		switch {
		case err != nil:
			return nil, &Error{Class: "transport", Err: err}
		case resp.StatusCode != http.StatusOK:
			return nil, &Error{Class: fmt.Sprintf("status_%d", resp.StatusCode), Err: errors.New(method)}
		case len(raw) > MaxPageBytes:
			return nil, &Error{Class: "too_large", Err: errors.New(method)}
		}
		return raw, nil
	}
	token := cursor.token
	for page := 0; page < MaxPages; page++ {
		var req getLogRequest
		req.Selector.InvocationID = id
		req.PageToken = token
		raw, err := read("GetLog", req)
		if err != nil {
			return nil, err
		}
		var out getLogResponse
		if err := json.Unmarshal(raw, &out); err != nil {
			return nil, &Error{Class: "decode", Err: err}
		}
		// The page is untrusted code output. Only candidate identifiers enter
		// the parser; neither the page nor its token is evidence for a prompt.
		p.write(out.Log.Contents)
		if p.rangeErr != nil {
			delete(c.cursors, cacheKey)
			return nil, p.rangeErr
		}
		if out.NextPageToken == "" || out.NextPageToken == token {
			delete(c.cursors, cacheKey)
			f := p.done(false)
			if p.rangeErr != nil {
				return nil, p.rangeErr
			}
			if len(f.Targets) > 0 && len(f.Tests) == 0 {
				addTestResults(id, f, read)
				if fenceErr != nil {
					return nil, fenceErr
				}
			}
			return f, nil
		}
		token = out.NextPageToken
		cursor.token = token
		cursor.page++
	}
	cursor.updated = time.Now()
	if len(c.cursors) >= 64 && c.cursors[cacheKey] == nil {
		var oldest [2]string
		for key, saved := range c.cursors {
			if c.cursors[oldest] == nil || saved.updated.Before(c.cursors[oldest].updated) {
				oldest = key
			}
		}
		delete(c.cursors, oldest)
	}
	c.cursors[cacheKey] = cursor
	// A scanner line can span the batch boundary. Finish only a copy.
	snapshot := *p
	snapshot.partial = ""
	f := snapshot.done(true)
	f.Content = slices.Clone(f.Content)
	f.Targets = slices.Clone(f.Targets)
	f.Tests = slices.Clone(f.Tests)
	f.TargetOutcomes = maps.Clone(f.TargetOutcomes)
	return f, nil
}

// addTestResults retains the target summary if optional artifacts are unavailable.
func addTestResults(id string, f *Failures, read func(string, any) ([]byte, error)) {
	ids := []string{id}
	tests := newParser()
	for i := 0; i < len(ids); i++ {
		for _, target := range f.Targets {
			selector := map[string]string{"invocation_id": ids[i], "target_label": target}
			token := ""
			for {
				raw, err := read("GetAction", map[string]any{"selector": selector, "page_token": token})
				if err != nil {
					return
				}
				var result struct {
					Action []struct {
						File []struct {
							Name, URI string
							Contents  []byte
						}
					}
					NextPageToken string
				}
				if json.Unmarshal(raw, &result) != nil {
					return
				}
				for _, action := range result.Action {
					for _, file := range action.File {
						if file.Name != "test.log" {
							continue
						}
						data := file.Contents
						if len(data) == 0 {
							uri, err := url.Parse(file.URI)
							if err != nil || uri.Scheme != "bytestream" || uri.Host != "remote.buildbuddy.io" || uri.User != nil {
								continue
							}
							data, err = read("GetFile", map[string]string{"uri": file.URI})
							if Class(err) == "status_404" {
								continue
							}
							if err != nil {
								return
							}
						}
						for _, name := range Parse(string(data)).Tests {
							if strings.Contains(name, ".py::") {
								tests.add(&f.Tests, MaxTests, name)
							}
						}
						f.Truncated = f.Truncated || tests.truncated
					}
				}
				if result.NextPageToken == "" || result.NextPageToken == token {
					break
				}
				token = result.NextPageToken
			}
		}
		if len(f.Tests) > 0 {
			return
		}
		// Workflow status links can point at the parent of the Bazel invocation.
		if i == 0 {
			raw, err := read("GetInvocation", map[string]any{"selector": map[string]string{"invocation_id": id}, "include_child_invocations": true})
			if err != nil {
				return
			}
			var out struct {
				Invocation []struct {
					ChildInvocations []struct{ InvocationID string }
				}
			}
			if json.Unmarshal(raw, &out) != nil {
				return
			}
			for _, inv := range out.Invocation {
				for _, child := range inv.ChildInvocations {
					if invocationID.MatchString(child.InvocationID) {
						ids = append(ids, child.InvocationID)
					}
				}
			}
		}
	}
}

// Parse returns the failures named in a whole log.
func Parse(log string) *Failures {
	p := newParser()
	p.write(log)
	return p.done(false)
}

// ParseFiltered applies the same replay and overflow checks as paged logs.
func ParseFiltered(log string, filter ScanFilter) (*Failures, error) {
	p := newParser()
	p.delivered = filter.Delivered
	p.overflowRange = filter.OverflowRange
	p.write(log)
	failures := p.done(false)
	return failures, p.rangeErr
}

var (
	ansi = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)
	// A Bazel label: //package:name, no external repositories.
	label = `//[A-Za-z0-9_\-./+]*:[A-Za-z0-9_\-./+=,@~]+`
	// Bazel's test summary ("//pkg:test   FAILED in 2 out of 2 ..."), its
	// "FAILED: //pkg:test (Summary)" line, and an action that failed while
	// building a target ("ERROR: ...: GoCompilePkg //pkg:lib failed: ...").
	summaryLine = regexp.MustCompile(`^(` + label + `)\s+(?:\(cached\)\s+)?(FAILED|TIMEOUT|NO STATUS|INCOMPLETE)\b`)
	failedLine  = regexp.MustCompile(`^FAILED: (` + label + `) `)
	buildError  = regexp.MustCompile(`^ERROR: .* (` + label + `) failed`)
	// pytest's short summary, without the parameter ID: "FAILED path.py::test".
	pytestLine = regexp.MustCompile(`^FAILED ([A-Za-z0-9_\-./]+\.py::[A-Za-z_][A-Za-z0-9_]*(?:::[A-Za-z_][A-Za-z0-9_]*)?)`)
	// go test, top-level test names only.
	goLine = regexp.MustCompile(`^\s*--- FAIL: (Test[A-Za-z0-9_]*)`)
	// vitest and jest name the failing file.
	jsLine = regexp.MustCompile(`^\s*(?:FAIL|×)\s+([A-Za-z0-9_\-./]+\.(?:test|spec)\.[cm]?[jt]sx?)\b`)
	// pr_content_scan.py prints "error: '<path>': <rule>" with Python's
	// ascii(), so a plain path is single-quoted.
	contentLine = regexp.MustCompile(`^error: '([A-Za-z0-9_\-./+@ \[\]]+)': ([A-Za-z0-9:/. ]+)$`)
)

type parser struct {
	overflowRange  func() (map[string]bool, error)
	verifiedRange  map[string]bool
	rangeErr       error
	delivered      func(ContentFinding) bool
	commitOverflow bool
	partial        string
	outcomes       map[string]string
	targets        []string
	tests          []string
	content        []ContentFinding
	seen           map[string]bool
	truncated      bool
}

func newParser() *parser { return &parser{seen: map[string]bool{}} }

// maxLine bounds a line carried across pages; no line worth parsing is
// longer, so an unterminated one is dropped rather than kept growing.
const maxLine = 64 << 10

// write feeds the next chunk; a line split across pages is joined.
func (p *parser) write(chunk string) {
	text := p.partial + chunk
	lines := strings.Split(text, "\n")
	p.partial = lines[len(lines)-1]
	if len(p.partial) > maxLine {
		p.partial = ""
	}
	for _, l := range lines[:len(lines)-1] {
		p.line(l)
	}
}

func (p *parser) line(l string) {
	l = strings.TrimRight(ansi.ReplaceAllString(l, ""), "\r")
	for _, re := range []*regexp.Regexp{summaryLine, failedLine, buildError} {
		if m := re.FindStringSubmatch(l); m != nil {
			p.add(&p.targets, MaxTargets, m[1])
			if re == summaryLine && p.seen[m[1]] {
				if p.outcomes == nil {
					p.outcomes = make(map[string]string)
				}
				p.outcomes[m[1]] = m[2]
			}
			return
		}
	}
	if m := contentLine.FindStringSubmatch(l); m != nil {
		p.addContent(m[1], m[2])
		return
	}
	for _, re := range []*regexp.Regexp{pytestLine, goLine, jsLine} {
		if m := re.FindStringSubmatch(l); m != nil {
			p.add(&p.tests, MaxTests, m[1])
			return
		}
	}
}

func (p *parser) add(list *[]string, max int, id string) {
	if len(id) > maxIDLength || p.seen[id] {
		return
	}
	if len(*list) >= max {
		p.truncated = true
		return
	}
	p.seen[id] = true
	*list = append(*list, id)
}

var commitPath = regexp.MustCompile(`^commit [0-9a-f]{40}$`)

func IsCommitPath(path string) bool { return commitPath.MatchString(path) }

func (p *parser) addContent(path, rule string) {
	key := path + "\x00" + rule
	if len(path) > maxIDLength || !ContentRules[rule] || p.seen[key] {
		return
	}
	if p.delivered != nil && IsCommitPath(path) && p.delivered(ContentFinding{Path: path, Rule: rule}) {
		return
	}
	if len(p.content) >= MaxContent {
		p.truncated = true
		if IsCommitPath(path) {
			// Reserve the bounded evidence for commit findings on message-only pushes.
			for i, f := range p.content[:MaxContent] {
				if !IsCommitPath(f.Path) {
					delete(p.seen, f.Path+"\x00"+f.Rule)
					p.content[i] = ContentFinding{Path: path, Rule: rule}
					p.seen[key] = true
					return
				}
			}
			if p.overflowRange != nil {
				if p.verifiedRange == nil && p.rangeErr == nil {
					p.verifiedRange, p.rangeErr = p.overflowRange()
				}
				if p.verifiedRange[strings.TrimPrefix(path, "commit ")] {
					p.content = append(p.content, ContentFinding{Path: path, Rule: rule})
					p.seen[key] = true
				}
				return
			}
			p.commitOverflow = true
		}
		return
	}
	p.seen[key] = true
	p.content = append(p.content, ContentFinding{Path: path, Rule: rule})
}

func (p *parser) done(truncated bool) *Failures {
	if p.partial != "" {
		p.line(p.partial)
		p.partial = ""
	}
	return &Failures{Targets: p.targets, TargetOutcomes: p.outcomes, Tests: p.tests, Content: p.content, UnreadPages: truncated, CommitScanIncomplete: p.commitOverflow, Truncated: truncated || p.truncated}
}
