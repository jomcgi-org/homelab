package homemanager

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	_ "time/tzdata" // the image has no zone files
	"unicode/utf8"
)

const (
	statusInbox      = "inbox"
	statusTodo       = "todo"
	statusInProgress = "in_progress"
	statusWaiting    = "waiting"
	statusDone       = "done"
	statusArchived   = "archived"

	dateLayout = "2006-01-02"

	maxPence  = 1_000_000_000 // £10 million, inside a PostgreSQL int
	maxEffort = 1_000_000
)

var (
	statuses       = []string{statusInbox, statusTodo, statusInProgress, statusWaiting, statusDone, statusArchived}
	owners         = []string{"joe", "anna", "both", "either"}
	executionModes = []string{"diy", "contractor", "purchase", "admin"}
)

// Area is a room or a topic.
type Area struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	SortOrder int       `json:"sortOrder"`
	CreatedAt time.Time `json:"createdAt"`
}

// Task is one row of home.tasks. Dates are YYYY-MM-DD in Europe/London. No code
// writes through a pointer field: a change replaces the pointer.
type Task struct {
	ID              string     `json:"id"`
	Title           string     `json:"title"`
	Description     string     `json:"description"`
	AreaID          *string    `json:"areaId"`
	Status          string     `json:"status"`
	Owner           string     `json:"owner"`
	ExecutionMode   string     `json:"executionMode"`
	Urgency         int        `json:"urgency"`
	Impact          int        `json:"impact"`
	EffortMinutes   *int       `json:"effortMinutes"`
	CostMinPence    *int       `json:"costMinPence"`
	CostMaxPence    *int       `json:"costMaxPence"`
	ActualCostPence *int       `json:"actualCostPence"`
	DueDate         *string    `json:"dueDate"`
	TargetDate      *string    `json:"targetDate"`
	RemindAt        *time.Time `json:"remindAt"`
	RecurrenceDays  *int       `json:"recurrenceDays"`
	BlockedByID     *string    `json:"blockedById"`
	SpawnedTaskID   *string    `json:"spawnedTaskId"` // the next occurrence that the completion added
	CompletedAt     *time.Time `json:"completedAt"`
	CreatedBy       string     `json:"createdBy"`
	UpdatedBy       string     `json:"updatedBy"`
	CreatedAt       time.Time  `json:"createdAt"`
	UpdatedAt       time.Time  `json:"updatedAt"`
}

func (t Task) open() bool { return t.Status != statusDone && t.Status != statusArchived }

// costRange gives both ends of the estimate. One known end stands for both.
func (t Task) costRange() (low, high int, known bool) {
	switch {
	case t.CostMinPence != nil && t.CostMaxPence != nil:
		return *t.CostMinPence, *t.CostMaxPence, true
	case t.CostMinPence != nil:
		return *t.CostMinPence, *t.CostMinPence, true
	case t.CostMaxPence != nil:
		return *t.CostMaxPence, *t.CostMaxPence, true
	}
	return 0, 0, false
}

// Activity is one row of home.activity_log.
type Activity struct {
	ID         string          `json:"id"`
	BatchID    *string         `json:"batchId"`
	ActorSub   string          `json:"-"`
	ActorName  string          `json:"actorName"`
	Action     string          `json:"action"`
	EntityType string          `json:"entityType"`
	EntityID   *string         `json:"entityId"`
	Summary    string          `json:"summary"`
	Before     json.RawMessage `json:"-"`
	After      json.RawMessage `json:"-"`
	UndoneAt   *time.Time      `json:"undoneAt"`
	CreatedAt  time.Time       `json:"createdAt"`
}

func (a Activity) undoable() bool { return a.UndoneAt == nil && a.Action != actionUndo }

// MarshalJSON adds canUndo for the page.
func (a Activity) MarshalJSON() ([]byte, error) {
	type plain Activity
	return json.Marshal(struct {
		plain
		CanUndo bool `json:"canUndo"`
	}{plain(a), a.undoable()})
}

// ChatMessage is one row of home.chat_messages.
type ChatMessage struct {
	ID         string        `json:"id"`
	ThreadID   string        `json:"threadId"`
	Role       string        `json:"role"`
	AuthorSub  string        `json:"-"`
	AuthorName string        `json:"authorName"`
	Content    string        `json:"content"`
	ToolCalls  []ToolOutcome `json:"toolCalls"`
	BatchID    *string       `json:"batchId"`
	Model      string        `json:"model"`
	CreatedAt  time.Time     `json:"createdAt"`
}

// ToolOutcome is what the chat shows about one tool call.
type ToolOutcome struct {
	Name    string   `json:"name"`
	OK      bool     `json:"ok"`
	Changes []string `json:"changes"`
	Error   string   `json:"error,omitempty"`
}

// CalendarToken is one row of home.calendar_tokens. Hash never leaves the process.
type CalendarToken struct {
	ID        string     `json:"id"`
	Label     string     `json:"label"`
	Hash      string     `json:"-"`
	CreatedBy string     `json:"-"`
	CreatedAt time.Time  `json:"createdAt"`
	RevokedAt *time.Time `json:"revokedAt"`
}

// Error is a failure that the caller may read. Any other error becomes a plain 500.
type Error struct {
	Status  int
	Message string
}

func (e *Error) Error() string { return e.Message }

func badRequest(format string, args ...any) error {
	return &Error{http.StatusBadRequest, fmt.Sprintf(format, args...)}
}

func conflict(format string, args ...any) error {
	return &Error{http.StatusConflict, fmt.Sprintf(format, args...)}
}

func notFound(what string) error {
	return &Error{http.StatusNotFound, what + " not found"}
}

// Opt tells a field that is absent from one that is null.
type Opt[T any] struct {
	Set   bool
	Value *T
}

func some[T any](v T) Opt[T] { return Opt[T]{Set: true, Value: &v} }

// UnmarshalJSON runs only for a field that is present.
func (o *Opt[T]) UnmarshalJSON(b []byte) error {
	o.Set, o.Value = true, nil
	if bytes.Equal(b, []byte("null")) {
		return nil
	}
	o.Value = new(T)
	return json.Unmarshal(b, o.Value)
}

// TaskPatch has the fields that a caller may set. An absent field stays as it
// is, and null clears an optional one.
type TaskPatch struct {
	Title           Opt[string]    `json:"title"`
	Description     Opt[string]    `json:"description"`
	AreaID          Opt[string]    `json:"areaId"`
	Status          Opt[string]    `json:"status"`
	Owner           Opt[string]    `json:"owner"`
	ExecutionMode   Opt[string]    `json:"executionMode"`
	Urgency         Opt[int]       `json:"urgency"`
	Impact          Opt[int]       `json:"impact"`
	EffortMinutes   Opt[int]       `json:"effortMinutes"`
	CostMinPence    Opt[int]       `json:"costMinPence"`
	CostMaxPence    Opt[int]       `json:"costMaxPence"`
	ActualCostPence Opt[int]       `json:"actualCostPence"`
	DueDate         Opt[string]    `json:"dueDate"`
	TargetDate      Opt[string]    `json:"targetDate"`
	RemindAt        Opt[time.Time] `json:"remindAt"`
	RecurrenceDays  Opt[int]       `json:"recurrenceDays"`
	BlockedByID     Opt[string]    `json:"blockedById"`
}

func (p TaskPatch) apply(t *Task) error {
	required := func(name string, field *string, o Opt[string]) error {
		if !o.Set {
			return nil
		}
		if o.Value == nil {
			return badRequest("%s cannot be null", name)
		}
		*field = *o.Value
		return nil
	}
	requiredInt := func(name string, field *int, o Opt[int]) error {
		if !o.Set {
			return nil
		}
		if o.Value == nil {
			return badRequest("%s cannot be null", name)
		}
		*field = *o.Value
		return nil
	}
	for _, err := range []error{
		required("title", &t.Title, p.Title),
		required("description", &t.Description, p.Description),
		required("status", &t.Status, p.Status),
		required("owner", &t.Owner, p.Owner),
		required("executionMode", &t.ExecutionMode, p.ExecutionMode),
		requiredInt("urgency", &t.Urgency, p.Urgency),
		requiredInt("impact", &t.Impact, p.Impact),
	} {
		if err != nil {
			return err
		}
	}
	optional(&t.AreaID, p.AreaID)
	optional(&t.EffortMinutes, p.EffortMinutes)
	optional(&t.CostMinPence, p.CostMinPence)
	optional(&t.CostMaxPence, p.CostMaxPence)
	optional(&t.ActualCostPence, p.ActualCostPence)
	optional(&t.DueDate, p.DueDate)
	optional(&t.TargetDate, p.TargetDate)
	optional(&t.RecurrenceDays, p.RecurrenceDays)
	optional(&t.BlockedByID, p.BlockedByID)
	if p.RemindAt.Set {
		t.RemindAt = nil
		if p.RemindAt.Value != nil {
			at := p.RemindAt.Value.UTC().Truncate(time.Second)
			t.RemindAt = &at
		}
	}
	return t.validate()
}

func optional[T any](field **T, o Opt[T]) {
	if o.Set {
		*field = o.Value
	}
}

func (t *Task) validate() error {
	t.Title = strings.Join(strings.Fields(t.Title), " ")
	if t.Title == "" {
		return badRequest("title is empty")
	}
	if utf8.RuneCountInString(t.Title) > 200 {
		return badRequest("title is longer than 200 characters")
	}
	if utf8.RuneCountInString(t.Description) > 10_000 {
		return badRequest("description is longer than 10,000 characters")
	}
	if strings.ContainsRune(t.Title+t.Description, 0) {
		return badRequest("text has a null character")
	}
	for _, c := range []struct {
		name, value string
		allowed     []string
	}{
		{"status", t.Status, statuses},
		{"owner", t.Owner, owners},
		{"executionMode", t.ExecutionMode, executionModes},
	} {
		if !slices.Contains(c.allowed, c.value) {
			return badRequest("%s must be one of %s", c.name, strings.Join(c.allowed, ", "))
		}
	}
	if t.Urgency < 1 || t.Urgency > 4 {
		return badRequest("urgency must be 1 to 4")
	}
	if t.Impact < 1 || t.Impact > 3 {
		return badRequest("impact must be 1 to 3")
	}
	for _, c := range []struct {
		name      string
		value     *int
		low, high int
	}{
		{"effortMinutes", t.EffortMinutes, 0, maxEffort},
		{"costMinPence", t.CostMinPence, 0, maxPence},
		{"costMaxPence", t.CostMaxPence, 0, maxPence},
		{"actualCostPence", t.ActualCostPence, 0, maxPence},
		{"recurrenceDays", t.RecurrenceDays, 1, 3650},
	} {
		if c.value != nil && (*c.value < c.low || *c.value > c.high) {
			return badRequest("%s must be %d to %d", c.name, c.low, c.high)
		}
	}
	if t.CostMinPence != nil && t.CostMaxPence != nil && *t.CostMinPence > *t.CostMaxPence {
		return badRequest("the lowest cost is above the highest cost")
	}
	for name, value := range map[string]*string{"dueDate": t.DueDate, "targetDate": t.TargetDate} {
		if value == nil {
			continue
		}
		if d, err := time.Parse(dateLayout, *value); err != nil || !saneYear(d) {
			return badRequest("%s must be a date such as 2027-01-31", name)
		}
	}
	if t.RemindAt != nil && !saneYear(*t.RemindAt) {
		return badRequest("remindAt is out of range")
	}
	for name, value := range map[string]*string{"areaId": t.AreaID, "blockedById": t.BlockedByID} {
		if value != nil && !isUUID(*value) {
			return badRequest("%s is not an id", name)
		}
	}
	return nil
}

func saneYear(t time.Time) bool { return t.Year() >= 2000 && t.Year() <= 2100 }

var uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

func isUUID(s string) bool { return uuidPattern.MatchString(s) }

// newID returns a random version 4 UUID.
func newID() string {
	var b [16]byte
	rand.Read(b[:]) // never fails: crypto/rand stops the process instead
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func ptr[T any](v T) *T { return &v }

func addDays(date string, days int) string {
	d, err := time.Parse(dateLayout, date)
	if err != nil {
		return date
	}
	return d.AddDate(0, 0, days).Format(dateLayout)
}

func daysBetween(from, to string) int {
	a, errA := time.Parse(dateLayout, from)
	b, errB := time.Parse(dateLayout, to)
	if errA != nil || errB != nil {
		return 0
	}
	return int(b.Sub(a).Hours() / 24)
}

// parseWhen reads a moment: RFC 3339, a London wall-clock time, or a date,
// which means 09:00 in London.
func parseWhen(s string, loc *time.Location) (time.Time, error) {
	s = strings.TrimSpace(s)
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC(), nil
	}
	for _, layout := range []string{"2006-01-02T15:04:05", "2006-01-02T15:04", "2006-01-02 15:04"} {
		if t, err := time.ParseInLocation(layout, s, loc); err == nil {
			return t.UTC(), nil
		}
	}
	d, err := time.Parse(dateLayout, s)
	if err != nil {
		return time.Time{}, badRequest("%q is not a date or a time", s)
	}
	return morningOf(d, loc), nil
}

func morningOf(d time.Time, loc *time.Location) time.Time {
	return time.Date(d.Year(), d.Month(), d.Day(), 9, 0, 0, 0, loc).UTC()
}
