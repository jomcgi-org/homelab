package acp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

const (
	// maxFrameBytes bounds one message. T3 Code sends up to 80 MiB of images in a prompt, which is
	// 107 MiB of base64.
	maxFrameBytes = 128 << 20

	// updateRoom is the outbox length at which a stream waits for the client. Replies never wait, so
	// maxOutbox ends the connection of a client that sends calls and does not read.
	updateRoom = 256
	maxOutbox  = 4096

	// After EOF the calls get exitGrace to end. Then the last replies get flushLimit to leave.
	exitGrace  = 2 * time.Second
	flushLimit = time.Second
)

var (
	errFrameTooLong = errors.New("the message is too long")
	errClientGone   = errors.New("the client closed the connection")
)

// Serve reads newline-delimited JSON-RPC 2.0 messages until EOF, the end of ctx or a stdout that
// fails. It then ends each call and returns within exitGrace and flushLimit, even if neither the
// bridge nor the client answers any more.
func (s *Server) Serve(ctx context.Context) error {
	ctx, end := context.WithCancelCause(ctx)
	defer end(nil)
	s.end = end
	written := make(chan struct{})
	go func() {
		defer close(written)
		if err := s.outbox.writeTo(s.out); err != nil {
			end(fmt.Errorf("write stdout: %w", err))
		}
	}()

	err := s.readFrames(ctx, maxFrameBytes)
	s.clientCalls.close()
	if ctx.Err() == nil {
		s.stopPrompts(ctx, func(string) bool { return true })
	}
	ended := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(ended)
	}()
	grace, stopGrace := context.WithTimeout(ctx, exitGrace)
	defer stopGrace()
	waitFor(grace, ended)

	end(nil)
	flush, stopFlush := context.WithTimeout(context.WithoutCancel(ctx), flushLimit)
	defer stopFlush()
	waitFor(flush, ended)
	s.disconnectAllMCP()
	s.outbox.close()
	waitFor(flush, written)
	return err
}

func waitFor(limit context.Context, done <-chan struct{}) {
	select {
	case <-done:
	case <-limit.Done():
	}
}

func (s *Server) readFrames(ctx context.Context, limit int) error {
	type frame struct {
		line []byte
		err  error
	}
	frames := make(chan frame)
	go func() {
		reader := bufio.NewReaderSize(s.in, 64*1024)
		for {
			line, err := readFrame(reader, limit)
			select {
			case frames <- frame{line, err}:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case f := <-frames:
			if line := bytes.TrimSpace(f.line); len(line) > 0 {
				s.handleLine(ctx, line)
			}
			if errors.Is(f.err, io.EOF) {
				return nil
			}
			if f.err != nil {
				return fmt.Errorf("read stdin: %w", f.err)
			}
		}
	}
}

// readFrame reads up to and including the next newline.
func readFrame(r *bufio.Reader, limit int) ([]byte, error) {
	var frame []byte
	for {
		part, err := r.ReadSlice('\n')
		if len(frame)+len(part) > limit {
			return nil, errFrameTooLong
		}
		frame = append(frame, part...)
		if !errors.Is(err, bufio.ErrBufferFull) {
			return frame, err
		}
	}
}

// handleLine never waits for the bridge or for stdout, because the next frame can be a cancel.
func (s *Server) handleLine(ctx context.Context, raw []byte) {
	req := new(Request)
	if err := json.Unmarshal(raw, req); err != nil {
		if errors.As(err, new(*json.SyntaxError)) {
			s.writeError(nil, ErrCodeParseError, "parse error: "+err.Error())
		} else {
			s.writeError(req.ID, ErrCodeInvalidRequest, "invalid request: "+err.Error())
		}
		return
	}
	if req.JSONRPC != JSONRPCVersion {
		s.writeError(req.ID, ErrCodeInvalidRequest, "unsupported jsonrpc version")
		return
	}
	if req.IsNotification() {
		// ACP has one client notification. A call without an ID cannot get an answer, so it does not run.
		if req.Method == MethodSessionCancel {
			s.handleSessionCancel(ctx, req)
		}
		return
	}

	switch req.Method {
	case "":
		if !s.clientCalls.answer(req.ID, raw) {
			s.writeError(req.ID, ErrCodeInvalidRequest, "missing method")
		}
	case MethodInitialize:
		s.handleInitialize(req)
	case MethodAuthenticate:
		s.handleAuthenticate(req)
	case MethodSessionCancel:
		s.handleSessionCancel(ctx, req)
	case MethodSessionNew:
		s.wg.Go(func() { s.handleSessionNew(ctx, req) })
	case MethodSessionList:
		s.wg.Go(func() { s.handleSessionList(ctx, req) })
	case MethodSessionLoad, MethodSessionResume, MethodSessionPrompt,
		MethodSessionSetModel, MethodSessionSetMode, MethodSessionSetConfigOption:
		s.queueCall(ctx, req)
	default:
		s.writeError(req.ID, ErrCodeMethodNotFound, fmt.Sprintf("method not found: %s", req.Method))
	}
}

// clientCalls holds the requests from the server to the client that have no response yet.
type clientCalls struct {
	mu      sync.Mutex
	last    int
	waiting map[string]chan clientReply
	closed  bool
}

type clientReply struct {
	result json.RawMessage
	err    error
}

// callClient sends a request to the client and waits for the response, the end of ctx or the end of
// stdin. It sends nothing if ctx has ended. If ctx ends later, the client can still run the request.
func (s *Server) callClient(ctx context.Context, method string, params any) (json.RawMessage, error) {
	if ctx.Err() != nil {
		return nil, context.Cause(ctx)
	}
	id, reply := s.clientCalls.open()
	defer s.clientCalls.forget(id)
	select {
	case r := <-reply: // stdin is closed, so no response can come
		return nil, r.err
	default:
	}
	s.writeJSON(ClientRequest{JSONRPC: JSONRPCVersion, ID: id, Method: method, Params: params})
	select {
	case r := <-reply:
		return r.result, r.err
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
}

func (c *clientCalls) nextID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.nextIDLocked()
}

func (c *clientCalls) nextIDLocked() string {
	c.last++
	return fmt.Sprintf("acp-mcp-%d", c.last)
}

func (c *clientCalls) open() (string, <-chan clientReply) {
	c.mu.Lock()
	defer c.mu.Unlock()
	id, reply := c.nextIDLocked(), make(chan clientReply, 1)
	if c.closed {
		reply <- clientReply{err: errClientGone}
		return id, reply
	}
	if c.waiting == nil {
		c.waiting = make(map[string]chan clientReply)
	}
	c.waiting[id] = reply
	return id, reply
}

func (c *clientCalls) forget(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.waiting, id)
}

// answer takes a frame with an ID and no method. It never waits, and it reports false if the frame is
// not a response. A response that no call waits for is dropped: its call can have ended.
func (c *clientCalls) answer(rawID, frame json.RawMessage) bool {
	var resp struct {
		Result json.RawMessage `json:"result"`
		Error  json.RawMessage `json:"error"`
	}
	if json.Unmarshal(frame, &resp) != nil {
		return false
	}
	failed := len(resp.Error) > 0 && string(resp.Error) != "null"
	if !failed && len(resp.Result) == 0 {
		return false
	}
	reply := clientReply{result: resp.Result}
	if failed {
		rpcErr := new(RPCError)
		if err := json.Unmarshal(resp.Error, rpcErr); err != nil {
			rpcErr = &RPCError{Code: ErrCodeInternalError, Message: "the client sent an error that is not valid"}
		}
		reply = clientReply{err: rpcErr}
	}

	var id string
	if json.Unmarshal(rawID, &id) != nil {
		return true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if waiting, ok := c.waiting[id]; ok {
		delete(c.waiting, id) // so that a second response cannot fill the channel
		waiting <- reply
	}
	return true
}

// close fails the calls that wait and each later call.
func (c *clientCalls) close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	for id, waiting := range c.waiting {
		delete(c.waiting, id)
		waiting <- clientReply{err: errClientGone}
	}
}

// callQueue holds the calls of one session that wait for an earlier call. It exists while a
// goroutine works on it.
type callQueue struct{ waiting []*Request }

// queueCall runs a call after the earlier calls of its session. Other sessions do not wait for it.
func (s *Server) queueCall(ctx context.Context, req *Request) {
	var params struct {
		SessionID string `json:"sessionId"`
	}
	if err := json.Unmarshal(req.Params, &params); err != nil {
		s.writeError(req.ID, ErrCodeInvalidParams, fmt.Sprintf("invalid %s params: %v", req.Method, err))
		return
	}
	if strings.TrimSpace(params.SessionID) == "" {
		s.writeError(req.ID, ErrCodeInvalidParams, "sessionId is required")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	queue := s.calls[params.SessionID]
	if queue == nil {
		queue = &callQueue{}
		s.calls[params.SessionID] = queue
		s.wg.Go(func() { s.runCalls(ctx, params.SessionID, queue) })
	}
	queue.waiting = append(queue.waiting, req)
}

// runCalls works through the queue of one session. A prompt leaves the queue when its turn starts.
func (s *Server) runCalls(ctx context.Context, sessionID string, queue *callQueue) {
	for {
		s.mu.Lock()
		if len(queue.waiting) == 0 {
			delete(s.calls, sessionID)
			s.mu.Unlock()
			return
		}
		req := queue.waiting[0]
		queue.waiting = slices.Delete(queue.waiting, 0, 1)
		if req.Method == MethodSessionPrompt {
			// Under the same lock, so that a cancel finds the prompt in the queue or as the active turn.
			s.handleSessionPrompt(ctx, sessionID, req)
			s.mu.Unlock()
			continue
		}
		s.mu.Unlock()

		switch req.Method {
		case MethodSessionLoad:
			s.handleSessionLoad(ctx, req)
		case MethodSessionResume:
			s.handleSessionResume(ctx, req)
		case MethodSessionSetModel:
			s.handleSessionSetModel(ctx, req)
		case MethodSessionSetMode:
			s.handleSessionSetMode(req)
		case MethodSessionSetConfigOption:
			s.handleSessionSetConfigOption(ctx, req)
		}
	}
}

// stopPrompts ends the prompts of each session that matches. It answers a prompt that waits in a
// queue itself, because the call before it can take long.
func (s *Server) stopPrompts(ctx context.Context, match func(sessionID string) bool) {
	var waiting []*Request
	var running []*activeTurnState
	s.mu.Lock()
	for id, queue := range s.calls {
		queue.waiting = slices.DeleteFunc(queue.waiting, func(req *Request) bool {
			stop := match(id) && req.Method == MethodSessionPrompt
			if stop {
				waiting = append(waiting, req)
			}
			return stop
		})
	}
	for id, sess := range s.sessions {
		if match(id) && sess.activeTurn != nil {
			running = append(running, sess.activeTurn)
		}
	}
	s.mu.Unlock()
	for _, req := range waiting {
		s.writeResult(req.ID, SessionPromptResult{StopReason: protocol.StopCancelled})
	}
	for _, turn := range running {
		s.cancelTurn(ctx, turn)
	}
}

// outbox holds the frames for stdout in order. One goroutine writes them, so a client that does not
// read holds back only the streams.
type outbox struct {
	mu      sync.Mutex
	changed sync.Cond // on mu
	frames  [][]byte
	closed  bool
}

func newOutbox() *outbox {
	o := &outbox{}
	o.changed.L = &o.mu
	return o
}

// put adds a frame and never waits. It reports false if the outbox is full.
func (o *outbox) put(frame []byte) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.frames) >= maxOutbox {
		return false
	}
	o.frames = append(o.frames, frame)
	o.changed.Broadcast()
	return true
}

// waitRoom holds a stream back until the client took enough frames.
func (o *outbox) waitRoom(ctx context.Context) error {
	defer context.AfterFunc(ctx, func() {
		o.mu.Lock()
		defer o.mu.Unlock()
		o.changed.Broadcast()
	})()
	o.mu.Lock()
	defer o.mu.Unlock()
	for len(o.frames) >= updateRoom && ctx.Err() == nil {
		o.changed.Wait()
	}
	return ctx.Err()
}

// close makes writeTo return after the frames that are in the outbox.
func (o *outbox) close() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.closed = true
	o.changed.Broadcast()
}

// writeTo writes the frames until close or a write error. A frame leaves the outbox after its write.
func (o *outbox) writeTo(w io.Writer) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	for {
		for len(o.frames) == 0 && !o.closed {
			o.changed.Wait()
		}
		if len(o.frames) == 0 {
			return nil
		}
		frame := o.frames[0]
		o.mu.Unlock()
		_, err := w.Write(frame)
		o.mu.Lock()
		if err != nil {
			return err
		}
		o.frames = slices.Delete(o.frames, 0, 1)
		o.changed.Broadcast()
	}
}
