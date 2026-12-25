// invariant: FACT-4
package config

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func write(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadFileAndEnv(t *testing.T) {
	appID := write(t, "app-id", "12345\n")
	path := write(t, "config.yaml", `
namespace: factory
codex:
  refreshCheckInterval: 5m
github:
  appIdFile: `+appID+`
  privateKeyFile: /keys/private-key
  agentPermissions: {contents: read}
bindings:
  - name: homelab
    repository: example-org/homelab
    namespace: factory-homelab
`)
	env := map[string]string{"GITHUB_INSTALLATION_ID": "678", "BROKER_LISTEN_ADDR": ":9000"}
	cfg, err := Load(path, func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Namespace != "factory" || cfg.ListenAddr != ":9000" || cfg.GitHub.AppID != "12345" || cfg.GitHub.InstallationID != "678" {
		t.Fatalf("config = %+v", cfg)
	}
	if cfg.Codex.RefreshCheckInterval.Duration != 5*time.Minute || cfg.Codex.RefreshBeforeExpiry.Duration != 24*time.Hour || cfg.Codex.Grant != "codex-primary" {
		t.Fatalf("codex = %+v", cfg.Codex)
	}
	if len(cfg.GitHub.AgentPermissions) != 1 || cfg.GitHub.AgentPermissions["contents"] != "read" {
		t.Fatalf("agent permissions = %v, want the file's map to replace the default", cfg.GitHub.AgentPermissions)
	}
	if cfg.GitHub.ConnectorPermissions["pull_requests"] != "write" {
		t.Fatalf("connector permissions = %v, want defaults", cfg.GitHub.ConnectorPermissions)
	}
	b := cfg.Bindings[0]
	if b.Owner() != "example-org" || b.Repo() != "homelab" {
		t.Fatalf("binding split = %q %q", b.Owner(), b.Repo())
	}
}

func TestLoadRejects(t *testing.T) {
	for name, content := range map[string]string{
		"unknown field":     "namespace: f\nbogus: 1\n",
		"no namespace":      "listenAddr: ':1'\n",
		"bad repository":    "namespace: f\nbindings: [{name: a, namespace: n, repository: nope}]\n",
		"dup namespace":     "namespace: f\nbindings: [{name: a, namespace: n, repository: o/a}, {name: b, namespace: n, repository: o/b}]\n",
		"slow mint":         "namespace: f\ngithub: {mintInterval: 2h}\n",
		"http issuer":       "namespace: f\nactorJwt: {issuer: 'http://idp'}\n",
		"no app id":         "namespace: f\ngithub: {privateKeyFile: /k}\n",
		"shared listen":     "namespace: f\nadminListenAddr: ':8080'\n",
		"bad effort":        "namespace: f\ncodex: {reasoningEffort: huge}\n",
		"two broker keys":   "namespace: f\ngithub: {privateKeyFile: /k, appId: '1', installationId: '2'}\ngithubReview: {privateKeyFile: /r, appId: '9', installationId: '3'}\n",
		"review writes":     "namespace: f\ngithubReview: {privateKeyFile: /r, appId: '9', installationId: '3', agentPermissions: {contents: write}}\n",
		"review approves":   "namespace: f\ngithubReview: {privateKeyFile: /r, appId: '9', installationId: '3', connectorPermissions: {pull_requests: write}}\n",
		"review pushes":     "namespace: f\ngithubReview: {privateKeyFile: /r, appId: '9', installationId: '3', connectorPermissions: {contents: write, checks: write}}\n",
		"comment reads":     "namespace: f\ngithubReview: {privateKeyFile: /r, appId: '9', installationId: '3', commentPermissions: {issues: write, pull_requests: write, contents: read}}\n",
		"comment workflows": "namespace: f\ngithubReview: {privateKeyFile: /r, appId: '9', installationId: '3', commentPermissions: {issues: write, workflows: write}}\n",
		"comment pushes":    "namespace: f\ngithubReview: {privateKeyFile: /r, appId: '9', installationId: '3', commentPermissions: {contents: write}}\n",
		"author comments":   "namespace: f\ngithub: {commentPermissions: {issues: write}}\n",
		"author contents":   "namespace: f\ngithub: {commentContentsWrite: true}\n",
		"contents no token": "namespace: f\ngithubReview: {privateKeyFile: /r, appId: '9', installationId: '3', commentPermissions: {}, commentContentsWrite: true}\n",
		"review namespace":  "namespace: f\nbindings: [{name: a, namespace: n, repository: o/a}]\ngithubReview: {privateKeyFile: /r, appId: '9', installationId: '3'}\nreviewBindings: [{name: a, namespace: n, repository: o/a}]\n",
		"review subject":    "namespace: f\ngithubReview: {privateKeyFile: /r, appId: '9', installationId: '3'}\ntokenReview: {connectorSubjects: [s], reviewerSubjects: [s]}\n",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Load(write(t, "c.yaml", content), func(string) string { return "" }); err == nil {
				t.Fatal("Load accepted invalid config")
			}
		})
	}
	review := "namespace: f\nbindings: [{name: a, namespace: n, repository: o/a}]\n" +
		"githubReview: {privateKeyFile: /r, appId: '9', installationId: '3'}\n" +
		"reviewBindings: [{name: a, namespace: nr, repository: o/a}]\ntokenReview: {reviewerSubjects: [s]}\n"
	if c, err := Load(write(t, "r.yaml", review), func(string) string { return "" }); err != nil || !c.GitHubReviewEnabled() ||
		c.GitHubReview.AgentPermissions["contents"] != "read" || c.GitHubReview.ConnectorPermissions["checks"] != "write" ||
		len(c.GitHubReview.CommentPermissions) != 2 || c.GitHubReview.CommentPermissions["issues"] != "write" ||
		c.GitHubReview.CommentPermissions["pull_requests"] != "write" {
		t.Fatalf("reviewer config = %+v, %v", c.GitHubReview, err)
	}
	// Off, the comment token asks for what it did before the option existed.
	base, err := Load(write(t, "b.yaml", review), func(string) string { return "" })
	if err != nil || base.GitHubReview.CommentContentsWrite ||
		!maps.Equal(base.GitHubReview.CommentTokenPermissions(), map[string]string{"issues": "write", "pull_requests": "write"}) {
		t.Fatalf("comment token permissions = %v, %v", base.GitHubReview.CommentTokenPermissions(), err)
	}
	// On, only the comment token gains contents write.
	wide := strings.Replace(review, "installationId: '3'}", "installationId: '3', commentContentsWrite: true}", 1)
	if c, err := Load(write(t, "w.yaml", wide), func(string) string { return "" }); err != nil ||
		!maps.Equal(c.GitHubReview.CommentTokenPermissions(), map[string]string{"issues": "write", "pull_requests": "write", "contents": "write"}) ||
		!maps.Equal(c.GitHubReview.CommentPermissions, base.GitHubReview.CommentPermissions) ||
		!maps.Equal(c.GitHubReview.AgentPermissions, base.GitHubReview.AgentPermissions) ||
		!maps.Equal(c.GitHubReview.ConnectorPermissions, base.GitHubReview.ConnectorPermissions) ||
		!maps.Equal(c.GitHub.AgentPermissions, base.GitHub.AgentPermissions) ||
		!maps.Equal(c.GitHub.ConnectorPermissions, base.GitHub.ConnectorPermissions) {
		t.Fatalf("contents write config = %+v, %v", c.GitHubReview, err)
	}
	// An explicit empty map turns the comment token off.
	off := strings.Replace(review, "installationId: '3'}", "installationId: '3', commentPermissions: {}}", 1)
	if c, err := Load(write(t, "o.yaml", off), func(string) string { return "" }); err != nil || len(c.GitHubReview.CommentPermissions) != 0 {
		t.Fatalf("comment permissions off = %v, %v", c.GitHubReview.CommentPermissions, err)
	}
	if c, err := Load(write(t, "e.yaml", "namespace: f\ncodex: {reasoningEffort: xhigh}\n"), func(string) string { return "" }); err != nil || c.Codex.ReasoningEffort != "xhigh" {
		t.Fatalf("xhigh effort = %q, %v", c.Codex.ReasoningEffort, err)
	}
	_, err = Load("", func(k string) string { return map[string]string{"POD_NAMESPACE": "factory"}[k] })
	if err != nil {
		t.Fatalf("defaults with POD_NAMESPACE: %v", err)
	}
	if _, err := Load("", func(string) string { return "" }); err == nil || !strings.Contains(err.Error(), "namespace") {
		t.Fatalf("missing namespace error = %v", err)
	}
}

func TestClaudeConfigDefaultsAndValidation(t *testing.T) {
	defaults := Defaults()
	if defaults.Claude.Enabled || len(defaults.Claude.ModelAllowlist) != 0 || len(defaults.Claude.ShedOnWarningAtespaces) != 0 || defaults.Claude.TokenFile != "" {
		t.Fatal("Claude must default to disabled without credentials or allowed actors")
	}
	base := "namespace: factory\nclaude:\n  enabled: true\n  tokenFile: /broker-only/token\n"
	valid := base + "  shedOnWarningAtespaces: [factory-r-homelab-review, factory-intsec]\n  modelAllowlist:\n    actor/factory-intsec/audit: [claude-test-model]\n"
	cfg, err := Load(write(t, "claude.yaml", valid), func(string) string { return "" })
	if err != nil || !cfg.Claude.Enabled || len(cfg.Claude.ModelAllowlist["actor/factory-intsec/audit"]) != 1 || len(cfg.Claude.ShedOnWarningAtespaces) != 2 {
		t.Fatalf("Claude config not loaded: %v", err)
	}
	wildcard := base + "  modelAllowlist:\n    actor/homelab-planner/session-*: [claude-test-model]\n    actor/homelab-planner/session-pinned: [claude-test-model]\n"
	if cfg, err := Load(write(t, "wildcard.yaml", wildcard), func(string) string { return "" }); err != nil || len(cfg.Claude.ModelAllowlist["actor/homelab-planner/session-*"]) != 1 {
		t.Fatalf("session wildcard not loaded: %v", err)
	}
	for _, key := range []string{
		"actor/factory-intsec/*",
		"actor/*/session-*",
		"actor/factory-*/session-*",
		"actor/factory-intsec/session-*-x",
		"actor/factory-intsec/audit-*",
		"actor/factory-intsec/session*",
		"actor/factory-intsec/session-**",
		"actor/factory-intsec/*session-",
	} {
		t.Run("wildcard "+key, func(t *testing.T) {
			body := base + "  modelAllowlist: {'" + key + "': [claude]}\n"
			_, err := Load(write(t, "wildcard.yaml", body), func(string) string { return "" })
			if err == nil || !strings.Contains(err.Error(), "the only wildcard is a trailing * in actor/<atespace>/session-*") {
				t.Fatalf("wildcard error = %v", err)
			}
		})
	}
	// Enabled with no allowlist is valid, but grants no access.
	if _, err := Load(write(t, "deny.yaml", base), func(string) string { return "" }); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"no token file":      "namespace: factory\nclaude: {enabled: true}\n",
		"wrong audience":     base + "actorJwt: {audience: other}\n",
		"question mark":      base + "  modelAllowlist: {'actor/factory-intsec/session-?': [claude]}\n",
		"extra segment":      base + "  modelAllowlist: {'actor/factory-intsec/session-*/x': [claude]}\n",
		"short subject":      base + "  modelAllowlist: {audit: [claude]}\n",
		"wildcard model":     base + "  modelAllowlist: {'actor/factory-intsec/audit': ['*']}\n",
		"empty model":        base + "  modelAllowlist: {'actor/factory-intsec/audit': ['']}\n",
		"empty shed":         base + "  shedOnWarningAtespaces: ['']\n",
		"wildcard shed":      base + "  shedOnWarningAtespaces: ['factory-*']\n",
		"slash shed":         base + "  shedOnWarningAtespaces: ['actor/factory-intsec']\n",
		"question mark shed": base + "  shedOnWarningAtespaces: ['factory-?']\n",
		"space shed":         base + "  shedOnWarningAtespaces: ['factory intsec']\n",
		"body limit":         base + "  maxRequestBytes: 0\n",
		"concurrency":        base + "  maxConcurrentRequests: 0\n",
		"idle":               base + "  streamIdleTimeout: 0s\n",
		"inline credential":  base + "  token: secret\n",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Load(write(t, "bad.yaml", body), func(string) string { return "" }); err == nil {
				t.Fatal("accepted invalid Claude config")
			}
		})
	}
}

func TestMountedAppIdentity(t *testing.T) {
	path := write(t, "app-id", "5757158\n")
	for _, tc := range []struct {
		field, expected string
		ok              bool
	}{
		{"github", "5757158", true},
		{"githubReview", "5758326", false},
	} {
		data := "namespace: factory\n" + tc.field + ": {expectedAppId: '" + tc.expected + "', appIdFile: " + path + ", appId: '" + tc.expected + "', installationId: '1', privateKeyFile: /key}\n"
		_, err := Load(write(t, "broker.yaml", data), func(string) string { return "" })
		if (err == nil) != tc.ok {
			t.Fatalf("%s: error = %v", tc.field, err)
		}
	}
}

func TestAdminJWTConfig(t *testing.T) {
	// Setting only adminJwt.caFile preserves the default issuer and audience.
	cfg, err := Load(write(t, "broker.yaml", "namespace: factory\nadminJwt:\n  caFile: /run/factory-auth-ca/ca.crt\n"), func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AdminJWT.Issuer != "https://factory-auth.jomcgi.dev/application/o/factory-edge/" ||
		cfg.AdminJWT.Audience != "factory-edge" ||
		cfg.AdminJWT.CAFile != "/run/factory-auth-ca/ca.crt" {
		t.Fatalf("adminJwt = %+v", cfg.AdminJWT)
	}
	// Environment overrides apply on top of the file.
	cfg, err = Load(write(t, "broker.yaml", "namespace: factory\n"), func(k string) string {
		return map[string]string{"BROKER_ADMIN_JWT_CA_FILE": "/env/ca.crt"}[k]
	})
	if err != nil || cfg.AdminJWT.CAFile != "/env/ca.crt" {
		t.Fatalf("adminJwt env = %+v, %v", cfg.AdminJWT, err)
	}
	// Invalid adminJwt issuer or empty audience is rejected.
	for name, content := range map[string]string{
		"http admin issuer": "namespace: f\nadminJwt: {issuer: 'http://auth.example'}\n",
		"empty audience":    "namespace: f\nadminJwt: {audience: ''}\n",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Load(write(t, "bad.yaml", content), func(string) string { return "" }); err == nil {
				t.Fatal("Load accepted invalid adminJwt config")
			}
		})
	}
}

func TestLoadMintInterval(t *testing.T) {
	for _, field := range []string{"github", "githubReview"} {
		for _, tc := range []struct {
			name, value string
			want        time.Duration
			wantErr     string
		}{
			{"default", "", 30 * time.Minute, ""},
			{"smallest positive", "1ns", time.Nanosecond, ""},
			{"upper limit", "50m", 50 * time.Minute, ""},
			{"over limit", "50m1ns", 0, field + ".mintInterval"},
			{"zero", "0s", 0, field + ".mintInterval"},
			{"missing unit", "'30'", 0, "missing unit"},
			{"numeric", "30", 0, "duration must be a string"},
		} {
			t.Run(field+"/"+tc.name, func(t *testing.T) {
				body := "namespace: factory\n"
				if tc.value != "" {
					body += field + ": {mintInterval: " + tc.value + "}\n"
				}
				cfg, err := Load(write(t, "broker.yaml", body), func(string) string { return "" })
				if tc.wantErr != "" {
					if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
						t.Fatalf("Load error = %v, want %q", err, tc.wantErr)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				got := cfg.GitHub.MintInterval.Duration
				if field == "githubReview" {
					got = cfg.GitHubReview.MintInterval.Duration
				}
				if got != tc.want {
					t.Errorf("mint interval = %v, want %v", got, tc.want)
				}
			})
		}
	}
}

func TestLoadUpstreamOverride(t *testing.T) {
	const origin = "https://upstream.example"
	path := write(t, "broker.yaml", "namespace: factory\ncodex: {upstreamUrl: "+origin+"}\n")
	for _, tc := range []struct{ name, env, want string }{
		{"blank preserves file", " \t ", origin},
		{"trimmed override", " https://override.example ", "https://override.example"},
		{"insecure override", "http://override.example", ""},
		{"missing host", "https:///api", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := Load(path, func(k string) string {
				if k == "BROKER_CODEX_UPSTREAM_URL" {
					return tc.env
				}
				return ""
			})
			if tc.want == "" {
				if err == nil || !strings.Contains(err.Error(), tc.env) {
					t.Fatalf("Load error = %v, want invalid URL %q", err, tc.env)
				}
				return
			}
			if err != nil || cfg.Codex.UpstreamURL != tc.want {
				t.Errorf("upstream = %q, %v; want %q", cfg.Codex.UpstreamURL, err, tc.want)
			}
		})
	}
}

func TestV2GrantsConfig(t *testing.T) {
	cfg, err := Load(write(t, "broker.yaml", "namespace: factory\n"), func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	if cfg.V2Grants.DatabaseURL != "" || cfg.V2Grants.DefaultEstimateMicros != 0 {
		t.Fatalf("v2Grants defaults = %+v, want empty", cfg.V2Grants)
	}

	cfg, err = Load(write(t, "broker.yaml", "namespace: factory\nv2Grants:\n  defaultEstimateMicros: 75000\n"), func(k string) string {
		return map[string]string{"FACTORY_V2_DB_URL": "postgres://factory_broker_accounting@127.0.0.1/factory_v2"}[k]
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.V2Grants.DatabaseURL != "postgres://factory_broker_accounting@127.0.0.1/factory_v2" || cfg.V2Grants.DefaultEstimateMicros != 75000 {
		t.Fatalf("v2Grants loaded = %+v", cfg.V2Grants)
	}

	if _, err := Load(write(t, "bad.yaml", "namespace: factory\nv2Grants:\n  defaultEstimateMicros: -1\n"), func(string) string { return "" }); err == nil {
		t.Fatal("Load accepted negative v2Grants.defaultEstimateMicros")
	}
}

func TestMeshMeterConfig(t *testing.T) {
	env := map[string]string{
		"FACTORY_V2_DB_URL": "postgres://factory_broker_accounting@127.0.0.1/factory_v2",
		"POD_NAME":          "broker-0",
	}
	load := func() (Config, error) {
		return Load(write(t, "broker.yaml", "namespace: factory\n"), func(k string) string { return env[k] })
	}
	if cfg, err := load(); err != nil || cfg.MeshMeter.Enabled() {
		t.Fatalf("the mesh meter must be off by default: %+v, %v", cfg.MeshMeter, err)
	}
	for k, v := range map[string]string{
		"MESH_METER_ENDPOINT":         "broker-meter.session-mesh.svc:50052",
		"MESH_CHARGE_TOKEN_URL":       "http://session-mesh.session-mesh.svc:4000/.mesh/meter/charge-token",
		"MESH_METER_CA_FILE":          "/ca",
		"MESH_METER_TOKEN_FILE":       "/meter",
		"MESH_CHARGE_TOKEN_AUTH_FILE": "/mint",
	} {
		env[k] = v
	}
	want := MeshMeter{
		Endpoint: env["MESH_METER_ENDPOINT"], ChargeTokenURL: env["MESH_CHARGE_TOKEN_URL"],
		CAFile: "/ca", TokenFile: "/meter", MintTokenFile: "/mint", Tenant: "homelab", Holder: "broker-0",
	}
	if cfg, err := load(); err != nil || cfg.MeshMeter != want {
		t.Fatalf("mesh meter = %+v, %v, want %+v", cfg.MeshMeter, err, want)
	}
	for key, bad := range map[string][]string{
		"MESH_METER_ENDPOINT":         {"", "broker-meter", ":50052", "https://broker-meter:50052"},
		"MESH_CHARGE_TOKEN_URL":       {"", "http://mesh:4000", "mesh:4000/path", "http://u:p@mesh/path", "http://mesh/path?x=1"},
		"MESH_METER_CA_FILE":          {""},
		"MESH_METER_TOKEN_FILE":       {""},
		"MESH_CHARGE_TOKEN_AUTH_FILE": {""},
		"POD_NAME":                    {""},
		"FACTORY_V2_DB_URL":           {""},
	} {
		good := env[key]
		for _, value := range bad {
			env[key] = value
			if _, err := load(); err == nil {
				t.Errorf("accepted %s=%q", key, value)
			}
		}
		env[key] = good
	}
}
