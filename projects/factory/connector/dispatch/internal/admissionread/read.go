// Package admissionread bounds individual requests within an admission poll.
package admissionread

import (
	"context"
	"time"
)

func Do(poll context.Context, timeout time.Duration, read func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(poll, timeout)
	defer cancel()
	return read(ctx)
}
