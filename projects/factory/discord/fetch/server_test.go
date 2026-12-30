package fetch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func post(h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
	return w
}

// invariant: HOME-2799-6
func TestTheServerTakesOneURLAndLogsNoText(t *testing.T) {
	var asked []string
	var log bytes.Buffer
	h := NewHandler(func(_ context.Context, url string, _ bool) (Page, error) {
		asked = append(asked, url)
		switch {
		case strings.Contains(url, "pdf"):
			return Page{}, &Error{ReasonUnsupported, 200}
		case strings.Contains(url, "broken"):
			return Page{}, errors.New("heron")
		}
		return Page{Title: "<heron>", Text: "a & heron", Truncated: true, HiddenStripped: 3, InvisibleStripped: 4, status: 200, bytes: 17}, nil
	}, slog.New(slog.NewTextHandler(&log, nil)))

	const link = "https://example.com/heron?token=secret"
	w := post(h, "POST", "/fetch", `{"url":"`+link+`"}`)
	const want = `{"title":"<heron>","text":"a & heron","truncated":true,"hidden_stripped":3,"invisible_stripped":4}` + "\n"
	if w.Code != 200 || w.Body.String() != want || len(asked) != 1 || asked[0] != link {
		t.Errorf("%d %s for %q", w.Code, w.Body, asked)
	}
	if out := log.String(); !strings.Contains(out, "outcome=ok status=200 bytes=17 duration_ms=") || !strings.Contains(out, "hidden_stripped=3 invisible_stripped=4") {
		t.Errorf("log %s", out)
	}
	for body, want := range map[string]string{`{"url":"https://example.com/heron.pdf"}`: ReasonUnsupported, `{"url":"https://example.com/broken"}`: reasonInternalFail} {
		if w := post(h, "POST", "/fetch", body); w.Code != 422 || w.Body.String() != `{"error":"`+want+`"}`+"\n" {
			t.Errorf("%s: %d %s", body, w.Code, w.Body)
		}
	}
	asked = nil
	for _, body := range []string{
		"", "{}", "null", "[]", `"x"`, `{"url":1}`, `{"url":""}`, `{"url":"https://example.com/heron","method":"PUT"}`, `{"url":"https://example.com/heron","allow_pdf":true}`, `{"url":"https://example.com/heron"}{}`,
		`{"url":"https://example.com/heron"} x`, `{"url":"https://example.com/` + strings.Repeat("a", maxRequest) + `"}`,
	} {
		if w := post(h, "POST", "/fetch", body); w.Code != 400 || len(asked) != 0 {
			t.Errorf("%.80s: %d %s", body, w.Code, w.Body)
		}
	}
	for _, c := range [][2]string{{"GET", "/fetch"}, {"POST", "/"}, {"POST", "/fetch/x"}, {"POST", "/healthz"}} {
		if w := post(h, c[0], c[1], `{"url":"`+link+`"}`); w.Code < 400 || len(asked) != 0 {
			t.Errorf("%s: %d", c, w.Code)
		}
	}
	if w := post(h, "GET", "/healthz", ""); w.Code != 204 {
		t.Errorf("healthz: %d", w.Code)
	}
	if out := log.String(); strings.Contains(out, "heron") || strings.Contains(out, "secret") || strings.Contains(out, "example") {
		t.Errorf("the log holds a URL or text: %s", out)
	}
}

// invariant: HOME-2799-7
func TestTheServerSendsAPDFWithoutReadingIt(t *testing.T) {
	const pdf = "%PDF-1.7\nheron"
	var log bytes.Buffer
	var allowed bool
	h := NewHandler(func(_ context.Context, _ string, allowPDF bool) (Page, error) {
		if allowed = allowPDF; !allowPDF {
			return Page{}, &Error{ReasonUnsupported, 200}
		}
		return Page{PDF: []byte(pdf), status: 200, bytes: len(pdf)}, nil
	}, slog.New(slog.NewTextHandler(&log, nil)))
	ask := func(accept ...string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/fetch", strings.NewReader(`{"url":"https://example.com/heron.pdf"}`))
		r.Header["Accept"] = accept
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	w := ask("application/pdf, application/json")
	if w.Code != 200 || w.Body.String() != pdf || w.Header().Get("Content-Type") != PDFMediaType || w.Header().Get("Content-Length") != "14" {
		t.Errorf("%d %q %v", w.Code, w.Body, w.Header())
	}
	for _, accept := range [][]string{{"application/pdf"}, {"application/json", "Application/PDF;q=0.5"}, {"text/html,application/pdf ; q=1"}} {
		if w := ask(accept...); w.Code != 200 || !allowed {
			t.Errorf("Accept %q: %d %s", accept, w.Code, w.Body)
		}
	}
	for _, accept := range [][]string{nil, {""}, {"*/*"}, {"application/*"}, {"application/json"}, {"application/pdf;q=0"}, {"application/pdf;q=x"}, {"application/pdfx"}, {"text/html;a=application/pdf"}} {
		if w := ask(accept...); w.Code != 422 || allowed || w.Body.String() != `{"error":"unsupported_type"}`+"\n" {
			t.Errorf("Accept %q: %d %s", accept, w.Code, w.Body)
		}
	}
	if out := log.String(); !strings.Contains(out, "outcome=ok status=200 bytes=14") || strings.Contains(out, "heron") {
		t.Errorf("log %s", out)
	}
}

func TestTheServerRunsFourFetchesAtOnce(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	h := NewHandler(func(context.Context, string, bool) (Page, error) {
		started <- struct{}{}
		<-release
		return Page{Text: "x"}, nil
	}, slog.New(slog.DiscardHandler))
	const body = `{"url":"https://example.com/"}`
	codes := make(chan int, maxInFlight)
	for range maxInFlight {
		go func() { codes <- post(h, "POST", "/fetch", body).Code }()
	}
	for range maxInFlight {
		<-started
	}
	w := post(h, "POST", "/fetch", body)
	var got map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != 429 || w.Header().Get("Retry-After") != "5" || got["error"] != ReasonBusy {
		t.Errorf("a fifth fetch: %d %s", w.Code, w.Body)
	}
	close(release)
	for range maxInFlight {
		if code := <-codes; code != 200 {
			t.Errorf("code %d", code)
		}
	}
	go func() { <-started }()
	if w := post(h, "POST", "/fetch", body); w.Code != 200 {
		t.Errorf("after them: %d", w.Code)
	}
}
