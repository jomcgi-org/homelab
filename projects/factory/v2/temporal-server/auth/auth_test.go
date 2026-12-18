package auth_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"go.temporal.io/api/serviceerror"
	"go.temporal.io/api/workflowservice/v1"
	"go.temporal.io/server/common/authorization"
	"go.temporal.io/server/common/log"
	"go.temporal.io/server/common/metrics"
	"go.temporal.io/server/common/namespace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	"github.com/jomcgi/homelab/projects/factory/v2/temporal-server/auth"
)

func TestDefaultPolicyNamespaceIsolationUnit(t *testing.T) {
	policy := auth.DefaultPolicy()
	cm, err := auth.NewClaimMapper(policy)
	if err != nil {
		t.Fatalf("NewClaimMapper: %v", err)
	}
	az, err := auth.NewAuthorizer(policy)
	if err != nil {
		t.Fatalf("NewAuthorizer: %v", err)
	}

	ca := newTestPKI(t)

	factoryIDs := []string{
		auth.SPIFFEFactoryGitHubReceiver,
		auth.SPIFFEAuthorRunner,
		auth.SPIFFEReviewerRunner,
		auth.SPIFFEAuthorApply,
		auth.SPIFFEReviewApply,
		auth.SPIFFET3AteBridge,
	}
	intsecIDs := []string{
		auth.SPIFFEIntsecRunner,
		auth.SPIFFEIntsecApply,
	}
	unknownIDs := []string{
		"spiffe://cluster.local/ns/factory/sa/factory-connector",
		"spiffe://cluster.local/ns/default/sa/default",
		"spiffe://cluster.local/ns/factory-r-homelab/sa/coder",
	}

	workflowMethods := []string{
		"/temporal.api.workflowservice.v1.WorkflowService/StartWorkflowExecution",
		"/temporal.api.workflowservice.v1.WorkflowService/SignalWithStartWorkflowExecution",
		"/temporal.api.workflowservice.v1.WorkflowService/PollWorkflowTaskQueue",
		"/temporal.api.workflowservice.v1.WorkflowService/DescribeNamespace",
	}

	for _, id := range factoryIDs {
		claims, err := cm.GetClaims(ca.authInfoForURI(t, id))
		if err != nil {
			t.Fatalf("GetClaims(%s): %v", id, err)
		}
		for _, method := range workflowMethods {
			res, err := az.Authorize(context.Background(), claims, &authorization.CallTarget{
				APIName:   method,
				Namespace: auth.NamespaceFactory,
			})
			if err != nil || res.Decision != authorization.DecisionAllow {
				t.Errorf("expected ALLOW for %s on %s (%s), got decision=%v err=%v reason=%q",
					id, auth.NamespaceFactory, method, res.Decision, err, res.Reason)
			}
			res, err = az.Authorize(context.Background(), claims, &authorization.CallTarget{
				APIName:   method,
				Namespace: auth.NamespaceFactoryIntsec,
			})
			if err != nil || res.Decision != authorization.DecisionDeny {
				t.Errorf("expected DENY for %s on %s (%s), got decision=%v err=%v",
					id, auth.NamespaceFactoryIntsec, method, res.Decision, err)
			}
		}
		// Workers must not be able to mutate namespaces (Admin access).
		res, err := az.Authorize(context.Background(), claims, &authorization.CallTarget{
			APIName:   "/temporal.api.workflowservice.v1.WorkflowService/RegisterNamespace",
			Namespace: auth.NamespaceFactory,
		})
		if err != nil || res.Decision != authorization.DecisionDeny {
			t.Errorf("expected DENY for %s calling RegisterNamespace, got decision=%v err=%v", id, res.Decision, err)
		}
	}

	for _, id := range intsecIDs {
		claims, err := cm.GetClaims(ca.authInfoForURI(t, id))
		if err != nil {
			t.Fatalf("GetClaims(%s): %v", id, err)
		}
		for _, method := range workflowMethods {
			res, err := az.Authorize(context.Background(), claims, &authorization.CallTarget{
				APIName:   method,
				Namespace: auth.NamespaceFactoryIntsec,
			})
			if err != nil || res.Decision != authorization.DecisionAllow {
				t.Errorf("expected ALLOW for %s on %s (%s), got decision=%v err=%v reason=%q",
					id, auth.NamespaceFactoryIntsec, method, res.Decision, err, res.Reason)
			}
			res, err = az.Authorize(context.Background(), claims, &authorization.CallTarget{
				APIName:   method,
				Namespace: auth.NamespaceFactory,
			})
			if err != nil || res.Decision != authorization.DecisionDeny {
				t.Errorf("expected DENY for %s on %s (%s), got decision=%v err=%v",
					id, auth.NamespaceFactory, method, res.Decision, err)
			}
		}
	}

	for _, id := range unknownIDs {
		claims, err := cm.GetClaims(ca.authInfoForURI(t, id))
		if err != nil {
			t.Fatalf("GetClaims(%s): %v", id, err)
		}
		for _, ns := range []string{auth.NamespaceFactory, auth.NamespaceFactoryIntsec} {
			res, err := az.Authorize(context.Background(), claims, &authorization.CallTarget{
				APIName:   "/temporal.api.workflowservice.v1.WorkflowService/StartWorkflowExecution",
				Namespace: ns,
			})
			if err != nil || res.Decision != authorization.DecisionDeny {
				t.Errorf("expected DENY for unknown SPIFFE ID %s on %s, got decision=%v err=%v", id, ns, res.Decision, err)
			}
		}
	}

	// Unauthenticated callers must be denied on both namespaces.
	for _, ns := range []string{auth.NamespaceFactory, auth.NamespaceFactoryIntsec} {
		res, err := az.Authorize(context.Background(), nil, &authorization.CallTarget{
			APIName:   "/temporal.api.workflowservice.v1.WorkflowService/StartWorkflowExecution",
			Namespace: ns,
		})
		if err != nil || res.Decision != authorization.DecisionDeny {
			t.Errorf("expected DENY for nil claims on %s, got decision=%v err=%v", ns, res.Decision, err)
		}
	}

	// Health checks are permitted without leaking workflow access.
	for _, healthAPI := range []string{
		healthpb.Health_Check_FullMethodName,
		"/temporal.api.workflowservice.v1.WorkflowService/GetSystemInfo",
	} {
		res, err := az.Authorize(context.Background(), nil, &authorization.CallTarget{APIName: healthAPI})
		if err != nil || res.Decision != authorization.DecisionAllow {
			t.Errorf("expected ALLOW for health API %s, got decision=%v err=%v", healthAPI, res.Decision, err)
		}
	}
}

func TestClaimMapperRejectsInvalidCertificates(t *testing.T) {
	cm, err := auth.NewClaimMapper(auth.DefaultPolicy())
	if err != nil {
		t.Fatalf("NewClaimMapper: %v", err)
	}
	ca := newTestPKI(t)

	if _, err := cm.GetClaims(nil); err == nil {
		t.Error("expected error for nil AuthInfo")
	}
	if _, err := cm.GetClaims(&authorization.AuthInfo{AuthToken: "Bearer fake"}); err == nil {
		t.Error("expected error for token-only AuthInfo without mTLS")
	}
	if _, err := cm.GetClaims(ca.authInfoForURIs(t, nil)); err == nil {
		t.Error("expected error for cert without SPIFFE URI SAN")
	}
	if _, err := cm.GetClaims(ca.authInfoForURIs(t, []string{
		auth.SPIFFEAuthorRunner,
		auth.SPIFFEIntsecRunner,
	})); err == nil {
		t.Error("expected error for cert with multiple SPIFFE URI SANs")
	}
	if _, err := cm.GetClaims(ca.authInfoForURIs(t, []string{
		"spiffe://cluster.local/invalid/path",
	})); err == nil {
		t.Error("expected error for malformed SPIFFE URI path")
	}
}

func TestLoadPolicyFromYAML(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "policy.yaml")
	content := `
namespaces:
  factory:
    - spiffe://cluster.local/ns/factory/sa/author-runner
  factory-intsec:
    - spiffe://cluster.local/ns/factory/sa/intsec-runner
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := auth.LoadPolicy(path)
	if err != nil {
		t.Fatalf("LoadPolicy: %v", err)
	}
	if len(p.Namespaces["factory"]) != 1 || p.Namespaces["factory"][0] != auth.SPIFFEAuthorRunner {
		t.Fatalf("unexpected factory allowlist: %+v", p.Namespaces["factory"])
	}
}

// stubWorkflowServer tracks whether an RPC handler actually executed.
// Denied RPCs must never increment executions.
type stubWorkflowServer struct {
	workflowservice.UnimplementedWorkflowServiceServer
	executions atomic.Int64
}

func (s *stubWorkflowServer) StartWorkflowExecution(_ context.Context, _ *workflowservice.StartWorkflowExecutionRequest) (*workflowservice.StartWorkflowExecutionResponse, error) {
	s.executions.Add(1)
	return &workflowservice.StartWorkflowExecutionResponse{RunId: "run-1"}, nil
}

func (s *stubWorkflowServer) GetSystemInfo(_ context.Context, _ *workflowservice.GetSystemInfoRequest) (*workflowservice.GetSystemInfoResponse, error) {
	return &workflowservice.GetSystemInfoResponse{ServerVersion: "test"}, nil
}

type noopNamespaceChecker struct{}

func (noopNamespaceChecker) Exists(namespace.Name) error { return nil }

func TestMTLSGRPCAuthorizationIntegration(t *testing.T) {
	policy := auth.DefaultPolicy()
	cm, err := auth.NewClaimMapper(policy)
	if err != nil {
		t.Fatalf("NewClaimMapper: %v", err)
	}
	az, err := auth.NewAuthorizer(policy)
	if err != nil {
		t.Fatalf("NewAuthorizer: %v", err)
	}

	ca := newTestPKI(t)
	serverCert := ca.issueServerCert(t, "127.0.0.1")

	interceptor := authorization.NewInterceptor(
		cm,
		az,
		metrics.NoopMetricsHandler,
		log.NewNoopLogger(),
		noopNamespaceChecker{},
		nil,
		"",
		"",
		func() bool { return false },
		func() bool { return true },
		func(string) bool { return false },
		func() bool { return false },
	)

	// Use VerifyClientCertIfGiven on the test listener so we can ALSO verify that an
	// unauthenticated TLS caller is rejected with PermissionDenied by the Authorizer.
	serverTLS := &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{serverCert},
		ClientCAs:    ca.pool,
		ClientAuth:   tls.VerifyClientCertIfGiven,
	}
	// Mirror Temporal frontend's error-to-gRPC-status conversion interceptor so
	// serviceerror.PermissionDenied is serialized with codes.PermissionDenied on the wire.
	serviceErrorInterceptor := func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		resp, err := handler(ctx, req)
		if err != nil {
			return nil, serviceerror.ToStatus(err).Err()
		}
		return resp, nil
	}
	srv := grpc.NewServer(
		grpc.Creds(credentials.NewTLS(serverTLS)),
		grpc.ChainUnaryInterceptor(serviceErrorInterceptor, interceptor.Intercept),
	)
	wfSvc := &stubWorkflowServer{}
	workflowservice.RegisterWorkflowServiceServer(srv, wfSvc)

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer srv.Stop()
	go func() { _ = srv.Serve(lis) }()

	dialWithClientCert := func(cert *tls.Certificate) workflowservice.WorkflowServiceClient {
		t.Helper()
		tlsCfg := &tls.Config{
			MinVersion: tls.VersionTLS13,
			RootCAs:    ca.pool,
			ServerName: "127.0.0.1",
		}
		if cert != nil {
			tlsCfg.Certificates = []tls.Certificate{*cert}
		}
		conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(credentials.NewTLS(tlsCfg)))
		if err != nil {
			t.Fatalf("grpc.NewClient: %v", err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		return workflowservice.NewWorkflowServiceClient(conn)
	}

	callStart := func(c workflowservice.WorkflowServiceClient, ns string) error {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := c.StartWorkflowExecution(ctx, &workflowservice.StartWorkflowExecutionRequest{
			Namespace:  ns,
			WorkflowId: "test-wf",
		})
		return err
	}

	// 1. Every allowed factory SPIFFE ID succeeds on factory and gets PermissionDenied on factory-intsec.
	for _, id := range policy.Namespaces[auth.NamespaceFactory] {
		cert := ca.issueClientCert(t, []string{id})
		client := dialWithClientCert(&cert)

		before := wfSvc.executions.Load()
		if err := callStart(client, auth.NamespaceFactory); err != nil {
			t.Errorf("factory caller %s on factory: unexpected error %v", id, err)
		}
		if wfSvc.executions.Load() != before+1 {
			t.Errorf("factory caller %s did not reach handler on factory", id)
		}

		before = wfSvc.executions.Load()
		err := callStart(client, auth.NamespaceFactoryIntsec)
		if status.Code(err) != codes.PermissionDenied {
			t.Errorf("factory caller %s on factory-intsec: got code %v (err=%v), want PermissionDenied", id, status.Code(err), err)
		}
		if wfSvc.executions.Load() != before {
			t.Errorf("factory caller %s executed handler on factory-intsec despite PermissionDenied", id)
		}
	}

	// 2. Every allowed factory-intsec SPIFFE ID succeeds on factory-intsec and gets PermissionDenied on factory.
	for _, id := range policy.Namespaces[auth.NamespaceFactoryIntsec] {
		cert := ca.issueClientCert(t, []string{id})
		client := dialWithClientCert(&cert)

		before := wfSvc.executions.Load()
		if err := callStart(client, auth.NamespaceFactoryIntsec); err != nil {
			t.Errorf("intsec caller %s on factory-intsec: unexpected error %v", id, err)
		}
		if wfSvc.executions.Load() != before+1 {
			t.Errorf("intsec caller %s did not reach handler on factory-intsec", id)
		}

		before = wfSvc.executions.Load()
		err := callStart(client, auth.NamespaceFactory)
		if status.Code(err) != codes.PermissionDenied {
			t.Errorf("intsec caller %s on factory: got code %v (err=%v), want PermissionDenied", id, status.Code(err), err)
		}
		if wfSvc.executions.Load() != before {
			t.Errorf("intsec caller %s executed handler on factory despite PermissionDenied", id)
		}
	}

	// 3. Unknown SPIFFE ID, cert with no SPIFFE SAN, and unauthenticated caller are DENIED on both namespaces.
	unknownCert := ca.issueClientCert(t, []string{"spiffe://cluster.local/ns/other/sa/intruder"})
	noSPIFFECert := ca.issueClientCert(t, nil)
	deniedClients := []struct {
		name   string
		client workflowservice.WorkflowServiceClient
	}{
		{"unknown-spiffe", dialWithClientCert(&unknownCert)},
		{"no-spiffe-san", dialWithClientCert(&noSPIFFECert)},
		{"unauthenticated", dialWithClientCert(nil)},
	}
	for _, tc := range deniedClients {
		for _, ns := range []string{auth.NamespaceFactory, auth.NamespaceFactoryIntsec} {
			before := wfSvc.executions.Load()
			err := callStart(tc.client, ns)
			if status.Code(err) != codes.PermissionDenied {
				t.Errorf("%s on %s: got code %v (err=%v), want PermissionDenied", tc.name, ns, status.Code(err), err)
			}
			if wfSvc.executions.Load() != before {
				t.Errorf("%s executed handler on %s despite PermissionDenied", tc.name, ns)
			}
		}
	}
}

type testPKI struct {
	caCert *x509.Certificate
	caKey  *ecdsa.PrivateKey
	pool   *x509.CertPool
}

func newTestPKI(t *testing.T) *testPKI {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test-spiffe-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(caCert)
	return &testPKI{caCert: caCert, caKey: key, pool: pool}
}

func (p *testPKI) issueServerCert(t *testing.T, ip string) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: ip},
		IPAddresses:  []net.IP{net.ParseIP(ip)},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, p.caCert, &key.PublicKey, p.caKey)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{
		Certificate: [][]byte{der, p.caCert.Raw},
		PrivateKey:  key,
	}
}

func (p *testPKI) issueClientCert(t *testing.T, uris []string) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var parsedURIs []*url.URL
	for _, raw := range uris {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatalf("parse URI %q: %v", raw, err)
		}
		parsedURIs = append(parsedURIs, u)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: "test-client"},
		URIs:         parsedURIs,
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, p.caCert, &key.PublicKey, p.caKey)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{
		Certificate: [][]byte{der, p.caCert.Raw},
		PrivateKey:  key,
		Leaf:        leaf,
	}
}

func (p *testPKI) authInfoForURI(t *testing.T, spiffeID string) *authorization.AuthInfo {
	t.Helper()
	return p.authInfoForURIs(t, []string{spiffeID})
}

func (p *testPKI) authInfoForURIs(t *testing.T, uris []string) *authorization.AuthInfo {
	t.Helper()
	cert := p.issueClientCert(t, uris)
	return &authorization.AuthInfo{
		TLSSubject: &cert.Leaf.Subject,
		TLSConnection: &credentials.TLSInfo{
			State: tls.ConnectionState{
				VerifiedChains: [][]*x509.Certificate{{cert.Leaf, p.caCert}},
			},
		},
	}
}

func TestInternalFrontendLoopbackAuthorization(t *testing.T) {
	az, err := auth.NewAuthorizer(auth.DefaultPolicy())
	if err != nil {
		t.Fatalf("NewAuthorizer: %v", err)
	}
	target := &authorization.CallTarget{
		APIName:   "/temporal.api.workflowservice.v1.WorkflowService/StartWorkflowExecution",
		Namespace: "temporal-system",
	}
	internalMapperClaims, err := authorization.NewInternalClaimMapper().GetClaims(nil)
	if err != nil {
		t.Fatalf("NewInternalClaimMapper().GetClaims: %v", err)
	}

	cases := []struct {
		name   string
		claims *authorization.Claims
	}{
		{name: "noop-claim-mapper", claims: &authorization.Claims{System: authorization.RoleAdmin}},
		{name: "internal-claim-mapper", claims: internalMapperClaims},
	}

	loopbackCtx := peer.NewContext(context.Background(), &peer.Peer{
		Addr: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 54321},
	})
	remoteCtx := peer.NewContext(context.Background(), &peer.Peer{
		Addr: &net.TCPAddr{IP: net.IPv4(10, 42, 0, 99), Port: 54321},
	})
	tlsLoopbackCtx := peer.NewContext(context.Background(), &peer.Peer{
		Addr:     &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 54321},
		AuthInfo: credentials.TLSInfo{},
	})

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Plaintext loopback internal-frontend call is allowed.
			res, err := az.Authorize(loopbackCtx, tc.claims, target)
			if err != nil || res.Decision != authorization.DecisionAllow {
				t.Fatalf("expected ALLOW for loopback internal-frontend, got decision=%v err=%v reason=%q", res.Decision, err, res.Reason)
			}

			// Missing peer context fails closed.
			res, err = az.Authorize(context.Background(), tc.claims, target)
			if err != nil || res.Decision != authorization.DecisionDeny {
				t.Fatalf("expected DENY without peer context, got decision=%v err=%v", res.Decision, err)
			}

			// Non-loopback peer fails closed.
			res, err = az.Authorize(remoteCtx, tc.claims, target)
			if err != nil || res.Decision != authorization.DecisionDeny {
				t.Fatalf("expected DENY for remote peer, got decision=%v err=%v", res.Decision, err)
			}

			// TLS peer (frontend) fails closed even from loopback.
			res, err = az.Authorize(tlsLoopbackCtx, tc.claims, target)
			if err != nil || res.Decision != authorization.DecisionDeny {
				t.Fatalf("expected DENY for TLS peer, got decision=%v err=%v", res.Decision, err)
			}
		})
	}

	// Non-internal subject with RoleAdmin on plaintext loopback still fails closed.
	spoofedClaims := &authorization.Claims{
		System:   authorization.RoleAdmin,
		Subject:  "spiffe://cluster.local/ns/other/sa/intruder",
		AuthType: "spiffe",
	}
	res, err := az.Authorize(loopbackCtx, spoofedClaims, target)
	if err != nil || res.Decision != authorization.DecisionDeny {
		t.Fatalf("expected DENY for non-internal subject on loopback, got decision=%v err=%v", res.Decision, err)
	}
}
