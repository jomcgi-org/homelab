package main

import (
	"testing"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/roles"
)

func TestBuildReviewApplyActivitiesWiring(t *testing.T) {
	cfg := roles.Config{
		ReviewBrokerURL:       "https://review-broker.example.test/",
		ReviewBrokerTokenFile: "/var/run/secrets/review-broker/token",
		GitHubAPIBaseURL:      "https://api.github.com",
		ReviewCheckName:       "factory review",
		ReviewShadowMode:      true,
		ReviewerAtespace:      "factory-r-homelab-review",
		ReviewerTemplate:      "reviewer-v2-r5",
		ReviewerPool:          "reviewer-v2",
		ReviewerModel:         "gpt-5.4",
		ReviewerCLI:           "codex",
	}

	acts := buildReviewApplyActivities(cfg)
	if acts.ReviewerAtespace != "factory-r-homelab-review" ||
		acts.ReviewerTemplate != "reviewer-v2-r5" ||
		acts.ReviewerPool != "reviewer-v2" ||
		acts.ReviewerModel != "gpt-5.4" ||
		acts.ReviewerCLI != "codex" {
		t.Fatalf("reviewer runtime defaults not wired: %+v", acts)
	}

	ghClient, ok := acts.GitHubWriter.(*review.HTTPGitHubClient)
	if !ok {
		t.Fatalf("GitHubWriter = %T, want *review.HTTPGitHubClient", acts.GitHubWriter)
	}
	wantProxyURL := "https://review-broker.example.test/github/reviewer-comments"
	if ghClient.CommentProxyURL != wantProxyURL {
		t.Fatalf("CommentProxyURL = %q, want %q", ghClient.CommentProxyURL, wantProxyURL)
	}
	if ghClient.CommentProxyBearerFile != "/var/run/secrets/review-broker/token" {
		t.Fatalf("CommentProxyBearerFile = %q", ghClient.CommentProxyBearerFile)
	}
}

func TestApplyOverridesReviewerCLI(t *testing.T) {
	var cfg roles.Config
	applyOverrides(&cfg, overrideValues{
		reviewerAtespace: "factory-r-homelab-review",
		reviewerTemplate: "reviewer-v2-r5",
		reviewerPool:     "reviewer-v2",
		reviewerModel:    "gpt-5.4",
		reviewerCLI:      "claude",
	})
	if cfg.ReviewerAtespace != "factory-r-homelab-review" ||
		cfg.ReviewerTemplate != "reviewer-v2-r5" ||
		cfg.ReviewerPool != "reviewer-v2" ||
		cfg.ReviewerModel != "gpt-5.4" ||
		cfg.ReviewerCLI != "claude" {
		t.Fatalf("applyOverrides did not set reviewer runtime fields: %+v", cfg)
	}
}
