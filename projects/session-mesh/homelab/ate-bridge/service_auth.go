package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type serviceCaller struct {
	namespace      string
	serviceAccount string
	podName        string
	podUID         string
	expiry         time.Time
}

type ServiceCallerVerifier interface {
	VerifyService(ctx context.Context, raw string) (serviceCaller, error)
}

type kubeServiceVerifierConfig struct {
	url        string
	caFile     string
	bearerFile string
	audience   string
	allowed    map[string]string
	client     *http.Client
	now        func() time.Time
}

type kubeServiceVerifier struct {
	url        string
	bearerFile string
	audience   string
	allowed    map[string]string
	client     *http.Client
	now        func() time.Time
}

func newKubeServiceVerifier(cfg kubeServiceVerifierConfig) (*kubeServiceVerifier, error) {
	u, err := url.Parse(cfg.url)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return nil, errors.New("invalid --kube-tokenreview-url")
	}
	if cfg.audience == "" {
		return nil, errors.New("--service-token-audience is required with --service-callers")
	}
	if len(cfg.allowed) == 0 {
		return nil, errors.New("--service-callers must not be empty")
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
	now := cfg.now
	if now == nil {
		now = time.Now
	}
	return &kubeServiceVerifier{
		url:        cfg.url,
		bearerFile: cfg.bearerFile,
		audience:   cfg.audience,
		allowed:    cfg.allowed,
		client:     client,
		now:        now,
	}, nil
}

func (v *kubeServiceVerifier) VerifyService(ctx context.Context, raw string) (serviceCaller, error) {
	invalid := status.Error(codes.Unauthenticated, "invalid service credential")
	if raw == "" || strings.ContainsAny(raw, " \t\r\n") {
		return serviceCaller{}, invalid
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
		return serviceCaller{}, status.Error(codes.Internal, "token review encode failed")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, v.url, bytes.NewReader(body))
	if err != nil {
		return serviceCaller{}, status.Error(codes.Internal, "token review request failed")
	}
	req.Header.Set("Content-Type", "application/json")
	if v.bearerFile != "" {
		b, err := os.ReadFile(v.bearerFile)
		if err != nil {
			return serviceCaller{}, status.Error(codes.Unavailable, "token review credential unavailable")
		}
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(b)))
	}
	resp, err := v.client.Do(req)
	if err != nil {
		return serviceCaller{}, status.Error(codes.Unavailable, "token review unavailable")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return serviceCaller{}, status.Error(codes.Unavailable, "token review rejected")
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
		return serviceCaller{}, status.Error(codes.Unavailable, "token review decode failed")
	}
	if !review.Status.Authenticated || review.Status.Error != "" || !slices.Contains(review.Status.Audiences, v.audience) {
		return serviceCaller{}, invalid
	}
	rest, ok := strings.CutPrefix(review.Status.User.Username, "system:serviceaccount:")
	if !ok {
		return serviceCaller{}, invalid
	}
	ns, sa, ok := strings.Cut(rest, ":")
	if !ok || !validID(ns) || !validID(sa) || strings.Contains(sa, ":") {
		return serviceCaller{}, invalid
	}
	if _, allowed := v.allowed[ns+"/"+sa]; !allowed {
		return serviceCaller{}, invalid
	}
	pods := review.Status.User.Extra["authentication.kubernetes.io/pod-name"]
	if len(pods) != 1 || !validID(pods[0]) {
		return serviceCaller{}, invalid
	}
	podUID := pods[0]
	if uids := review.Status.User.Extra["authentication.kubernetes.io/pod-uid"]; len(uids) == 1 && validID(uids[0]) {
		podUID = uids[0]
	}
	expiry, err := verifiedExpiry(raw)
	if err != nil || !v.now().Before(expiry) {
		return serviceCaller{}, invalid
	}
	return serviceCaller{
		namespace:      ns,
		serviceAccount: sa,
		podName:        pods[0],
		podUID:         podUID,
		expiry:         expiry,
	}, nil
}
