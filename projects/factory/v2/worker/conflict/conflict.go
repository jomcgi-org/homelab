// Package conflict wraps HTTP 409 Conflict responses from itsaplan and
// factory-artifacts as non-retryable Temporal application errors, and marks
// the responses that the same request always gets.
package conflict

import (
	"errors"
	"fmt"
	"net/http"

	"go.temporal.io/sdk/temporal"
)

// ErrorTypeConflict is the Temporal ApplicationError type assigned to HTTP 409 Conflict responses.
const ErrorTypeConflict = "HTTPConflict"

// ErrRefused marks a response that the same request always gets: the service
// read the request and does not take it. ErrNotFound is the one for HTTP 404.
// Any other failure can be an outage.
var (
	ErrRefused   = errors.New("refused")
	ErrNotFound  = fmt.Errorf("%w: not found", ErrRefused)
	ErrForbidden = errors.New("forbidden")
	// ErrMethodNotAllowed is for HTTP 405. It is not ErrRefused: GitHub gives it
	// for a merge that can work later.
	ErrMethodNotAllowed = errors.New("method not allowed")
)

// NewConflictError wraps an HTTP 409 Conflict error as a non-retryable Temporal ApplicationError.
func NewConflictError(err error) error {
	return temporal.NewNonRetryableApplicationError("Conflict", ErrorTypeConflict, err)
}

// WrapHTTPStatus converts an HTTP response status code into a Temporal-friendly error.
// HTTP 409 Conflict is returned as a non-retryable HTTPConflict ApplicationError so
// Temporal never retries mismatched write-once bundles or stale keyed upserts.
// 2xx responses return nil; other >= 400 responses return a retryable error,
// which wraps ErrNotFound for HTTP 404 and ErrRefused for a bad request.
func WrapHTTPStatus(statusCode int, service, detail string) error {
	if statusCode >= 200 && statusCode < 300 {
		return nil
	}
	base := fmt.Errorf("%s returned HTTP %d: %s", service, statusCode, detail)
	switch statusCode {
	case http.StatusConflict:
		return NewConflictError(base)
	case http.StatusNotFound:
		return fmt.Errorf("%w (%w)", base, ErrNotFound)
	case http.StatusForbidden:
		return fmt.Errorf("%w (%w)", base, ErrForbidden)
	case http.StatusMethodNotAllowed:
		return fmt.Errorf("%w (%w)", base, ErrMethodNotAllowed)
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
		return fmt.Errorf("%w (%w)", base, ErrRefused)
	}
	return base
}

// IsConflict reports whether err (or any wrapped error in its chain) is a
// non-retryable HTTPConflict Temporal ApplicationError.
func IsConflict(err error) bool {
	if err == nil {
		return false
	}
	var appErr *temporal.ApplicationError
	if !errors.As(err, &appErr) {
		return false
	}
	return appErr.Type() == ErrorTypeConflict && appErr.NonRetryable()
}
