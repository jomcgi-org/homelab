package fetch

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"
)

const (
	// maxRequest bounds the body of POST /fetch.
	maxRequest = 8 << 10
	// maxInFlight bounds the fetches that run at once.
	maxInFlight = 4
)

// Request is the body of POST /fetch.
type Request struct {
	URL string `json:"url"`
}

// NewHandler serves POST /fetch and GET /healthz. fetch reads a page
// (Fetcher.Fetch). The log gets counts and fixed words: no URL and no text.
// invariant: HOME-2799-6
func NewHandler(fetch func(ctx context.Context, url string) (Page, error), log *slog.Logger) http.Handler {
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
		if page, err = fetch(r.Context(), request.URL); err != nil {
			reason := reasonInternalFail
			var failed *Error
			if errors.As(err, &failed) {
				reason = failed.Reason
			}
			answer(w, http.StatusUnprocessableEntity, map[string]string{"error": reason})
			return
		}
		answer(w, http.StatusOK, page)
	})
	return mux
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
