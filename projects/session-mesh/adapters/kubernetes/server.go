package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/jomcgi/homelab/projects/session-mesh/proto/mesh/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	tenantLabel = "mesh.io/tenant"
	actorLabel  = "mesh.io/actor-uid"
	zoneLabel   = "mesh.io/zone"
	topicsLabel = "mesh.io/attested-topics"
)

// Fixture and live backends expose the same two gRPC services.
type adapterServer interface {
	meshv1.RuntimeServiceServer
	meshv1.ProvisionerServiceServer
}

type server struct {
	meshv1.UnimplementedRuntimeServiceServer
	meshv1.UnimplementedProvisionerServiceServer
	tokens     map[string]serviceAccount
	namespaces map[string]*namespace
}

type namespace struct {
	pods     map[string]*workload // indexed by the durable actor label
	names    map[string]*workload
	services map[string]service
}

type serviceAccount struct {
	name      string
	groups    []string
	expiresAt int64
	epoch     uint64
	labels    map[string]string
	target    *workload
}

// The Service selector survives scale-to-zero. The endpoint tracks the pod
// UID and container restart UID independently of the actor label.
type service struct {
	selector, zone, serviceURL string
}

// Each fixture describes the single backend of a Service. Retain its last
// EndpointSlice at zero replicas so callers can fence a wake by restart UID.
type endpointSlice struct {
	serviceURL          string
	podUID              string
	containerRestartUID string
}

type workload struct {
	mu        sync.RWMutex
	podLabels map[string]string
	endpointSlice
	replicas           int
	generation         uint64
	previousRestartUID string
}

var missing = status.Error(codes.NotFound, "resource not found")

func (s *server) namespace(tenant string) *namespace {
	ns := s.namespaces[tenant]
	if ns == nil {
		ns = &namespace{pods: make(map[string]*workload), names: make(map[string]*workload), services: make(map[string]service)}
		s.namespaces[tenant] = ns
	}
	return ns
}

func newServer(f fixture) (*server, error) {
	s := &server{tokens: make(map[string]serviceAccount), namespaces: make(map[string]*namespace)}
	now := time.Now().Unix()
	for token, spec := range f.Tokens {
		deadline := now + spec.ExpiresInSeconds
		if spec.ExpiresAtUnix != nil {
			deadline = *spec.ExpiresAtUnix
		}
		if token == "" || spec.Revoked || deadline <= now {
			continue
		}
		if spec.TenantID == "" || spec.ActorID == "" || spec.Zone == "" {
			return nil, fmt.Errorf("missing tenant, actor or zone in credential")
		}
		topics, err := json.Marshal(spec.AttestedTopics)
		if err != nil {
			return nil, err
		}
		labels := map[string]string{
			tenantLabel: spec.TenantID, actorLabel: spec.ActorUID,
			zoneLabel: spec.Zone, topicsLabel: string(topics),
		}
		sa := serviceAccount{name: spec.ActorID, groups: spec.Groups, epoch: spec.SessionEpoch, expiresAt: deadline, labels: labels}
		if uid := labels[actorLabel]; uid != "" {
			ns := s.namespace(labels[tenantLabel])
			replicas := 1
			if spec.Parked || spec.ActivationID == "" {
				replicas = 0
			}
			pod := ns.pods[uid]
			if pod == nil {
				pod = &workload{
					podLabels: labels,
					replicas:  replicas,
					endpointSlice: endpointSlice{
						serviceURL:          spec.UpstreamURL,
						podUID:              spec.RuntimeRef,
						containerRestartUID: spec.ActivationID,
					},
				}
				ns.pods[uid] = pod
			} else if ns.names[sa.name] != pod || pod.podUID != spec.RuntimeRef || pod.containerRestartUID != spec.ActivationID ||
				pod.serviceURL != spec.UpstreamURL || pod.replicas != replicas {
				return nil, fmt.Errorf("conflicting pod definitions for %q", sa.name)
			}
			// Provisioner clients can address the workload by name or durable UID.
			for _, name := range []string{uid, sa.name} {
				if existing := ns.names[name]; existing != nil && existing != pod {
					return nil, fmt.Errorf("ambiguous workload name %q", name)
				}
				ns.names[name] = pod
			}
			sa.target = pod
		}
		s.tokens[token] = sa
	}
	for id, r := range f.Routes {
		if id == "" || (r.RouteID != "" && r.RouteID != id) || r.TenantID == "" || r.ActorUID == "" {
			return nil, fmt.Errorf("invalid route %q", id)
		}
		s.namespace(r.TenantID).services[id] = service{selector: r.ActorUID, zone: r.Zone, serviceURL: r.UpstreamURL}
	}
	return s, nil
}

func (p *workload) binding() *meshv1.RuntimeBinding {
	return &meshv1.RuntimeBinding{ActorUid: p.podLabels[actorLabel], ActivationId: p.containerRestartUID, RuntimeRef: p.podUID}
}

func (s *server) VerifyCaller(_ context.Context, r *meshv1.VerifyCallerRequest) (*meshv1.VerifyCallerResponse, error) {
	sa, ok := s.tokens[r.GetCredential()]
	if !ok || time.Now().Unix() >= sa.expiresAt {
		return nil, status.Error(codes.Unauthenticated, "invalid credential")
	}
	principal := &meshv1.Principal{
		TenantId: sa.labels[tenantLabel], ActorId: sa.name, Zone: sa.labels[zoneLabel],
		Groups: sa.groups, ExpiresAt: &timestamppb.Timestamp{Seconds: sa.expiresAt},
	}
	var topics []topic
	if err := json.Unmarshal([]byte(sa.labels[topicsLabel]), &topics); err != nil {
		return nil, status.Error(codes.Unauthenticated, "invalid topic label")
	}
	for _, t := range topics {
		principal.AttestedTopics = append(principal.AttestedTopics, &meshv1.Topic{Kind: t.Kind, Key: t.Key, Source: meshv1.Topic_ATTESTED})
	}
	epoch := sa.epoch
	if p := sa.target; p != nil {
		p.mu.RLock()
		if p.containerRestartUID != "" {
			principal.RuntimeBinding = p.binding()
		}
		epoch += p.generation
		p.mu.RUnlock()
	}
	return &meshv1.VerifyCallerResponse{Principal: principal, SessionEpoch: &epoch}, nil
}

func (s *server) selectPod(tenant, uid string) *workload {
	if ns := s.namespaces[tenant]; ns != nil {
		return ns.pods[uid]
	}
	return nil
}

func (s *server) ResolveEndpoint(_ context.Context, r *meshv1.ResolveEndpointRequest) (*meshv1.ResolveEndpointResponse, error) {
	p := s.selectPod(r.TenantId, r.ActorUid)
	if p == nil {
		return nil, missing
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	if r.ActivationId != "" && p.containerRestartUID != r.ActivationId {
		return nil, missing
	}
	return &meshv1.ResolveEndpointResponse{RuntimeBinding: p.binding(), UpstreamUri: p.serviceURL, Parked: p.replicas == 0}, nil
}

func (s *server) LookupRoute(_ context.Context, r *meshv1.LookupRouteRequest) (*meshv1.LookupRouteResponse, error) {
	ns := s.namespaces[r.TenantId]
	if ns == nil {
		return nil, missing
	}
	svc, ok := ns.services[r.RouteId]
	if !ok {
		return nil, missing
	}
	return &meshv1.LookupRouteResponse{TenantId: r.TenantId, ActorUid: svc.selector, Zone: svc.zone, Endpoint: svc.serviceURL, RouteEpoch: 1}, nil
}

// Reconcile one replica under the workload lock. A retry for the previous
// restart UID can only observe the result while that pod is still live.
func (p *workload) scaleUp(restartUID string) (*meshv1.RuntimeBinding, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if restartUID != "" && restartUID != p.containerRestartUID && restartUID != p.previousRestartUID {
		return nil, missing
	}
	if p.replicas == 0 {
		p.previousRestartUID = p.containerRestartUID
		p.endpointSlice = endpointSlice{
			serviceURL:          p.serviceURL,
			podUID:              rand.Text(),
			containerRestartUID: rand.Text(),
		}
		p.replicas = 1
		p.generation++
	}
	return p.binding(), nil
}

func (s *server) Wake(_ context.Context, r *meshv1.WakeRequest) (*meshv1.WakeResponse, error) {
	p := s.selectPod(r.TenantId, r.ActorUid)
	if p == nil || r.ActivationId == "" {
		return nil, missing
	}
	binding, err := p.scaleUp(r.ActivationId)
	if err != nil {
		return nil, err
	}
	return &meshv1.WakeResponse{RuntimeBinding: binding}, nil
}

func (s *server) EnsureActor(_ context.Context, r *meshv1.EnsureActorRequest) (*meshv1.EnsureActorResponse, error) {
	ns := s.namespaces[r.TenantId]
	if ns == nil || ns.names[r.ActorId] == nil {
		return nil, missing
	}
	binding, err := ns.names[r.ActorId].scaleUp("")
	if err != nil {
		return nil, err
	}
	return &meshv1.EnsureActorResponse{RuntimeBinding: binding}, nil
}

func (s *server) Suspend(_ context.Context, r *meshv1.SuspendRequest) (*meshv1.SuspendResponse, error) {
	p := s.selectPod(r.TenantId, r.ActorUid)
	if p == nil {
		return nil, missing
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if r.ActivationId == "" || p.containerRestartUID != r.ActivationId {
		return nil, missing
	}
	p.replicas = 0
	p.previousRestartUID = ""
	return &meshv1.SuspendResponse{}, nil
}
