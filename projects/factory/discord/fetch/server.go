package fetch

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	// maxRequest bounds the body of POST /fetch.
	maxRequest = 8 << 10
	// maxInFlight bounds the fetches that run at once.
	maxInFlight = 4
)

// Request is the body of POST /fetch. The server refuses each other field, so a new
// one breaks a caller that is newer than the server. A new option goes into a header,
// as acceptsPDF does.
type Request struct {
	URL string `json:"url"`
}

// NewHandler serves POST /fetch and GET /healthz. fetch reads a page
// (Fetcher.Fetch). The answer is the page as JSON, or the bytes of a PDF when the
// request accepts one. The log gets counts and fixed words: no URL and no text.
// invariant: HOME-2799-6
func NewHandler(fetch func(ctx context.Context, link string, allowPDF bool) (Page, error), log *slog.Logger) http.Handler {
	slots := make(chan struct{}, maxInFlight)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	mux.HandleFunc("POST /fetch", func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		page, err := Page{}, error(nil)
		defer func() {
			outcome, status := "ok", page.status
			if err != nil {
				outcome = reasonInternalFail
				var failed *Error
				if errors.As(err, &failed) {
					outcome, status = failed.Reason, failed.Status
				}
			}
			log.InfoContext(r.Context(), "fetch", "outcome", outcome, "status", status, "bytes", page.bytes,
				"duration_ms", time.Since(start).Milliseconds(), "hidden_stripped", page.HiddenStripped, "invisible_stripped", page.InvisibleStripped)
		}()
		request, err := decodeRequest(http.MaxBytesReader(w, r.Body, maxRequest))
		if err != nil {
			answer(w, http.StatusBadRequest, map[string]string{"error": reasonBadRequest})
			return
		}
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			err = &Error{Reason: ReasonBusy}
			w.Header().Set("Retry-After", "5")
			answer(w, http.StatusTooManyRequests, map[string]string{"error": ReasonBusy})
			return
		}
		if page, err = fetch(r.Context(), request.URL, acceptsPDF(r.Header)); err != nil {
			reason := reasonInternalFail
			var failed *Error
			if errors.As(err, &failed) {
				reason = failed.Reason
			}
			answer(w, http.StatusUnprocessableEntity, map[string]string{"error": reason})
			return
		}
		if page.PDF != nil {
			w.Header().Set("Content-Type", PDFMediaType)
			w.Header().Set("Content-Length", strconv.Itoa(len(page.PDF)))
			_, _ = w.Write(page.PDF)
			return
		}
		answer(w, http.StatusOK, page)
	})
	return mux
}

// acceptsPDF reports whether an Accept header names the media type of a PDF. A
// wildcard is not enough: a caller that does not know of PDFs can send one.
func acceptsPDF(h http.Header) bool {
	for _, line := range h.Values("Accept") {
		for part := range strings.SplitSeq(line, ",") {
			mediaType, params, err := mime.ParseMediaType(part)
			if err != nil || mediaType != PDFMediaType {
				continue
			}
			if q, err := strconv.ParseFloat(cmp.Or(params["q"], "1"), 64); err == nil && q > 0 {
				return true
			}
		}
	}
	return false
}

func decodeRequest(body io.Reader) (out Request, err error) {
	d := json.NewDecoder(body)
	d.DisallowUnknownFields()
	if d.Decode(&out) != nil || out.URL == "" {
		return Request{}, &Error{Reason: reasonBadRequest}
	}
	if d.Decode(new(json.RawMessage)) != io.EOF {
		return Request{}, &Error{Reason: reasonBadRequest}
	}
	return out, nil
}

func answer(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	e := json.NewEncoder(w)
	// Without the HTML escapes, 32 KiB of text stays far under the limit of the
	// bridge.
	e.SetEscapeHTML(false)
	_ = e.Encode(body)
}
