package notify

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakePoster struct {
	mu      sync.Mutex
	botID   string
	now     time.Time
	sent    []Message
	history []HistoryMessage
}

func (f *fakePoster) BotUserID(_ context.Context) (string, error) {
	return f.botID, nil
}

func (f *fakePoster) MessagesBefore(_ context.Context, _, beforeID string) ([]HistoryMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if beforeID != "" {
		return nil, nil
	}
	out := make([]HistoryMessage, len(f.history))
	copy(out, f.history)
	return out, nil
}

func (f *fakePoster) Send(_ context.Context, _ string, msg Message) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, msg)
	// Prepend newest-first, matching Discord REST history ordering.
	f.history = append([]HistoryMessage{{
		ID:        fmt.Sprintf("%d", len(f.history)+1),
		AuthorID:  f.botID,
		Content:   msg.Content,
		Timestamp: f.now,
	}}, f.history...)
	return nil
}

func fakeAuth(_ context.Context, token string) (string, error) {
	switch token {
	case "author-apply-jwt":
		return "system:serviceaccount:factory:author-apply", nil
	case "other-sa-jwt":
		return "system:serviceaccount:default:other", nil
	default:
		return "", errors.New("unauthenticated")
	}
}

func postNotify(h http.Handler, bearer, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/notify", bytes.NewBufferString(body))
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestFACT228AuthValidationAndMentionSuppression(t *testing.T) {
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	poster := &fakePoster{botID: "999", now: now}
	h := Handler(Config{
		Channels:     map[string]string{"factory": "1575140752776757368"},
		Authenticate: fakeAuth,
		Poster:       poster,
		Now:          func() time.Time { return now },
	})

	validBody := `{"channel":"factory","level":"info","key":"deploy/HOME-1728","title":"Rollout","body":"@everyone merged"}`

	if rec := postNotify(h, "", validBody); rec.Code != http.StatusForbidden {
		t.Fatalf("unauthenticated status = %d, want 403", rec.Code)
	}
	if rec := postNotify(h, "other-sa-jwt", validBody); rec.Code != http.StatusForbidden {
		t.Fatalf("wrong subject status = %d, want 403", rec.Code)
	}
	if rec := postNotify(h, "bad-jwt", validBody); rec.Code != http.StatusForbidden {
		t.Fatalf("invalid jwt status = %d, want 403", rec.Code)
	}
	if rec := postNotify(h, "author-apply-jwt", `{"channel":"unknown","level":"info","key":"k1","title":"t","body":"b"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("unconfigured channel status = %d, want 403", rec.Code)
	}
	if rec := postNotify(h, "author-apply-jwt", `{"channel":"factory","level":"info","key":"k1","title":"t","body":"b","extra":1}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field status = %d, want 400", rec.Code)
	}

	rec := postNotify(h, "author-apply-jwt", validBody)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("valid request status = %d, want 204", rec.Code)
	}
	if len(poster.sent) != 1 {
		t.Fatalf("sent count = %d, want 1", len(poster.sent))
	}
	got := poster.sent[0]
	if got.AllowedMentions.Parse == nil || len(got.AllowedMentions.Parse) != 0 {
		t.Fatalf("AllowedMentions.Parse = %#v, want empty non-nil slice", got.AllowedMentions.Parse)
	}
	if !got.EnforceNonce || got.Nonce == "" {
		t.Fatalf("expected EnforceNonce=true and non-empty Nonce, got %+v", got)
	}
	if !strings.Contains(got.Content, RefLine(got.Nonce)) {
		t.Fatalf("content missing ref line: %q", got.Content)
	}
}

func TestHOME2281DedupeAcrossRestartsAndNextDay(t *testing.T) {
	day1 := time.Date(2026, 12, 15, 11, 30, 0, 0, time.UTC)
	poster := &fakePoster{botID: "999", now: day1}

	newHandler := func(clock time.Time) http.Handler {
		return Handler(Config{
			Channels:     map[string]string{"factory": "1575140752776757368"},
			Authenticate: fakeAuth,
			Poster:       poster,
			Now:          func() time.Time { return clock },
		})
	}

	body := `{"channel":"factory","level":"warn","key":"digest/daily","title":"Digest","body":"All checks green"}`

	// First post succeeds.
	if rec := postNotify(newHandler(day1), "author-apply-jwt", body); rec.Code != http.StatusNoContent {
		t.Fatalf("first post status = %d, want 204", rec.Code)
	}
	// Replay on a brand-new handler instance (simulated bridge restart) same UTC day is deduped.
	if rec := postNotify(newHandler(day1.Add(2*time.Hour)), "author-apply-jwt", body); rec.Code != http.StatusNoContent {
		t.Fatalf("same-day restart replay status = %d, want 204", rec.Code)
	}
	if len(poster.sent) != 1 {
		t.Fatalf("sent count after same-day restart replay = %d, want 1", len(poster.sent))
	}

	// Next UTC day allows the same logical key to post once again.
	day2 := day1.Add(24 * time.Hour)
	poster.now = day2
	if rec := postNotify(newHandler(day2), "author-apply-jwt", body); rec.Code != http.StatusNoContent {
		t.Fatalf("next-day post status = %d, want 204", rec.Code)
	}
	if len(poster.sent) != 2 {
		t.Fatalf("sent count on next UTC day = %d, want 2", len(poster.sent))
	}
}

func TestHOME2281ConcurrentReplayPostsOnce(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	poster := &fakePoster{botID: "999", now: now}
	h := Handler(Config{
		Channels:     map[string]string{"factory": "1575140752776757368"},
		Authenticate: fakeAuth,
		Poster:       poster,
		Now:          func() time.Time { return now },
	})
	body := `{"channel":"factory","level":"info","key":"race/1","title":"Race","body":"Once"}`

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := postNotify(h, "author-apply-jwt", body)
			if rec.Code != http.StatusNoContent {
				t.Errorf("concurrent status = %d, want 204", rec.Code)
			}
		}()
	}
	wg.Wait()

	if len(poster.sent) != 1 {
		t.Fatalf("concurrent replays sent %d messages, want 1", len(poster.sent))
	}
}
