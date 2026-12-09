package dispatch

import (
	"context"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/itsaplan"
	"github.com/jomcgi/homelab/projects/factory/connector/store"
)

type deadlineFixture struct {
	Itsaplan
	root     *itsaplan.Issue
	reads    int
	first    time.Time
	released bool
}

const requestBudget = 2 * time.Second

func (f *deadlineFixture) GetIssue(ctx context.Context, id int64) (*itsaplan.Issue, error) {
	if id == f.root.ID {
		return f.root, ctx.Err()
	}
	deadline, ok := ctx.Deadline()
	if !ok || !deadline.Equal(time.Now().Add(requestBudget)) || id != int64(102+f.reads) {
		return nil, fmt.Errorf("unexpected dependency %d or deadline %v at read %d", id, deadline, f.reads)
	}
	if f.reads == 0 {
		f.first = deadline
	}
	f.reads++
	time.Sleep(800 * time.Millisecond)
	return &itsaplan.Issue{ID: id, Identifier: fmt.Sprintf("HL-%d", id), ColumnID: 3, Links: []itsaplan.IssueLink{}}, ctx.Err()
}

func (*deadlineFixture) ProjectColumns(ctx context.Context, project string) ([]itsaplan.Column, error) {
	return []itsaplan.Column{{ID: 2, StateType: "started"}, {ID: 3, StateType: "completed"}}, ctx.Err()
}

func (*deadlineFixture) readAdmissionWithDeadline(_ context.Context, call context.Context, _ *store.Run, _, _ string, read func(context.Context) error) error {
	return read(call)
}

func (*deadlineFixture) postAdmission(ctx context.Context, _ *store.Run) (bool, error) {
	return false, ctx.Err()
}

func (f *deadlineFixture) releaseAdmission(ctx context.Context, _ *store.Run, _ map[int64]activationRelease) error {
	f.released = true
	return ctx.Err()
}

func TestTraversalRefreshesReadDeadlines(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &deadlineFixture{root: &itsaplan.Issue{ID: 101, Identifier: "HL-101", ColumnID: 2, Description: "Do it."}}
		for id := int64(102); id <= 104; id++ {
			f.root.Links = append(f.root.Links, itsaplan.IssueLink{Kind: "blocks", Direction: "inward", Issue: itsaplan.IssueRef{ID: id, Identifier: fmt.Sprintf("HL-%d", id), ColumnID: 3}})
		}
		cfg := Config{AdmissionReadTimeout: requestBudget, Bindings: []Binding{{Binding: store.Binding{ItsaplanProject: "HL"}, Agents: []string{"coder"}}}}
		poll := admissionPoll{&Engine{cfg: cfg, its: f}, f}
		run := &store.Run{ID: 1, IssueID: 101, IssueKey: "HL-101", AgentKey: "coder"}
		dispatches := 0
		err := poll.advance(t.Context(), run, func(ctx context.Context, r *store.Run) error {
			dispatches++
			if !f.released || r.AdmissionIssue != f.root || f.reads != 3 || !time.Now().After(f.first) {
				t.Fatal("dispatch preceded admission release or completion of the long traversal")
			}
			return ctx.Err()
		})
		if err != nil || dispatches != 1 {
			t.Fatalf("dispatches = %d, error = %v", dispatches, err)
		}
	})
}
