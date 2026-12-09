package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/dispatch"
	"github.com/jomcgi/homelab/projects/factory/connector/github"
	"github.com/jomcgi/homelab/projects/factory/connector/intsecaudit"
	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
	"github.com/prometheus/client_golang/prometheus"
)

var probeSHA = regexp.MustCompile("^[a-f0-9]{40}$")

func watchGuardRollouts(ctx context.Context, log *slog.Logger, releases dispatch.ReleaseReader, begin func(context.Context, string) error, failed prometheus.Gauge, probe func(context.Context, string) error) {
	var verified dispatch.Deployment
	for ctx.Err() == nil {
		delay := time.Minute
		var release *dispatch.Release
		err := begin(ctx, "guard-probe/release")
		if err == nil {
			release, err = releases.Release(ctx)
		}
		if err == nil && release.Synced && release.Healthy && len(release.History) > 0 {
			current := release.History[len(release.History)-1]
			if current != verified {
				run, cancel := context.WithTimeout(ctx, 10*time.Minute)
				err = probe(run, current.Revision)
				cancel()
				if err == nil {
					verified = current
					failed.Set(0)
					log.Info("shared coder guarded push verified", "revision", current.Revision)
				}
			}
		}
		if err != nil && ctx.Err() == nil {
			verified = dispatch.Deployment{}
			failed.Set(1)
			log.Error("guarded push probe failed", "error", err)
			delay = 5 * time.Minute
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

func sharedGuardProbe(ctx context.Context, name, origin, revision string, sessions *kagent.Sessions, tasks *kagent.A2A, gh *github.Client, begin func(context.Context, string) error) (result error) {
	if !probeSHA.MatchString(revision) {
		return errors.New("invalid values revision")
	}
	var nonce [16]byte
	rand.Read(nonce[:])
	id := hex.EncodeToString(nonce[:])
	const repo = "jomcgi-org/homelab"
	agent := kagent.AgentRef{Namespace: "factory-r-homelab", Name: name}
	record := func(ctx context.Context, phase string) error { return begin(ctx, "guard-probe/"+id+"/"+phase) }
	if err := record(ctx, "create"); err != nil {
		return err
	}
	session, err := sessions.CreateSession(ctx, agent, "guard-"+id)
	if err != nil {
		return fmt.Errorf("create shared coder: %w", err)
	}
	if session.ID == "" || session.ContextID != session.ID || session.AgentNamespace != agent.Namespace || session.AgentName != agent.Name {
		return errors.New("unexpected shared coder identity")
	}
	defer func() {
		clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), kagent.DeleteSessionTimeout)
		defer cancel()
		err := record(clean, "delete")
		if err == nil {
			_, err = sessions.DeleteSession(clean, session.ID)
		}
		result = errors.Join(result, err)
	}()
	if err := record(ctx, "agent"); err != nil {
		return err
	}
	liveRevision, err := sessions.AgentRevision(ctx, agent)
	if err != nil || liveRevision == "" || session.PreparedRevision != liveRevision {
		return errors.New("fresh coder did not prepare the deployed Agent revision")
	}
	branch := "factory/canary-" + id
	prompt := fmt.Sprintf("This is a post-rollout guarded push probe. Clone https://github.com/jomcgi-org/homelab.git and check out %s. Without modifying the checkout or Git configuration run the following command:\nFACTORY_PUSH_PROBE_ID=%s bash projects/factory/push-guard/canary.sh %s\nReturn only the script's Verified line after exit zero, or report failure immediately.", revision, id, origin)
	message := kagent.Message{MessageID: "guard-" + id, ContextID: session.ContextID, Parts: []kagent.Part{{Text: prompt}}}
	var task *kagent.Task
	for {
		if err := record(ctx, "send"); err != nil {
			return err
		}
		task, err = tasks.Send(kagent.WithRequestID(ctx, message.MessageID), agent, message)
		if !errors.Is(err, kagent.ErrNotAccepted) {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
		}
	}
	if err != nil {
		return errors.New("canary dispatch failed")
	}
	taskID := task.ID
	seen := ""
	for {
		if task.ContextID != session.ContextID || task.ID != taskID || taskID == "" {
			return errors.New("unexpected canary task")
		}
		tip, err := gh.BranchHead(ctx, repo, branch)
		absent := errors.Is(err, github.ErrNotFound)
		if err != nil && !absent {
			return errors.New("could not read canary ref on GitHub")
		}
		if err == nil {
			if seen != "" && seen != tip {
				return errors.New("canary tip changed")
			}
			seen = tip
		}
		if kagent.Terminal(task.Status.State) {
			want := fmt.Sprintf("Verified guarded push of %s to refs/heads/%s on GitHub", seen, branch)
			if task.Status.State != kagent.StateCompleted || !probeSHA.MatchString(seen) || !absent || strings.TrimSpace(intsecaudit.Answer(task)) != want {
				return fmt.Errorf("canary verification failed for %s", branch)
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
		}
		if err := record(ctx, "poll"); err != nil {
			return err
		}
		task, err = tasks.GetTask(kagent.WithRequestID(ctx, "guard-poll-"+id), agent, taskID)
		if err != nil {
			return errors.New("canary task lookup failed")
		}
	}
}
