package acp

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

// cancelAnswerLimit is how long a prompt waits for the bridge to answer its cancel. T3 Code reports
// a failed stop if the prompt response takes more than 10 s.
const cancelAnswerLimit = 8 * time.Second

// errTurnDone ends a stream at its done event. The bridge closes the stream later, after it
// deleted the actor and revoked the grant.
var errTurnDone = errors.New("turn done")

// activeTurnState is the one prompt that a session runs. threadID and taskID name the bridge turn
// that the prompt started. Both are empty for a command, a watch or a create.
type activeTurnState struct {
	cancel context.CancelFunc

	mu           sync.Mutex
	cancelled    bool
	threadID     string
	taskID       string
	cancelAnswer <-chan struct{}
}

// begin names the bridge turn before its request leaves, so that a cancel can always name it.
func (a *activeTurnState) begin(threadID, taskID string) {
	a.mu.Lock()
	a.threadID, a.taskID = threadID, taskID
	a.mu.Unlock()
}

func (a *activeTurnState) setTaskID(id string) {
	if id == "" {
		return
	}
	a.mu.Lock()
	a.taskID = id
	a.mu.Unlock()
}

func (a *activeTurnState) isCancelled() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cancelled
}

// end marks the end of the turn, so that a later cancel stays local. It returns when the bridge
// answered the cancel of this prompt, if one was sent.
func (a *activeTurnState) end() {
	a.mu.Lock()
	a.threadID = ""
	answer := a.cancelAnswer
	a.mu.Unlock()
	if answer != nil {
		<-answer
	}
}

// cancelTurn stops a prompt. If the prompt runs a bridge turn, the bridge gets a cancel for exactly
// that turn, and end holds the prompt response back until the bridge answered.
func (s *Server) cancelTurn(ctx context.Context, turn *activeTurnState) {
	defer turn.cancel()
	turn.mu.Lock()
	defer turn.mu.Unlock()
	repeated := turn.cancelled
	turn.cancelled = true
	threadID, taskID := turn.threadID, turn.taskID
	if repeated || threadID == "" {
		return
	}
	answerCtx, answered := context.WithTimeout(ctx, cancelAnswerLimit)
	turn.cancelAnswer = answerCtx.Done()
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer answered()
		if _, err := s.bridge.CancelTurn(answerCtx, threadID, taskID); err != nil {
			fmt.Fprintf(s.errOut, "t3-ate-acp: cancel turn %s (task %s): %v\n", threadID, taskID, err)
		}
	}()
}

// acpStopReason maps an agent's stop reason to the values that ACP allows.
func acpStopReason(reason string) string {
	switch reason {
	case protocol.StopCancelled, protocol.StopRefusal, protocol.StopMaxTokens:
		return reason
	default:
		return protocol.StopEndTurn
	}
}

// claimToolID returns the ID that the client gets for a tool call. Clients key tool calls by session
// and ID, and some agents count their IDs from zero in each turn, so a repeated ID gets a suffix. A
// loaded session has no list, because an earlier process may have used any ID.
func (s *Server) claimToolID(acpSessionID, agentID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	used := s.toolIDs[acpSessionID]
	id := agentID
	if id == "" {
		id = fmt.Sprintf("tc-%d", len(used)+1)
	}
	if used == nil || used[id] {
		return id + "-" + uuid.NewString()
	}
	used[id] = true
	return id
}

// toolCalls maps the tool events of one prompt to ACP tool calls. Each call that opens settles once.
type toolCalls struct {
	newID func(agentID string) string // returns an ID that is new in the session
	ids   map[string]string           // agent ID to client ID
	open  []openToolCall              // oldest first
}

type openToolCall struct{ id, name string }

// call returns the client ID of a tool_call event.
func (c *toolCalls) call(agentID, name, status string) string {
	id := c.clientID(agentID)
	c.track(id, name, status)
	return id
}

// result returns the client ID of a tool_result event. A result without an ID belongs to the oldest
// open call of its tool. ok is false if there is no such call, or if the call already settled.
func (c *toolCalls) result(agentID, name, status string) (id string, ok bool) {
	id, known := c.ids[agentID]
	if known || agentID == "" {
		i := slices.IndexFunc(c.open, func(t openToolCall) bool {
			if known {
				return t.id == id
			}
			return name == "" || t.name == name
		})
		if i < 0 {
			return "", false
		}
		id = c.open[i].id
	} else {
		id = c.clientID(agentID)
	}
	c.track(id, name, status)
	return id, true
}

func (c *toolCalls) clientID(agentID string) string {
	id, known := c.ids[agentID]
	if !known {
		id = c.newID(agentID)
		if agentID != "" {
			c.ids[agentID] = id
		}
	}
	return id
}

func (c *toolCalls) track(id, name, status string) {
	i := slices.IndexFunc(c.open, func(t openToolCall) bool { return t.id == id })
	switch settled := status != protocol.ToolStatusInProgress; {
	case settled && i >= 0:
		c.open = slices.Delete(c.open, i, i+1)
	case !settled && i < 0:
		c.open = append(c.open, openToolCall{id: id, name: name})
	}
}
