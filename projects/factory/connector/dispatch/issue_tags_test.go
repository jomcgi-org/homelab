package dispatch_test

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/github"
	"github.com/jomcgi/homelab/projects/factory/connector/itsaplan"
	"github.com/jomcgi/homelab/projects/factory/connector/store"
)

type fakeFieldWrite struct {
	issueID, fieldID int64
	value            string
}

type fakeLabelAdd struct {
	project string
	issueID int64
	labels  []int64
}

func (f *fakeItsaplan) SetIssueField(_ context.Context, issueID, fieldID int64, value string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.tagErr != nil {
		return f.tagErr
	}
	f.fieldWrites = append(f.fieldWrites, fakeFieldWrite{issueID, fieldID, value})
	return nil
}

func (f *fakeItsaplan) AddIssueLabels(_ context.Context, project string, issueID int64, labelIDs ...int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.tagErr != nil {
		return f.tagErr
	}
	f.labelAdds = append(f.labelAdds, fakeLabelAdd{project, issueID, labelIDs})
	if is := f.issues[issueID]; is != nil {
		is.LabelIDs = append(is.LabelIDs, labelIDs...)
	}
	return nil
}

func (f *fakeItsaplan) tagWrites() ([]fakeFieldWrite, []fakeLabelAdd) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeFieldWrite(nil), f.fieldWrites...), append([]fakeLabelAdd(nil), f.labelAdds...)
}

func (g *fakeGitHub) PullRequestFiles(_ context.Context, _ string, number int) ([]github.PullRequestFile, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.fileReads++
	if g.filesErr != nil {
		return nil, g.filesErr
	}
	return g.files[number], nil
}

func (g *fakeGitHub) FileReads() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.fileReads
}

// homeTags is HOME's Area group (Factory, Docs) beside an ungrouped label,
// and, when page is set, its Factory page field.
func homeTags(page bool) *itsaplan.Project {
	area := int64(7)
	p := &itsaplan.Project{
		LabelGroups: []itsaplan.LabelGroup{{ID: area, Name: "Area"}},
		Labels: []itsaplan.ProjectLabel{
			{ID: 10, Name: "Factory", GroupID: &area},
			{ID: 11, Name: "Docs", GroupID: &area},
			{ID: 12, Name: "Factory"},
			{ID: 13, Name: "deferred"},
		},
	}
	if page {
		p.CustomFields = []itsaplan.CustomField{{ID: 3, Name: "Notes", FieldType: "text"}, {ID: 4, Name: "Factory page", FieldType: "url"}}
	}
	return p
}

// mergeDelivered runs issue 101 (HL-7) through PR 1 to its merge. labels,
// when given, are the issue's labels as it merges.
func mergeDelivered(v *env, labels ...int64) {
	v.t.Helper()
	v.delivered()
	if labels != nil {
		v.its.mu.Lock()
		v.its.issues[101].LabelIDs = labels
		v.its.mu.Unlock()
	}
	v.gh.green("sha-1")
	v.poll()
	v.gh.merge(1, "merge-sha-1")
	v.poll()
}

func TestMergeSetsFactoryPageAndArea(t *testing.T) {
	v := newDeliveryEnv(t)
	v.its.deferredProject = homeTags(true)
	v.gh.files = map[int][]github.PullRequestFile{1: {
		{Path: "projects/factory/connector/dispatch/engine.go", Additions: 30, Deletions: 10},
		{Path: "docs/agents/reference.md", Additions: 25},
		{Path: "pnpm-lock.yaml", Additions: 900},
	}}
	mergeDelivered(v)
	if moves := v.its.Moves(); len(moves) != 1 || moves[0] != (fakeMove{101, 3}) {
		t.Fatalf("moves = %+v, want issue 101 to Done", moves)
	}
	fields, labels := v.its.tagWrites()
	if want := []fakeFieldWrite{{101, 4, "https://jomcgi.dev/factory/issues/HL-7"}}; !reflect.DeepEqual(fields, want) {
		t.Fatalf("field writes = %+v, want %+v", fields, want)
	}
	project := v.cfg.Bindings[0].ItsaplanProject
	if want := []fakeLabelAdd{{project, 101, []int64{10}}}; !reflect.DeepEqual(labels, want) {
		t.Fatalf("label adds = %+v, want %+v", labels, want)
	}
	if _, abandoned, lastErr := v.outbox(store.OutboxIssueTags); abandoned || lastErr != "" {
		t.Fatalf("tags item abandoned=%v lastErr=%q", abandoned, lastErr)
	}
	v.poll()
	if fields, labels := v.its.tagWrites(); len(fields) != 1 || len(labels) != 1 {
		t.Fatalf("tags written again: %+v %+v", fields, labels)
	}
}

func TestMergeKeepsAPersonsAreaAndSkipsAMissingField(t *testing.T) {
	v := newDeliveryEnv(t)
	v.its.deferredProject = homeTags(false)
	v.gh.files = map[int][]github.PullRequestFile{1: {{Path: "projects/factory/x.go", Additions: 5}}}
	mergeDelivered(v, 13, 11)
	if fields, labels := v.its.tagWrites(); len(fields) != 0 || len(labels) != 0 {
		t.Fatalf("tag writes = %+v %+v, want none", fields, labels)
	}
	if v.gh.FileReads() != 0 {
		t.Fatal("files listed for an issue that already has an area")
	}
	if _, abandoned, _ := v.outbox(store.OutboxIssueTags); abandoned {
		t.Fatal("tags item abandoned")
	}
}

func TestMergeWithoutAreaGroupWritesNothing(t *testing.T) {
	v := newDeliveryEnv(t)
	mergeDelivered(v)
	if fields, labels := v.its.tagWrites(); len(fields) != 0 || len(labels) != 0 || v.gh.FileReads() != 0 {
		t.Fatalf("tag writes = %+v %+v, file reads = %d", fields, labels, v.gh.FileReads())
	}
	if len(v.its.Moves()) != 1 {
		t.Fatalf("moves = %+v", v.its.Moves())
	}
}

func TestIssueTagFailureNeverHoldsDone(t *testing.T) {
	v := newDeliveryEnv(t)
	v.its.deferredProject = homeTags(true)
	v.its.tagErr = &itsaplan.HTTPError{Status: 503, Body: "unavailable"}
	v.gh.files = map[int][]github.PullRequestFile{1: {{Path: "docs/a.md", Deletions: 2}}}
	mergeDelivered(v)
	if moves := v.its.Moves(); len(moves) != 1 || moves[0] != (fakeMove{101, 3}) {
		t.Fatalf("moves = %+v, want issue 101 to Done despite the tag failure", moves)
	}
	if w := v.work(101); w.State != store.WorkDone {
		t.Fatalf("work item = %s, want done", w.State)
	}
	tries, abandoned, lastErr := v.outbox(store.OutboxIssueTags)
	if abandoned || tries == 0 || lastErr == "" {
		t.Fatalf("tags item tries=%d abandoned=%v lastErr=%q, want a retry", tries, abandoned, lastErr)
	}
	v.its.mu.Lock()
	v.its.tagErr = nil
	v.its.mu.Unlock()
	v.clk.Advance(10 * time.Minute)
	v.tick(v.e)
	fields, labels := v.its.tagWrites()
	if len(fields) != 1 || len(labels) != 1 || labels[0].labels[0] != 11 {
		t.Fatalf("after recovery: fields = %+v labels = %+v", fields, labels)
	}
}

func TestIssueTagRefusalIsAbandonedQuietly(t *testing.T) {
	v := newDeliveryEnv(t)
	v.its.deferredProject = homeTags(true)
	v.its.tagErr = &itsaplan.HTTPError{Status: 400, Body: "Invalid URL"}
	mergeDelivered(v)
	if _, abandoned, _ := v.outbox(store.OutboxIssueTags); !abandoned {
		t.Fatal("a 400 is retried")
	}
	if len(v.its.Moves()) != 1 {
		t.Fatalf("moves = %+v", v.its.Moves())
	}
	for _, c := range v.its.Comments() {
		if c.issueID == 101 && (strings.Contains(c.body, "Factory page") || strings.Contains(c.body, "Area")) {
			t.Fatalf("tag failure commented on the issue: %q", c.body)
		}
	}
}
