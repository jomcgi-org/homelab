package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/jomcgi-org/ate-mesh/proto/mesh/v1"
	"golang.org/x/sync/singleflight"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type httpBackend struct {
	meshv1.UnimplementedRuntimeServiceServer
	meshv1.UnimplementedProvisionerServiceServer
	api, router, tenant, token string
	client                     http.Client
	flights                    singleflight.Group
}

func newHTTPBackend(api, router, tenant, tokenEnv, caFile string) (*httpBackend, error) {
	for _, base := range []string{api, router} {
		u, err := url.Parse(base)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return nil, fmt.Errorf("expected HTTP(S) API and router base URLs")
		}
	}
	if strings.TrimSpace(tenant) == "" {
		return nil, fmt.Errorf("live API requires --tenant-id")
	}
	b := &httpBackend{api: strings.TrimRight(api, "/"), router: strings.TrimRight(router, "/"), tenant: tenant}
	if tokenEnv != "" {
		b.token = strings.TrimSpace(os.Getenv(tokenEnv))
		if b.token == "" {
			return nil, fmt.Errorf("API token environment variable is empty")
		}
	}
	if caFile != "" {
		pem, err := os.ReadFile(caFile)
		if err != nil {
			return nil, fmt.Errorf("read -api-tls-ca: %w", err)
		}
		roots := x509.NewCertPool()
		if !roots.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("no CA certificates in -api-tls-ca")
		}
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}
		b.client.Transport = transport
	}
	b.client.Timeout = 15 * time.Second
	// A redirect could forward the caller credential in the request body.
	b.client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return b, nil
}

func (b *httpBackend) call(ctx context.Context, method, path string, body, result any) error {
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			return status.Error(codes.Internal, "invalid API request")
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, b.api+path, &buf)
	if err != nil {
		return status.Error(codes.Internal, "invalid API URL")
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if b.token != "" {
		req.Header.Set("Authorization", "Bearer "+b.token)
	}
	resp, err := b.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return status.FromContextError(ctx.Err()).Err()
		}
		return status.Error(codes.Unavailable, "runtime API unavailable")
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return status.Error(codes.Unauthenticated, "invalid credential")
	case http.StatusNotFound, http.StatusConflict, http.StatusPreconditionFailed:
		return notFound
	}
	if resp.StatusCode/100 != 2 {
		return status.Errorf(codes.Unavailable, "runtime API returned %d", resp.StatusCode)
	}
	if result != nil && json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(result) != nil {
		return status.Error(codes.Unavailable, "invalid runtime response")
	}
	return nil
}

type runtimeActor struct {
	Tenant     string `json:"tenant_id"`
	UID        string `json:"actor_uid"`
	Activation string `json:"actor_activation_uid"`
	Ref        string `json:"runtime_ref"`
	Parked     bool   `json:"parked"`
}

func (a runtimeActor) binding() *meshv1.RuntimeBinding {
	if a.Ref == "" {
		a.Ref = a.UID
	}
	return &meshv1.RuntimeBinding{ActorUid: a.UID, ActivationId: a.Activation, RuntimeRef: a.Ref}
}

func (b *httpBackend) VerifyCaller(ctx context.Context, r *meshv1.VerifyCallerRequest) (*meshv1.VerifyCallerResponse, error) {
	var v struct {
		runtimeActor
		ID      string          `json:"actor_id"`
		Space   string          `json:"atespace"`
		Groups  []string        `json:"groups"`
		Topics  []topic         `json:"attested_topics"`
		Expires json.RawMessage `json:"expires_at"`
		Epoch   *uint64         `json:"session_epoch"`
	}
	invalid := status.Error(codes.Unauthenticated, "invalid credential")
	if r.GetCredential() == "" {
		return nil, invalid
	}
	if err := b.call(ctx, http.MethodPost, "/v1/auth/verify", map[string]string{"credential": r.Credential}, &v); err != nil {
		return nil, err
	}
	var expires time.Time
	var seconds int64
	if json.Unmarshal(v.Expires, &seconds) == nil {
		expires = time.Unix(seconds, 0)
	} else if json.Unmarshal(v.Expires, &expires) != nil {
		return nil, invalid
	}
	if v.ID == "" {
		v.ID = v.UID
	}
	if v.Tenant != b.tenant || v.ID == "" || v.Space == "" || !expires.After(time.Now()) || !timestamppb.New(expires).IsValid() {
		return nil, invalid
	}
	p := &meshv1.Principal{TenantId: b.tenant, ActorId: v.ID, Zone: v.Space, Groups: v.Groups, ExpiresAt: timestamppb.New(expires)}
	for _, t := range v.Topics {
		p.AttestedTopics = append(p.AttestedTopics, &meshv1.Topic{Kind: t.Kind, Key: t.Key, Source: meshv1.Topic_ATTESTED})
	}
	if v.Activation != "" {
		if v.UID == "" {
			return nil, invalid
		}
		p.RuntimeBinding = v.binding()
	}
	return &meshv1.VerifyCallerResponse{Principal: p, SessionEpoch: v.Epoch}, nil
}

func validID(id string) bool {
	return id != "" && id != "." && id != ".." && !strings.ContainsAny(id, "/\\")
}

func (b *httpBackend) ResolveEndpoint(ctx context.Context, r *meshv1.ResolveEndpointRequest) (*meshv1.ResolveEndpointResponse, error) {
	if r.TenantId != b.tenant || !validID(r.ActorUid) || (r.Endpoint != "" && !validID(r.Endpoint)) {
		return nil, notFound
	}
	var a runtimeActor
	if err := b.call(ctx, http.MethodGet, "/v1/actors/"+url.PathEscape(r.ActorUid), nil, &a); err != nil {
		return nil, err
	}
	if a.Tenant != b.tenant || a.UID != r.ActorUid || (r.ActivationId != "" && a.Activation != r.ActivationId) {
		return nil, notFound
	}
	upstream := b.router + "/actors/" + url.PathEscape(a.UID)
	if r.Endpoint != "" {
		upstream += "/" + url.PathEscape(r.Endpoint)
	}
	return &meshv1.ResolveEndpointResponse{RuntimeBinding: a.binding(), UpstreamUri: upstream, Parked: a.Parked || a.Activation == ""}, nil
}

func (b *httpBackend) LookupRoute(ctx context.Context, r *meshv1.LookupRouteRequest) (*meshv1.LookupRouteResponse, error) {
	if r.TenantId != b.tenant || !validID(r.RouteId) {
		return nil, notFound
	}
	var route struct {
		routeSpec
		Space      string   `json:"atespace"`
		Endpoint   string   `json:"endpoint"`
		Epoch      uint64   `json:"route_epoch"`
		Principals []string `json:"allow_principals"`
		Groups     []string `json:"allow_groups"`
	}
	if err := b.call(ctx, http.MethodGet, "/v1/routes/"+url.PathEscape(r.RouteId), nil, &route); err != nil {
		return nil, err
	}
	if route.TenantID != b.tenant || !validID(route.ActorUID) || (route.RouteID != "" && route.RouteID != r.RouteId) {
		return nil, notFound
	}
	if route.Zone == "" {
		route.Zone = route.Space
	}
	if route.Endpoint == "" {
		route.Endpoint = route.UpstreamURL
	}
	return &meshv1.LookupRouteResponse{
		TenantId: b.tenant, ActorUid: route.ActorUID, Zone: route.Zone,
		Endpoint: route.Endpoint, RouteEpoch: route.Epoch,
		AllowPrincipals: route.Principals, AllowGroups: route.Groups,
	}, nil
}

// A backend belongs to one tenant. Only Wake has an activation fence.
// The runtime checks that fence atomically and can replay a completed resume.
func (b *httpBackend) activate(ctx context.Context, tenant, uid, activation, requestID string) (*meshv1.RuntimeBinding, error) {
	if tenant != b.tenant || !validID(uid) {
		return nil, notFound
	}
	result := b.flights.DoChan(url.QueryEscape(uid)+":"+url.QueryEscape(activation), func() (any, error) {
		path := "/v1/actors/ensure"
		body := map[string]string{"tenant_id": tenant, "actor_uid": uid}
		if activation != "" {
			path = "/v1/actors/" + url.PathEscape(uid) + "/resume"
			body["actor_activation_uid"] = activation
		} else {
			body["request_id"] = requestID
		}
		var a runtimeActor
		if err := b.call(ctx, http.MethodPost, path, body, &a); err != nil {
			return nil, err
		}
		if a.Tenant != tenant || a.UID != uid {
			return nil, notFound
		}
		if a.Parked || a.Activation == "" {
			return nil, status.Error(codes.Unavailable, "actor is not active")
		}
		return a, nil
	})
	select {
	case <-ctx.Done():
		return nil, status.FromContextError(ctx.Err()).Err()
	case res := <-result:
		if res.Err != nil {
			return nil, res.Err
		}
		return res.Val.(runtimeActor).binding(), nil
	}
}

func (b *httpBackend) Wake(ctx context.Context, r *meshv1.WakeRequest) (*meshv1.WakeResponse, error) {
	if r.ActivationId == "" {
		return nil, notFound
	}
	binding, err := b.activate(ctx, r.TenantId, r.ActorUid, r.ActivationId, "")
	if err != nil {
		return nil, err
	}
	return &meshv1.WakeResponse{RuntimeBinding: binding}, nil
}

func (b *httpBackend) EnsureActor(ctx context.Context, r *meshv1.EnsureActorRequest) (*meshv1.EnsureActorResponse, error) {
	binding, err := b.activate(ctx, r.TenantId, r.ActorId, "", r.RequestId)
	if err != nil {
		return nil, err
	}
	return &meshv1.EnsureActorResponse{RuntimeBinding: binding}, nil
}

func (b *httpBackend) Suspend(ctx context.Context, r *meshv1.SuspendRequest) (*meshv1.SuspendResponse, error) {
	if r.ActivationId == "" {
		return nil, notFound
	}
	if _, err := b.ResolveEndpoint(ctx, &meshv1.ResolveEndpointRequest{TenantId: r.TenantId, ActorUid: r.ActorUid, ActivationId: r.ActivationId}); err != nil {
		return nil, err
	}
	body := map[string]string{"tenant_id": r.TenantId, "actor_activation_uid": r.ActivationId}
	if err := b.call(ctx, http.MethodPost, "/v1/actors/"+url.PathEscape(r.ActorUid)+"/suspend", body, nil); err != nil {
		return nil, err
	}
	return &meshv1.SuspendResponse{}, nil
}

// ComputeSample carries cumulative host counters. The meter takes the CPU
// maximum for each actor and activation across batches and replays.
type ComputeSample struct {
	ActorUID     string            `json:"actor_uid"`
	ActivationID string            `json:"activation_id"`
	SessionID    string            `json:"session_id"`
	TraceID      string            `json:"trace_id"`
	Subjects     []*meshv1.Subject `json:"subjects"`
	WallSec      uint64            `json:"wall_sec"`
	CPUMs        uint64            `json:"cpu_ms"`
	MemoryMiBSec uint64            `json:"memory_mib_sec"`
	SnapshotMiB  uint64            `json:"snapshot_mib"`
	EgressBytes  uint64            `json:"egress_bytes"`
	PoolClass    string            `json:"pool_class"`
}

func (b *httpBackend) EmitComputeSamples(ctx context.Context, meter meshv1.MeterServiceClient, samples []ComputeSample) error {
	if len(samples) == 0 {
		return nil
	}
	req := &meshv1.EmitUsageRequest{}
	for _, s := range samples {
		if s.ActorUID == "" || s.ActivationID == "" || s.SessionID == "" || len(s.Subjects) == 0 {
			return status.Error(codes.InvalidArgument, "missing compute attribution")
		}
		for _, subject := range s.Subjects {
			if subject.GetKind() == "" || subject.GetId() == "" || (subject.Kind == "tenant" && subject.Id != b.tenant) {
				return status.Error(codes.InvalidArgument, "invalid compute subject")
			}
		}
		event := &meshv1.UsageEvent{
			ActorUid: s.ActorUID, ActivationId: s.ActivationID,
			SessionId: s.SessionID, TraceId: s.TraceID, Subjects: s.Subjects,
			Kind: &meshv1.UsageEvent_Infra{Infra: &meshv1.InfraUsage{
				WallSec: s.WallSec, CpuMs: s.CPUMs, MemoryMibSec: s.MemoryMiBSec,
				SnapshotMib: s.SnapshotMiB, EgressBytes: s.EgressBytes, PoolClass: s.PoolClass,
			}},
		}
		wire, err := (proto.MarshalOptions{Deterministic: true}).Marshal(event)
		if err != nil {
			return err
		}
		event.UsageEventId = fmt.Sprintf("infra-%x", sha256.Sum256(append([]byte(b.tenant+"\x00"), wire...)))
		req.UsageEvents = append(req.UsageEvents, event)
	}
	_, err := meter.EmitUsage(ctx, req, grpc.WaitForReady(true))
	return err
}

// Only the host supplies stdin. Never accept samples over the caller RPCs.
func (b *httpBackend) streamComputeSamples(ctx context.Context, in io.Reader, meter meshv1.MeterServiceClient) error {
	dec := json.NewDecoder(in)
	for {
		var s ComputeSample
		if err := dec.Decode(&s); err == io.EOF {
			return nil
		} else if err != nil {
			return status.Error(codes.InvalidArgument, "invalid compute sample")
		}
		// Apply backpressure during outages. If the acknowledgement was lost,
		// the meter deduplicates the same sample on retry.
		for {
			attempt, cancel := context.WithTimeout(ctx, 15*time.Second)
			err := b.EmitComputeSamples(attempt, meter, []ComputeSample{s})
			cancel()
			if err == nil {
				break
			}
			if status.Code(err) != codes.Unavailable && status.Code(err) != codes.DeadlineExceeded {
				return err
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Second):
			}
		}
	}
}
