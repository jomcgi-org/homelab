package discord

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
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
	"slices"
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
	defaultActorPoll          = 5 * time.Second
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
	// call. wireServerAgents sets it from Pool.MCPServersFor, and the default
	// runner has Pool.PlaceMCPServers. Only a place-bound one is in the command
	// of a turn (mcpConfig).
	MCPServers []string
	// PeerAllowed reports whether the turns of a Discord server may get an
	// open-only MCP server (bosun-peers); nil admits none.
	PeerAllowed func(guildID string) bool
	// MaxSpendMicros caps what a turn's model calls cost, in micro-dollars; 0 is
	// turnMaxSpend.
	MaxSpendMicros       int64
	ATEClient            ateapi.ControlClient
	Stream               *stream.Client
	ArtifactsURL         string
	ArtifactsTokenFile   string
	ArtifactsActorHost   string
	ArtifactsAudience    string
	BrokerActorHost      string
	SessionMeshActorHost string
	SessionMeshAtespaces []string
	ClusterDomain        string
	HTTPClient           *http.Client
	Timeout              time.Duration
	ResumeTimeout        time.Duration
	ResumeRetryBackoff   time.Duration
	StreamRetries        int
	RetryBackoff         time.Duration
	// ActorPoll is how often a turn checks that its actor still runs.
	ActorPoll     time.Duration
	SessionPrefix string
	Log           *slog.Logger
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

// Session names key's turns. It is always fresh: each turn has a new actor,
// which holds nothing of an earlier turn.
func (r *DirectATERunner) Session(_ context.Context, key string) (OperatorSession, error) {
	return OperatorSession{ContextID: r.sessionID(key), Fresh: true}, nil
}

// Turn runs one of key's turns.
func (r *DirectATERunner) Turn(ctx context.Context, key, messageID, prompt string, images ...TurnImage) (string, error) {
	return r.runTurn(ctx, r.sessionID(key), messageID, prompt, images)
}

func (r *DirectATERunner) sessionID(key string) string {
	prefix := strings.TrimSpace(r.SessionPrefix)
	if prefix == "" {
		prefix = strings.TrimSpace(r.Pool.Pool)
	}
	if prefix == "" {
		prefix = "bosun"
	}
	return fmt.Sprintf("bosun-%s-%s", prefix, key)
}

func (r *DirectATERunner) templateName() string {
	if t := strings.TrimSpace(r.Pool.ActorTemplate); t != "" {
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

func (r *DirectATERunner) sessionMeshHost() string {
	if h := strings.TrimSpace(r.SessionMeshActorHost); h != "" {
		return h
	}
	return strings.TrimSpace(os.Getenv("SESSION_MESH_ACTOR_HOST"))
}

func (r *DirectATERunner) sessionMeshEnabledFor(atespace string) bool {
	if r.sessionMeshHost() == "" {
		return false
	}
	sp := strings.TrimSpace(atespace)
	if sp == "" || sp == "discord-unsafe" || sp == "factory-intsec" || len(r.SessionMeshAtespaces) == 0 {
		return false
	}
	return slices.Contains(r.SessionMeshAtespaces, sp)
}

func (r *DirectATERunner) sessionMeshURL() string {
	hosts := expandClusterHosts(r.sessionMeshHost(), r.clusterDomain())
	if len(hosts) == 0 {
		return ""
	}
	return "http://" + hosts[0] + ":4000/mcp"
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

// directATETurnID names one attempt at a message. factory-artifacts keeps a
// turn's grant after its end, so another attempt needs another ID.
func directATETurnID(pool, messageID string) string {
	cleanPool := sanitizeIDPart(pool)
	if cleanPool == "" {
		cleanPool = "bosun"
	}
	attempt := strings.ToLower(rand.Text()[:8])
	return "bosun-" + cleanPool + "-" + sanitizeIDPart(messageID) + "-" + attempt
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
	// The broker refuses a model call outside these limits.
	ModelAllowlist   []string `json:"model_allowlist"`
	MaxSpendMicros   int64    `json:"max_spend_micros"`
	ExpiresInSeconds int64    `json:"expires_in_seconds"`
}

type directATEAssignment struct {
	CLI                string            `json:"cli"`
	Model              string            `json:"model"`
	Command            []string          `json:"command"`
	Env                map[string]string `json:"env,omitempty"`
	Interactive        bool              `json:"interactive,omitempty"`
	MaxLifetimeSeconds int               `json:"max_lifetime_seconds"`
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

	servers, err := r.turnServers(ctx)
	if err != nil {
		return "", &AgentUnavailable{Step: "MCP servers not set", Err: err}
	}
	assignment, err := r.Pool.assignment(prompt, timeout, servers, r.clusterDomain())
	if err != nil {
		return "", err
	}
	if r.sessionMeshEnabledFor(atespace) {
		if meshURL := r.sessionMeshURL(); meshURL != "" {
			if assignment.Env == nil {
				assignment.Env = map[string]string{}
			}
			if assignment.Env["SESSION_MESH_URL"] == "" {
				assignment.Env["SESSION_MESH_URL"] = meshURL
			}
		}
	}
	if record, ok := ctx.Value(turnRecordKey{}).(*turnRecord); ok {
		record.model = assignment.Model
	}
	turnID := directATETurnID(poolName, messageID)
	actorName := directATEActorName(turnID)
	workflowID := sessionID
	if workflowID == "" {
		workflowID = turnID
	}
	role := strings.TrimSpace(r.Pool.Class)
	if role == "" {
		role = "interactive"
	}

	// This runs after the actor's delete, and ends its access in any case. A
	// grant can exist although its reservation failed.
	defer r.revokeGrantBestEffort(turnID, "turn_ended")
	if err := r.reserveGrant(ctx, directATEReserveRequest{
		TurnID:           turnID,
		WorkflowID:       workflowID,
		TurnSeq:          1,
		Atespace:         atespace,
		PoolNamespace:    atespace,
		PoolName:         poolName,
		ActorName:        actorName,
		Generation:       1,
		Role:             role,
		OutputPrefix:     "turns/" + turnID,
		Assignment:       assignment,
		ModelAllowlist:   []string{assignment.Model},
		MaxSpendMicros:   cmp.Or(max(r.MaxSpendMicros, 0), turnMaxSpend),
		ExpiresInSeconds: int64((timeout + grantMargin) / time.Second),
	}); err != nil {
		return "", &AgentUnavailable{Step: "turn not reserved", Err: err}
	}

	for i, img := range images {
		if err := r.putInput(ctx, turnID, fmt.Sprintf("image-%d", i), img.MediaType, img.Data); err != nil {
			return "", &AgentUnavailable{Step: "image not stored", Err: err}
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
	if err != nil {
		return "", &AgentUnavailable{Step: "actor not created", Err: err}
	}
	actorUID := strings.TrimSpace(actor.GetMetadata().GetUid())
	if actorUID == "" {
		return "", &AgentUnavailable{Step: "actor not created", Err: fmt.Errorf("%s/%s has no uid", atespace, actorName)}
	}
	defer r.deleteActorBestEffort(atespace, actorName, actorUID)

	if err := r.ensureActorEgressPolicy(ateCtx, atespace, actorName); err != nil {
		return "", &AgentUnavailable{Step: "egress policy not set", Err: err}
	}
	if err := r.activateGrant(ctx, turnID, actorName, actorUID); err != nil {
		return "", &AgentUnavailable{Step: "turn not activated", Err: err}
	}
	if err := r.resumeActorWithRetry(ateCtx, atespace, actorName); err != nil {
		return "", &AgentUnavailable{Step: "actor not started", Err: err}
	}
	return r.consumeTurnStream(ctx, atespace, actorName, turnID)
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
	servers, err := r.turnServers(ateCtx)
	if err != nil {
		return fmt.Errorf("discord: actor %s/%s: %w", atespace, actorName, err)
	}
	for _, server := range servers {
		rules = append(rules, server.egressRule(domain, server.signed))
	}
	if r.sessionMeshEnabledFor(atespace) {
		if meshHosts := expandClusterHosts(r.sessionMeshHost(), domain); len(meshHosts) > 0 {
			rules = append(rules, &ateapi.EgressRule{
				Http: &ateapi.HttpRule{
					Hostnames: meshHosts,
					Ports:     &ateapi.Ports{Numbers: []int32{4000}},
					Effects: &ateapi.HttpRuleEffects{
						ReplaceHeaders: []*ateapi.CredentialHeader{
							{
								Header: "x-mesh-authorization",
								Prefix: "Bearer ",
								ActorJwt: &ateapi.ActorJwtSource{
									Audiences:         []string{"session-mesh"},
									ExpirationSeconds: 900,
								},
							},
						},
					},
				},
			})
		}
	}
	_, err = r.ATEClient.CreateActorEgressPolicy(ateCtx, &ateapi.CreateActorEgressPolicyRequest{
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
	if err != nil {
		return fmt.Errorf("discord: create actor egress policy %s/%s: %w", atespace, actorName, err)
	}
	return nil
}

// consumeTurnStream reads the turn's events until its command is done, and
// returns the answer.
func (r *DirectATERunner) consumeTurnStream(ctx context.Context, atespace, actorName, turnID string) (string, error) {
	retries := r.StreamRetries
	if retries <= 0 {
		retries = defaultStreamRetries
	}
	backoff := r.RetryBackoff
	if backoff <= 0 {
		backoff = time.Second
	}
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	go r.watchActor(ctx, stop, atespace, actorName)
	var out turnOutput
	var lastEventID int64
	for attempt := 0; ; attempt++ {
		summary, err := r.Stream.Consume(ctx, turnID, lastEventID, out.add)
		if summary.Done {
			if record, ok := ctx.Value(turnRecordKey{}).(*turnRecord); ok {
				record.tokens = out.tokens()
			}
			return out.answer()
		}
		if ctx.Err() != nil {
			return "", context.Cause(ctx)
		}
		if attempt == retries {
			if err == nil {
				err = errors.New("the event stream ended early")
			}
			return "", &AgentUnavailable{Step: "answer not received", Err: err}
		}
		lastEventID = max(lastEventID, summary.LastEventID)
		_ = sleep(ctx, backoff) // Consume returns when ctx has ended.
	}
}

// watchActor stops the turn when its actor has ended. factory-artifacts cannot
// tell: it keeps the event stream of a dead actor open.
func (r *DirectATERunner) watchActor(ctx context.Context, stop context.CancelCauseFunc, atespace, actorName string) {
	poll := r.ActorPoll
	if poll <= 0 {
		poll = defaultActorPoll
	}
	for sleep(ctx, poll) == nil {
		if err := r.actorEnded(ctx, atespace, actorName); err != nil {
			_ = sleep(ctx, poll) // Its last events can still arrive.
			stop(err)
			return
		}
	}
}

// actorEnded says how the actor ended, or nil when it did not or nobody knows.
func (r *DirectATERunner) actorEnded(ctx context.Context, atespace, actorName string) error {
	ateCtx := metadata.AppendToOutgoingContext(ctx, atePreviewHeader, "true")
	actor, err := r.ATEClient.GetActor(ateCtx, &ateapi.GetActorRequest{
		Actor: &ateapi.ObjectRef{Atespace: atespace, Name: actorName},
	})
	st := actor.GetStatus()
	switch {
	case status.Code(err) == codes.NotFound: // Substrate deletes an actor that exited.
		return &AgentUnavailable{Step: "actor exited", Err: err}
	case err != nil:
		return nil
	case st.GetState() == ateapi.ActorState_ACTOR_STATE_CRASHED:
		return &AgentUnavailable{Step: "actor crashed", Err: errors.New("before the turn was done")}
	case st.GetFork().GetExitTime() != nil:
		return &AgentUnavailable{Step: "actor exited", Err: fmt.Errorf("code %d before the turn was done", st.GetFork().GetExitCode())}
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
