// Package ate implements a gRPC client for the Agent Substrate Control API
// (substrate.ateapi.v1.Control) using hand-encoded protowire messages,
// live-reloading ClusterTrustBundle TLS verification, and per-RPC projected
// ServiceAccount bearer tokens.
package ate

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

const (
	// previewHeader opts calls into Substrate preview RPCs and fields.
	previewHeader = "ate-preview-allowed"
	// roundRobin distributes RPCs across headless ate-api-server replicas.
	roundRobin = `{"loadBalancingConfig": [{"round_robin":{}}]}`

	defaultCallTimeout = 30 * time.Second
	lifecycleTimeout   = 150 * time.Second
)

// Sentinel errors returned by Client methods. Underlying gRPC error messages
// are scrubbed to avoid leaking internal cluster addresses or request details.
var (
	ErrNotFound         = errors.New("ate: not found")
	ErrAlreadyExists    = errors.New("ate: already exists")
	ErrPermissionDenied = errors.New("ate: permission denied")
	ErrUnavailable      = errors.New("ate: unavailable")
)

// DialConfig holds the connection settings for dialing the Agent Substrate
// Control API.
type DialConfig struct {
	Endpoint   string
	ServerName string
	CAFile     string
	TokenFile  string
}

// Client calls substrate.ateapi.v1.Control over gRPC.
type Client struct {
	conn   grpc.ClientConnInterface
	closer func() error
}

// Dial connects to the Agent Substrate Control API with round-robin load
// balancing, live-reloaded CA trust bundle verification, per-RPC bearer token
// authentication, and the ate-preview-allowed unary interceptor.
func Dial(cfg DialConfig) (*Client, error) {
	switch {
	case strings.TrimSpace(cfg.Endpoint) == "":
		return nil, errors.New("ate: endpoint is required")
	case strings.TrimSpace(cfg.ServerName) == "":
		return nil, errors.New("ate: server name is required")
	case strings.TrimSpace(cfg.CAFile) == "":
		return nil, errors.New("ate: ca file is required")
	case strings.TrimSpace(cfg.TokenFile) == "":
		return nil, errors.New("ate: token file is required")
	}

	tlsSrc := newTLSSource(cfg.CAFile)
	conn, err := grpc.NewClient(cfg.Endpoint,
		grpc.WithTransportCredentials(credentials.NewTLS(tlsSrc.tlsConfig(cfg.ServerName))),
		grpc.WithPerRPCCredentials(bearerFile{path: cfg.TokenFile}),
		grpc.WithDefaultServiceConfig(roundRobin),
		grpc.WithChainUnaryInterceptor(previewInterceptor),
	)
	if err != nil {
		return nil, fmt.Errorf("ate: dial failed: %w", err)
	}
	return &Client{conn: conn, closer: conn.Close}, nil
}

// NewClient wraps an existing gRPC ClientConnInterface (such as an in-process
// test connection). Close on a Client created with NewClient is a no-op.
func NewClient(conn grpc.ClientConnInterface) *Client {
	return &Client{conn: conn}
}

// Close releases the underlying gRPC connection if owned by the Client.
func (c *Client) Close() error {
	if c != nil && c.closer != nil {
		return c.closer()
	}
	return nil
}

// CreateActor creates a Substrate actor from actorTemplate and returns its metadata (including UID).
// If the actor already exists, it falls back to GetActor so retries recover the UID idempotently.
func (c *Client) CreateActor(ctx context.Context, atespace, name, templateAtespace, templateName string) (*protocol.ActorInfo, error) {
	if err := validateRef(atespace, name); err != nil {
		return nil, err
	}
	if strings.TrimSpace(templateAtespace) == "" {
		templateAtespace = atespace
	}
	if strings.TrimSpace(templateName) == "" {
		return nil, errors.New("ate: actor template name is required")
	}
	ctx, cancel := withDefaultTimeout(ctx, defaultCallTimeout)
	defer cancel()

	resp, err := c.invoke(ctx, methodCreateActor, encodeCreateActorRequest(atespace, name, templateAtespace, templateName))
	if errors.Is(err, ErrAlreadyExists) {
		return c.GetActor(ctx, atespace, name)
	}
	if err != nil {
		return nil, err
	}
	info, err := decodeActor(resp)
	if err != nil {
		return nil, fmt.Errorf("ate: decode created actor: %w", err)
	}
	fillActorIdentity(info, atespace, name)
	return info, nil
}

// CreateActorEgressPolicy installs the actor's "default" Substrate EgressPolicy.
// AlreadyExists is treated as idempotent success.
func (c *Client) CreateActorEgressPolicy(ctx context.Context, atespace, name string, rules []protocol.ActorEgressRuleSpec) error {
	if err := validateRef(atespace, name); err != nil {
		return err
	}
	ctx, cancel := withDefaultTimeout(ctx, defaultCallTimeout)
	defer cancel()

	_, err := c.invoke(ctx, methodCreateActorEgressPolicy, encodeCreateActorEgressPolicyRequest(atespace, name, DefaultEgressPolicyName, rules))
	if errors.Is(err, ErrAlreadyExists) {
		return nil
	}
	return err
}

// ResumeActor starts or resumes a Substrate actor.
func (c *Client) ResumeActor(ctx context.Context, atespace, name string) (*protocol.ActorInfo, error) {
	if err := validateRef(atespace, name); err != nil {
		return nil, err
	}
	ctx, cancel := withDefaultTimeout(ctx, defaultCallTimeout)
	defer cancel()

	resp, err := c.invoke(ctx, methodResumeActor, encodeActorRefRequest(atespace, name))
	if err != nil {
		return nil, err
	}
	info, err := decodeWrappedActor(resp)
	if err != nil {
		return nil, fmt.Errorf("ate: decode resume actor response: %w", err)
	}
	fillActorIdentity(info, atespace, name)
	return info, nil
}

// DeleteActor deletes a Substrate actor (optionally guarded by UID).
// NotFound is treated as idempotent success.
func (c *Client) DeleteActor(ctx context.Context, atespace, name, uid string) error {
	if err := validateRef(atespace, name); err != nil {
		return err
	}
	ctx, cancel := withDefaultTimeout(ctx, defaultCallTimeout)
	defer cancel()

	_, err := c.invoke(ctx, methodDeleteActor, encodeDeleteActorRequest(atespace, name, strings.TrimSpace(uid)))
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}

// GetActor fetches the current state and assignment details of an actor.
func (c *Client) GetActor(ctx context.Context, atespace, name string) (*protocol.ActorInfo, error) {
	if err := validateRef(atespace, name); err != nil {
		return nil, err
	}
	ctx, cancel := withDefaultTimeout(ctx, defaultCallTimeout)
	defer cancel()

	resp, err := c.invoke(ctx, methodGetActor, encodeActorRefRequest(atespace, name))
	if err != nil {
		return nil, err
	}
	info, err := decodeActor(resp)
	if err != nil {
		return nil, fmt.Errorf("ate: decode actor: %w", err)
	}
	fillActorIdentity(info, atespace, name)
	return info, nil
}

const (
	listActorsPageSize = 100
	listActorsMaxPages = 100
)

// ListActors lists all Substrate actors in atespace, paginating up to
// listActorsMaxPages pages.
func (c *Client) ListActors(ctx context.Context, atespace string) ([]protocol.ActorInfo, error) {
	if strings.TrimSpace(atespace) == "" {
		return nil, errors.New("ate: atespace is required")
	}
	ctx, cancel := withDefaultTimeout(ctx, defaultCallTimeout)
	defer cancel()

	var out []protocol.ActorInfo
	var pageToken string
	for page := 0; page < listActorsMaxPages; page++ {
		resp, err := c.invoke(ctx, methodListActors, encodeListActorsRequest(atespace, listActorsPageSize, pageToken))
		if err != nil {
			return nil, err
		}
		actors, next, err := decodeListActorsResponse(resp, atespace)
		if err != nil {
			return nil, fmt.Errorf("ate: decode list actors response: %w", err)
		}
		out = append(out, actors...)
		if next == "" || next == pageToken {
			break
		}
		pageToken = next
	}
	return out, nil
}

// SuspendActor suspends an actor using the requested durability mode ("async"
// or "sync"; empty defaults to "async").
func (c *Client) SuspendActor(ctx context.Context, atespace, name, mode string) (*protocol.ActorInfo, error) {
	if err := validateRef(atespace, name); err != nil {
		return nil, err
	}
	wireMode, timeout, err := parseSuspendMode(mode)
	if err != nil {
		return nil, err
	}
	ctx, cancel := withDefaultTimeout(ctx, timeout)
	defer cancel()

	resp, err := c.invoke(ctx, methodSuspendActor, encodeSuspendActorRequest(atespace, name, wireMode))
	if err != nil {
		return nil, err
	}
	info, err := decodeWrappedActor(resp)
	if err != nil {
		return nil, fmt.Errorf("ate: decode suspend actor response: %w", err)
	}
	fillActorIdentity(info, atespace, name)
	return info, nil
}

// RevertActor reverts a crashed actor to its last durable snapshot.
func (c *Client) RevertActor(ctx context.Context, atespace, name string) (*protocol.ActorInfo, error) {
	if err := validateRef(atespace, name); err != nil {
		return nil, err
	}
	ctx, cancel := withDefaultTimeout(ctx, lifecycleTimeout)
	defer cancel()

	resp, err := c.invoke(ctx, methodRevertActor, encodeActorRefRequest(atespace, name))
	if err != nil {
		return nil, err
	}
	info, err := decodeWrappedActor(resp)
	if err != nil {
		return nil, fmt.Errorf("ate: decode revert actor response: %w", err)
	}
	fillActorIdentity(info, atespace, name)
	return info, nil
}

// GetActorEgressPolicy fetches the actor's "default" Substrate EgressPolicy.
func (c *Client) GetActorEgressPolicy(ctx context.Context, atespace, name string) (*protocol.EgressPolicyInfo, error) {
	if err := validateRef(atespace, name); err != nil {
		return nil, err
	}
	ctx, cancel := withDefaultTimeout(ctx, defaultCallTimeout)
	defer cancel()

	resp, err := c.invoke(ctx, methodGetActorEgressPolicy, encodeGetActorEgressPolicyRequest(atespace, name, DefaultEgressPolicyName))
	if err != nil {
		return nil, err
	}
	policy, err := decodeEgressPolicy(resp)
	if err != nil {
		return nil, fmt.Errorf("ate: decode egress policy: %w", err)
	}
	return policy, nil
}

func (c *Client) invoke(ctx context.Context, method string, reqBody []byte) ([]byte, error) {
	if c == nil || c.conn == nil {
		return nil, ErrUnavailable
	}
	req := rawMessage(reqBody)
	var resp rawMessage
	if err := c.conn.Invoke(ctx, method, &req, &resp, grpc.ForceCodecV2(rawCodec{})); err != nil {
		return nil, mapErr(err)
	}
	return resp, nil
}

func previewInterceptor(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
	return invoker(metadata.AppendToOutgoingContext(ctx, previewHeader, "true"), method, req, reply, cc, opts...)
}

func validateRef(atespace, name string) error {
	if strings.TrimSpace(atespace) == "" || strings.TrimSpace(name) == "" {
		return errors.New("ate: atespace and name are required")
	}
	return nil
}

func parseSuspendMode(mode string) (uint64, time.Duration, error) {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "", protocol.SuspendAsync, "asynchronous":
		return suspendModeAsynchronous, defaultCallTimeout, nil
	case protocol.SuspendSync, "synchronous":
		return suspendModeSynchronous, lifecycleTimeout, nil
	default:
		return 0, 0, fmt.Errorf("ate: unsupported suspend mode %q", mode)
	}
}

func withDefaultTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, d)
}

func fillActorIdentity(info *protocol.ActorInfo, atespace, name string) {
	if info.Atespace == "" {
		info.Atespace = atespace
	}
	if info.Name == "" {
		info.Name = name
	}
}

// mapErr keeps only the gRPC status code and drops the raw gRPC error message,
// which can contain internal addresses, pod names, or echoed request data.
func mapErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w: %s", ErrUnavailable, codes.DeadlineExceeded)
	}
	if errors.Is(err, context.Canceled) {
		return fmt.Errorf("%w: %s", ErrUnavailable, codes.Canceled)
	}
	switch code := status.Code(err); code {
	case codes.NotFound:
		return ErrNotFound
	case codes.AlreadyExists:
		return ErrAlreadyExists
	case codes.PermissionDenied:
		return ErrPermissionDenied
	case codes.Unauthenticated:
		return fmt.Errorf("%w: %s", ErrPermissionDenied, code)
	case codes.Unavailable, codes.DeadlineExceeded, codes.ResourceExhausted, codes.Canceled, codes.Aborted:
		return fmt.Errorf("%w: %s", ErrUnavailable, code)
	default:
		return fmt.Errorf("ate: %s", code)
	}
}
