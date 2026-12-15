package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

func TestOnlyGatewayIdentity(t *testing.T) {
	gateway, err := url.Parse(gatewayID)
	if err != nil {
		t.Fatal(err)
	}
	wrong, err := url.Parse("spiffe://cluster.local/ns/factory/sa/atenet-egress")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		peer    *url.URL
		allowed bool
	}{{gateway, true}, {wrong, false}, {nil, false}} {
		var state tls.ConnectionState
		if tc.peer != nil {
			state.VerifiedChains = [][]*x509.Certificate{{{URIs: []*url.URL{tc.peer}}}}
		}
		if err := authorizeGateway(state); (err == nil) != tc.allowed {
			t.Fatalf("gateway identity %v: %v", tc.peer, err)
		}
	}
}

func TestRejectsOtherRoutesAndMissingCredential(t *testing.T) {
	h := newReceiver("", "", "")
	for _, tc := range []struct {
		method, path string
		status       int
	}{
		{http.MethodGet, route + "/info/refs?service=git-upload-pack", http.StatusNotFound},
		{http.MethodPost, route + "/git-upload-pack", http.StatusNotFound},
		{http.MethodGet, "/different.git/info/refs?service=git-receive-pack", http.StatusNotFound},
		{http.MethodPost, route + "/git-receive-pack", http.StatusUnauthorized},
		{http.MethodGet, route + "/info/refs?service=git-receive-pack", http.StatusUnauthorized},
		// The same endpoints without the .git suffix; a trailing slash on the
		// remote URL gives these same paths.
		{http.MethodPost, bareRoute + "/git-receive-pack", http.StatusUnauthorized},
		{http.MethodGet, bareRoute + "/info/refs?service=git-receive-pack", http.StatusUnauthorized},
		{http.MethodGet, bareRoute + "/info/refs?service=git-upload-pack", http.StatusNotFound},
		{http.MethodPost, bareRoute + "/git-upload-pack", http.StatusNotFound},
		{http.MethodGet, bareRoute + "x/info/refs?service=git-receive-pack", http.StatusNotFound},
		{http.MethodGet, bareRoute + "/.git/info/refs?service=git-receive-pack", http.StatusNotFound},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != tc.status {
			t.Errorf("%s %s got %d, want %d", tc.method, tc.path, w.Code, tc.status)
		}
	}
}

func TestOversizedRequestIsRejectedBeforeGitStarts(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, route+"/git-receive-pack", nil)
	req.SetBasicAuth("x-access-token", "fixture")
	req.Header.Set("Content-Type", "application/x-git-receive-pack-request")
	req.ContentLength = maxPack + 1
	w := httptest.NewRecorder()
	newReceiver("", "", "").ServeHTTP(w, req)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("got %d, want 413", w.Code)
	}
}

func TestIndexMustMatchThePin(t *testing.T) {
	tmp := t.TempDir()
	dir := filepath.Join(tmp, "indices")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	raw := []byte("harmless index fixture")
	digest := fmt.Sprintf("%x", sha256.Sum256(raw))
	path := filepath.Join(dir, digest+".json")
	write(t, path, raw, 0o600)
	if got, err := verifiedIndex(tmp, digest); err != nil || got != path {
		t.Fatalf("valid pin: %s %v", got, err)
	}
	write(t, path, []byte("changed fixture"), 0o600)
	if _, err := verifiedIndex(tmp, digest); err == nil {
		t.Fatal("changed index was accepted")
	}
}

func TestGitPushIsCheckedBeforeItReachesUpstream(t *testing.T) {
	tmp := t.TempDir()
	local, staging, upstream := filepath.Join(tmp, "local"), filepath.Join(tmp, "staging.git"), filepath.Join(tmp, "upstream.git")
	git(t, tmp, "init", "-q", local)
	git(t, local, "config", "user.name", "fixture")
	git(t, local, "config", "user.email", "fixture@example.com")
	write(t, filepath.Join(local, "tracked.txt"), []byte("initial\n"), 0o600)
	git(t, local, "add", "tracked.txt")
	git(t, local, "commit", "-qm", "initial")
	git(t, tmp, "clone", "-q", "--bare", local, upstream)
	git(t, tmp, "clone", "-q", "--bare", upstream, staging)

	hook := os.Getenv("PUSH_GUARD_TEST_HOOK")
	if hook == "" {
		hook = "../pre-receive"
	} else if !filepath.IsAbs(hook) {
		hook = filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv("TEST_WORKSPACE"), hook)
	}
	raw, err := os.ReadFile(hook)
	if err != nil {
		t.Fatal(err)
	}
	installed := filepath.Join(staging, "hooks", "pre-receive")
	write(t, installed, raw, 0o700)

	const ref = "refs/heads/factory/harmless-fixture"
	sample := bytes.Repeat([]byte("synthetic protected analysis fixture\n"), 900)
	reference := filepath.Join(tmp, "reference")
	write(t, reference, sample, 0o600)
	index := filepath.Join(tmp, "index.json")
	out, err := exec.Command(installed, "--index", reference, reference).Output()
	if err != nil {
		t.Fatal(err)
	}
	write(t, index, out, 0o600)
	git(t, staging, "config", "remote.fixture.url", upstream)
	// A local test transport needs to clear the sender's object quarantine.
	// Over HTTPS the upstream process cannot inherit this environment.
	git(t, staging, "config", "remote.fixture.receivepack",
		"env -u GIT_QUARANTINE_PATH -u GIT_OBJECT_DIRECTORY -u GIT_ALTERNATE_OBJECT_DIRECTORIES git-receive-pack")
	srv := httptest.NewServer(newReceiver(staging, index, "fixture"))
	defer srv.Close()
	dest := srv.URL + route
	pushTo := func(url, branch string) (string, error) {
		cmd := exec.Command("/usr/bin/git", "-c", "http.extraHeader=Authorization: Basic eC1hY2Nlc3MtdG9rZW46Zml4dHVyZQ==",
			"push", url, "HEAD:"+branch)
		cmd.Dir = local
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	push := func(branch string) (string, error) { return pushTo(dest, branch) }
	forcePush := func(branch string) (string, error) {
		cmd := exec.Command("/usr/bin/git", "-c", "http.extraHeader=Authorization: Basic eC1hY2Nlc3MtdG9rZW46Zml4dHVyZQ==",
			"push", "--force", dest, "HEAD:"+branch)
		cmd.Dir = local
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	// A clone without the .git suffix, or with a trailing slash, reaches
	// the same hook and upstream.
	for _, url := range []string{srv.URL + bareRoute, srv.URL + bareRoute + "/"} {
		git(t, local, "commit", "--allow-empty", "-qm", "push to "+url)
		if out, err := pushTo(url, ref); err != nil {
			t.Fatalf("push to %s: %v\n%s", url, err, out)
		}
		if got, want := git(t, upstream, "rev-parse", ref), git(t, local, "rev-parse", "HEAD"); got != want {
			t.Fatalf("push to %s: upstream got %s, want %s", url, got, want)
		}
	}
	git(t, local, "commit", "--allow-empty", "-qm", "ordinary push")
	if out, err := push(ref); err != nil {
		t.Fatalf("ordinary push: %v\n%s", err, out)
	}
	good := git(t, local, "rev-parse", "HEAD")
	if got := git(t, upstream, "rev-parse", ref); got != good {
		t.Fatalf("upstream got %s, want %s", got, good)
	}
	for _, tc := range []struct {
		name string
		data []byte
		want string
	}{
		{"oversized", make([]byte, 1024*1024+1), "blob exceeds 1 MiB"},
		{"protected", sample[80:20000], "protected content"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			git(t, local, "checkout", "-q", "--detach", good)
			write(t, filepath.Join(local, "candidate"), tc.data, 0o600)
			git(t, local, "add", "candidate")
			git(t, local, "commit", "-qm", "add "+tc.name)
			git(t, local, "rm", "-q", "candidate")
			git(t, local, "commit", "-qm", "remove candidate at tip")
			if out, err := push(ref); err == nil || !strings.Contains(out, tc.want) {
				t.Fatalf("candidate was not correctly rejected: %v\n%s", err, out)
			}
			for _, dir := range []string{upstream, staging} {
				if got := git(t, dir, "rev-parse", ref); got != good {
					t.Errorf("%s moved to %s", dir, got)
				}
			}
		})
	}

	t.Run("a clean rebase after the branch moved outside the receiver", func(t *testing.T) {
		// HOME-804: with the guard off, the coder pushed straight to GitHub,
		// so the staging ref kept an older tip.
		git(t, local, "checkout", "-q", "--detach", good)
		git(t, local, "commit", "--allow-empty", "-qm", "pushed while the guard was off")
		outside := git(t, local, "rev-parse", "HEAD")
		git(t, local, "push", "-q", upstream, "HEAD:"+ref)
		if got := git(t, staging, "rev-parse", ref); got == outside {
			t.Fatal("fixture: staging already has the outside push")
		}
		// The rebase round rewrites the branch: the new head does not
		// contain the old upstream tip.
		git(t, local, "checkout", "-q", "--detach", good)
		git(t, local, "commit", "--allow-empty", "-qm", "rebased work")
		rebased := git(t, local, "rev-parse", "HEAD")
		if out, err := forcePush(ref); err != nil {
			t.Fatalf("clean rebase was rejected: %v\n%s", err, out)
		}
		if got := git(t, upstream, "rev-parse", ref); got != rebased {
			t.Fatalf("upstream got %s, want %s", got, rebased)
		}
		if n := git(t, upstream, "rev-list", "--merges", "--count", rebased); n != "0" {
			t.Fatalf("rebased head holds %s merge commits", n)
		}
		good = rebased
	})

	t.Run("public base advances outside the receiver", func(t *testing.T) {
		git(t, local, "checkout", "-q", "--detach", good)
		write(t, filepath.Join(local, "public-large"), make([]byte, 1024*1024+1), 0o600)
		git(t, local, "add", "public-large")
		git(t, local, "commit", "-qm", "advance public main with a large fixture")
		mainRef := git(t, upstream, "symbolic-ref", "HEAD")
		git(t, local, "push", upstream, "HEAD:"+mainRef)

		git(t, local, "commit", "--allow-empty", "-qm", "ordinary push from public main")
		if out, err := push(ref); err != nil {
			t.Fatalf("push on the fresh public base: %v\n%s", err, out)
		}
		want := git(t, local, "rev-parse", "HEAD")
		if got := git(t, upstream, "rev-parse", ref); got != want {
			t.Fatalf("upstream got %s, want %s", got, want)
		}
	})
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("/usr/bin/git", args...)
	cmd.Dir = dir
	data, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatal(fmt.Errorf("git %s: %w\n%s", args[0], err, data))
	}
	return strings.TrimSpace(string(data))
}

func write(t *testing.T, path string, data []byte, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, data, mode); err != nil {
		t.Fatal(err)
	}
}

func TestGatewayRequiresVerifiedLeaf(t *testing.T) {
	id, err := url.Parse(gatewayID)
	if err != nil {
		t.Fatal(err)
	}
	gateway := &x509.Certificate{URIs: []*url.URL{id}}
	other := &x509.Certificate{}
	for _, tc := range []struct {
		name    string
		chains  [][]*x509.Certificate
		allowed bool
	}{
		{"unverified peer", nil, false},
		{"identity on issuer only", [][]*x509.Certificate{{other, gateway}}, false},
		{"verified gateway leaf", [][]*x509.Certificate{{}, {gateway, other}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := tls.ConnectionState{PeerCertificates: []*x509.Certificate{gateway}, VerifiedChains: tc.chains}
			if err := authorizeGateway(state); (err == nil) != tc.allowed {
				t.Fatalf("authorizeGateway returned %v", err)
			}
		})
	}
}

func TestFailedPushCleansUp(t *testing.T) {
	for _, tc := range []struct {
		name   string
		body   io.Reader
		status int
	}{
		{"truncated body", io.MultiReader(strings.NewReader("partial"), iotest.ErrReader(io.ErrUnexpectedEOF)), http.StatusBadRequest},
		{"fetch failure after spool", strings.NewReader("complete"), http.StatusBadGateway},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("TMPDIR", dir)
			h := newReceiver(filepath.Join(dir, "missing.git"), "", "")
			req := httptest.NewRequest(http.MethodPost, route+"/git-receive-pack", tc.body)
			req.SetBasicAuth("x-access-token", "fixture")
			req.Header.Set("Content-Type", "application/x-git-receive-pack-request")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != tc.status {
				t.Fatalf("status %d, want %d", w.Code, tc.status)
			}
			if len(h.busy) != 0 {
				t.Error("receiver still busy")
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Errorf("leftover spool entries: %v", entries)
			}
		})
	}
}

func TestRejectsReplayedRefUpdate(t *testing.T) {
	dir := t.TempDir()
	repo := filepath.Join(dir, "upstream.git")
	git(t, dir, "init", "--bare", repo)
	local := filepath.Join(dir, "local")
	git(t, dir, "init", local)
	for _, msg := range []string{"base", "tip"} {
		git(t, local, "-c", "user.name=fixture", "-c", "user.email=fixture@example.com", "commit", "--allow-empty", "-m", msg)
	}
	const ref = "refs/heads/factory/fixture"
	git(t, local, "push", repo, "HEAD^:"+ref, "HEAD:refs/heads/source")
	staging := filepath.Join(dir, "staging.git")
	git(t, dir, "clone", "--bare", repo, staging)
	base, tip := git(t, local, "rev-parse", "HEAD^"), git(t, local, "rev-parse", "HEAD")
	// Replay a deletion after the upstream ref advanced. The receiver must
	// refresh staging before Git compares the command's expected old tip.
	line := base + " " + strings.Repeat("0", 40) + " " + ref + "\x00report-status\n"
	body := fmt.Sprintf("%04x%s0000", len(line)+4, line)
	h := newReceiver(staging, "", repo)
	for _, tc := range []struct{ name, report string }{
		{"original", "ok " + ref + "\n"}, {"stale replay", "ng " + ref + " "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, route+"/git-receive-pack", strings.NewReader(body))
			req.SetBasicAuth("x-access-token", "fixture")
			req.Header.Set("Content-Type", "application/x-git-receive-pack-request")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), tc.report) {
				t.Fatalf("status %d, response %q", w.Code, w.Body.String())
			}
		})
		if tc.name == "original" {
			git(t, repo, "update-ref", ref, tip, base)
		}
	}
	if got := git(t, staging, "rev-parse", ref); got != tip {
		t.Errorf("staging tip %s, want %s", got, tip)
	}
}

func TestClientCertificateSignature(t *testing.T) {
	key := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	now := time.Unix(1700000000, 0)
	ca := &x509.Certificate{
		SerialNumber: big.NewInt(1), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
	}
	issue := func(cert *x509.Certificate) []byte {
		t.Helper()
		der, err := x509.CreateCertificate(rand.Reader, cert, ca, key.Public(), key)
		if err != nil {
			t.Fatal(err)
		}
		return der
	}
	root := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: issue(ca)})
	private, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	bundle, trust := filepath.Join(dir, "server.pem"), filepath.Join(dir, "ca.pem")
	write(t, trust, root, 0o600)
	write(t, bundle, append(root, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private})...), 0o600)
	cfg, err := loadTLS(bundle, trust)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ClientAuth != tls.RequireAndVerifyClientCert {
		t.Fatalf("client auth mode %v", cfg.ClientAuth)
	}
	id, err := url.Parse(gatewayID)
	if err != nil {
		t.Fatal(err)
	}
	leaf := issue(&x509.Certificate{SerialNumber: big.NewInt(2), NotBefore: ca.NotBefore, NotAfter: ca.NotAfter, URIs: []*url.URL{id}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}})
	for _, tc := range []struct {
		name    string
		corrupt bool
	}{{"signed", false}, {"damaged signature", true}} {
		t.Run(tc.name, func(t *testing.T) {
			raw := bytes.Clone(leaf)
			if tc.corrupt {
				raw[len(raw)-1] ^= 1
			}
			cert, err := x509.ParseCertificate(raw)
			if err != nil {
				t.Fatal(err)
			}
			chains, err := cert.Verify(x509.VerifyOptions{Roots: cfg.ClientCAs, CurrentTime: now, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}})
			if (err != nil) != tc.corrupt {
				t.Fatalf("signature verification returned %v", err)
			}
			if err == nil {
				if err := cfg.VerifyConnection(tls.ConnectionState{VerifiedChains: chains}); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestParseAllowedIdentities(t *testing.T) {
	// Empty defaults to coexistence allowlist (atenet-egress + author-apply).
	got, err := parseAllowedIdentities("")
	if err != nil {
		t.Fatalf("empty allowlist: %v", err)
	}
	if len(got) != 2 || got[0] != gatewayID || got[1] != authorApplyID {
		t.Fatalf("default allowlist = %v, want [%s %s]", got, gatewayID, authorApplyID)
	}

	// Whitespace trimming and deduplication.
	got, err = parseAllowedIdentities(" " + authorApplyID + " , " + gatewayID + " , " + authorApplyID + " ")
	if err != nil {
		t.Fatalf("multi allowlist: %v", err)
	}
	if len(got) != 2 || got[0] != authorApplyID || got[1] != gatewayID {
		t.Fatalf("parsed allowlist = %v", got)
	}

	// Single identity (author-apply only after v1 drain).
	got, err = parseAllowedIdentities(authorApplyID)
	if err != nil {
		t.Fatalf("single allowlist: %v", err)
	}
	if len(got) != 1 || got[0] != authorApplyID {
		t.Fatalf("single allowlist = %v", got)
	}

	// Invalid entries are rejected.
	for _, bad := range []string{
		"https://cluster.local/ns/factory/sa/author-apply",
		"spiffe://cluster.local",
		"spiffe:///ns/factory/sa/author-apply",
		"not-a-spiffe-id",
		", ,",
	} {
		if _, err := parseAllowedIdentities(bad); err == nil {
			t.Errorf("parseAllowedIdentities(%q) succeeded, want error", bad)
		}
	}
}

func TestMultiIdentityAllowlistAndUnknownRejection(t *testing.T) {
	caPub, caPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1700000000, 0)
	caTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "push-guard-test-ca"},
		IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, caPub, caPriv)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	issue := func(cert *x509.Certificate) []byte {
		t.Helper()
		leafPub, _, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		der, err := x509.CreateCertificate(rand.Reader, cert, ca, leafPub, caPriv)
		if err != nil {
			t.Fatal(err)
		}
		return der
	}
	root := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	private, err := x509.MarshalPKCS8PrivateKey(caPriv)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	bundle, trust := filepath.Join(dir, "server.pem"), filepath.Join(dir, "ca.pem")
	write(t, trust, root, 0o600)
	serverPEM := append(bytes.Clone(root), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private})...)
	write(t, bundle, serverPEM, 0o600)

	var serial int64 = 10
	verifyPeer := func(t *testing.T, cfg *tls.Config, spiffeID string) error {
		t.Helper()
		serial++
		var uris []*url.URL
		if spiffeID != "" {
			u, err := url.Parse(spiffeID)
			if err != nil {
				t.Fatal(err)
			}
			uris = []*url.URL{u}
		}
		der := issue(&x509.Certificate{
			SerialNumber: big.NewInt(serial),
			Subject:      pkix.Name{CommonName: "peer"},
			NotBefore:    ca.NotBefore,
			NotAfter:     ca.NotAfter,
			URIs:         uris,
			ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		})
		cert, err := x509.ParseCertificate(der)
		if err != nil {
			t.Fatal(err)
		}
		chains, err := cert.Verify(x509.VerifyOptions{
			Roots:       cfg.ClientCAs,
			CurrentTime: now,
			KeyUsages:   []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		})
		if err != nil {
			t.Fatal(err)
		}
		return cfg.VerifyConnection(tls.ConnectionState{VerifiedChains: chains})
	}

	t.Run("coexistence admits atenet-egress and author-apply and rejects unknown", func(t *testing.T) {
		cfg, err := loadTLSWithIdentities(bundle, trust, []string{gatewayID, authorApplyID})
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			id      string
			allowed bool
		}{
			{gatewayID, true},
			{authorApplyID, true},
			{"spiffe://cluster.local/ns/factory/sa/review-apply", false},
			{"spiffe://cluster.local/ns/factory/sa/author-runner", false},
			{"spiffe://cluster.local/ns/factory-r-homelab/sa/default", false},
			{"", false},
		} {
			err := verifyPeer(t, cfg, tc.id)
			if (err == nil) != tc.allowed {
				t.Errorf("peer %q: err=%v, want allowed=%v", tc.id, err, tc.allowed)
			}
		}
	})

	t.Run("post-drain admits only author-apply and rejects atenet-egress", func(t *testing.T) {
		cfg, err := loadTLSWithIdentities(bundle, trust, []string{authorApplyID})
		if err != nil {
			t.Fatal(err)
		}
		if err := verifyPeer(t, cfg, authorApplyID); err != nil {
			t.Fatalf("author-apply rejected: %v", err)
		}
		if err := verifyPeer(t, cfg, gatewayID); err == nil {
			t.Fatal("atenet-egress accepted when allowlist contains only author-apply")
		}
	})

	t.Run("empty allowlist fails closed", func(t *testing.T) {
		if _, err := loadTLSWithIdentities(bundle, trust, nil); err == nil {
			t.Fatal("empty allowlist accepted")
		}
	})
}
