package main

import (
	"context"
	"crypto/rand"
	"fmt"
	"sync"
	"time"

	"github.com/jomcgi/homelab/projects/session-mesh/proto/mesh/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type key struct{ tenant, id string }

// Fixture and live backends expose the same two gRPC services.
type adapterServer interface {
	meshv1.RuntimeServiceServer
	meshv1.ProvisionerServiceServer
}

type server struct {
	meshv1.UnimplementedRuntimeServiceServer
	meshv1.UnimplementedProvisionerServiceServer
	credentials   map[string]credential
	byUID, byName map[key]*actor
	routes        map[key]routeSpec
}

type credential struct {
	tenant, name, atespace string
	groups                 []string
	topics                 []topic
	expires                int64
	epoch                  uint64
	actor                  *actor // nil for callers without a sandbox
}

// One durable actor serializes ResumeActor and Suspend. No lock spans actors.
type actor struct {
	mu                 sync.Mutex
	actorUID           string
	actorActivationUID string
	runtimeRef         string
	routerBase         string
	parked             bool
	resumes            uint64
	// A retry can arrive after the first wake has replaced the activation.
	resumedFrom string
}

var notFound = status.Error(codes.NotFound, "resource not found")

func newServer(f fixture) (*server, error) {
	s := &server{
		credentials: make(map[string]credential),
		byUID:       make(map[key]*actor),
		byName:      make(map[key]*actor),
		routes:      make(map[key]routeSpec),
	}
	now := time.Now().Unix()
	for token, spec := range f.Tokens {
		expires := now + spec.ExpiresInSeconds
		if spec.ExpiresAtUnix != nil {
			expires = *spec.ExpiresAtUnix
		}
		if token == "" || spec.Revoked || expires <= now {
			continue
		}
		if spec.TenantID == "" || spec.ActorID == "" || spec.Zone == "" {
			return nil, fmt.Errorf("missing tenant, actor or zone in credential")
		}
		c := credential{
			tenant: spec.TenantID, name: spec.ActorID, atespace: spec.Zone,
			groups: spec.Groups, topics: spec.AttestedTopics, expires: expires, epoch: spec.SessionEpoch,
		}
		if spec.ActorUID != "" {
			uid, name := key{c.tenant, spec.ActorUID}, key{c.tenant, c.name}
			a := s.byUID[uid]
			if a == nil {
				a = &actor{
					actorUID: spec.ActorUID, actorActivationUID: spec.ActivationID,
					runtimeRef: spec.RuntimeRef, routerBase: spec.UpstreamURL,
					parked: spec.Parked || spec.ActivationID == "",
				}
				s.byUID[uid] = a
			} else if s.byName[name] != a || a.actorActivationUID != spec.ActivationID ||
				a.runtimeRef != spec.RuntimeRef || a.routerBase != spec.UpstreamURL ||
				a.parked != (spec.Parked || spec.ActivationID == "") {
				return nil, fmt.Errorf("conflicting actor definitions for %q", c.name)
			}
			// The provisioner accepts the actor name or its durable UID.
			for _, id := range []key{name, uid} {
				if existing := s.byName[id]; existing != nil && existing != a {
					return nil, fmt.Errorf("ambiguous actor name %q", id.id)
				}
				s.byName[id] = a
			}
			c.actor = a
		}
		s.credentials[token] = c
	}
	for id, r := range f.Routes {
		if id == "" || (r.RouteID != "" && r.RouteID != id) || r.TenantID == "" || r.ActorUID == "" {
			return nil, fmt.Errorf("invalid route %q", id)
		}
		s.routes[key{r.TenantID, id}] = r
	}
	return s, nil
}

// Return a snapshot so later suspends cannot race response marshaling.
func (a *actor) binding() *meshv1.RuntimeBinding {
	return &meshv1.RuntimeBinding{ActorUid: a.actorUID, ActivationId: a.actorActivationUID, RuntimeRef: a.runtimeRef}
}

func (s *server) VerifyCaller(_ context.Context, r *meshv1.VerifyCallerRequest) (*meshv1.VerifyCallerResponse, error) {
	c, ok := s.credentials[r.GetCredential()]
	if !ok || c.expires <= time.Now().Unix() {
		return nil, status.Error(codes.Unauthenticated, "invalid credential")
	}
	p := &meshv1.Principal{
		TenantId: c.tenant, ActorId: c.name, Zone: c.atespace, Groups: c.groups,
		ExpiresAt: &timestamppb.Timestamp{Seconds: c.expires},
	}
	for _, t := range c.topics {
		p.AttestedTopics = append(p.AttestedTopics, &meshv1.Topic{Kind: t.Kind, Key: t.Key, Source: meshv1.Topic_ATTESTED})
	}
	epoch := c.epoch
	if a := c.actor; a != nil {
		a.mu.Lock()
		if a.actorActivationUID != "" {
			p.RuntimeBinding = a.binding()
		}
		epoch += a.resumes
		a.mu.Unlock()
	}
	return &meshv1.VerifyCallerResponse{Principal: p, SessionEpoch: &epoch}, nil
}

func (s *server) ResolveEndpoint(_ context.Context, r *meshv1.ResolveEndpointRequest) (*meshv1.ResolveEndpointResponse, error) {
	a := s.byUID[key{r.TenantId, r.ActorUid}]
	if a == nil {
		return nil, notFound
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if r.ActivationId != "" && r.ActivationId != a.actorActivationUID {
		return nil, notFound
	}
	return &meshv1.ResolveEndpointResponse{RuntimeBinding: a.binding(), UpstreamUri: a.routerBase, Parked: a.parked}, nil
}

func (s *server) LookupRoute(_ context.Context, r *meshv1.LookupRouteRequest) (*meshv1.LookupRouteResponse, error) {
	route, ok := s.routes[key{r.TenantId, r.RouteId}]
	if !ok {
		return nil, notFound
	}
	return &meshv1.LookupRouteResponse{
		TenantId: route.TenantID, ActorUid: route.ActorUID, Zone: route.Zone,
		Endpoint: route.UpstreamURL, RouteEpoch: 1,
	}, nil
}

// The parked check and resume form one critical section. Wake and EnsureActor
// can race, but only the first caller starts a new run.
func (a *actor) resumeActor() *meshv1.RuntimeBinding {
	if a.parked {
		a.resumedFrom = a.actorActivationUID
		a.actorActivationUID = rand.Text()
		if a.runtimeRef == "" {
			a.runtimeRef = rand.Text()
		}
		a.resumes++
		a.parked = false
	}
	return a.binding()
}

func (s *server) Wake(_ context.Context, r *meshv1.WakeRequest) (*meshv1.WakeResponse, error) {
	a := s.byUID[key{r.TenantId, r.ActorUid}]
	if a == nil {
		return nil, notFound
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if r.ActivationId == "" || (r.ActivationId != a.actorActivationUID && r.ActivationId != a.resumedFrom) {
		return nil, notFound
	}
	return &meshv1.WakeResponse{RuntimeBinding: a.resumeActor()}, nil
}

func (s *server) EnsureActor(_ context.Context, r *meshv1.EnsureActorRequest) (*meshv1.EnsureActorResponse, error) {
	a := s.byName[key{r.TenantId, r.ActorId}]
	if a == nil {
		return nil, notFound
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return &meshv1.EnsureActorResponse{RuntimeBinding: a.resumeActor()}, nil
}

func (s *server) Suspend(_ context.Context, r *meshv1.SuspendRequest) (*meshv1.SuspendResponse, error) {
	a := s.byUID[key{r.TenantId, r.ActorUid}]
	if a == nil {
		return nil, notFound
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if r.ActivationId == "" || r.ActivationId != a.actorActivationUID {
		return nil, notFound
	}
	a.parked = true
	a.resumedFrom = ""
	return &meshv1.SuspendResponse{}, nil
}
