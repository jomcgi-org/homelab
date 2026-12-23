package author

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const zeroGitSHA = "0000000000000000000000000000000000000000"

// PushGuardConfig configures the TLS 1.3 mTLS + HTTP Basic guarded push client.
type PushGuardConfig struct {
	// URL must point to factory-push-guard using the short .svc DNS name
	// (e.g. DefaultPushGuardURL per HOME-804), never github.com and never the
	// full cluster-domain suffix.
	URL string

	// ClientCertFile and ClientKeyFile point to the podidentity.podcert.ate.dev
	// projected client certificate and private key (or one combined PEM bundle).
	ClientCertFile string
	ClientKeyFile  string

	// CAFile points to the servicedns.podcert.ate.dev trust bundle verifying
	// factory-push-guard's server certificate.
	CAFile string

	// Tokens mints short-lived Author App installation tokens sent as HTTP Basic
	// x-access-token:<token>.
	Tokens TokenSource

	// Timeout bounds one push-guard HTTP call (defaults to 120s).
	Timeout time.Duration

	// HTTPClient optionally overrides the built mTLS client (for tests).
	HTTPClient *http.Client
}

// GuardedPushRequest describes one verified ref update sent through push-guard.
type GuardedPushRequest struct {
	Repository     string
	BareRepoDir    string
	TargetRef      string
	HeadSHA        string
	ExpectedOldSHA string
}

// GuardedDeleteRefRequest deletes a temporary ref (such as a canary ref) with
// force-with-lease semantics through push-guard.
type GuardedDeleteRefRequest struct {
	Repository     string
	TargetRef      string
	ExpectedOldSHA string
}

// PushGuardClient dials factory-push-guard over TLS 1.3 mTLS + HTTP Basic auth
// and speaks Git Smart HTTP receive-pack without shelling out to curl or
// exposing tokens in command arguments.
type PushGuardClient struct {
	cfg PushGuardConfig
}

// NewPushGuardClient validates cfg and returns a PushGuardClient.
func NewPushGuardClient(cfg PushGuardConfig) (*PushGuardClient, error) {
	if strings.TrimSpace(cfg.URL) == "" {
		cfg.URL = DefaultPushGuardURL
	}
	if err := ValidatePushGuardURL(cfg.URL); err != nil {
		return nil, err
	}
	if cfg.HTTPClient == nil {
		if strings.TrimSpace(cfg.ClientCertFile) == "" || strings.TrimSpace(cfg.CAFile) == "" {
			return nil, errors.New("push-guard client requires client mTLS certificate and server CA files")
		}
		if strings.TrimSpace(cfg.ClientKeyFile) == "" {
			cfg.ClientKeyFile = cfg.ClientCertFile
		}
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 120 * time.Second
	}
	return &PushGuardClient{cfg: cfg}, nil
}

// ValidatePushGuardURL enforces HOME-804 and FACT-15 transport rules:
//   - HTTPS only
//   - Never github.com directly
//   - Never the long cluster-domain suffix (must use the short .svc SAN)
func ValidatePushGuardURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return fmt.Errorf("invalid push-guard URL: %w", err)
	}
	if u.Scheme != "https" {
		return fmt.Errorf("push-guard URL must use https, got %q", u.Scheme)
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return errors.New("push-guard URL missing host")
	}
	if host == "github.com" || strings.HasSuffix(host, ".github.com") {
		return errors.New("direct push to github.com is forbidden; must push through factory-push-guard")
	}
	if strings.HasSuffix(host, ".cluster.local") {
		return fmt.Errorf("push-guard URL %q must use the short .svc DNS name (HOME-804)", host)
	}
	return nil
}

func (c *PushGuardClient) buildHTTPClient() (*http.Client, error) {
	if c.cfg.HTTPClient != nil {
		return c.cfg.HTTPClient, nil
	}
	// Reload projected certs on each push so kubelet podcert rotations apply immediately.
	cert, err := tls.LoadX509KeyPair(c.cfg.ClientCertFile, c.cfg.ClientKeyFile)
	if err != nil {
		return nil, fmt.Errorf("load push-guard client mTLS cert: %w", err)
	}
	caRaw, err := os.ReadFile(c.cfg.CAFile)
	if err != nil {
		return nil, fmt.Errorf("read push-guard CA bundle: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(caRaw) {
		return nil, errors.New("push-guard CA bundle contains no valid certificates")
	}
	transport := &http.Transport{
		TLSClientConfig: &tls.Config{
			MinVersion:   tls.VersionTLS13,
			Certificates: []tls.Certificate{cert},
			RootCAs:      roots,
		},
		ForceAttemptHTTP2: false,
	}
	return &http.Client{
		Transport: transport,
		Timeout:   c.cfg.Timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}, nil
}

// DiscoverRefs fetches GET /info/refs?service=git-receive-pack from push-guard
// and returns the advertised refs map (ref -> 40-char SHA).
func (c *PushGuardClient) DiscoverRefs(ctx context.Context, repository string) (map[string]string, error) {
	token, err := c.token(ctx, repository)
	if err != nil {
		return nil, err
	}
	hc, err := c.buildHTTPClient()
	if err != nil {
		return nil, err
	}
	endpoint := strings.TrimRight(c.cfg.URL, "/") + "/info/refs?service=git-receive-pack"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.SetBasicAuth("x-access-token", token)
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("push-guard discover refs: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("push-guard discover refs HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return parseAdvertisedRefs(body)
}

// PushBareRepo packs all objects reachable from req.HeadSHA (excluding already
// advertised refs) and POSTs a Git Smart HTTP receive-pack request over TLS 1.3
// mTLS + HTTP Basic auth to factory-push-guard.
func (c *PushGuardClient) PushBareRepo(ctx context.Context, req GuardedPushRequest) error {
	if !isAllowedBundleTargetRef(req.TargetRef) {
		return fmt.Errorf("push-guard: disallowed target ref %q", req.TargetRef)
	}
	headSHA := strings.ToLower(strings.TrimSpace(req.HeadSHA))
	if !isFullGitSHA(headSHA) {
		return fmt.Errorf("push-guard: invalid head_sha %q", req.HeadSHA)
	}
	if strings.TrimSpace(req.BareRepoDir) == "" {
		return errors.New("push-guard: bare_repo_dir is required")
	}

	lease := strings.ToLower(strings.TrimSpace(req.ExpectedOldSHA))
	if lease != "" && !isFullGitSHA(lease) {
		return fmt.Errorf("push-guard: invalid expected_old_sha %q", req.ExpectedOldSHA)
	}
	// readTip reads the branch. An earlier attempt whose answer was lost can
	// have moved it to headSHA already.
	readTip := func() (advertised map[string]string, tip string, err error) {
		if advertised, err = c.DiscoverRefs(ctx, req.Repository); err != nil {
			return nil, "", err
		}
		tip = cmp.Or(advertised[req.TargetRef], zeroGitSHA)
		if lease != "" && tip != lease && tip != headSHA {
			return nil, "", fmt.Errorf("push-guard: %w: %s is at %s, not %s", ErrBranchMoved, req.TargetRef, tip, lease)
		}
		return advertised, tip, nil
	}
	advertised, oldSHA, err := readTip()
	if err != nil || oldSHA == headSHA {
		return err
	}

	// Build minimal packfile containing objects reachable from headSHA not already
	// advertised by the receiver.
	packData, err := buildPackfile(ctx, req.BareRepoDir, headSHA, advertised)
	if err != nil {
		return fmt.Errorf("push-guard: build packfile: %w", err)
	}

	var payload bytes.Buffer
	cmdLine := fmt.Sprintf("%s %s %s\x00report-status\n", oldSHA, headSHA, req.TargetRef)
	fmt.Fprintf(&payload, "%04x%s0000", len(cmdLine)+4, cmdLine)
	payload.Write(packData)

	err = c.postReceivePack(ctx, req.Repository, req.TargetRef, payload.Bytes())
	if errors.Is(err, ErrPushRefused) {
		// The answer has no reason. The branch can have moved, and GitHub can be
		// down. This read shows both, and else the guard refused the content.
		if _, tip, readErr := readTip(); readErr != nil || tip == headSHA {
			return readErr
		}
	}
	return err
}

// DeleteRef sends a force-with-lease ref deletion (ExpectedOldSHA -> zeroGitSHA)
// through factory-push-guard.
func (c *PushGuardClient) DeleteRef(ctx context.Context, req GuardedDeleteRefRequest) error {
	if !isAllowedBundleTargetRef(req.TargetRef) {
		return fmt.Errorf("push-guard: disallowed delete ref %q", req.TargetRef)
	}
	oldSHA := strings.ToLower(strings.TrimSpace(req.ExpectedOldSHA))
	if !isFullGitSHA(oldSHA) {
		return fmt.Errorf("push-guard: invalid expected_old_sha %q", req.ExpectedOldSHA)
	}

	var payload bytes.Buffer
	cmdLine := fmt.Sprintf("%s %s %s\x00report-status\n", oldSHA, zeroGitSHA, req.TargetRef)
	fmt.Fprintf(&payload, "%04x%s0000", len(cmdLine)+4, cmdLine)

	return c.postReceivePack(ctx, req.Repository, req.TargetRef, payload.Bytes())
}

func (c *PushGuardClient) postReceivePack(ctx context.Context, repository, targetRef string, body []byte) error {
	token, err := c.token(ctx, repository)
	if err != nil {
		return err
	}
	hc, err := c.buildHTTPClient()
	if err != nil {
		return err
	}
	endpoint := strings.TrimRight(c.cfg.URL, "/") + "/git-receive-pack"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.SetBasicAuth("x-access-token", token)
	req.Header.Set("Content-Type", "application/x-git-receive-pack-request")

	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("push-guard git-receive-pack: %w", err)
	}
	defer resp.Body.Close()

	reply, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("push-guard git-receive-pack HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(reply)))
	}
	return parseReceivePackStatus(reply, targetRef)
}

func (c *PushGuardClient) token(ctx context.Context, repository string) (string, error) {
	if c.cfg.Tokens == nil {
		return "", errors.New("push-guard: token source is required")
	}
	tok, err := c.cfg.Tokens.Token(ctx, repository)
	if err != nil {
		return "", fmt.Errorf("push-guard: mint installation token: %w", err)
	}
	if strings.TrimSpace(tok) == "" {
		return "", errors.New("push-guard: empty installation token")
	}
	return tok, nil
}

func buildPackfile(ctx context.Context, bareDir, headSHA string, advertised map[string]string) ([]byte, error) {
	var revInput strings.Builder
	revInput.WriteString(headSHA)
	revInput.WriteByte('\n')
	for _, sha := range advertised {
		if !isFullGitSHA(sha) || sha == zeroGitSHA {
			continue
		}
		if _, err := runGit(ctx, bareDir, "cat-file", "-e", sha+"^{commit}"); err == nil {
			revInput.WriteByte('^')
			revInput.WriteString(sha)
			revInput.WriteByte('\n')
		}
	}

	revCmd := exec.CommandContext(ctx, "git", "--no-replace-objects", "-c", "core.hooksPath=/dev/null", "rev-list", "--objects", "--stdin")
	revCmd.Dir = bareDir
	revCmd.Stdin = strings.NewReader(revInput.String())
	revCmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=/nonexistent", "LANG=C", "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0"}
	var revOut, revErr bytes.Buffer
	revCmd.Stdout = &revOut
	revCmd.Stderr = &revErr
	if err := revCmd.Run(); err != nil {
		return nil, fmt.Errorf("git rev-list: %w: %s", err, strings.TrimSpace(revErr.String()))
	}

	packCmd := exec.CommandContext(ctx, "git", "--no-replace-objects", "-c", "core.hooksPath=/dev/null", "pack-objects", "--stdout", "-q")
	packCmd.Dir = bareDir
	packCmd.Stdin = bytes.NewReader(revOut.Bytes())
	packCmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=/nonexistent", "LANG=C", "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0"}
	var packOut, packErr bytes.Buffer
	packCmd.Stdout = &packOut
	packCmd.Stderr = &packErr
	if err := packCmd.Run(); err != nil {
		return nil, fmt.Errorf("git pack-objects: %w: %s", err, strings.TrimSpace(packErr.String()))
	}
	return packOut.Bytes(), nil
}

func parsePktLines(data []byte) ([][]byte, error) {
	var lines [][]byte
	pos := 0
	for pos < len(data) {
		if pos+4 > len(data) {
			return nil, errors.New("truncated pkt-line length")
		}
		n, err := strconv.ParseInt(string(data[pos:pos+4]), 16, 32)
		if err != nil {
			return nil, fmt.Errorf("invalid pkt-line length %q: %w", string(data[pos:pos+4]), err)
		}
		pos += 4
		if n == 0 {
			continue
		}
		if int(n) < 4 || pos+int(n)-4 > len(data) {
			return nil, errors.New("truncated pkt-line payload")
		}
		lines = append(lines, data[pos:pos+int(n)-4])
		pos += int(n) - 4
	}
	return lines, nil
}

func parseAdvertisedRefs(data []byte) (map[string]string, error) {
	lines, err := parsePktLines(data)
	if err != nil {
		return nil, err
	}
	refs := make(map[string]string)
	for _, raw := range lines {
		line := strings.TrimRight(string(raw), "\r\n")
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if nul := strings.IndexByte(line, 0); nul >= 0 {
			line = line[:nul]
		}
		parts := strings.SplitN(strings.TrimSpace(line), " ", 2)
		if len(parts) != 2 {
			continue
		}
		sha := strings.ToLower(strings.TrimSpace(parts[0]))
		ref := strings.TrimSpace(parts[1])
		if isFullGitSHA(sha) && ref != "capabilities^{}" {
			refs[ref] = sha
		}
	}
	return refs, nil
}

func parseReceivePackStatus(data []byte, targetRef string) error {
	lines, err := parsePktLines(data)
	if err != nil {
		return fmt.Errorf("parse push-guard reply: %w", err)
	}
	sawOK := false
	var messages []string
	for _, raw := range lines {
		if len(raw) == 0 {
			continue
		}
		// Handle sideband multiplexing if enabled (channel 1 = data, 2 = progress, 3 = error).
		payload := raw
		if raw[0] == 1 || raw[0] == 2 || raw[0] == 3 {
			ch := raw[0]
			payload = raw[1:]
			if ch == 2 || ch == 3 {
				if msg := strings.TrimSpace(string(payload)); msg != "" {
					messages = append(messages, msg)
				}
				continue
			}
		}
		line := strings.TrimSpace(string(payload))
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "unpack ") && line != "unpack ok" {
			return fmt.Errorf("push-guard rejected pack: %s", line)
		}
		if line == "ok "+targetRef {
			sawOK = true
		}
		if strings.HasPrefix(line, "ng "+targetRef+" ") {
			return fmt.Errorf("%w: %s", ErrPushRefused, strings.TrimPrefix(line, "ng "))
		}
	}
	if !sawOK {
		if len(messages) > 0 {
			return fmt.Errorf("push-guard did not confirm ref %s: %s", targetRef, strings.Join(messages, "; "))
		}
		return fmt.Errorf("push-guard did not confirm ref %s", targetRef)
	}
	return nil
}

// RunGuardedPushCanaryProbe executes the synthetic author-apply guarded-push
// canary probe (replacing staged kagent coder sessions for
// FactoryGuardedPushProbeFailed / guard_probe_cleanup).
//
// Phases:
//   - "publish": creates a deterministic commit on refs/heads/factory/canary-<probe_id>,
//     pushes with force-with-lease (zero -> tip), and confirms visibility via GetRefSHA.
//   - "cleanup": deletes refs/heads/factory/canary-<probe_id> if present (idempotent)
//     and confirms deletion via GetRefSHA.
//   - "full": runs publish and always executes cleanup before returning.
func RunGuardedPushCanaryProbe(
	ctx context.Context,
	pusher GuardedPusher,
	gh AuthorGitHubClient,
	baseRepoDir string,
	in CanaryProbeInput,
) (CanaryProbeResult, error) {
	probeID := strings.TrimSpace(in.ProbeID)
	if probeID == "" || strings.ContainsAny(probeID, "/\\ \t\r\n") {
		return CanaryProbeResult{}, errors.New("canary probe: valid probe_id is required")
	}
	parentSHA := strings.ToLower(strings.TrimSpace(in.ParentSHA))
	if !isFullGitSHA(parentSHA) {
		return CanaryProbeResult{}, fmt.Errorf("canary probe: valid 40-char parent_sha required, got %q", in.ParentSHA)
	}
	phase := strings.TrimSpace(in.Phase)
	if phase == "" {
		phase = "full"
	}
	if phase != "full" && phase != "publish" && phase != "cleanup" {
		return CanaryProbeResult{}, fmt.Errorf("canary probe: invalid phase %q", phase)
	}
	owner, repo, err := splitRepository(in.Repository)
	if err != nil {
		return CanaryProbeResult{}, err
	}
	if pusher == nil || gh == nil {
		return CanaryProbeResult{}, errors.New("canary probe: pusher and github client are required")
	}

	ref := "refs/heads/factory/canary-" + probeID
	res := CanaryProbeResult{
		ProbeID: probeID,
		Ref:     ref,
		Phase:   phase,
	}

	// Build deterministic synthetic commit on top of parentSHA in a fresh bare repo.
	workDir, err := os.MkdirTemp("", "factory-canary-probe-*")
	if err != nil {
		return res, fmt.Errorf("canary probe: temp dir: %w", err)
	}
	defer os.RemoveAll(workDir)

	bareDir := filepath.Join(workDir, "probe.git")
	if _, err := runGit(ctx, workDir, "init", "--bare", "-q", bareDir); err != nil {
		return res, fmt.Errorf("canary probe: init bare repo: %w", err)
	}
	if _, err := runGit(ctx, bareDir, "fetch", "--no-tags", baseRepoDir, "refs/heads/*:refs/factory-base/*"); err != nil {
		return res, fmt.Errorf("canary probe: seed base repo: %w", err)
	}
	treeSHA, err := runGit(ctx, bareDir, "rev-parse", "--verify", parentSHA+"^{tree}")
	if err != nil {
		return res, fmt.Errorf("canary probe: resolve parent tree: %w", err)
	}
	commitSHA, err := createDeterministicCanaryCommit(ctx, bareDir, strings.TrimSpace(treeSHA), parentSHA, probeID)
	if err != nil {
		return res, err
	}
	res.CommitSHA = commitSHA

	cleanup := func() error {
		observed, err := gh.GetRefSHA(ctx, owner, repo, ref)
		if err != nil {
			return fmt.Errorf("canary probe cleanup read %s: %w", ref, err)
		}
		if strings.TrimSpace(observed) == "" {
			res.CleanedUp = true
			return nil
		}
		if !strings.EqualFold(strings.TrimSpace(observed), commitSHA) {
			return fmt.Errorf("canary probe cleanup: ref %s moved unexpectedly to %s (expected %s)", ref, observed, commitSHA)
		}
		if err := pusher.DeleteRef(ctx, GuardedDeleteRefRequest{
			Repository:     in.Repository,
			TargetRef:      ref,
			ExpectedOldSHA: commitSHA,
		}); err != nil {
			return fmt.Errorf("canary probe cleanup delete %s: %w", ref, err)
		}
		remaining, err := gh.GetRefSHA(ctx, owner, repo, ref)
		if err != nil {
			return fmt.Errorf("canary probe cleanup verify %s: %w", ref, err)
		}
		if strings.TrimSpace(remaining) != "" {
			return fmt.Errorf("canary probe cleanup: temporary ref %s still exists (%s)", ref, remaining)
		}
		res.CleanedUp = true
		return nil
	}

	if phase == "cleanup" {
		if err := cleanup(); err != nil {
			return res, err
		}
		return res, nil
	}

	if err := pusher.PushBareRepo(ctx, GuardedPushRequest{
		Repository:     in.Repository,
		BareRepoDir:    bareDir,
		TargetRef:      ref,
		HeadSHA:        commitSHA,
		ExpectedOldSHA: zeroGitSHA,
	}); err != nil {
		return res, fmt.Errorf("canary probe publish: %w", err)
	}

	observed, err := gh.GetRefSHA(ctx, owner, repo, ref)
	if err != nil {
		if phase == "full" {
			_ = cleanup()
		}
		return res, fmt.Errorf("canary probe verify read %s: %w", ref, err)
	}
	if !strings.EqualFold(strings.TrimSpace(observed), commitSHA) {
		if phase == "full" {
			_ = cleanup()
		}
		return res, fmt.Errorf("canary probe verify mismatch: ref %s is %q, want %s", ref, observed, commitSHA)
	}
	res.Published = true

	if phase == "publish" {
		return res, nil
	}
	if err := cleanup(); err != nil {
		return res, err
	}
	return res, nil
}

func createDeterministicCanaryCommit(ctx context.Context, bareDir, treeSHA, parentSHA, probeID string) (string, error) {
	msg := "test(factory): verify guarded push " + probeID
	cmd := exec.CommandContext(ctx, "git", "--no-replace-objects", "-c", "core.hooksPath=/dev/null",
		"commit-tree", treeSHA, "-p", parentSHA, "-m", msg)
	cmd.Dir = bareDir
	cmd.Env = []string{
		"PATH=/usr/bin:/bin",
		"HOME=/nonexistent",
		"LANG=C",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_DATE=1700000000 +0000",
		"GIT_COMMITTER_DATE=1700000000 +0000",
		"GIT_AUTHOR_NAME=canary",
		"GIT_COMMITTER_NAME=canary",
		"GIT_AUTHOR_EMAIL=canary@localhost",
		"GIT_COMMITTER_EMAIL=canary@localhost",
	}
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("canary probe commit-tree: %w: %s", err, strings.TrimSpace(errBuf.String()))
	}
	sha := strings.ToLower(strings.TrimSpace(out.String()))
	if !isFullGitSHA(sha) {
		return "", fmt.Errorf("canary probe commit-tree produced invalid sha %q", sha)
	}
	return sha, nil
}

func splitRepository(repository string) (string, string, error) {
	parts := strings.Split(strings.TrimSpace(repository), "/")
	if len(parts) != 2 || strings.TrimSpace(parts[0]) == "" || strings.TrimSpace(parts[1]) == "" {
		return "", "", fmt.Errorf("invalid repository %q: expected owner/repo", repository)
	}
	return parts[0], parts[1], nil
}
