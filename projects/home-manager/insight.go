package homemanager

import (
	"cmp"
	"fmt"
	"slices"
	"time"
)

const quickWinMinutes = 60

// Reason is one line of a priority score.
type Reason struct {
	Label  string `json:"label"`
	Points int    `json:"points"`
}

// TaskView is a task and the values that the page derives its order from.
type TaskView struct {
	Task
	AreaName        string   `json:"areaName"`
	BlockedByTitle  string   `json:"blockedByTitle"`
	Blocked         bool     `json:"blocked"`
	Overdue         bool     `json:"overdue"`
	PriorityScore   int      `json:"priorityScore"`
	PriorityReasons []Reason `json:"priorityReasons"`
}

var (
	urgencyWords = []string{"", "Low", "Normal", "High", "Urgent"}
	impactWords  = []string{"", "Small", "Medium", "Large"}
)

// priority scores a task from 0 to 100. The reasons add up to the score, except
// where the floor of 0 applies.
func priority(t Task, blocked bool, today string) (int, []Reason) {
	reasons := []Reason{
		{urgencyWords[t.Urgency] + " urgency", 10 * t.Urgency},
		{impactWords[t.Impact] + " impact", 10 * t.Impact},
	}
	add := func(label string, points int) { reasons = append(reasons, Reason{label, points}) }
	if t.DueDate != nil {
		switch days := daysBetween(today, *t.DueDate); {
		case days < 0:
			add("Overdue", 20)
		case days <= 2:
			add("Due within 2 days", 15)
		case days <= 7:
			add("Due within 7 days", 10)
		case days <= 30:
			add("Due within 30 days", 5)
		}
	} else if t.TargetDate != nil && daysBetween(today, *t.TargetDate) <= 7 {
		add("Target date is near or past", 5)
	}
	if t.EffortMinutes != nil && *t.EffortMinutes <= quickWinMinutes {
		add("Quick win, 1 hour or less", 10)
	}
	if blocked {
		add("Blocked by another task", -25)
	}
	if t.Status == statusWaiting {
		add("Waiting on someone", -10)
	}
	score := 0
	for _, r := range reasons {
		score += r.Points
	}
	return max(score, 0), reasons
}

// viewTasks returns the tasks by priority, highest first.
func viewTasks(tasks []Task, areas []Area, today string) []TaskView {
	areaNames := make(map[string]string, len(areas))
	for _, a := range areas {
		areaNames[a.ID] = a.Name
	}
	byID := make(map[string]Task, len(tasks))
	for _, t := range tasks {
		byID[t.ID] = t
	}
	views := make([]TaskView, 0, len(tasks))
	for _, t := range tasks {
		v := TaskView{Task: t}
		if t.AreaID != nil {
			v.AreaName = areaNames[*t.AreaID]
		}
		if t.BlockedByID != nil {
			if blocker, ok := byID[*t.BlockedByID]; ok {
				v.BlockedByTitle = blocker.Title
				v.Blocked = blocker.open()
			}
		}
		v.Overdue = t.open() && t.DueDate != nil && *t.DueDate < today
		v.PriorityScore, v.PriorityReasons = priority(t, v.Blocked, today)
		views = append(views, v)
	}
	slices.SortStableFunc(views, func(a, b TaskView) int {
		return cmp.Or(
			cmp.Compare(b.PriorityScore, a.PriorityScore),
			cmp.Compare(dateOr(a.DueDate), dateOr(b.DueDate)),
			a.CreatedAt.Compare(b.CreatedAt),
			cmp.Compare(a.ID, b.ID),
		)
	})
	return views
}

func dateOr(d *string) string {
	if d == nil {
		return "9999-12-31"
	}
	return *d
}

// Reminders is the inbox. Each open task is in one list at most.
type Reminders struct {
	Overdue           []TaskView `json:"overdue"`
	Today             []TaskView `json:"today"`
	ThisWeek          []TaskView `json:"thisWeek"`
	Upcoming          []TaskView `json:"upcoming"`
	UnscheduledUrgent []TaskView `json:"unscheduledUrgent"`
}

// remindersOf sorts open tasks into the inbox. A reminder in the future decides
// the day, so a snooze moves an overdue task out of the way until then.
func remindersOf(views []TaskView, now time.Time, loc *time.Location) Reminders {
	r := Reminders{[]TaskView{}, []TaskView{}, []TaskView{}, []TaskView{}, []TaskView{}}
	today := now.In(loc).Format(dateLayout)
	when := map[string]string{}
	for _, v := range views {
		if !v.open() {
			continue
		}
		var day string
		switch {
		case v.RemindAt != nil && v.RemindAt.After(now):
			day = v.RemindAt.In(loc).Format(dateLayout)
		case v.Overdue:
			r.Overdue = append(r.Overdue, v)
			continue
		case v.RemindAt != nil:
			day = today
		case v.DueDate != nil:
			day = *v.DueDate
		case v.TargetDate != nil:
			day = max(*v.TargetDate, today)
		default:
			if v.Urgency >= 3 {
				r.UnscheduledUrgent = append(r.UnscheduledUrgent, v)
			}
			continue
		}
		when[v.ID] = day
		switch {
		case day <= today:
			r.Today = append(r.Today, v)
		case day <= addDays(today, 7):
			r.ThisWeek = append(r.ThisWeek, v)
		default:
			r.Upcoming = append(r.Upcoming, v)
		}
	}
	slices.SortStableFunc(r.Overdue, func(a, b TaskView) int { return cmp.Compare(*a.DueDate, *b.DueDate) })
	for _, list := range [][]TaskView{r.ThisWeek, r.Upcoming} {
		slices.SortStableFunc(list, func(a, b TaskView) int { return cmp.Compare(when[a.ID], when[b.ID]) })
	}
	return r
}

// Totals adds up the open tasks. ActualCostPence and EstimatePence also count
// the done ones, so that the two compare the same work.
type Totals struct {
	EffortMinutes   int64 `json:"effortMinutes"`
	CostMinPence    int64 `json:"costMinPence"`
	CostMaxPence    int64 `json:"costMaxPence"`
	ActualCostPence int64 `json:"actualCostPence"`
	EstimatePence   int64 `json:"estimatePence"`
}

func (s *Totals) add(t Task) {
	low, high, _ := t.costRange()
	s.EstimatePence += (int64(low) + int64(high)) / 2
	if t.ActualCostPence != nil {
		s.ActualCostPence += int64(*t.ActualCostPence)
	}
	if !t.open() {
		return
	}
	s.CostMinPence += int64(low)
	s.CostMaxPence += int64(high)
	if t.EffortMinutes != nil {
		s.EffortMinutes += int64(*t.EffortMinutes)
	}
}

// Group is the totals of one area or one way to get work done.
type Group struct {
	Key   string `json:"key"`
	Name  string `json:"name"`
	Open  int    `json:"open"`
	Done  int    `json:"done"`
	Total Totals `json:"totals"`
}

func (g *Group) add(t Task) {
	if t.open() {
		g.Open++
	} else {
		g.Done++
	}
	g.Total.add(t)
}

// Counts has the headline numbers.
type Counts struct {
	Open         int `json:"open"`
	Overdue      int `json:"overdue"`
	Snoozed      int `json:"snoozed"` // overdue, with a reminder in the future
	DueThisWeek  int `json:"dueThisWeek"`
	Urgent       int `json:"urgent"`
	DoneThisWeek int `json:"doneThisWeek"`
}

// Summary is the landing page.
type Summary struct {
	Counts           Counts     `json:"counts"`
	Totals           Totals     `json:"totals"`
	OverdueTasks     []TaskView `json:"overdueTasks"`
	DueSoonTasks     []TaskView `json:"dueSoonTasks"`
	TopPriorityTasks []TaskView `json:"topPriorityTasks"`
	ByArea           []Group    `json:"byArea"`
	ByMode           []Group    `json:"byMode"`
	RecentActivity   []Activity `json:"recentActivity"`
}

// summarize counts every task that is not archived.
func summarize(views []TaskView, areas []Area, recent []Activity, now time.Time, loc *time.Location) Summary {
	today := now.In(loc).Format(dateLayout)
	s := Summary{TopPriorityTasks: []TaskView{}, RecentActivity: recent}
	s.ByArea = make([]Group, 0, len(areas)+1)
	areaAt := map[string]int{}
	for i, a := range areas {
		areaAt[a.ID] = i
		s.ByArea = append(s.ByArea, Group{Key: a.ID, Name: a.Name})
	}
	noArea := Group{Name: "No area"}
	s.ByMode = []Group{
		{Key: "diy", Name: "DIY"},
		{Key: "contractor", Name: "Contractor"},
		{Key: "purchase", Name: "Purchase"},
		{Key: "admin", Name: "Admin"},
	}
	for _, v := range views {
		if v.Status == statusArchived {
			continue
		}
		s.Totals.add(v.Task)
		group := &noArea
		if v.AreaID != nil {
			if i, ok := areaAt[*v.AreaID]; ok {
				group = &s.ByArea[i]
			}
		}
		group.add(v.Task)
		s.ByMode[slices.Index(executionModes, v.ExecutionMode)].add(v.Task)
		if !v.open() {
			if v.CompletedAt != nil && now.Sub(*v.CompletedAt) < 7*24*time.Hour {
				s.Counts.DoneThisWeek++
			}
			continue
		}
		s.Counts.Open++
		if v.Urgency == 4 {
			s.Counts.Urgent++
		}
		if v.Overdue {
			s.Counts.Overdue++
			if v.RemindAt != nil && v.RemindAt.After(now) {
				s.Counts.Snoozed++
			}
		} else if v.DueDate != nil && *v.DueDate <= addDays(today, 7) {
			s.Counts.DueThisWeek++
		}
		if !v.Blocked && len(s.TopPriorityTasks) < 8 {
			s.TopPriorityTasks = append(s.TopPriorityTasks, v)
		}
	}
	if noArea.Open+noArea.Done > 0 {
		s.ByArea = append(s.ByArea, noArea)
	}
	inbox := remindersOf(views, now, loc)
	s.OverdueTasks = inbox.Overdue
	s.DueSoonTasks = append(inbox.Today, inbox.ThisWeek...)
	return s
}

func pounds(pence int64) string {
	if pence%100 == 0 {
		return fmt.Sprintf("£%d", pence/100)
	}
	return fmt.Sprintf("£%d.%02d", pence/100, pence%100)
}

func hours(minutes int) string {
	switch h, m := minutes/60, minutes%60; {
	case h == 0:
		return fmt.Sprintf("%dm", m)
	case m == 0:
		return fmt.Sprintf("%dh", h)
	default:
		return fmt.Sprintf("%dh %dm", h, m)
	}
}
