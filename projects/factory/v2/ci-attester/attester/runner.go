package attester

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"strings"
	"time"
)

// Frame is one line of a stream: of the ate-ci-runner session server
// (pkg/execapi of that repository), and of the attester to its caller.
type Frame struct {
	Type    string `json:"type"`
	Data    []byte `json:"b64,omitempty"`
	Message string `json:"message,omitempty"`
	Code    *int   `json:"code,omitempty"`
	Error   string `json:"error,omitempty"`
	// Attestation is set only on the last frame of a passed run.
	Attestation *Attestation `json:"attestation,omitempty"`
}

// Frame types.
const (
	frameStatus = "status"
	frameOut    = "out"
	frameErr    = "err"
	framePing   = "ping"
	frameExit   = "exit"
	frameResult = "result"
)

// Runner runs the command of a candidate in a new bazel-rbe sandbox.
type Runner struct {
	URL    string
	Client *http.Client
	// Retry is the wait between two tries while the server has no free worker.
	Retry time.Duration
}

type execMeta struct {
	Command    []string          `json:"command"`
	Env        map[string]string `json:"env"`
	BaseSHA    string            `json:"base_sha"`
	HeadSHA    string            `json:"head_sha"`
	ForceFresh bool              `json:"force_fresh"`
}

var errNoWorker = errors.New("the session server has no free worker")

// Run returns the exit code of the command of c. An error means that there is no
// trustworthy exit code. Only the verified commits and the command go to the
// sandbox: no token does.
func (r *Runner) Run(ctx context.Context, c *Candidate, progress func(Frame)) (int, error) {
	random := make([]byte, 8)
	if _, err := rand.Read(random); err != nil {
		return 0, err
	}
	// Each run has a session of its own. No earlier command touched its files.
	session := strings.TrimRight(r.URL, "/") + "/v1/sessions/attest-" + hex.EncodeToString(random)
	defer func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if req, err := http.NewRequestWithContext(ctx, http.MethodDelete, session, nil); err == nil {
			if resp, err := r.Client.Do(req); err == nil {
				resp.Body.Close()
			}
		}
	}()
	for {
		code, err := r.exec(ctx, session, c, progress)
		if !errors.Is(err, errNoWorker) {
			return code, err
		}
		progress(Frame{Type: frameStatus, Message: err.Error()})
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(r.Retry):
		}
	}
}

func (r *Runner) exec(ctx context.Context, session string, c *Candidate, progress func(Frame)) (int, error) {
	bundle, err := os.ReadFile(c.Bundle)
	if err != nil {
		return 0, err
	}
	meta, err := json.Marshal(execMeta{
		Command: c.Command, Env: c.Env, BaseSHA: c.MergeBase, HeadSHA: c.HeadSHA, ForceFresh: true,
	})
	if err != nil {
		return 0, err
	}
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	if err := form.WriteField("meta", string(meta)); err != nil {
		return 0, err
	}
	part, err := form.CreateFormFile("bundle", "bundle")
	if err != nil {
		return 0, err
	}
	if _, err := part.Write(bundle); err != nil {
		return 0, err
	}
	if err := form.Close(); err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, session+"/exec", &body)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", form.FormDataContentType())
	resp, err := r.Client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusTooManyRequests, http.StatusServiceUnavailable:
		return 0, errNoWorker
	default:
		detail, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<10))
		return 0, fmt.Errorf("session server: HTTP %d: %s", resp.StatusCode, bytes.TrimSpace(detail))
	}

	frames := json.NewDecoder(resp.Body)
	for {
		var frame Frame
		if err := frames.Decode(&frame); err != nil {
			return 0, fmt.Errorf("the stream of the session server ended before the command did: %w", err)
		}
		switch frame.Type {
		case frameExit:
			if frame.Error != "" || frame.Code == nil {
				return 0, fmt.Errorf("the sandbox failed: %s", frame.Error)
			}
			return *frame.Code, nil
		case frameStatus, frameOut, frameErr:
			progress(Frame{Type: frame.Type, Data: frame.Data, Message: frame.Message})
		}
	}
}
