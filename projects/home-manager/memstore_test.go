package homemanager

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"time"
)

// memStore is the Store of the unit tests. TestStores runs the same cases on it
// and on PostgreSQL.
type memStore struct {
	mu    sync.Mutex
	state memState
	down  bool
}

type memState struct {
	areas    map[string]Area
	tasks    map[string]Task
	log      []Activity
	settings map[string]string
	chat     []ChatMessage
	tokens   []CalendarToken
}

func newMemStore() *memStore {
	s := &memStore{state: memState{
		areas: map[string]Area{}, tasks: map[string]Task{}, settings: map[string]string{},
	}}
	for i, name := range []string{
		"Kitchen", "Bathroom", "Living Room", "Bedroom",
		"Hallway & Storage", "Garden & Exterior", "Admin & Paperwork", "Maintenance",
	} {
		id := newID()
		s.state.areas[id] = Area{ID: id, Name: name, SortOrder: i + 1}
	}
	return s
}

func (s memState) clone() memState {
	return memState{
		maps.Clone(s.areas), maps.Clone(s.tasks), slices.Clone(s.log),
		maps.Clone(s.settings), slices.Clone(s.chat), slices.Clone(s.tokens),
	}
}

func (s *memStore) Ping(context.Context) error {
	if s.down {
		return errors.New("down")
	}
	return nil
}

func (s *memStore) Read(_ context.Context, fn func(Tx) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx := s.state.clone()
	return fn(&tx)
}

func (s *memStore) Write(_ context.Context, fn func(Tx) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx := s.state.clone()
	if err := fn(&tx); err != nil {
		return err
	}
	s.state = tx
	return nil
}

func (s *memState) Areas(context.Context) ([]Area, error) {
	return slices.SortedFunc(maps.Values(s.areas), func(a, b Area) int {
		return cmp.Or(cmp.Compare(a.SortOrder, b.SortOrder), cmp.Compare(a.Name, b.Name))
	}), nil
}

func (s *memState) Area(_ context.Context, id string) (Area, error) {
	if a, ok := s.areas[id]; ok {
		return a, nil
	}
	return Area{}, notFound("area")
}

func (s *memState) PutArea(_ context.Context, a Area) error {
	for _, other := range s.areas {
		if other.Name == a.Name && other.ID != a.ID {
			return errors.New("unique violation")
		}
	}
	s.areas[a.ID] = a
	return nil
}

func (s *memState) DeleteArea(_ context.Context, id string) error {
	delete(s.areas, id)
	for key, t := range s.tasks {
		if t.AreaID != nil && *t.AreaID == id {
			t.AreaID = nil
			s.tasks[key] = t
		}
	}
	return nil
}

func (s *memState) Tasks(context.Context) ([]Task, error) {
	return slices.SortedFunc(maps.Values(s.tasks), func(a, b Task) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.ID, b.ID))
	}), nil
}

func (s *memState) Task(_ context.Context, id string) (Task, error) {
	if t, ok := s.tasks[id]; ok {
		return t, nil
	}
	return Task{}, notFound("task")
}

func (s *memState) PutTask(_ context.Context, t Task) error {
	if t.AreaID != nil {
		if _, ok := s.areas[*t.AreaID]; !ok {
			return errors.New("foreign key violation: area")
		}
	}
	if t.BlockedByID != nil {
		if _, ok := s.tasks[*t.BlockedByID]; !ok {
			return errors.New("foreign key violation: blocker")
		}
	}
	if t.SpawnedTaskID != nil {
		if _, ok := s.tasks[*t.SpawnedTaskID]; !ok {
			return errors.New("foreign key violation: spawned task")
		}
	}
	if t.CostMinPence != nil && t.CostMaxPence != nil && *t.CostMinPence > *t.CostMaxPence {
		return errors.New("check violation: cost range")
	}
	s.tasks[t.ID] = t
	return nil
}

func (s *memState) DeleteTask(_ context.Context, id string) error {
	delete(s.tasks, id)
	for key, t := range s.tasks {
		if t.BlockedByID != nil && *t.BlockedByID == id {
			t.BlockedByID = nil
		}
		if t.SpawnedTaskID != nil && *t.SpawnedTaskID == id {
			t.SpawnedTaskID = nil
		}
		s.tasks[key] = t
	}
	return nil
}

func (s *memState) AddActivity(_ context.Context, a Activity) error {
	s.log = append(s.log, a)
	return nil
}

func (s *memState) Activities(_ context.Context, f ActivityFilter) ([]Activity, error) {
	out := []Activity{}
	for _, a := range slices.Backward(s.log) {
		if f.ID != "" && a.ID != f.ID {
			continue
		}
		if f.BatchIDs != nil && (a.BatchID == nil || !slices.Contains(f.BatchIDs, *a.BatchID)) {
			continue
		}
		if f.Limit > 0 && len(out) == f.Limit {
			break
		}
		out = append(out, a)
	}
	return out, nil
}

func (s *memState) MarkUndone(_ context.Context, id string, at time.Time) error {
	for i := range s.log {
		if s.log[i].ID == id {
			s.log[i].UndoneAt = &at
		}
	}
	return nil
}

func (s *memState) Setting(_ context.Context, key string) (string, error) {
	return s.settings[key], nil
}

func (s *memState) PutSetting(_ context.Context, key, value string) error {
	s.settings[key] = value
	return nil
}

func (s *memState) AddChatMessage(_ context.Context, m ChatMessage) error {
	s.chat = append(s.chat, m)
	return nil
}

func (s *memState) ChatMessages(_ context.Context, threadID string, limit int) ([]ChatMessage, error) {
	out := []ChatMessage{}
	for _, m := range s.chat {
		if m.ThreadID == threadID {
			out = append(out, m)
		}
	}
	return out[max(0, len(out)-limit):], nil
}

func (s *memState) AddCalendarToken(_ context.Context, t CalendarToken) error {
	s.tokens = append(s.tokens, t)
	return nil
}

func (s *memState) CalendarTokens(context.Context) ([]CalendarToken, error) {
	out := []CalendarToken{}
	for _, t := range s.tokens {
		if t.RevokedAt == nil {
			out = append(out, t)
		}
	}
	return out, nil
}

func (s *memState) RevokeCalendarToken(_ context.Context, id string, at time.Time) error {
	for i := range s.tokens {
		if s.tokens[i].ID == id && s.tokens[i].RevokedAt == nil {
			s.tokens[i].RevokedAt = &at
			return nil
		}
	}
	return notFound("calendar link")
}

func (s *memState) CalendarTokenActive(_ context.Context, hash string) (bool, error) {
	return slices.ContainsFunc(s.tokens, func(t CalendarToken) bool { return t.Hash == hash && t.RevokedAt == nil }), nil
}
