package sse

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

func TestHubEvictsExpiredAndExcessClosedTurns(t *testing.T) {
	now := time.Date(2026, 12, 17, 11, 0, 0, 0, time.UTC)
	hub := NewHub(8)
	hub.now = func() time.Time { return now }
	hub.closedTTL = 5 * time.Minute
	hub.maxClosedTurns = 3

	for i := 1; i <= 5; i++ {
		id := fmt.Sprintf("turn-%d", i)
		hub.Publish(id, "text", 1, json.RawMessage(`{"x":1}`))
		hub.Publish(id, "done", 2, json.RawMessage(`{"status":"ok"}`))
		now = now.Add(time.Second)
	}
	hub.mu.Lock()
	count := len(hub.turns)
	hub.mu.Unlock()
	if count != 3 {
		t.Fatalf("retained closed turns = %d, want 3", count)
	}

	// Advance past closedTTL and publish a new turn; expired turns must be evicted.
	now = now.Add(10 * time.Minute)
	hub.Publish("turn-live", "text", 1, json.RawMessage(`{"x":2}`))
	hub.mu.Lock()
	count = len(hub.turns)
	_, hasLive := hub.turns["turn-live"]
	hub.mu.Unlock()
	if count != 1 || !hasLive {
		t.Fatalf("expected only turn-live after TTL eviction, got count=%d hasLive=%v", count, hasLive)
	}
}

func TestHubPublishSubscribeReplayAndDone(t *testing.T) {
	hub := NewHub(16)
	e1 := hub.Publish("turn-1", "text", 1, json.RawMessage(`{"chunk":"hello"}`))
	if e1.ID != 1 {
		t.Fatalf("first event ID = %d, want 1", e1.ID)
	}

	replay, ch, unsub := hub.Subscribe("turn-1", 0)
	defer unsub()
	if len(replay) != 1 || replay[0].ID != 1 || replay[0].Type != "text" {
		t.Fatalf("unexpected replay: %+v", replay)
	}
	if ch == nil {
		t.Fatal("expected live channel")
	}

	e2 := hub.Publish("turn-1", "tool_call", 2, json.RawMessage(`{"name":"read"}`))
	got := <-ch
	if got.ID != e2.ID || got.Type != "tool_call" {
		t.Fatalf("got live event %+v, want %+v", got, e2)
	}

	// Replay with Last-Event-ID=1 returns only event 2.
	replay2, _, unsub2 := hub.Subscribe("turn-1", 1)
	defer unsub2()
	if len(replay2) != 1 || replay2[0].ID != 2 {
		t.Fatalf("unexpected replay2: %+v", replay2)
	}

	hub.Publish("turn-1", "done", 3, json.RawMessage(`{"status":"ok"}`))
	doneEv, ok := <-ch
	if !ok || doneEv.Type != "done" {
		t.Fatalf("expected done event, got ok=%v ev=%+v", ok, doneEv)
	}
	if _, stillOpen := <-ch; stillOpen {
		t.Fatal("expected channel closed after done event")
	}
}
