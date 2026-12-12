package main

import (
	"context"
	"crypto/rand"
	"crypto/sha1"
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

func watchGuardRollouts(ctx context.Context, log *slog.Logger, releases dispatch.ReleaseReader, checkCleanup func(context.Context) error, begin func(context.Context, string) error, failed prometheus.Gauge, after func(time.Duration) <-chan time.Time, probe func(context.Context, string) error) {
	var verified dispatch.Deployment
	for ctx.Err() == nil {
		delay := time.Minute
		var release *dispatch.Release
		err := begin(ctx, "guard-probe/release")
		if err == nil {
			release, err = releases.Release(ctx)
		}
		var current dispatch.Deployment
		ready := err == nil && release.Synced && release.Healthy && len(release.History) > 0
		if ready {
			current = release.History[len(release.History)-1]
		}
		probing := ready && current != verified
		if probing {
			run, cancel := context.WithTimeout(ctx, 10*time.Minute)
			err = probe(run, current.Revision)
			cancel()
		}
		if err != nil && !errors.Is(err, dispatch.ErrGuardCleanupPending) {
			verified = dispatch.Deployment{}
		}
		if err == nil {
			err = checkCleanup(ctx)
		}
		if err == nil && ready {
			failed.Set(0)
		}
		if err == nil && probing {
			verified = current
			log.Info("shared coder guarded push verified", "revision", current.Revision)
		}
		if err != nil && ctx.Err() == nil {
			if !errors.Is(err, dispatch.ErrGuardCleanupPending) {
				failed.Set(1)
			}
			log.Error("guarded push verification blocked", "error", err)
			delay = 5 * time.Minute
		}
		select {
		case <-ctx.Done():
			return
		case <-after(delay):
		}
	}
}

// Git hashes the object header and canonical commit bytes. All inputs are
// chosen before dispatch; GitHub supplies the deployed parent's tree.
func guardCommit(parent, tree, nonce string) string {
	const identity = "canary <canary@localhost> 1700000000 +0000"
	body := fmt.Sprintf("tree %s\nparent %s\nauthor %s\ncommitter %s\n\ntest(factory): verify guarded push %s\n", tree, parent, identity, identity, nonce)
	return fmt.Sprintf("%x", sha1.Sum([]byte(fmt.Sprintf("commit %d\x00%s", len(body), body))))
}

type guardSessions interface {
	GetSession(context.Context, string) (*kagent.Session, error)
	CreateSession(context.Context, kagent.AgentRef, string) (*kagent.Session, error)
	AgentRevision(context.Context, kagent.AgentRef) (string, error)
	DeleteSession(context.Context, string) (*kagent.Session, error)
}
type guardTasks interface {
	Send(context.Context, kagent.AgentRef, kagent.Message) (*kagent.Task, error)
	GetTask(context.Context, kagent.AgentRef, string) (*kagent.Task, error)
}
type guardGitHub interface {
	BranchHead(context.Context, string, string) (string, error)
	CommitTree(context.Context, string, string) (string, error)
}

// A successful delete request may only have started the asynchronous deletion.
func confirmGuardDeletion(ctx context.Context, sessions guardSessions, id string, record func(context.Context, string) error) error {
	if err := record(ctx, "delete"); err != nil {
		return err
	}
	session, err := sessions.DeleteSession(ctx, id)
	for {
		switch {
		case errors.Is(err, kagent.ErrSessionNotFound):
			return nil
		case err != nil:
			return err
		case session == nil || session.ID != id:
			return errors.New("unexpected session during cleanup")
		case session.State == kagent.RuntimeDeleted:
			return nil
		case session.State != kagent.RuntimeDeleting:
			return errors.New("shared coder session deletion unconfirmed")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
		if err := record(ctx, "confirm-delete"); err != nil {
			return err
		}
		session, err = sessions.GetSession(ctx, id)
	}
}

func sharedGuardProbe(ctx context.Context, name, origin, revision string, sessions guardSessions, tasks guardTasks, gh guardGitHub, checkCleanup func(context.Context) error, track func(context.Context, string, kagent.AgentRef, string, bool) error, setRef func(context.Context, string, string, string) error, begin func(context.Context, string) error, failed prometheus.Gauge) (result error) {
	if err := checkCleanup(ctx); err != nil {
		return err
	}
	if !probeSHA.MatchString(revision) {
		return errors.New("invalid values revision")
	}
	var nonce [16]byte
	rand.Read(nonce[:])
	id := hex.EncodeToString(nonce[:])
	const repo = "jomcgi-org/homelab"
	tree, err := gh.CommitTree(ctx, repo, revision)
	if err != nil || !probeSHA.MatchString(tree) {
		return errors.New("cannot resolve deployed commit tree")
	}
	expected := guardCommit(revision, tree, id)
	agent := kagent.AgentRef{Namespace: "factory-r-homelab", Name: name}
	record := func(ctx context.Context, phase string) error { return begin(ctx, "guard-probe/"+id+"/"+phase) }
	request := "guard-" + id
	if err := track(ctx, request, agent, "", true); err != nil {
		return err
	}
	if err := record(ctx, "create"); err != nil {
		return err
	}
	session, err := sessions.CreateSession(ctx, agent, request)
	if err != nil {
		return fmt.Errorf("create shared coder: %w", err)
	}
	if session == nil || session.ID == "" || session.ContextID != session.ID || session.AgentNamespace != agent.Namespace || session.AgentName != agent.Name {
		return errors.New("unexpected shared coder identity")
	}
	if err := track(ctx, request, agent, session.ID, true); err != nil {
		return err
	}
	refPending := false
	defer func() {
		if result != nil {
			failed.Set(1)
		}
		if refPending {
			return
		}
		clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), kagent.DeleteSessionTimeout)
		defer cancel()
		err := confirmGuardDeletion(clean, sessions, session.ID, record)
		if err == nil {
			err = track(clean, request, agent, session.ID, false)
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
	if err := setRef(ctx, request, revision, expected); err != nil {
		return err
	}
	refPending = true
	var publishReceiptErr error
	for _, phase := range []string{"publish", "cleanup"} {
		message := guardMessage(session.ContextID, id, revision, origin, phase)
		task, err := runGuardPhase(ctx, agent, tasks, message, phase, record)
		if err != nil {
			return err
		}
		tip, err := gh.BranchHead(ctx, repo, branch)
		want := fmt.Sprintf("Published %s to refs/heads/%s on GitHub", expected, branch)
		if phase == "publish" {
			if err != nil {
				return fmt.Errorf("read published canary: %w", err)
			}
			if tip != expected {
				return errors.New("GitHub canary tip differs from the precomputed commit")
			}
		} else {
			if !errors.Is(err, github.ErrNotFound) {
				return errors.New("GitHub canary cleanup unconfirmed")
			}
			want = fmt.Sprintf("Verified guarded push of %s to refs/heads/%s on GitHub", expected, branch)
		}
		if strings.TrimSpace(intsecaudit.Answer(task)) != want {
			if phase == "publish" {
				publishReceiptErr = errors.New("invalid publish receipt")
				failed.Set(1)
				continue
			}
			return fmt.Errorf("invalid %s receipt", phase)
		}
	}
	if err := setRef(ctx, request, "", ""); err != nil {
		return errors.Join(publishReceiptErr, err)
	}
	refPending = false
	return publishReceiptErr
}

func guardMessage(session, id, revision, origin, phase string) kagent.Message {
	prompt := fmt.Sprintf("In a checkout of https://github.com/jomcgi-org/homelab.git at %s, without changing Git configuration, run FACTORY_PUSH_PHASE=%s FACTORY_PUSH_PROBE_ID=%s FACTORY_PUSH_PARENT=%s bash projects/factory/push-guard/canary.sh %s. Return only the final script output line after exit zero, or report failure.", revision, phase, id, revision, origin)
	return kagent.Message{MessageID: "guard-" + id + "-" + phase, ContextID: session, Parts: []kagent.Part{{Text: prompt}}}
}

func runGuardPhase(ctx context.Context, agent kagent.AgentRef, tasks guardTasks, message kagent.Message, phase string, record func(context.Context, string) error) (*kagent.Task, error) {
	var task *kagent.Task
	var err error
	for {
		if err := record(ctx, phase+"/send"); err != nil {
			return nil, err
		}
		task, err = tasks.Send(kagent.WithRequestID(ctx, message.MessageID), agent, message)
		if !errors.Is(err, kagent.ErrNotAccepted) {
			break
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(5 * time.Second):
		}
	}
	if err != nil {
		return nil, errors.New("canary dispatch failed")
	}
	if task == nil {
		return nil, errors.New("missing canary task")
	}
	taskID := task.ID

	for {
		if task == nil || task.ContextID != message.ContextID || task.ID != taskID || taskID == "" {
			return nil, errors.New("unexpected canary task")
		}
		if kagent.Terminal(task.Status.State) {
			if task.Status.State != kagent.StateCompleted {
				return nil, fmt.Errorf("canary %s failed", phase)
			}
			return task, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(5 * time.Second):
		}
		if err := record(ctx, phase+"/poll"); err != nil {
			return nil, err
		}
		task, err = tasks.GetTask(kagent.WithRequestID(ctx, message.MessageID+"/poll"), agent, taskID)
		if err != nil {
			return nil, errors.New("canary task lookup failed")
		}
	}
}

// Each sweep sends or polls once. The stable attempt key also recovers a
// lost send response before the writer has saved the task ID.
func advanceGuardCleanup(ctx context.Context, c dispatch.GuardCleanup, origin string, tasks guardTasks, gh guardGitHub, begin func(context.Context, string) error) (dispatch.GuardProgress, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var progress dispatch.GuardProgress
	id := strings.TrimPrefix(c.Request, "guard-")
	msg := guardMessage(c.Session, id, c.Revision, origin, "cleanup")
	msg.MessageID = fmt.Sprintf("%s-retry-%d", msg.MessageID, c.Attempt)
	var task *kagent.Task
	var err error
	if c.TaskID == "" {
		if err := begin(ctx, msg.MessageID+"/check"); err != nil {
			return progress, err
		}
		tip, err := gh.BranchHead(ctx, "jomcgi-org/homelab", "factory/canary-"+id)
		if errors.Is(err, github.ErrNotFound) {
			progress.Done = true
			return progress, nil
		}
		if err != nil {
			return progress, err
		}
		if tip != c.Expected {
			return progress, errors.New("unexpected tip during guard ref recovery")
		}
		if err := begin(ctx, msg.MessageID+"/send"); err != nil {
			return progress, err
		}
		task, err = tasks.Send(kagent.WithRequestID(ctx, msg.MessageID), c.Agent, msg)
	} else {
		if err := begin(ctx, msg.MessageID+"/poll"); err != nil {
			return progress, err
		}
		task, err = tasks.GetTask(kagent.WithRequestID(ctx, msg.MessageID+"/poll"), c.Agent, c.TaskID)
		if errors.Is(err, kagent.ErrTaskNotFound) {
			progress.Retry = true
			return progress, nil
		}
	}
	if err != nil {
		return progress, err
	}
	if task == nil || task.ID == "" || task.ContextID != c.Session || (c.TaskID != "" && task.ID != c.TaskID) {
		return progress, errors.New("unexpected guard recovery task")
	}
	if !kagent.Terminal(task.Status.State) {
		progress.TaskID = task.ID
		return progress, nil
	}
	if task.Status.State != kagent.StateCompleted {
		progress.Retry = true
		return progress, nil
	}
	tip, err := gh.BranchHead(ctx, "jomcgi-org/homelab", "factory/canary-"+id)
	if errors.Is(err, github.ErrNotFound) {
		progress.Done = true
		return progress, nil
	}
	if err != nil {
		return progress, err
	}
	if tip != c.Expected {
		return progress, errors.New("unexpected tip during guard ref recovery")
	}
	progress.Retry = true
	return progress, nil
}
