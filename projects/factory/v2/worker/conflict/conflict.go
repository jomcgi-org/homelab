// Package conflict wraps HTTP 409 Conflict responses from itsaplan and
// factory-artifacts as non-retryable Temporal application errors.
package conflict

import (
	"errors"
	"fmt"
	"net/http"

	"go.temporal.io/sdk/temporal"
)

// ErrorTypeConflict is the Temporal ApplicationError type assigned to HTTP 409 Conflict responses.
const ErrorTypeConflict = "HTTPConflict"

// NewConflictError wraps an HTTP 409 Conflict error as a non-retryable Temporal ApplicationError.
func NewConflictError(err error) error {
	return temporal.NewNonRetryableApplicationError("Conflict", ErrorTypeConflict, err)
}

// WrapHTTPStatus converts an HTTP response status code into a Temporal-friendly error.
// HTTP 409 Conflict is returned as a non-retryable HTTPConflict ApplicationError so
// Temporal never retries mismatched write-once bundles or stale keyed upserts.
// 2xx responses return nil; other >= 400 responses return a retryable error.
func WrapHTTPStatus(statusCode int, service, detail string) error {
	if statusCode >= 200 && statusCode < 300 {
		return nil
	}
	base := fmt.Errorf("%s returned HTTP %d: %s", service, statusCode, detail)
	if statusCode == http.StatusConflict {
		return NewConflictError(base)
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
