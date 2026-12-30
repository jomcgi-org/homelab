package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jomcgi-org/ate-mesh/proto/mesh/v1"
	"golang.org/x/sync/singleflight"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	routeLabel = "mesh.io/route-id"
	roleLabel  = "mesh.io/attested-role"
)

// Reject selector operators and path separators before constructing API URLs.
var (
	activationPattern = regexp.MustCompile(`^k8s-[0-9a-f]{24}$`)
	resourceName      = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]{0,251}[a-z0-9])?$`)
	namespaceName     = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
	labelValue        = regexp.MustCompile(`^[a-zA-Z0-9]([-a-zA-Z0-9_.]{0,61}[a-zA-Z0-9])?$`)
)

type kubeBackend struct {
	meshv1.UnimplementedRuntimeServiceServer
	meshv1.UnimplementedProvisionerServiceServer
	api, ns, tenant, token, tokenFile string
	client                            http.Client
	flights                           singleflight.Group
}

// The kubelet mounts the CA of the API server here in each Pod.
var serviceAccountCA = "/var/run/secrets/kubernetes.io/serviceaccount/ca.crt"

type kubeConfig struct {
	api, ns, tenant string
	// The bearer token comes from one of these two sources.
	tokenEnv, tokenFile string
	caFile              string
}

// kubeRoots returns nil for the system roots.
func kubeRoots(scheme, caFile string) (*x509.CertPool, error) {
	optional := caFile == ""
	if optional {
		if scheme != "https" {
			return nil, nil
		}
		caFile = serviceAccountCA
	}
	pem, err := os.ReadFile(caFile)
	if optional && errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read Kubernetes API CA: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("no CA certificates in %s", caFile)
	}
	return pool, nil
}

func newKubeBackend(c kubeConfig) (*kubeBackend, error) {
	u, err := url.Parse(c.api)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("expected an HTTP(S) Kubernetes API base URL")
	}
	if !namespaceName.MatchString(c.ns) || !labelValue.MatchString(c.tenant) {
		return nil, fmt.Errorf("live API requires a valid --kube-namespace and --tenant-id")
	}
	if (c.tokenEnv == "") == (c.tokenFile == "") {
		return nil, fmt.Errorf("live API requires exactly one of --kube-token-file and --kube-token-env")
	}
	b := &kubeBackend{api: strings.TrimRight(c.api, "/"), ns: c.ns, tenant: c.tenant, tokenFile: c.tokenFile}
	if c.tokenEnv != "" {
		b.token = strings.TrimSpace(os.Getenv(c.tokenEnv))
		if b.token == "" {
			return nil, fmt.Errorf("missing Kubernetes token environment variable")
		}
	} else if _, err := b.bearer(); err != nil {
		return nil, fmt.Errorf("--kube-token-file is missing, unreadable or empty")
	}
	roots, err := kubeRoots(u.Scheme, c.caFile)
	if err != nil {
		return nil, err
	}
	if roots != nil {
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}
		b.client.Transport = transport
	}
	b.client.Timeout = 15 * time.Second
	b.client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return b, nil
}

var unauthenticated = status.Error(codes.Unauthenticated, "invalid credential")

// bearer reads the token file for each request, because the kubelet replaces a
// projected ServiceAccount token before it expires.
func (b *kubeBackend) bearer() (string, error) {
	if b.tokenFile == "" {
		return b.token, nil
	}
	data, err := os.ReadFile(b.tokenFile)
	token := strings.TrimSpace(string(data))
	if err != nil || token == "" {
		return "", status.Error(codes.Unavailable, "Kubernetes API credential unavailable")
	}
	return token, nil
}

func (b *kubeBackend) call(ctx context.Context, method, path string, body, result any) error {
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
	token, err := b.bearer()
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if method == http.MethodPatch {
		req.Header.Set("Content-Type", "application/merge-patch+json")
	} else if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := b.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return status.FromContextError(ctx.Err()).Err()
		}
		return status.Error(codes.Unavailable, "Kubernetes API unavailable")
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusNotFound, http.StatusConflict:
		return missing
	case http.StatusUnauthorized, http.StatusForbidden:
		return unauthenticated
	}
	if resp.StatusCode/100 != 2 {
		return status.Errorf(codes.Unavailable, "Kubernetes API returned %d", resp.StatusCode)
	}
	if result != nil && json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(result) != nil {
		return status.Error(codes.Unavailable, "invalid Kubernetes API response")
	}
	return nil
}

func (b *kubeBackend) core(resource string) string {
	return "/api/v1/namespaces/" + b.ns + "/" + resource
}

type objectMeta struct {
	Name, Namespace, UID, ResourceVersion, DeletionTimestamp string
	Generation                                               int64
	Labels, Annotations                                      map[string]string
}

func (b *kubeBackend) owns(m objectMeta) bool {
	return m.Namespace == b.ns && m.Labels[tenantLabel] == b.tenant && m.DeletionTimestamp == ""
}

type kubePod struct {
	Metadata objectMeta
	Spec     struct {
		ServiceAccountName string
		Containers         []struct {
			Name  string
			Ports []struct {
				Name, Protocol string
				ContainerPort  int
			}
		}
	}
	Status struct {
		PodIP, Phase      string
		Conditions        []struct{ Type, Status string }
		ContainerStatuses []struct {
			Name, ContainerID string
		}
	}
}

func activationID(runtimeID string) string {
	sum := sha256.Sum256([]byte(runtimeID))
	return fmt.Sprintf("k8s-%x", sum[:12])
}

// Use the primary container's runtime ID so a restart in the same Pod
// fences the old activation. A Pod UID is the fallback for runtimes without it.
func (p *kubePod) binding() *meshv1.RuntimeBinding {
	id := p.Metadata.UID
	for _, c := range p.Status.ContainerStatuses {
		if len(p.Spec.Containers) == 0 || c.Name == p.Spec.Containers[0].Name {
			if c.ContainerID != "" {
				id = c.ContainerID
			}
			break
		}
	}
	return &meshv1.RuntimeBinding{ActorUid: p.Metadata.Labels[actorLabel], ActivationId: activationID(id), RuntimeRef: p.Metadata.UID}
}

func (p *kubePod) ready() bool {
	if p.Metadata.UID == "" || net.ParseIP(p.Status.PodIP) == nil || p.Status.Phase != "Running" {
		return false
	}
	for _, c := range p.Status.Conditions {
		if c.Type == "Ready" {
			return c.Status == "True"
		}
	}
	return false
}

// TokenReview does not return the expiry. Limit the verification lifetime
// and use the reviewed token's exp only to shorten it.
func reviewedExpiry(token string) time.Time {
	expiry := time.Now().Add(30 * time.Second)
	if parts := strings.Split(token, "."); len(parts) == 3 {
		raw, err := base64.RawURLEncoding.DecodeString(parts[1])
		var claims struct{ Exp *int64 }
		if err == nil && json.Unmarshal(raw, &claims) == nil && claims.Exp != nil {
			if t := time.Unix(*claims.Exp, 0); t.Before(expiry) {
				return t
			}
		}
	}
	return expiry
}

func (b *kubeBackend) VerifyCaller(ctx context.Context, r *meshv1.VerifyCallerRequest) (*meshv1.VerifyCallerResponse, error) {
	if r.GetCredential() == "" {
		return nil, unauthenticated
	}
	body := map[string]any{"apiVersion": "authentication.k8s.io/v1", "kind": "TokenReview", "spec": map[string]string{"token": r.Credential}}
	var review struct {
		Status struct {
			Authenticated bool
			User          struct {
				Username, UID string
				Groups        []string
				Extra         map[string][]string
			}
		}
	}
	if err := b.call(ctx, http.MethodPost, "/apis/authentication.k8s.io/v1/tokenreviews", body, &review); err != nil {
		return nil, err
	}
	user := review.Status.User
	name, ok := strings.CutPrefix(user.Username, "system:serviceaccount:"+b.ns+":")
	if !review.Status.Authenticated || !ok || !resourceName.MatchString(name) {
		return nil, unauthenticated
	}
	p := &meshv1.Principal{ActorId: name, TenantId: b.tenant, Groups: user.Groups, ExpiresAt: timestamppb.New(reviewedExpiry(r.Credential))}
	names, ids := user.Extra["authentication.kubernetes.io/pod-name"], user.Extra["authentication.kubernetes.io/pod-uid"]
	var meta objectMeta
	if len(names) != 0 || len(ids) != 0 {
		if len(names) != 1 || len(ids) != 1 || !resourceName.MatchString(names[0]) || ids[0] == "" {
			return nil, unauthenticated
		}
		var pod kubePod
		if err := b.call(ctx, http.MethodGet, b.core("pods/"+names[0]), nil, &pod); err != nil {
			if status.Code(err) == codes.NotFound {
				return nil, unauthenticated
			}
			return nil, err
		}
		meta = pod.Metadata
		if meta.Name != names[0] || meta.UID != ids[0] || pod.Spec.ServiceAccountName != name || !labelValue.MatchString(meta.Labels[actorLabel]) {
			return nil, unauthenticated
		}
		p.RuntimeBinding = pod.binding()
	} else {
		var account struct{ Metadata objectMeta }
		if err := b.call(ctx, http.MethodGet, b.core("serviceaccounts/"+name), nil, &account); err != nil {
			if status.Code(err) == codes.NotFound {
				return nil, unauthenticated
			}
			return nil, err
		}
		meta = account.Metadata
		if meta.Name != name || user.UID == "" || meta.UID != user.UID {
			return nil, unauthenticated
		}
	}
	if !b.owns(meta) || meta.Labels[zoneLabel] == "" || !p.ExpiresAt.AsTime().After(time.Now()) {
		return nil, unauthenticated
	}
	p.Zone = meta.Labels[zoneLabel]
	if role := meta.Labels[roleLabel]; role != "" {
		p.AttestedTopics = []*meshv1.Topic{{Kind: "role", Key: role, Source: meshv1.Topic_ATTESTED}}
	}
	return &meshv1.VerifyCallerResponse{Principal: p}, nil
}

func selector(label, id string) string { return "?labelSelector=" + url.QueryEscape(label+"="+id) }

// A durable actor has at most one live Pod. Do not pick an arbitrary
// activation during rollout or use a selector as proof of ownership.
func (b *kubeBackend) pod(ctx context.Context, uid string) (*kubePod, error) {
	var list struct{ Items []kubePod }
	if err := b.call(ctx, http.MethodGet, b.core("pods")+selector(actorLabel, uid), nil, &list); err != nil {
		return nil, err
	}
	var found *kubePod
	for i := range list.Items {
		p := &list.Items[i]
		if p.Metadata.DeletionTimestamp != "" {
			continue
		}
		if !b.owns(p.Metadata) || p.Metadata.Labels[actorLabel] != uid || p.Metadata.UID == "" {
			return nil, missing
		}
		if found != nil {
			return nil, status.Error(codes.Unavailable, "multiple actor pods")
		}
		found = p
	}
	return found, nil
}

func (b *kubeBackend) ResolveEndpoint(ctx context.Context, r *meshv1.ResolveEndpointRequest) (*meshv1.ResolveEndpointResponse, error) {
	if r.TenantId != b.tenant || !labelValue.MatchString(r.ActorUid) {
		return nil, missing
	}
	p, err := b.pod(ctx, r.ActorUid)
	if err != nil {
		return nil, err
	}
	if p == nil {
		d, err := b.deployment(ctx, r.ActorUid)
		if err != nil {
			return nil, err
		}
		parked := b.parkedBinding(d)
		if parked == nil || (r.ActivationId != "" && parked.ActivationId != r.ActivationId) {
			return nil, missing
		}
		return &meshv1.ResolveEndpointResponse{RuntimeBinding: parked, Parked: true}, nil
	}
	binding := p.binding()
	if r.ActivationId != "" && binding.ActivationId != r.ActivationId {
		return nil, missing
	}
	if !p.ready() {
		return nil, status.Error(codes.Unavailable, "pod is not ready")
	}
	// Coordination and Service routes only need to verify the binding.
	response := &meshv1.ResolveEndpointResponse{RuntimeBinding: binding}
	if r.Endpoint == "" {
		return response, nil
	}
	for _, container := range p.Spec.Containers {
		for _, port := range container.Ports {
			if (port.Protocol != "" && port.Protocol != "TCP") || port.ContainerPort < 1 || port.ContainerPort > 65535 {
				continue
			}
			number := strconv.Itoa(port.ContainerPort)
			if r.Endpoint != port.Name && r.Endpoint != number {
				continue
			}
			if response.UpstreamUri != "" {
				return nil, missing
			}
			response.UpstreamUri = "http://" + net.JoinHostPort(p.Status.PodIP, number)
		}
	}
	if response.UpstreamUri == "" {
		return nil, missing
	}
	return response, nil
}

func (b *kubeBackend) LookupRoute(ctx context.Context, r *meshv1.LookupRouteRequest) (*meshv1.LookupRouteResponse, error) {
	if r.TenantId != b.tenant || !labelValue.MatchString(r.RouteId) {
		return nil, missing
	}
	var list struct {
		Items []struct {
			Metadata objectMeta
			Spec     struct {
				Type     string
				Selector map[string]string
				Ports    []struct {
					Name, Protocol string
					Port           int
				}
			}
		}
	}
	if err := b.call(ctx, http.MethodGet, b.core("services")+selector(routeLabel, r.RouteId), nil, &list); err != nil {
		return nil, err
	}
	if len(list.Items) != 1 {
		return nil, missing
	}
	s := list.Items[0]
	m := s.Metadata
	if !b.owns(m) || m.Labels[routeLabel] != r.RouteId || m.Labels[zoneLabel] == "" || !resourceName.MatchString(m.Name) || len(s.Spec.Ports) == 0 {
		return nil, missing
	}
	actor := s.Spec.Selector[actorLabel]
	if s.Spec.Type == "ExternalName" || s.Spec.Selector[tenantLabel] != b.tenant ||
		!labelValue.MatchString(actor) || actor != m.Labels[actorLabel] {
		return nil, missing
	}
	port := s.Spec.Ports[0]
	if port.Port < 1 || port.Port > 65535 || (port.Protocol != "" && port.Protocol != "TCP") {
		return nil, missing
	}
	return &meshv1.LookupRouteResponse{
		TenantId: b.tenant, ActorUid: actor, Zone: m.Labels[zoneLabel],
		Endpoint:   fmt.Sprintf("http://%s.%s.svc:%d", m.Name, b.ns, port.Port),
		RouteEpoch: uint64(max(1, m.Generation)),
	}, nil
}

type deployment struct {
	Metadata objectMeta
	Spec     struct{ Replicas int }
}

func (b *kubeBackend) deployments() string {
	return "/apis/apps/v1/namespaces/" + b.ns + "/deployments"
}

func (b *kubeBackend) deployment(ctx context.Context, uid string) (*deployment, error) {
	var list struct{ Items []deployment }
	if err := b.call(ctx, http.MethodGet, b.deployments()+selector(actorLabel, uid), nil, &list); err != nil {
		return nil, err
	}
	if len(list.Items) != 1 {
		return nil, missing
	}
	d := &list.Items[0]
	m := d.Metadata
	if !b.owns(m) || m.Labels[actorLabel] != uid || !resourceName.MatchString(m.Name) || m.UID == "" || m.ResourceVersion == "" {
		return nil, missing
	}
	return d, nil
}

const (
	parkedActivation = "session-mesh.io/parked-activation"
	parkedPod        = "session-mesh.io/parked-pod-uid"
	parkedDeployment = "session-mesh.io/parked-deployment-uid"
	parkedGeneration = "session-mesh.io/parked-generation"
)

// Update replicas and the activation fence in one conditional write. A
// separate scale request could leave an unidentifiable parked Deployment.
func (b *kubeBackend) scale(ctx context.Context, d *deployment, parked *meshv1.RuntimeBinding) error {
	replicas := 1
	annotations := map[string]any{parkedActivation: nil, parkedPod: nil, parkedDeployment: nil, parkedGeneration: nil}
	if parked != nil {
		if d.Spec.Replicas == 0 {
			return missing
		}
		replicas = 0
		annotations[parkedActivation] = parked.ActivationId
		annotations[parkedPod] = parked.RuntimeRef
		annotations[parkedDeployment] = d.Metadata.UID
		annotations[parkedGeneration] = strconv.FormatInt(d.Metadata.Generation+1, 10)
	}
	body := map[string]any{
		"metadata": map[string]any{"resourceVersion": d.Metadata.ResourceVersion, "uid": d.Metadata.UID, "annotations": annotations},
		"spec":     map[string]int{"replicas": replicas},
	}
	return b.call(ctx, http.MethodPatch, b.deployments()+"/"+d.Metadata.Name, body, nil)
}

// Read the authoritative binding on every replica. A replacement Deployment
// or an independent scale cycle must not inherit a stale activation.
func (b *kubeBackend) parkedBinding(d *deployment) *meshv1.RuntimeBinding {
	a := d.Metadata.Annotations
	if d.Spec.Replicas != 0 || a[parkedActivation] == "" || a[parkedPod] == "" ||
		a[parkedDeployment] != d.Metadata.UID || a[parkedGeneration] != strconv.FormatInt(d.Metadata.Generation, 10) {
		return nil
	}
	id := a[parkedActivation]
	// Older parked deployments stored the raw container ID or pod UID.
	if !activationPattern.MatchString(id) {
		id = activationID(id)
	}
	return &meshv1.RuntimeBinding{ActorUid: d.Metadata.Labels[actorLabel], ActivationId: id, RuntimeRef: a[parkedPod]}
}

func (b *kubeBackend) scaleUp(ctx context.Context, uid, activation string) (*meshv1.RuntimeBinding, error) {
	d, err := b.deployment(ctx, uid)
	if err != nil {
		return nil, err
	}
	parked := b.parkedBinding(d)
	if activation != "" {
		current := parked
		if current == nil {
			p, err := b.pod(ctx, uid)
			if err != nil {
				return nil, err
			}
			if p == nil {
				return nil, missing
			}
			current = p.binding()
		}
		if current.ActivationId != activation {
			return nil, missing
		}
	}
	if err := b.scale(ctx, d, nil); err != nil {
		return nil, err
	}
	// Scale completes before the scheduler creates the Pod.
	wait, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	for {
		p, err := b.pod(wait, uid)
		if err != nil {
			return nil, err
		}
		if p != nil && p.ready() && (parked == nil || p.Metadata.UID != parked.RuntimeRef) {
			return p.binding(), nil
		}
		select {
		case <-wait.Done():
			return nil, status.FromContextError(wait.Err()).Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (b *kubeBackend) activate(ctx context.Context, tenant, uid, activation string) (*meshv1.RuntimeBinding, error) {
	if tenant != b.tenant || !labelValue.MatchString(uid) {
		return nil, missing
	}
	// The tenant is fixed and an actor label cannot contain a colon.
	result := b.flights.DoChan(uid+":"+activation, func() (any, error) { return b.scaleUp(ctx, uid, activation) })
	select {
	case <-ctx.Done():
		return nil, status.FromContextError(ctx.Err()).Err()
	case res := <-result:
		if res.Err != nil {
			return nil, res.Err
		}
		current := res.Val.(*meshv1.RuntimeBinding)
		return &meshv1.RuntimeBinding{ActorUid: uid, ActivationId: current.ActivationId, RuntimeRef: current.RuntimeRef}, nil
	}
}

func (b *kubeBackend) Wake(ctx context.Context, r *meshv1.WakeRequest) (*meshv1.WakeResponse, error) {
	if r.ActivationId == "" {
		return nil, missing
	}
	binding, err := b.activate(ctx, r.TenantId, r.ActorUid, r.ActivationId)
	if err != nil {
		return nil, err
	}
	return &meshv1.WakeResponse{RuntimeBinding: binding}, nil
}

func (b *kubeBackend) EnsureActor(ctx context.Context, r *meshv1.EnsureActorRequest) (*meshv1.EnsureActorResponse, error) {
	binding, err := b.activate(ctx, r.TenantId, r.ActorId, "")
	if err != nil {
		return nil, err
	}
	return &meshv1.EnsureActorResponse{RuntimeBinding: binding}, nil
}

func (b *kubeBackend) Suspend(ctx context.Context, r *meshv1.SuspendRequest) (*meshv1.SuspendResponse, error) {
	if r.TenantId != b.tenant || !labelValue.MatchString(r.ActorUid) || r.ActivationId == "" {
		return nil, missing
	}
	d, err := b.deployment(ctx, r.ActorUid)
	if err != nil {
		return nil, err
	}
	p, err := b.pod(ctx, r.ActorUid)
	if err != nil {
		return nil, err
	}
	if p == nil || p.binding().ActivationId != r.ActivationId {
		return nil, missing
	}
	if err := b.scale(ctx, d, p.binding()); err != nil {
		return nil, err
	}
	return &meshv1.SuspendResponse{}, nil
}
