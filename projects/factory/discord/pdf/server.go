package pdf

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"time"

	"github.com/jomcgi/homelab/projects/factory/discord/fetch"
)

// maxInFlight bounds the PDFs in memory, and so the child processes. The memory
// limit of the pod has room for them (projects/bosun/chart/values.yaml).
const maxInFlight = 2

// NewHandler serves POST /extract, whose body is a PDF, and GET /healthz. extract
// reads a PDF (Runner.Extract). The log gets counts and fixed words: no text, no
// title and no name of a file.
// invariant: HOME-2799-7
func NewHandler(extract func(ctx context.Context, data []byte) (Document, error), log *slog.Logger) http.Handler {
	slots := make(chan struct{}, maxInFlight)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })
	mux.HandleFunc("POST /extract", func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		status, size, doc, reason := http.StatusOK, 0, Document{}, "ok"
		defer func() {
			log.InfoContext(r.Context(), "extract", "status", status, "bytes", size, "pages", doc.Pages, "pages_read", doc.PagesRead,
				"invisible_stripped", doc.InvisibleStripped, "duration_ms", time.Since(start).Milliseconds(), "reason", reason)
		}()
		refuse := func(code int, why string) {
			status, reason = code, why
			answer(w, code, map[string]string{"error": why})
		}
		if mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mediaType != fetch.PDFMediaType {
			refuse(http.StatusUnsupportedMediaType, reasonBadRequest)
			return
		}
		if r.ContentLength > MaxPDFBytes {
			refuse(http.StatusRequestEntityTooLarge, ReasonTooLarge)
			return
		}
		// Before the body, so that no more than maxInFlight PDFs are in memory. A
		// request that ends frees its slot, because its child ends with it.
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			w.Header().Set("Retry-After", "5")
			refuse(http.StatusTooManyRequests, ReasonBusy)
			return
		}
		data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxPDFBytes))
		size = len(data)
		var long *http.MaxBytesError
		switch {
		case errors.As(err, &long):
			refuse(http.StatusRequestEntityTooLarge, ReasonTooLarge)
			return
		case err != nil:
			refuse(http.StatusBadRequest, reasonBadRequest)
			return
		case !fetch.IsPDF(data):
			refuse(http.StatusUnprocessableEntity, ReasonNotPDF)
			return
		}
		got, err := extract(r.Context(), data)
		if err != nil {
			why := ReasonUnreadable
			var failed *Error
			if errors.As(err, &failed) {
				why = failed.Reason
			}
			refuse(http.StatusUnprocessableEntity, why)
			return
		}
		doc = got
		answer(w, http.StatusOK, doc)
	})
	return mux
}

func answer(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = encode(w, body)
}
