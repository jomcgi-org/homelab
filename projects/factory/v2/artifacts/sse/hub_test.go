package sse

import (
	"encoding/json"
	"testing"
)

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
