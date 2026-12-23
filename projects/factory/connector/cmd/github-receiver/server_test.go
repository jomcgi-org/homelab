package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestAuthenticationBeforeWrite(t *testing.T) {
	const body = "{\n\"repository\":{\"id\":9},\"state\":\"success\",\"context\":\"ci\",\"id\":6,\"sender\":{\"login\":\"checks\"},\"sha\":\"abcdefabcdefabcdefabcdefabcdefabcdefabcd\"}"
	secret := []byte("test")
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(body))
	signed := fmt.Sprintf("sha256=%x", mac.Sum(nil))
	for _, test := range []struct {
		name, signature, body string
		status                int
	}{
		{"bare digest", signed[len("sha256="):], body, 401},
		{"empty digest", "sha256=", body, 401},
		{"odd hex length", signed[:len(signed)-1], body, 401},
		{"invalid hex", signed[:len(signed)-1] + "g", body, 401},
		{"short digest", signed[:len(signed)-2], body, 401},
		{"uppercase hex", "sha256=" + strings.ToUpper(signed[len("sha256="):]), body, 204},
		{"missing", "", body, 401},
		{"incorrect", "sha256=" + strings.Repeat("0", 64), body, 401},
		{"modified", signed, body + " ", 401},
		{"chunked oversize", signed, strings.Repeat("x", limit+1), 413},
		{"valid", signed, body, 204},
	} {
		t.Run(test.name, func(t *testing.T) {
			calls := 0
			h := receiver(secret, map[int64]bool{9: true}, func(context.Context, int64, string, int64, string, fact) error { calls++; return nil })
			req := httptest.NewRequest("POST", "/webhooks/github", strings.NewReader(test.body))
			req.ContentLength = -1
			req.Header.Set("X-Hub-Signature-256", test.signature)
			req.Header.Set("X-GitHub-Delivery", "00000000-0000-0000-0000-000000000001")
			req.Header.Set("X-GitHub-Event", "status")
			w := httptest.NewRecorder()
			h(w, req)
			if w.Code != test.status || w.Body.Len() != 0 || calls != map[bool]int{true: 1}[test.status == 204] {
				t.Fatalf("status %d, bytes %d, writes %d", w.Code, w.Body.Len(), calls)
			}
		})
	}
}

func TestServerStartupAndShutdownBeforeListen(t *testing.T) {
	h := receiver([]byte("test"), nil, nil)
	server := newServer(h)
	if server.Addr != ":8080" || server.ReadHeaderTimeout != 5*time.Second || server.ReadTimeout != 30*time.Second || server.WriteTimeout != 45*time.Second {
		t.Fatalf("unexpected server configuration: addr %q, timeouts %v/%v/%v", server.Addr, server.ReadHeaderTimeout, server.ReadTimeout, server.WriteTimeout)
	}
	req := httptest.NewRequest("POST", "/webhooks/github", nil)
	w := httptest.NewRecorder()
	server.Handler.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("unsigned webhook returned %d", w.Code)
	}
	for range 2 {
		if err := server.Shutdown(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if err := server.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		t.Fatalf("listen after shutdown returned %v", err)
	}
}

func TestSaveSurvivesRequestCancellation(t *testing.T) {
	const body = `{"repository":{"id":9},"ref":"refs/heads/main","before":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","after":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}`
	secret := []byte("test")
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(body))
	req := httptest.NewRequest("POST", "/webhooks/github", strings.NewReader(body))
	ctx, cancel := context.WithCancel(req.Context())
	defer cancel()
	req = req.WithContext(ctx)
	req.Header.Set("X-GitHub-Delivery", "00000000-0000-0000-0000-000000000001")
	req.Header.Set("X-GitHub-Event", "push")
	req.Header.Set("X-Hub-Signature-256", fmt.Sprintf("sha256=%x", mac.Sum(nil)))
	var saving context.Context
	h := receiver(secret, map[int64]bool{9: true}, func(ctx context.Context, _ int64, _ string, _ int64, _ string, _ fact) error {
		saving = ctx
		cancel()
		if _, ok := ctx.Deadline(); !ok {
			t.Error("save has no deadline")
		}
		return ctx.Err()
	})
	w := httptest.NewRecorder()
	h(w, req)
	if w.Code != http.StatusNoContent || saving == nil {
		t.Fatalf("delivery after cancellation: status %d, saved %t", w.Code, saving != nil)
	}
	if !errors.Is(saving.Err(), context.Canceled) {
		t.Fatalf("save context after return: %v", saving.Err())
	}
}

// A rollout sends SIGTERM while deliveries arrive. GitHub does not resend one
// that fails, so the pod must answer them all and send their signals.
func TestStopFinishesDeliveries(t *testing.T) {
	// The chart gives the pod 300 s between SIGTERM and SIGKILL.
	if stop := stopLinger + stopFinish + signalDrain; stop > 290*time.Second {
		t.Errorf("the pod can need %s to stop", stop)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	const body = `{"action":"opened","repository":{"id":9,"full_name":"jomcgi-org/homelab"},"pull_request":{"number":15,"state":"open","head":{"sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},"base":{"ref":"main"},"updated_at":"2026-12-14T00:00:00Z"}}`
	secret := []byte("test")
	saving, release := make(chan bool), make(chan bool)
	fake := &fakeSignalStarter{refuses: true}
	bridge := newBridge(fake, "", nil)
	server := newServer(receiverWithBridge(secret, map[int64]bool{9: true}, func(context.Context, int64, string, int64, string, fact) error {
		saving <- true
		<-release
		return nil
	}, bridge))
	stopped := make(chan error, 1)
	go func() { stopped <- serve(server, l, bridge) }()
	answers := make(chan string, 2)
	deliver := func() {
		req, _ := http.NewRequest("POST", "http://"+l.Addr().String()+"/webhooks/github", strings.NewReader(body))
		req.Header.Set("X-Hub-Signature-256", signWebhook(secret, body))
		req.Header.Set("X-GitHub-Delivery", "00000000-0000-0000-0000-000000000001")
		req.Header.Set("X-GitHub-Event", "pull_request")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			answers <- err.Error()
			return
		}
		resp.Body.Close()
		answers <- resp.Status
	}
	go deliver()
	<-saving
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	go deliver()
	select {
	case <-saving:
	case answer := <-answers:
		t.Fatalf("a delivery just after SIGTERM: %s", answer)
	}
	select {
	case err := <-stopped:
		t.Fatalf("stopped with deliveries in flight: %v", err)
	case <-time.After(stopLinger + 500*time.Millisecond):
	}
	close(release)
	for range 2 {
		if answer := <-answers; answer != "204 No Content" {
			t.Fatalf("delivery in flight: %s", answer)
		}
	}
	// The queue is closed while Temporal refuses both signals. The kubelet can send
	// SIGTERM again now. Without a handler that ends this process.
	for closed := false; !closed; time.Sleep(10 * time.Millisecond) {
		bridge.queue.mu.Lock()
		closed = bridge.queue.closed
		bridge.queue.mu.Unlock()
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	refused := len(fake.calls)
	fake.refuses = false
	fake.mu.Unlock()
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	if accepted := len(fake.calls) - refused; accepted != 2 || !fake.closed || fake.calledClosed {
		t.Fatalf("%d signals, client closed %t, called after that %t", accepted, fake.closed, fake.calledClosed)
	}
}
