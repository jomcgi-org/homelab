package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	meshv1 "github.com/jomcgi-org/ate-mesh/proto/mesh/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

type credential struct {
	Role   string `json:"role"`
	Holder string `json:"holder_id"`
	Token  string `json:"token"`
}

type principal struct{ role, holder string }

var brokerCaller = regexp.MustCompile("^([a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?)/([a-z0-9]([-a-z0-9.]{0,251}[a-z0-9])?)$")

type podTokenVerifier interface {
	verifyPodToken(ctx context.Context, raw string) (principal, error)
}

type callers struct {
	local  bool
	tokens map[[32]byte]principal
	pod    podTokenVerifier
}

type tokenReviewConfig struct {
	url            string
	caFile         string
	bearerFile     string
	audience       string
	namespace      string
	serviceAccount string
	// brokerCallers adds "namespace/serviceaccount" pairs, comma separated.
	brokerCallers string
	// budgetCallers lists the pairs that may move budget. None is a broker.
	budgetCallers string
	// infraCallers lists the pairs that may only emit InfraUsage events.
	infraCallers string
	client       *http.Client
}

type kubeTokenReviewVerifier struct {
	url        string
	bearerFile string
	audience   string
	users      []string
	budget     []string
	infra      []string
	client     *http.Client
}

// brokerUsers lists the ServiceAccounts that may hold leases. A malformed
// entry stops the process, so a typo never drops or widens a caller.
func (cfg tokenReviewConfig) brokerUsers() ([]string, error) {
	if (cfg.namespace == "") != (cfg.serviceAccount == "") {
		return nil, errors.New("--broker-namespace and --broker-service-account must be set together")
	}
	var pairs []string
	if cfg.namespace != "" {
		pairs = append(pairs, cfg.namespace+"/"+cfg.serviceAccount)
	}
	if cfg.brokerCallers != "" {
		pairs = append(pairs, strings.Split(cfg.brokerCallers, ",")...)
	}
	if len(pairs) == 0 {
		return nil, errors.New("--broker-callers or --broker-namespace and --broker-service-account are required")
	}
	return serviceAccounts(pairs)
}

func serviceAccounts(pairs []string) ([]string, error) {
	var users []string
	for _, pair := range pairs {
		m := brokerCaller.FindStringSubmatch(pair)
		if m == nil {
			return nil, errors.New("invalid meter caller, want namespace/serviceaccount")
		}
		users = append(users, "system:serviceaccount:"+m[1]+":"+m[3])
	}
	return users, nil
}

// exclusiveUsers lists the ServiceAccounts of one role. Each ServiceAccount has
// one role: a broker that moves budget could fund its own calls, and an infra
// caller must not reach the ledger of either.
func exclusiveUsers(role, callers string, others map[string][]string) ([]string, error) {
	if callers == "" {
		return nil, nil
	}
	users, err := serviceAccounts(strings.Split(callers, ","))
	if err != nil {
		return nil, err
	}
	for other, taken := range others {
		for _, user := range users {
			if slices.Contains(taken, user) {
				return nil, fmt.Errorf("caller %s cannot have both the %s and the %s role", user, other, role)
			}
		}
	}
	return users, nil
}

func newKubeTokenReviewVerifier(cfg tokenReviewConfig) (*kubeTokenReviewVerifier, error) {
	u, err := url.Parse(cfg.url)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return nil, errors.New("invalid --kube-tokenreview-url")
	}
	if cfg.audience == "" {
		return nil, errors.New("--token-audience is required")
	}
	users, err := cfg.brokerUsers()
	if err != nil {
		return nil, err
	}
	budget, err := exclusiveUsers("budget", cfg.budgetCallers, map[string][]string{"broker": users})
	if err != nil {
		return nil, err
	}
	infra, err := exclusiveUsers("infra", cfg.infraCallers, map[string][]string{"broker": users, "budget": budget})
	if err != nil {
		return nil, err
	}
	client := cfg.client
	if client == nil {
		if cfg.caFile == "" || cfg.bearerFile == "" {
			return nil, errors.New("--kube-ca and --kube-bearer-file are required with --kube-tokenreview-url")
		}
		pem, err := os.ReadFile(cfg.caFile)
		if err != nil {
			return nil, errors.New("cannot read --kube-ca")
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, errors.New("invalid --kube-ca PEM")
		}
		client = &http.Client{
			Timeout: 5 * time.Second,
			Transport: &http.Transport{
				TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
			},
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return errors.New("redirects disabled")
			},
		}
	}
	return &kubeTokenReviewVerifier{
		url:        cfg.url,
		bearerFile: cfg.bearerFile,
		audience:   cfg.audience,
		users:      users,
		budget:     budget,
		infra:      infra,
		client:     client,
	}, nil
}

func (v *kubeTokenReviewVerifier) verifyPodToken(ctx context.Context, raw string) (principal, error) {
	if raw == "" || strings.ContainsAny(raw, " \t\r\n") {
		return principal{}, status.Error(codes.Unauthenticated, "meter service credential required")
	}
	body, err := json.Marshal(map[string]any{
		"apiVersion": "authentication.k8s.io/v1",
		"kind":       "TokenReview",
		"spec": map[string]any{
			"token":     raw,
			"audiences": []string{v.audience},
		},
	})
	if err != nil {
		return principal{}, status.Error(codes.Internal, "token review encode failed")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, v.url, bytes.NewReader(body))
	if err != nil {
		return principal{}, status.Error(codes.Internal, "token review request failed")
	}
	req.Header.Set("Content-Type", "application/json")
	if v.bearerFile != "" {
		b, err := os.ReadFile(v.bearerFile)
		if err != nil {
			return principal{}, status.Error(codes.Unavailable, "token review credential unavailable")
		}
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(b)))
	}
	resp, err := v.client.Do(req)
	if err != nil {
		return principal{}, status.Error(codes.Unavailable, "token review unavailable")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return principal{}, status.Error(codes.Unavailable, "token review rejected")
	}
	var review struct {
		Status struct {
			Authenticated bool     `json:"authenticated"`
			Error         string   `json:"error"`
			Audiences     []string `json:"audiences"`
			User          struct {
				Username string              `json:"username"`
				Extra    map[string][]string `json:"extra"`
			} `json:"user"`
		} `json:"status"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&review); err != nil {
		return principal{}, status.Error(codes.Unavailable, "token review decode failed")
	}
	// Require the configured audience explicitly and reject status errors.
	role := ""
	switch user := review.Status.User.Username; {
	case slices.Contains(v.users, user):
		role = "broker"
	case slices.Contains(v.budget, user):
		role = "budget"
	case slices.Contains(v.infra, user):
		role = "infra"
	}
	if !review.Status.Authenticated || review.Status.Error != "" || role == "" ||
		!slices.Contains(review.Status.Audiences, v.audience) {
		return principal{}, status.Error(codes.Unauthenticated, "meter service credential required")
	}
	pods := review.Status.User.Extra["authentication.kubernetes.io/pod-name"]
	if len(pods) != 1 || !opaque(pods[0]) {
		return principal{}, status.Error(codes.Unauthenticated, "pod-bound meter credential required")
	}
	return principal{role: role, holder: pods[0]}, nil
}

func (a *callers) configure(creds []credential) error {
	a.tokens = make(map[[32]byte]principal)
	for _, c := range creds {
		key := sha256.Sum256([]byte(c.Token))
		if _, exists := a.tokens[key]; exists || c.Token == "" || strings.ContainsAny(c.Token, " \t\r\n") {
			return errors.New("invalid service credential")
		}
		switch c.Role {
		case "broker":
			if !opaque(c.Holder) {
				return errors.New("broker credential requires a holder ID")
			}
		case "recovery", "infra", "turn", "budget":
			if c.Holder != "" {
				return errors.New("only brokers have holder IDs")
			}
		default:
			return errors.New("unknown meter service role")
		}
		a.tokens[key] = principal{c.Role, c.Holder}
	}
	if len(a.tokens) == 0 && a.pod == nil && !a.local {
		return errors.New("meter service credentials required")
	}
	return nil
}

var denied = status.Error(codes.PermissionDenied, "meter caller cannot perform this operation")

func (a callers) authenticate(ctx context.Context) (principal, error) {
	if a.local {
		return principal{role: "local"}, nil
	}
	values := metadata.ValueFromIncomingContext(ctx, "authorization")
	if len(values) == 1 {
		if raw, ok := strings.CutPrefix(values[0], "Bearer "); ok {
			if p, found := a.tokens[sha256.Sum256([]byte(raw))]; found {
				return p, nil
			}
			if a.pod != nil {
				return a.pod.verifyPodToken(ctx, raw)
			}
		}
	}
	return principal{}, status.Error(codes.Unauthenticated, "meter service credential required")
}

func (p principal) owns(holder string) bool {
	return p.role == "local" || (p.role == "broker" && p.holder == holder)
}

// spends reports whether the role has any part in a reservation. Other roles get
// the same answer for each request, so they cannot probe for reservations.
func (p principal) spends() bool {
	return p.role == "local" || p.role == "broker" || p.role == "recovery"
}

func (p principal) emits(e *meshv1.UsageEvent, settling bool) bool {
	// Only Settle verifies a durable attempt, holder and signed attribution.
	if e.GetTokens() != nil && !settling {
		return false
	}
	switch p.role {
	case "local":
		return true
	case "broker", "recovery":
		return e.GetTokens() != nil
	case "turn":
		return e.GetTurn() != nil
	case "infra":
		return e.GetInfra() != nil
	}
	return false
}
