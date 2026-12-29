package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"maps"
	"math"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jomcgi-org/ate-mesh/proto/mesh/v1"
	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
	"github.com/jomcgi/homelab/projects/factory/run/ateapi"
	"golang.org/x/sync/singleflight"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type TokenVerifier interface {
	Verify(context.Context, string) (actorjwt.Identity, error)
}

type Config struct {
	TenantID        string
	RouterBaseURL   string
	RouterMode      string
	ZoneMap         map[string]string
	ServiceCallers  map[string]string
	TemplateMap     map[string]*ateapi.ObjectRef
	HumanAdminZones []string
	// EgressPolicyMap holds the egress rules of each actor that EnsureActor
	// starts from the template of a zone. ATE sets the policy metadata. A policy
	// without rules denies all egress.
	EgressPolicyMap map[string]*ateapi.EgressPolicy
	// ClusterDomain is appended to cluster-relative .svc hostnames in
	// EgressPolicyMap so Substrate matches both short and FQDN service names.
	ClusterDomain string
	// PoolMap names the WorkerPool of each atespace whose wakes raise demand.
	PoolMap map[string]poolRef
	// WakeDemandTTL keeps the demand of a wake that waits for a worker.
	WakeDemandTTL time.Duration
	// WakeHandoffGrace keeps the demand after a resume, until the census of
	// live actors counts the actor.
	WakeHandoffGrace time.Duration
	// ResumeRetryTimeout bounds the wait of one resume for a worker.
	ResumeRetryTimeout time.Duration
}

const (
	defaultWakeDemandTTL      = 120 * time.Second
	defaultWakeHandoffGrace   = 45 * time.Second
	defaultResumeRetryTimeout = 90 * time.Second
)

type bridge struct {
	meshv1.UnimplementedRuntimeServiceServer
	meshv1.UnimplementedProvisionerServiceServer
	cfg             Config
	control         ateapi.ControlClient
	verifier        TokenVerifier
	serviceVerifier ServiceCallerVerifier
	flights         singleflight.Group
	now             func() time.Time
	demand          *wakeDemand

	// flightTimeout bounds one shared wake or ensure.
	flightTimeout                     time.Duration
	resumeBackoff, resumeBackoffLimit time.Duration

	mu    sync.Mutex
	byUID map[string]actor
	// suspends counts the Suspend calls, and suspendGen holds the count at the
	// last Suspend of each UID. A wake that read an older count is stale.
	suspends    uint64
	suspendGen  map[string]uint64
	activeWakes map[string]map[*activeWake]struct{}
}

// activeWake is one resume in progress. done closes when it ends.
type activeWake struct {
	cancel            context.CancelFunc
	done              chan struct{}
	sourceActivation  string
	resumedActivation string
}

// Index entries are snapshots. Only the name and atespace are lookup hints.
// Every use of an actor checks the live UID, including after ResumeActor.
type actor struct {
	uid, space, name            string
	version                     int64
	state                       ateapi.ActorState
	activationUID, workerPodUID string
	workerEpoch                 int64
}

var notFound = status.Error(codes.NotFound, "actor not found")

// ATE permits one egress policy for each actor, with this name.
const egressPolicyName = "default"

var hexRouteID = regexp.MustCompile(`^[0-9a-f]{32}$`)

// actorUIDFromRoute maps the 32 hex digits of a mesh hostname to the
// hyphenated UUID that ATE gives an actor. Other route IDs stay as they are.
func actorUIDFromRoute(id string) string {
	if !hexRouteID.MatchString(id) {
		return id
	}
	return id[:8] + "-" + id[8:12] + "-" + id[12:16] + "-" + id[16:20] + "-" + id[20:]
}

// parseEgressPolicyMap reads a JSON object of zone to protojson EgressPolicy.
// protojson refuses unknown fields, so a misspelled rule stops the bridge.
// "rules": [] denies all egress. A policy without the key is an error, so that
// a mistake in the values does not look like that choice.
func parseEgressPolicyMap(raw string) (map[string]*ateapi.EgressPolicy, error) {
	var zones map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &zones); err != nil {
		return nil, err
	}
	policies := make(map[string]*ateapi.EgressPolicy, len(zones))
	for zone, body := range zones {
		policy := &ateapi.EgressPolicy{}
		if err := protojson.Unmarshal(body, policy); err != nil {
			return nil, fmt.Errorf("zone %q: %w", zone, err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(body, &fields); err != nil {
			return nil, fmt.Errorf("zone %q: %w", zone, err)
		}
		if rules, ok := fields["rules"]; !ok || string(rules) == "null" {
			return nil, fmt.Errorf("zone %q: rules is required; use [] to deny all egress", zone)
		}
		policies[zone] = policy
	}
	return policies, nil
}

// expandClusterHostnames clones policy and adds "<host>.<domain>" alongside
// each cluster-relative ".svc" hostname so Substrate matches both forms.
func expandClusterHostnames(policy *ateapi.EgressPolicy, domain string) *ateapi.EgressPolicy {
	cloned := proto.Clone(policy).(*ateapi.EgressPolicy)
	domain = strings.Trim(domain, ".")
	if domain == "" {
		return cloned
	}
	for _, rule := range cloned.GetRules() {
		httpRule := rule.GetHttp()
		if httpRule == nil || len(httpRule.Hostnames) == 0 {
			continue
		}
		var expanded []string
		for _, host := range httpRule.Hostnames {
			if strings.HasSuffix(host, ".svc") {
				fqdn := host + "." + domain
				if !slices.Contains(expanded, fqdn) {
					expanded = append(expanded, fqdn)
				}
			}
			if !slices.Contains(expanded, host) {
				expanded = append(expanded, host)
			}
		}
		httpRule.Hostnames = expanded
	}
	return cloned
}

func newBridge(cfg Config, control ateapi.ControlClient, verifier TokenVerifier) (*bridge, error) {
	if cfg.TenantID == "" {
		cfg.TenantID = "homelab"
	}
	if cfg.ClusterDomain == "" {
		cfg.ClusterDomain = "cluster.local"
	}
	if len(cfg.ZoneMap) == 0 {
		return nil, fmt.Errorf("an explicit atespace to zone map is required")
	}
	for space, zone := range cfg.ZoneMap {
		if !validID(space) || !validID(zone) || strings.TrimSpace(zone) != zone || zone == "human_operator" || slices.Contains(cfg.HumanAdminZones, zone) {
			return nil, fmt.Errorf("invalid or human-only actor zone for %q", space)
		}
	}
	for caller, zone := range cfg.ServiceCallers {
		ns, sa, ok := strings.Cut(caller, "/")
		if !ok || !validID(ns) || !validID(sa) || !validID(zone) || strings.TrimSpace(zone) != zone || zone == "human_operator" || slices.Contains(cfg.HumanAdminZones, zone) {
			return nil, fmt.Errorf("invalid or human-only service caller zone for %q", caller)
		}
	}
	u, err := url.Parse(cfg.RouterBaseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" ||
		u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, fmt.Errorf("expected an HTTP(S) router base URL")
	}
	cfg.RouterBaseURL = strings.TrimRight(cfg.RouterBaseURL, "/")
	if cfg.RouterMode != "" && cfg.RouterMode != "path" && cfg.RouterMode != "header" {
		return nil, fmt.Errorf("invalid router mode %q: expected path or header", cfg.RouterMode)
	}
	for zone, ref := range cfg.TemplateMap {
		if zone == "" || cfg.ZoneMap[ref.GetAtespace()] != zone || ref.GetName() == "" {
			return nil, fmt.Errorf("each template needs a zone, atespace and name")
		}
	}
	if err := validatePoolMap(cfg.PoolMap, cfg.ZoneMap); err != nil {
		return nil, err
	}
	for _, d := range []struct {
		value    *time.Duration
		fallback time.Duration
	}{
		{&cfg.WakeDemandTTL, defaultWakeDemandTTL},
		{&cfg.WakeHandoffGrace, defaultWakeHandoffGrace},
		{&cfg.ResumeRetryTimeout, defaultResumeRetryTimeout},
	} {
		if *d.value < 0 {
			return nil, fmt.Errorf("wake and resume durations must not be negative")
		}
		if *d.value == 0 {
			*d.value = d.fallback
		}
	}
	expandedPolicies := make(map[string]*ateapi.EgressPolicy, len(cfg.EgressPolicyMap))
	for zone, policy := range cfg.EgressPolicyMap {
		// Only a zone with a template starts actors, so a policy for another
		// zone would never apply.
		if cfg.TemplateMap[zone] == nil {
			return nil, fmt.Errorf("egress policy for zone %q needs a template for that zone", zone)
		}
		// ensureEgressPolicy writes nothing for nil, so the actor would keep the
		// rules of an earlier configuration. A policy without rules removes them.
		if policy == nil {
			return nil, fmt.Errorf("egress policy for zone %q is missing", zone)
		}
		expandedPolicies[zone] = expandClusterHostnames(policy, cfg.ClusterDomain)
	}
	cfg.EgressPolicyMap = expandedPolicies
	b := &bridge{
		now: time.Now, cfg: cfg, control: control, verifier: verifier, byUID: make(map[string]actor),
		suspendGen: make(map[string]uint64), activeWakes: make(map[string]map[*activeWake]struct{}),
		flightTimeout: max(cfg.ResumeRetryTimeout+10*time.Second, 30*time.Second),
		resumeBackoff: 500 * time.Millisecond, resumeBackoffLimit: 5 * time.Second,
	}
	b.demand = &wakeDemand{
		pools: cfg.PoolMap, now: func() time.Time { return b.now() }, deadlines: make(map[demandKey]time.Time),
	}
	return b, nil
}

// actorjwt.Verify verifies exp but its Identity omits it. Decode the same
// signed payload only after verification, with actorjwt's NumericDate type.
func verifiedExpiry(raw string) (time.Time, error) {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return time.Time{}, fmt.Errorf("invalid JWT")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	var c struct {
		Expiry *float64 `json:"exp"`
	}
	if err != nil || json.Unmarshal(payload, &c) != nil || c.Expiry == nil || *c.Expiry <= 0 || *c.Expiry >= 253402300800 {
		return time.Time{}, fmt.Errorf("invalid JWT expiry")
	}
	sec, frac := math.Modf(*c.Expiry)
	return time.Unix(int64(sec), int64(frac*1e9)), nil
}

func (a actor) ref() *ateapi.ObjectRef {
	return &ateapi.ObjectRef{Atespace: a.space, Name: a.name}
}

func (a actor) activation() string {
	if a.activationUID != "" {
		return a.activationUID
	}
	// Older workers identify the running assignment by pod and epoch.
	if a.active() && a.workerPodUID != "" {
		return fmt.Sprintf("w:%s:%d", a.workerPodUID, a.workerEpoch)
	}
	return fmt.Sprintf("v%d", a.version)
}

func (a actor) active() bool {
	return a.state == ateapi.ActorState_ACTOR_STATE_RUNNING || a.state == ateapi.ActorState_ACTOR_STATE_RESUMING
}

func (a actor) binding() *meshv1.RuntimeBinding {
	return &meshv1.RuntimeBinding{ActorUid: a.uid, ActivationId: a.activation(), RuntimeRef: a.space + "/" + a.name}
}

func (b *bridge) upstream(a actor) string {
	if b.cfg.RouterMode == "header" {
		// The mesh sets ate-target-actor from the binding's RuntimeRef.
		return b.cfg.RouterBaseURL
	}
	return b.cfg.RouterBaseURL + "/actors/" + url.PathEscape(a.uid)
}

func validID(id string) bool {
	return id != "" && id != "." && id != ".." && !strings.ContainsAny(id, "/\\")
}

func (b *bridge) remember(live *ateapi.Actor, ref *ateapi.ObjectRef, uid string) (actor, error) {
	m := live.GetMetadata()
	if !validID(m.GetUid()) || (uid != "" && m.Uid != uid) || m.Atespace != ref.Atespace || m.Name != ref.Name {
		return actor{}, notFound
	}
	assignment := live.GetStatus().GetWorkerAssignment()
	a := actor{
		uid: m.Uid, space: m.Atespace, name: m.Name, version: m.Version, state: live.GetStatus().GetState(),
		activationUID: assignment.GetActorActivationUid(),
		workerPodUID:  assignment.GetWorkerPodUid(),
		workerEpoch:   assignment.GetWorkerEpoch(),
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if prev, ok := b.byUID[a.uid]; ok {
		if prev.name != a.name || prev.space != a.space || prev.version > a.version {
			return actor{}, notFound
		}
	}
	b.byUID[a.uid] = a
	return a, nil
}

func (b *bridge) get(ctx context.Context, ref *ateapi.ObjectRef, uid string) (actor, error) {
	live, err := b.control.GetActor(ctx, &ateapi.GetActorRequest{Actor: ref})
	if err != nil {
		return actor{}, err
	}
	return b.remember(live, ref, uid)
}

func (b *bridge) VerifyCaller(ctx context.Context, req *meshv1.VerifyCallerRequest) (*meshv1.VerifyCallerResponse, error) {
	invalid := status.Error(codes.Unauthenticated, "invalid actor credential")
	raw := req.GetCredential()
	if raw == "" {
		return nil, invalid
	}
	id, err := b.verifier.Verify(ctx, raw)
	if err != nil || id.ActorUID == "" || id.Atespace == "" || id.ActorName == "" {
		if b.serviceVerifier != nil && len(b.cfg.ServiceCallers) > 0 {
			return b.verifyServiceCaller(ctx, raw)
		}
		return nil, invalid
	}
	zone := b.cfg.ZoneMap[id.Atespace]
	if zone == "" {
		return nil, invalid
	}
	expiry, err := verifiedExpiry(raw)
	if err != nil || !b.now().Before(expiry) {
		return nil, invalid
	}
	a, err := b.get(ctx, &ateapi.ObjectRef{Atespace: id.Atespace, Name: id.ActorName}, id.ActorUID)
	if status.Code(err) == codes.NotFound {
		return nil, invalid
	}
	if err != nil {
		return nil, err
	}
	if !b.now().Before(expiry) {
		return nil, invalid
	}
	epoch := uint64(max(a.version, 1))
	return &meshv1.VerifyCallerResponse{
		SessionEpoch: &epoch,
		Principal: &meshv1.Principal{
			TenantId: b.cfg.TenantID, ActorId: a.uid, Zone: zone, RuntimeBinding: a.binding(),
			ExpiresAt: timestamppb.New(expiry),
			AttestedTopics: []*meshv1.Topic{
				{Kind: "role", Key: zone, Source: meshv1.Topic_ATTESTED},
				{Kind: "atespace", Key: a.space, Source: meshv1.Topic_ATTESTED},
			},
		},
	}, nil
}

func (b *bridge) verifyServiceCaller(ctx context.Context, raw string) (*meshv1.VerifyCallerResponse, error) {
	invalid := status.Error(codes.Unauthenticated, "invalid actor credential")
	sc, err := b.serviceVerifier.VerifyService(ctx, raw)
	if err != nil {
		if status.Code(err) == codes.Unavailable {
			return nil, err
		}
		return nil, invalid
	}
	key := sc.namespace + "/" + sc.serviceAccount
	zone := b.cfg.ServiceCallers[key]
	if zone == "" || zone == "human_operator" || slices.Contains(b.cfg.HumanAdminZones, zone) || !b.now().Before(sc.expiry) {
		return nil, invalid
	}
	actorID := "svc:" + sc.namespace + ":" + sc.serviceAccount
	activation := sc.podUID
	if activation == "" {
		activation = sc.podName
	}
	epoch := uint64(1)
	return &meshv1.VerifyCallerResponse{
		SessionEpoch: &epoch,
		Principal: &meshv1.Principal{
			TenantId: b.cfg.TenantID,
			ActorId:  actorID,
			Zone:     zone,
			// An app sees the groups of a caller, not its zone. The prefix keeps
			// this group apart from the groups of the identity provider.
			Groups: []string{"mesh-zone:" + zone},
			RuntimeBinding: &meshv1.RuntimeBinding{
				ActorUid:     actorID,
				ActivationId: activation,
				RuntimeRef:   key + "/" + sc.podName,
			},
			ExpiresAt: timestamppb.New(sc.expiry),
			AttestedTopics: []*meshv1.Topic{
				{Kind: "role", Key: zone, Source: meshv1.Topic_ATTESTED},
				{Kind: "service", Key: key, Source: meshv1.Topic_ATTESTED},
			},
		},
	}, nil
}

// ATE addresses actors by name. On a cold start, search the configured
// atespaces and confirm the match with GetActor before using the name.
func (b *bridge) lookup(ctx context.Context, id string) (actor, error) {
	if !validID(id) {
		return actor{}, notFound
	}
	b.mu.Lock()
	cached, ok := b.byUID[id]
	b.mu.Unlock()
	if ok {
		return b.get(ctx, cached.ref(), id)
	}
	// One atespace that is absent or closed to the bridge must not hide the
	// actors of the others.
	var failed error
	for _, space := range slices.Sorted(maps.Keys(b.cfg.ZoneMap)) {
		ref, err := b.findInSpace(ctx, space, id)
		switch status.Code(err) {
		case codes.OK:
			if ref != nil {
				return b.get(ctx, ref, id)
			}
		case codes.NotFound:
		case codes.PermissionDenied:
			log.Printf("actor lookup skipped atespace %s: %v", space, err)
		default:
			if failed == nil {
				failed = err
			}
		}
	}
	if failed != nil {
		return actor{}, failed
	}
	return actor{}, notFound
}

// findInSpace returns nil when the atespace has no actor with this UID.
func (b *bridge) findInSpace(ctx context.Context, space, id string) (*ateapi.ObjectRef, error) {
	opts := &ateapi.ListOptions{PageSize: 100}
	for range 1000 {
		page, err := b.control.ListActors(ctx, &ateapi.ListActorsRequest{Atespace: space, Options: opts})
		if err != nil {
			return nil, err
		}
		for _, item := range page.GetActors() {
			m := item.GetMetadata()
			if m.GetUid() == id && m.GetAtespace() == space && m.GetName() != "" {
				return &ateapi.ObjectRef{Atespace: m.Atespace, Name: m.Name}, nil
			}
		}
		next := page.GetNextPageToken()
		if next == "" {
			return nil, nil
		}
		if next == opts.PageToken {
			return nil, status.Error(codes.Unavailable, "ATE list did not advance")
		}
		opts.PageToken = next
	}
	return nil, status.Error(codes.Unavailable, "ATE actor list exceeded page limit")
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
	if a.state == ateapi.ActorState_ACTOR_STATE_SUSPENDED {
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
	a, err := b.lookup(ctx, actorUIDFromRoute(req.RouteId))
	if err != nil {
		return nil, err
	}
	return &meshv1.LookupRouteResponse{
		TenantId: b.cfg.TenantID, ActorUid: a.uid, Zone: b.cfg.ZoneMap[a.space], Endpoint: b.upstream(a), RouteEpoch: 1,
	}, nil
}

// Each bridge serves one tenant. A cancelled waiter must not cancel a shared
// resume. Bound the operation even if all callers leave.
func (b *bridge) activate(ctx context.Context, key string, fn func(context.Context) (actor, error)) (*meshv1.RuntimeBinding, error) {
	result := b.flights.DoChan(key, func() (any, error) {
		work, cancel := context.WithTimeout(context.WithoutCancel(ctx), b.flightTimeout)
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

func (b *bridge) egressPolicyFor(a actor) *ateapi.EgressPolicy {
	zone := b.cfg.ZoneMap[a.space]
	template := b.cfg.TemplateMap[zone]
	if template == nil || template.GetAtespace() != a.space {
		return nil
	}
	return b.cfg.EgressPolicyMap[zone]
}

var errSuspended = status.Error(codes.Aborted, "a suspend replaced this wake")

// suspendCount fences a wake. Read it before the lookup of the actor, so a
// Suspend between the lookup and the resume also makes the wake stale.
func (b *bridge) suspendCount() uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.suspends
}

// beginWake registers a resume of an inactive actor, so that Suspend can stop
// it. The caller must call end.
func (b *bridge) beginWake(ctx context.Context, uid, sourceActivation string, gen uint64) (_ context.Context, _ *activeWake, end func(), err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.suspendGen[uid] > gen {
		return nil, nil, nil, errSuspended
	}
	ctx, cancel := context.WithCancel(ctx)
	w := &activeWake{cancel: cancel, done: make(chan struct{}), sourceActivation: sourceActivation}
	if b.activeWakes[uid] == nil {
		b.activeWakes[uid] = make(map[*activeWake]struct{})
	}
	b.activeWakes[uid][w] = struct{}{}
	return ctx, w, func() {
		cancel()
		b.mu.Lock()
		defer b.mu.Unlock()
		delete(b.activeWakes[uid], w)
		if len(b.activeWakes[uid]) == 0 {
			delete(b.activeWakes, uid)
		}
		close(w.done)
	}, nil
}

// holdDemand holds mu, so a stale wake cannot restore demand that a Suspend
// removed.
func (b *bridge) holdDemand(a actor, gen uint64, ttl time.Duration) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.suspendGen[a.uid] > gen {
		return errSuspended
	}
	b.demand.hold(a, ttl)
	return nil
}

// stopWakes makes each earlier wake of the actor stale, cancels those in
// progress and waits for their end. It returns any replacement activation IDs
// produced by stopped wakes that started from reqActivation.
func (b *bridge) stopWakes(ctx context.Context, a actor, reqActivation string) ([]string, error) {
	b.mu.Lock()
	b.suspends++
	b.suspendGen[a.uid] = b.suspends
	stopped := slices.Collect(maps.Keys(b.activeWakes[a.uid]))
	for _, w := range stopped {
		w.cancel()
	}
	b.demand.clear(a)
	b.mu.Unlock()
	var replaced []string
	for _, w := range stopped {
		select {
		case <-w.done:
			if w.sourceActivation == reqActivation && w.resumedActivation != "" {
				replaced = append(replaced, w.resumedActivation)
			}
		case <-ctx.Done():
			return nil, status.FromContextError(ctx.Err()).Err()
		}
	}
	return replaced, nil
}

// clearIdleDemand keeps the demand of a wake that began after the Suspend.
func (b *bridge) clearIdleDemand(a actor) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.activeWakes[a.uid]) == 0 {
		b.demand.clear(a)
	}
}

// resume needs the suspendCount from before the lookup of the actor.
func (b *bridge) resume(ctx context.Context, a actor, gen uint64) (actor, error) {
	if a.uid == "" || a.version <= 0 {
		return actor{}, status.Error(codes.FailedPrecondition, "ATE resume requires UID and version preconditions")
	}
	if b.stale(a.uid, gen) {
		return actor{}, errSuspended
	}
	// Reconcile the template atespace's egress policy on every Wake and
	// EnsureActor before resuming, while leaving other atespaces in the same
	// zone untouched.
	if err := b.ensureEgressPolicy(ctx, a.ref(), b.egressPolicyFor(a)); err != nil {
		return actor{}, err
	}
	if a.active() {
		// The census of live actors counts it already, so it needs no demand
		// and does not register as an active wake.
		if b.stale(a.uid, gen) {
			return actor{}, errSuspended
		}
		return a, nil
	}
	ctx, w, end, err := b.beginWake(ctx, a.uid, a.activation(), gen)
	if err != nil {
		return actor{}, err
	}
	defer end()
	current, err := b.resumeActor(ctx, a, gen, w)
	if err != nil && b.stale(a.uid, gen) {
		return actor{}, errSuspended
	}
	return current, err
}

func (b *bridge) resumeActor(ctx context.Context, a actor, gen uint64, w *activeWake) (actor, error) {
	current, err := b.resumeWithRetry(ctx, a, gen)
	switch status.Code(err) {
	case codes.OK:
		w.resumedActivation = current.activation()
		err = b.holdDemand(a, gen, b.cfg.WakeHandoffGrace)
	case codes.ResourceExhausted, codes.Unavailable, codes.DeadlineExceeded, codes.Canceled:
		// The caller tries again. The demand stays, so the pool can get its
		// first worker between the tries.
	default:
		// After a Suspend, the demand can belong to a later wake.
		if !b.stale(a.uid, gen) {
			b.demand.clear(a)
		}
	}
	return current, err
}

func (b *bridge) stale(uid string, gen uint64) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.suspendGen[uid] > gen
}

// resumeWithRetry waits for a worker. A pool that scales to zero has none when
// the wake arrives, and the demand of this actor is what starts one.
func (b *bridge) resumeWithRetry(ctx context.Context, a actor, gen uint64) (actor, error) {
	ctx, cancel := context.WithTimeout(ctx, b.cfg.ResumeRetryTimeout)
	defer cancel()
	backoff := b.resumeBackoff
	var last error
	for {
		if last != nil {
			timer := time.NewTimer(backoff)
			select {
			case <-ctx.Done():
				timer.Stop()
				return actor{}, last
			case <-timer.C:
			}
			backoff = min(2*backoff, b.resumeBackoffLimit)
			// Another wake can have resumed the actor or moved its version.
			fresh, err := b.get(ctx, a.ref(), a.uid)
			if err != nil {
				if timedOut(ctx, err) {
					return actor{}, last
				}
				if !waitsForWorker(err) {
					return actor{}, err
				}
				last = err
				continue
			}
			if a = fresh; a.active() {
				return a, nil
			}
		}
		// Each attempt renews the demand before ATE looks for a worker.
		if err := b.holdDemand(a, gen, b.cfg.WakeDemandTTL); err != nil {
			return actor{}, err
		}
		resp, err := b.control.ResumeActor(ctx, &ateapi.ResumeActorRequest{
			Actor:   a.ref(),
			Options: &ateapi.ResumeActorRequest_Options{Version: a.version, Uid: a.uid},
		})
		if err == nil {
			current, err := b.remember(resp.GetActor(), a.ref(), a.uid)
			if err != nil {
				return actor{}, err
			}
			if !current.active() {
				return actor{}, status.Error(codes.Unavailable, "ATE actor is not active")
			}
			return current, nil
		}
		switch code := status.Code(err); {
		case waitsForWorker(err):
			last = err
		case code == codes.FailedPrecondition || code == codes.Aborted:
			// A concurrent wake of the same actor can have won.
			if fresh, getErr := b.get(ctx, a.ref(), a.uid); getErr == nil && fresh.active() {
				return fresh, nil
			}
			return actor{}, err
		case timedOut(ctx, err) && last != nil:
			// The last refusal says more than the deadline that ended the wait.
			return actor{}, last
		default:
			return actor{}, err
		}
	}
}

// timedOut also reads the code, because gRPC can report the deadline a moment
// before ctx does.
func timedOut(ctx context.Context, err error) bool {
	return ctx.Err() != nil || status.Code(err) == codes.DeadlineExceeded
}

func waitsForWorker(err error) bool {
	code := status.Code(err)
	return code == codes.ResourceExhausted || code == codes.Unavailable
}

func (b *bridge) Wake(ctx context.Context, req *meshv1.WakeRequest) (*meshv1.WakeResponse, error) {
	if req.TenantId != b.cfg.TenantID || !validID(req.ActorUid) || req.ActivationId == "" {
		return nil, notFound
	}
	key := "wake/" + req.ActorUid + "/" + req.ActivationId
	binding, err := b.activate(ctx, key, func(work context.Context) (actor, error) {
		gen := b.suspendCount()
		a, err := b.lookup(work, req.ActorUid)
		if err != nil {
			return actor{}, err
		}
		if req.ActivationId != a.activation() && a.state != ateapi.ActorState_ACTOR_STATE_SUSPENDED {
			return actor{}, notFound
		}
		return b.resume(work, a, gen)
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

// Only a qualified zone/name can provision. Bare IDs are durable UIDs.
func (b *bridge) ensure(ctx context.Context, id string) (actor, error) {
	gen := b.suspendCount()
	zone, name, qualified := strings.Cut(id, "/")
	if !qualified {
		a, err := b.lookup(ctx, id)
		if err != nil {
			return actor{}, err
		}
		return b.resume(ctx, a, gen)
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
			a, err = b.remember(created, ref, "")
		case codes.AlreadyExists:
			a, err = b.get(ctx, ref, "")
		default:
			return actor{}, createErr
		}
	}
	if err != nil {
		return actor{}, err
	}
	return b.resume(ctx, a, gen)
}

// ensureEgressPolicy gives the actor the configured rules. An actor that has a
// policy gets the current rules, so a change of the map reaches it on the next
// EnsureActor. ATE refuses an update without the stored UID and version.
func (b *bridge) ensureEgressPolicy(ctx context.Context, ref *ateapi.ObjectRef, want *ateapi.EgressPolicy) error {
	if want == nil {
		return nil
	}
	policy := &ateapi.EgressPolicy{
		Metadata: &ateapi.ResourceMetadata{Atespace: ref.Atespace, Name: egressPolicyName},
		Rules:    want.Rules,
	}
	_, err := b.control.CreateActorEgressPolicy(ctx, &ateapi.CreateActorEgressPolicyRequest{Actor: ref, EgressPolicy: policy})
	if status.Code(err) != codes.AlreadyExists {
		return err
	}
	stored, err := b.control.GetActorEgressPolicy(ctx, &ateapi.GetActorEgressPolicyRequest{Actor: ref, Name: egressPolicyName})
	if err != nil {
		return err
	}
	if proto.Equal(&ateapi.EgressPolicy{Rules: stored.GetRules()}, &ateapi.EgressPolicy{Rules: want.Rules}) {
		return nil
	}
	policy.Metadata.Uid = stored.GetMetadata().GetUid()
	policy.Metadata.Version = stored.GetMetadata().GetVersion()
	_, err = b.control.UpdateActorEgressPolicy(ctx, &ateapi.UpdateActorEgressPolicyRequest{Actor: ref, EgressPolicy: policy})
	return err
}

func (b *bridge) Suspend(ctx context.Context, req *meshv1.SuspendRequest) (*meshv1.SuspendResponse, error) {
	if req.TenantId != b.cfg.TenantID || req.ActivationId == "" {
		return nil, notFound
	}
	a, err := b.lookup(ctx, req.ActorUid)
	if err != nil {
		return nil, err
	}
	if a.activation() != req.ActivationId {
		return nil, notFound
	}
	replaced, err := b.stopWakes(ctx, a, req.ActivationId)
	if err != nil {
		return nil, err
	}
	// A wake can have resumed the actor before stopping. Suspend its new
	// activation only when the stopped wake itself produced it from the
	// activation named in this request.
	if a, err = b.get(ctx, a.ref(), a.uid); err != nil {
		return nil, err
	}
	if a.activation() != req.ActivationId && !slices.Contains(replaced, a.activation()) {
		return nil, notFound
	}
	if a.state == ateapi.ActorState_ACTOR_STATE_SUSPENDED {
		return &meshv1.SuspendResponse{}, nil
	}
	if a.uid == "" || a.version <= 0 {
		return nil, status.Error(codes.FailedPrecondition, "ATE suspend requires UID and version preconditions")
	}
	resp, err := b.control.SuspendActor(ctx, &ateapi.SuspendActorRequest{
		Actor: a.ref(),
		Options: &ateapi.SuspendOptions{
			Mode:    ateapi.DurabilityMode_DURABILITY_MODE_ASYNCHRONOUS,
			Version: a.version,
			Uid:     a.uid,
		},
	})
	b.clearIdleDemand(a)
	if err != nil {
		return nil, err
	}
	if _, err := b.remember(resp.GetActor(), a.ref(), a.uid); err != nil {
		return nil, err
	}
	return &meshv1.SuspendResponse{}, nil
}
