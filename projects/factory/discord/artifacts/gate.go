package artifacts

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// The render gate (projects/factory/discord/gate) opens a page in a browser and
// returns its faults and its pictures. With GATE_MODE=block, put stores a kit
// page only after the gate finds no fault. server-agents.md has the diagram.

const (
	// putTimeout bounds one put with a gate. A client gives an HTTP MCP server
	// 60 seconds to start its answer.
	putTimeout = 55 * time.Second

	// gateTimeout bounds one call. The README of the gate asks for this number.
	gateTimeout = 45 * time.Second

	// A second try needs a first answer in retryWithin. It starts after the
	// Retry-After time, maxRetryAfter at most, and only when retryRoom is left:
	// the gate lets a call wait 10 seconds and measures a page for 20.
	retryWithin   = 10 * time.Second
	maxRetryAfter = 5 * time.Second
	retryRoom     = 30 * time.Second

	// maxGateAnswer is the most bytes of an answer. The gate reads 32 MiB from
	// a check at most, and then adds the lines: 202 of about 1,600 characters,
	// each of 6 bytes at most, which is less than 2 MiB.
	maxGateAnswer = 34 << 20

	// maxGateError is the most bytes that are read of an error of the gate.
	maxGateError = 64 << 10

	// maxGateFaults and maxGateText bound the faults of one result.
	maxGateFaults = 30
	maxGateText   = 300 // characters

	// gateScreens is how many pictures of each state the gate is asked for.
	gateScreens = 3

	// maxPicture and maxPictures bound one picture, and all pictures of one
	// result, in bytes. Each is about twice the largest number of the five
	// template pages of the kit: 156 KB for one, and 391 KB for four.
	maxPicture  = 320 << 10
	maxPictures = 800 << 10
)

// resultPictures are the pictures of one result, in their order. None is dark:
// a fault of a dark state is in the fault lines.
var resultPictures = []gateScreen{
	{Width: 390, Theme: "light", Index: 0},
	{Width: 390, Theme: "light", Index: 1},
	{Width: 390, Theme: "light", Index: 2},
	{Width: 1360, Theme: "light", Index: 0},
}

// Gate calls the render gate.
type Gate struct {
	url  string
	http *http.Client
}

// NewGate reads the GATE_MODE and GATE_URL settings. The mode off, which is
// also the mode with no value, gives no gate.
func NewGate(mode, address string) (*Gate, error) {
	switch mode {
	case "", "off":
		return nil, nil
	case "block":
	default:
		return nil, fmt.Errorf("GATE_MODE is %q; it must be off or block", mode)
	}
	if address == "" {
		return nil, errors.New("GATE_URL is required with GATE_MODE=block")
	}
	u, err := url.Parse(address)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("GATE_URL is %q; it must be an http(s) URL", address)
	}
	return &Gate{
		url: strings.TrimRight(address, "/") + "/check?screens=" + strconv.Itoa(gateScreens),
		http: &http.Client{
			// The page goes to the gate and to no other address.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

// gateError says that the check of a page did not run.
type gateError struct {
	status int    // 0 with no answer
	reason string // one of the texts of this file, so the log has no word of the page
	detail string // the text of the gate, for the model only

	again bool // a second try can help
	wait  time.Duration
}

func (e *gateError) Error() string {
	text := "The page was not stored, because its check in the browser did not run: " + e.reason + "."
	if e.detail != "" {
		text += " The gate says: " + e.detail + "."
	}
	return text + " Call put again."
}

// gateFault is one fault, as the gate writes it.
type gateFault struct {
	Check string `json:"check"`
	State struct {
		Width int    `json:"width"`
		Theme string `json:"theme"`
	} `json:"state"`
	Element string `json:"element"`
	Value   string `json:"value"`
	Limit   string `json:"limit"`
	Count   int    `json:"count"`
}

// gateScreen is one picture, as the gate writes it.
type gateScreen struct {
	Width int    `json:"width"`
	Theme string `json:"theme"`
	Index int    `json:"index"`
	Of    int    `json:"of"`
	PNG   []byte `json:"png"`

	size int // of PNG, which is not kept over maxPicture
}

func (s *gateScreen) label() string {
	return fmt.Sprintf("%d px, %s, screen %d of %d", s.Width, s.Theme, s.Index+1, s.Of)
}

// gateReport is the part of an answer that put uses. The texts are data: they
// can quote words of the page.
type gateReport struct {
	faults   []gateFault // the first maxGateFaults
	lines    []string    // the first maxGateFaults
	found    int         // the count of all lines
	pictures []*gateScreen
}

func (r *gateReport) refused() bool { return r.found > 0 }

// check measures one page. Each error is a *gateError.
func (g *Gate) check(ctx context.Context, page []byte) (*gateReport, error) {
	start := time.Now()
	report, err := g.ask(ctx, page)
	var failed *gateError
	if !errors.As(err, &failed) || !failed.again || time.Since(start) > retryWithin {
		return report, err
	}
	if end, ok := ctx.Deadline(); ok && time.Until(end) < failed.wait+retryRoom {
		return nil, err
	}
	select {
	case <-ctx.Done():
		return nil, err
	case <-time.After(failed.wait):
	}
	return g.ask(ctx, page)
}

// ask makes one call. It sends the page and nothing of the caller.
func (g *Gate) ask(ctx context.Context, page []byte) (*gateReport, error) {
	ctx, cancel := context.WithTimeout(ctx, gateTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.url, bytes.NewReader(page))
	if err != nil {
		return nil, &gateError{reason: "the gate has no correct address"}
	}
	req.Header.Set("Content-Type", "text/html; charset=utf-8")
	resp, err := g.http.Do(req)
	if err != nil {
		return nil, noAnswer(err, "the gate gave no answer")
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		report, err := readReport(http.MaxBytesReader(nil, resp.Body, maxGateAnswer))
		if err != nil {
			failed := noAnswer(err, "the answer of the gate is no report")
			failed.status, failed.again = resp.StatusCode, false
			return nil, failed
		}
		return report, nil
	case http.StatusServiceUnavailable:
		return nil, &gateError{status: resp.StatusCode, reason: "the gate is busy", again: true, wait: retryAfter(resp.Header)}
	case http.StatusInternalServerError:
		var body struct{ Error string }
		text, _ := io.ReadAll(io.LimitReader(resp.Body, maxGateError))
		_ = json.Unmarshal(text, &body) // With no text, the status says enough.
		return nil, &gateError{status: resp.StatusCode, reason: "the gate failed", detail: strings.TrimSuffix(gateText(body.Error), ".")}
	}
	return nil, &gateError{status: resp.StatusCode, reason: fmt.Sprintf("the gate answered with status %d", resp.StatusCode)}
}

// noAnswer names the reason of err. It does not quote err, which can hold a part
// of the answer.
func noAnswer(err error, other string) *gateError {
	var large *http.MaxBytesError
	switch {
	case errors.As(err, &large):
		return &gateError{reason: "the answer of the gate is too large"}
	case errors.Is(err, context.DeadlineExceeded):
		return &gateError{reason: "the gate gave no answer in time"}
	case errors.Is(err, context.Canceled):
		return &gateError{reason: "the caller ended the call"}
	case errors.Is(err, syscall.ECONNREFUSED):
		return &gateError{reason: "the gate refused the connection", again: true, wait: maxRetryAfter}
	}
	return &gateError{reason: other}
}

func retryAfter(header http.Header) time.Duration {
	seconds, err := strconv.Atoi(header.Get("Retry-After"))
	if err != nil || seconds < 0 || seconds > int(maxRetryAfter/time.Second) {
		return maxRetryAfter
	}
	return time.Duration(seconds) * time.Second
}

// gateText puts a text of the gate on one line of maxGateText characters.
func gateText(s string) string {
	return strings.Join(strings.Fields(clipTo(s, maxGateText-1)), " ")
}

// readReport reads an answer one item at a time and keeps only what a result
// can show, so a large answer does not need its size in memory. It ignores a
// field that it does not know.
func readReport(body io.Reader) (*gateReport, error) {
	r := &gateReport{pictures: make([]*gateScreen, len(resultPictures))}
	dec := json.NewDecoder(body)
	faults := 0
	lists := map[string]func() error{
		"faults": func() error {
			var f gateFault
			if err := dec.Decode(&f); err != nil {
				return err
			}
			if faults++; faults <= maxGateFaults {
				for _, text := range []*string{&f.Check, &f.State.Theme, &f.Element, &f.Value, &f.Limit} {
					*text = gateText(*text)
				}
				r.faults = append(r.faults, f)
			}
			return nil
		},
		"lines": func() error {
			var line string
			if err := dec.Decode(&line); err != nil {
				return err
			}
			if r.found++; r.found <= maxGateFaults {
				r.lines = append(r.lines, gateText(line))
			}
			return nil
		},
		"screens": func() error {
			var s gateScreen
			if err := dec.Decode(&s); err != nil {
				return err
			}
			r.keep(s)
			return nil
		},
	}
	if err := expect(dec, '{'); err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return nil, err
		}
		name, _ := key.(string)
		item := lists[name]
		if item == nil {
			var unknown json.RawMessage
			if err := dec.Decode(&unknown); err != nil {
				return nil, err
			}
			continue
		}
		seen[name] = true
		if err := expect(dec, '['); err != nil {
			return nil, err
		}
		for dec.More() {
			if err := item(); err != nil {
				return nil, err
			}
		}
		if err := expect(dec, ']'); err != nil {
			return nil, err
		}
	}
	if err := expect(dec, '}'); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("there is more after the report")
	}
	if len(seen) != len(lists) {
		return nil, errors.New("the report has not each list")
	}
	if (faults > 0) != (r.found > 0) {
		return nil, errors.New("the faults and the lines do not agree")
	}
	return r, nil
}

func expect(dec *json.Decoder, want json.Delim) error {
	token, err := dec.Token()
	if err == nil && token != want {
		err = fmt.Errorf("the report has no %s here", want)
	}
	return err
}

// keep takes a picture of resultPictures.
func (r *gateReport) keep(s gateScreen) {
	for i, want := range resultPictures {
		if s.Width != want.Width || s.Theme != want.Theme || s.Index != want.Index {
			continue
		}
		if s.size = len(s.PNG); s.size > maxPicture {
			s.PNG = nil
		}
		r.pictures[i] = &s
	}
}

// result is the answer of put for a page that the gate measured. A refused page
// is a normal result, because a client can drop the pictures of an error.
func (r *gateReport) result(out PutResult) map[string]any {
	var pictures []map[string]any
	var left []string
	sum := 0
	for _, s := range r.pictures {
		if s == nil {
			continue
		}
		drop := func(why string) {
			left = append(left, fmt.Sprintf("The picture %s is left out: %s.", s.label(), why))
		}
		switch {
		case s.size > maxPicture:
			drop(fmt.Sprintf("it has %d KiB, and one picture can have %d KiB", kib(s.size), kib(maxPicture)))
		case sum+s.size > maxPictures:
			drop(fmt.Sprintf("it has %d KiB, and the pictures of one result can have %d KiB", kib(s.size), kib(maxPictures)))
		case !bytes.HasPrefix(s.PNG, pngMagic):
			drop("it is not a PNG image")
		default:
			sum += s.size
			pictures = append(pictures,
				map[string]any{"type": "text", "text": s.label()},
				map[string]any{"type": "image", "mimeType": "image/png", "data": s.PNG})
		}
	}

	var text []string
	var structured any
	if r.refused() {
		text = append([]string{"NOT STORED. Repair each fault below and call put again."}, r.lines...)
		if more := r.found - len(r.lines); more > 0 {
			text = append(text, fmt.Sprintf("%d more faults are not shown.", more))
		}
		structured = map[string]any{"stored": false, "path": out.Path, "faults": r.faults, "faultCount": r.found}
	} else {
		text = []string{"Stored: " + out.URL}
		if len(pictures) > 0 {
			text = append(text, "Look at each picture before you post the link.")
		}
		structured = struct {
			Stored bool `json:"stored"`
			PutResult
		}{true, out}
	}
	if len(pictures) == 0 {
		text = append(text, "This result has no picture of the page.")
	}
	first := map[string]any{"type": "text", "text": strings.Join(append(text, left...), "\n")}
	return map[string]any{
		"content":           append([]map[string]any{first}, pictures...),
		"structuredContent": structured,
		"isError":           false,
	}
}

// kib rounds up, so a size over a limit never reads as the limit.
func kib(size int) int { return (size + 1023) / 1024 }
