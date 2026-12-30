package pdf

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"runtime"
	"time"

	"github.com/jomcgi/homelab/projects/factory/discord/fetch"
)

// ChildFlag is the one argument of the child process.
const ChildFlag = "--extract-stdin"

const (
	// childTimeout bounds a child process.
	childTimeout = 15 * time.Second
	// childMemLimit is the GOMEMLIMIT of a child: the garbage collector keeps an
	// honest PDF under it. childAddressSpace is the hard limit, which the kernel
	// enforces: what a child may map after its start. It is higher, because it counts
	// what the Go runtime reserves and not only what the child uses, and the runtime
	// reserves its heap in steps of 64 MiB.
	childMemLimit     = "128MiB"
	childAddressSpace = 256 << 20
	// maxChildOutput has room for the longest text with each byte escaped.
	maxChildOutput = 128 << 10
)

// childResult is what a child writes: a document or a reason.
type childResult struct {
	Document *Document `json:"document,omitempty"`
	Error    string    `json:"error,omitempty"`
}

// childReasons are the reasons that a child may give.
var childReasons = map[string]bool{ReasonNotPDF: true, ReasonEncrypted: true, ReasonUnreadable: true, ReasonNoText: true}

// RunChild is the whole child process. It limits its own memory, reads a PDF from
// in and writes a childResult to out. It returns the exit code.
// invariant: HOME-2799-7
func RunChild(in io.Reader, out io.Writer, extract func(data []byte) (Document, error)) int {
	// The parser prints parts of a PDF, and out can be the standard output.
	os.Stdout, os.Stderr = nil, nil
	if limitMemory(childAddressSpace) != nil {
		return 1
	}
	data, err := io.ReadAll(io.LimitReader(in, MaxPDFBytes+1))
	if err != nil || len(data) > MaxPDFBytes {
		return 1
	}
	var result childResult
	if doc, err := extract(data); err == nil {
		result.Document = &doc
	} else {
		result.Error = ReasonUnreadable
		var failed *Error
		if errors.As(err, &failed) {
			result.Error = failed.Reason
		}
	}
	if encode(out, result) != nil {
		return 1
	}
	return 0
}

// encode writes v as JSON without the HTML escapes, so 32 KiB of text stays under
// the limits of its readers.
func encode(w io.Writer, v any) error {
	e := json.NewEncoder(w)
	e.SetEscapeHTML(false)
	return e.Encode(v)
}

// Runner reads each PDF in a new process of its own program.
type Runner struct {
	exe     string
	timeout time.Duration
}

// NewRunner makes a Runner. The running program must call RunChild when its one
// argument is ChildFlag.
func NewRunner() (*Runner, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return &Runner{exe: exe, timeout: childTimeout}, nil
}

// limited is a buffer that refuses more than maxChildOutput bytes. It embeds no
// bytes.Buffer: that has a ReadFrom, which os/exec would use instead of Write, and
// the buffer would then take all that a child writes.
type limited struct{ buf bytes.Buffer }

func (l *limited) Write(p []byte) (int, error) {
	if l.buf.Len()+len(p) > maxChildOutput {
		return 0, errors.New("pdf: output of the child too long")
	}
	return l.buf.Write(p)
}

// Extract reads data in a child process. Each error is an *Error. A child that
// crashes, runs out of memory or gives no valid result is ReasonUnreadable.
// invariant: HOME-2799-7
func (r *Runner) Extract(ctx context.Context, data []byte) (Document, error) {
	ctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	var out limited
	err := r.run(ctx, data, &out)
	if ctx.Err() != nil {
		return Document{}, &Error{ReasonTimeout}
	}
	if err != nil {
		return Document{}, &Error{ReasonUnreadable}
	}
	return decodeResult(out.buf.Bytes())
}

// run gives data to a child process and its output to out.
func (r *Runner) run(ctx context.Context, data []byte, out *limited) error {
	cmd := exec.CommandContext(ctx, r.exe, ChildFlag)
	// The child gets nothing of this process but the PDF. Its error output can hold
	// text of the PDF, so it goes nowhere.
	cmd.Env = []string{"GOMEMLIMIT=" + childMemLimit}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(data), out, nil
	cmd.SysProcAttr = childAttr()
	cmd.WaitDelay = time.Second
	// Linux sends the death signal of childAttr when the thread that started the
	// child ends, so that thread stays with this goroutine.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	return cmd.Run()
}

// decodeResult reads the output of a child, which must be one childResult and
// nothing after it. Each error is an *Error.
// invariant: HOME-2799-7
func decodeResult(out []byte) (Document, error) {
	var result childResult
	d := json.NewDecoder(bytes.NewReader(out))
	d.DisallowUnknownFields()
	switch {
	case d.Decode(&result) != nil, d.Decode(new(json.RawMessage)) != io.EOF:
	case childReasons[result.Error]:
		return Document{}, &Error{result.Error}
	case result.Error == "" && result.Document.valid():
		// The child sanitized its text. A second pass changes nothing, unless the
		// child did something else.
		doc := *result.Document
		text := fetch.SanitizeText(doc.Text, fetch.DefaultMaxText)
		if text.Text == doc.Text && fetch.CleanLine(doc.Title, fetch.MaxTitle) == doc.Title {
			return doc, nil
		}
	}
	return Document{}, &Error{ReasonUnreadable}
}
