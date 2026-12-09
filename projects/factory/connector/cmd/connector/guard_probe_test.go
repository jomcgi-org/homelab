package main

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/dispatch"
	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
	"github.com/prometheus/client_golang/prometheus"
)

type wrongTipProbe struct {
	sent bool
	guardTasks
}

func (*wrongTipProbe) Release(context.Context) (*dispatch.Release, error) {
	return &dispatch.Release{Healthy: true, Synced: true, History: []dispatch.Deployment{{Revision: strings.Repeat("a", 40)}}}, nil
}

func (*wrongTipProbe) CreateSession(_ context.Context, a kagent.AgentRef, _ string) (*kagent.Session, error) {
	return &kagent.Session{ID: "one", ContextID: "one", AgentNamespace: a.Namespace, AgentName: a.Name, PreparedRevision: "current"}, nil
}

func (*wrongTipProbe) AgentRevision(context.Context, kagent.AgentRef) (string, error) {
	return "current", nil
}

func (*wrongTipProbe) DeleteSession(context.Context, string) (*kagent.Session, error) {
	return nil, errors.New("active turn")
}

func (p *wrongTipProbe) Send(context.Context, kagent.AgentRef, kagent.Message) (*kagent.Task, error) {
	p.sent = true
	return &kagent.Task{ID: "task", ContextID: "one"}, nil
}

func (*wrongTipProbe) CommitTree(context.Context, string, string) (string, error) {
	return strings.Repeat("b", 40), nil
}

func (*wrongTipProbe) BranchHead(context.Context, string, string) (string, error) {
	return strings.Repeat("c", 40), nil
}

func TestRolloutDispatchRejectsWrongTipAndRetainsActiveSession(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	p := new(wrongTipProbe)
	begin := func(context.Context, string) error { return nil }
	pending := false
	track := func(_ context.Context, id string, keep bool) error {
		if id != "one" {
			t.Fatalf("unexpected cleanup target %q", id)
		}
		pending = keep
		return nil
	}
	watchGuardRollouts(ctx, slog.Default(), p, begin, prometheus.NewGauge(prometheus.GaugeOpts{Name: "failed"}), func(run context.Context, rev string) error {
		defer cancel()
		err := sharedGuardProbe(run, "shared", "https://receiver.example", rev, p, p, p, track, begin)
		if err == nil || !strings.Contains(err.Error(), "differs from the precomputed commit") {
			t.Fatalf("wrong tip accepted or unexpected error: %v", err)
		}
		return err
	})
	if !p.sent || !pending {
		t.Fatalf("dispatch=%v pending cleanup=%v", p.sent, pending)
	}
}

// Fixture computed with git hash-object -t commit over the canary's commit.
func TestGuardCommitMatchesGit(t *testing.T) {
	got := guardCommit(strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 32))
	if got != "a641fcb312e2cca2992d24483c5f90a3f923b232" {
		t.Fatalf("unexpected commit %s", got)
	}
}
