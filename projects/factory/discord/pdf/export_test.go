package pdf

import (
	"context"
	"time"
)

// MaxChildOutput bounds what the server keeps of the output of a child.
const MaxChildOutput = maxChildOutput

// SetTimeout replaces the deadline of a child, so that a test of a PDF without an
// end is short.
func (r *Runner) SetTimeout(d time.Duration) { r.timeout = d }

// Retained runs a child for data. It returns the bytes of its output that the server
// kept, and the size of the buffer that holds them.
func (r *Runner) Retained(ctx context.Context, data []byte) (kept, size int, err error) {
	var out limited
	err = r.run(ctx, data, &out)
	return out.buf.Len(), out.buf.Cap(), err
}
