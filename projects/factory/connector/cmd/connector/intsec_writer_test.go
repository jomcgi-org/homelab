package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/intsecaudit"
	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
	v1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	core "k8s.io/client-go/kubernetes/typed/core/v1"
)

type versionedWriterMap struct {
	core.ConfigMapInterface
	current   *v1.ConfigMap
	conflicts int
}

func (m *versionedWriterMap) Get(context.Context, string, metav1.GetOptions) (*v1.ConfigMap, error) {
	return m.current.DeepCopy(), nil
}

func (m *versionedWriterMap) Update(_ context.Context, next *v1.ConfigMap, _ metav1.UpdateOptions) (*v1.ConfigMap, error) {
	if next.ResourceVersion != m.current.ResourceVersion {
		m.conflicts++
		return nil, apierrors.NewConflict(v1.Resource("configmaps"), next.Name, errors.New("stale resourceVersion"))
	}
	version, _ := strconv.Atoi(next.ResourceVersion)
	m.current = next.DeepCopy()
	m.current.ResourceVersion = strconv.Itoa(version + 1)
	return m.current.DeepCopy(), nil
}

type reminderSession struct {
	intsecaudit.Tasks
	sends          int
	polls          int
	refuseReminder bool
	onReminder     func(string)
}

func (*reminderSession) CreateSession(_ context.Context, a kagent.AgentRef, id string) (*kagent.Session, error) {
	return &kagent.Session{ID: id, ContextID: id, AgentName: a.Name, AgentNamespace: a.Namespace}, nil
}

func (*reminderSession) ListSessions(context.Context, kagent.AgentRef, string) ([]*kagent.Session, string, error) {
	return nil, "", nil
}

func (*reminderSession) ForceDeleteSession(context.Context, string) (*kagent.Session, error) {
	return nil, nil
}

func (s *reminderSession) Send(_ context.Context, _ kagent.AgentRef, msg kagent.Message) (*kagent.Task, error) {
	s.sends++
	if s.sends == 2 {
		s.onReminder(msg.MessageID)
		if s.refuseReminder {
			return nil, kagent.ErrNotAccepted
		}
	}
	return &kagent.Task{ID: "task"}, nil
}

func (s *reminderSession) GetTask(context.Context, kagent.AgentRef, string) (*kagent.Task, error) {
	s.polls++
	return &kagent.Task{Status: kagent.TaskStatus{State: kagent.StateCompleted}}, nil
}

// Every request uses a fresh handler, as when a Service routes to a
// replacement pod. Only the Kubernetes API state survives.
func writerTestURL(t *testing.T, maps *versionedWriterMap) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		(&reminderWriterService{maps: maps, name: "writer"}).ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestCompetingWriterFencesReminderResend(t *testing.T) {
	ctx := context.Background()
	maps := &versionedWriterMap{current: &v1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "writer", ResourceVersion: "1"}}}
	url := writerTestURL(t, maps)
	record, err := remoteReminderWriter(ctx, url, "first")
	if err != nil {
		t.Fatal(err)
	}
	session := &reminderSession{refuseReminder: true, onReminder: func(id string) {
		if maps.current.Data["messageID"] != id {
			t.Fatal("reminder sent before its attempt was recorded")
		}
		if maps.current.Data["reserved"] != "true" {
			t.Fatal("reservation released during send")
		}
	}}
	guarded := func(sendCtx context.Context, id string) (func(context.Context) error, error) {
		if session.sends == 2 {
			if _, err := remoteReminderWriter(ctx, url, "second"); err != nil {
				t.Fatal(err)
			}
		}
		release, err := record(sendCtx, id)
		if err != nil {
			return nil, err
		}
		// Attempt takeover after the reservation update and before Tasks.Send.
		contender, cancel := context.WithTimeout(ctx, 5*time.Millisecond)
		defer cancel()
		if _, err := remoteReminderWriter(contender, url, "early"); err == nil {
			t.Fatalf("takeover during reservation: %v", err)
		}
		if maps.current.Data["run"] != "first" || maps.current.Data["messageID"] != id {
			t.Fatal("takeover replaced pending attempt")
		}
		return release, nil
	}
	run := intsecaudit.SessionRun{Sessions: session, Tasks: session, Kind: "audit", RunID: "first", Log: slog.Default(), Now: time.Now, Deadline: time.Now().Add(time.Minute), Poll: time.Millisecond, Followup: func(string) string { return "reminder" }, RecordAttempt: guarded}
	_, failure := run.Run(ctx, "prompt")
	if failure != "the reminder attempt could not be recorded" || session.sends != 2 || maps.current.Data["run"] != "second" {
		t.Fatalf("failure %q, sends %d, conflicts %d, writer %v", failure, session.sends, maps.conflicts, maps.current.Data)
	}
}

func TestReminderReleaseConflict(t *testing.T) {
	for _, tc := range []struct {
		name    string
		refused bool
	}{{"accepted", false}, {"refused", true}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			maps := &versionedWriterMap{current: &v1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "writer", ResourceVersion: "1"}}}
			reserve, err := remoteReminderWriter(ctx, writerTestURL(t, maps), "first")
			if err != nil {
				t.Fatal(err)
			}
			var sentID string
			session := &reminderSession{refuseReminder: tc.refused, onReminder: func(id string) {
				sentID = id
				// A metadata update during dispatch invalidates the pending release.
				next := maps.current.DeepCopy()
				next.Annotations = map[string]string{"example.com/observed": "true"}
				if _, err := maps.Update(ctx, next, metav1.UpdateOptions{}); err != nil {
					t.Fatal(err)
				}
			}}
			run := intsecaudit.SessionRun{Sessions: session, Tasks: session, Kind: "audit", RunID: "first", Log: slog.Default(), Now: time.Now, Deadline: time.Now().Add(time.Minute), Poll: time.Millisecond, Followup: func(string) string { return "reminder" }, RecordAttempt: reserve}
			_, failure := run.Run(ctx, "prompt")
			wantFailure, wantPolls := "", 2
			if tc.refused {
				wantFailure, wantPolls = "the reminder reservation could not be released", 1
			}
			if failure != wantFailure || session.polls != wantPolls || session.sends != 2 || maps.current.Data["reserved"] != "true" || maps.current.Data["messageID"] != sentID {
				t.Fatalf("failure %q, polls %d, sends %d, conflicts %d, record %v", failure, session.polls, session.sends, maps.conflicts, maps.current.Data)
			}
		})
	}
}

func TestRemoteReminderWriterIsolatesClaims(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	maps := &versionedWriterMap{current: &v1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "writer", ResourceVersion: "1"}}}
	url := writerTestURL(t, maps)
	first, err := remoteReminderWriter(ctx, url, "first")
	if err != nil {
		t.Fatal(err)
	}
	release, err := first(ctx, "message")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := remoteReminderWriter(ctx, url, "intruder"); err == nil {
		t.Fatal("replaced outstanding reservation")
	}
	for _, path := range []string{"/release", "/reserve", "/configmaps/writer"} {
		resp, err := http.Post(url+path, "text/plain", strings.NewReader("message"))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode < 400 {
			t.Fatalf("unguarded operation %s", path)
		}
	}
	if err := release(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := remoteReminderWriter(ctx, url, "second"); err != nil {
		t.Fatal(err)
	}
	if _, err := first(ctx, "stale"); err == nil {
		t.Fatal("stale owner reserved a send")
	}
}
