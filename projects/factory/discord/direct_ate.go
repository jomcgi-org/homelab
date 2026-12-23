package discord

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/jomcgi/homelab/projects/bosun/stream"
	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
	"github.com/jomcgi/homelab/projects/factory/run/ateapi"
)

const (
	atePreviewHeader          = "ate-preview-allowed"
	ateRoundRobinConfig       = `{"loadBalancingConfig": [{"round_robin":{}}]}`
	defaultArtifactsAud       = "factory-artifacts"
	defaultBrokerAud          = "factory-broker"
	defaultDirectATETimeout   = 5 * time.Minute
	defaultResumeColdStartMax = 90 * time.Second
	defaultResumeRetryBackoff = 2 * time.Second
	defaultStreamRetries      = 3
	maxArtifactsRespBytes     = 64 * 1024
)

// ATEConfig holds the connection settings for Substrate's ate-api-server.
type ATEConfig struct {
	Endpoint   string
	ServerName string
	CAFile     string
	TokenFile  string
}

type rotatingCA struct {
	path string
	now  func() time.Time

	mu    sync.Mutex
	mtime time.Time
	size  int64
	pool  *x509.CertPool
	ok    bool
}

func (c *rotatingCA) load() (*x509.CertPool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	info, err := os.Stat(c.path)
	if err != nil {
		return nil, err
	}
	if c.ok && info.ModTime().Equal(c.mtime) && info.Size() == c.size {
		return c.pool, nil
	}
	raw, err := os.ReadFile(c.path)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(raw) {
		return nil, fmt.Errorf("%s: no certificate in trust bundle", c.path)
	}
	c.pool, c.mtime, c.size, c.ok = pool, info.ModTime(), info.Size(), true
	return pool, nil
}

func (c *rotatingCA) tlsConfig(serverName string) *tls.Config {
	nowFn := c.now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &tls.Config{
		MinVersion: tls.VersionTLS12,
		ServerName: serverName,
		// Verification runs in VerifyConnection against the rotating CA file.
		InsecureSkipVerify: true, //nolint:gosec // verified in VerifyConnection
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("ate: server sent no certificate")
			}
			pool, err := c.load()
			if err != nil {
				return fmt.Errorf("ate: load trust bundle: %w", err)
			}
			inter := x509.NewCertPool()
			for _, cert := range cs.PeerCertificates[1:] {
				inter.AddCert(cert)
			}
			_, err = cs.PeerCertificates[0].Verify(x509.VerifyOptions{
				DNSName:       serverName,
				Roots:         pool,
				Intermediates: inter,
				CurrentTime:   nowFn(),
				KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
			})
			return err
		},
	}
}

type ateBearerFile struct{ path string }

func (b ateBearerFile) GetRequestMetadata(_ context.Context, _ ...string) (map[string]string, error) {
	raw, err := os.ReadFile(b.path)
	if err != nil {
		return nil, fmt.Errorf("ate: read bearer token %q: %w", b.path, err)
	}
	token := strings.TrimSpace(string(raw))
	if token == "" {
		return nil, fmt.Errorf("ate: bearer token %q is empty", b.path)
	}
	return map[string]string{"authorization": "Bearer " + token}, nil
}

func (b ateBearerFile) RequireTransportSecurity() bool { return true }

func atePreviewInterceptor(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
	return invoker(metadata.AppendToOutgoingContext(ctx, atePreviewHeader, "true"), method, req, reply, cc, opts...)
}

// DialATE dials Substrate's ate-api-server using a rotating CA bundle, projected
// ServiceAccount bearer auth, round-robin load balancing, and the preview header.
// The CA file is loaded lazily on TLS handshakes so startup succeeds even while
// an optional ClusterTrustBundle projection is still settling.
func DialATE(cfg ATEConfig) (*grpc.ClientConn, error) {
	if strings.TrimSpace(cfg.Endpoint) == "" {
		return nil, errors.New("ATE_ENDPOINT is not set")
	}
	if strings.TrimSpace(cfg.ServerName) == "" {
		return nil, errors.New("ATE_SERVER_NAME is not set")
	}
	if strings.TrimSpace(cfg.CAFile) == "" {
		return nil, errors.New("ATE_CA_FILE is not set")
	}
	if strings.TrimSpace(cfg.TokenFile) == "" {
		return nil, errors.New("ATE_TOKEN_FILE is not set")
	}
	ca := &rotatingCA{path: cfg.CAFile}
	return grpc.NewClient(
		cfg.Endpoint,
		grpc.WithTransportCredentials(credentials.NewTLS(ca.tlsConfig(cfg.ServerName))),
		grpc.WithPerRPCCredentials(ateBearerFile{path: cfg.TokenFile}),
		grpc.WithDefaultServiceConfig(ateRoundRobinConfig),
		grpc.WithChainUnaryInterceptor(atePreviewInterceptor),
	)
}

// DirectATERunner runs Discord bridge turns on a direct Agent Substrate
// WorkerPool via ateapi.ControlClient and streams incremental turn events from
// factory-artifacts using projects/bosun/stream.
//
// It satisfies OperatorAgent, SessionAgent, and SessionFinder; Stateless()
// returns an Agent adapter for one-shot stateless turns.
type DirectATERunner struct {
	Pool DirectAtePool
	// MCPServers names the cluster MCP servers that this runner's actors may
	// call. Only wireServerAgents sets it, from Pool.MCPServersFor.
	MCPServers         []string
	Template           string
	ATEClient          ateapi.ControlClient
	Stream             *stream.Client
	ArtifactsURL       string
	ArtifactsTokenFile string
	ArtifactsActorHost string
	ArtifactsAudience  string
	BrokerActorHost    string
	ClusterDomain      string
	HTTPClient         *http.Client
	Timeout            time.Duration
	ResumeTimeout      time.Duration
	ResumeRetryBackoff time.Duration
	StreamRetries      int
	RetryBackoff       time.Duration
	SessionPrefix      string
	Log                *slog.Logger

	mu    sync.Mutex
	known map[string]string
	gen   map[string]int
}

type directATEStateless struct {
	r *DirectATERunner
}

func (s directATEStateless) Turn(ctx context.Context, messageID, prompt string) (string, error) {
	return s.r.runTurn(ctx, "", messageID, prompt, nil)
}

// Stateless returns an Agent that executes each turn without persistent session state.
func (r *DirectATERunner) Stateless() Agent {
	return directATEStateless{r: r}
}

// Session returns a deterministic session identifier for key and reports whether
// this process has seen key before.
func (r *DirectATERunner) Session(_ context.Context, key string) (OperatorSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.known == nil {
		r.known = map[string]string{}
	}
	if ctxID, ok := r.known[key]; ok {
		return OperatorSession{ContextID: ctxID, Fresh: false}, nil
	}
	ctxID := r.sessionID(key, r.gen[key])
	r.known[key] = ctxID
	return OperatorSession{ContextID: ctxID, Fresh: true}, nil
}

// Forget removes key from the cached session map so its next turn starts fresh.
func (r *DirectATERunner) Forget(key string) {
	r.mu.Lock()
	delete(r.known, key)
	r.mu.Unlock()
}

// Turn runs a turn in key's persistent direct-ATE session and streams incremental
// output to any progress callback attached to ctx.
func (r *DirectATERunner) Turn(ctx context.Context, key, messageID, prompt string, images ...TurnImage) (string, error) {
	s, err := r.Session(ctx, key)
	if err != nil {
		return "", err
	}
	answer, err := r.runTurn(ctx, s.ContextID, messageID, prompt, images)
	if ContentBlocked(err) {
		r.advanceGeneration(key)
	}
	return answer, err
}

func (r *DirectATERunner) advanceGeneration(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.gen == nil {
		r.gen = map[string]int{}
	}
	r.gen[key]++
	delete(r.known, key)
}

func (r *DirectATERunner) sessionID(key string, gen int) string {
	prefix := strings.TrimSpace(r.SessionPrefix)
	if prefix == "" {
		prefix = strings.TrimSpace(r.Pool.Pool)
	}
	if prefix == "" {
		prefix = "bosun"
	}
	if gen <= 0 {
		return fmt.Sprintf("bosun-%s-%s", prefix, key)
	}
	return fmt.Sprintf("bosun-%s-%s-g%d", prefix, key, gen)
}

func (r *DirectATERunner) templateName() string {
	if t := strings.TrimSpace(r.Template); t != "" {
		return t
	}
	return strings.TrimSpace(r.Pool.Pool)
}

func (r *DirectATERunner) artifactsURL() string {
	if u := strings.TrimRight(strings.TrimSpace(r.ArtifactsURL), "/"); u != "" {
		return u
	}
	if r.Stream != nil {
		return strings.TrimRight(strings.TrimSpace(r.Stream.BaseURL), "/")
	}
	return ""
}

func (r *DirectATERunner) artifactsTokenFile() string {
	if p := strings.TrimSpace(r.ArtifactsTokenFile); p != "" {
		return p
	}
	if r.Stream != nil {
		return strings.TrimSpace(r.Stream.TokenFile)
	}
	return ""
}

func (r *DirectATERunner) artifactsActorHost() string {
	if h := strings.TrimSpace(r.ArtifactsActorHost); h != "" {
		return h
	}
	u, err := url.Parse(r.artifactsURL())
	if err != nil {
		return ""
	}
	return u.Hostname()
}

func (r *DirectATERunner) brokerActorHost() string {
	if h := strings.TrimSpace(r.BrokerActorHost); h != "" {
		return h
	}
	if h := strings.TrimSpace(os.Getenv("BROKER_ACTOR_HOST")); h != "" {
		return h
	}
	// Derive factory-broker.<ns>.svc from artifacts host when it follows
	// <service>.<namespace>.svc[.domain], matching Bosun actor templates.
	parts := strings.Split(strings.TrimSuffix(r.artifactsActorHost(), "."), ".")
	if len(parts) >= 3 && parts[2] == "svc" && parts[1] != "" {
		return "factory-broker." + parts[1] + ".svc"
	}
	return ""
}

func (r *DirectATERunner) clusterDomain() string {
	if d := strings.Trim(strings.TrimSpace(r.ClusterDomain), "."); d != "" {
		return d
	}
	if d := strings.Trim(strings.TrimSpace(os.Getenv("CLUSTER_DOMAIN")), "."); d != "" {
		return d
	}
	if raw, err := os.ReadFile("/etc/resolv.conf"); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			fields := strings.Fields(line)
			if len(fields) < 2 || fields[0] != "search" {
				continue
			}
			for _, dom := range fields[1:] {
				dom = strings.Trim(dom, ".")
				if idx := strings.Index(dom, "svc."); idx == 0 && len(dom) > 4 {
					return dom[4:]
				}
				if idx := strings.Index(dom, ".svc."); idx >= 0 && len(dom) > idx+5 {
					return dom[idx+5:]
				}
			}
		}
	}
	return "cluster.local"
}

// expandClusterHosts returns the FQDN (when host ends in ".svc") alongside the
// original hostname so Substrate's atenet-egress matches both short and FQDN
// actor requests (e.g. Bosun templates using ${CLUSTER_DOMAIN}).
func expandClusterHosts(host, clusterDomain string) []string {
	h := strings.TrimSuffix(strings.TrimSpace(host), ".")
	if h == "" {
		return nil
	}
	if strings.HasSuffix(h, ".svc") && clusterDomain != "" {
		fqdn := h + "." + clusterDomain
		return []string{fqdn, h}
	}
	return []string{h}
}

func (r *DirectATERunner) artifactsAudience() string {
	if a := strings.TrimSpace(r.ArtifactsAudience); a != "" {
		return a
	}
	return defaultArtifactsAud
}

func (r *DirectATERunner) httpClient() *http.Client {
	if r.HTTPClient != nil {
		return r.HTTPClient
	}
	return &http.Client{Timeout: 30 * time.Second}
}

func directATETurnID(pool, messageID string) string {
	cleanPool := sanitizeIDPart(pool)
	if cleanPool == "" {
		cleanPool = "bosun"
	}
	cleanMsg := sanitizeIDPart(messageID)
	if cleanMsg == "" {
		cleanMsg = fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return "bosun-" + cleanPool + "-" + cleanMsg
}

func directATEActorName(turnID string) string {
	sum := sha256.Sum256([]byte(turnID))
	return "bosun-" + hex.EncodeToString(sum[:8])
}

func sanitizeIDPart(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	return strings.Trim(b.String(), "-_")
}

type directATEReserveRequest struct {
	TurnID        string               `json:"turn_id"`
	WorkflowID    string               `json:"workflow_id"`
	TurnSeq       int                  `json:"turn_seq"`
	Atespace      string               `json:"atespace"`
	PoolNamespace string               `json:"pool_namespace"`
	PoolName      string               `json:"pool_name"`
	ActorName     string               `json:"actor_name"`
	Generation    int64                `json:"generation"`
	Role          string               `json:"role"`
	OutputPrefix  string               `json:"output_prefix"`
	Assignment    *directATEAssignment `json:"assignment,omitempty"`
}

type directATEAssignment struct {
	Prompt      string            `json:"prompt,omitempty"`
	SessionID   string            `json:"session_id,omitempty"`
	Interactive bool              `json:"interactive,omitempty"`
	Env         map[string]string `json:"env,omitempty"`
}

func (r *DirectATERunner) runTurn(ctx context.Context, sessionID, messageID, prompt string, images []TurnImage) (string, error) {
	if r.ATEClient == nil {
		return "", errors.New("discord: direct-ATE client is not configured")
	}
	if r.Stream == nil {
		return "", errors.New("discord: direct-ATE stream client is not configured")
	}
	atespace := strings.TrimSpace(r.Pool.Atespace)
	poolName := strings.TrimSpace(r.Pool.Pool)
	if atespace == "" || poolName == "" {
		return "", errors.New("discord: direct-ATE pool atespace and name are required")
	}
	timeout := r.Timeout
	if timeout <= 0 {
		timeout = defaultDirectATETimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	turnID := directATETurnID(poolName, messageID)
	actorName := directATEActorName(turnID)
	workflowID := sessionID
	if workflowID == "" {
		workflowID = turnID
	}

	var assignEnv map[string]string
	if r.Pool.HermesCheckpoint {
		assignEnv = map[string]string{"BOSUN_HERMES_CHECKPOINT": "true"}
	}
	role := strings.TrimSpace(r.Pool.Class)
	if role == "" {
		role = "interactive"
	}

	if err := r.reserveGrant(ctx, directATEReserveRequest{
		TurnID:        turnID,
		WorkflowID:    workflowID,
		TurnSeq:       1,
		Atespace:      atespace,
		PoolNamespace: atespace,
		PoolName:      poolName,
		ActorName:     actorName,
		Generation:    1,
		Role:          role,
		OutputPrefix:  "turns/" + turnID,
		Assignment: &directATEAssignment{
			Prompt:      prompt,
			SessionID:   sessionID,
			Interactive: true,
			Env:         assignEnv,
		},
	}); err != nil {
		return "", err
	}

	completed := false
	defer func() {
		if !completed {
			r.revokeGrantBestEffort(turnID, "turn_incomplete")
		}
	}()

	for i, img := range images {
		if err := r.putInput(ctx, turnID, fmt.Sprintf("image-%d", i), img.MediaType, img.Data); err != nil {
			return "", err
		}
	}

	ateCtx := metadata.AppendToOutgoingContext(ctx, atePreviewHeader, "true")
	actor, err := r.ATEClient.CreateActor(ateCtx, &ateapi.CreateActorRequest{
		Actor: &ateapi.Actor{
			Metadata: &ateapi.ResourceMetadata{
				Atespace: atespace,
				Name:     actorName,
			},
			ActorTemplate: &ateapi.ObjectRef{
				Atespace: atespace,
				Name:     r.templateName(),
			},
		},
	})
	if status.Code(err) == codes.AlreadyExists {
		actor, err = r.ATEClient.GetActor(ateCtx, &ateapi.GetActorRequest{
			Actor: &ateapi.ObjectRef{
				Atespace: atespace,
				Name:     actorName,
			},
		})
	}
	if err != nil {
		return "", fmt.Errorf("discord: create actor %s/%s: %w", atespace, actorName, err)
	}
	actorUID := strings.TrimSpace(actor.GetMetadata().GetUid())
	if actorUID == "" {
		return "", fmt.Errorf("discord: create actor %s/%s returned empty uid", atespace, actorName)
	}
	defer r.deleteActorBestEffort(atespace, actorName, actorUID)

	if err := r.ensureActorEgressPolicy(ateCtx, atespace, actorName); err != nil {
		return "", err
	}
	if err := r.activateGrant(ctx, turnID, actorName, actorUID); err != nil {
		return "", err
	}
	if err := r.resumeActorWithRetry(ateCtx, atespace, actorName); err != nil {
		return "", err
	}

	answer, err := r.consumeTurnStream(ctx, atespace, actorName, turnID)
	if err != nil {
		return "", err
	}
	completed = true
	return answer, nil
}

func (r *DirectATERunner) resumeActorWithRetry(ateCtx context.Context, atespace, actorName string) error {
	maxWait := r.ResumeTimeout
	if maxWait <= 0 {
		maxWait = defaultResumeColdStartMax
	}
	backoff := r.ResumeRetryBackoff
	if backoff <= 0 {
		backoff = defaultResumeRetryBackoff
	}
	maxBackoff := 5 * time.Second
	if backoff > maxBackoff {
		maxBackoff = backoff
	}
	deadline := time.Now().Add(maxWait)
	for attempt := 1; ; attempt++ {
		_, err := r.ATEClient.ResumeActor(ateCtx, &ateapi.ResumeActorRequest{
			Actor: &ateapi.ObjectRef{
				Atespace: atespace,
				Name:     actorName,
			},
		})
		if err == nil {
			return nil
		}
		code := status.Code(err)
		retryable := code == codes.ResourceExhausted || code == codes.Unavailable
		if !retryable || !time.Now().Before(deadline) {
			return fmt.Errorf("discord: resume actor %s/%s: %w", atespace, actorName, err)
		}
		if r.Log != nil {
			r.Log.Info("waiting for scale-to-zero Systrap worker before resuming actor",
				"atespace", atespace, "actor", actorName, "attempt", attempt, "code", code.String())
		}
		wait := backoff
		if rem := time.Until(deadline); wait > rem {
			wait = rem
		}
		timer := time.NewTimer(wait)
		select {
		case <-ateCtx.Done():
			timer.Stop()
			return fmt.Errorf("discord: resume actor %s/%s: %w", atespace, actorName, ateCtx.Err())
		case <-timer.C:
		}
		if backoff < maxBackoff {
			backoff *= 2
			if backoff > maxBackoff {
				backoff = maxBackoff
			}
		}
	}
}

func (r *DirectATERunner) ensureActorEgressPolicy(ateCtx context.Context, atespace, actorName string) error {
	domain := r.clusterDomain()
	artifactsHosts := expandClusterHosts(r.artifactsActorHost(), domain)
	if len(artifactsHosts) == 0 {
		return nil
	}
	rules := []*ateapi.EgressRule{
		{
			Http: &ateapi.HttpRule{
				Hostnames: artifactsHosts,
				Ports:     &ateapi.Ports{Numbers: []int32{8080}},
				Effects: &ateapi.HttpRuleEffects{
					ReplaceHeaders: []*ateapi.CredentialHeader{
						{
							Header: "Authorization",
							Prefix: "Bearer ",
							ActorJwt: &ateapi.ActorJwtSource{
								Audiences:         []string{r.artifactsAudience()},
								ExpirationSeconds: 900,
							},
						},
					},
				},
			},
		},
	}
	if brokerHosts := expandClusterHosts(r.brokerActorHost(), domain); len(brokerHosts) > 0 {
		rules = append(rules, &ateapi.EgressRule{
			Http: &ateapi.HttpRule{
				Hostnames: brokerHosts,
				Ports:     &ateapi.Ports{Numbers: []int32{80, 8080}},
				Effects: &ateapi.HttpRuleEffects{
					ReplaceHeaders: []*ateapi.CredentialHeader{
						{
							Header: "Authorization",
							Prefix: "Bearer ",
							ActorJwt: &ateapi.ActorJwtSource{
								Audiences:         []string{defaultBrokerAud},
								ExpirationSeconds: 900,
							},
						},
						{
							Header: "x-api-key",
							Prefix: "",
							ActorJwt: &ateapi.ActorJwtSource{
								Audiences:         []string{defaultBrokerAud},
								ExpirationSeconds: 900,
							},
						},
					},
				},
			},
		})
	}
	for _, name := range r.MCPServers {
		server, ok := mcpServers[name]
		if !ok {
			return fmt.Errorf("discord: actor %s/%s: unknown MCP server %q", atespace, actorName, name)
		}
		rules = append(rules, server.egressRule(domain))
	}
	_, err := r.ATEClient.CreateActorEgressPolicy(ateCtx, &ateapi.CreateActorEgressPolicyRequest{
		Actor: &ateapi.ObjectRef{
			Atespace: atespace,
			Name:     actorName,
		},
		EgressPolicy: &ateapi.EgressPolicy{
			Metadata: &ateapi.ResourceMetadata{
				Atespace: atespace,
				Name:     "default",
			},
			Rules: rules,
		},
	})
	if status.Code(err) == codes.AlreadyExists {
		return nil
	}
	if err != nil {
		return fmt.Errorf("discord: create actor egress policy %s/%s: %w", atespace, actorName, err)
	}
	return nil
}

func (r *DirectATERunner) consumeTurnStream(ctx context.Context, atespace, actorName, turnID string) (string, error) {
	retries := r.StreamRetries
	if retries <= 0 {
		retries = defaultStreamRetries
	}
	backoff := r.RetryBackoff
	if backoff <= 0 {
		backoff = time.Second
	}
	progress := progressOf(ctx)
	record, _ := ctx.Value(turnRecordKey{}).(*turnRecord)

	var (
		text        strings.Builder
		lastEventID int64
		usage       stream.Usage
		errMessage  string
		done        bool
	)

	onEvent := func(ev stream.Event) error {
		switch ev.Type {
		case "text":
			text.WriteString(ev.Text)
			if progress != nil {
				progress(text.String())
			}
		case "usage":
			var u stream.Usage
			if len(ev.Payload) > 0 && json.Unmarshal(ev.Payload, &u) == nil {
				usage.InputTokens += u.InputTokens
				usage.OutputTokens += u.OutputTokens
				usage.CachedTokens += u.CachedTokens
			}
		case "error":
			errMessage = extractStreamError(ev)
		}
		return nil
	}

	var lastErr error
	for attempt := 0; attempt <= retries; attempt++ {
		summary, err := r.Stream.Consume(ctx, turnID, lastEventID, onEvent)
		if summary.LastEventID > lastEventID {
			lastEventID = summary.LastEventID
		}
		if summary.Done {
			done = true
			lastErr = nil
			break
		}
		if errMessage != "" {
			lastErr = nil
			break
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if actorErr := r.checkActorTerminal(ctx, atespace, actorName); actorErr != nil {
			return "", actorErr
		}
		lastErr = err
		if attempt == retries {
			break
		}
		if sleepErr := sleep(ctx, backoff); sleepErr != nil {
			return "", sleepErr
		}
	}

	if record != nil {
		record.stream = "live"
		if usage.InputTokens > 0 {
			record.tokens = append(record.tokens, slog.Int64("input_tokens", usage.InputTokens))
		}
		if usage.OutputTokens > 0 {
			record.tokens = append(record.tokens, slog.Int64("output_tokens", usage.OutputTokens))
		}
	}

	if errMessage != "" {
		return "", &TurnFailure{State: kagent.StateFailed, Message: errMessage}
	}
	if lastErr != nil {
		return "", lastErr
	}
	if !done {
		return "", &TurnFailure{State: kagent.StateFailed, Message: "stream ended before done event"}
	}
	return strings.TrimSpace(text.String()), nil
}

func extractStreamError(ev stream.Event) string {
	if msg := strings.TrimSpace(ev.Text); msg != "" {
		return msg
	}
	if len(ev.Payload) > 0 {
		var p struct {
			Error   string `json:"error"`
			Message string `json:"message"`
			Reason  string `json:"reason"`
		}
		if json.Unmarshal(ev.Payload, &p) == nil {
			for _, candidate := range []string{p.Reason, p.Message, p.Error} {
				if v := strings.TrimSpace(candidate); v != "" {
					return v
				}
			}
		}
	}
	return "turn failed"
}

func (r *DirectATERunner) checkActorTerminal(ctx context.Context, atespace, actorName string) error {
	ateCtx := metadata.AppendToOutgoingContext(ctx, atePreviewHeader, "true")
	actor, err := r.ATEClient.GetActor(ateCtx, &ateapi.GetActorRequest{
		Actor: &ateapi.ObjectRef{Atespace: atespace, Name: actorName},
	})
	if err != nil {
		return nil
	}
	st := actor.GetStatus()
	if st.GetState() == ateapi.ActorState_ACTOR_STATE_CRASHED {
		return &TurnFailure{State: kagent.StateFailed, Message: "actor crashed before turn completed"}
	}
	if st.GetFork() != nil && st.GetFork().GetExitTime() != nil {
		return &TurnFailure{
			State:   kagent.StateFailed,
			Message: fmt.Sprintf("actor exited (code=%d) before turn completed", st.GetFork().GetExitCode()),
		}
	}
	return nil
}

func (r *DirectATERunner) reserveGrant(ctx context.Context, reqBody directATEReserveRequest) error {
	return r.postArtifactsJSON(ctx, "/internal/v1/grants/reserve", reqBody)
}

func (r *DirectATERunner) activateGrant(ctx context.Context, turnID, actorName, actorUID string) error {
	path := "/internal/v1/grants/" + url.PathEscape(turnID) + "/activate"
	body := struct {
		ActorUID  string `json:"actor_uid"`
		ActorName string `json:"actor_name,omitempty"`
	}{
		ActorUID:  actorUID,
		ActorName: actorName,
	}
	return r.postArtifactsJSON(ctx, path, body)
}

func (r *DirectATERunner) putInput(ctx context.Context, turnID, name, contentType string, data []byte) error {
	base := r.artifactsURL()
	if base == "" {
		return errors.New("discord: factory-artifacts URL is not configured")
	}
	path := "/internal/v1/grants/" + url.PathEscape(turnID) + "/inputs/" + url.PathEscape(name)
	sum := sha256.Sum256(data)
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, base+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	if strings.TrimSpace(contentType) == "" {
		contentType = "application/octet-stream"
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("X-Content-SHA256", hex.EncodeToString(sum[:]))
	if err := r.attachArtifactsBearer(req); err != nil {
		return err
	}
	return r.doArtifacts(req)
}

func (r *DirectATERunner) postArtifactsJSON(ctx context.Context, path string, body any) error {
	base := r.artifactsURL()
	if base == "" {
		return errors.New("discord: factory-artifacts URL is not configured")
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+path, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if err := r.attachArtifactsBearer(req); err != nil {
		return err
	}
	return r.doArtifacts(req)
}

func (r *DirectATERunner) attachArtifactsBearer(req *http.Request) error {
	tokenPath := r.artifactsTokenFile()
	if tokenPath == "" {
		return nil
	}
	raw, err := os.ReadFile(tokenPath)
	if err != nil {
		return fmt.Errorf("discord: read artifacts token: %w", err)
	}
	token := strings.TrimSpace(string(raw))
	if token == "" {
		return errors.New("discord: artifacts token file is empty")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	return nil
}

func (r *DirectATERunner) doArtifacts(req *http.Request) error {
	resp, err := r.httpClient().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxArtifactsRespBytes))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("discord: factory-artifacts %s %s: status %d: %s",
			req.Method, req.URL.Path, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

func (r *DirectATERunner) revokeGrantBestEffort(turnID, reason string) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	path := "/internal/v1/grants/" + url.PathEscape(turnID) + "/revoke"
	if err := r.postArtifactsJSON(ctx, path, map[string]string{"reason": reason}); err != nil && r.Log != nil {
		r.Log.Warn("direct-ate grant revoke failed", "turn_id", turnID, "error", err)
	}
}

func (r *DirectATERunner) deleteActorBestEffort(atespace, actorName, actorUID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	ateCtx := metadata.AppendToOutgoingContext(ctx, atePreviewHeader, "true")
	_, err := r.ATEClient.DeleteActor(ateCtx, &ateapi.DeleteActorRequest{
		Actor:   &ateapi.ObjectRef{Atespace: atespace, Name: actorName},
		Options: &ateapi.DeleteOptions{Uid: actorUID},
	})
	if err != nil && status.Code(err) != codes.NotFound && r.Log != nil {
		r.Log.Warn("direct-ate actor delete failed", "atespace", atespace, "actor", actorName, "error", err)
	}
}

// DirectATEExploreSessions adapts ateapi.ControlClient to Explorer's
// ExploreSessions interface so stale explorer actors are swept cleanly.
type DirectATEExploreSessions struct {
	ATEClient ateapi.ControlClient
	Atespace  string
}

func (d *DirectATEExploreSessions) ListSessions(ctx context.Context, agent kagent.AgentRef, pageToken string) ([]*kagent.Session, string, error) {
	if d.ATEClient == nil {
		return nil, "", nil
	}
	atespace := strings.TrimSpace(d.Atespace)
	if atespace == "" {
		atespace = agent.Namespace
	}
	ateCtx := metadata.AppendToOutgoingContext(ctx, atePreviewHeader, "true")
	resp, err := d.ATEClient.ListActors(ateCtx, &ateapi.ListActorsRequest{
		Atespace: atespace,
		Options:  &ateapi.ListOptions{PageToken: pageToken},
	})
	if err != nil {
		return nil, "", err
	}
	out := make([]*kagent.Session, 0, len(resp.GetActors()))
	for _, a := range resp.GetActors() {
		md := a.GetMetadata()
		if md == nil {
			continue
		}
		var createdAt time.Time
		if ts := md.GetCreateTime(); ts != nil {
			createdAt = ts.AsTime()
		}
		out = append(out, &kagent.Session{
			ID:             md.GetName(),
			ContextID:      md.GetName(),
			Name:           md.GetName(),
			AgentNamespace: agent.Namespace,
			AgentName:      agent.Name,
			CreatedAt:      createdAt,
		})
	}
	return out, resp.GetNextPageToken(), nil
}

func (d *DirectATEExploreSessions) NameSession(_ context.Context, id, name string) (*kagent.Session, error) {
	return &kagent.Session{ID: id, ContextID: id, Name: name}, nil
}

func (d *DirectATEExploreSessions) DeleteSession(ctx context.Context, id string) (*kagent.Session, error) {
	if d.ATEClient == nil || strings.TrimSpace(id) == "" {
		return &kagent.Session{ID: id}, nil
	}
	ateCtx := metadata.AppendToOutgoingContext(ctx, atePreviewHeader, "true")
	_, err := d.ATEClient.DeleteActor(ateCtx, &ateapi.DeleteActorRequest{
		Actor: &ateapi.ObjectRef{Atespace: d.Atespace, Name: id},
	})
	if status.Code(err) == codes.NotFound {
		return nil, kagent.ErrSessionNotFound
	}
	if err != nil {
		return nil, err
	}
	return &kagent.Session{ID: id, ContextID: id}, nil
}
