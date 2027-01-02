package homemanager

import (
	"context"
	"time"
)

// Store keeps the household state. PostgreSQL is the real one, and the tests
// also have one in memory.
type Store interface {
	Ping(ctx context.Context) error
	// Read runs fn on one consistent snapshot.
	Read(ctx context.Context, fn func(Tx) error) error
	// Write runs fn in one transaction, with no other writer at the same time.
	// An error from fn leaves no change.
	Write(ctx context.Context, fn func(Tx) error) error
}

// Tx is the store inside one transaction. Task and Area return a *Error with
// status 404 when the row is absent.
type Tx interface {
	Areas(ctx context.Context) ([]Area, error)
	Area(ctx context.Context, id string) (Area, error)
	PutArea(ctx context.Context, a Area) error
	// DeleteArea also clears the area of its tasks.
	DeleteArea(ctx context.Context, id string) error

	Tasks(ctx context.Context) ([]Task, error)
	Task(ctx context.Context, id string) (Task, error)
	PutTask(ctx context.Context, t Task) error
	// DeleteTask also unblocks the tasks that wait for it, and clears the link
	// of the task that spawned it.
	DeleteTask(ctx context.Context, id string) error

	AddActivity(ctx context.Context, a Activity) error
	// Activities returns the newest first.
	Activities(ctx context.Context, f ActivityFilter) ([]Activity, error)
	MarkUndone(ctx context.Context, id string, at time.Time) error

	// Setting returns "" for an absent key.
	Setting(ctx context.Context, key string) (string, error)
	PutSetting(ctx context.Context, key, value string) error
	AddChatMessage(ctx context.Context, m ChatMessage) error
	// ChatMessages returns the newest messages of a thread, oldest first.
	ChatMessages(ctx context.Context, threadID string, limit int) ([]ChatMessage, error)

	AddCalendarToken(ctx context.Context, t CalendarToken) error
	// CalendarTokens returns the active tokens.
	CalendarTokens(ctx context.Context) ([]CalendarToken, error)
	RevokeCalendarToken(ctx context.Context, id string, at time.Time) error
	// CalendarTokenActive reports whether an active token has this hash.
	CalendarTokenActive(ctx context.Context, hash string) (bool, error)
}

// ActivityFilter selects log entries. A zero field does not filter.
type ActivityFilter struct {
	ID       string
	BatchIDs []string
	Limit    int
}
