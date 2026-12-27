package discord

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
	"nhooyr.io/websocket"
)

func key() (string, error) { return "tenant", nil }

// A private turn recalls by channel tag. The retain carries only its own
// channel's tag, the day's document and the channel's observation scope.
func TestHindsightRecallsByTagAndRetainsInTheChannel(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	bodies := map[string]map[string]any{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tenant" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		calls = append(calls, r.Method+" "+r.URL.Path)
		bodies[r.URL.Path] = body
		mu.Unlock()
		if strings.HasSuffix(r.URL.Path, "/recall") {
			_, _ = w.Write([]byte(`{"results":[{"text":"heron","tags":["channel:c1"]},{"text":"other","tags":["channel:c3"]}]}`))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	h := &Hindsight{BaseURL: srv.URL, Key: key, RecallTokens: 2000}
	ctx := context.Background()
	got, err := h.Recall(ctx, "g1", RecallScope{kind: scopePrivate, channels: []string{"c1", "c2"}}, "code word?")
	if err != nil || len(got.Memories) != 1 || got.Memories[0] != "heron" {
		t.Fatalf("recall = %v, %v", got, err)
	}
	at := time.Date(2026, 11, 17, 23, 30, 0, 0, time.UTC)
	if err := h.Retain(ctx, "g1", "c1", at, "ann: hi"); err != nil {
		t.Fatal(err)
	}
	want := []string{"PUT /v1/default/banks/discord-g1", "POST /v1/default/banks/discord-g1/memories/recall", "POST /v1/default/banks/discord-g1/memories"}
	if strings.Join(calls, ";") != strings.Join(want, ";") {
		t.Fatalf("calls = %v, want %v (the bank is created once)", calls, want)
	}
	recall, _ := json.Marshal(bodies["/v1/default/banks/discord-g1/memories/recall"])
	if string(recall) != `{"max_tokens":2000,"query":"code word?","tags":["channel:c1","channel:c2"],"tags_match":"any_strict"}` {
		t.Errorf("recall body = %s", recall)
	}
	if bodies["/v1/default/banks/discord-g1/memories"]["async"] != false {
		t.Error("retain is asynchronous: the channel's next turn could recall before it is stored")
	}
	items := bodies["/v1/default/banks/discord-g1/memories"]["items"].([]any)
	item, _ := json.Marshal(items[0])
	if string(item) != `{"content":"ann: hi","context":"Discord channel c1","document_id":"discord:c1:2026-11-17","observation_scopes":[["channel:c1"]],"tags":["channel:c1"],"timestamp":"2026-11-17T23:30:00Z","update_mode":"append"}` {
		t.Errorf("retain item = %s", item)
	}
	// A remembered fact (HOME-919) is its own document in the same bank,
	// tagged with its channel and kind:remembered.
	if err := h.RetainFact(ctx, "g1", "c1", "m9", at, "[kind=remembered] fact"); err != nil {
		t.Fatal(err)
	}
	if n := len(calls); n != 4 || calls[3] != "POST /v1/default/banks/discord-g1/memories" {
		t.Fatalf("calls = %v", calls)
	}
	fact, _ := json.Marshal(bodies["/v1/default/banks/discord-g1/memories"]["items"].([]any)[0])
	if string(fact) != `{"content":"[kind=remembered] fact","context":"Joe asked Bosun to remember this, in Discord channel c1","document_id":"discord:c1:remembered:m9","observation_scopes":[["channel:c1"]],"tags":["channel:c1","kind:remembered"],"timestamp":"2026-11-17T23:30:00Z","update_mode":"replace"}` {
		t.Errorf("fact item = %s", fact)
	}
}

// Without its own channel, a scope reads nothing.
// invariant: HOME-2681-1
func TestAScopeWithoutChannelsSendsNothing(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		_, _ = w.Write([]byte(`{"results":[{"text":"heron","tags":["channel:c1"]}]}`))
	}))
	defer srv.Close()
	h := &Hindsight{BaseURL: srv.URL, Key: key}
	for _, scope := range []RecallScope{
		{},
		{kind: scopeOpen},
		{kind: scopeOwn},
		{kind: scopePrivate},
		{kind: scopeOpen, channels: []string{}},
		{kind: scopePrivate, channels: []string{"", "c1"}},
	} {
		if scope.shows([]string{"channel:c1"}) || scope.shows(nil) {
			t.Errorf("%+v: an empty scope showed a memory", scope)
		}
		if got, err := h.Recall(t.Context(), "g1", scope, "code word?"); err != nil || len(got.Memories) != 0 || calls != 0 {
			t.Errorf("%+v: recall = %+v, %v after %d requests", scope, got, err, calls)
		}
	}
	// Channels without a kind stay a filter.
	req, ok := NewRecall(RecallScope{channels: []string{"c1"}}, "code word?", 0)
	if body, _ := json.Marshal(req); !ok || string(body) != `{"query":"code word?","tags":["channel:c1"],"tags_match":"any_strict"}` {
		t.Errorf("request %s, %v", body, ok)
	}
}

// The gateway identifies with the bot token and only guild and message
// intents, delivers READY and MESSAGE_CREATE, and stops on a fatal code.
func TestGatewayIdentifiesDispatchesAndStopsOnAFatalCode(t *testing.T) {
	identified := make(chan map[string]any, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/gateway/bot" {
			_, _ = w.Write([]byte(`{"url":"ws://` + r.Host + `/ws"}`))
			return
		}
		if r.URL.Query().Get("v") != "10" || r.URL.Query().Get("encoding") != "json" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		ctx := r.Context()
		send := func(s string) { _ = c.Write(ctx, websocket.MessageText, []byte(s)) }
		send(`{"op":10,"d":{"heartbeat_interval":60000}}`)
		_, data, err := c.Read(ctx)
		if err != nil {
			return
		}
		var p struct {
			Op int            `json:"op"`
			D  map[string]any `json:"d"`
		}
		_ = json.Unmarshal(data, &p)
		if p.Op == opResume {
			if p.D["session_id"] != "s1" {
				t.Errorf("resume session = %v", p.D["session_id"])
			}
			send(`{"op":0,"s":5,"t":"RESUMED","d":{}}`)
			send(`{"op":0,"s":6,"t":"MESSAGE_CREATE","d":{"id":"after-resume"}}`)
			c.Close(4004, "authentication failed")
			return
		}
		identified <- p.D
		send(`{"op":0,"s":1,"t":"READY","d":{"session_id":"s1","resume_gateway_url":"ws://` + r.Host + `/ws","user":{"id":"100"}}}`)
		send(`{"op":0,"s":2,"t":"GUILD_CREATE","d":{"id":"g1","name":"homelab","description":null,"member_count":3,"roles":[{"id":"g1","permissions":"66560"}],"channels":[{"id":"c1","name":"general","type":0}],"threads":[]}}`)
		send(`{"op":0,"s":3,"t":"GUILD_CREATE","d":{"id":"g2","name":"not allowlisted","member_count":9}}`)
		send(`{"op":0,"s":4,"t":"MESSAGE_CREATE","d":{"id":"m1","channel_id":"c1","guild_id":"g1","content":"<@100> hi","author":{"id":"u1"},"mentions":[{"id":"100"}]}}`)
		send(`{"op":7}`)
		_, _, _ = c.Read(ctx)
	}))
	defer srv.Close()
	var ready User
	var msgs []Message
	var mu sync.Mutex
	var g Gateway
	g = Gateway{
		REST:    &REST{Base: srv.URL, Token: func() (string, error) { return "bot-token", nil }},
		Token:   func() (string, error) { return "bot-token", nil },
		OnReady: func(u User) { mu.Lock(); ready = u; mu.Unlock() },
		OnMessage: func(m Message) {
			if !g.Connected() || g.Places.Snapshot().Guilds["g1"].Open == nil {
				t.Errorf("disconnected while dispatching message %s", m.ID)
			}
			mu.Lock()
			msgs = append(msgs, m)
			mu.Unlock()
		},
		Dial: func(ctx context.Context, url string) (*websocket.Conn, error) {
			if g.Connected() || g.Places.Snapshot().Guilds["g1"].Open != nil {
				t.Error("already connected before handshake")
			}
			c, _, err := websocket.Dial(ctx, url, nil)
			return c, err
		},
		Places: &Places{Keep: func(id string) bool { return id == "g1" }},
		Log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := g.Run(ctx)
	var fatal *FatalError
	if !errors.As(err, &fatal) || fatal.Code != 4004 {
		t.Fatalf("Run = %v, want the fatal 4004", err)
	}
	id := <-identified
	if id["token"] != "bot-token" || id["intents"] != float64(Intents) || Intents != 513 {
		t.Errorf("identify = %v", id)
	}
	if got := g.Places.Lookup("g1", "c1"); got != (Place{Server: Server{Name: "homelab", MemberCount: 3}, Channel: ChannelPlace{Name: "general"}}) {
		t.Errorf("place = %+v", got)
	}
	if g.Places.Snapshot().Guilds["g1"].Open != nil {
		t.Error("open channels without a connection")
	}
	if got := g.Places.Lookup("g2", ""); got != (Place{}) {
		t.Errorf("a server outside Keep was cached: %+v", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if ready.ID != "100" || len(msgs) != 2 || msgs[1].ID != "after-resume" || !msgs[0].MentionsUser("100") || msgs[0].GuildID != "g1" {
		t.Errorf("ready %+v, messages %+v", ready, msgs)
	}
}

type deleter struct {
	mu  sync.Mutex
	ids []string
}

func (d *deleter) DeleteSession(_ context.Context, id string) (*kagent.Session, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.ids = append(d.ids, id)
	return &kagent.Session{ID: id}, nil
}

// A turn sends one message with an ID from the Discord message, waits for
// the task, returns the answer and deletes the session.
func TestKagentTurnAnswersAndDeletesItsSession(t *testing.T) {
	var sent kagent.Message
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/agents/factory-discord-agent/discord" || r.Header.Get("Authorization") != "Bearer kagent-token" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		var req struct {
			ID     string          `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		task := map[string]any{"id": "t1", "contextId": "ctx1", "status": map[string]any{"state": kagent.StateWorking}}
		if req.Method == "SendMessage" {
			var p struct {
				Message kagent.Message `json:"message"`
			}
			_ = json.Unmarshal(req.Params, &p)
			sent = p.Message
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"task": task}})
			return
		}
		task["status"] = map[string]any{"state": kagent.StateCompleted, "message": map[string]any{
			"messageId": "a1", "role": "ROLE_AGENT", "parts": []any{map[string]any{"text": "heron"}},
		}}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": task})
	}))
	defer srv.Close()
	tokenFile := t.TempDir() + "/token"
	if err := os.WriteFile(tokenFile, []byte("kagent-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	d := &deleter{}
	k := &Kagent{
		A2A:      &kagent.A2A{BaseURL: srv.URL, Tokens: &kagent.TokenSource{Path: tokenFile}},
		Sessions: d,
		Agent:    kagent.AgentRef{Namespace: "factory-discord-agent", Name: "discord"},
		Poll:     10 * time.Millisecond,
	}
	answer, err := k.Turn(context.Background(), "m1", "prompt")
	if err != nil || answer != "heron" {
		t.Fatalf("turn = %q, %v", answer, err)
	}
	if sent.MessageID != "discord-m1" || sent.Parts[0].Text != "prompt" {
		t.Errorf("sent %+v", sent)
	}
	if len(d.ids) != 1 || d.ids[0] != "ctx1" {
		t.Errorf("deleted sessions = %v", d.ids)
	}
}

// Every limit is required, so a missing value cannot leave spend unbounded.
func TestPolicyRequiresEveryLimit(t *testing.T) {
	full := `{"guilds":{"1":{}},"userLimit":{"count":5,"window":"10m"},"guildLimit":{"count":30,"window":"1h"},"globalLimit":{"count":200,"window":"24h"},"queueDepth":3}`
	c, err := ParsePolicy([]byte(full))
	if err != nil || c.UserLimit != (Limit{5, 10 * time.Minute}) || c.GlobalLimit.Window != 24*time.Hour || c.QueueDepth != 3 {
		t.Fatalf("policy = %+v, %v", c, err)
	}
	if _, ok := c.Guilds["1"]; !ok {
		t.Fatal("guild allowlist lost")
	}
	for _, bad := range []string{
		`{"userLimit":{"count":5,"window":"10m"},"guildLimit":{"count":30,"window":"1h"}}`,
		`{"userLimit":{"count":0,"window":"10m"},"guildLimit":{"count":30,"window":"1h"},"globalLimit":{"count":200,"window":"24h"}}`,
		`{"userLimit":{"count":5,"window":"soon"},"guildLimit":{"count":30,"window":"1h"},"globalLimit":{"count":200,"window":"24h"}}`,
	} {
		if _, err := ParsePolicy([]byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

// The bridge registers no slash commands, so start-up empties the list the
// old hub bot left: it reads the application ID, then PUTs an empty array.
func TestClearCommandsEmptiesTheApplicationsCommands(t *testing.T) {
	var calls []string
	var put string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		if r.Header.Get("Authorization") != "Bot tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodPut {
			b, _ := io.ReadAll(r.Body)
			put = strings.TrimSpace(string(b))
			_, _ = w.Write([]byte(`[]`))
			return
		}
		_, _ = w.Write([]byte(`{"id":"app1"}`))
	}))
	defer srv.Close()
	r := &REST{Base: srv.URL, Token: func() (string, error) { return "tok", nil }}
	if err := r.ClearCommands(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := "GET /oauth2/applications/@me;PUT /applications/app1/commands"
	if strings.Join(calls, ";") != want || put != "[]" {
		t.Fatalf("calls = %v, put body = %q; want %s with []", calls, put, want)
	}
}

type measuredAgent struct{}

func (measuredAgent) Turn(ctx context.Context, _, _ string) (string, error) {
	task := &kagent.Task{}
	err := json.Unmarshal([]byte(`{"status":{"state":"TASK_STATE_COMPLETED"},"history":[{"metadata":{"kagent.dev/a2a/usage":{"model":"reported-model","promptTokenCount":7,"candidatesTokenCount":3,"extra":"private"}}}]}`), task)
	if err != nil {
		return "", err
	}
	return awaitAnswer(ctx, nil, kagent.AgentRef{}, task, 0)
}

func TestDiscordTurnMetadata(t *testing.T) {
	b, _, _ := newBridge(&fakeAgent{})
	b.Agent = measuredAgent{}
	b.Places = openPlaces(guild, channel) // An unknown channel has a log line of its own.
	var logs strings.Builder
	b.Log = slog.New(slog.NewJSONHandler(&logs, nil))
	b.Turn(context.Background(), tagged("1", "private question"))
	lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], `"msg":"recalled"`) || strings.Contains(lines[0], "private question") {
		t.Fatalf("want the line of the recall, then the line of the turn: %q", lines)
	}
	var fields map[string]any
	if err := json.Unmarshal([]byte(lines[1]), &fields); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]any{"level": "INFO", "msg": "discord turn", "guild": guild, "channel": channel, "model": "reported-model", "outcome": "reply", "input_tokens": float64(7), "output_tokens": float64(3)} {
		if fields[key] != want {
			t.Errorf("%s = %v, want %v", key, fields[key], want)
		}
		delete(fields, key)
	}
	for _, key := range []string{"recall_ms", "agent_ms", "retain_ms", "reply_ms"} {
		if n, ok := fields[key].(float64); !ok || n < 0 {
			t.Errorf("%s = %v", key, fields[key])
		}
		delete(fields, key)
	}
	delete(fields, "time")
	if len(fields) != 0 {
		t.Fatalf("unexpected fields: %v", fields)
	}
}

func TestGatewayReconnect(t *testing.T) {
	for _, tc := range []struct {
		name   string
		code   websocket.StatusCode
		resume bool
	}{
		{"nonfatal", 4000, true},
		{"invalid sequence", 4007, false},
		{"expired session", 4009, false},
		{"invalid session", 0, false},
		{"missed ACK", 0, true},
		{"silent hello", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			timeout := 10 * time.Second
			if tc.name == "silent hello" {
				timeout = 40 * time.Second
			}
			ctx, cancel := context.WithTimeout(t.Context(), timeout)
			defer cancel()
			type peer struct {
				conn *websocket.Conn
				path string
			}
			peers := make(chan peer)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/gateway/bot" {
					_, _ = io.WriteString(w, `{"url":"ws://`+r.Host+`/gateway"}`)
					return
				}
				conn, err := websocket.Accept(w, r, nil)
				if err != nil {
					return
				}
				select {
				case peers <- peer{conn, r.URL.Path}:
				case <-ctx.Done():
					conn.CloseNow()
				}
			}))
			defer srv.Close()
			g := Gateway{
				REST: &REST{Base: srv.URL, Token: key}, Token: key, Log: slog.Default(),
				Dial: func(ctx context.Context, url string) (*websocket.Conn, error) {
					conn, _, err := websocket.Dial(ctx, url, nil)
					return conn, err
				},
			}
			done := make(chan error, 1)
			go func() { done <- g.Run(ctx) }()
			defer func() { cancel(); <-done }()
			accept := func(path string) *websocket.Conn {
				t.Helper()
				select {
				case p := <-peers:
					t.Cleanup(func() { p.conn.CloseNow() })
					if p.path != path {
						t.Fatalf("dialed %s, want %s", p.path, path)
					}
					return p.conn
				case <-ctx.Done():
					t.Fatalf("waiting for %s: %v", path, ctx.Err())
					return nil
				}
			}
			readOp := func(c *websocket.Conn, op int) json.RawMessage {
				t.Helper()
				p, err := read(ctx, c)
				if err != nil || p.Op != op {
					t.Fatalf("want opcode %d, got %+v, err %v", op, p, err)
				}
				return p.D
			}
			hello := func(c *websocket.Conn, interval int) {
				t.Helper()
				if err := write(ctx, c, opHello, map[string]int{"heartbeat_interval": interval}); err != nil {
					t.Fatal(err)
				}
			}
			first := accept("/gateway")
			if tc.name == "silent hello" {
				if _, _, err := first.Read(ctx); err == nil || ctx.Err() != nil {
					t.Fatalf("waiting for hello timeout: read %v, context %v", err, ctx.Err())
				}
			} else {
				interval := 60000
				if tc.name == "missed ACK" {
					interval = 100
				}
				hello(first, interval)
				readOp(first, opIdentify)
				ready := `{"op":0,"s":42,"t":"READY","d":{"session_id":"saved","resume_gateway_url":"` + strings.Replace(srv.URL, "http", "ws", 1) + `/resume"}}`
				if err := first.Write(ctx, websocket.MessageText, []byte(ready)); err != nil {
					t.Fatal(err)
				}
				switch tc.name {
				case "missed ACK":
					readOp(first, opHeartbeat)
					if _, _, err := first.Read(ctx); websocket.CloseStatus(err) != 4000 {
						t.Fatalf("missed ACK close = %v, want 4000", err)
					}
				case "invalid session":
					if err := write(ctx, first, opInvalid, false); err != nil {
						t.Fatal(err)
					}
				default:
					if err := first.Close(tc.code, "reconnect"); err != nil {
						t.Fatal(err)
					}
				}
			}
			if tc.resume {
				next := accept("/resume")
				hello(next, 60000)
				var d struct {
					SessionID string `json:"session_id"`
					Seq       int64  `json:"seq"`
				}
				if err := json.Unmarshal(readOp(next, opResume), &d); err != nil || d.SessionID != "saved" || d.Seq != 42 {
					t.Fatalf("resume = %+v, err %v", d, err)
				}
			} else {
				next := accept("/gateway")
				hello(next, 60000)
				readOp(next, opIdentify)
			}
		})
	}
}
