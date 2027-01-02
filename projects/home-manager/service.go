package homemanager

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	actionCreate   = "create"
	actionUpdate   = "update"
	actionComplete = "complete"
	actionSnooze   = "snooze"
	actionDelete   = "delete"
	actionUndo     = "undo"

	entityTask = "task"
	entityArea = "area"

	settingThread = "chat_thread_id"

	maxCalendarTokens = 20
)

// Service owns the rules. It writes each change and its log entry in one
// transaction.
type Service struct {
	store Store
	loc   *time.Location
	clock func() time.Time

	mu    sync.Mutex
	stamp time.Time
}

// NewService returns a service that reads dates in Europe/London.
func NewService(store Store) *Service {
	loc, err := time.LoadLocation("Europe/London")
	if err != nil {
		panic(err) // the zone data is in the binary
	}
	return &Service{store: store, loc: loc, clock: time.Now}
}

// Actor is who makes a change. BatchID groups the changes of one chat turn.
type Actor struct {
	Sub     string
	Name    string
	BatchID string
}

// Change is the result of one write. ActivityID is empty when nothing changed.
type Change struct {
	Task       Task
	Next       *Task // the next occurrence of a completed recurring task
	ActivityID string
	Summary    string
}

// now has the precision of PostgreSQL, so that a stored time equals its log entry.
func (s *Service) now() time.Time { return s.clock().UTC().Truncate(time.Microsecond) }

func (s *Service) today() string { return s.clock().In(s.loc).Format(dateLayout) }

// nextStamp never repeats, so the log has an order inside one transaction.
func (s *Service) nextStamp() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if !now.After(s.stamp) {
		now = s.stamp.Add(time.Microsecond)
	}
	s.stamp = now
	return now
}

// A snapshot is the before or after value in the log. It also has what the
// change did to other rows, so that an undo can put it back.
type taskSnapshot struct {
	Task
	// A delete clears the links of these tasks to the deleted one.
	DependentIDs []string `json:"dependentIds,omitempty"`
	SpawnedByID  string   `json:"spawnedById,omitempty"`
	// The next occurrence that a reopening took back.
	TakenBack *Task `json:"takenBack,omitempty"`
}

type areaSnapshot struct {
	Area
	TaskIDs []string `json:"taskIds,omitempty"`
}

func (s *Service) record(ctx context.Context, tx Tx, actor Actor, action, entityType, entityID, summary string, before, after any) (string, error) {
	a := Activity{
		ID: newID(), ActorSub: actor.Sub, ActorName: actor.Name,
		Action: action, EntityType: entityType, Summary: summary, CreatedAt: s.nextStamp(),
	}
	if entityID != "" {
		a.EntityID = &entityID
	}
	if actor.BatchID != "" {
		a.BatchID = &actor.BatchID
	}
	var err error
	if before != nil {
		if a.Before, err = json.Marshal(before); err != nil {
			return "", err
		}
	}
	if after != nil {
		if a.After, err = json.Marshal(after); err != nil {
			return "", err
		}
	}
	return a.ID, tx.AddActivity(ctx, a)
}

// --- areas

func (s *Service) Areas(ctx context.Context) (areas []Area, err error) {
	err = s.store.Read(ctx, func(tx Tx) error {
		areas, err = tx.Areas(ctx)
		return err
	})
	return areas, err
}

func cleanAreaName(name string, areas []Area, selfID string) (string, error) {
	name = strings.Join(strings.Fields(name), " ")
	if name == "" || utf8.RuneCountInString(name) > 60 || strings.ContainsRune(name, 0) {
		return "", badRequest("an area name has 1 to 60 characters")
	}
	for _, a := range areas {
		if a.ID != selfID && strings.EqualFold(a.Name, name) {
			return "", conflict("there is already an area called “%s”", a.Name)
		}
	}
	return name, nil
}

// CreateArea adds an area at the end of the list.
func (s *Service) CreateArea(ctx context.Context, actor Actor, name string) (area Area, activityID, summary string, err error) {
	err = s.store.Write(ctx, func(tx Tx) error {
		areas, err := tx.Areas(ctx)
		if err != nil {
			return err
		}
		if name, err = cleanAreaName(name, areas, ""); err != nil {
			return err
		}
		area = Area{ID: newID(), Name: name, SortOrder: 1, CreatedAt: s.now()}
		if len(areas) > 0 {
			area.SortOrder = areas[len(areas)-1].SortOrder + 1
		}
		if err := tx.PutArea(ctx, area); err != nil {
			return err
		}
		summary = fmt.Sprintf("Added the area “%s”", name)
		activityID, err = s.record(ctx, tx, actor, actionCreate, entityArea, area.ID, summary, nil, area)
		return err
	})
	return area, activityID, summary, err
}

// AreaPatch has the fields of an area that a caller may set.
type AreaPatch struct {
	Name      *string `json:"name"`
	SortOrder *int    `json:"sortOrder"`
}

func (s *Service) UpdateArea(ctx context.Context, actor Actor, id string, p AreaPatch) (area Area, activityID string, err error) {
	err = s.store.Write(ctx, func(tx Tx) error {
		before, err := tx.Area(ctx, id)
		if err != nil {
			return err
		}
		area = before
		if p.Name != nil {
			areas, err := tx.Areas(ctx)
			if err != nil {
				return err
			}
			if area.Name, err = cleanAreaName(*p.Name, areas, id); err != nil {
				return err
			}
		}
		if p.SortOrder != nil {
			if *p.SortOrder < 0 || *p.SortOrder > 10_000 {
				return badRequest("sortOrder must be 0 to 10000")
			}
			area.SortOrder = *p.SortOrder
		}
		if area == before {
			return nil
		}
		if err := tx.PutArea(ctx, area); err != nil {
			return err
		}
		summary := fmt.Sprintf("Moved the area “%s”", area.Name)
		if area.Name != before.Name {
			summary = fmt.Sprintf("Renamed the area “%s” to “%s”", before.Name, area.Name)
		}
		activityID, err = s.record(ctx, tx, actor, actionUpdate, entityArea, id, summary, before, area)
		return err
	})
	return area, activityID, err
}

// DeleteArea keeps the tasks of the area. They then have no area.
func (s *Service) DeleteArea(ctx context.Context, actor Actor, id string) (activityID string, err error) {
	err = s.store.Write(ctx, func(tx Tx) error {
		area, err := tx.Area(ctx, id)
		if err != nil {
			return err
		}
		tasks, err := tx.Tasks(ctx)
		if err != nil {
			return err
		}
		before := areaSnapshot{Area: area}
		for _, t := range tasks {
			if t.AreaID != nil && *t.AreaID == id {
				before.TaskIDs = append(before.TaskIDs, t.ID)
			}
		}
		if err := tx.DeleteArea(ctx, id); err != nil {
			return err
		}
		activityID, err = s.record(ctx, tx, actor, actionDelete, entityArea, id,
			fmt.Sprintf("Deleted the area “%s”", area.Name), before, nil)
		return err
	})
	return activityID, err
}

// --- tasks

// Views returns all tasks by priority, and the areas.
func (s *Service) Views(ctx context.Context) (views []TaskView, areas []Area, err error) {
	err = s.store.Read(ctx, func(tx Tx) error {
		views, areas, err = s.views(ctx, tx)
		return err
	})
	return views, areas, err
}

func (s *Service) views(ctx context.Context, tx Tx) ([]TaskView, []Area, error) {
	tasks, err := tx.Tasks(ctx)
	if err != nil {
		return nil, nil, err
	}
	areas, err := tx.Areas(ctx)
	if err != nil {
		return nil, nil, err
	}
	return viewTasks(tasks, areas, s.today()), areas, nil
}

// View returns one task.
func (s *Service) View(ctx context.Context, id string) (TaskView, error) {
	views, _, err := s.Views(ctx)
	if err != nil {
		return TaskView{}, err
	}
	if i := slices.IndexFunc(views, func(v TaskView) bool { return v.ID == id }); i >= 0 {
		return views[i], nil
	}
	return TaskView{}, notFound("task")
}

func (s *Service) Summary(ctx context.Context) (out Summary, err error) {
	err = s.store.Read(ctx, func(tx Tx) error {
		views, areas, err := s.views(ctx, tx)
		if err != nil {
			return err
		}
		recent, err := tx.Activities(ctx, ActivityFilter{Limit: 10})
		if err != nil {
			return err
		}
		out = summarize(views, areas, recent, s.now(), s.loc)
		return nil
	})
	return out, err
}

func (s *Service) Reminders(ctx context.Context) (Reminders, error) {
	views, _, err := s.Views(ctx)
	return remindersOf(views, s.now(), s.loc), err
}

// NewTask is one task to create. BlockedByIndex names an earlier task of the
// same call.
type NewTask struct {
	Patch          TaskPatch
	BlockedByIndex *int
}

// CreateTasks adds all the tasks or none.
func (s *Service) CreateTasks(ctx context.Context, actor Actor, items []NewTask) (changes []Change, err error) {
	err = s.store.Write(ctx, func(tx Tx) error {
		changes = nil
		for i, item := range items {
			now := s.now()
			t := Task{
				ID: newID(), Status: statusTodo, Owner: "either", ExecutionMode: "diy", Urgency: 2, Impact: 2,
				CreatedBy: actor.Sub, UpdatedBy: actor.Sub, CreatedAt: now, UpdatedAt: now,
			}
			patch := item.Patch
			if item.BlockedByIndex != nil {
				if *item.BlockedByIndex < 0 || *item.BlockedByIndex >= i {
					return badRequest("task %d: blocked_by_index must name an earlier task of the list", i)
				}
				patch.BlockedByID = some(changes[*item.BlockedByIndex].Task.ID)
			}
			if err := patch.apply(&t); err != nil {
				return err
			}
			if t.Status == statusDone {
				t.CompletedAt = &now
			}
			if err := checkReferences(ctx, tx, t); err != nil {
				return err
			}
			if err := tx.PutTask(ctx, t); err != nil {
				return err
			}
			summary := fmt.Sprintf("Added “%s”", t.Title)
			id, err := s.record(ctx, tx, actor, actionCreate, entityTask, t.ID, summary, nil, t)
			if err != nil {
				return err
			}
			changes = append(changes, Change{Task: t, ActivityID: id, Summary: summary})
		}
		return nil
	})
	return changes, err
}

// checkReferences makes sure that the area and the blocker exist, and that no
// chain of blockers comes back to the task.
func checkReferences(ctx context.Context, tx Tx, t Task) error {
	if t.AreaID != nil {
		if _, err := tx.Area(ctx, *t.AreaID); err != nil {
			return asBadRequest(err, "that area does not exist")
		}
	}
	if t.BlockedByID == nil {
		return nil
	}
	if _, err := tx.Task(ctx, *t.BlockedByID); err != nil {
		return asBadRequest(err, "the blocking task does not exist")
	}
	loops, err := blockerLoops(ctx, tx, t.ID, *t.BlockedByID)
	if err != nil {
		return err
	}
	if loops {
		return badRequest("these two tasks would block each other")
	}
	return nil
}

func asBadRequest(err error, message string) error {
	if _, ok := err.(*Error); ok {
		return badRequest("%s", message)
	}
	return err
}

func blockerLoops(ctx context.Context, tx Tx, id, blocker string) (bool, error) {
	tasks, err := tx.Tasks(ctx)
	if err != nil {
		return false, err
	}
	next := map[string]string{}
	for _, t := range tasks {
		if t.BlockedByID != nil && t.ID != id {
			next[t.ID] = *t.BlockedByID
		}
	}
	for range len(tasks) + 1 {
		if blocker == id {
			return true, nil
		}
		if blocker = next[blocker]; blocker == "" {
			return false, nil
		}
	}
	return true, nil
}

// UpdateTask changes fields. A change of the status to done completes the task.
func (s *Service) UpdateTask(ctx context.Context, actor Actor, id string, p TaskPatch) (Change, error) {
	return s.change(ctx, actor, id, "", p)
}

// CompleteTask applies the patch and marks the task as done, in one step. For a
// recurring task it also adds the next one, with the patched fields. A task that
// is already done gets the patch only.
func (s *Service) CompleteTask(ctx context.Context, actor Actor, id string, p TaskPatch) (Change, error) {
	if p.Status.Set && (p.Status.Value == nil || *p.Status.Value != statusDone) {
		return Change{}, badRequest("a completed task has the status done")
	}
	p.Status = some(statusDone)
	return s.change(ctx, actor, id, "", p)
}

// Snooze sets the reminder. The due date stays.
func (s *Service) Snooze(ctx context.Context, actor Actor, id string, until time.Time) (Change, error) {
	if !until.After(s.now()) {
		return Change{}, badRequest("the snooze must end in the future")
	}
	return s.change(ctx, actor, id, actionSnooze, TaskPatch{RemindAt: some(until)})
}

// SnoozeUntil reads a snooze request. Days count from today and end at 09:00.
func (s *Service) SnoozeUntil(days *int, until string) (time.Time, error) {
	switch {
	case days != nil && until != "", days == nil && until == "":
		return time.Time{}, badRequest("give days or until")
	case days != nil:
		if *days < 1 || *days > 365 {
			return time.Time{}, badRequest("days must be 1 to 365")
		}
		return morningOf(s.clock().In(s.loc).AddDate(0, 0, *days), s.loc), nil
	}
	return parseWhen(until, s.loc)
}

func (s *Service) change(ctx context.Context, actor Actor, id, action string, p TaskPatch) (out Change, err error) {
	err = s.store.Write(ctx, func(tx Tx) error {
		out = Change{}
		before, err := tx.Task(ctx, id)
		if err != nil {
			return err
		}
		t := before
		if err := p.apply(&t); err != nil {
			return err
		}
		out.Task = before
		fields := changedFields(before, t)
		if len(fields) == 0 {
			return nil
		}
		old := taskSnapshot{Task: before}
		if t.open() {
			if old.TakenBack, err = takeBackNext(ctx, tx, t.SpawnedTaskID); err != nil {
				return err
			}
			t.CompletedAt, t.SpawnedTaskID = nil, nil
		}
		if err := checkReferences(ctx, tx, t); err != nil {
			return err
		}
		now := s.now()
		switch completes := t.Status == statusDone && before.CompletedAt == nil; {
		case completes:
			t.CompletedAt = &now
			action = actionComplete
			out.Summary = fmt.Sprintf("Completed “%s”", t.Title)
			if next, ok := s.nextOccurrence(t, actor, now); ok {
				if err := tx.PutTask(ctx, next); err != nil {
					return err
				}
				t.SpawnedTaskID = &next.ID
				out.Next = &next
				out.Summary += ", next one due " + nextDate(next)
			}
		case action == actionSnooze:
			out.Summary = fmt.Sprintf("Snoozed “%s” to %s", t.Title, t.RemindAt.In(s.loc).Format("2 Jan, 15:04"))
		default:
			action = actionUpdate
			out.Summary = fmt.Sprintf("Changed “%s”: %s", before.Title, strings.Join(fields, ", "))
			if old.TakenBack != nil {
				out.Summary += ", next one removed"
			}
		}
		t.UpdatedBy, t.UpdatedAt = actor.Sub, now
		if err := tx.PutTask(ctx, t); err != nil {
			return err
		}
		out.Task = t
		out.ActivityID, err = s.record(ctx, tx, actor, action, entityTask, id, out.Summary, old, t)
		return err
	})
	return out, err
}

// takeBackNext deletes the occurrence that a completion added, so that the next
// completion does not add a second one. It refuses when someone already uses the
// occurrence, and returns nil when there is none.
func takeBackNext(ctx context.Context, tx Tx, id *string) (*Task, error) {
	if id == nil {
		return nil, nil
	}
	next, err := tx.Task(ctx, *id)
	if isNotFound(err) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	if next.CompletedAt != nil {
		return nil, conflict("the next “%s” is already done. Delete it first", next.Title)
	}
	if !next.UpdatedAt.Equal(next.CreatedAt) {
		return nil, conflict("the next “%s” has a newer change. Delete it first", next.Title)
	}
	waiting, err := dependents(ctx, tx, next.ID)
	if err != nil {
		return nil, err
	}
	if len(waiting) > 0 {
		return nil, conflict("another task now waits for the next “%s”. Remove that link first", next.Title)
	}
	return &next, tx.DeleteTask(ctx, next.ID)
}

// fieldWords are the log's names for the fields that a person sets, in order.
var fieldWords = [][2]string{
	{"title", "title"},
	{"description", "notes"},
	{"areaId", "area"},
	{"status", "status"},
	{"owner", "owner"},
	{"executionMode", "mode"},
	{"urgency", "urgency"},
	{"impact", "impact"},
	{"effortMinutes", "effort"},
	{"costMinPence", "lowest cost"},
	{"costMaxPence", "highest cost"},
	{"actualCostPence", "actual cost"},
	{"dueDate", "due date"},
	{"targetDate", "target date"},
	{"remindAt", "reminder"},
	{"recurrenceDays", "repeat"},
	{"blockedById", "blocker"},
}

func changedFields(a, b Task) []string {
	fa, fb := fieldsOf(a), fieldsOf(b)
	var out []string
	for _, w := range fieldWords {
		if !bytes.Equal(fa[w[0]], fb[w[0]]) {
			out = append(out, w[1])
		}
	}
	return out
}

func fieldsOf(v any) map[string]json.RawMessage {
	raw, _ := json.Marshal(v) // a Task and an Area always encode
	out := map[string]json.RawMessage{}
	_ = json.Unmarshal(raw, &out)
	return out
}

// nextOccurrence moves all dates of a recurring task by the same number of
// periods: the first one after today. A task without dates is due one period
// from today.
func (s *Service) nextOccurrence(t Task, actor Actor, now time.Time) (Task, bool) {
	if t.RecurrenceDays == nil {
		return Task{}, false
	}
	period, today := *t.RecurrenceDays, s.today()
	next := t
	next.ID, next.Status = newID(), statusTodo
	next.CompletedAt, next.ActualCostPence, next.BlockedByID, next.SpawnedTaskID = nil, nil, nil, nil
	next.CreatedBy, next.UpdatedBy, next.CreatedAt, next.UpdatedAt = actor.Sub, actor.Sub, now, now

	anchor := ""
	switch {
	case t.DueDate != nil:
		anchor = *t.DueDate
	case t.TargetDate != nil:
		anchor = *t.TargetDate
	case t.RemindAt != nil:
		anchor = t.RemindAt.In(s.loc).Format(dateLayout)
	default:
		next.DueDate = ptr(addDays(today, period))
		return next, true
	}
	shift := period
	if late := daysBetween(anchor, today); late >= period {
		shift = (late/period + 1) * period
	}
	if t.DueDate != nil {
		next.DueDate = ptr(addDays(*t.DueDate, shift))
	}
	if t.TargetDate != nil {
		next.TargetDate = ptr(addDays(*t.TargetDate, shift))
	}
	if t.RemindAt != nil {
		next.RemindAt = ptr(t.RemindAt.In(s.loc).AddDate(0, 0, shift).UTC())
	}
	return next, true
}

func nextDate(t Task) string {
	switch {
	case t.DueDate != nil:
		return *t.DueDate
	case t.TargetDate != nil:
		return *t.TargetDate
	}
	return t.RemindAt.Format(dateLayout)
}

// DeleteTask removes a task. The tasks that it blocked are then free.
func (s *Service) DeleteTask(ctx context.Context, actor Actor, id string) (out Change, err error) {
	err = s.store.Write(ctx, func(tx Tx) error {
		t, err := tx.Task(ctx, id)
		if err != nil {
			return err
		}
		before := taskSnapshot{Task: t}
		tasks, err := tx.Tasks(ctx)
		if err != nil {
			return err
		}
		before.DependentIDs = dependentsOf(tasks, id)
		for _, other := range tasks {
			if other.SpawnedTaskID != nil && *other.SpawnedTaskID == id {
				before.SpawnedByID = other.ID
			}
		}
		if err := tx.DeleteTask(ctx, id); err != nil {
			return err
		}
		out = Change{Task: t, Summary: fmt.Sprintf("Deleted “%s”", t.Title)}
		out.ActivityID, err = s.record(ctx, tx, actor, actionDelete, entityTask, id, out.Summary, before, nil)
		return err
	})
	return out, err
}

func dependents(ctx context.Context, tx Tx, id string) ([]string, error) {
	tasks, err := tx.Tasks(ctx)
	return dependentsOf(tasks, id), err
}

func dependentsOf(tasks []Task, id string) (out []string) {
	for _, t := range tasks {
		if t.BlockedByID != nil && *t.BlockedByID == id {
			out = append(out, t.ID)
		}
	}
	return out
}

// --- activity and undo

func (s *Service) Activities(ctx context.Context, limit int) (out []Activity, err error) {
	err = s.store.Read(ctx, func(tx Tx) error {
		out, err = tx.Activities(ctx, ActivityFilter{Limit: limit})
		return err
	})
	return out, err
}

// Undo reverses one entry. It refuses to undo the creation of something that is
// gone: to mark that entry as undone would let a later undo of the deletion bring
// the thing back for good.
func (s *Service) Undo(ctx context.Context, actor Actor, activityID string) error {
	return s.undo(ctx, actor, ActivityFilter{ID: activityID})
}

// UndoBatch reverses what is left of a batch, newest first, or nothing.
func (s *Service) UndoBatch(ctx context.Context, actor Actor, batchID string) error {
	return s.undo(ctx, actor, ActivityFilter{BatchIDs: []string{batchID}})
}

func (s *Service) undo(ctx context.Context, actor Actor, f ActivityFilter) error {
	return s.store.Write(ctx, func(tx Tx) error {
		entries, err := tx.Activities(ctx, f)
		if err != nil {
			return err
		}
		if len(entries) == 0 {
			return notFound("change")
		}
		entries = slices.DeleteFunc(entries, func(a Activity) bool { return !a.undoable() })
		if len(entries) == 0 {
			return conflict("this is already undone")
		}
		for _, a := range entries {
			if err := s.revert(ctx, tx, a); err != nil {
				return err
			}
			if err := tx.MarkUndone(ctx, a.ID, s.now()); err != nil {
				return err
			}
		}
		summary := "Undid: " + entries[0].Summary
		if len(entries) > 1 {
			summary = fmt.Sprintf("Undid %d changes by %s", len(entries), entries[0].ActorName)
		}
		_, err = s.record(ctx, tx, actor, actionUndo, entries[0].EntityType, "", summary, nil, nil)
		return err
	})
}

func (s *Service) revert(ctx context.Context, tx Tx, a Activity) error {
	if a.EntityType == entityArea {
		return revertArea(ctx, tx, a)
	}
	return revertTask(ctx, tx, a)
}

func isNotFound(err error) bool {
	e, ok := err.(*Error)
	return ok && e.Status == 404
}

func revertArea(ctx context.Context, tx Tx, a Activity) error {
	var before, after areaSnapshot
	if err := decodeSnapshots(a, &before, &after); err != nil {
		return err
	}
	areas, err := tx.Areas(ctx)
	if err != nil {
		return err
	}
	switch a.Action {
	case actionCreate:
		current, err := tx.Area(ctx, after.ID)
		if isNotFound(err) {
			return conflict("the area “%s” is already gone. Undo its deletion first", after.Name)
		} else if err != nil {
			return err
		}
		if current.Name != after.Name {
			return conflict("the area “%s” has a newer change", current.Name)
		}
		tasks, err := tx.Tasks(ctx)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(tasks, func(t Task) bool { return t.AreaID != nil && *t.AreaID == after.ID }) {
			return conflict("the area “%s” now has tasks", current.Name)
		}
		return tx.DeleteArea(ctx, after.ID)
	case actionUpdate:
		current, err := tx.Area(ctx, after.ID)
		if isNotFound(err) {
			return conflict("the area “%s” is gone", after.Name)
		} else if err != nil {
			return err
		}
		merged, clash, err := rollBack(current, before.Area, after.Area)
		if err != nil {
			return err
		}
		if clash {
			return conflict("the area “%s” has a newer change", current.Name)
		}
		if _, err := cleanAreaName(merged.Name, areas, merged.ID); err != nil {
			return err
		}
		return tx.PutArea(ctx, merged)
	case actionDelete:
		if _, err := cleanAreaName(before.Name, areas, before.ID); err != nil {
			return err
		}
		if err := tx.PutArea(ctx, before.Area); err != nil {
			return err
		}
		for _, id := range before.TaskIDs {
			t, err := tx.Task(ctx, id)
			if isNotFound(err) || err == nil && t.AreaID != nil {
				continue
			} else if err != nil {
				return err
			}
			t.AreaID = &before.ID
			if err := tx.PutTask(ctx, t); err != nil {
				return err
			}
		}
		return nil
	}
	return conflict("this change has no undo")
}

func revertTask(ctx context.Context, tx Tx, a Activity) error {
	var before, after taskSnapshot
	if err := decodeSnapshots(a, &before, &after); err != nil {
		return err
	}
	if a.Action == actionDelete {
		return restoreTask(ctx, tx, before)
	}
	current, err := tx.Task(ctx, after.ID)
	if isNotFound(err) {
		return conflict("“%s” is already gone. Undo its deletion first", after.Title)
	} else if err != nil {
		return err
	}
	if a.Action == actionCreate {
		if len(changedFields(current, after.Task)) > 0 {
			return conflict("“%s” has a newer change. Delete it instead", current.Title)
		}
		waiting, err := dependents(ctx, tx, current.ID)
		if err != nil {
			return err
		}
		if len(waiting) > 0 {
			return conflict("another task now waits for “%s”", current.Title)
		}
		return tx.DeleteTask(ctx, current.ID)
	}
	if a.Action == actionComplete && current.SpawnedTaskID == nil {
		// The database cleared the link when someone deleted the next one. That
		// is no newer change of this task.
		current.SpawnedTaskID = after.SpawnedTaskID
	}
	merged, clash, err := rollBack(current, before.Task, after.Task)
	if err != nil {
		return err
	}
	if clash {
		return conflict("“%s” has a newer change", current.Title)
	}
	if a.Action == actionComplete {
		if _, err := takeBackNext(ctx, tx, after.SpawnedTaskID); err != nil {
			return err
		}
	}
	if before.TakenBack != nil {
		if err := dropLostReferences(ctx, tx, before.TakenBack); err != nil {
			return err
		}
		if err := tx.PutTask(ctx, *before.TakenBack); err != nil {
			return err
		}
	}
	if err := dropLostReferences(ctx, tx, &merged); err != nil {
		return err
	}
	// Each field had a valid value before, but newer changes of other fields can
	// make the whole invalid.
	if err := merged.validate(); err != nil {
		return conflict("“%s” has newer changes that do not fit the old values: %s", current.Title, err)
	}
	return tx.PutTask(ctx, merged)
}

func restoreTask(ctx context.Context, tx Tx, before taskSnapshot) error {
	t := before.Task
	if err := dropLostReferences(ctx, tx, &t); err != nil {
		return err
	}
	if err := tx.PutTask(ctx, t); err != nil {
		return err
	}
	for _, id := range before.DependentIDs {
		d, err := tx.Task(ctx, id)
		if isNotFound(err) || err == nil && d.BlockedByID != nil {
			continue
		} else if err != nil {
			return err
		}
		loops, err := blockerLoops(ctx, tx, d.ID, t.ID)
		if err != nil {
			return err
		}
		if loops {
			continue
		}
		d.BlockedByID = &t.ID
		if err := tx.PutTask(ctx, d); err != nil {
			return err
		}
	}
	if before.SpawnedByID == "" {
		return nil
	}
	origin, err := tx.Task(ctx, before.SpawnedByID)
	if isNotFound(err) || err == nil && (origin.open() || origin.SpawnedTaskID != nil) {
		return nil
	} else if err != nil {
		return err
	}
	origin.SpawnedTaskID = &t.ID
	return tx.PutTask(ctx, origin)
}

// dropLostReferences does to a restored task what the database did to the
// others when its area, its next occurrence or its blocker went away.
func dropLostReferences(ctx context.Context, tx Tx, t *Task) error {
	if t.SpawnedTaskID != nil {
		if _, err := tx.Task(ctx, *t.SpawnedTaskID); isNotFound(err) {
			t.SpawnedTaskID = nil
		} else if err != nil {
			return err
		}
	}
	if t.AreaID != nil {
		if _, err := tx.Area(ctx, *t.AreaID); isNotFound(err) {
			t.AreaID = nil
		} else if err != nil {
			return err
		}
	}
	if t.BlockedByID != nil {
		if _, err := tx.Task(ctx, *t.BlockedByID); isNotFound(err) {
			t.BlockedByID = nil
			return nil
		} else if err != nil {
			return err
		}
		loops, err := blockerLoops(ctx, tx, t.ID, *t.BlockedByID)
		if err != nil {
			return err
		}
		if loops {
			t.BlockedByID = nil
		}
	}
	return nil
}

func decodeSnapshots(a Activity, before, after any) error {
	if a.Before != nil {
		if err := json.Unmarshal(a.Before, before); err != nil {
			return err
		}
	}
	if a.After != nil {
		return json.Unmarshal(a.After, after)
	}
	return nil
}

// rollBack puts the fields that the change touched back to their old values.
// It reports a clash when one of them has a newer value.
func rollBack[T any](current, before, after T) (out T, clash bool, err error) {
	cur, old, changed := fieldsOf(current), fieldsOf(before), fieldsOf(after)
	untouched := bytes.Equal(cur["updatedAt"], changed["updatedAt"])
	for key, was := range old {
		if bytes.Equal(was, changed[key]) {
			continue
		}
		if key == "updatedAt" || key == "updatedBy" {
			if untouched {
				cur[key] = was
			}
			continue
		}
		if !bytes.Equal(cur[key], changed[key]) {
			return out, true, nil
		}
		cur[key] = was
	}
	raw, err := json.Marshal(cur)
	if err != nil {
		return out, false, err
	}
	return out, false, json.Unmarshal(raw, &out)
}

// --- calendar links

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// MintCalendarToken returns the secret once. The database has only its hash.
func (s *Service) MintCalendarToken(ctx context.Context, actor Actor, label string) (token CalendarToken, secret string, err error) {
	label = cmp.Or(strings.Join(strings.Fields(label), " "), "Calendar")
	if utf8.RuneCountInString(label) > 60 || strings.ContainsRune(label, 0) {
		return token, "", badRequest("a label has 60 characters or fewer")
	}
	raw := make([]byte, 32)
	rand.Read(raw) // never fails: crypto/rand stops the process instead
	secret = base64.RawURLEncoding.EncodeToString(raw)
	token = CalendarToken{ID: newID(), Label: label, Hash: hashToken(secret), CreatedBy: actor.Sub, CreatedAt: s.now()}
	err = s.store.Write(ctx, func(tx Tx) error {
		active, err := tx.CalendarTokens(ctx)
		if err != nil {
			return err
		}
		if len(active) >= maxCalendarTokens {
			return conflict("there are already %d calendar links. Revoke one first", maxCalendarTokens)
		}
		return tx.AddCalendarToken(ctx, token)
	})
	return token, secret, err
}

func (s *Service) CalendarTokens(ctx context.Context) (out []CalendarToken, err error) {
	err = s.store.Read(ctx, func(tx Tx) error {
		out, err = tx.CalendarTokens(ctx)
		return err
	})
	return out, err
}

func (s *Service) RevokeCalendarToken(ctx context.Context, id string) error {
	return s.store.Write(ctx, func(tx Tx) error { return tx.RevokeCalendarToken(ctx, id, s.now()) })
}

// CalendarTokenActive checks a secret from a feed address.
func (s *Service) CalendarTokenActive(ctx context.Context, secret string) (ok bool, err error) {
	err = s.store.Read(ctx, func(tx Tx) error {
		ok, err = tx.CalendarTokenActive(ctx, hashToken(secret))
		return err
	})
	return ok, err
}

// --- chat storage

// Thread returns the current chat thread, and starts the first one.
func (s *Service) thread(ctx context.Context, tx Tx) (string, error) {
	id, err := tx.Setting(ctx, settingThread)
	if err != nil || id != "" {
		return id, err
	}
	id = newID()
	return id, tx.PutSetting(ctx, settingThread, id)
}

// NewThread starts an empty chat. The old messages stay in the database.
func (s *Service) NewThread(ctx context.Context) error {
	return s.store.Write(ctx, func(tx Tx) error { return tx.PutSetting(ctx, settingThread, newID()) })
}

// ChatView is a chat message and the state of the changes it made.
type ChatView struct {
	ChatMessage
	CanUndo bool `json:"canUndo"`
}

// Chat returns the newest messages of the current thread.
func (s *Service) Chat(ctx context.Context, limit int) (out []ChatView, err error) {
	err = s.store.Read(ctx, func(tx Tx) error {
		out = []ChatView{}
		threadID, err := tx.Setting(ctx, settingThread)
		if err != nil || threadID == "" {
			return err
		}
		messages, err := tx.ChatMessages(ctx, threadID, limit)
		if err != nil {
			return err
		}
		batches := []string{}
		for _, m := range messages {
			if m.BatchID != nil {
				batches = append(batches, *m.BatchID)
			}
		}
		changes, err := tx.Activities(ctx, ActivityFilter{BatchIDs: batches})
		if err != nil {
			return err
		}
		undoable := map[string]bool{}
		for _, a := range changes {
			if a.undoable() {
				undoable[*a.BatchID] = true
			}
		}
		for _, m := range messages {
			out = append(out, ChatView{m, m.BatchID != nil && undoable[*m.BatchID]})
		}
		return nil
	})
	return out, err
}

// startTurn returns the current thread and its newest messages.
func (s *Service) startTurn(ctx context.Context, limit int) (threadID string, history []ChatMessage, err error) {
	err = s.store.Write(ctx, func(tx Tx) error {
		if threadID, err = s.thread(ctx, tx); err != nil {
			return err
		}
		history, err = tx.ChatMessages(ctx, threadID, limit)
		return err
	})
	return threadID, history, err
}

// saveTurn stores the question and the answer together, in the thread that the
// turn started in.
func (s *Service) saveTurn(ctx context.Context, threadID string, messages ...ChatMessage) error {
	return s.store.Write(ctx, func(tx Tx) error {
		for _, m := range messages {
			m.ID, m.ThreadID, m.CreatedAt = newID(), threadID, s.nextStamp()
			if m.ToolCalls == nil {
				m.ToolCalls = []ToolOutcome{}
			}
			if err := tx.AddChatMessage(ctx, m); err != nil {
				return err
			}
		}
		return nil
	})
}
