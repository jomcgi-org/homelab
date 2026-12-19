package main

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/actions/scaleset"
)

// Config holds runtime configuration for bazel-scaleset-bridge.
type Config struct {
	RegistrationURL   string
	ScaleSetName      string
	RunnerGroup       string
	Labels            []string
	MinRunners        int
	MaxRunners        int
	GitHubSecretDir   string
	ATEAPIEndpoint    string
	ATEAPIServerName  string
	ATEAPITokenFile   string
	RouterURL         string
	RouterServerName  string
	CAFile            string
	RouterCertFile    string
	Atespace          string
	TemplatePrefix    string
	ActorPrefix       string
	ClusterDomain     string
	NativeLinkService string
	NativeLinkPort    int32
	MetricsAddr       string
	ReapInterval      time.Duration
	SpawnTimeout      time.Duration
	RunnerWorkDir     string
}

// GitHubCredentials holds either GitHub App credentials or a PAT loaded from disk.
type GitHubCredentials struct {
	App   *scaleset.GitHubAppAuth
	Token string
}

// DefaultConfig returns production defaults for ate-system/bazel-scaleset-bridge.
func DefaultConfig() Config {
	return Config{
		RegistrationURL:   "https://github.com/jomcgi-org/homelab",
		ScaleSetName:      "homelab-bazel-fork",
		RunnerGroup:       scaleset.DefaultRunnerGroup,
		MinRunners:        0,
		MaxRunners:        2,
		GitHubSecretDir:   "/var/run/github-app",
		ATEAPIEndpoint:    "api.ate-system.svc:443",
		ATEAPIServerName:  "api.ate-system.svc",
		ATEAPITokenFile:   "/var/run/ate/token",
		RouterURL:         "https://atenet-router.ate-system.svc:443",
		RouterServerName:  "atenet-router.ate-system.svc",
		CAFile:            "/var/run/router-ca/trust-bundle.pem",
		RouterCertFile:    "/var/run/router/credential-bundle.pem",
		Atespace:          "bazel-rbe",
		TemplatePrefix:    "bazel-rbe-",
		ActorPrefix:       "gh-bazel-",
		ClusterDomain:     "cluster.local",
		NativeLinkService: "nativelink.nativelink.svc",
		NativeLinkPort:    50051,
		MetricsAddr:       ":9090",
		ReapInterval:      30 * time.Second,
		SpawnTimeout:      60 * time.Second,
		RunnerWorkDir:     "/tmp/runner-work",
	}
}

// Validate checks static configuration invariants.
func (c Config) Validate() error {
	u, err := url.Parse(c.RegistrationURL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.Path == "" || u.Path == "/" {
		return fmt.Errorf("invalid registration URL %q", c.RegistrationURL)
	}
	if strings.TrimSpace(c.ScaleSetName) == "" {
		return errors.New("scale set name is required")
	}
	if c.MinRunners < 0 {
		return errors.New("min-runners must be >= 0")
	}
	if c.MaxRunners < 1 {
		return errors.New("max-runners must be >= 1")
	}
	if c.MinRunners > c.MaxRunners {
		return errors.New("min-runners must be <= max-runners")
	}
	if c.Atespace == "" || c.TemplatePrefix == "" || c.ActorPrefix == "" {
		return errors.New("atespace, template-prefix, and actor-prefix are required")
	}
	if c.NativeLinkService == "" || c.NativeLinkPort <= 0 || c.NativeLinkPort > 65535 {
		return errors.New("valid nativelink service and port are required")
	}
	if c.ClusterDomain == "" {
		return errors.New("cluster-domain is required")
	}
	return nil
}

// NativeLinkHost returns the full cluster FQDN for NativeLink inside FORK_EGRESS_GATEWAY.
func (c Config) NativeLinkHost() string {
	svc := strings.TrimSuffix(c.NativeLinkService, ".")
	dom := strings.TrimPrefix(strings.TrimSuffix(c.ClusterDomain, "."), ".")
	if strings.HasSuffix(svc, "."+dom) {
		return svc
	}
	return svc + "." + dom
}

// NativeLinkEndpoint returns the grpc:// URL passed to forked Bazel runners.
func (c Config) NativeLinkEndpoint() string {
	return fmt.Sprintf("grpc://%s:%d", c.NativeLinkHost(), c.NativeLinkPort)
}

// EffectiveLabels returns scaleset.Label entries, defaulting to the scale set name.
func (c Config) EffectiveLabels() []scaleset.Label {
	raw := c.Labels
	if len(raw) == 0 {
		raw = []string{c.ScaleSetName}
	}
	out := make([]scaleset.Label, 0, len(raw))
	for _, name := range raw {
		trimmed := strings.TrimSpace(name)
		if trimmed == "" {
			continue
		}
		out = append(out, scaleset.Label{Name: trimmed})
	}
	return out
}

// LoadGitHubCredentials reads GitHub App fields (client-id or app-id,
// installation-id, private-key) or a PAT (token) from a mounted Secret directory.
func LoadGitHubCredentials(dir string) (GitHubCredentials, error) {
	if strings.TrimSpace(dir) == "" {
		return GitHubCredentials{}, errors.New("github secret dir is required")
	}
	readField := func(names ...string) (string, error) {
		for _, name := range names {
			path := filepath.Join(dir, name)
			b, err := os.ReadFile(path)
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					continue
				}
				return "", fmt.Errorf("read %s: %w", path, err)
			}
			if v := strings.TrimSpace(string(b)); v != "" {
				return v, nil
			}
		}
		return "", nil
	}

	clientID, err := readField("client-id", "client_id", "app-id", "app_id")
	if err != nil {
		return GitHubCredentials{}, err
	}
	installStr, err := readField("installation-id", "installation_id")
	if err != nil {
		return GitHubCredentials{}, err
	}
	privateKey, err := readField("private-key", "private_key")
	if err != nil {
		return GitHubCredentials{}, err
	}

	if clientID != "" || installStr != "" || privateKey != "" {
		if clientID == "" || installStr == "" || privateKey == "" {
			return GitHubCredentials{}, errors.New("incomplete GitHub App secret: require client-id (or app-id), installation-id, and private-key")
		}
		installID, err := strconv.ParseInt(installStr, 10, 64)
		if err != nil || installID <= 0 {
			return GitHubCredentials{}, fmt.Errorf("invalid installation-id %q", installStr)
		}
		auth := &scaleset.GitHubAppAuth{
			ClientID:       clientID,
			InstallationID: installID,
			PrivateKey:     privateKey,
		}
		if err := auth.Validate(); err != nil {
			return GitHubCredentials{}, fmt.Errorf("invalid GitHub App auth: %w", err)
		}
		return GitHubCredentials{App: auth}, nil
	}

	token, err := readField("token", "pat", "github-token")
	if err != nil {
		return GitHubCredentials{}, err
	}
	if token != "" {
		return GitHubCredentials{Token: token}, nil
	}

	return GitHubCredentials{}, fmt.Errorf("no GitHub App or token credentials found in %s", dir)
}

// NewScalesetClient builds a github.com/actions/scaleset Client from loaded credentials.
func NewScalesetClient(cfg Config, creds GitHubCredentials) (*scaleset.Client, error) {
	sys := scaleset.SystemInfo{
		System:    "homelab-bazel-scaleset",
		Subsystem: "substrate-gvisor-fork",
		CommitSHA: "main",
		Version:   "0.1.0",
	}
	if creds.App != nil {
		return scaleset.NewClientWithGitHubApp(scaleset.ClientWithGitHubAppConfig{
			GitHubConfigURL: cfg.RegistrationURL,
			GitHubAppAuth:   *creds.App,
			SystemInfo:      sys,
		})
	}
	if creds.Token != "" {
		return scaleset.NewClientWithPersonalAccessToken(scaleset.NewClientWithPersonalAccessTokenConfig{
			GitHubConfigURL:     cfg.RegistrationURL,
			PersonalAccessToken: creds.Token,
			SystemInfo:          sys,
		})
	}
	return nil, errors.New("empty GitHub credentials")
}
