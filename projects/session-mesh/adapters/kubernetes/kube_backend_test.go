package main

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jomcgi-org/ate-mesh/proto/mesh/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func kubeAPI(t *testing.T, handler http.HandlerFunc) *kubeBackend {
	t.Helper()
	t.Setenv("TEST_KUBE_TOKEN", "adapter-secret")
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer adapter-secret" {
			t.Error("missing service account token")
		}
		handler(w, r)
	}))
	t.Cleanup(s.Close)
	b, err := newKubeBackend(kubeConfig{api: s.URL + "/", ns: "space", tenant: "team", tokenEnv: "TEST_KUBE_TOKEN"})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func podJSON(tenant, uid string, ready bool) string {
	return podWithPorts(tenant, uid, ready, `{"name":"web","containerPort":8765}`)
}

func podWithPorts(tenant, uid string, ready bool, ports string) string {
	condition := "False"
	if ready {
		condition = "True"
	}
	return fmt.Sprintf(`{
		"metadata":{"namespace":"space","name":"worker","uid":%q,
		  "labels":{"mesh.io/actor-uid":"a","mesh.io/tenant":%q,"mesh.io/zone":"batch","mesh.io/attested-role":"worker"}},
		"spec":{"serviceAccountName":"runner","containers":[{"name":"app","ports":[%s]}]},
		"status":{"phase":"Running","podIP":"192.0.2.1","conditions":[{"type":"Ready","status":%q}],
		  "containerStatuses":[{"name":"app","containerID":"runtime://%s"}]}
	}`, uid, tenant, ports, condition, uid)
}

func TestKubeContainerRestartChangesOpaqueActivation(t *testing.T) {
	var p kubePod
	if err := json.Unmarshal([]byte(podJSON("team", "same-pod", true)), &p); err != nil {
		t.Fatal(err)
	}
	before := p.binding().ActivationId
	if !activationPattern.MatchString(before) || p.binding().ActivationId != before {
		t.Fatal(before)
	}
	p.Status.ContainerStatuses[0].ContainerID = "containerd://new"
	after := p.binding().ActivationId
	if before == after || !activationPattern.MatchString(after) {
		t.Fatalf("restart did not fence activation: %q to %q", before, after)
	}
}

func TestKubeTokenReview(t *testing.T) {
	b := kubeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /apis/authentication.k8s.io/v1/tokenreviews":
			var body struct {
				APIVersion, Kind string
				Spec             struct{ Token string }
			}
			if json.NewDecoder(r.Body).Decode(&body) != nil || body.Kind != "TokenReview" || body.APIVersion != "authentication.k8s.io/v1" {
				t.Error("invalid TokenReview")
			}
			switch body.Spec.Token {
			case "unverified":
				fmt.Fprint(w, `{"status":{"authenticated":false}}`)
			case "unauthorized":
				w.WriteHeader(401)
			case "wrong-namespace":
				fmt.Fprint(w, `{"status":{"authenticated":true,"user":{"username":"system:serviceaccount:other:runner"}}}`)
			case "sa":
				fmt.Fprint(w, `{"status":{"authenticated":true,"user":{"uid":"service","username":"system:serviceaccount:space:runner"}}}`)
			default:
				name, id := "worker", "pod"
				if body.Spec.Token == "foreign" {
					name = "foreign"
				}
				if body.Spec.Token == "replaced" {
					id = "stale"
				}
				fmt.Fprintf(w, `{"status":{"authenticated":true,"user":{"username":"system:serviceaccount:space:runner","groups":["ops"],"extra":{"authentication.kubernetes.io/pod-name":[%q],"authentication.kubernetes.io/pod-uid":[%q]}}}}`, name, id)
			}
		case "GET /api/v1/namespaces/space/pods/worker":
			fmt.Fprint(w, podJSON("team", "pod", true))
		case "GET /api/v1/namespaces/space/pods/foreign":
			fmt.Fprint(w, `{"metadata":{"name":"foreign","uid":"pod","namespace":"space","labels":{"mesh.io/tenant":"other","mesh.io/actor-uid":"a","mesh.io/zone":"jobs"}},"spec":{"serviceAccountName":"runner"}}`)
		case "GET /api/v1/namespaces/space/serviceaccounts/runner":
			fmt.Fprint(w, `{"metadata":{"namespace":"space","name":"runner","uid":"service","labels":{"mesh.io/zone":"jobs","mesh.io/tenant":"team"}}}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(500)
		}
	})
	ctx := t.Context()
	for _, c := range []string{"", "unauthorized", "unverified", "wrong-namespace", "foreign", "replaced", "x.eyJleHAiOjF9.x"} {
		if _, err := b.VerifyCaller(ctx, &meshv1.VerifyCallerRequest{Credential: c}); status.Code(err) != codes.Unauthenticated {
			t.Errorf("%q: %v", c, err)
		}
	}
	v, err := b.VerifyCaller(ctx, &meshv1.VerifyCallerRequest{Credential: "valid"})
	if err != nil {
		t.Fatal(err)
	}
	p := v.Principal
	if p.TenantId != "team" || p.ActorId != "runner" || p.Zone != "batch" || len(p.Groups) != 1 || p.Groups[0] != "ops" || !p.ExpiresAt.AsTime().After(time.Now()) || p.RuntimeBinding.GetActorUid() != "a" ||
		!activationPattern.MatchString(p.RuntimeBinding.ActivationId) || p.RuntimeBinding.ActivationId != activationID("runtime://pod") || p.RuntimeBinding.RuntimeRef != "pod" || len(p.AttestedTopics) != 1 || p.AttestedTopics[0].Kind != "role" || p.AttestedTopics[0].Key != "worker" || p.AttestedTopics[0].Source != meshv1.Topic_ATTESTED {
		t.Fatal(v)
	}
	sa, err := b.VerifyCaller(ctx, &meshv1.VerifyCallerRequest{Credential: "sa"})
	if err != nil || sa.Principal.ActorId != "runner" || sa.Principal.Zone != "jobs" || sa.Principal.RuntimeBinding != nil {
		t.Fatal(sa, err)
	}
}

const (
	podsPath        = "/api/v1/namespaces/space/pods"
	servicesPath    = "/api/v1/namespaces/space/services"
	deploymentsPath = "/apis/apps/v1/namespaces/space/deployments"
)

func TestKubeResolveEndpoint(t *testing.T) {
	const web = `{"name":"web","containerPort":8765}`
	const admin = `{"name":"admin","containerPort":9000}`
	const multi = admin + "," + web
	for _, tc := range []struct {
		name, ports, endpoint, uri string
		code                       codes.Code
	}{
		{"coordination only", "", "", "", codes.OK},
		{"binding only", multi, "", "", codes.OK},
		{"named", multi, "web", "http://192.0.2.1:8765", codes.OK},
		{"numeric", multi, "8765", "http://192.0.2.1:8765", codes.OK},
		{"missing", multi, "http", "", codes.NotFound},
		{"not TCP", `{"name":"web","containerPort":8765,"protocol":"UDP"}`, "web", "", codes.NotFound},
		{"duplicate name", web + `,{"name":"web","containerPort":8000}`, "web", "", codes.NotFound},
		{"duplicate number", web + `,{"name":"other","containerPort":8765}`, "8765", "", codes.NotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := podWithPorts("team", "pod", true, tc.ports)
			b := kubeAPI(t, func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprintf(w, `{"items":[%s]}`, pod)
			})
			req := &meshv1.ResolveEndpointRequest{
				TenantId: "team", ActorUid: "a", ActivationId: activationID("runtime://pod"), Endpoint: tc.endpoint,
			}
			got, err := b.ResolveEndpoint(t.Context(), req)
			if status.Code(err) != tc.code || got.GetUpstreamUri() != tc.uri {
				t.Fatalf("resolve %q: %v, %v", tc.endpoint, got, err)
			}
			if err == nil {
				binding := got.GetRuntimeBinding()
				if got.Parked || binding.GetActorUid() != req.ActorUid || binding.GetRuntimeRef() != "pod" || binding.GetActivationId() != req.ActivationId {
					t.Fatalf("wrong binding: %v", got)
				}
			}
		})
	}
}

func TestKubeTenantFences(t *testing.T) {
	var hits atomic.Int32
	b := kubeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Method != "GET" {
			t.Error("unexpected mutation")
		}
		switch r.URL.Path {
		case podsPath:
			fmt.Fprintf(w, `{"items":[%s]}`, podJSON("other", "pod", true))
		case servicesPath:
			fmt.Fprint(w, `{"items":[{"metadata":{"namespace":"space","name":"svc","labels":{"mesh.io/route-id":"r","mesh.io/zone":"jobs","mesh.io/tenant":"other","mesh.io/actor-uid":"a"}},"spec":{"ports":[{"port":80}]}}]}`)
		case deploymentsPath:
			fmt.Fprint(w, `{"items":[{"metadata":{"namespace":"space","name":"dep","resourceVersion":"3","uid":"d","labels":{"mesh.io/tenant":"other","mesh.io/actor-uid":"a"}}}]}`)
		default:
			t.Error(r.URL)
			w.WriteHeader(404)
		}
	})
	ctx := t.Context()
	check := func(err error) {
		t.Helper()
		if status.Code(err) != codes.NotFound {
			t.Errorf("expected NotFound, got %v", err)
		}
	}
	for _, tenant := range []string{"other", "team"} {
		_, err := b.ResolveEndpoint(ctx, &meshv1.ResolveEndpointRequest{TenantId: tenant, ActorUid: "a"})
		check(err)
		_, err = b.LookupRoute(ctx, &meshv1.LookupRouteRequest{TenantId: tenant, RouteId: "r"})
		check(err)
		_, err = b.Wake(ctx, &meshv1.WakeRequest{TenantId: tenant, ActorUid: "a", ActivationId: "run"})
		check(err)
		_, err = b.EnsureActor(ctx, &meshv1.EnsureActorRequest{TenantId: tenant, ActorId: "a"})
		check(err)
		_, err = b.Suspend(ctx, &meshv1.SuspendRequest{TenantId: tenant, ActorUid: "a", ActivationId: "run"})
		check(err)
		if tenant == "other" && hits.Load() != 0 {
			t.Fatal("foreign caller reached API")
		}
	}
	_, err := b.ResolveEndpoint(ctx, &meshv1.ResolveEndpointRequest{TenantId: "team", ActorUid: "a,mesh.io/tenant=other"})
	check(err)
	if hits.Load() != 5 {
		t.Fatal(hits.Load())
	}
}

// Hold the backend response until all RPCs are waiting on the shared result.
// A fixed sleep would let slow test machines issue a second request.
type joinedContext struct {
	context.Context
	once   sync.Once
	joined *sync.WaitGroup
}

func (c *joinedContext) Done() <-chan struct{} {
	c.once.Do(c.joined.Done)
	return c.Context.Done()
}

func TestKubeScaleCycle(t *testing.T) {
	for _, mode := range []string{"wake", "ensure"} {
		t.Run(mode, func(t *testing.T) {
			var annotations map[string]string
			var mu sync.Mutex
			var joined, done sync.WaitGroup
			joined.Add(20)
			replicas, version, up, down, reads := 1, 1, 0, 0, 0
			b := kubeAPI(t, func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				want := actorLabel + "=a"
				if r.URL.Path == servicesPath {
					want = routeLabel + "=r"
				}
				if r.Method == "GET" && r.URL.Query().Get("labelSelector") != want {
					t.Error("selector", r.URL)
				}
				switch r.Method + " " + r.URL.Path {
				case "GET " + podsPath:
					if replicas == 0 {
						fmt.Fprint(w, `{"items":[]}`)
						return
					}
					id := "old"
					if up > 0 {
						id = "new"
						reads++
					}
					fmt.Fprintf(w, `{"items":[%s]}`, podJSON("team", id, reads != 1))
				case "GET " + servicesPath:
					fmt.Fprint(w, `{"items":[{"metadata":{"name":"web","namespace":"space","generation":5,"labels":{"mesh.io/tenant":"team","mesh.io/actor-uid":"a","mesh.io/zone":"batch","mesh.io/route-id":"r"}},"spec":{"selector":{"mesh.io/actor-uid":"a","mesh.io/tenant":"team"},"ports":[{"port":80}]}}]}`)
				case "GET " + deploymentsPath:
					data, _ := json.Marshal(annotations)
					fmt.Fprintf(w, `{"items":[{"metadata":{"name":"worker-deploy","namespace":"space","uid":"dep","annotations":%s,"generation":%d,"resourceVersion":"v%d","labels":{"mesh.io/tenant":"team","mesh.io/actor-uid":"a"}},"spec":{"replicas":%d}}]}`, data, version, version, replicas)
				case "PATCH " + deploymentsPath + "/worker-deploy":
					var patch struct {
						Metadata objectMeta
						Spec     struct{ Replicas *int }
					}
					if r.Header.Get("Content-Type") != "application/merge-patch+json" || json.NewDecoder(r.Body).Decode(&patch) != nil || patch.Spec.Replicas == nil || patch.Metadata.ResourceVersion != fmt.Sprintf("v%d", version) {
						t.Error("invalid scale patch")
						w.WriteHeader(409)
						return
					}
					if patch.Metadata.UID != "dep" {
						t.Error("missing deployment UID")
					}
					annotations = patch.Metadata.Annotations
					replicas = *patch.Spec.Replicas
					version++
					switch replicas {
					case 0:
						if annotations[parkedActivation] != activationID("runtime://old") || annotations[parkedPod] != "old" {
							t.Error("missing parked binding")
						}
						down++
					case 1:
						if annotations[parkedActivation] != "" {
							t.Error("stale parked binding")
						}
						up++
						joined.Wait()
					default:
						t.Errorf("replicas: %d", replicas)
					}
					fmt.Fprint(w, `{}`)
				default:
					t.Errorf("unexpected %s %s", r.Method, r.URL)
					w.WriteHeader(500)
				}
			})
			ctx := t.Context()
			resolve := &meshv1.ResolveEndpointRequest{TenantId: "team", ActorUid: "a", ActivationId: activationID("runtime://old"), Endpoint: "web"}
			ep, err := b.ResolveEndpoint(ctx, resolve)
			if err != nil || ep.UpstreamUri != "http://192.0.2.1:8765" || ep.RuntimeBinding.RuntimeRef != "old" || ep.Parked {
				t.Fatal(ep, err)
			}
			stop := &meshv1.SuspendRequest{TenantId: "team", ActorUid: "a", ActivationId: activationID("runtime://old")}
			if _, err := b.Suspend(ctx, stop); err != nil {
				t.Fatal(err)
			}
			// A new process has no local suspension history.
			b, err = newKubeBackend(kubeConfig{api: b.api, ns: b.ns, tenant: b.tenant, tokenEnv: "TEST_KUBE_TOKEN"})
			if err != nil {
				t.Fatal(err)
			}
			if parked, err := b.ResolveEndpoint(ctx, resolve); err != nil || !parked.Parked || parked.RuntimeBinding.ActivationId != activationID("runtime://old") {
				t.Fatal(parked, err)
			}
			route, err := b.LookupRoute(ctx, &meshv1.LookupRouteRequest{TenantId: "team", RouteId: "r"})
			if err != nil || route.ActorUid != "a" || route.Zone != "batch" || route.RouteEpoch != 5 || route.Endpoint != "http://web.space.svc:80" {
				t.Fatal(route, err)
			}
			if _, err := b.Wake(ctx, &meshv1.WakeRequest{TenantId: "team", ActorUid: "a", ActivationId: "stale"}); status.Code(err) != codes.NotFound {
				t.Fatal(err)
			}
			for range 20 {
				done.Go(func() {
					call := &joinedContext{Context: ctx, joined: &joined}
					var binding *meshv1.RuntimeBinding
					var err error
					if mode == "wake" {
						var w *meshv1.WakeResponse
						w, err = b.Wake(call, &meshv1.WakeRequest{TenantId: "team", ActorUid: "a", ActivationId: activationID("runtime://old")})
						binding = w.GetRuntimeBinding()
					} else {
						var e *meshv1.EnsureActorResponse
						e, err = b.EnsureActor(call, &meshv1.EnsureActorRequest{TenantId: "team", ActorId: "a"})
						binding = e.GetRuntimeBinding()
					}
					if err != nil || binding.GetActorUid() != "a" || binding.GetActivationId() != activationID("runtime://new") || binding.GetRuntimeRef() != "new" {
						t.Error(binding, err)
					}
				})
			}
			done.Wait()
			if _, err := b.Suspend(ctx, stop); status.Code(err) != codes.NotFound {
				t.Fatal(err)
			}
			if _, err := b.ResolveEndpoint(ctx, resolve); status.Code(err) != codes.NotFound {
				t.Fatal(err)
			}
			mu.Lock()
			defer mu.Unlock()
			if up != 1 || down != 1 || reads < 2 {
				t.Fatalf("up=%d down=%d readiness reads=%d", up, down, reads)
			}
		})
	}
}

func TestKubeConfiguration(t *testing.T) {
	t.Setenv("TEST_TOKEN", "token")
	t.Setenv("EMPTY_TOKEN", "")
	const api = "https://api.invalid"
	noCerts := writeFile(t, "not a certificate")
	token := writeFile(t, "token")
	valid := kubeConfig{api: api, ns: "space", tenant: "team", tokenEnv: "TEST_TOKEN"}
	if _, err := newKubeBackend(valid); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]kubeConfig{
		"no API":           {ns: "space", tenant: "team", tokenEnv: "TEST_TOKEN"},
		"bad namespace":    {api: api, ns: "../space", tenant: "team", tokenEnv: "TEST_TOKEN"},
		"no tenant":        {api: api, ns: "space", tokenEnv: "TEST_TOKEN"},
		"empty token env":  {api: api, ns: "space", tenant: "team", tokenEnv: "EMPTY_TOKEN"},
		"no token source":  {api: api, ns: "space", tenant: "team"},
		"both sources":     {api: api, ns: "space", tenant: "team", tokenEnv: "TEST_TOKEN", tokenFile: token},
		"no token file":    {api: api, ns: "space", tenant: "team", tokenFile: token + ".missing"},
		"empty token file": {api: api, ns: "space", tenant: "team", tokenFile: writeFile(t, " \n")},
		"no CA file":       {api: api, ns: "space", tenant: "team", tokenEnv: "TEST_TOKEN", caFile: noCerts + ".missing"},
		"no certificates":  {api: api, ns: "space", tenant: "team", tokenEnv: "TEST_TOKEN", caFile: noCerts},
	} {
		if _, err := newKubeBackend(c); err == nil {
			t.Errorf("%s: accepted invalid Kubernetes configuration", name)
		}
	}
}

func writeFile(t *testing.T, data string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func tlsKubeAPI(t *testing.T) (url, ca string) {
	t.Helper()
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"items":[%s]}`, podJSON("team", "pod", true))
	}))
	s.Config.ErrorLog = log.New(io.Discard, "", 0) // The rejected handshakes are expected.
	s.StartTLS()
	t.Cleanup(s.Close)
	return s.URL, writeFile(t, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw})))
}

func TestKubeCA(t *testing.T) {
	t.Setenv("TEST_TOKEN", "token")
	api, ca := tlsKubeAPI(t)
	for _, tc := range []struct {
		name, flag, mounted string
		code                codes.Code
	}{
		{"flag", ca, "", codes.OK},
		{"mounted CA", "", ca, codes.OK},
		{"system roots", "", "", codes.Unavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			previous := serviceAccountCA
			t.Cleanup(func() { serviceAccountCA = previous })
			serviceAccountCA = tc.mounted
			if tc.mounted == "" {
				serviceAccountCA = filepath.Join(t.TempDir(), "missing")
			}
			b, err := newKubeBackend(kubeConfig{api: api, ns: "space", tenant: "team", tokenEnv: "TEST_TOKEN", caFile: tc.flag})
			if err != nil {
				t.Fatal(err)
			}
			_, err = b.ResolveEndpoint(t.Context(), &meshv1.ResolveEndpointRequest{TenantId: "team", ActorUid: "a"})
			if status.Code(err) != tc.code {
				t.Fatalf("got %v, want %v", err, tc.code)
			}
		})
	}
	t.Run("invalid mounted CA", func(t *testing.T) {
		previous := serviceAccountCA
		t.Cleanup(func() { serviceAccountCA = previous })
		serviceAccountCA = writeFile(t, "not a certificate")
		if _, err := newKubeBackend(kubeConfig{api: api, ns: "space", tenant: "team", tokenEnv: "TEST_TOKEN"}); err == nil {
			t.Fatal("ignored an invalid mounted CA")
		}
	})
}

func TestKubeTokenFileRotation(t *testing.T) {
	var got []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Header.Get("Authorization"))
		fmt.Fprintf(w, `{"items":[%s]}`, podJSON("team", "pod", true))
	}))
	t.Cleanup(s.Close)
	path := writeFile(t, "first\n")
	b, err := newKubeBackend(kubeConfig{api: s.URL, ns: "space", tenant: "team", tokenFile: path})
	if err != nil {
		t.Fatal(err)
	}
	resolve := func() codes.Code {
		_, err := b.ResolveEndpoint(t.Context(), &meshv1.ResolveEndpointRequest{TenantId: "team", ActorUid: "a"})
		return status.Code(err)
	}
	replace := func(data string) {
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if code := resolve(); code != codes.OK {
		t.Fatal(code)
	}
	replace(" second \n")
	if code := resolve(); code != codes.OK {
		t.Fatal(code)
	}
	// Do not fall back to the last good token.
	replace("\n")
	if code := resolve(); code != codes.Unavailable {
		t.Fatalf("empty token file: %v", code)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if code := resolve(); code != codes.Unavailable {
		t.Fatalf("missing token file: %v", code)
	}
	if want := []string{"Bearer first", "Bearer second"}; !slices.Equal(got, want) {
		t.Fatalf("authorization headers %q, want %q", got, want)
	}
}

func TestKubeServiceMustSelectTenantAndActor(t *testing.T) {
	for _, spec := range []string{
		`"selector":{}`,
		`"selector":{"mesh.io/actor-uid":"a"}`,
		`"selector":{"mesh.io/tenant":"team"}`,
		`"selector":{"mesh.io/tenant":"team","mesh.io/actor-uid":"other"}`,
		`"selector":{"mesh.io/tenant":"other","mesh.io/actor-uid":"a"}`,
		`"type":"ExternalName","selector":{"mesh.io/tenant":"team","mesh.io/actor-uid":"a"}`,
	} {
		b := kubeAPI(t, func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, `{"items":[{"metadata":{"name":"svc","namespace":"space","labels":{"mesh.io/tenant":"team","mesh.io/actor-uid":"a","mesh.io/route-id":"r","mesh.io/zone":"jobs"}},"spec":{%s,"ports":[{"port":80}]}}]}`, spec)
		})
		if _, err := b.LookupRoute(t.Context(), &meshv1.LookupRouteRequest{TenantId: "team", RouteId: "r"}); status.Code(err) != codes.NotFound {
			t.Errorf("accepted %s: %v", spec, err)
		}
	}
}

func TestParkedBindingFencesReplacementAndScaleCycle(t *testing.T) {
	d := &deployment{Metadata: objectMeta{UID: "dep", Generation: 2, Labels: map[string]string{actorLabel: "a"}, Annotations: map[string]string{
		parkedPod: "old", parkedActivation: "act", parkedDeployment: "dep", parkedGeneration: "2",
	}}}
	b := new(kubeBackend)
	if b.parkedBinding(d) == nil {
		t.Fatal("lost parked binding")
	}
	d.Metadata.UID = "replacement"
	if b.parkedBinding(d) != nil {
		t.Fatal("replacement inherited binding")
	}
	d.Metadata.UID = "dep"
	d.Metadata.Generation++
	if b.parkedBinding(d) != nil {
		t.Fatal("stale generation inherited binding")
	}
}
