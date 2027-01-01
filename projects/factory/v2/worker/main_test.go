package main

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/experiment"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/intsec"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/roles"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/schedules"
)

type recordingWorker struct {
	worker.Worker
	workflows  []any
	activities []any
}

func (r *recordingWorker) RegisterWorkflow(w any) {
	r.workflows = append(r.workflows, w)
}

func (r *recordingWorker) RegisterWorkflowWithOptions(w any, _ workflow.RegisterOptions) {
	r.workflows = append(r.workflows, w)
}

func (r *recordingWorker) RegisterActivity(a any) {
	r.activities = append(r.activities, a)
}

func (r *recordingWorker) RegisterActivityWithOptions(a any, _ activity.RegisterOptions) {
	r.activities = append(r.activities, a)
}

type fakeScheduleHandle struct {
	id      string
	created map[string]client.ScheduleOptions
}

func (h *fakeScheduleHandle) Describe(context.Context) (*client.ScheduleDescription, error) {
	if _, ok := h.created[h.id]; !ok {
		return nil, serviceerror.NewNotFound("not found")
	}
	return &client.ScheduleDescription{}, nil
}

func (h *fakeScheduleHandle) Update(_ context.Context, opts client.ScheduleUpdateOptions) error {
	_, err := opts.DoUpdate(client.ScheduleUpdateInput{})
	return err
}

func (h *fakeScheduleHandle) Delete(context.Context) error {
	return serviceerror.NewNotFound("not found")
}

type fakeScheduleClient struct {
	created map[string]client.ScheduleOptions
}

func (c *fakeScheduleClient) Create(_ context.Context, opts client.ScheduleOptions) (schedules.ScheduleHandle, error) {
	c.created[opts.ID] = opts
	return &fakeScheduleHandle{id: opts.ID, created: c.created}, nil
}

func (c *fakeScheduleClient) GetHandle(_ context.Context, id string) schedules.ScheduleHandle {
	return &fakeScheduleHandle{id: id, created: c.created}
}

func TestReviewApplyReceivesTheLimits(t *testing.T) {
	cfg := roles.Config{
		ReviewBaseBranches: map[string]string{"o/r": "release"}, ReviewAuthors: []string{"author"},
		SkipLabels: []string{"paused"}, GeneratedPaths: []string{"**/*.lock"},
		MaxDiffLines: 40, MaxDiffFiles: 3, RequiredChecks: []string{"ci"}, RequiredCheckAppID: 42, ReviewAppID: 43,
	}
	p := buildReviewApplyActivities(cfg).Policy
	if !reflect.DeepEqual(p.ReviewBaseBranches, cfg.ReviewBaseBranches) || !slices.Equal(p.ReviewAuthors, cfg.ReviewAuthors) ||
		!slices.Equal(p.SkipLabels, cfg.SkipLabels) || !slices.Equal(p.GeneratedPaths, cfg.GeneratedPaths) ||
		p.MaxDiffLines != cfg.MaxDiffLines || p.MaxDiffFiles != cfg.MaxDiffFiles || !slices.Equal(p.RequiredChecks, cfg.RequiredChecks) ||
		p.RequiredCheckAppID != cfg.RequiredCheckAppID || p.ReviewAppID != cfg.ReviewAppID {
		t.Errorf("review-apply got the wrong limits: %+v", p)
	}
}

func TestBuildReviewApplyActivitiesWiring(t *testing.T) {
	cfg := roles.Config{
		BrokerURL:             "http://factory-broker.example.test/",
		BrokerTokenFile:       "/var/run/broker/token",
		ReviewQuotaPause:      true,
		ReviewBrokerURL:       "https://review-broker.example.test/",
		ReviewBrokerTokenFile: "/var/run/secrets/review-broker/token",
		GitHubAPIBaseURL:      "https://api.github.com",
		ReviewCheckName:       "factory review",
		ReviewShadowMode:      true,
		ReviewerAtespace:      "factory-r-homelab-review",
		ReviewerTemplate:      "reviewer-v2-systrap-r4",
		ReviewerPool:          "reviewer-v2-systrap",
		ReviewerModel:         "gpt-5.4",
		ReviewerCLI:           "codex",
	}

	if buildReviewApplyActivities(cfg).GoalTracker != nil {
		t.Fatal("goal check enabled without an itsaplan URL")
	}
	cfg.ItsaplanURL, cfg.ItsaplanKeyFile = "https://tracker.example.test", "/project/key"
	acts := buildReviewApplyActivities(cfg)
	if tracker, ok := acts.GoalTracker.(*review.HTTPGoalTracker); !ok || tracker.BaseURL != cfg.ItsaplanURL || tracker.APIKeyFile != cfg.ItsaplanKeyFile {
		t.Fatal("review-apply needs the HOME reader")
	}
	if acts.ReviewerAtespace != "factory-r-homelab-review" ||
		acts.ReviewerTemplate != "reviewer-v2-systrap-r4" ||
		acts.ReviewerPool != "reviewer-v2-systrap" ||
		acts.ReviewerModel != "gpt-5.4" ||
		acts.ReviewerCLI != "codex" {
		t.Fatalf("reviewer runtime defaults not wired: %+v", acts)
	}

	quota, ok := acts.ClaudeQuota.(*liveBrokerQuotaClient)
	if !ok || quota.BaseURL != "http://factory-broker.example.test" || quota.TokenFile != "/var/run/broker/token" {
		t.Fatalf("ClaudeQuota = %+v, want the client of factory-broker", acts.ClaudeQuota)
	}
	if acts.FullCheckout {
		t.Fatal("FullCheckout is on, want it off until the config says so")
	}
	cfg.ReviewFullCheckout = true
	if !buildReviewApplyActivities(cfg).FullCheckout {
		t.Fatal("FullCheckout is off, but the config has it on")
	}
	if acts.CandidateCIEnabled {
		t.Fatal("CandidateCIEnabled is on, want it off until the config says so")
	}
	cfg.ReviewCandidateCI = true
	if !buildReviewApplyActivities(cfg).CandidateCIEnabled {
		t.Fatal("CandidateCIEnabled is off, but the config has it on")
	}
	cfg.ReviewResidentPool, cfg.ReviewResidentTemplate = "reviewer-v2-systrap", "reviewer-v2-systrap-claude"
	if r := buildReviewApplyActivities(cfg).Resident; r != nil {
		t.Fatalf("Resident = %+v, want none until the config says so", r)
	}
	cfg.ReviewResidentEnabled = true
	if r := buildReviewApplyActivities(cfg).Resident; r == nil || r.Pool != "reviewer-v2-systrap" || r.Template != "reviewer-v2-systrap-claude" {
		t.Fatalf("Resident = %+v, want the pool and the template of the config", r)
	}
	if acts.CodeReviewerModel != "" {
		t.Fatalf("CodeReviewerModel = %q for a Codex reviewer, want none", acts.CodeReviewerModel)
	}
	if f := acts.CodexFallback; f == nil || f.Template != "reviewer-v2-systrap-r4" || f.Model != "gpt-6.3-astra" || f.Quota != review.CodexQuota(quota) {
		t.Fatalf("CodexFallback = %+v, want the warm Codex seed", f)
	}
	cfg.ReviewerCLI, cfg.ReviewerModel = "claude", "claude-sonnet-5-6"
	if tiers := buildReviewApplyActivities(cfg); tiers.CodeReviewerModel != "claude-opus-5-6" || tiers.ReviewerModel != "claude-sonnet-5-6" {
		t.Fatalf("the models are %q for code and %q for Renovate", tiers.CodeReviewerModel, tiers.ReviewerModel)
	}
	cfg.ReviewQuotaPause = false
	if off := buildReviewApplyActivities(cfg); off.ClaudeQuota != nil || off.CodexFallback != nil {
		t.Fatalf("ClaudeQuota = %+v while the pause is off, want none", off.ClaudeQuota)
	}

	ghClient, ok := acts.GitHubWriter.(*review.HTTPGitHubClient)
	if !ok {
		t.Fatalf("GitHubWriter = %T, want *review.HTTPGitHubClient", acts.GitHubWriter)
	}
	wantProxyURL := "https://review-broker.example.test/github/reviewer-comments"
	if ghClient.CommentProxyURL != wantProxyURL {
		t.Fatalf("CommentProxyURL = %q, want %q", ghClient.CommentProxyURL, wantProxyURL)
	}
	if want := "https://review-broker.example.test/github/reviewer-review-comments"; ghClient.LineCommentURL != want {
		t.Fatalf("LineCommentURL = %q, want %q", ghClient.LineCommentURL, want)
	}
	if src, ok := acts.Tokens.(*review.BrokerTokenSource); !ok || src.BaseURL != "https://review-broker.example.test" {
		t.Fatalf("Tokens = %+v, want the review broker: the reviewer gets the repository with its token", acts.Tokens)
	}
	if none := buildReviewApplyActivities(roles.Config{}); none.Tokens != nil {
		t.Fatalf("Tokens = %+v without a broker, want nil", none.Tokens)
	}
	if ghClient.CommentProxyBearerFile != "/var/run/secrets/review-broker/token" {
		t.Fatalf("CommentProxyBearerFile = %q", ghClient.CommentProxyBearerFile)
	}
}

func TestBuildAuthorApplyActivitiesWiring(t *testing.T) {
	cfg := roles.Config{
		Role:               roles.RoleAuthorApply,
		Namespace:          roles.NamespaceFactory,
		TemporalAddress:    "temporal-server.factory.svc:7233",
		ArtifactsURL:       "http://factory-artifacts.factory.svc:8080",
		ArtifactsTokenFile: "/var/run/artifacts/token",
		BrokerURL:          "http://factory-broker.factory.svc:8081",
		BrokerTokenFile:    "/var/run/broker/token",
		GitHubAPIBaseURL:   "https://api.github.com",
		PushGuardURL:       "https://factory-push-guard.factory-r-homelab.svc/jomcgi-org/homelab.git",
		PushGuardTLSCert:   "/run/podidentity.podcert.ate.dev/credential-bundle.pem",
		PushGuardTLSKey:    "/run/podidentity.podcert.ate.dev/credential-bundle.pem",
		PushGuardTLSCA:     "/run/servicedns.podcert.ate.dev/trust-bundle.pem",
		ItsaplanURL:        "http://factory-itsaplan-api.factory.svc:3000",
		ItsaplanKeyFile:    "/var/run/secrets/itsaplan/apiKey",
		AuthorBaseRepoDir:  "/var/lib/factory-author/homelab.git",
	}

	acts, err := buildAuthorApplyActivities(cfg)
	if err != nil {
		t.Fatalf("buildAuthorApplyActivities: %v", err)
	}
	if acts.Artifacts == nil || acts.Fencing == nil || acts.PushGuard == nil || acts.Tracker == nil || acts.GitHub == nil {
		t.Fatalf("expected all author-apply collaborators wired: %+v", acts)
	}
	if acts.RulesLoader == nil {
		t.Fatal("no RulesLoader, so the review before the push has no rules")
	}
	if acts.BaseRepoDir != "/var/lib/factory-author/homelab.git" {
		t.Fatalf("BaseRepoDir = %q", acts.BaseRepoDir)
	}
	gh, ok := acts.GitHub.(*author.HTTPGitHubClient)
	if !ok {
		t.Fatalf("GitHub = %T, want *author.HTTPGitHubClient", acts.GitHub)
	}
	tokSrc, ok := gh.Tokens.(*review.BrokerTokenSource)
	if !ok || tokSrc.TokenPath != "/github/connector-token" {
		t.Fatalf("Tokens = %#v, want BrokerTokenSource with /github/connector-token", gh.Tokens)
	}

	// Without names to trust, a comment of anyone would reach the reviewer.
	if acts.Comments != nil || acts.CandidateCI != nil {
		t.Fatalf("Comments = %T and CandidateCI = %T, want none until the config has them", acts.Comments, acts.CandidateCI)
	}
	cfg.TrustedCommenters, cfg.HumanApprovers = []string{"writer"}, []string{"approver"}
	cfg.RequiredChecks, cfg.ReviewCheckName = []string{"pr-checks"}, "factory review"
	applyOverrides(&cfg, overrideValues{ciAttesterURL: "http://factory-ci-attester.factory.svc:8080", ciAttesterTokenFile: "/var/run/ci-attester/token"})
	if acts, err = buildAuthorApplyActivities(cfg); err != nil {
		t.Fatal(err)
	}
	policy := buildReviewApplyActivities(cfg).Policy
	if acts.Comments == nil || !slices.Equal(acts.ReviewPolicy.TrustedCommenters, policy.TrustedCommenters) || !slices.Equal(acts.ReviewPolicy.HumanApprovers, policy.HumanApprovers) {
		t.Fatalf("Comments = %T with the policy %+v, want the lists of review-apply %+v", acts.Comments, acts.ReviewPolicy, policy)
	}
	gh, ok = acts.GitHub.(*author.HTTPGitHubClient)
	if !ok || !slices.Equal(gh.RequiredChecks, cfg.RequiredChecks) || gh.ReviewCheckName != cfg.ReviewCheckName {
		t.Fatalf("GitHub checks = (%v, %q), want (%v, %q)", gh.RequiredChecks, gh.ReviewCheckName, cfg.RequiredChecks, cfg.ReviewCheckName)
	}
	if ci, ok := acts.CandidateCI.(*author.HTTPCandidateCI); !ok || ci.BaseURL != "http://factory-ci-attester.factory.svc:8080" || ci.TokenFile != "/var/run/ci-attester/token" {
		t.Fatalf("CandidateCI = %+v", acts.CandidateCI)
	}

	bad := cfg
	bad.PushGuardURL = "https://github.com/jomcgi-org/homelab.git"
	if _, err := buildAuthorApplyActivities(bad); err == nil {
		t.Fatal("expected error for direct github.com push-guard URL")
	}
}

func TestRegisterRoleHandlersAllSixRoles(t *testing.T) {
	t.Run("author-runner registers WorkItemWorkflow, FeatureWorkflow, FactoryOrchestratorWorkflow, TreasuryWorkflow, ScheduledPassWorkflow, PilotTurnWorkflow, ExperimentWorkflow, PerfOrchestratorWorkflow, runner and orphan sweep", func(t *testing.T) {
		rw := &recordingWorker{}
		cfg := roles.Config{
			Role:            roles.RoleAuthorRunner,
			Namespace:       roles.NamespaceFactory,
			TemporalAddress: "127.0.0.1:7233",
		}
		if err := registerRoleHandlers(rw, cfg, nil); err != nil {
			t.Fatalf("registerRoleHandlers: %v", err)
		}
		if len(rw.workflows) != 8 {
			t.Fatalf("workflows registered = %d, want 8", len(rw.workflows))
		}
		if len(rw.activities) != 2 {
			t.Fatalf("activities registered = %d, want 2", len(rw.activities))
		}
	})

	t.Run("author-apply registers AuthorApplyActivities and PassActivities", func(t *testing.T) {
		rw := &recordingWorker{}
		cfg := roles.Config{
			Role:            roles.RoleAuthorApply,
			Namespace:       roles.NamespaceFactory,
			TemporalAddress: "127.0.0.1:7233",
		}
		if err := registerRoleHandlers(rw, cfg, nil); err != nil {
			t.Fatalf("registerRoleHandlers: %v", err)
		}
		if len(rw.workflows) != 0 {
			t.Fatalf("apply role must not register workflows, got %d", len(rw.workflows))
		}
		var sawAuthor, sawPass, sawExperiment bool
		for _, a := range rw.activities {
			switch a.(type) {
			case *author.AuthorApplyActivities:
				sawAuthor = a.(*author.AuthorApplyActivities).Treasury != nil
			case *schedules.PassActivities:
				sawPass = true
			case *experiment.Activities:
				sawExperiment = true
			}
		}
		if !sawAuthor || !sawPass || !sawExperiment {
			t.Fatalf("expected the author, pass and experiment activities, got %v", rw.activities)
		}
	})

	t.Run("intsec-runner and intsec-apply enforce factory-intsec isolation", func(t *testing.T) {
		rwRunner := &recordingWorker{}
		runnerCfg := roles.Config{
			Role:               roles.RoleIntsecRunner,
			Namespace:          roles.NamespaceFactoryIntsec,
			TemporalAddress:    "127.0.0.1:7233",
			ArtifactsURL:       "http://factory-artifacts-intsec.factory.svc:8080",
			ArtifactsActorHost: "factory-artifacts-intsec.factory.svc",
			ArtifactsAudience:  intsec.ArtifactsAudience,
		}
		if err := registerRoleHandlers(rwRunner, runnerCfg, nil); err != nil {
			t.Fatalf("registerRoleHandlers(intsec-runner): %v", err)
		}
		if len(rwRunner.workflows) != 2 {
			t.Fatalf("intsec-runner workflows = %d, want 2", len(rwRunner.workflows))
		}
		if _, ok := rwRunner.activities[0].(*intsec.RunnerActivities); !ok {
			t.Fatalf("intsec-runner activity[0] = %T, want *intsec.RunnerActivities", rwRunner.activities[0])
		}

		// Cross-namespace intsec-runner must fail closed.
		badRunner := runnerCfg
		badRunner.Namespace = roles.NamespaceFactory
		if err := registerRoleHandlers(&recordingWorker{}, badRunner, nil); err == nil {
			t.Fatal("expected error for intsec-runner in factory namespace")
		}

		rwApply := &recordingWorker{}
		applyCfg := roles.Config{
			Role:            roles.RoleIntsecApply,
			Namespace:       roles.NamespaceFactoryIntsec,
			TemporalAddress: "127.0.0.1:7233",
			ArtifactsURL:    "http://factory-artifacts-intsec.factory.svc:8080",
			IntsecProject:   "INTSEC",
			HomeFixProject:  "HOME",
			IntsecAgentKey:  "homelab-intsec",
			HomeFixAgentKey: "homelab-intsec-fix",
		}
		if err := registerRoleHandlers(rwApply, applyCfg, nil); err != nil {
			t.Fatalf("registerRoleHandlers(intsec-apply): %v", err)
		}
		if _, ok := rwApply.activities[0].(*intsec.ApplyActivities); !ok {
			t.Fatalf("intsec-apply activity[0] = %T, want *intsec.ApplyActivities", rwApply.activities[0])
		}
	})
}

func TestReconcileWorkerSchedulesIsolation(t *testing.T) {
	scFactory := &fakeScheduleClient{created: map[string]client.ScheduleOptions{}}
	if err := reconcileWorkerSchedules(context.Background(), scFactory, roles.Config{
		Role:                       roles.RoleAuthorRunner,
		Namespace:                  roles.NamespaceFactory,
		ReconcileSchedules:         true,
		FactoryOrchestratorEnabled: true,
	}, nil); err != nil {
		t.Fatalf("reconcile factory schedules: %v", err)
	}
	if !scFactory.created["factory-schedule-itsaplan-reconcile"].Paused || scFactory.created["factory-schedule-delivery-metrics"].Paused {
		t.Fatal("orchestrator pause must only affect itsaplan")
	}
	wantFactory := len(schedules.PassesForNamespace(roles.NamespaceFactory))
	if len(scFactory.created) != wantFactory {
		t.Fatalf("created factory schedules = %d, want %d", len(scFactory.created), wantFactory)
	}
	if _, leaked := scFactory.created["factory-schedule-intsec-triage"]; leaked {
		t.Fatal("factory author-runner reconciled INTSEC schedule")
	}

	scIntsec := &fakeScheduleClient{created: map[string]client.ScheduleOptions{}}
	if err := reconcileWorkerSchedules(context.Background(), scIntsec, roles.Config{
		Role:               roles.RoleIntsecRunner,
		Namespace:          roles.NamespaceFactoryIntsec,
		ReconcileSchedules: true,
		SchedulesPaused:    true,
	}, nil); err != nil {
		t.Fatalf("reconcile intsec schedules: %v", err)
	}
	wantIntsec := len(schedules.PassesForNamespace(roles.NamespaceFactoryIntsec))
	if len(scIntsec.created) != wantIntsec {
		t.Fatalf("created intsec schedules = %d, want %d", len(scIntsec.created), wantIntsec)
	}
	if _, ok := scIntsec.created["factory-schedule-intsec-triage"]; !ok {
		t.Fatal("intsec-runner missing factory-schedule-intsec-triage")
	}
	if _, ok := scIntsec.created["factory-schedule-intsec-audit"]; !ok {
		t.Fatal("intsec-runner missing factory-schedule-intsec-audit")
	}

	// Disabled or apply role must be a no-op.
	scNoop := &fakeScheduleClient{created: map[string]client.ScheduleOptions{}}
	if err := reconcileWorkerSchedules(context.Background(), scNoop, roles.Config{
		Role:               roles.RoleAuthorApply,
		Namespace:          roles.NamespaceFactory,
		ReconcileSchedules: true,
	}, nil); err != nil {
		t.Fatalf("reconcile noop: %v", err)
	}
	if len(scNoop.created) != 0 {
		t.Fatalf("expected 0 schedules created on apply role, got %d", len(scNoop.created))
	}
}

func TestApplyOverridesSlice234Fields(t *testing.T) {
	var cfg roles.Config
	applyOverrides(&cfg, overrideValues{
		reviewerAtespace:       "factory-r-homelab-review",
		reviewerTemplate:       "reviewer-v2-systrap-r4",
		reviewerPool:           "reviewer-v2-systrap",
		reviewerModel:          "gpt-5.4",
		reviewerCLI:            "claude",
		pushGuardURL:           "https://factory-push-guard.factory-r-homelab.svc/jomcgi-org/homelab.git",
		pushGuardTLSCert:       "/run/podidentity.podcert.ate.dev/credential-bundle.pem",
		pushGuardTLSCA:         "/run/servicedns.podcert.ate.dev/trust-bundle.pem",
		itsaplanURL:            "http://factory-itsaplan-api.factory.svc:3000",
		itsaplanKeyFile:        "/var/run/secrets/itsaplan/apiKey",
		reconcileSchedules:     true,
		schedulesPaused:        true,
		intsecItsaplanKeyFile:  "/var/run/secrets/itsaplan/apiKey",
		homeFixItsaplanKeyFile: "/var/run/secrets/itsaplan-fix/apiKey",
		factoryOrchestrator:    true,
		remoteExecActorHost:    "factory-bazel-remote-ate-ci-runner.ate-system.svc.example.test",
		remoteExecPort:         8080,
		remoteExecAudience:     "factory-bazel-remote",
		remoteExecAtespaces:    "factory-r-homelab, factory-r-homelab-review,",
		observeActorHost:       "factory-observe.factory-discord.svc.example.test",
		observeAudience:        "factory-observe-repository",
		observeAtespaces:       "factory-r-homelab,",
	})
	if cfg.FactoryObserveActorHost == "" || cfg.FactoryObserveAudience != "factory-observe-repository" ||
		!slices.Equal(cfg.FactoryObserveAtespaces, []string{"factory-r-homelab"}) {
		t.Fatalf("applyOverrides did not set factoryObserve fields: %+v", cfg)
	}
	if cfg.RemoteExecActorHost == "" || cfg.RemoteExecPort != 8080 || cfg.RemoteExecAudience != "factory-bazel-remote" ||
		!slices.Equal(cfg.RemoteExecAtespaces, []string{"factory-r-homelab", "factory-r-homelab-review"}) {
		t.Fatalf("applyOverrides did not set remoteExec fields: %+v", cfg)
	}
	if cfg.ReviewerAtespace != "factory-r-homelab-review" ||
		cfg.ReviewerTemplate != "reviewer-v2-systrap-r4" ||
		cfg.ReviewerPool != "reviewer-v2-systrap" ||
		cfg.ReviewerModel != "gpt-5.4" ||
		cfg.ReviewerCLI != "claude" {
		t.Fatalf("applyOverrides did not set reviewer runtime fields: %+v", cfg)
	}
	if cfg.PushGuardURL == "" || cfg.ItsaplanURL == "" || !cfg.ReconcileSchedules || !cfg.SchedulesPaused ||
		cfg.IntsecItsaplanKeyFile == "" || cfg.HomeFixItsaplanKeyFile == "" || !cfg.FactoryOrchestratorEnabled {
		t.Fatalf("applyOverrides did not set Slice 3-4 fields: %+v", cfg)
	}
	_ = reflect.TypeOf(cfg)
}
