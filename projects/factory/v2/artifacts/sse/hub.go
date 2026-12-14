// Package sse implements bounded in-memory live SSE event fan-out per turn.
package sse

import (
	"encoding/json"
	"sync"
	"time"
)

const (
	defaultMaxHistory = 512
	subscriberBufSize = 64
)

// AllowedEventTypes are the permitted interactive stream event types.
var AllowedEventTypes = map[string]bool{
	"text":        true,
	"thought":     true,
	"tool_call":   true,
	"tool_result": true,
	"usage":       true,
	"done":        true,
}

// Event is one published turn stream event.
type Event struct {
	ID        int64           `json:"id"`
	TurnID    string          `json:"turn_id"`
	Type      string          `json:"type"`
	Seq       int64           `json:"seq,omitempty"`
	Text      string          `json:"text,omitempty"`
	ToolName  string          `json:"tool_name,omitempty"`
	ToolID    string          `json:"tool_id,omitempty"`
	Payload   json.RawMessage `json:"payload,omitempty"`
	Timestamp time.Time       `json:"timestamp"`
}

type subscriber struct {
	ch chan Event
}

type turnStream struct {
	nextID  int64
	history []Event
	closed  bool
	subs    map[*subscriber]struct{}
}

// Hub fans out incremental turn events to live SSE subscribers.
type Hub struct {
	maxHistory int
	mu         sync.Mutex
	turns      map[string]*turnStream
}

// NewHub creates a Hub with the given per-turn replay buffer size.
func NewHub(maxHistory int) *Hub {
	if maxHistory <= 0 {
		maxHistory = defaultMaxHistory
	}
	return &Hub{
		maxHistory: maxHistory,
		turns:      make(map[string]*turnStream),
	}
}

// Publish records an event for turnID and delivers it to all current subscribers.
// Publishing a "done" event also marks the stream closed after delivery.
func (h *Hub) Publish(turnID, eventType string, seq int64, payload json.RawMessage) Event {
	return h.PublishEvent(Event{
		TurnID:  turnID,
		Type:    eventType,
		Seq:     seq,
		Payload: payload,
	})
}

// PublishEvent records a rich turn event (preserving text, tool metadata,
// payload, and optional client timestamp) and delivers it to all current
// subscribers. Publishing a "done" event also marks the stream closed.
func (h *Hub) PublishEvent(ev Event) Event {
	h.mu.Lock()
	defer h.mu.Unlock()

	ts := h.turns[ev.TurnID]
	if ts == nil {
		ts = &turnStream{subs: make(map[*subscriber]struct{})}
		h.turns[ev.TurnID] = ts
	}
	ts.nextID++
	ev.ID = ts.nextID
	if len(ev.Payload) > 0 {
		ev.Payload = append(json.RawMessage(nil), ev.Payload...)
	}
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	} else {
		ev.Timestamp = ev.Timestamp.UTC()
	}
	ts.history = append(ts.history, ev)
	if len(ts.history) > h.maxHistory {
		ts.history = ts.history[len(ts.history)-h.maxHistory:]
	}
	for sub := range ts.subs {
		select {
		case sub.ch <- ev:
		default:
			// Slow subscriber: drop oldest unread event to keep publisher non-blocking.
			select {
			case <-sub.ch:
			default:
			}
			select {
			case sub.ch <- ev:
			default:
			}
		}
	}
	if ev.Type == "done" {
		ts.closed = true
		for sub := range ts.subs {
			close(sub.ch)
			delete(ts.subs, sub)
		}
	}
	return ev
}

// Close closes any active subscribers for turnID (e.g., on grant revocation).
func (h *Hub) Close(turnID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	ts := h.turns[turnID]
	if ts == nil {
		return
	}
	ts.closed = true
	for sub := range ts.subs {
		close(sub.ch)
		delete(ts.subs, sub)
	}
}

// Subscribe returns buffered events with ID > lastEventID, a live channel of
// subsequent events (nil if already closed), and an unsubscribe callback.
func (h *Hub) Subscribe(turnID string, lastEventID int64) (replay []Event, ch <-chan Event, unsub func()) {
	h.mu.Lock()
	defer h.mu.Unlock()

	ts := h.turns[turnID]
	if ts == nil {
		ts = &turnStream{subs: make(map[*subscriber]struct{})}
		h.turns[turnID] = ts
	}
	for _, ev := range ts.history {
		if ev.ID > lastEventID {
			replay = append(replay, ev)
		}
	}
	if ts.closed {
		return replay, nil, func() {}
	}
	sub := &subscriber{ch: make(chan Event, subscriberBufSize)}
	ts.subs[sub] = struct{}{}
	return replay, sub.ch, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if _, ok := ts.subs[sub]; ok {
			delete(ts.subs, sub)
			close(sub.ch)
		}
	}
}
