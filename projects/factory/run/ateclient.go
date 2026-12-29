package run

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
	"github.com/jomcgi/homelab/projects/factory/run/ateapi"
)

// previewHeader opts gRPC calls into Substrate fork preview features.
const previewHeader = "ate-preview-allowed"

// egressPolicyName is the one egress policy that Substrate reads for an actor.
const egressPolicyName = "default"

// ErrActorNotFound indicates the target actor does not exist in ateapi.
var ErrActorNotFound = errors.New("actor not found")

// ErrActorExists indicates that another actor already has the name.
var ErrActorExists = errors.New("actor already exists")

// ErrATEUnavailable indicates a transient control plane failure.
var ErrATEUnavailable = errors.New("ate API unavailable")

// ActorAPI is the subset of Substrate's Control API that factory-run uses to
// spawn, resume and clean up single-use code-runner fork children.
type ActorAPI interface {
	// Create creates a single-use fork child named childName bound to the
	// verified parent caller identity and raw parent actor JWT.
	// ErrActorExists is returned if the name is taken. After any other error
	// the child may exist.
	Create(ctx context.Context, childName string, parent actorjwt.Identity, parentJWT string) error
	// CreateIsolated creates a single-use fork child without a parent actor, so
	// it inherits no egress rights. Its errors are those of Create.
	CreateIsolated(ctx context.Context, childName string) error
	// SetDenyAllEgress gives the child an egress policy without rules, which
	// denies all egress. After any error, ErrActorExists included, the child
	// can have another policy, so the caller must not resume it.
	SetDenyAllEgress(ctx context.Context, childName string) error
	// Resume forks the child from its template's warm seed and waits until it
	// is RUNNING.
	Resume(ctx context.Context, childName string) error
	// Delete removes the child actor. ErrActorNotFound is returned if absent.
	Delete(ctx context.Context, childName string) error
}

// GRPCActorAPI implements ActorAPI against ateapi.ControlClient.
type GRPCActorAPI struct {
	client   ateapi.ControlClient
	atespace string
	template string
}

// NewGRPCActorAPI constructs a GRPCActorAPI targeting a fixed code-runner
// atespace and template.
func NewGRPCActorAPI(conn grpc.ClientConnInterface, atespace, template string) *GRPCActorAPI {
	return &GRPCActorAPI{
		client:   ateapi.NewControlClient(conn),
		atespace: atespace,
		template: template,
	}
}

func (a *GRPCActorAPI) ref(name string) *ateapi.ObjectRef {
	return &ateapi.ObjectRef{Atespace: a.atespace, Name: name}
}

func (a *GRPCActorAPI) Create(ctx context.Context, childName string, parent actorjwt.Identity, parentJWT string) error {
	_, err := a.client.CreateActor(ctx, &ateapi.CreateActorRequest{
		Actor: &ateapi.Actor{
			Metadata:      &ateapi.ResourceMetadata{Atespace: a.atespace, Name: childName},
			ActorTemplate: &ateapi.ObjectRef{Atespace: a.atespace, Name: a.template},
		},
		ParentActor: &ateapi.ObjectRef{
			Atespace: parent.Atespace,
			Name:     parent.ActorName,
		},
		ParentActorJwt: parentJWT,
	})
	return mapATEErr(err)
}

// CreateIsolated creates a child of no actor.
// invariant: HOME-928-2
func (a *GRPCActorAPI) CreateIsolated(ctx context.Context, childName string) error {
	_, err := a.client.CreateActor(ctx, &ateapi.CreateActorRequest{
		Actor: &ateapi.Actor{
			Metadata:      &ateapi.ResourceMetadata{Atespace: a.atespace, Name: childName},
			ActorTemplate: &ateapi.ObjectRef{Atespace: a.atespace, Name: a.template},
		},
	})
	return mapATEErr(err)
}

// SetDenyAllEgress never treats AlreadyExists as success: the policy that
// exists can have rules.
// invariant: HOME-928-2
func (a *GRPCActorAPI) SetDenyAllEgress(ctx context.Context, childName string) error {
	stored, err := a.client.CreateActorEgressPolicy(ctx, &ateapi.CreateActorEgressPolicyRequest{
		Actor: a.ref(childName),
		EgressPolicy: &ateapi.EgressPolicy{
			Metadata: &ateapi.ResourceMetadata{Atespace: a.atespace, Name: egressPolicyName},
			Rules:    nil,
		},
	})
	if err != nil {
		return mapATEErr(err)
	}
	if len(stored.GetRules()) != 0 {
		return errors.New("ate API: the stored egress policy has rules")
	}
	return nil
}

func (a *GRPCActorAPI) Resume(ctx context.Context, childName string) error {
	_, err := a.client.ResumeActor(ctx, &ateapi.ResumeActorRequest{Actor: a.ref(childName)})
	return mapATEErr(err)
}

func (a *GRPCActorAPI) Delete(ctx context.Context, childName string) error {
	_, err := a.client.DeleteActor(ctx, &ateapi.DeleteActorRequest{Actor: a.ref(childName)})
	return mapATEErr(err)
}

// mapATEErr preserves only the gRPC code and drops server error text so
// request fields (such as JWTs) can never leak into error strings.
func mapATEErr(err error) error {
	if err == nil {
		return nil
	}
	switch status.Code(err) {
	case codes.NotFound:
		return ErrActorNotFound
	case codes.AlreadyExists:
		return ErrActorExists
	case codes.Unavailable, codes.DeadlineExceeded, codes.ResourceExhausted, codes.Canceled, codes.Aborted:
		return fmt.Errorf("%w: %s", ErrATEUnavailable, status.Code(err))
	default:
		return fmt.Errorf("ate API: %s", status.Code(err))
	}
}

type bearerFile struct {
	path       string
	requireTLS bool
}

func (b bearerFile) GetRequestMetadata(context.Context, ...string) (map[string]string, error) {
	data, err := os.ReadFile(b.path)
	if err != nil {
		return nil, fmt.Errorf("read token file: %w", err)
	}
	token := strings.TrimSpace(string(data))
	if token == "" {
		return nil, errors.New("token file is empty")
	}
	return map[string]string{"authorization": "Bearer " + token}, nil
}

func (b bearerFile) RequireTransportSecurity() bool { return b.requireTLS }

const roundRobinConfig = `{"loadBalancingConfig": [{"round_robin":{}}]}`

// DialATEAPI dials Substrate's ate-api-server using rotating trust roots,
// projected ServiceAccount bearer auth, round-robin load balancing and the
// preview header interceptor.
func DialATEAPI(endpoint, serverName, tokenFile string, tlsSrc *TLSSource) (*grpc.ClientConn, error) {
	if endpoint == "" || serverName == "" || tokenFile == "" {
		return nil, errors.New("ate API endpoint, server name and token file are required")
	}
	return grpc.NewClient(endpoint,
		grpc.WithTransportCredentials(credentials.NewTLS(tlsSrc.Config(serverName, false))),
		grpc.WithPerRPCCredentials(bearerFile{path: tokenFile, requireTLS: true}),
		grpc.WithDefaultServiceConfig(roundRobinConfig),
		grpc.WithChainUnaryInterceptor(previewInterceptor),
	)
}

func previewInterceptor(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
	return invoker(metadata.AppendToOutgoingContext(ctx, previewHeader, "true"), method, req, reply, cc, opts...)
}
