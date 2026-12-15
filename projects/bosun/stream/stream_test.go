package stream

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConsumeStreamsEventsAndAuthenticates(t *testing.T) {
	tokenPath := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenPath, []byte("projected-sa-jwt\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var gotAuth, gotLastID, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotLastID = r.Header.Get("Last-Event-ID")
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)

		fmt.Fprint(w, ": keepalive\n\n")
		fmt.Fprint(w, "id: 4\nevent: thought\ndata: {\"id\":4,\"turn_id\":\"turn-42\",\"type\":\"thought\",\"text\":\"checking\"}\n\n")
		flusher.Flush()
		fmt.Fprint(w, "id: 5\nevent: text\ndata: {\"id\":5,\"turn_id\":\"turn-42\",\"type\":\"text\",\"text\":\"Hello \"}\n\n")
		fmt.Fprint(w, "id: 6\nevent: text\ndata: {\"id\":6,\"turn_id\":\"turn-42\",\"type\":\"text\",\"text\":\"Bosun!\"}\n\n")
		fmt.Fprint(w, "id: 7\nevent: usage\ndata: {\"id\":7,\"turn_id\":\"turn-42\",\"type\":\"usage\",\"payload\":{\"input_tokens\":120,\"output_tokens\":45,\"cached_tokens\":100}}\n\n")
		fmt.Fprint(w, "id: 8\nevent: done\ndata: {\"id\":8,\"turn_id\":\"turn-42\",\"type\":\"done\"}\n\n")
		flusher.Flush()
	}))
	defer srv.Close()

	c, err := NewClient(srv.URL, tokenPath)
	if err != nil {
		t.Fatal(err)
	}

	var seen []string
	summary, err := c.Consume(context.Background(), "turn-42", 3, func(ev Event) error {
		seen = append(seen, fmt.Sprintf("%d:%s", ev.ID, ev.Type))
		return nil
	})
	if err != nil {
		t.Fatalf("Consume failed: %v", err)
	}

	if gotPath != "/v1/turns/turn-42/stream" {
		t.Errorf("path = %q, want /v1/turns/turn-42/stream", gotPath)
	}
	if gotAuth != "Bearer projected-sa-jwt" {
		t.Errorf("Authorization = %q, want Bearer projected-sa-jwt", gotAuth)
	}
	if gotLastID != "3" {
		t.Errorf("Last-Event-ID = %q, want 3", gotLastID)
	}
	if summary.Text != "Hello Bosun!" {
		t.Errorf("summary.Text = %q, want %q", summary.Text, "Hello Bosun!")
	}
	if summary.LastEventID != 8 || !summary.Done || summary.EventCount != 5 {
		t.Errorf("unexpected summary: %+v", summary)
	}
	if summary.Usage.InputTokens != 120 || summary.Usage.OutputTokens != 45 || summary.Usage.CachedTokens != 100 {
		t.Errorf("unexpected usage: %+v", summary.Usage)
	}
	if strings.Join(seen, ",") != "4:thought,5:text,6:text,7:usage,8:done" {
		t.Errorf("events = %v", seen)
	}
}

func TestConsumeRejectsInvalidTurnIDAndNon200(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "grant_not_found", http.StatusNotFound)
	}))
	defer srv.Close()

	c, err := NewClient(srv.URL, "")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := c.Consume(context.Background(), "../escape", 0, nil); err == nil {
		t.Fatal("expected error for path-traversal turn_id")
	}
	if _, err := c.Consume(context.Background(), "missing-turn", 0, nil); err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("expected 404 error, got %v", err)
	}
}
