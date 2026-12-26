package artifacts

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
	"github.com/jomcgi/homelab/projects/factory/discord/turnplace"
)

// gated is an artifact service with a made-up gate. No call leaves the process,
// so a test can run in a synctest bubble, where a wait takes no real time.
type gated struct {
	t       *testing.T
	handler *Handler
	fake    *fakeS3
	log     bytes.Buffer
	asked   int // the calls to the gate
}

// inMemory answers each request with h. As a real transport does, it gives the
// error of a context that ended.
func inMemory(h http.HandlerFunc) roundTrip {
	return func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		h(w, r)
		if err := r.Context().Err(); err != nil {
			return nil, err
		}
		return w.Result(), nil
	}
}

func newGated(t *testing.T, transport roundTrip) *gated {
	t.Helper()
	g := &gated{t: t, fake: &fakeS3{objects: map[string]stored{}}}
	s3, err := NewS3("http://s3.test", "garage", "bosun-artifacts", "GKtest", "secret")
	if err != nil {
		t.Fatal(err)
	}
	s3.http.Transport = inMemory(g.fake.ServeHTTP)
	gate, err := NewGate("block", "http://gate.test")
	if err != nil {
		t.Fatal(err)
	}
	gate.http.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		g.asked++
		return transport(r)
	})
	g.handler = &Handler{
		Store: &Store{S3: s3, BaseURL: artifactHost, Servers: map[string]bool{guild: true}, Lint: LintBlock, Gate: gate, Limits: roomy},
		Log:   slog.New(slog.NewTextHandler(&g.log, nil)),
	}
	return g
}

type item struct{ Type, Text, MimeType, Data string }

type answer struct {
	Content           []item
	IsError           bool
	StructuredContent map[string]any
}

// text is the first item, and lines are its lines.
func (a answer) text() string    { return a.Content[0].Text }
func (a answer) lines() []string { return strings.Split(a.text(), "\n") }

func (g *gated) put(args map[string]any) answer {
	g.t.Helper()
	params, _ := json.Marshal(map[string]any{"name": "put", "arguments": args})
	result, err := json.Marshal(g.handler.call(context.Background(), actorjwt.Identity{Subject: "actor"}, turnplace.Place{Server: guild, Channel: channel}, params))
	if err != nil {
		g.t.Fatal(err)
	}
	var a answer
	if err := json.Unmarshal(result, &a); err != nil || len(a.Content) == 0 {
		g.t.Fatalf("result %.300s: %v", result, err)
	}
	return a
}

func (g *gated) putPage(page string) answer {
	g.t.Helper()
	return g.put(map[string]any{"path": "a.html", "content": page})
}

func (g *gated) stored() string {
	return string(g.fake.objects[guild+"/"+channel+"/a.html"].body)
}

var goodPage = kitPageWith(`<p class="lede">Secretword</p>`)

const pageURL = artifactHost + "/" + guild + "/" + channel + "/a.html"

// A picture has its state in its bytes, so a test sees which one came.
func pngOf(width int, theme string, index int) []byte {
	return fmt.Appendf(slices.Clone(pngMagic), "%d %s %d", width, theme, index)
}

// allScreens are three pictures of each state, the last state first.
func allScreens() []map[string]any {
	var out []map[string]any
	for _, width := range []int{1360, 390} {
		for _, theme := range []string{"dark", "light"} {
			for index := range 3 {
				out = append(out, map[string]any{"width": width, "theme": theme, "index": index, "of": 5, "png": pngOf(width, theme, index)})
			}
		}
	}
	return out
}

func gateFaults(n int) (faults []map[string]any, lines []string) {
	faults, lines = []map[string]any{}, []string{}
	for i := range n {
		faults = append(faults, map[string]any{
			"check": "type-floor", "state": map[string]any{"width": 390, "theme": "dark"},
			"element": "p.note", "value": fmt.Sprintf("%d px", i), "limit": "14 px", "count": 1,
		})
		lines = append(lines, fmt.Sprintf("390 dark type-floor: p.note: %d px (limit: 14 px)", i))
	}
	return faults, lines
}

// report is an answer of the gate. It has a field that no client knows yet.
func report(faults int, screens ...map[string]any) string {
	f, l := gateFaults(faults)
	if screens == nil {
		screens = []map[string]any{}
	}
	b, _ := json.Marshal(map[string]any{"faults": f, "lines": l, "screens": screens, "unsent": 2})
	return string(b)
}

func answers(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

// wantPictures compares the items after the first one with the pictures of
// labels, each with its label before it.
func wantPictures(t *testing.T, a answer, want ...[2]string) {
	t.Helper()
	if len(a.Content) != 1+2*len(want) {
		t.Fatalf("%d items, want %d pictures: %q", len(a.Content), len(want), a.text())
	}
	for i, w := range want {
		label, picture := a.Content[1+2*i], a.Content[2+2*i]
		if label.Type != "text" || label.Text != w[0] {
			t.Errorf("label %d is %+v, want %q", i, label, w[0])
		}
		data, err := base64.StdEncoding.DecodeString(picture.Data)
		if picture.Type != "image" || picture.MimeType != "image/png" || err != nil || !strings.HasPrefix(string(data), string(pngMagic)+w[1]) {
			t.Errorf("picture %d is %s %s %.40q, want %q", i, picture.Type, picture.MimeType, data, w[1])
		}
	}
}

var fourPictures = [][2]string{
	{"390 px, light, screen 1 of 5", "390 light 0"},
	{"390 px, light, screen 2 of 5", "390 light 1"},
	{"390 px, light, screen 3 of 5", "390 light 2"},
	{"1360 px, light, screen 1 of 5", "1360 light 0"},
}

func TestWithTheGateOffAPutIsAsBefore(t *testing.T) {
	for _, mode := range []string{"", "off"} {
		g := newGated(t, inMemory(answers(200, report(1))))
		gate, err := NewGate(mode, "http://gate.test")
		if err != nil {
			t.Fatal(err)
		}
		g.handler.Store.Gate = gate
		a := g.putPage(goodPage)
		want := fmt.Sprintf(`{"url":%q,"path":"a.html","bytes":%d,"contentType":"text/html; charset=utf-8"}`, pageURL, len(goodPage))
		if gate != nil || g.asked != 0 || a.IsError || len(a.Content) != 1 || a.text() != want || g.stored() != goodPage {
			t.Errorf("mode %q: %d calls, %+v", mode, g.asked, a)
		}
		if _, ok := a.StructuredContent["stored"]; ok {
			t.Errorf("mode %q: %v", mode, a.StructuredContent)
		}
	}
}

func TestAPageWithNoFaultIsStoredWithItsPictures(t *testing.T) {
	g := newGated(t, inMemory(answers(200, report(0, allScreens()...))))
	a := g.putPage(goodPage)
	if a.IsError || g.asked != 1 || g.stored() != goodPage {
		t.Fatalf("%d calls, %+v", g.asked, a)
	}
	if lines := a.lines(); len(lines) != 2 || lines[0] != "Stored: "+pageURL {
		t.Errorf("text %q", a.text())
	}
	wantPictures(t, a, fourPictures...)
	s := a.StructuredContent
	if s["stored"] != true || s["url"] != pageURL || s["path"] != "a.html" || s["bytes"] != float64(len(goodPage)) || s["contentType"] == nil {
		t.Errorf("structuredContent %v", s)
	}

	// A short page has fewer windows, and the gate can leave out a picture.
	some := allScreens()
	g = newGated(t, inMemory(answers(200, report(0, some[3], some[11]))))
	a = g.putPage(goodPage)
	if a.IsError || g.stored() != goodPage {
		t.Fatalf("%+v", a)
	}
	wantPictures(t, a, fourPictures[2], fourPictures[3])

	g = newGated(t, inMemory(answers(200, report(0))))
	a = g.putPage(goodPage)
	if a.IsError || g.stored() != goodPage || !strings.HasSuffix(a.text(), "This result has no picture of the page.") {
		t.Fatalf("%+v", a)
	}
	wantPictures(t, a)
}

func TestARefusedPageIsNotStoredAndTheOldOneStays(t *testing.T) {
	body := report(0)
	g := newGated(t, inMemory(func(w http.ResponseWriter, r *http.Request) { answers(200, body)(w, r) }))
	if a := g.putPage(goodPage); a.IsError || g.stored() != goodPage {
		t.Fatalf("%+v", a)
	}

	body = report(2, allScreens()...)
	a := g.putPage(kitPageWith(`<p>New</p>`))
	if a.IsError || g.asked != 2 {
		t.Fatalf("%d calls, %+v", g.asked, a)
	}
	_, lines := gateFaults(2)
	if got := a.lines(); !strings.HasPrefix(a.text(), "NOT STORED") || !slices.Equal(got[1:], lines) {
		t.Errorf("text %q", a.text())
	}
	wantPictures(t, a, fourPictures...)
	s := a.StructuredContent
	faults, _ := s["faults"].([]any)
	if s["stored"] != false || s["url"] != nil || s["faultCount"] != 2.0 || len(faults) != 2 {
		t.Fatalf("structuredContent %v", s)
	}
	first, _ := json.Marshal(faults[1])
	if want := `{"check":"type-floor","count":1,"element":"p.note","limit":"14 px","state":{"theme":"dark","width":390},"value":"1 px"}`; string(first) != want {
		t.Errorf("fault %s, want %s", first, want)
	}

	// A page that passed a limit of the gate has one fault and no picture.
	body = report(1)
	if a = g.putPage(kitPageWith(`<p>New</p>`)); a.IsError || !strings.HasPrefix(a.text(), "NOT STORED") || a.StructuredContent["stored"] != false {
		t.Errorf("%+v", a)
	}
	wantPictures(t, a)

	if g.stored() != goodPage {
		t.Errorf("the page from before did not stay: %q", g.stored())
	}
}

func TestOnlyACleanKitPageGoesToTheGate(t *testing.T) {
	png := base64.StdEncoding.EncodeToString(pngMagic)
	dirty := kitPageWith(`<p class="tile">x</p>`)
	for name, c := range map[string]struct {
		lint    LintMode
		args    map[string]any
		isError bool
	}{
		"a house-2 page":          {LintWarn, map[string]any{"path": "a.html", "content": housePage}, false},
		"a house-2 page, refused": {LintBlock, map[string]any{"path": "a.html", "content": housePage}, true},
		"a house-4 page, refused": {LintBlock, map[string]any{"path": "a.html", "content": `<link rel="stylesheet" href="/_lib/house-4.css"><script>go()</script>`}, true},
		"a PNG file":              {LintBlock, map[string]any{"path": "a.png", "content": png, "encoding": "base64"}, false},
		"a text of a kit page":    {LintBlock, map[string]any{"path": "a.txt", "content": goodPage}, false},
		"a lint fault, refused":   {LintBlock, map[string]any{"path": "a.html", "content": dirty}, true},
		"a lint fault, a warning": {LintWarn, map[string]any{"path": "a.html", "content": dirty}, false},
	} {
		g := newGated(t, inMemory(answers(200, report(1))))
		g.handler.Store.Lint = c.lint
		a := g.put(c.args)
		if g.asked != 0 || a.IsError != c.isError || (len(g.fake.objects) == 0) != c.isError || len(a.Content) != 1 || a.StructuredContent["stored"] != nil {
			t.Errorf("%s: %d calls, %+v", name, g.asked, a)
		}
	}
}

// step is one answer of a gate, after some time.
type step struct {
	after  time.Duration
	status int // 0 is a refused connection
	retry  string
	body   string
}

func TestASecondTry(t *testing.T) {
	pass := step{time.Second, 200, "", report(0)}
	const s = time.Second
	for name, c := range map[string]struct {
		steps  []step
		stored bool
		took   time.Duration
	}{
		"busy, then a pass":               {[]step{{0, 503, "3", ""}, pass}, true, 4 * s},
		"busy for 10 s, then a pass":      {[]step{{10 * s, 503, "5", ""}, pass}, true, 16 * s},
		"busy for 12 s":                   {[]step{{12 * s, 503, "5", ""}}, false, 12 * s},
		"busy twice":                      {[]step{{0, 503, "5", ""}, {0, 503, "5", ""}}, false, 5 * s},
		"a long Retry-After":              {[]step{{0, 503, "600", ""}, pass}, true, 6 * s},
		"no Retry-After":                  {[]step{{0, 503, "", ""}, pass}, true, 6 * s},
		"refused, then a pass":            {[]step{{0, 0, "", ""}, pass}, true, 6 * s},
		"refused twice":                   {[]step{{0, 0, "", ""}, {0, 0, "", ""}}, false, 5 * s},
		"a slow gate":                     {[]step{{time.Hour, 200, "", report(0)}}, false, gateTimeout},
		"a slow gate at the second try":   {[]step{{10 * s, 503, "5", ""}, {time.Hour, 200, "", report(0)}}, false, putTimeout},
		"a 500 is not tried again":        {[]step{{0, 500, "5", "{}"}}, false, 0},
		"a bad answer is not tried again": {[]step{{0, 200, "5", "{}"}}, false, 0},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var g *gated
				g = newGated(t, func(r *http.Request) (*http.Response, error) {
					if g.asked > len(c.steps) {
						t.Fatalf("call %d", g.asked)
					}
					now := c.steps[g.asked-1]
					select {
					case <-time.After(now.after):
					case <-r.Context().Done():
						return nil, r.Context().Err()
					}
					if now.status == 0 {
						return nil, &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}
					}
					if page, _ := io.ReadAll(r.Body); string(page) != goodPage {
						t.Errorf("call %d has the page %q", g.asked, page)
					}
					return inMemory(func(w http.ResponseWriter, r *http.Request) {
						if now.retry != "" {
							w.Header().Set("Retry-After", now.retry)
						}
						answers(now.status, now.body)(w, r)
					})(r)
				})
				start := time.Now()
				a := g.putPage(goodPage)
				if took := time.Since(start); took != c.took {
					t.Errorf("the put took %v, want %v", took, c.took)
				}
				if g.asked != len(c.steps) || a.IsError == c.stored || (g.stored() == goodPage) != c.stored {
					t.Errorf("%d calls, stored %q, %+v", g.asked, g.stored(), a)
				}
			})
		})
	}
}

func TestNoSecondTryWithNoRoomForIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newGated(t, inMemory(answers(503, "")))
		ctx, cancel := context.WithTimeout(t.Context(), maxRetryAfter+retryRoom-time.Second)
		defer cancel()
		if _, err := g.handler.Store.Gate.check(ctx, []byte(goodPage)); err == nil || g.asked != 1 {
			t.Errorf("%d calls, %v", g.asked, err)
		}
	})
}

func TestACheckThatDidNotRunIsAnError(t *testing.T) {
	for name, c := range map[string]struct {
		transport roundTrip
		text, log string
	}{
		"a 500":                    {inMemory(answers(500, `{"error":"Secretword `+strings.Repeat("e", 5000)+`"}`)), "The gate says: Secretword e", "status=500"},
		"a 500 with no text":       {inMemory(answers(500, "oops")), "the gate failed", "status=500"},
		"a 413":                    {inMemory(answers(413, `{"error":"Secretword"}`)), "status 413", "status=413"},
		"a redirect":               {inMemory(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "http://other.test/", 307) }), "status 307", "status=307"},
		"a broken connection":      {func(*http.Request) (*http.Response, error) { return nil, fmt.Errorf("malformed Secretword") }, "no answer", "status=0"},
		"no JSON":                  {inMemory(answers(200, "Secretword")), "no report", "status=200"},
		"an empty body":            {inMemory(answers(200, "")), "no report", "status=200"},
		"a list":                   {inMemory(answers(200, "[]")), "no report", "status=200"},
		"half a report":            {inMemory(answers(200, `{"faults":[],"lines":[],"screens":[]`)), "no report", "status=200"},
		"text after the report":    {inMemory(answers(200, report(0)+"x")), "no report", "status=200"},
		"no faults list":           {inMemory(answers(200, `{"lines":[],"screens":[]}`)), "no report", "status=200"},
		"no lines list":            {inMemory(answers(200, `{"faults":[],"screens":[]}`)), "no report", "status=200"},
		"no screens list":          {inMemory(answers(200, `{"faults":[],"lines":[]}`)), "no report", "status=200"},
		"null for a list":          {inMemory(answers(200, `{"faults":null,"lines":[],"screens":[]}`)), "no report", "status=200"},
		"a line with no fault":     {inMemory(answers(200, `{"faults":[],"lines":["Secretword"],"screens":[]}`)), "no report", "status=200"},
		"a fault with no line":     {inMemory(answers(200, `{"faults":[{"check":"Secretword"}],"lines":[],"screens":[]}`)), "no report", "status=200"},
		"a picture with no base64": {inMemory(answers(200, `{"faults":[],"lines":[],"screens":[{"png":"Secretword!"}]}`)), "no report", "status=200"},
		"a body over the limit":    {inMemory(answers(200, `{"faults":[],"lines":[],"screens":[],"more":"`+strings.Repeat("x", maxGateAnswer)+`"}`)), "too large", "status=200"},
	} {
		g := newGated(t, c.transport)
		a := g.putPage(goodPage)
		if !a.IsError || g.asked != 1 || len(a.Content) != 1 || len(g.fake.objects) != 0 {
			t.Errorf("%s: %d calls, %+v", name, g.asked, a)
		}
		text := a.text()
		if !strings.Contains(text, "not stored") || !strings.Contains(text, "did not run") || !strings.Contains(text, "Call put again.") ||
			!strings.Contains(text, c.text) || len(text) > 600 {
			t.Errorf("%s: text %q", name, text)
		}
		if log := g.log.String(); !strings.Contains(log, c.log) || !strings.Contains(log, "reason=") || strings.Contains(log, "Secretword") {
			t.Errorf("%s: log %q", name, log)
		}
	}
}

func TestTheFaultLinesOfAResultAreBounded(t *testing.T) {
	faults, lines := gateFaults(33)
	lines[0] = strings.Repeat("é", 5000)
	lines[1] = "two\nlines"
	faults[0]["element"] = strings.Repeat("é", 5000)
	body, _ := json.Marshal(map[string]any{"faults": faults, "lines": lines, "screens": []any{}})
	a := newGated(t, inMemory(answers(200, string(body)))).putPage(goodPage)
	got := a.lines()
	// The first sentence, 30 lines, the count and the line about the pictures.
	if len(got) != 33 || got[1] != strings.Repeat("é", 299)+"…" || got[2] != "two lines" || got[30] != lines[29] || got[31] != "3 more faults are not shown." {
		t.Errorf("%d lines: %q", len(got), got)
	}
	listed := a.StructuredContent["faults"].([]any)
	if len(listed) != 30 || a.StructuredContent["faultCount"] != 33.0 || len([]rune(listed[0].(map[string]any)["element"].(string))) != 300 {
		t.Errorf("structuredContent %v", a.StructuredContent)
	}

	a = newGated(t, inMemory(answers(200, report(30)))).putPage(goodPage)
	if strings.Contains(a.text(), "not shown") || len(a.lines()) != 32 {
		t.Errorf("30 faults: %q", a.text())
	}
}

func TestThePicturesOfAResultAreBounded(t *testing.T) {
	// sized gives a picture of exactly size bytes.
	sized := func(width, index, size int) map[string]any {
		png := pngOf(width, "light", index)
		png = append(png, make([]byte, size-len(png))...)
		return map[string]any{"width": width, "theme": "light", "index": index, "of": 5, "png": png}
	}
	put := func(screens ...map[string]any) answer {
		t.Helper()
		g := newGated(t, inMemory(answers(200, report(0, screens...))))
		a := g.putPage(goodPage)
		if a.IsError || g.stored() != goodPage {
			t.Fatalf("%+v", a.text())
		}
		return a
	}
	left := func(a answer) (out []string) {
		for _, line := range a.lines() {
			if strings.Contains(line, "left out") {
				out = append(out, line)
			}
		}
		return out
	}

	a := put(sized(390, 0, maxPicture), sized(390, 1, maxPicture+1), sized(390, 2, 100))
	wantPictures(t, a, fourPictures[0], fourPictures[2])
	if got := left(a); len(got) != 1 || got[0] != "The picture 390 px, light, screen 2 of 5 is left out: it has 321 KiB, and one picture can have 320 KiB." {
		t.Errorf("one large picture: %q", got)
	}

	// The third one passes the sum by one byte, and the last one has room.
	a = put(sized(390, 0, maxPicture), sized(390, 1, maxPicture), sized(390, 2, maxPictures-2*maxPicture+1), sized(1360, 0, maxPictures-2*maxPicture))
	wantPictures(t, a, fourPictures[0], fourPictures[1], fourPictures[3])
	if got := left(a); len(got) != 1 || got[0] != "The picture 390 px, light, screen 3 of 5 is left out: it has 161 KiB, and the pictures of one result can have 800 KiB." {
		t.Errorf("a large sum: %q", got)
	}

	other := sized(390, 0, 100)
	other["png"] = []byte("<svg/>")
	a = put(other)
	wantPictures(t, a)
	if got := left(a); len(got) != 1 || !strings.HasSuffix(got[0], "it is not a PNG image.") {
		t.Errorf("no PNG: %q", got)
	}
}

// The rest of the tests use no network. This one shows what is on the wire.
func TestTheGateGetsThePageAndNothingOfTheCaller(t *testing.T) {
	var got *http.Request
	var page []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		page, _ = io.ReadAll(r.Body)
		answers(200, report(0, allScreens()...))(w, r)
	}))
	defer server.Close()
	gate, err := NewGate("block", server.URL+"/")
	if err != nil {
		t.Fatal(err)
	}
	g := newGated(t, nil)
	g.handler.Store.Gate = gate
	g.handler.Verifier = fakeVerifier{}
	mcp := httptest.NewServer(g.handler)
	defer mcp.Close()

	res := call(t, mcp.URL, "put", map[string]any{"path": "a.html", "content": goodPage})
	if res["isError"] != false || len(res["content"].([]any)) != 9 || g.stored() != goodPage {
		t.Fatalf("%.500v", res)
	}
	if got.Method != http.MethodPost || got.URL.String() != "/check?screens=3" || got.Header.Get("Content-Type") != "text/html; charset=utf-8" || string(page) != goodPage {
		t.Errorf("%s %s %v", got.Method, got.URL, got.Header)
	}
	for name := range got.Header {
		if !slices.Contains([]string{"Accept-Encoding", "Content-Length", "Content-Type", "User-Agent"}, name) {
			t.Errorf("header %s", name)
		}
	}

	// The error of a real socket is the one that allows a second try.
	server.Close()
	_, err = gate.ask(t.Context(), []byte(goodPage))
	if failed, ok := err.(*gateError); !ok || !failed.again {
		t.Errorf("a closed gate: %v", err)
	}
}

func TestNewGate(t *testing.T) {
	for _, c := range []struct{ mode, address, fault string }{
		{"", "", ""},
		{"off", "", ""},
		{"block", "http://gate:8080", ""},
		{"block", "https://gate.test/", ""},
		{"block", "", "GATE_URL"},
		{"block", "gate:8080", "GATE_URL"},
		{"block", "/check", "GATE_URL"},
		{"Block", "http://gate:8080", "GATE_MODE"},
		{"warn", "http://gate:8080", "GATE_MODE"},
	} {
		gate, err := NewGate(c.mode, c.address)
		if (err != nil) != (c.fault != "") || (err != nil && !strings.Contains(err.Error(), c.fault)) || (gate != nil) != (c.mode == "block" && c.fault == "") {
			t.Errorf("%q %q: %v, %v", c.mode, c.address, gate, err)
		}
	}
}
