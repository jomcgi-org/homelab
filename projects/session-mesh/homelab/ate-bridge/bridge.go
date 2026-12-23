package main

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
	"github.com/jomcgi/homelab/projects/factory/run/ateapi"
	"github.com/jomcgi/homelab/projects/session-mesh/proto/mesh/v1"
	"golang.org/x/sync/singleflight"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type TokenVerifier interface {
	Verify(context.Context, string) (actorjwt.Identity, error)
}

type Config struct {
	TenantID      string
	RouterBaseURL string
	ZoneMap       map[string]string
	TemplateMap   map[string]*ateapi.ObjectRef
	TokenTTL      time.Duration
}

type bridge struct {
	meshv1.UnimplementedRuntimeServiceServer
	meshv1.UnimplementedProvisionerServiceServer
	cfg      Config
	control  ateapi.ControlClient
	verifier TokenVerifier
	flights  singleflight.Group

	mu    sync.Mutex
	byUID map[string]actor
}

// Index entries are snapshots. Only the name and atespace are lookup hints.
// Every use of an actor checks the live UID, including after ResumeActor.
type actor struct {
	uid, space, name string
	version          int64
	state            ateapi.ActorState
	parked           bool
}

var notFound = status.Error(codes.NotFound, "actor not found")

func newBridge(cfg Config, control ateapi.ControlClient, verifier TokenVerifier) (*bridge, error) {
	if cfg.TenantID == "" {
		cfg.TenantID = "homelab"
	}
	if cfg.TokenTTL <= 0 {
		cfg.TokenTTL = 5 * time.Minute
	}
	u, err := url.Parse(cfg.RouterBaseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" ||
		u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, fmt.Errorf("expected an HTTP(S) router base URL")
	}
	cfg.RouterBaseURL = strings.TrimRight(cfg.RouterBaseURL, "/")
	for zone, ref := range cfg.TemplateMap {
		if zone == "" || ref.GetAtespace() == "" || ref.GetName() == "" {
			return nil, fmt.Errorf("each template needs a zone, atespace and name")
		}
	}
	return &bridge{cfg: cfg, control: control, verifier: verifier, byUID: make(map[string]actor)}, nil
}

func (b *bridge) zone(space string) string {
	if zone := b.cfg.ZoneMap[space]; zone != "" {
		return zone
	}
	return space
}

func (a actor) ref() *ateapi.ObjectRef {
	return &ateapi.ObjectRef{Atespace: a.space, Name: a.name}
}

// This ATE API subset exposes the resource version as the activation fence.
func (a actor) activation() string { return fmt.Sprintf("v%d", a.version) }

func (a actor) active() bool {
	return a.state == ateapi.ActorState_ACTOR_STATE_RUNNING || a.state == ateapi.ActorState_ACTOR_STATE_RESUMING
}

func (a actor) binding() *meshv1.RuntimeBinding {
	return &meshv1.RuntimeBinding{ActorUid: a.uid, ActivationId: a.activation(), RuntimeRef: a.space + "/" + a.name}
}

func (b *bridge) upstream(a actor) string {
	return b.cfg.RouterBaseURL + "/actors/" + url.PathEscape(a.uid)
}

func validID(id string) bool {
	return id != "" && id != "." && id != ".." && !strings.ContainsAny(id, "/\\")
}

func (b *bridge) remember(live *ateapi.Actor, ref *ateapi.ObjectRef, uid string, resumed bool) (actor, error) {
	m := live.GetMetadata()
	if !validID(m.GetUid()) || (uid != "" && m.Uid != uid) || m.Atespace != ref.Atespace || m.Name != ref.Name {
		return actor{}, notFound
	}
	a := actor{uid: m.Uid, space: m.Atespace, name: m.Name, version: m.Version, state: live.GetStatus().GetState()}
	b.mu.Lock()
	defer b.mu.Unlock()
	if prev, ok := b.byUID[a.uid]; ok {
		if prev.name != a.name || prev.space != a.space || prev.version > a.version {
			return actor{}, notFound
		}
		a.parked = prev.parked && prev.version == a.version && !resumed
	}
	b.byUID[a.uid] = a
	return a, nil
}

func (b *bridge) get(ctx context.Context, ref *ateapi.ObjectRef, uid string) (actor, error) {
	live, err := b.control.GetActor(ctx, &ateapi.GetActorRequest{Actor: ref})
	if err != nil {
		return actor{}, err
	}
	return b.remember(live, ref, uid, false)
}

func (b *bridge) VerifyCaller(ctx context.Context, req *meshv1.VerifyCallerRequest) (*meshv1.VerifyCallerResponse, error) {
	invalid := status.Error(codes.Unauthenticated, "invalid actor credential")
	id, err := b.verifier.Verify(ctx, req.GetCredential())
	if err != nil || req.GetCredential() == "" || id.ActorUID == "" || id.Atespace == "" || id.ActorName == "" {
		return nil, invalid
	}
	a, err := b.get(ctx, &ateapi.ObjectRef{Atespace: id.Atespace, Name: id.ActorName}, id.ActorUID)
	if status.Code(err) == codes.NotFound {
		return nil, invalid
	}
	if err != nil {
		return nil, err
	}
	zone := b.zone(a.space)
	epoch := uint64(max(a.version, 1))
	return &meshv1.VerifyCallerResponse{
		SessionEpoch: &epoch,
		Principal: &meshv1.Principal{
			TenantId: b.cfg.TenantID, ActorId: a.uid, Zone: zone, RuntimeBinding: a.binding(),
			ExpiresAt: timestamppb.New(time.Now().Add(b.cfg.TokenTTL)),
			AttestedTopics: []*meshv1.Topic{
				{Kind: "role", Key: zone, Source: meshv1.Topic_ATTESTED},
				{Kind: "atespace", Key: a.space, Source: meshv1.Topic_ATTESTED},
			},
		},
	}, nil
}

// ATE addresses actors by name. On a cold start, search the configured
// atespaces and confirm the match with GetActor before using the name.
// Only EnsureActor accepts an unqualified name. A UID takes precedence.
func (b *bridge) find(ctx context.Context, id string, allowName bool) (actor, error) {
	if !validID(id) {
		return actor{}, notFound
	}
	b.mu.Lock()
	cached, ok := b.byUID[id]
	b.mu.Unlock()
	if ok {
		return b.get(ctx, cached.ref(), id)
	}
	spaces := make(map[string]bool)
	for space := range b.cfg.ZoneMap {
		spaces[space] = true
	}
	for _, template := range b.cfg.TemplateMap {
		spaces[template.Atespace] = true
	}
	if len(spaces) == 0 {
		spaces[""] = true
	}
	var named actor
	var ambiguous bool
	for space := range spaces {
		opts := &ateapi.ListOptions{PageSize: 100}
		for pageNumber := 0; ; pageNumber++ {
			if pageNumber == 1000 {
				return actor{}, status.Error(codes.Unavailable, "ATE actor list exceeded page limit")
			}
			page, err := b.control.ListActors(ctx, &ateapi.ListActorsRequest{Atespace: space, Options: opts})
			if err != nil {
				return actor{}, err
			}
			for _, item := range page.GetActors() {
				m := item.GetMetadata()
				if m.GetUid() == "" || m.Atespace == "" || m.Name == "" || (space != "" && m.Atespace != space) {
					continue
				}
				if m.Uid == id {
					return b.get(ctx, &ateapi.ObjectRef{Atespace: m.Atespace, Name: m.Name}, id)
				}
				if allowName && m.Name == id {
					ambiguous = ambiguous || (named.uid != "" && named.uid != m.Uid)
					named = actor{uid: m.Uid, space: m.Atespace, name: m.Name}
				}
			}
			next := page.GetNextPageToken()
			if next == "" {
				break
			}
			if next == opts.PageToken {
				return actor{}, status.Error(codes.Unavailable, "ATE list did not advance")
			}
			opts.PageToken = next
		}
	}
	if ambiguous {
		return actor{}, notFound
	}
	if named.uid != "" {
		return b.get(ctx, named.ref(), named.uid)
	}
	// Only a complete search with no match permits creation.
	return actor{}, nil
}

func (b *bridge) lookup(ctx context.Context, uid string) (actor, error) {
	a, err := b.find(ctx, uid, false)
	if err == nil && a.uid == "" {
		return actor{}, notFound
	}
	return a, err
}

func (b *bridge) ResolveEndpoint(ctx context.Context, req *meshv1.ResolveEndpointRequest) (*meshv1.ResolveEndpointResponse, error) {
	if req.TenantId != b.cfg.TenantID {
		return nil, notFound
	}
	a, err := b.lookup(ctx, req.ActorUid)
	if err != nil {
		return nil, err
	}
	if req.ActivationId != "" && req.ActivationId != a.activation() {
		return nil, notFound
	}
	if a.parked || a.state == ateapi.ActorState_ACTOR_STATE_SUSPENDED {
		return &meshv1.ResolveEndpointResponse{RuntimeBinding: a.binding(), Parked: true}, nil
	}
	if !a.active() {
		return nil, notFound
	}
	return &meshv1.ResolveEndpointResponse{RuntimeBinding: a.binding(), UpstreamUri: b.upstream(a)}, nil
}

// Each UID owns one route for its lifetime. Restores change the activation,
// but neither the route ID nor its ownership epoch.
func (b *bridge) LookupRoute(ctx context.Context, req *meshv1.LookupRouteRequest) (*meshv1.LookupRouteResponse, error) {
	if req.TenantId != b.cfg.TenantID {
		return nil, notFound
	}
	a, err := b.lookup(ctx, req.RouteId)
	if err != nil {
		return nil, err
	}
	return &meshv1.LookupRouteResponse{
		TenantId: b.cfg.TenantID, ActorUid: a.uid, Zone: b.zone(a.space), Endpoint: b.upstream(a), RouteEpoch: 1,
	}, nil
}

// Each bridge serves one tenant. A cancelled waiter must not cancel a shared
// resume. Bound the operation even if all callers leave.
func (b *bridge) activate(ctx context.Context, key string, fn func(context.Context) (actor, error)) (*meshv1.RuntimeBinding, error) {
	result := b.flights.DoChan(key, func() (any, error) {
		work, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		return fn(work)
	})
	select {
	case <-ctx.Done():
		return nil, status.FromContextError(ctx.Err()).Err()
	case r := <-result:
		if r.Err != nil {
			return nil, r.Err
		}
		return r.Val.(actor).binding(), nil
	}
}

func (b *bridge) resume(ctx context.Context, a actor) (actor, error) {
	resp, err := b.control.ResumeActor(ctx, &ateapi.ResumeActorRequest{Actor: a.ref()})
	if err != nil {
		return actor{}, err
	}
	current, err := b.remember(resp.GetActor(), a.ref(), a.uid, true)
	if err == nil && !current.active() {
		return actor{}, status.Error(codes.Unavailable, "ATE actor is not active")
	}
	return current, err
}

func (b *bridge) Wake(ctx context.Context, req *meshv1.WakeRequest) (*meshv1.WakeResponse, error) {
	if req.TenantId != b.cfg.TenantID || !validID(req.ActorUid) || req.ActivationId == "" {
		return nil, notFound
	}
	key := "wake/" + req.ActorUid + "/" + req.ActivationId
	binding, err := b.activate(ctx, key, func(work context.Context) (actor, error) {
		a, err := b.lookup(work, req.ActorUid)
		if err != nil {
			return actor{}, err
		}
		if req.ActivationId != a.activation() {
			return actor{}, notFound
		}
		return b.resume(work, a)
	})
	if err != nil {
		return nil, err
	}
	return &meshv1.WakeResponse{RuntimeBinding: binding}, nil
}

func (b *bridge) EnsureActor(ctx context.Context, req *meshv1.EnsureActorRequest) (*meshv1.EnsureActorResponse, error) {
	if req.TenantId != b.cfg.TenantID || req.ActorId == "" {
		return nil, notFound
	}
	binding, err := b.activate(ctx, "ensure/"+req.ActorId, func(work context.Context) (actor, error) {
		return b.ensure(work, req.ActorId)
	})
	if err != nil {
		return nil, err
	}
	return &meshv1.EnsureActorResponse{RuntimeBinding: binding}, nil
}

// Existing sessions send the durable UID. To provision a new actor, use
// zone/name, or just name when there is exactly one configured template.
func (b *bridge) ensure(ctx context.Context, id string) (actor, error) {
	zone, name, qualified := strings.Cut(id, "/")
	if !qualified {
		a, err := b.find(ctx, id, true)
		if err != nil {
			return actor{}, err
		}
		if a.uid != "" {
			return b.resume(ctx, a)
		}
		if len(b.cfg.TemplateMap) != 1 {
			return actor{}, notFound
		}
		name = id
		for key := range b.cfg.TemplateMap {
			zone = key
		}
	}
	template := b.cfg.TemplateMap[zone]
	if template == nil || !validID(name) {
		return actor{}, notFound
	}
	ref := &ateapi.ObjectRef{Atespace: template.Atespace, Name: name}
	a, err := b.get(ctx, ref, "")
	if status.Code(err) == codes.NotFound {
		created, createErr := b.control.CreateActor(ctx, &ateapi.CreateActorRequest{Actor: &ateapi.Actor{
			Metadata: &ateapi.ResourceMetadata{Atespace: ref.Atespace, Name: ref.Name}, ActorTemplate: template,
		}})
		switch status.Code(createErr) {
		case codes.OK:
			a, err = b.remember(created, ref, "", false)
			if err == nil && a.active() {
				return a, nil
			}
		case codes.AlreadyExists:
			a, err = b.get(ctx, ref, "")
		default:
			return actor{}, createErr
		}
	}
	if err != nil {
		return actor{}, err
	}
	return b.resume(ctx, a)
}

// The control API has no SuspendActor. Park only this version in this
// process. DeleteActor would destroy the durable route owner.
func (b *bridge) Suspend(ctx context.Context, req *meshv1.SuspendRequest) (*meshv1.SuspendResponse, error) {
	if req.TenantId != b.cfg.TenantID || req.ActivationId == "" {
		return nil, notFound
	}
	a, err := b.lookup(ctx, req.ActorUid)
	if err != nil {
		return nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if a.activation() != req.ActivationId || a.version != b.byUID[a.uid].version {
		return nil, notFound
	}
	a.parked = true
	b.byUID[a.uid] = a
	return &meshv1.SuspendResponse{}, nil
}
