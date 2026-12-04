package kagent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// StreamEvent is one event of a task subscription: a task snapshot, a
// status update or an artifact update. Exactly one field is set.
type StreamEvent struct {
	Task           *Task                `json:"task,omitempty"`
	StatusUpdate   *StatusUpdateEvent   `json:"statusUpdate,omitempty"`
	ArtifactUpdate *ArtifactUpdateEvent `json:"artifactUpdate,omitempty"`
}

// StatusUpdateEvent is an A2A task status change.
type StatusUpdateEvent struct {
	TaskID string     `json:"taskId"`
	Status TaskStatus `json:"status"`
}

// ArtifactUpdateEvent adds an artifact, or with Append adds parts to the
// artifact with the same ID.
type ArtifactUpdateEvent struct {
	TaskID   string    `json:"taskId"`
	Artifact *Artifact `json:"artifact"`
	Append   bool      `json:"append,omitempty"`
}

// ErrStreamEnded means a subscription ended before its task settled.
var ErrStreamEnded = errors.New("kagent: task stream ended before the task settled")

// ErrStreamIdle means a subscription sent nothing for StreamIdle. The
// gateway sends no keep-alives, so a silently lost connection would
// otherwise hold the turn until TCP notices.
var ErrStreamIdle = errors.New("kagent: task stream idle")

// DefaultStreamIdle bounds the silence on a task stream. A tool call can
// send nothing for a while; the caller then polls, which still answers.
const DefaultStreamIdle = 90 * time.Second

// Subscribe follows a task with SubscribeToTask over Server-Sent Events. It
// calls onEvent for each event and returns the task when kagent sends it
// settled: the gateway ends each subscription with the persisted task. It
// sends nothing, so a failed subscription changes no task: the caller can
// still poll GetTask. ctx bounds the stream, and StreamIdle (else
// DefaultStreamIdle) bounds each silence on it.
func (c *A2A) Subscribe(ctx context.Context, agent AgentRef, taskID string, onEvent func(StreamEvent)) (*Task, error) {
	idle := c.StreamIdle
	if idle <= 0 {
		idle = DefaultStreamIdle
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	timer := time.AfterFunc(idle, func() { cancel(ErrStreamIdle) })
	defer timer.Stop()
	rpcSeq.Lock()
	rpcSeq.n++
	id := fmt.Sprintf("c%d", rpcSeq.n)
	rpcSeq.Unlock()
	body, err := json.Marshal(rpcRequest{JSONRPC: "2.0", ID: id, Method: "SubscribeToTask", Params: map[string]any{"id": taskID}})
	if err != nil {
		return nil, err
	}
	url := strings.TrimSuffix(c.BaseURL, "/") + "/agents/" + agent.Namespace + "/" + agent.Name
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("A2A-Version", "1.0")
	if c.Tokens != nil {
		tok, err := tokenForContext(ctx, c.Tokens)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	// The stream lasts the whole turn, so no client timeout applies.
	hc := &http.Client{}
	if c.HTTP != nil {
		hc.Transport = c.HTTP.Transport
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return nil, fmt.Errorf("kagent: HTTP %d: %.200s", resp.StatusCode, data)
	}
	if media, _, _ := strings.Cut(resp.Header.Get("Content-Type"), ";"); !strings.EqualFold(strings.TrimSpace(media), "text/event-stream") {
		// A refusal before the stream starts is one JSON-RPC response.
		data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if err != nil {
			return nil, err
		}
		var r rpcResponse
		if err := json.Unmarshal(data, &r); err == nil && r.Error != nil {
			return nil, rpcErr(r.Error)
		}
		return nil, fmt.Errorf("kagent: task stream answered %q", resp.Header.Get("Content-Type"))
	}
	task, err := readTaskStream(&idleReader{r: resp.Body, timer: timer, idle: idle}, onEvent)
	if err != nil && errors.Is(context.Cause(ctx), ErrStreamIdle) {
		return nil, ErrStreamIdle
	}
	return task, err
}

// idleReader restarts the idle timer on each read that returns bytes.
type idleReader struct {
	r     io.Reader
	timer *time.Timer
	idle  time.Duration
}

func (r *idleReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if n > 0 {
		r.timer.Reset(r.idle)
	}
	return n, err
}

// readTaskStream reads JSON-RPC responses from SSE data lines until a
// settled task arrives.
func readTaskStream(input io.Reader, onEvent func(StreamEvent)) (*Task, error) {
	r := bufio.NewReader(io.LimitReader(input, maxResponseBytes+1))
	var consumed int
	var data bytes.Buffer
	dispatch := func() (*Task, error) {
		defer data.Reset()
		var resp struct {
			Result *StreamEvent    `json:"result"`
			Error  json.RawMessage `json:"error"`
		}
		if err := json.Unmarshal(data.Bytes(), &resp); err != nil {
			return nil, fmt.Errorf("kagent: decode task stream event: %w", err)
		}
		if resp.Error != nil {
			var rpc *rpcError
			if err := json.Unmarshal(resp.Error, &rpc); err != nil || rpc == nil {
				return nil, errors.New("kagent: malformed stream error")
			}
			return nil, rpcErr(rpc)
		}
		if resp.Result == nil {
			return nil, nil
		}
		if onEvent != nil {
			onEvent(*resp.Result)
		}
		if t := resp.Result.Task; t != nil && Terminal(t.Status.State) {
			return t, nil
		}
		return nil, nil
	}
	for {
		line, err := r.ReadString('\n')
		consumed += len(line)
		if consumed > maxResponseBytes {
			return nil, fmt.Errorf("%w: task stream", ErrResponseTooLarge)
		}
		switch line = strings.TrimRight(line, "\r\n"); {
		case line == "" && err == nil && data.Len() > 0:
			// A blank line ends the event.
			if t, derr := dispatch(); t != nil || derr != nil {
				return t, derr
			}
		case strings.HasPrefix(line, "data:"):
			if data.Len() > 0 {
				data.WriteByte('\n')
			}
			data.WriteString(strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		}
		// Comments (keep-alives), event names and ids carry nothing.
		if errors.Is(err, io.EOF) {
			return nil, ErrStreamEnded
		}
		if err != nil {
			return nil, err
		}
	}
}

func rpcErr(e *rpcError) error {
	if e.Code == -32001 {
		return fmt.Errorf("%w: %s", ErrTaskNotFound, e.Message)
	}
	return &RPCError{Code: e.Code, Message: e.Message}
}

// TextOf follows the text of a task's artifacts as its stream events arrive.
// Text is the artifacts' text parts in order, as AnswerText joins them.
type TextOf struct {
	order []string
	text  map[string]string
}

// Add applies one event and reports whether the text changed. A settled
// task ends the stream; its answer is the caller's to read, so it changes
// nothing here.
func (t *TextOf) Add(e StreamEvent) bool {
	before := t.Text()
	switch {
	case e.Task != nil && !Terminal(e.Task.Status.State):
		t.order, t.text = nil, nil
		for _, a := range e.Task.Artifacts {
			if a != nil {
				t.put(a, false)
			}
		}
	case e.ArtifactUpdate != nil && e.ArtifactUpdate.Artifact != nil:
		t.put(e.ArtifactUpdate.Artifact, e.ArtifactUpdate.Append)
	}
	return t.Text() != before
}

func (t *TextOf) put(a *Artifact, appendParts bool) {
	if t.text == nil {
		t.text = map[string]string{}
	}
	var b strings.Builder
	for _, p := range a.Parts {
		b.WriteString(p.Text)
	}
	if _, ok := t.text[a.ArtifactID]; !ok {
		t.order = append(t.order, a.ArtifactID)
	}
	if appendParts {
		t.text[a.ArtifactID] += b.String()
	} else {
		t.text[a.ArtifactID] = b.String()
	}
}

// Text is the text so far.
func (t *TextOf) Text() string {
	var b strings.Builder
	for _, id := range t.order {
		b.WriteString(t.text[id])
	}
	return b.String()
}
