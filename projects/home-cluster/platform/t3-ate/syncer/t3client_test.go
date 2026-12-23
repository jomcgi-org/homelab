package syncer

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"nhooyr.io/websocket"
)

// t3Server sends the frames that reply returns for an RPC. As in T3, the
// connection stays open until the client closes it.
func t3Server(reply func(id, tag string) []string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ws" {
			_, _ = io.WriteString(w, `{"ticket":"secret-ticket"}`)
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		for {
			var req struct{ ID, Tag string }
			_, data, err := conn.Read(r.Context())
			if err != nil || json.Unmarshal(data, &req) != nil {
				return
			}
			for _, frame := range reply(req.ID, req.Tag) {
				if conn.Write(r.Context(), websocket.MessageText, []byte(frame)) != nil {
					return
				}
			}
		}
	})
}

func newTestClient(t *testing.T, config T3ClientConfig) *T3RPCClient {
	t.Helper()
	client, err := NewT3RPCClient(config)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func success(id, value string) string {
	return `{"_tag":"Exit","requestId":"` + id + `","exit":{"_tag":"Success","value":` + value + `}}`
}

func chunk(id, value string) string {
	return `{"_tag":"Chunk","requestId":"` + id + `","values":[` + value + `]}`
}

// memoryNet is a network with one server. It lets a synctest bubble own each
// goroutine of a call.
type memoryNet struct {
	net.Listener
	conns chan net.Conn
	done  chan struct{}
}

func (n *memoryNet) Accept() (net.Conn, error) {
	select {
	case conn := <-n.conns:
		return conn, nil
	case <-n.done:
		return nil, net.ErrClosed
	}
}

func (n *memoryNet) Close() error { close(n.done); return nil }

func (n *memoryNet) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	client, server := net.Pipe()
	select {
	case n.conns <- server:
		return client, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// serveInMemory returns a client whose requests all go to h.
func serveInMemory(t *testing.T, h http.Handler) *http.Client {
	network := &memoryNet{conns: make(chan net.Conn), done: make(chan struct{})}
	server, served := &http.Server{Handler: h}, make(chan struct{})
	go func() {
		defer close(served)
		_ = server.Serve(network)
	}()
	transport := &http.Transport{DialContext: network.dial}
	t.Cleanup(func() {
		transport.CloseIdleConnections()
		_ = server.Close()
		<-served
	})
	return &http.Client{Transport: transport}
}

func TestRPCWithoutAnAnswerEnds(t *testing.T) {
	t.Setenv("T3_AUTH_TOKEN", "token")
	synctest.Test(t, func(t *testing.T) {
		tags := make(chan string, 1)
		silent := t3Server(func(_, tag string) []string { tags <- tag; return nil })
		client := newTestClient(t, T3ClientConfig{Origin: "http://t3", HTTPClient: serveInMemory(t, silent)})
		for want, tc := range map[string]struct {
			call  func() error
			limit time.Duration
		}{
			"orchestration.subscribeShell": {func() error {
				_, err := client.ListProjectThreads(t.Context(), "project")
				return err
			}, 30 * time.Second},
			"orchestration.dispatchCommand": {func() error { return client.RenameThread(t.Context(), "thread", "title") }, 30 * time.Second},
			// T3 can read the history of a session for 2 minutes.
			"server.importAcpRegistrySession": {func() error {
				_, err := client.ImportSession(t.Context(), ImportSessionInput{})
				return err
			}, 3 * time.Minute},
			"server.refreshProviders": {func() error { return client.RefreshProviders(t.Context(), "ate") }, 3 * time.Minute},
		} {
			start := time.Now()
			err := tc.call()
			if took := time.Since(start); !errors.Is(err, context.DeadlineExceeded) || took != tc.limit {
				t.Errorf("%s: %v after %s, want a timeout after %s", want, err, took, tc.limit)
			} else if tag := <-tags; tag != want {
				t.Errorf("the client called %s, want %s", tag, want)
			}
		}
	})
}

func TestReadAnswer(t *testing.T) {
	answer := success("1", "7")
	for name, tc := range map[string]struct {
		frames []string
		want   string // the value or the error
	}{
		"answer":              {[]string{answer}, "7"},
		"batch":               {[]string{`[{"_tag":"Pong"},` + answer + `]`}, "7"},
		"another request":     {[]string{success("2", "8"), `{"_tag":"Pong"}`, answer}, "7"},
		"refused":             {[]string{`{"_tag":"Exit","requestId":"1","exit":{"_tag":"Failure","cause":"busy"}}`}, `"busy"`},
		"defect":              {[]string{`{"_tag":"Defect","defect":"crash"}`, answer}, `{"_tag":"Defect","defect":"crash"}`},
		"protocol error":      {[]string{`{"_tag":"ClientProtocolError"}`, answer}, `{"_tag":"ClientProtocolError"}`},
		"unreadable frame":    {[]string{`{"_tag":7}`, answer}, "decode frame: "},
		"end of the messages": {[]string{success("2", "8")}, "EOF"},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := readAnswer("1", nil, func() ([]byte, error) {
				if len(tc.frames) == 0 {
					return nil, io.EOF
				}
				frame := tc.frames[0]
				tc.frames = tc.frames[1:]
				return []byte(frame), nil
			})
			if err != nil {
				got = json.RawMessage(err.Error())
			}
			if (err != nil) != (tc.want != "7") || !strings.HasPrefix(string(got), tc.want) {
				t.Errorf("got %s, %v, want %s", got, err, tc.want)
			}
		})
	}
}

// T3 can send its frames one by one or in a batch.
func FuzzReadAnswer(f *testing.F) {
	f.Add([]byte(`[{"_tag":"Pong"},` + success("2", "8") + `,` + success("1", "7") + `]`))
	f.Add([]byte(`[` + chunk("1", `1,2,3`) + `,{"_tag":"Defect"}]`))
	f.Add([]byte(`[{"_tag":"Exit","requestId":"1"}]`))
	f.Add([]byte(`{"_tag":7}`))
	f.Fuzz(func(t *testing.T, batch []byte) {
		read := func(frames ...json.RawMessage) (string, int, bool) {
			values := 0
			value, err := readAnswer("1", func(json.RawMessage) (bool, error) {
				values++
				return values == 2, nil
			}, func() ([]byte, error) {
				if len(frames) == 0 {
					return nil, io.EOF
				}
				frame := frames[0]
				frames = frames[1:]
				return frame, nil
			})
			return string(value), values, err == nil
		}
		value, values, ok := read(batch)
		var frames []json.RawMessage
		if _, err := decodeRPCMessages(batch); err != nil || json.Unmarshal(batch, &frames) != nil {
			return
		}
		if v, n, o := read(frames...); v != value || n != values || o != ok {
			t.Errorf("one batch gives %q, %d values, %v; single frames give %q, %d values, %v", value, values, ok, v, n, o)
		}
	})
}

func TestThreadList(t *testing.T) {
	t.Setenv("T3_AUTH_TOKEN", "token")
	// One frame of more than 16 MiB, as from a T3 with 20,000 threads.
	title := strings.Repeat("x", 17<<20)
	for name, tc := range map[string]struct {
		reply func(id string) []string
		err   string
	}{
		"large": {reply: func(id string) []string {
			return []string{chunk(id, `{"kind":"event"},{"kind":"snapshot","snapshot":{"threads":[{"id":"a","projectId":"project","title":"`+title+`"},{"projectId":"other"}]}}`)}
		}},
		"other type": {func(id string) []string {
			return []string{chunk(id, `{"kind":"snapshot","snapshot":{"threads":[{"title":7}]}}`)}
		}, "decode thread list"},
		"no list":   {func(id string) []string { return []string{chunk(id, `{"kind":"snapshot","snapshot":{}}`)} }, "no thread list"},
		"early end": {func(id string) []string { return []string{success(id, "null")} }, "without a snapshot"},
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(t3Server(func(id, _ string) []string { return tc.reply(id) }))
			defer server.Close()
			threads, err := newTestClient(t, T3ClientConfig{Origin: server.URL}).ListProjectThreads(t.Context(), "project")
			if tc.err == "" {
				if err != nil || len(threads) != 1 || threads[0].Title != title {
					t.Errorf("%d threads, %v, want one", len(threads), err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("error %v, want %s", err, tc.err)
			}
		})
	}
}

// The bubble also fails if the client leaves its connection open.
func TestImportNeedsAThread(t *testing.T) {
	t.Setenv("T3_AUTH_TOKEN", "token")
	synctest.Test(t, func(t *testing.T) {
		noThread := t3Server(func(id, _ string) []string { return []string{success(id, `{"imported":true}`)} })
		client := newTestClient(t, T3ClientConfig{Origin: "http://t3", HTTPClient: serveInMemory(t, noThread)})
		if res, err := client.ImportSession(t.Context(), ImportSessionInput{}); err == nil {
			t.Errorf("no error for an answer without a thread: %+v", res)
		}
	})
}

func TestDialErrorHidesTheTicket(t *testing.T) {
	t.Setenv("T3_AUTH_TOKEN", "token")
	for name, answer := range map[string]func(w http.ResponseWriter){
		"T3 stops":   func(http.ResponseWriter) { panic(http.ErrAbortHandler) },
		"T3 refuses": func(w http.ResponseWriter) { w.WriteHeader(http.StatusServiceUnavailable) },
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/ws" {
				answer(w)
				return
			}
			_, _ = io.WriteString(w, `{"ticket":"secret-ticket"}`)
		}))
		err := newTestClient(t, T3ClientConfig{Origin: server.URL}).RenameThread(t.Context(), "thread", "title")
		if err == nil || strings.Contains(err.Error(), "secret-ticket") {
			t.Errorf("%s: error %v", name, err)
		}
		server.Close()
	}
}

// T3 can forget its tokens in a restart.
func TestRefusedTokenIsReplaced(t *testing.T) {
	file := filepath.Join(t.TempDir(), "token")
	write := func(token string) {
		if err := os.WriteFile(file, []byte(token), 0o600); err != nil {
			t.Error(err)
		}
	}
	write("old")
	t3 := t3Server(func(id, _ string) []string { return []string{success(id, "null")} })
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer old" {
			write("new")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		t3.ServeHTTP(w, r)
	}))
	defer server.Close()
	client := newTestClient(t, T3ClientConfig{Origin: server.URL, TokenCmd: "cat " + file})
	if err := client.RenameThread(t.Context(), "thread", "title"); err != nil {
		t.Error(err)
	}
}

func TestClientFollowsT3ToAnotherPort(t *testing.T) {
	t.Setenv("T3_AUTH_TOKEN", "token")
	user, t3Home := t.TempDir(), t.TempDir()
	t.Setenv("HOME", user)
	t.Setenv("T3CODE_HOME", "")
	client := newTestClient(t, T3ClientConfig{})
	if got := DiscoverT3Origin(); got != "http://127.0.0.1:3773" {
		t.Errorf("without a runtime file: %s", got)
	}
	for _, at := range []struct{ setting, home, runtime string }{
		{"", filepath.Join(user, ".t3"), `{"origin":"http://127.0.0.1:PORT","port":1}`},
		{"", filepath.Join(user, ".t3"), `{"port":PORT}`},
		{t3Home, t3Home, `{"origin":"http://127.0.0.1:PORT/"}`},
		{"~/data", filepath.Join(user, "data"), `{"port":PORT}`},
	} {
		t.Setenv("T3CODE_HOME", at.setting)
		server := httptest.NewServer(t3Server(func(id, _ string) []string { return []string{success(id, "null")} }))
		_, port, _ := net.SplitHostPort(server.Listener.Addr().String())
		dir := filepath.Join(at.home, "userdata")
		if err := errors.Join(
			os.MkdirAll(dir, 0o700),
			os.WriteFile(filepath.Join(dir, "server-runtime.json"), []byte(strings.ReplaceAll(at.runtime, "PORT", port)), 0o600),
		); err != nil {
			t.Fatal(err)
		}
		if err := client.RenameThread(t.Context(), "thread", "title"); err != nil {
			t.Errorf("T3 runs at %s, its file is %s: %v", server.URL, at.runtime, err)
		}
		server.Close()
	}
}

func TestOriginNeedsASchemeAndAHost(t *testing.T) {
	newTestClient(t, T3ClientConfig{Origin: "https://t3.example.com/"})
	for _, origin := range []string{"127.0.0.1:3773", "ws://127.0.0.1:3773", "http://", "http://%zz"} {
		if _, err := NewT3RPCClient(T3ClientConfig{Origin: origin}); err == nil {
			t.Errorf("%s: no error", origin)
		}
	}
}

func TestTokenCommand(t *testing.T) {
	for script, want := range map[string]string{
		// A command can start an agent that keeps the output open.
		"sleep 10 & echo secret":               "secret",
		"echo secret; echo locked >&2; exit 1": "(locked)",
		"echo":                                 "no token",
	} {
		bin := filepath.Join(t.TempDir(), "t3")
		if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		for name, command := range map[string]func(context.Context) (string, error){
			"t3":      newTestClient(t, T3ClientConfig{T3Bin: bin}).mintLocalSessionToken,
			"command": func(ctx context.Context) (string, error) { return runTokenCommand(ctx, script) },
		} {
			start := time.Now()
			token, err := command(t.Context())
			if (err == nil) != (token == want) || err != nil && !strings.Contains(err.Error(), want) || time.Since(start) > 9*time.Second {
				t.Errorf("%s %q: %q, %v after %s, want %s", name, script, token, err, time.Since(start), want)
			}
		}
	}
}

func TestHungTokenCommandLeavesNoProcess(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	closed := make(chan error, 1)
	go func() {
		// Both calls wait: for the process that opens the fifo, and for its end.
		r, err := os.Open(fifo)
		stop()
		if err == nil {
			_, err = io.Copy(io.Discard, r)
		}
		closed <- err
	}()
	if token, err := runTokenCommand(ctx, "(exec >"+fifo+"; sleep 20) | cat"); !errors.Is(err, context.Canceled) {
		t.Errorf("token %q, error %v", token, err)
	}
	select {
	case err := <-closed:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(10 * time.Second):
		t.Error("a process of the command still runs")
	}
}
