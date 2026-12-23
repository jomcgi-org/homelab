package syncer

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"nhooyr.io/websocket"
)

// T3ClientConfig configures a local T3 Code WebSocket RPC client.
type T3ClientConfig struct {
	// Origin is the HTTP(S) origin of the T3 Code server (e.g. http://127.0.0.1:3773).
	// When empty, each RPC calls DiscoverT3Origin, because T3 can restart on
	// another port.
	Origin string
	// T3Bin is the path to the local `t3` binary used to mint scoped bearer tokens
	// when neither TokenFile nor TokenCmd is configured.
	T3Bin string
	// TokenFile optionally reads a static bearer token from disk.
	TokenFile string
	// TokenCmd optionally runs a shell command printing a bearer token to stdout.
	TokenCmd string
	// TokenTTL controls how long an auto-minted `t3 auth session issue` token stays valid.
	TokenTTL time.Duration
	// HTTPClient optionally overrides the HTTP client used for ticket requests
	// and WebSocket handshakes.
	HTTPClient *http.Client
}

// ImportSessionInput matches T3 Code's AcpRegistryImportSessionInput contract.
type ImportSessionInput struct {
	InstanceID string `json:"instanceId"`
	ProjectID  string `json:"projectId"`
	SessionID  string `json:"sessionId"`
	Title      string `json:"title,omitempty"`
	UpdatedAt  string `json:"updatedAt,omitempty"`
	// Refresh asks a supporting T3 server to re-read an already-imported
	// run-less thread's native ACP history and append newly arrived messages.
	Refresh bool `json:"refresh,omitempty"`
}

// ImportSessionResult matches T3 Code's AcpRegistryImportSessionResult contract.
type ImportSessionResult struct {
	ThreadID      string `json:"threadId"`
	Imported      bool   `json:"imported"`
	AppendedCount int    `json:"appendedCount,omitempty"`
}

// ThreadGroup matches T3 Code's ThreadGroup contract for collapsible sidebar
// folders inside a project.
type ThreadGroup struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// ThreadModelSelection captures the modelSelection field on ThreadShell.
type ThreadModelSelection struct {
	InstanceID string `json:"instanceId"`
	Model      string `json:"model"`
}

// ThreadPullRequestRef captures an existing linked PR on ThreadShell.
type ThreadPullRequestRef struct {
	Host       string `json:"host"`
	Repository string `json:"repository"`
	Number     int    `json:"number"`
}

// ThreadIssueRef captures an existing linked issue on ThreadShell.
type ThreadIssueRef struct {
	Key string `json:"key"`
}

// ThreadShell captures the subset of T3 Code's OrchestrationV2ThreadShell
// needed to reconcile imported actor thread titles, settled state, models,
// tags, groups, and PR/issue links.
type ThreadShell struct {
	ID                     string                 `json:"id"`
	ProjectID              string                 `json:"projectId"`
	Title                  string                 `json:"title"`
	ProviderInstanceID     string                 `json:"providerInstanceId"`
	LatestRunID            *string                `json:"latestRunId"`
	ArchivedAt             *string                `json:"archivedAt"`
	SettledOverride        *string                `json:"settledOverride"`
	SettledAt              *string                `json:"settledAt"`
	ActiveProviderThreadID *string                `json:"activeProviderThreadId"`
	HistoryOrigin          string                 `json:"historyOrigin"`
	Group                  *ThreadGroup           `json:"group"`
	ModelSelection         *ThreadModelSelection  `json:"modelSelection"`
	PullRequests           []ThreadPullRequestRef `json:"pullRequests"`
	Issues                 []ThreadIssueRef       `json:"issues"`
	Tags                   []string               `json:"tags"`
}

// lacksHistory reports that T3 created the thread and did not load its session.
// Another import of the session loads it, until a run starts in the thread.
func (th ThreadShell) lacksHistory() bool {
	return th.HistoryOrigin != "v1_import" && th.LatestRunID == nil
}

// T3Importer imports native ACP sessions into a T3 Code project.
type T3Importer interface {
	ImportSession(ctx context.Context, input ImportSessionInput) (*ImportSessionResult, error)
}

// T3ThreadManager is an optional extension of T3Importer for listing existing
// threads in a project and reconciling their titles and settled/active state.
type T3ThreadManager interface {
	ListProjectThreads(ctx context.Context, projectID string) ([]ThreadShell, error)
	RenameThread(ctx context.Context, threadID, title string) error
	SetThreadSettled(ctx context.Context, threadID string, settled bool) error
}

// T3MultiProjectThreadManager lists threads across multiple T3 projects in one
// subscribeShell round-trip.
type T3MultiProjectThreadManager interface {
	T3ThreadManager
	ListProjectsThreads(ctx context.Context, projectIDs []string) ([]ThreadShell, error)
}

// T3ThreadEnricher is an optional extension of T3Importer for setting a
// thread's model selection, tags, and native PR/issue links.
type T3ThreadEnricher interface {
	SetThreadModel(ctx context.Context, threadID, instanceID, model string) error
	SetThreadTag(ctx context.Context, threadID, tag string, tagged bool) error
	LinkPullRequest(ctx context.Context, threadID, host, repo string, number int, prURL string) error
	LinkIssue(ctx context.Context, threadID, projectID, tracker, host, scope, key, issueURL, displayKey, title string) error
}

// T3ThreadGrouper is an optional extension of T3Importer for placing threads
// into collapsible sidebar groups (folders inside a project).
type T3ThreadGrouper interface {
	SetThreadGroup(ctx context.Context, threadID string, group *ThreadGroup) error
}

// importedSessionID returns the native ACP session ID behind a T3 thread of the
// given provider instance. T3 <= 0.1.9 puts it into the thread ID, T3 >= 0.1.15
// into activeProviderThreadId. A session that had an earlier thread gets
// provider-thread:reimport:<thread ID>:<that ID>, with both parts escaped.
func importedSessionID(th ThreadShell, instanceID string) (string, bool) {
	ids := []string{th.ID}
	if th.ActiveProviderThreadID != nil {
		id := *th.ActiveProviderThreadID
		if again, ok := strings.CutPrefix(id, "provider-thread:reimport:"); ok {
			_, id, _ = strings.Cut(again, ":")
			id, _ = url.PathUnescape(id)
		}
		ids = append(ids, strings.TrimPrefix(id, "provider-"))
	}
	prefix := fmt.Sprintf("thread:provider:acpRegistry:provider-instance:%s:native-thread:", strings.TrimSpace(instanceID))
	for _, id := range ids {
		if encoded, ok := strings.CutPrefix(id, prefix); ok {
			session, err := url.PathUnescape(encoded)
			return session, err == nil && session != ""
		}
	}
	return "", false
}

// T3RPCClient calls T3 Code's Effect RPC endpoints over WebSocket.
type T3RPCClient struct {
	origin     string // empty: DiscoverT3Origin
	t3Bin      string
	tokenFile  string
	tokenCmd   string
	tokenTTL   time.Duration
	httpClient *http.Client

	reqSeq atomic.Uint64

	tokenMu     sync.Mutex
	cachedToken string
	tokenExpiry time.Time
}

// NewT3RPCClient creates a T3 Code RPC client.
func NewT3RPCClient(cfg T3ClientConfig) (*T3RPCClient, error) {
	origin := strings.TrimRight(strings.TrimSpace(cfg.Origin), "/")
	if origin != "" {
		u, err := url.Parse(origin)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, fmt.Errorf("invalid T3 origin %q", origin)
		}
	}

	httpClient := cfg.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 15 * time.Second}
	}
	ttl := cfg.TokenTTL
	if ttl <= 0 {
		ttl = 30 * time.Minute
	}

	return &T3RPCClient{
		origin:     origin,
		t3Bin:      strings.TrimSpace(cfg.T3Bin),
		tokenFile:  strings.TrimSpace(cfg.TokenFile),
		tokenCmd:   strings.TrimSpace(cfg.TokenCmd),
		tokenTTL:   ttl,
		httpClient: httpClient,
	}, nil
}

// DiscoverT3Origin reads userdata/server-runtime.json in T3's data directory
// ($T3CODE_HOME or ~/.t3) if available, falling back to http://127.0.0.1:3773.
func DiscoverT3Origin() string {
	home := strings.TrimSpace(os.Getenv("T3CODE_HOME"))
	if home == "" {
		home = "~/.t3"
	}
	if path, ok := strings.CutPrefix(home, "~/"); ok { // T3 expands it too.
		user, _ := os.UserHomeDir()
		home = filepath.Join(user, path)
	}
	raw, err := os.ReadFile(filepath.Join(home, "userdata", "server-runtime.json"))
	if err == nil {
		var state struct {
			Origin string `json:"origin"`
			Port   int    `json:"port"`
		}
		if json.Unmarshal(raw, &state) == nil {
			if strings.TrimSpace(state.Origin) != "" {
				return strings.TrimRight(strings.TrimSpace(state.Origin), "/")
			}
			if state.Port > 0 {
				return fmt.Sprintf("http://127.0.0.1:%d", state.Port)
			}
		}
	}
	return "http://127.0.0.1:3773"
}

// ImportSession calls T3 Code's server.importAcpRegistrySession RPC.
func (c *T3RPCClient) ImportSession(ctx context.Context, input ImportSessionInput) (*ImportSessionResult, error) {
	raw, err := c.exchange(ctx, slowRPCLimit, "server.importAcpRegistrySession", input, nil)
	if err != nil {
		return nil, err
	}
	var out ImportSessionResult
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("decode importAcpRegistrySession result: %w", err)
	}
	if out.ThreadID == "" {
		return nil, errors.New("importAcpRegistrySession answered without a thread")
	}
	return &out, nil
}

// RefreshProviders triggers server.refreshProviders on the local T3 server,
// invalidating cached ACP model and slash-command probes so newly discovered
// agents appear immediately in the model picker.
func (c *T3RPCClient) RefreshProviders(ctx context.Context, instanceID string) error {
	payload := map[string]any{
		"refreshModels": true,
		"fresh":         true,
	}
	if strings.TrimSpace(instanceID) != "" {
		payload["instanceId"] = strings.TrimSpace(instanceID)
	}
	_, err := c.exchange(ctx, slowRPCLimit, "server.refreshProviders", payload, nil)
	return err
}

// ListProjectThreads fetches all non-archived thread shells in one target
// project from T3 Code's orchestration.subscribeShell initial snapshot.
func (c *T3RPCClient) ListProjectThreads(ctx context.Context, projectID string) ([]ThreadShell, error) {
	return c.ListProjectsThreads(ctx, []string{projectID})
}

// ListProjectsThreads fetches all non-archived thread shells across the given
// projectIDs in one orchestration.subscribeShell round-trip.
func (c *T3RPCClient) ListProjectsThreads(ctx context.Context, projectIDs []string) ([]ThreadShell, error) {
	wantProjects := make(map[string]struct{}, len(projectIDs))
	for _, pid := range projectIDs {
		if trimmed := strings.TrimSpace(pid); trimmed != "" {
			wantProjects[trimmed] = struct{}{}
		}
	}
	if len(wantProjects) == 0 {
		return nil, nil
	}

	var threads []ThreadShell
	listed := false
	_, err := c.exchange(ctx, rpcLimit, "orchestration.subscribeShell", map[string]any{
		"omitIdleSubagents": true,
		"omitOlderSettled":  false,
	}, func(value json.RawMessage) (bool, error) {
		var item struct {
			Kind     string `json:"kind"`
			Snapshot struct {
				Threads []ThreadShell `json:"threads"`
			} `json:"snapshot"`
		}
		if err := json.Unmarshal(value, &item); err != nil {
			return false, fmt.Errorf("decode thread list: %w", err)
		}
		if item.Kind != "snapshot" {
			return false, nil
		}
		if item.Snapshot.Threads == nil {
			return false, errors.New("the snapshot has no thread list")
		}
		for _, th := range item.Snapshot.Threads {
			if _, ok := wantProjects[th.ProjectID]; ok && th.ArchivedAt == nil {
				threads = append(threads, th)
			}
		}
		listed = true
		return true, nil
	})
	if err == nil && !listed {
		err = errors.New("T3 RPC orchestration.subscribeShell ended without a snapshot")
	}
	return threads, err
}

// RenameThread updates an existing thread's title via orchestration.dispatchCommand.
func (c *T3RPCClient) RenameThread(ctx context.Context, threadID, title string) error {
	_, err := c.Call(ctx, "orchestration.dispatchCommand", map[string]any{
		"type":      "thread.metadata.update",
		"commandId": newCommandID(),
		"threadId":  threadID,
		"title":     title,
	})
	return err
}

// SetThreadSettled marks an existing thread as settled (inactive/done) or active
// via orchestration.dispatchCommand.
func (c *T3RPCClient) SetThreadSettled(ctx context.Context, threadID string, settled bool) error {
	if settled {
		_, err := c.Call(ctx, "orchestration.dispatchCommand", map[string]any{
			"type":      "thread.settle",
			"commandId": newCommandID(),
			"threadId":  threadID,
		})
		return err
	}
	_, err := c.Call(ctx, "orchestration.dispatchCommand", map[string]any{
		"type":      "thread.unsettle",
		"commandId": newCommandID(),
		"threadId":  threadID,
		"reason":    "user",
	})
	return err
}

// SetThreadModel sets a thread's active model selection (e.g. actual kagent agentId).
func (c *T3RPCClient) SetThreadModel(ctx context.Context, threadID, instanceID, model string) error {
	_, err := c.Call(ctx, "orchestration.dispatchCommand", map[string]any{
		"type":      "thread.model-selection.set",
		"commandId": newCommandID(),
		"threadId":  threadID,
		"modelSelection": map[string]any{
			"instanceId": instanceID,
			"model":      model,
		},
	})
	return err
}

// SetThreadTag adds or removes a single-line tag on a thread.
func (c *T3RPCClient) SetThreadTag(ctx context.Context, threadID, tag string, tagged bool) error {
	_, err := c.Call(ctx, "orchestration.dispatchCommand", map[string]any{
		"type":      "thread.tag.set",
		"commandId": newCommandID(),
		"threadId":  threadID,
		"tag":       tag,
		"tagged":    tagged,
	})
	return err
}

// LinkPullRequest attaches a GitHub/GitLab pull request link to a thread.
func (c *T3RPCClient) LinkPullRequest(ctx context.Context, threadID, host, repo string, number int, prURL string) error {
	_, err := c.Call(ctx, "orchestration.dispatchCommand", map[string]any{
		"type":       "thread.pull-request.link",
		"commandId":  newCommandID(),
		"threadId":   threadID,
		"host":       host,
		"repository": repo,
		"number":     number,
		"url":        prURL,
		"source":     "agent",
	})
	return err
}

// LinkIssue attaches a tracker issue link (e.g. itsaplan HOME-1963) to a thread.
func (c *T3RPCClient) LinkIssue(ctx context.Context, threadID, projectID, tracker, host, scope, key, issueURL, displayKey, title string) error {
	if strings.TrimSpace(title) == "" {
		title = displayKey
	}
	_, err := c.Call(ctx, "orchestration.dispatchCommand", map[string]any{
		"type":       "thread.issue.link",
		"commandId":  newCommandID(),
		"threadId":   threadID,
		"tracker":    tracker,
		"host":       host,
		"scope":      scope,
		"key":        key,
		"projectId":  projectID,
		"url":        issueURL,
		"displayKey": displayKey,
		"title":      title,
		"source":     "agent",
	})
	return err
}

// SetThreadGroup places a thread into a collapsible sidebar group (or clears it when nil).
func (c *T3RPCClient) SetThreadGroup(ctx context.Context, threadID string, group *ThreadGroup) error {
	var payloadGroup any
	if group != nil {
		payloadGroup = map[string]any{
			"id":   group.ID,
			"name": group.Name,
		}
	}
	_, err := c.Call(ctx, "orchestration.dispatchCommand", map[string]any{
		"type":      "thread.group.set",
		"commandId": newCommandID(),
		"threadId":  threadID,
		"group":     payloadGroup,
	})
	return err
}

// DeleteThread deletes a thread via orchestration.dispatchCommand.
func (c *T3RPCClient) DeleteThread(ctx context.Context, threadID string) error {
	_, err := c.Call(ctx, "orchestration.dispatchCommand", map[string]any{
		"type":      "thread.delete",
		"commandId": newCommandID(),
		"threadId":  threadID,
	})
	return err
}

func (c *T3RPCClient) dialRPC(ctx context.Context) (*websocket.Conn, error) {
	origin := c.origin
	if origin == "" {
		origin = DiscoverT3Origin()
	}
	token, err := c.getBearerToken(ctx)
	if err != nil {
		return nil, err
	}

	wsURL, headers, err := c.resolveWebSocketTarget(ctx, origin, token)
	if err != nil {
		// If a cached token was rejected, clear it and retry once.
		if errors.Is(err, errUnauthorized) {
			c.invalidateCachedToken()
			token, err = c.getBearerToken(ctx)
			if err != nil {
				return nil, err
			}
			wsURL, headers, err = c.resolveWebSocketTarget(ctx, origin, token)
		}
		if err != nil {
			return nil, err
		}
	}

	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPClient: c.httpClient,
		HTTPHeader: headers,
	})
	if err != nil {
		// The text of a *url.Error has the whole URL, with the ticket.
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		return nil, fmt.Errorf("dial T3 websocket %s: %w", sanitizeWSURL(wsURL), err)
	}
	conn.SetReadLimit(frameLimit)
	return conn, nil
}

const (
	rpcLimit = 30 * time.Second
	// slowRPCLimit is for imports: T3 reads a session's history for up to 2 minutes.
	slowRPCLimit = 3 * time.Minute
	// frameLimit has room for a list of about 250,000 threads.
	frameLimit = 256 << 20
)

// Call opens an authenticated WebSocket connection to T3 Code, executes one
// Effect RPC request, and returns the raw JSON success value.
func (c *T3RPCClient) Call(ctx context.Context, tag string, payload any) (json.RawMessage, error) {
	return c.exchange(ctx, rpcLimit, tag, payload, nil)
}

// exchange is Call with a time limit. For a stream, onValue gets each value and
// ends the exchange when it returns true.
func (c *T3RPCClient) exchange(ctx context.Context, limit time.Duration, tag string, payload any, onValue func(json.RawMessage) (bool, error)) (json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	conn, err := c.dialRPC(ctx)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = conn.Close(websocket.StatusNormalClosure, "done")
	}()

	reqID := strconv.FormatUint(c.reqSeq.Add(1), 10)
	reqFrame := map[string]any{
		"_tag":    "Request",
		"id":      reqID,
		"tag":     tag,
		"payload": payload,
		"headers": []any{},
	}
	encoded, err := json.Marshal(reqFrame)
	if err != nil {
		return nil, fmt.Errorf("marshal RPC request %s: %w", tag, err)
	}

	if err := conn.Write(ctx, websocket.MessageText, encoded); err != nil {
		return nil, fmt.Errorf("write RPC request %s: %w", tag, err)
	}

	value, err := readAnswer(reqID, onValue, func() ([]byte, error) {
		_, data, err := conn.Read(ctx)
		return data, err
	})
	if err != nil {
		if ctx.Err() != nil {
			err = ctx.Err() // Read can report only that the connection closed.
		}
		return nil, fmt.Errorf("T3 RPC %s failed: %w", tag, err)
	}
	return value, nil
}

// readAnswer reads frames until the request ends. A frame that it cannot decode
// can hold the answer, so the request fails there.
func readAnswer(reqID string, onValue func(json.RawMessage) (bool, error), read func() ([]byte, error)) (json.RawMessage, error) {
	for {
		data, err := read()
		if err != nil {
			return nil, err
		}
		msgs, err := decodeRPCMessages(data)
		if err != nil {
			return nil, fmt.Errorf("decode frame: %w", err)
		}
		for _, msg := range msgs {
			switch {
			case msg.Tag == "Defect" || msg.Tag == "ClientProtocolError":
				// These frames name no request. T3 gives up the connection.
				return nil, errors.New(compactError(data))
			case msg.RequestID != reqID:
				continue
			case msg.Tag == "Chunk" && onValue != nil:
				for _, value := range msg.Values {
					if done, err := onValue(value); done || err != nil {
						return nil, err
					}
				}
			case msg.Tag == "Exit" && msg.Exit.Tag != "Success":
				return nil, errors.New(compactError(msg.Exit.Cause))
			case msg.Tag == "Exit":
				return msg.Exit.Value, nil
			}
		}
	}
}

func newCommandID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("cmd-%d", time.Now().UnixNano())
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

var errUnauthorized = errors.New("unauthorized")

func (c *T3RPCClient) resolveWebSocketTarget(ctx context.Context, origin, token string) (string, http.Header, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+"/api/auth/websocket-ticket/rpc", bytes.NewReader([]byte("{}")))
	if err != nil {
		return "", nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", nil, fmt.Errorf("request T3 websocket ticket: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return "", nil, fmt.Errorf("%w: HTTP %d from websocket-ticket endpoint", errUnauthorized, resp.StatusCode)
	}

	wsBase, err := httpToWSURL(origin + "/ws")
	if err != nil {
		return "", nil, err
	}

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		var ticketResp struct {
			Ticket string `json:"ticket"`
		}
		if err := json.Unmarshal(body, &ticketResp); err == nil && strings.TrimSpace(ticketResp.Ticket) != "" {
			u, _ := url.Parse(wsBase)
			q := u.Query()
			q.Set("wsTicket", strings.TrimSpace(ticketResp.Ticket))
			q.Set("orchestrationProtocol", "2")
			q.Set("clientSurface", "cli")
			u.RawQuery = q.Encode()
			hdr := http.Header{}
			hdr.Set("x-t3-orchestration-protocol", "2")
			return u.String(), hdr, nil
		}
	}

	// Fallback: direct bearer header (for servers or test mocks without ticket endpoint).
	u, _ := url.Parse(wsBase)
	q := u.Query()
	q.Set("orchestrationProtocol", "2")
	q.Set("clientSurface", "cli")
	u.RawQuery = q.Encode()
	hdr := http.Header{}
	hdr.Set("Authorization", "Bearer "+token)
	hdr.Set("x-t3-orchestration-protocol", "2")
	return u.String(), hdr, nil
}

func (c *T3RPCClient) getBearerToken(ctx context.Context) (string, error) {
	if c.tokenFile != "" {
		raw, err := os.ReadFile(c.tokenFile)
		if err != nil {
			return "", fmt.Errorf("read T3 token file %q: %w", c.tokenFile, err)
		}
		tok := strings.TrimSpace(string(raw))
		if tok == "" {
			return "", fmt.Errorf("T3 token file %q is empty", c.tokenFile)
		}
		return tok, nil
	}

	if envTok := strings.TrimSpace(os.Getenv("T3_AUTH_TOKEN")); envTok != "" && c.tokenCmd == "" {
		return envTok, nil
	}

	c.tokenMu.Lock()
	if c.cachedToken != "" && time.Now().Add(2*time.Minute).Before(c.tokenExpiry) {
		tok := c.cachedToken
		c.tokenMu.Unlock()
		return tok, nil
	}
	c.tokenMu.Unlock()

	var (
		tok string
		err error
	)
	if c.tokenCmd != "" {
		tok, err = runTokenCommand(ctx, c.tokenCmd)
	} else {
		tok, err = c.mintLocalSessionToken(ctx)
	}
	if err != nil {
		return "", err
	}

	c.tokenMu.Lock()
	c.cachedToken = tok
	c.tokenExpiry = time.Now().Add(c.tokenTTL)
	c.tokenMu.Unlock()
	return tok, nil
}

func (c *T3RPCClient) invalidateCachedToken() {
	c.tokenMu.Lock()
	c.cachedToken = ""
	c.tokenExpiry = time.Time{}
	c.tokenMu.Unlock()
}

func (c *T3RPCClient) mintLocalSessionToken(ctx context.Context) (string, error) {
	t3Bin := c.resolveT3Bin()
	ttlArg := fmt.Sprintf("%dm", int(c.tokenTTL.Minutes()))
	if c.tokenTTL < time.Minute {
		ttlArg = "5m"
	}
	token, err := runToken(
		ctx,
		t3Bin,
		"auth", "session", "issue",
		"--scope", "orchestration:read",
		"--scope", "orchestration:operate",
		"--scope", "providers:manage",
		"--ttl", ttlArg,
		"--label", "t3-ate-sync",
		"--token-only",
	)
	if err != nil {
		return "", fmt.Errorf("mint T3 session token via %q: %w", t3Bin, err)
	}
	return token, nil
}

func (c *T3RPCClient) resolveT3Bin() string {
	if c.t3Bin != "" {
		return c.t3Bin
	}
	if p, err := exec.LookPath("t3"); err == nil {
		return p
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		candidate := filepath.Join(home, ".local", "bin", "t3")
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	return "t3"
}

func runTokenCommand(ctx context.Context, command string) (string, error) {
	token, err := runToken(ctx, "sh", "-c", command)
	if err != nil {
		return "", fmt.Errorf("t3 token command failed: %w", err)
	}
	return token, nil
}

// runToken returns the token that a command prints. A command that hangs ends
// after 15 seconds, with its process group.
func runToken(ctx context.Context, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	// A child, such as an agent, can keep the output open after the command.
	cmd.WaitDelay = time.Second
	err := cmd.Run()
	if ctx.Err() != nil {
		err = ctx.Err() // Run reports only the signal.
	}
	if err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		return "", fmt.Errorf("%w (%s)", err, strings.TrimSpace(stderr.String()))
	}
	token := strings.TrimSpace(stdout.String())
	if token == "" {
		return "", errors.New("no token in the output")
	}
	return token, nil
}

type rpcServerMessage struct {
	Tag       string            `json:"_tag"`
	RequestID string            `json:"requestId"`
	Exit      rpcExitEnvelope   `json:"exit"`
	Values    []json.RawMessage `json:"values"`
}

type rpcExitEnvelope struct {
	Tag   string          `json:"_tag"`
	Value json.RawMessage `json:"value"`
	Cause json.RawMessage `json:"cause"`
}

func decodeRPCMessages(raw []byte) ([]rpcServerMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, errors.New("empty frame")
	}
	if trimmed[0] == '[' {
		var list []rpcServerMessage
		if err := json.Unmarshal(trimmed, &list); err != nil {
			return nil, err
		}
		return list, nil
	}
	var single rpcServerMessage
	if err := json.Unmarshal(trimmed, &single); err != nil {
		return nil, err
	}
	return []rpcServerMessage{single}, nil
}

func httpToWSURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	switch u.Scheme {
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	case "ws", "wss":
	default:
		return "", fmt.Errorf("unsupported scheme %q", u.Scheme)
	}
	return u.String(), nil
}

func sanitizeWSURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	if u.RawQuery != "" {
		u.RawQuery = "redacted"
	}
	return u.String()
}

func compactError(raw json.RawMessage) string {
	if len(raw) == 0 {
		return "unknown error"
	}
	s := strings.TrimSpace(string(raw))
	if len(s) > 400 {
		return s[:400] + "..."
	}
	return s
}
