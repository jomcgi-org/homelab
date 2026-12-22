package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/jomcgi/homelab/projects/factory/run/ateapi"
)

const (
	targetActorHeader = "ate-target-actor"
	egressPolicyName  = "default"
)

// DefaultGitHubActionsHosts are the TLS SNI hostnames a forked GitHub Actions
// runner needs to fetch jobs, check out PR refs, upload logs/results, and
// fall back to read-only Bazel/BCR/archive mirrors on dependency bumps
// (guarded by --lockfile_mode=error SHA-256 verification; nativelink-worker
// pods keep zero internet egress).
var DefaultGitHubActionsHosts = []string{
	"github.com",
	"api.github.com",
	"*.actions.githubusercontent.com",
	"*.blob.core.windows.net",
	"objects.githubusercontent.com",
	"codeload.github.com",
	"release-assets.githubusercontent.com",
	"raw.githubusercontent.com",
	"bcr.bazel.build",
	"bcr.cloudflaremirrors.com",
	"mirror.bazel.build",
	"releases.bazel.build",
	"dl.google.com",
	"proxy.golang.org",
	"sum.golang.org",
	"pypi.org",
	"files.pythonhosted.org",
	"download.pytorch.org",
	"registry.npmjs.org",
	"get.helm.sh",
	"dl-cdn.alpinelinux.org",
	"ghcr.io",
	"pkg-containers.githubusercontent.com",
	"index.docker.io",
	"registry-1.docker.io",
	"auth.docker.io",
	"production.cloudflare.docker.com",
	"production.cloudfront.docker.com",
	"gcr.io",
	"storage.googleapis.com",
}

// SubstrateAPI is the subset of Substrate control + router operations used by Scaler.
type SubstrateAPI interface {
	ActiveSeedTemplate(ctx context.Context) (string, error)
	SpawnRunner(ctx context.Context, actorName, templateName, jitConfig string) (time.Duration, error)
	DeleteRunner(ctx context.Context, actorName string) error
	ListActiveRunners(ctx context.Context) (active map[string]bool, exited []string, err error)
}

// SubstrateClient forks single-use Bazel runner actors via ate-api-server and
// dispatches JIT configs over mTLS atenet-router.
type SubstrateClient struct {
	control            ateapi.ControlClient
	httpClient         *http.Client
	routerBaseURL      string
	atespace           string
	templatePrefix     string
	actorPrefix        string
	nativelinkHost     string
	nativelinkPort     int32
	nativelinkEndpoint string
	runnerWorkDir      string
	githubHosts        []string
	logger             *slog.Logger
}

// NewSubstrateClient builds a SubstrateClient from a gRPC conn and mTLS router config.
func NewSubstrateClient(
	conn grpc.ClientConnInterface,
	routerURL string,
	routerTLS *tls.Config,
	cfg Config,
	logger *slog.Logger,
) *SubstrateClient {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	transport := &http.Transport{
		Proxy:               nil,
		DialContext:         (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
		TLSClientConfig:     routerTLS,
		TLSHandshakeTimeout: 5 * time.Second,
		MaxIdleConns:        16,
		MaxIdleConnsPerHost: 16,
		IdleConnTimeout:     30 * time.Second,
	}
	return &SubstrateClient{
		control: ateapi.NewControlClient(conn),
		httpClient: &http.Client{
			Transport: transport,
			Timeout:   30 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		routerBaseURL:      strings.TrimRight(routerURL, "/"),
		atespace:           cfg.Atespace,
		templatePrefix:     cfg.TemplatePrefix,
		actorPrefix:        cfg.ActorPrefix,
		nativelinkHost:     cfg.NativeLinkHost(),
		nativelinkPort:     cfg.NativeLinkPort,
		nativelinkEndpoint: cfg.NativeLinkEndpoint(),
		runnerWorkDir:      cfg.RunnerWorkDir,
		githubHosts:        append([]string(nil), DefaultGitHubActionsHosts...),
		logger:             logger,
	}
}

func (s *SubstrateClient) listAllActors(ctx context.Context) ([]*ateapi.Actor, error) {
	var all []*ateapi.Actor
	var pageToken string
	for {
		resp, err := s.control.ListActors(ctx, &ateapi.ListActorsRequest{
			Atespace: s.atespace,
			Options: &ateapi.ListOptions{
				PageSize:  200,
				PageToken: pageToken,
			},
		})
		if err != nil {
			return nil, fmt.Errorf("list actors in %s: %w", s.atespace, err)
		}
		all = append(all, resp.GetActors()...)
		pageToken = resp.GetNextPageToken()
		if pageToken == "" {
			return all, nil
		}
	}
}

func (s *SubstrateClient) listAllActorTemplates(ctx context.Context) ([]*ateapi.ActorTemplate, error) {
	var all []*ateapi.ActorTemplate
	var pageToken string
	for {
		resp, err := s.control.ListActorTemplates(ctx, &ateapi.ListActorTemplatesRequest{
			Atespace: s.atespace,
			Options: &ateapi.ListOptions{
				PageSize:  200,
				PageToken: pageToken,
			},
		})
		if err != nil {
			return nil, fmt.Errorf("list actor templates in %s: %w", s.atespace, err)
		}
		all = append(all, resp.GetActorTemplates()...)
		pageToken = resp.GetNextPageToken()
		if pageToken == "" {
			return all, nil
		}
	}
}

// ActiveSeedTemplate finds the newest ready warm template matching templatePrefix.
// It prefers ActorTemplates with a ready golden snapshot (goldenTag set and no
// errorMessage) and falls back to RUNNING FORK_ROLE_SEED actors during transition.
func (s *SubstrateClient) ActiveSeedTemplate(ctx context.Context) (string, error) {
	templates, err := s.listAllActorTemplates(ctx)
	if err != nil && status.Code(errors.Unwrap(err)) != codes.Unimplemented {
		return "", err
	}
	var bestName string
	var bestTime time.Time
	for _, tpl := range templates {
		name := tpl.GetMetadata().GetName()
		if !strings.HasPrefix(name, s.templatePrefix) {
			continue
		}
		gs := tpl.GetStatus().GetGoldenSnapshotStatus()
		if gs.GetGoldenTag().GetName() == "" || gs.GetErrorMessage() != "" {
			continue
		}
		created := tpl.GetMetadata().GetCreateTime().AsTime()
		if bestName == "" || created.After(bestTime) {
			bestName = name
			bestTime = created
		}
	}
	if bestName != "" {
		return bestName, nil
	}

	actors, err := s.listAllActors(ctx)
	if err != nil {
		return "", err
	}
	for _, actor := range actors {
		if actor.GetStatus().GetFork().GetRole() != ateapi.ForkRole_FORK_ROLE_SEED {
			continue
		}
		if actor.GetStatus().GetState() != ateapi.ActorState_ACTOR_STATE_RUNNING {
			continue
		}
		tpl := actor.GetActorTemplate().GetName()
		if !strings.HasPrefix(tpl, s.templatePrefix) {
			continue
		}
		created := actor.GetMetadata().GetCreateTime().AsTime()
		if bestName == "" || created.After(bestTime) {
			bestName = tpl
			bestTime = created
		}
	}
	if bestName == "" {
		return "", fmt.Errorf("no ready golden snapshot or running warm seed with prefix %q in atespace %q", s.templatePrefix, s.atespace)
	}
	return bestName, nil
}

// BuildChildEgressPolicy returns the per-actor EgressPolicy allowing NativeLink
// h2c gRPC and TLS-passthrough GitHub Actions endpoints only.
func (s *SubstrateClient) BuildChildEgressPolicy() *ateapi.EgressPolicy {
	return &ateapi.EgressPolicy{
		Metadata: &ateapi.ResourceMetadata{
			Atespace: s.atespace,
			Name:     egressPolicyName,
		},
		Rules: []*ateapi.EgressRule{
			{
				Http: &ateapi.HttpRule{
					Hostnames: []string{s.nativelinkHost},
					Ports:     &ateapi.Ports{Numbers: []int32{s.nativelinkPort}},
				},
			},
			{
				TlsPassthrough: &ateapi.TlsPassthroughRule{
					Hostnames: append([]string(nil), s.githubHosts...),
					Ports:     &ateapi.Ports{Numbers: []int32{443}},
				},
			},
		},
	}
}

type runJITRequest struct {
	JITConfig          string `json:"jit_config"`
	RunnerName         string `json:"runner_name"`
	NativeLinkEndpoint string `json:"nativelink_endpoint"`
	WorkDir            string `json:"work_dir,omitempty"`
}

// SpawnRunner creates a single-use actor, attaches its EgressPolicy, forks it
// from the warm seed, and posts the JIT config to /run-jit over mTLS router.
func (s *SubstrateClient) SpawnRunner(ctx context.Context, actorName, templateName, jitConfig string) (time.Duration, error) {
	start := time.Now()
	actorRef := &ateapi.ObjectRef{Atespace: s.atespace, Name: actorName}

	if _, err := s.control.CreateActor(ctx, &ateapi.CreateActorRequest{
		Actor: &ateapi.Actor{
			Metadata:      &ateapi.ResourceMetadata{Atespace: s.atespace, Name: actorName},
			ActorTemplate: &ateapi.ObjectRef{Atespace: s.atespace, Name: templateName},
		},
	}); err != nil {
		return 0, fmt.Errorf("create actor %s: %w", actorName, err)
	}

	cleanup := true
	defer func() {
		if cleanup {
			delCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
			defer cancel()
			if err := s.DeleteRunner(delCtx, actorName); err != nil {
				s.logger.Warn("rollback delete actor failed", slog.String("actor", actorName), slog.String("error", err.Error()))
			}
		}
	}()

	if _, err := s.control.CreateActorEgressPolicy(ctx, &ateapi.CreateActorEgressPolicyRequest{
		Actor:        actorRef,
		EgressPolicy: s.BuildChildEgressPolicy(),
	}); err != nil {
		return 0, fmt.Errorf("create egress policy for %s: %w", actorName, err)
	}

	if _, err := s.control.ResumeActor(ctx, &ateapi.ResumeActorRequest{
		Actor: actorRef,
	}); err != nil {
		return 0, fmt.Errorf("resume actor %s: %w", actorName, err)
	}

	if err := s.postRunJIT(ctx, actorName, jitConfig); err != nil {
		return 0, fmt.Errorf("dispatch /run-jit to %s: %w", actorName, err)
	}

	cleanup = false
	return time.Since(start), nil
}

func (s *SubstrateClient) postRunJIT(ctx context.Context, actorName, jitConfig string) error {
	payload, err := json.Marshal(runJITRequest{
		JITConfig:          jitConfig,
		RunnerName:         actorName,
		NativeLinkEndpoint: s.nativelinkEndpoint,
		WorkDir:            s.runnerWorkDir,
	})
	if err != nil {
		return err
	}

	target := s.atespace + "/" + actorName
	url := s.routerBaseURL + "/run-jit"
	var lastErr error
	for attempt := range 5 {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(attempt) * 250 * time.Millisecond):
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
		if err != nil {
			return err
		}
		req.Header.Set(targetActorHeader, target)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", "bazel-scaleset-bridge")

		resp, err := s.httpClient.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()

		if resp.StatusCode == http.StatusAccepted || resp.StatusCode == http.StatusOK {
			return nil
		}
		lastErr = fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
		if resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != http.StatusTooManyRequests {
			return lastErr
		}
	}
	if lastErr == nil {
		lastErr = errors.New("unknown router error")
	}
	return lastErr
}

// DeleteRunner deletes a child actor, ignoring NotFound.
func (s *SubstrateClient) DeleteRunner(ctx context.Context, actorName string) error {
	_, err := s.control.DeleteActor(ctx, &ateapi.DeleteActorRequest{
		Actor: &ateapi.ObjectRef{Atespace: s.atespace, Name: actorName},
	})
	if err != nil && status.Code(err) != codes.NotFound {
		return fmt.Errorf("delete actor %s: %w", actorName, err)
	}
	return nil
}

// ListActiveRunners returns fork children matching actorPrefix split into active
// (RESUMING/RUNNING) and exited (CRASHED/SUSPENDED or fork.exit_time set).
func (s *SubstrateClient) ListActiveRunners(ctx context.Context) (map[string]bool, []string, error) {
	actors, err := s.listAllActors(ctx)
	if err != nil {
		return nil, nil, err
	}
	active := make(map[string]bool)
	var exited []string
	for _, actor := range actors {
		name := actor.GetMetadata().GetName()
		if !strings.HasPrefix(name, s.actorPrefix) {
			continue
		}
		st := actor.GetStatus()
		if st.GetFork().GetRole() == ateapi.ForkRole_FORK_ROLE_SEED {
			continue
		}
		state := st.GetState()
		if state == ateapi.ActorState_ACTOR_STATE_DELETING {
			continue
		}
		if st.GetFork().GetExitTime() != nil ||
			state == ateapi.ActorState_ACTOR_STATE_CRASHED ||
			state == ateapi.ActorState_ACTOR_STATE_SUSPENDED {
			exited = append(exited, name)
			continue
		}
		active[name] = true
	}
	return active, exited, nil
}
