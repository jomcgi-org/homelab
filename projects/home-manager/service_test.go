package homemanager

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/internal/pgtest"
)

var usePgtest bool

func TestMain(m *testing.M) {
	if os.Getenv("HOME_MANAGER_TEST_DATABASE_URL") == "" && os.Getenv("TEST_SRCDIR") != "" {
		usePgtest = true
		os.Exit(pgtest.Main(m))
	}
	os.Exit(m.Run())
}

var joe = Actor{Sub: "sub-joe", Name: "Joe"}

// testNow is a Friday morning in London.
var testNow = time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)

func newTestService(store Store) *Service {
	s := NewService(store)
	s.clock = func() time.Time { return testNow }
	return s
}

func must[T any](t *testing.T) func(T, error) T {
	return func(v T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func wantStatus(t *testing.T, err error, status int) {
	t.Helper()
	if e, ok := err.(*Error); !ok || e.Status != status {
		t.Fatalf("error = %v, want status %d", err, status)
	}
}

func decodePatch(t *testing.T, raw string) TaskPatch {
	t.Helper()
	var p TaskPatch
	if err := strictJSON([]byte(raw), &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func create(t *testing.T, s *Service, actor Actor, raw string) Change {
	t.Helper()
	return must[[]Change](t)(s.CreateTasks(t.Context(), actor, []NewTask{{Patch: decodePatch(t, raw)}}))[0]
}

func taskOf(t *testing.T, s *Service, id string) TaskView {
	t.Helper()
	return must[TaskView](t)(s.View(t.Context(), id))
}

func sameJSON(t *testing.T, got, want any) {
	t.Helper()
	g, _ := json.Marshal(got)
	w, _ := json.Marshal(want)
	if string(g) != string(w) {
		t.Fatalf("got  %s\nwant %s", g, w)
	}
}

// TestStores runs each case on the store of the unit tests and, when
// HOME_MANAGER_TEST_DATABASE_URL names an empty scratch database, on PostgreSQL.
func TestStores(t *testing.T) {
	cases := map[string]func(*testing.T, *Service){
		"patch keeps, sets and clears fields": testPatch,
		"blockers must exist and not loop":    testBlockers,
		"a recurring task gets a next one":    testRecurrence,
		"undo restores a task":                testUndo,
		"undo of a delete restores links":     testUndoDelete,
		"undo refuses newer changes":          testUndoConflict,
		"a batch is undone as a whole":        testUndoBatch,
		"a completion can carry edits":        testCompleteWithEdits,
		"reopening takes back the next one":   testReopen,
		"a used next one stops a reopening":   testReopenConflict,
		"a deleted next one keeps its link":   testSpawnedLink,
		"undo keeps newer dependencies":       testUndoCompletionWithDependent,
		"undo refuses an invalid task":        testUndoInvalid,
		"undo cannot bring a task back":       testUndoCreateOfAbsent,
		"areas":                               testAreas,
		"calendar links":                      testCalendarTokens,
		"chat thread":                         testChatThread,
		"a failed create leaves nothing":      testAtomicCreate,
	}
	for name, run := range cases {
		t.Run("memory/"+name, func(t *testing.T) { run(t, newTestService(newMemStore())) })
	}
	dsn := os.Getenv("HOME_MANAGER_TEST_DATABASE_URL")
	if dsn == "" && !usePgtest {
		t.Log("HOME_MANAGER_TEST_DATABASE_URL is not set and @postgres_test is unavailable: PostgreSQL did not run")
		return
	}
	for name, run := range cases {
		t.Run("postgres/"+name, func(t *testing.T) {
			caseDSN := dsn
			if usePgtest {
				caseDSN = pgtest.UnmigratedDB(t)
			}
			store := must[*pgStore](t)(OpenPostgres(t.Context(), caseDSN))
			defer store.Close()
			if !usePgtest {
				if _, err := store.pool.Exec(t.Context(), "drop schema if exists home cascade"); err != nil {
					t.Fatal(err)
				}
			}
			for range 2 { // the second run changes nothing
				if err := store.Migrate(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			run(t, newTestService(store))
		})
	}
}

func testPatch(t *testing.T, s *Service) {
	ctx := t.Context()
	area := must[[]Area](t)(s.Areas(ctx))[0]
	c := create(t, s, joe, fmt.Sprintf(`{"title":"  Paint  the hall ","areaId":%q,"costMinPence":5000,"costMaxPence":9050,
		"effortMinutes":240,"dueDate":"2027-02-01","remindAt":"2027-01-30T09:00:00+01:00","description":"Two coats"}`, area.ID))
	got := taskOf(t, s, c.Task.ID)
	if got.Title != "Paint the hall" || got.Status != "todo" || got.AreaName != area.Name || *got.DueDate != "2027-02-01" ||
		got.RemindAt.Format(time.RFC3339) != "2027-01-30T08:00:00Z" {
		t.Fatalf("created %+v", got)
	}
	u := must[Change](t)(s.UpdateTask(ctx, joe, c.Task.ID, decodePatch(t, `{"dueDate":null,"urgency":4}`)))
	if u.Task.DueDate != nil || u.Task.Urgency != 4 || *u.Task.EffortMinutes != 240 {
		t.Fatalf("updated %+v", u.Task)
	}
	if u.Summary != "Changed “Paint the hall”: urgency, due date" {
		t.Fatalf("summary %q", u.Summary)
	}
	same := must[Change](t)(s.UpdateTask(ctx, joe, c.Task.ID, decodePatch(t, `{"urgency":4}`)))
	if same.ActivityID != "" {
		t.Fatal("a change of nothing must not be logged")
	}
	for _, bad := range []string{
		`{"title":" "}`, `{"title":null}`, `{"status":"later"}`, `{"urgency":5}`, `{"impact":0}`, `{"effortMinutes":-1}`,
		`{"costMinPence":10000}`, `{"dueDate":"2027-02-30"}`, `{"recurrenceDays":0}`, `{"areaId":"x"}`,
		`{"areaId":"00000000-0000-4000-8000-000000000000"}`, `{"costMaxPence":2000000000}`,
	} {
		_, err := s.UpdateTask(ctx, joe, c.Task.ID, decodePatch(t, bad))
		if e, ok := err.(*Error); !ok || e.Status != 400 {
			t.Errorf("%s: error = %v, want status 400", bad, err)
		}
	}
	_, err := s.UpdateTask(ctx, joe, newID(), TaskPatch{})
	wantStatus(t, err, 404)
}

func testBlockers(t *testing.T, s *Service) {
	a := create(t, s, joe, `{"title":"a"}`).Task
	b := create(t, s, joe, fmt.Sprintf(`{"title":"b","blockedById":%q}`, a.ID)).Task
	if v := taskOf(t, s, b.ID); !v.Blocked || v.BlockedByTitle != "a" {
		t.Fatalf("b = %+v", v)
	}
	for _, blocker := range []string{a.ID, b.ID} {
		_, err := s.UpdateTask(t.Context(), joe, a.ID, TaskPatch{BlockedByID: some(blocker)})
		wantStatus(t, err, 400)
	}
	must[Change](t)(s.CompleteTask(t.Context(), joe, a.ID, TaskPatch{}))
	if taskOf(t, s, b.ID).Blocked {
		t.Fatal("a done task must not block")
	}
}

func testRecurrence(t *testing.T, s *Service) {
	ctx := t.Context()
	for _, c := range []struct {
		name, task, due, target, remind string
	}{
		{"on time", `"dueDate":"2027-01-01","targetDate":"2026-12-31","remindAt":"2026-12-31T09:00:00Z"`, "2027-01-08", "2027-01-07", "2027-01-07T09:00:00Z"},
		{"early", `"dueDate":"2027-01-05"`, "2027-01-12", "", ""},
		{"three periods late", `"dueDate":"2026-12-10"`, "2027-01-07", "", ""},
		{"no dates", `"urgency":2`, "2027-01-08", "", ""},
	} {
		first := create(t, s, joe, `{"title":"Bins","recurrenceDays":7,"actualCostPence":5,`+c.task+`}`).Task
		done := must[Change](t)(s.CompleteTask(ctx, joe, first.ID, TaskPatch{}))
		n := done.Next
		if n == nil || n.Status != "todo" || n.CompletedAt != nil || n.ActualCostPence != nil || done.Task.CompletedAt == nil {
			t.Fatalf("%s: next = %+v", c.name, n)
		}
		target, remind := "", ""
		if n.TargetDate != nil {
			target = *n.TargetDate
		}
		if n.RemindAt != nil {
			remind = n.RemindAt.Format(time.RFC3339)
		}
		if *n.DueDate != c.due || target != c.target || remind != c.remind {
			t.Errorf("%s: due %s, target %s, remind %s", c.name, *n.DueDate, target, remind)
		}
		again := must[Change](t)(s.CompleteTask(ctx, joe, first.ID, TaskPatch{}))
		if again.Next != nil || again.ActivityID != "" {
			t.Errorf("%s: a second completion must do nothing", c.name)
		}
	}
	// The clock change: 09:00 in London stays 09:00 in London.
	spring := create(t, s, joe, `{"title":"Boiler","recurrenceDays":90,"remindAt":"2027-01-10T09:00:00Z"}`).Task
	next := must[Change](t)(s.UpdateTask(ctx, joe, spring.ID, TaskPatch{Status: some("done")})).Next
	if got := next.RemindAt.Format(time.RFC3339); got != "2027-04-10T08:00:00Z" {
		t.Fatalf("remindAt = %s", got)
	}
}

func testUndo(t *testing.T, s *Service) {
	ctx := t.Context()
	c := create(t, s, joe, `{"title":"Gutters","recurrenceDays":180,"dueDate":"2027-01-03"}`)
	original := taskOf(t, s, c.Task.ID)
	done := must[Change](t)(s.CompleteTask(ctx, joe, c.Task.ID, TaskPatch{ActualCostPence: some(4500)}))
	if err := s.Undo(ctx, joe, done.ActivityID); err != nil {
		t.Fatal(err)
	}
	sameJSON(t, taskOf(t, s, c.Task.ID), original)
	if views, _, _ := s.Views(ctx); len(views) != 1 {
		t.Fatalf("the next occurrence is still there: %d tasks", len(views))
	}
	wantStatus(t, s.Undo(ctx, joe, done.ActivityID), 409)
	wantStatus(t, s.Undo(ctx, joe, newID()), 404)

	log := must[[]Activity](t)(s.Activities(ctx, 10))
	if len(log) != 3 || log[0].Action != "undo" || log[0].undoable() || log[1].UndoneAt == nil {
		t.Fatalf("log = %+v", log)
	}
	wantStatus(t, s.Undo(ctx, joe, log[0].ID), 409)
	if err := s.Undo(ctx, joe, c.ActivityID); err != nil {
		t.Fatal(err)
	}
	if views, _, _ := s.Views(ctx); len(views) != 0 {
		t.Fatal("undo of a create must delete the task")
	}
}

func testUndoDelete(t *testing.T, s *Service) {
	ctx := t.Context()
	area := must[[]Area](t)(s.Areas(ctx))[1]
	a := create(t, s, joe, fmt.Sprintf(`{"title":"a","areaId":%q}`, area.ID)).Task
	b := create(t, s, joe, fmt.Sprintf(`{"title":"b","blockedById":%q}`, a.ID)).Task
	deleted := must[Change](t)(s.DeleteTask(ctx, joe, a.ID))
	if taskOf(t, s, b.ID).BlockedByID != nil {
		t.Fatal("b must be free")
	}
	areaGone := must[string](t)(s.DeleteArea(ctx, joe, area.ID))
	if err := s.Undo(ctx, joe, deleted.ActivityID); err != nil {
		t.Fatal(err)
	}
	if v := taskOf(t, s, a.ID); v.AreaID != nil {
		t.Fatal("the area of a is gone")
	}
	if v := taskOf(t, s, b.ID); v.BlockedByID == nil || *v.BlockedByID != a.ID {
		t.Fatal("b must wait for a again")
	}
	must[Change](t)(s.UpdateTask(ctx, joe, b.ID, TaskPatch{BlockedByID: Opt[string]{Set: true}}))
	if err := s.Undo(ctx, joe, areaGone); err != nil {
		t.Fatal(err)
	}
	if got := must[[]Area](t)(s.Areas(ctx))[1]; got.ID != area.ID {
		t.Fatalf("area = %+v", got)
	}

	c := create(t, s, joe, fmt.Sprintf(`{"title":"c","areaId":%q}`, area.ID)).Task
	areaGone = must[string](t)(s.DeleteArea(ctx, joe, area.ID))
	if taskOf(t, s, c.ID).AreaID != nil {
		t.Fatal("c must have no area")
	}
	if err := s.Undo(ctx, joe, areaGone); err != nil {
		t.Fatal(err)
	}
	if v := taskOf(t, s, c.ID); v.AreaName != area.Name {
		t.Fatal("c must have its area again")
	}
}

func testUndoConflict(t *testing.T, s *Service) {
	ctx := t.Context()
	c := create(t, s, joe, `{"title":"Shelf","urgency":1}`)
	up := must[Change](t)(s.UpdateTask(ctx, joe, c.Task.ID, TaskPatch{Urgency: some(3)}))
	must[Change](t)(s.UpdateTask(ctx, joe, c.Task.ID, TaskPatch{Owner: some("anna")}))
	if err := s.Undo(ctx, joe, up.ActivityID); err != nil {
		t.Fatal(err)
	}
	if v := taskOf(t, s, c.Task.ID); v.Urgency != 1 || v.Owner != "anna" {
		t.Fatalf("undo must keep the other change: %+v", v.Task)
	}
	up = must[Change](t)(s.UpdateTask(ctx, joe, c.Task.ID, TaskPatch{Urgency: some(3)}))
	must[Change](t)(s.UpdateTask(ctx, joe, c.Task.ID, TaskPatch{Urgency: some(4)}))
	wantStatus(t, s.Undo(ctx, joe, up.ActivityID), 409)
	wantStatus(t, s.Undo(ctx, joe, c.ActivityID), 409)

	r := create(t, s, joe, `{"title":"Bins","recurrenceDays":7}`)
	done := must[Change](t)(s.CompleteTask(ctx, joe, r.Task.ID, TaskPatch{}))
	s.clock = func() time.Time { return testNow.Add(time.Minute) }
	must[Change](t)(s.UpdateTask(ctx, joe, done.Next.ID, TaskPatch{Urgency: some(4)}))
	wantStatus(t, s.Undo(ctx, joe, done.ActivityID), 409)
	if taskOf(t, s, r.Task.ID).Status != "done" {
		t.Fatal("a refused undo must change nothing")
	}
}

func testUndoBatch(t *testing.T, s *Service) {
	ctx := t.Context()
	claude := Actor{Sub: "sub-joe", Name: "Claude (for Joe)", BatchID: newID()}
	kept := create(t, s, joe, `{"title":"kept","dueDate":"2027-01-09","recurrenceDays":7}`)
	before := taskOf(t, s, kept.Task.ID)
	area, _, _, err := s.CreateArea(ctx, claude, "Loft")
	if err != nil {
		t.Fatal(err)
	}
	zero := 0
	changes := must[[]Change](t)(s.CreateTasks(ctx, claude, []NewTask{
		{Patch: TaskPatch{Title: some("one"), AreaID: some(area.ID)}},
		{Patch: TaskPatch{Title: some("two")}, BlockedByIndex: &zero},
	}))
	must[Change](t)(s.UpdateTask(ctx, claude, kept.Task.ID, TaskPatch{Title: some("renamed"), AreaID: some(area.ID)}))
	must[Change](t)(s.UpdateTask(ctx, claude, kept.Task.ID, TaskPatch{Title: some("renamed twice")}))
	must[Change](t)(s.CompleteTask(ctx, claude, kept.Task.ID, TaskPatch{}))
	must[Change](t)(s.DeleteTask(ctx, claude, changes[0].Task.ID))
	if err := s.UndoBatch(ctx, joe, claude.BatchID); err != nil {
		t.Fatal(err)
	}
	views, areas, _ := s.Views(ctx)
	if len(views) != 1 || len(areas) != 8 {
		t.Fatalf("%d tasks and %d areas are left", len(views), len(areas))
	}
	sameJSON(t, views[0], before)
	wantStatus(t, s.UndoBatch(ctx, joe, claude.BatchID), 409)
	wantStatus(t, s.UndoBatch(ctx, joe, newID()), 404)
}

func testCompleteWithEdits(t *testing.T, s *Service) {
	ctx := t.Context()
	c := create(t, s, joe, `{"title":"Bins","recurrenceDays":7,"dueDate":"2027-01-01"}`)
	before := taskOf(t, s, c.Task.ID)
	for _, bad := range []string{`{"title":" "}`, `{"costMinPence":2,"costMaxPence":1}`, `{"status":"todo"}`, `{"status":null}`} {
		_, err := s.CompleteTask(ctx, joe, c.Task.ID, decodePatch(t, bad))
		wantStatus(t, err, 400)
	}
	sameJSON(t, taskOf(t, s, c.Task.ID), before)

	done := must[Change](t)(s.CompleteTask(ctx, joe, c.Task.ID,
		decodePatch(t, `{"title":"Bins and glass","actualCostPence":250,"recurrenceDays":14,"status":"done"}`)))
	got := taskOf(t, s, c.Task.ID)
	if got.Title != "Bins and glass" || *got.ActualCostPence != 250 || got.Status != "done" || got.CompletedAt == nil {
		t.Fatalf("completed = %+v", got.Task)
	}
	next := taskOf(t, s, done.Next.ID)
	if next.Title != "Bins and glass" || *next.DueDate != "2027-01-15" || next.ActualCostPence != nil || next.SpawnedTaskID != nil {
		t.Fatalf("next = %+v", next.Task)
	}
	if log := must[[]Activity](t)(s.Activities(ctx, 10)); len(log) != 2 {
		t.Fatalf("%d log entries, want one for the whole change", len(log)-1)
	}
	// Somebody else completed it first: the edits stay, and nothing is added.
	late := must[Change](t)(s.CompleteTask(ctx, joe, c.Task.ID, decodePatch(t, `{"description":"Both bins"}`)))
	if late.Next != nil || late.Task.Description != "Both bins" {
		t.Fatalf("late = %+v", late)
	}
	if err := s.Undo(ctx, joe, late.ActivityID); err != nil {
		t.Fatal(err)
	}
	if err := s.Undo(ctx, joe, done.ActivityID); err != nil {
		t.Fatal(err)
	}
	sameJSON(t, taskOf(t, s, c.Task.ID), before)
}

func testReopen(t *testing.T, s *Service) {
	ctx := t.Context()
	reopen := TaskPatch{Status: some(statusTodo)}
	size := func(want int) {
		t.Helper()
		if views, _, _ := s.Views(ctx); len(views) != want {
			t.Fatalf("%d tasks, want %d", len(views), want)
		}
	}
	a := create(t, s, joe, `{"title":"Bins","recurrenceDays":7,"dueDate":"2027-01-01"}`).Task
	first := must[Change](t)(s.CompleteTask(ctx, joe, a.ID, TaskPatch{}))
	if got := taskOf(t, s, a.ID).SpawnedTaskID; got == nil || *got != first.Next.ID {
		t.Fatalf("spawned = %v, want %s", got, first.Next.ID)
	}
	opened := must[Change](t)(s.UpdateTask(ctx, joe, a.ID, reopen))
	if opened.Task.SpawnedTaskID != nil || opened.Task.CompletedAt != nil {
		t.Fatalf("reopened = %+v", opened.Task)
	}
	size(1)
	again := must[Change](t)(s.CompleteTask(ctx, joe, a.ID, TaskPatch{}))
	size(2)
	if err := s.Undo(ctx, joe, again.ActivityID); err != nil {
		t.Fatal(err)
	}
	size(1)

	// The undo of a reopening brings the next one back, with its link.
	if err := s.Undo(ctx, joe, opened.ActivityID); err != nil {
		t.Fatal(err)
	}
	size(2)
	sameJSON(t, taskOf(t, s, first.Next.ID).Task, first.Next)
	sameJSON(t, taskOf(t, s, a.ID).Task, first.Task)

	// A done task that goes through the archive still has its next one.
	must[Change](t)(s.UpdateTask(ctx, joe, a.ID, TaskPatch{Status: some(statusArchived)}))
	size(2)
	must[Change](t)(s.UpdateTask(ctx, joe, a.ID, reopen))
	size(1)

	// A next one that is gone does not stop a reopening.
	done := must[Change](t)(s.CompleteTask(ctx, joe, a.ID, TaskPatch{}))
	must[Change](t)(s.DeleteTask(ctx, joe, done.Next.ID))
	if taskOf(t, s, a.ID).SpawnedTaskID != nil {
		t.Fatal("the link must go with the task")
	}
	must[Change](t)(s.UpdateTask(ctx, joe, a.ID, reopen))
	size(1)
}

func testReopenConflict(t *testing.T, s *Service) {
	ctx := t.Context()
	now := testNow
	s.clock = func() time.Time { now = now.Add(time.Second); return now }
	for name, use := range map[string]func(next Task){
		"edited":    func(next Task) { must[Change](t)(s.UpdateTask(ctx, joe, next.ID, TaskPatch{Urgency: some(4)})) },
		"completed": func(next Task) { must[Change](t)(s.CompleteTask(ctx, joe, next.ID, TaskPatch{})) },
		"waited for": func(next Task) {
			create(t, s, joe, fmt.Sprintf(`{"title":"Wash the bins","blockedById":%q}`, next.ID))
		},
	} {
		a := create(t, s, joe, `{"title":"Bins","recurrenceDays":7}`).Task
		done := must[Change](t)(s.CompleteTask(ctx, joe, a.ID, TaskPatch{}))
		use(*done.Next)
		before, _, _ := s.Views(ctx)
		_, err := s.UpdateTask(ctx, joe, a.ID, TaskPatch{Status: some(statusTodo)})
		if e, ok := err.(*Error); !ok || e.Status != 409 || !strings.Contains(e.Message, "the next “Bins”") {
			t.Errorf("%s: error = %v, want a conflict that names the next one", name, err)
		}
		after, _, _ := s.Views(ctx)
		sameJSON(t, after, before)
	}
}

func testSpawnedLink(t *testing.T, s *Service) {
	ctx := t.Context()
	a := create(t, s, joe, `{"title":"Bins","recurrenceDays":7}`).Task
	done := must[Change](t)(s.CompleteTask(ctx, joe, a.ID, TaskPatch{}))
	for _, id := range []string{a.ID, done.Next.ID} { // either end of the link
		deleted := must[Change](t)(s.DeleteTask(ctx, joe, id))
		if err := s.Undo(ctx, joe, deleted.ActivityID); err != nil {
			t.Fatal(err)
		}
		if got := taskOf(t, s, a.ID).SpawnedTaskID; got == nil || *got != done.Next.ID {
			t.Fatalf("spawned = %v, want %s", got, done.Next.ID)
		}
	}
	// The undo of a completion does not need the next one.
	must[Change](t)(s.DeleteTask(ctx, joe, done.Next.ID))
	if err := s.Undo(ctx, joe, done.ActivityID); err != nil {
		t.Fatal(err)
	}
	if v := taskOf(t, s, a.ID); v.Status != statusTodo || v.SpawnedTaskID != nil {
		t.Fatalf("a = %+v", v.Task)
	}
}

func testUndoCompletionWithDependent(t *testing.T, s *Service) {
	ctx := t.Context()
	a := create(t, s, joe, `{"title":"Bins","recurrenceDays":7}`).Task
	done := must[Change](t)(s.CompleteTask(ctx, joe, a.ID, TaskPatch{}))
	waiting := create(t, s, joe, fmt.Sprintf(`{"title":"Wash the bins","blockedById":%q}`, done.Next.ID)).Task
	wantStatus(t, s.Undo(ctx, joe, done.ActivityID), 409)
	if v := taskOf(t, s, waiting.ID); v.BlockedByID == nil || *v.BlockedByID != done.Next.ID {
		t.Fatalf("the blocker is gone: %+v", v.Task)
	}
	if taskOf(t, s, a.ID).Status != statusDone {
		t.Fatal("a refused undo must change nothing")
	}
	must[Change](t)(s.UpdateTask(ctx, joe, waiting.ID, TaskPatch{BlockedByID: Opt[string]{Set: true}}))
	if err := s.Undo(ctx, joe, done.ActivityID); err != nil {
		t.Fatal(err)
	}
}

func testUndoInvalid(t *testing.T, s *Service) {
	ctx := t.Context()
	c := create(t, s, joe, `{"title":"Shelf","costMinPence":1000,"costMaxPence":2000}`).Task
	higher := must[Change](t)(s.UpdateTask(ctx, joe, c.ID, TaskPatch{CostMaxPence: some(9000)}))
	must[Change](t)(s.UpdateTask(ctx, joe, c.ID, TaskPatch{CostMinPence: some(5000)}))
	wantStatus(t, s.Undo(ctx, joe, higher.ActivityID), 409)
	if v := taskOf(t, s, c.ID); *v.CostMinPence != 5000 || *v.CostMaxPence != 9000 {
		t.Fatalf("a refused undo must change nothing: %+v", v.Task)
	}
	// The store is the second line of defence.
	bad := c
	bad.CostMinPence, bad.CostMaxPence = some(2).Value, some(1).Value
	if err := s.store.Write(ctx, func(tx Tx) error { return tx.PutTask(ctx, bad) }); err == nil {
		t.Fatal("the store must refuse a cost range that is upside down")
	}
}

func testUndoCreateOfAbsent(t *testing.T, s *Service) {
	ctx := t.Context()
	claude := Actor{Sub: "sub-joe", Name: "Claude (for Joe)", BatchID: newID()}
	made := create(t, s, claude, `{"title":"Shelf"}`)
	gone := must[Change](t)(s.DeleteTask(ctx, claude, made.Task.ID))
	wantStatus(t, s.Undo(ctx, joe, made.ActivityID), 409)
	if err := s.UndoBatch(ctx, joe, claude.BatchID); err != nil {
		t.Fatal(err)
	}
	if views, _, _ := s.Views(ctx); len(views) != 0 {
		t.Fatalf("the task came back: %+v", views[0].Task)
	}
	wantStatus(t, s.Undo(ctx, joe, gone.ActivityID), 409)

	area, createID, _, err := s.CreateArea(ctx, joe, "Loft")
	if err != nil {
		t.Fatal(err)
	}
	deleteID := must[string](t)(s.DeleteArea(ctx, joe, area.ID))
	wantStatus(t, s.Undo(ctx, joe, createID), 409)
	for _, id := range []string{deleteID, createID} {
		if err := s.Undo(ctx, joe, id); err != nil {
			t.Fatal(err)
		}
	}
	if areas := must[[]Area](t)(s.Areas(ctx)); len(areas) != 8 {
		t.Fatalf("%d areas", len(areas))
	}
}

func testAreas(t *testing.T, s *Service) {
	ctx := t.Context()
	areas := must[[]Area](t)(s.Areas(ctx))
	if len(areas) != 8 || areas[0].Name != "Kitchen" || areas[7].Name != "Maintenance" {
		t.Fatalf("starter areas = %+v", areas)
	}
	_, _, _, err := s.CreateArea(ctx, joe, " kitchen ")
	wantStatus(t, err, 409)
	_, _, err = s.UpdateArea(ctx, joe, newID(), AreaPatch{})
	wantStatus(t, err, 404)
	area, undoID, err := updateArea(ctx, s, areas[2].ID, "Lounge")
	if err != nil || area.Name != "Lounge" {
		t.Fatal(area, err)
	}
	if err := s.Undo(ctx, joe, undoID); err != nil {
		t.Fatal(err)
	}
	if got := must[[]Area](t)(s.Areas(ctx))[2].Name; got != "Living Room" {
		t.Fatalf("name = %q", got)
	}
	loft, createID, _, err := s.CreateArea(ctx, joe, "Loft")
	if err != nil || loft.SortOrder != 9 {
		t.Fatal(loft, err)
	}
	create(t, s, joe, fmt.Sprintf(`{"title":"Insulate","areaId":%q}`, loft.ID))
	wantStatus(t, s.Undo(ctx, joe, createID), 409)
}

func updateArea(ctx context.Context, s *Service, id, name string) (Area, string, error) {
	return s.UpdateArea(ctx, joe, id, AreaPatch{Name: &name})
}

func testCalendarTokens(t *testing.T, s *Service) {
	ctx := t.Context()
	token, secret, err := s.MintCalendarToken(ctx, joe, "Anna's phone")
	if err != nil || len(secret) != 43 {
		t.Fatal(secret, err)
	}
	if token.Hash == secret || len(token.Hash) != 64 {
		t.Fatal("the store must get a SHA-256 hash only")
	}
	if !must[bool](t)(s.CalendarTokenActive(ctx, secret)) || must[bool](t)(s.CalendarTokenActive(ctx, token.Hash)) {
		t.Fatal("only the secret opens the feed")
	}
	if got := must[[]CalendarToken](t)(s.CalendarTokens(ctx)); len(got) != 1 || got[0].Label != "Anna's phone" {
		t.Fatalf("tokens = %+v", got)
	}
	if err := s.RevokeCalendarToken(ctx, token.ID); err != nil {
		t.Fatal(err)
	}
	if must[bool](t)(s.CalendarTokenActive(ctx, secret)) {
		t.Fatal("a revoked link must not work")
	}
	wantStatus(t, s.RevokeCalendarToken(ctx, token.ID), 404)
}

func testChatThread(t *testing.T, s *Service) {
	ctx := t.Context()
	if got := must[[]ChatView](t)(s.Chat(ctx, 10)); len(got) != 0 {
		t.Fatal("the first thread is empty")
	}
	batch := Actor{Sub: "s", Name: "Claude (for Joe)", BatchID: newID()}
	create(t, s, batch, `{"title":"x"}`)
	threadID, history, err := s.startTurn(ctx, 10)
	if err != nil || len(history) != 0 {
		t.Fatal(history, err)
	}
	err = s.saveTurn(ctx, threadID, ChatMessage{Role: "user", AuthorName: "Joe", Content: "add x"},
		ChatMessage{
			Role: "assistant", AuthorName: "Claude", Content: "ok", BatchID: &batch.BatchID,
			ToolCalls: []ToolOutcome{{Name: "create_tasks", OK: true, Changes: []string{"Added x"}}},
		})
	if err != nil {
		t.Fatal(err)
	}
	got := must[[]ChatView](t)(s.Chat(ctx, 10))
	if len(got) != 2 || got[0].Role != "user" || got[0].CanUndo || !got[1].CanUndo || got[1].ToolCalls[0].Changes[0] != "Added x" {
		t.Fatalf("chat = %+v", got)
	}
	if got := must[[]ChatView](t)(s.Chat(ctx, 1)); len(got) != 1 || got[0].Role != "assistant" {
		t.Fatalf("the limit must keep the newest: %+v", got)
	}
	if err := s.UndoBatch(ctx, joe, batch.BatchID); err != nil {
		t.Fatal(err)
	}
	if must[[]ChatView](t)(s.Chat(ctx, 10))[1].CanUndo {
		t.Fatal("an undone batch has no undo")
	}
	if err := s.NewThread(ctx); err != nil {
		t.Fatal(err)
	}
	if got := must[[]ChatView](t)(s.Chat(ctx, 10)); len(got) != 0 {
		t.Fatal("a new thread is empty")
	}
	// A turn that started before the reset still answers in its own thread.
	if err := s.saveTurn(ctx, threadID, ChatMessage{Role: "assistant", AuthorName: "Claude", Content: "late"}); err != nil {
		t.Fatal(err)
	}
	if got := must[[]ChatView](t)(s.Chat(ctx, 10)); len(got) != 0 {
		t.Fatalf("the new thread got an old answer: %+v", got)
	}
}

func testAtomicCreate(t *testing.T, s *Service) {
	_, err := s.CreateTasks(t.Context(), joe, []NewTask{{Patch: TaskPatch{Title: some("good")}}, {}})
	wantStatus(t, err, 400)
	if views, _, _ := s.Views(t.Context()); len(views) != 0 {
		t.Fatal("the first task must not stay")
	}
	if log := must[[]Activity](t)(s.Activities(t.Context(), 5)); len(log) != 0 {
		t.Fatal("the log must be empty")
	}
}

func TestPriority(t *testing.T) {
	task := Task{Status: "todo", Urgency: 4, Impact: 3, EffortMinutes: ptr(30), DueDate: ptr("2026-12-30")}
	score, reasons := priority(task, false, "2027-01-01")
	sum := 0
	for _, r := range reasons {
		sum += r.Points
	}
	if score != 100 || sum != 100 {
		t.Fatalf("the highest score = %d, sum of reasons = %d", score, sum)
	}
	if low, _ := priority(Task{Status: "waiting", Urgency: 1, Impact: 1}, true, "2027-01-01"); low != 0 {
		t.Fatalf("the lowest score = %d", low)
	}
}

func TestRemindersAndSummary(t *testing.T) {
	s := newTestService(newMemStore())
	for title, fields := range map[string]string{
		"late":           `"dueDate":"2026-12-30","costMinPence":1000,"costMaxPence":3000,"effortMinutes":30`,
		"late, snoozed":  `"dueDate":"2026-12-30","remindAt":"2027-01-04T09:00:00Z"`,
		"today":          `"dueDate":"2027-01-01"`,
		"reminder fired": `"dueDate":"2027-03-01","remindAt":"2026-12-31T09:00:00Z"`,
		"wish is past":   `"targetDate":"2026-12-01"`,
		"this week":      `"dueDate":"2027-01-08"`,
		"later":          `"dueDate":"2027-01-09"`,
		"urgent, no day": `"urgency":4`,
		"calm, no day":   `"urgency":2`,
		"done":           `"dueDate":"2026-12-30","status":"done","actualCostPence":700,"costMaxPence":500`,
		"archived":       `"dueDate":"2026-12-30","status":"archived","costMaxPence":99999`,
	} {
		create(t, s, joe, fmt.Sprintf(`{"title":%q,%s}`, title, fields))
	}
	r := must[Reminders](t)(s.Reminders(t.Context()))
	for name, c := range map[string]struct {
		got  []TaskView
		want string
	}{
		"overdue":    {r.Overdue, "late"},
		"today":      {r.Today, "reminder fired|today|wish is past"},
		"this week":  {r.ThisWeek, "late, snoozed|this week"},
		"upcoming":   {r.Upcoming, "later"},
		"unplanned":  {r.UnscheduledUrgent, "urgent, no day"},
		"no section": {nil, ""},
	} {
		titles := map[string]bool{}
		for _, v := range c.got {
			titles[v.Title] = true
		}
		for title := range strings.SplitSeq(c.want, "|") {
			if title != "" && !titles[title] {
				t.Errorf("%s has no %q", name, title)
			}
			delete(titles, title)
		}
		if len(titles) > 0 {
			t.Errorf("%s also has %v", name, titles)
		}
	}
	sum := must[Summary](t)(s.Summary(t.Context()))
	if sum.Counts != (Counts{Open: 9, Overdue: 2, Snoozed: 1, DueThisWeek: 2, Urgent: 1, DoneThisWeek: 1}) {
		t.Errorf("counts = %+v", sum.Counts)
	}
	if sum.Totals != (Totals{EffortMinutes: 30, CostMinPence: 1000, CostMaxPence: 3000, ActualCostPence: 700, EstimatePence: 2500}) {
		t.Errorf("totals = %+v", sum.Totals)
	}
	if len(sum.ByMode) != 4 || sum.ByMode[0].Open != 9 || sum.ByArea[len(sum.ByArea)-1].Name != "No area" {
		t.Errorf("groups = %+v, %+v", sum.ByMode, sum.ByArea)
	}
}
