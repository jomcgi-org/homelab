package author

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type staticTokenSource struct{ tok string }

func (s staticTokenSource) Token(_ context.Context, _ string) (string, error) { return s.tok, nil }

func TestValidatePushGuardURL(t *testing.T) {
	if err := ValidatePushGuardURL(DefaultPushGuardURL); err != nil {
		t.Fatalf("DefaultPushGuardURL rejected: %v", err)
	}
	longClusterSuffix := ".svc." + "cluster.local"
	for _, bad := range []string{
		"http://factory-push-guard.factory-r-homelab.svc/jomcgi-org/homelab.git",
		"https://github.com/jomcgi-org/homelab.git",
		"https://factory-push-guard.factory-r-homelab" + longClusterSuffix + "/jomcgi-org/homelab.git",
		"not-a-url",
	} {
		if err := ValidatePushGuardURL(bad); err == nil {
			t.Errorf("ValidatePushGuardURL(%q) succeeded, want error", bad)
		}
	}
}

// serveReceivePack answers a push with git itself.
func serveReceivePack(w http.ResponseWriter, r *http.Request, repo string) {
	switch {
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/info/refs") && r.URL.RawQuery == "service=git-receive-pack":
		cmd := exec.Command("git", "receive-pack", "--stateless-rpc", "--advertise-refs", repo)
		out, err := cmd.Output()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/x-git-receive-pack-advertisement")
		banner := "# service=git-receive-pack\n"
		fmt.Fprintf(w, "%04x%s0000", len(banner)+4, banner)
		_, _ = w.Write(out)
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/git-receive-pack"):
		body, _ := io.ReadAll(r.Body)
		cmd := exec.Command("git", "receive-pack", "--stateless-rpc", repo)
		cmd.Stdin = bytes.NewReader(body)
		out, err := cmd.Output()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/x-git-receive-pack-result")
		_, _ = w.Write(out)
	default:
		http.NotFound(w, r)
	}
}

// The guard gives one answer for each failure of a push, and the run needs to
// know whether the branch moved, the guard is down or it refuses the content.
func TestPushBareRepoNamesTheFailure(t *testing.T) {
	fx := newBundleFixture(t)
	runTestGit(t, fx.workDir, "checkout", "-q", "-b", "factory/lease")
	commit := func(text string) string {
		if err := os.WriteFile(filepath.Join(fx.workDir, "hello.txt"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		runTestGit(t, fx.workDir, "commit", "-qam", text)
		return runTestGit(t, fx.workDir, "rev-parse", "HEAD")
	}
	first, second := commit("one"), commit("two")
	staging := filepath.Join(t.TempDir(), "staging.git")
	runTestGit(t, t.TempDir(), "clone", "-q", "--bare", fx.baseRepo, staging)

	const ref = "refs/heads/factory/lease"
	var posts int
	var down bool
	var onPost func()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if down {
			http.Error(w, "receiver busy", http.StatusServiceUnavailable)
			return
		}
		if r.Method == http.MethodPost {
			if posts++; onPost != nil {
				onPost()
			}
		}
		serveReceivePack(w, r, staging)
	}))
	defer srv.Close()
	client, err := NewPushGuardClient(PushGuardConfig{
		URL: srv.URL + "/o/r.git", HTTPClient: srv.Client(), Tokens: staticTokenSource{tok: "t"},
	})
	if err != nil {
		t.Fatal(err)
	}
	refuse := func(yes bool) {
		code := "0"
		if yes {
			code = "1"
		}
		if err := os.WriteFile(filepath.Join(staging, "hooks", "pre-receive"), []byte("#!/bin/sh\nexit "+code+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	for _, step := range []struct {
		name   string
		before func()
		lease  string
		head   string
		want   error // nil, ErrBranchMoved, ErrPushRefused or errAny
		posts  int
	}{
		{name: "the first push", lease: zeroGitSHA, head: first, posts: 1},
		{name: "the same push again after a lost answer", lease: zeroGitSHA, head: first},
		{name: "a push with an old lease", lease: zeroGitSHA, head: second, want: ErrBranchMoved},
		{name: "the guard is down", before: func() { down = true }, lease: first, head: second, want: errAny},
		{
			name: "the guard refuses the content", lease: first, head: second, want: ErrPushRefused, posts: 1,
			before: func() { down = false; refuse(true) },
		},
		{
			name: "the guard goes down during the push", lease: first, head: second, want: errAny, posts: 1,
			before: func() { onPost = func() { down = true } },
		},
		{
			name: "the branch moves during the push", lease: first, head: second, want: ErrBranchMoved, posts: 1,
			before: func() {
				refuse(false)
				down, onPost = false, func() { runTestGit(t, staging, "update-ref", ref, fx.baseSHA) }
			},
		},
		{name: "a push with the new lease", before: func() { onPost = nil }, lease: fx.baseSHA, head: second, posts: 1},
	} {
		posts = 0
		if step.before != nil {
			step.before()
		}
		err := client.PushBareRepo(context.Background(), GuardedPushRequest{
			Repository: "o/r", BareRepoDir: fx.workDir, TargetRef: ref, HeadSHA: step.head, ExpectedOldSHA: step.lease,
		})
		ok := errors.Is(err, step.want)
		if step.want == errAny {
			ok = err != nil && !errors.Is(err, ErrBranchMoved) && !errors.Is(err, ErrPushRefused)
		}
		if !ok || posts != step.posts {
			t.Fatalf("%s: error %v and %d posts, want %v and %d", step.name, err, posts, step.want, step.posts)
		}
	}
	if got := runTestGit(t, staging, "rev-parse", ref); got != second {
		t.Fatalf("the branch is at %s, want %s", got, second)
	}
}

var errAny = errors.New("an error that a later attempt can solve")

func TestPushGuardClientTLS13MTLSAndBasicAuth(t *testing.T) {
	ctx := context.Background()
	fx := newBundleFixture(t)

	// Prepare a local commit to push into a fresh staging bare repo behind an mTLS TLS 1.3 receiver.
	runTestGit(t, fx.workDir, "checkout", "-q", "-b", "factory/mtls-push")
	if err := os.WriteFile(filepath.Join(fx.workDir, "pushed.txt"), []byte("hello mtls\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, fx.workDir, "add", "pushed.txt")
	runTestGit(t, fx.workDir, "commit", "-qm", "mtls guarded push")
	headSHA := runTestGit(t, fx.workDir, "rev-parse", "HEAD")

	// Prepare push-guard staging bare repo seeded with base commit.
	stagingRepo := filepath.Join(t.TempDir(), "staging.git")
	runTestGit(t, t.TempDir(), "clone", "-q", "--bare", fx.baseRepo, stagingRepo)

	// Issue CA + server cert (for 127.0.0.1) + author-apply client cert with SPIFFE SAN.
	caPub, caPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Add(-time.Minute)
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test-ca"},
		NotBefore:             now,
		NotAfter:              now.Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, caPub, caPriv)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})

	issueLeaf := func(tmpl *x509.Certificate) ([]byte, []byte) {
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, caCert, pub, caPriv)
		if err != nil {
			t.Fatal(err)
		}
		privDER, err := x509.MarshalPKCS8PrivateKey(priv)
		if err != nil {
			t.Fatal(err)
		}
		return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
			pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privDER})
	}

	srvCertPEM, srvKeyPEM := issueLeaf(&x509.Certificate{
		SerialNumber: big.NewInt(2),
		NotBefore:    now,
		NotAfter:     now.Add(time.Hour),
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	})
	srvTLSCert, err := tls.X509KeyPair(srvCertPEM, srvKeyPEM)
	if err != nil {
		t.Fatal(err)
	}

	authorURI, _ := url.Parse("spiffe://cluster.local/ns/factory/sa/author-apply")
	cliCertPEM, cliKeyPEM := issueLeaf(&x509.Certificate{
		SerialNumber: big.NewInt(3),
		NotBefore:    now,
		NotAfter:     now.Add(time.Hour),
		URIs:         []*url.URL{authorURI},
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	})

	certDir := t.TempDir()
	caFile := filepath.Join(certDir, "ca.pem")
	cliCertFile := filepath.Join(certDir, "client.pem")
	cliKeyFile := filepath.Join(certDir, "client.key")
	_ = os.WriteFile(caFile, caPEM, 0o600)
	_ = os.WriteFile(cliCertFile, cliCertPEM, 0o600)
	_ = os.WriteFile(cliKeyFile, cliKeyPEM, 0o600)

	clientPool := x509.NewCertPool()
	clientPool.AppendCertsFromPEM(caPEM)

	var sawTLS13, sawSPIFFE, sawBasic bool
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS != nil && r.TLS.Version == tls.VersionTLS13 {
			sawTLS13 = true
		}
		if r.TLS != nil && len(r.TLS.VerifiedChains) > 0 && len(r.TLS.VerifiedChains[0]) > 0 {
			for _, u := range r.TLS.VerifiedChains[0][0].URIs {
				if u.String() == authorURI.String() {
					sawSPIFFE = true
				}
			}
		}
		user, pass, ok := r.BasicAuth()
		if !ok || user != "x-access-token" || pass != "ghs_test_token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		sawBasic = true
		serveReceivePack(w, r, stagingRepo)
	}))
	srv.TLS = &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{srvTLSCert},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    clientPool,
	}
	srv.StartTLS()
	defer srv.Close()

	client, err := NewPushGuardClient(PushGuardConfig{
		URL:            srv.URL + "/jomcgi-org/homelab.git",
		ClientCertFile: cliCertFile,
		ClientKeyFile:  cliKeyFile,
		CAFile:         caFile,
		Tokens:         staticTokenSource{tok: "ghs_test_token"},
	})
	if err != nil {
		t.Fatalf("NewPushGuardClient: %v", err)
	}

	const ref = "refs/heads/factory/mtls-push"
	if err := client.PushBareRepo(ctx, GuardedPushRequest{
		Repository:     "jomcgi-org/homelab",
		BareRepoDir:    fx.workDir,
		TargetRef:      ref,
		HeadSHA:        headSHA,
		ExpectedOldSHA: zeroGitSHA,
	}); err != nil {
		t.Fatalf("PushBareRepo: %v", err)
	}
	if !sawTLS13 || !sawSPIFFE || !sawBasic {
		t.Fatalf("expected TLS1.3+SPIFFE+Basic: tls13=%v spiffe=%v basic=%v", sawTLS13, sawSPIFFE, sawBasic)
	}
	if got := runTestGit(t, stagingRepo, "rev-parse", ref); got != headSHA {
		t.Fatalf("staging ref = %s, want %s", got, headSHA)
	}

	// DeleteRef removes the ref with force-with-lease semantics.
	if err := client.DeleteRef(ctx, GuardedDeleteRefRequest{
		Repository:     "jomcgi-org/homelab",
		TargetRef:      ref,
		ExpectedOldSHA: headSHA,
	}); err != nil {
		t.Fatalf("DeleteRef: %v", err)
	}
	refs, err := client.DiscoverRefs(ctx, "jomcgi-org/homelab")
	if err != nil {
		t.Fatalf("DiscoverRefs after delete: %v", err)
	}
	if _, stillExists := refs[ref]; stillExists {
		t.Fatalf("ref %s still exists after DeleteRef", ref)
	}
}

type fakeCanaryPusherAndGH struct {
	refs map[string]string
}

func (f *fakeCanaryPusherAndGH) PushBareRepo(_ context.Context, req GuardedPushRequest) error {
	if f.refs == nil {
		f.refs = map[string]string{}
	}
	cur := f.refs[req.TargetRef]
	if cur == "" {
		cur = zeroGitSHA
	}
	if req.ExpectedOldSHA != "" && req.ExpectedOldSHA != cur {
		return fmt.Errorf("lease mismatch: got %s want %s", cur, req.ExpectedOldSHA)
	}
	f.refs[req.TargetRef] = req.HeadSHA
	return nil
}

func (f *fakeCanaryPusherAndGH) DeleteRef(_ context.Context, req GuardedDeleteRefRequest) error {
	if cur := f.refs[req.TargetRef]; cur != req.ExpectedOldSHA {
		return fmt.Errorf("delete lease mismatch: got %s want %s", cur, req.ExpectedOldSHA)
	}
	delete(f.refs, req.TargetRef)
	return nil
}

func (f *fakeCanaryPusherAndGH) GetRefSHA(_ context.Context, _, _, ref string) (string, error) {
	return f.refs[ref], nil
}

func (f *fakeCanaryPusherAndGH) GetPullRequest(context.Context, string, string, int) (*PullRequestRecord, error) {
	return nil, nil
}

func (f *fakeCanaryPusherAndGH) FindOpenPullRequestByBranch(context.Context, string, string, string) (*PullRequestRecord, error) {
	return nil, nil
}

func (f *fakeCanaryPusherAndGH) CreatePullRequest(context.Context, string, string, string, string, string, string) (*PullRequestRecord, error) {
	return nil, nil
}

func (f *fakeCanaryPusherAndGH) UpdatePullRequest(context.Context, string, string, int, string, string) (*PullRequestRecord, error) {
	return nil, nil
}

func (f *fakeCanaryPusherAndGH) CommentPullRequest(context.Context, string, string, int, string) (int64, error) {
	return 0, nil
}

func (f *fakeCanaryPusherAndGH) ClosePullRequest(context.Context, string, string, int) error {
	return nil
}

func (f *fakeCanaryPusherAndGH) EnqueuePullRequest(context.Context, string, string, string, string, string) (string, error) {
	return "", nil
}

func (f *fakeCanaryPusherAndGH) DequeuePullRequest(context.Context, string, string, string) error {
	return nil
}

func TestRunGuardedPushCanaryProbePhases(t *testing.T) {
	ctx := context.Background()
	fx := newBundleFixture(t)
	fake := &fakeCanaryPusherAndGH{refs: map[string]string{}}

	// Full probe publishes and cleans up cleanly.
	res, err := RunGuardedPushCanaryProbe(ctx, fake, fake, fx.baseRepo, CanaryProbeInput{
		ProbeID:    "probe-11111111-2222-3333-4444-555555555555",
		Repository: "jomcgi-org/homelab",
		ParentSHA:  fx.baseSHA,
		Phase:      "full",
	})
	if err != nil {
		t.Fatalf("full canary probe: %v", err)
	}
	if !res.Published || !res.CleanedUp || res.Ref != "refs/heads/factory/canary-probe-11111111-2222-3333-4444-555555555555" {
		t.Fatalf("unexpected full canary result: %+v", res)
	}
	if len(fake.refs) != 0 {
		t.Fatalf("expected all temporary canary refs removed, got %+v", fake.refs)
	}

	// Publish-only followed by idempotent cleanup (guard_probe_cleanup).
	pubRes, err := RunGuardedPushCanaryProbe(ctx, fake, fake, fx.baseRepo, CanaryProbeInput{
		ProbeID:    "probe-split-1",
		Repository: "jomcgi-org/homelab",
		ParentSHA:  fx.baseSHA,
		Phase:      "publish",
	})
	if err != nil || !pubRes.Published || pubRes.CleanedUp {
		t.Fatalf("publish canary probe = %+v err=%v", pubRes, err)
	}
	if fake.refs[pubRes.Ref] != pubRes.CommitSHA {
		t.Fatalf("expected published ref %s -> %s", pubRes.Ref, pubRes.CommitSHA)
	}

	clean1, err := RunGuardedPushCanaryProbe(ctx, fake, fake, fx.baseRepo, CanaryProbeInput{
		ProbeID:    "probe-split-1",
		Repository: "jomcgi-org/homelab",
		ParentSHA:  fx.baseSHA,
		Phase:      "cleanup",
	})
	if err != nil || !clean1.CleanedUp {
		t.Fatalf("cleanup canary probe = %+v err=%v", clean1, err)
	}
	// Repeating cleanup after deletion already reached GitHub succeeds idempotently.
	clean2, err := RunGuardedPushCanaryProbe(ctx, fake, fake, fx.baseRepo, CanaryProbeInput{
		ProbeID:    "probe-split-1",
		Repository: "jomcgi-org/homelab",
		ParentSHA:  fx.baseSHA,
		Phase:      "cleanup",
	})
	if err != nil || !clean2.CleanedUp {
		t.Fatalf("idempotent cleanup canary probe = %+v err=%v", clean2, err)
	}
}
