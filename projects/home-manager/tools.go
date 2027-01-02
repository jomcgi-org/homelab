package homemanager

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"time"
)

const maxToolTasks = 50

// listFilters are the values of the status filter of list_tasks.
var listFilters = []string{"open", statusDone, statusArchived, "all"}

func (t Task) matches(filter string) bool {
	switch filter {
	case "all":
		return true
	case "", "open":
		return t.open()
	}
	return t.Status == filter
}

// toolSchemas is the list of tools in the OpenAI format. Money is in pounds
// here, because a model makes fewer errors with pounds than with pence.
var toolSchemas = buildToolSchemas()

func buildToolSchemas() json.RawMessage {
	type object = map[string]any
	str := func(description string) object { return object{"type": "string", "description": description} }
	num := func(description string) object {
		return object{"type": []string{"number", "null"}, "description": description, "minimum": 0}
	}
	enum := func(values []string, description string) object {
		return object{"type": "string", "enum": values, "description": description}
	}
	nullable := func(description string) object {
		return object{"type": []string{"string", "null"}, "description": description}
	}
	fields := func() object {
		return object{
			"title":           str("Short action, such as \"Fix the dripping bathroom tap\""),
			"description":     str("Notes: steps, materials, measurements"),
			"area":            nullable("Name of an existing area"),
			"status":          enum(statuses, "todo unless the work has started"),
			"owner":           enum(owners, "Who does it. either when nobody is named"),
			"execution_mode":  enum(executionModes, "diy, contractor (a tradesperson), purchase (buying a thing) or admin (calls, forms, bookings)"),
			"urgency":         object{"type": "integer", "minimum": 1, "maximum": 4, "description": "1 low, 2 normal, 3 high, 4 urgent"},
			"impact":          object{"type": "integer", "minimum": 1, "maximum": 3, "description": "1 small, 2 medium, 3 large"},
			"effort_minutes":  object{"type": []string{"integer", "null"}, "minimum": 0, "description": "Hands-on time of Joe and Anna, in minutes"},
			"cost_min_gbp":    num("Lowest likely cost in pounds"),
			"cost_max_gbp":    num("Highest likely cost in pounds"),
			"actual_cost_gbp": num("What it cost in pounds, once paid"),
			"due_date":        nullable("Hard deadline, YYYY-MM-DD"),
			"target_date":     nullable("The day they would like it done, YYYY-MM-DD"),
			"remind_at":       nullable("Reminder, YYYY-MM-DDTHH:MM in London time"),
			"recurrence_days": object{"type": []string{"integer", "null"}, "minimum": 1, "description": "Repeat every this many days"},
			"blocked_by":      nullable("Id of the task that must be done first"),
		}
	}
	tool := func(name, description string, properties object, required ...string) object {
		if required == nil {
			required = []string{}
		}
		return object{"type": "function", "function": object{
			"name": name, "description": description,
			"parameters": object{
				"type": "object", "properties": properties, "required": required, "additionalProperties": false,
			},
		}}
	}
	newTask := fields()
	newTask["blocked_by_index"] = object{
		"type": "integer", "minimum": 0,
		"description": "Position in this list, from 0, of an earlier task that must be done first",
	}
	changed := fields()
	changed["id"] = str("Id of the task, from list_tasks")
	id := object{"id": str("Id of the task, from list_tasks")}
	completed := object{"id": id["id"], "actual_cost_gbp": num("What it cost in pounds, if they said so")}

	raw, err := json.Marshal([]object{
		tool("list_areas", "List the areas with their open work.", object{}),
		tool("create_area", "Add a room or topic.", object{"name": str("Name of the new area")}, "name"),
		tool("list_tasks", "List tasks, highest priority first. Call this before you change or complete a task.", object{
			"status":             enum(listFilters, "open by default. done has no archived tasks"),
			"area":               str("Name of an area"),
			"owner":              enum(owners, ""),
			"query":              str("Words in the title or the notes"),
			"max_effort_minutes": object{"type": "integer", "description": "Only tasks with a known effort up to this"},
			"max_cost_gbp":       object{"type": "number", "description": "Only tasks with a known highest cost up to this"},
		}),
		tool("create_tasks", "Add one or more tasks in one step. Use one call for a whole list.", object{
			"tasks": object{"type": "array", "minItems": 1, "maxItems": maxToolTasks, "items": object{
				"type": "object", "properties": newTask, "required": []string{"title"}, "additionalProperties": false,
			}},
		}, "tasks"),
		tool("update_task", "Change fields of one task. Send only the fields that change. null clears a field.", changed, "id"),
		tool("complete_task", "Mark a task as done. A recurring task gets its next occurrence.", completed, "id"),
		tool("delete_task", "Delete a task that was a mistake or a duplicate. Use complete_task for finished work.", id, "id"),
		tool("budget_and_time_summary", "Totals of cost and time, by area and by execution mode.", object{}),
	})
	if err != nil {
		panic(err)
	}
	return raw
}

type toolTask struct {
	ID             string       `json:"id"`
	Title          Opt[string]  `json:"title"`
	Description    Opt[string]  `json:"description"`
	Area           Opt[string]  `json:"area"`
	Status         Opt[string]  `json:"status"`
	Owner          Opt[string]  `json:"owner"`
	ExecutionMode  Opt[string]  `json:"execution_mode"`
	Urgency        Opt[int]     `json:"urgency"`
	Impact         Opt[int]     `json:"impact"`
	EffortMinutes  Opt[int]     `json:"effort_minutes"`
	CostMin        Opt[float64] `json:"cost_min_gbp"`
	CostMax        Opt[float64] `json:"cost_max_gbp"`
	ActualCost     Opt[float64] `json:"actual_cost_gbp"`
	DueDate        Opt[string]  `json:"due_date"`
	TargetDate     Opt[string]  `json:"target_date"`
	RemindAt       Opt[string]  `json:"remind_at"`
	RecurrenceDays Opt[int]     `json:"recurrence_days"`
	BlockedBy      Opt[string]  `json:"blocked_by"`
	BlockedByIndex *int         `json:"blocked_by_index"`
}

func pence(o Opt[float64]) (Opt[int], error) {
	if o.Value == nil {
		return Opt[int]{Set: o.Set}, nil
	}
	v := math.Round(*o.Value * 100)
	if v < 0 || v > maxPence {
		return Opt[int]{}, badRequest("a cost must be £0 to £%d", maxPence/100)
	}
	return some(int(v)), nil
}

func findArea(areas []Area, name string) (Area, error) {
	names := make([]string, 0, len(areas))
	for _, a := range areas {
		if strings.EqualFold(a.Name, strings.TrimSpace(name)) {
			return a, nil
		}
		names = append(names, a.Name)
	}
	return Area{}, badRequest("no area is called %q. The areas are: %s. Use create_area for a new one", name, strings.Join(names, ", "))
}

func (t toolTask) patch(areas []Area, loc *time.Location) (TaskPatch, error) {
	p := TaskPatch{
		Title: t.Title, Description: t.Description, Status: t.Status, Owner: t.Owner, ExecutionMode: t.ExecutionMode,
		Urgency: t.Urgency, Impact: t.Impact, EffortMinutes: t.EffortMinutes, DueDate: t.DueDate, TargetDate: t.TargetDate,
		RecurrenceDays: t.RecurrenceDays, BlockedByID: t.BlockedBy,
	}
	var errs [3]error
	p.CostMinPence, errs[0] = pence(t.CostMin)
	p.CostMaxPence, errs[1] = pence(t.CostMax)
	p.ActualCostPence, errs[2] = pence(t.ActualCost)
	if err := errors.Join(errs[:]...); err != nil {
		return p, badRequest("%s", err)
	}
	p.AreaID.Set = t.Area.Set
	if t.Area.Value != nil {
		area, err := findArea(areas, *t.Area.Value)
		if err != nil {
			return p, err
		}
		p.AreaID.Value = &area.ID
	}
	p.RemindAt.Set = t.RemindAt.Set
	if t.RemindAt.Value != nil {
		at, err := parseWhen(*t.RemindAt.Value, loc)
		if err != nil {
			return p, err
		}
		p.RemindAt.Value = &at
	}
	return p, nil
}

func strictJSON(raw []byte, into any) error {
	if len(bytes.TrimSpace(raw)) == 0 {
		raw = []byte("{}")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		return badRequest("the JSON is not valid: %s", strings.TrimPrefix(err.Error(), "json: "))
	}
	if dec.More() {
		return badRequest("the JSON has more than one value")
	}
	return nil
}

// runTool runs one tool call. It returns the text for the model and the outcome
// for the page.
func (s *Service) runTool(ctx context.Context, actor Actor, name, arguments string) (string, ToolOutcome) {
	outcome := ToolOutcome{Name: name, Changes: []string{}}
	result, err := s.dispatchTool(ctx, actor, name, []byte(arguments), &outcome)
	if err != nil {
		outcome.Changes = []string{}
		outcome.Error = "The change did not work."
		if e, ok := err.(*Error); ok {
			outcome.Error = e.Message
		} else {
			slog.Error("chat tool failed", "tool", name, "error", err)
		}
		result = map[string]any{"error": outcome.Error}
	}
	outcome.OK = err == nil
	raw, err := json.Marshal(result)
	if err != nil {
		slog.Error("encode tool result", "tool", name, "error", err)
		return `{"error":"internal error"}`, outcome
	}
	return string(raw), outcome
}

func (s *Service) dispatchTool(ctx context.Context, actor Actor, name string, arguments []byte, outcome *ToolOutcome) (any, error) {
	changed := func(c Change) any {
		if c.ActivityID == "" {
			return map[string]any{"result": "nothing changed", "id": c.Task.ID}
		}
		outcome.Changes = append(outcome.Changes, c.Summary)
		return map[string]any{"result": c.Summary, "id": c.Task.ID}
	}
	switch name {
	case "list_areas":
		if err := strictJSON(arguments, &struct{}{}); err != nil {
			return nil, err
		}
		summary, err := s.Summary(ctx)
		if err != nil {
			return nil, err
		}
		type row struct {
			Name      string `json:"name"`
			OpenTasks int    `json:"open_tasks"`
		}
		rows := []row{}
		for _, g := range summary.ByArea {
			if g.Key != "" {
				rows = append(rows, row{g.Name, g.Open})
			}
		}
		return rows, nil

	case "create_area":
		var in struct {
			Name string `json:"name"`
		}
		if err := strictJSON(arguments, &in); err != nil {
			return nil, err
		}
		area, _, summary, err := s.CreateArea(ctx, actor, in.Name)
		if err != nil {
			return nil, err
		}
		outcome.Changes = append(outcome.Changes, summary)
		return map[string]any{"result": summary, "name": area.Name}, nil

	case "list_tasks":
		return s.toolListTasks(ctx, arguments)

	case "create_tasks":
		var in struct {
			Tasks []toolTask `json:"tasks"`
		}
		if err := strictJSON(arguments, &in); err != nil {
			return nil, err
		}
		if len(in.Tasks) == 0 || len(in.Tasks) > maxToolTasks {
			return nil, badRequest("give 1 to %d tasks", maxToolTasks)
		}
		areas, err := s.Areas(ctx)
		if err != nil {
			return nil, err
		}
		items := make([]NewTask, 0, len(in.Tasks))
		for i, t := range in.Tasks {
			patch, err := t.patch(areas, s.loc)
			if err != nil {
				return nil, badRequest("task %d: %s", i, err)
			}
			items = append(items, NewTask{patch, t.BlockedByIndex})
		}
		changes, err := s.CreateTasks(ctx, actor, items)
		if err != nil {
			return nil, err
		}
		created := make([]any, 0, len(changes))
		for _, c := range changes {
			created = append(created, changed(c))
		}
		return map[string]any{"created": created}, nil

	case "update_task":
		var in toolTask
		if err := strictJSON(arguments, &in); err != nil {
			return nil, err
		}
		areas, err := s.Areas(ctx)
		if err != nil {
			return nil, err
		}
		patch, err := in.patch(areas, s.loc)
		if err != nil {
			return nil, err
		}
		return s.toolChange(in.ID, changed, func() (Change, error) { return s.UpdateTask(ctx, actor, in.ID, patch) })

	case "complete_task":
		var in struct {
			ID         string       `json:"id"`
			ActualCost Opt[float64] `json:"actual_cost_gbp"`
		}
		if err := strictJSON(arguments, &in); err != nil {
			return nil, err
		}
		cost, err := pence(in.ActualCost)
		if err != nil {
			return nil, err
		}
		cost.Set = cost.Value != nil
		return s.toolChange(in.ID, changed, func() (Change, error) {
			return s.CompleteTask(ctx, actor, in.ID, TaskPatch{ActualCostPence: cost})
		})

	case "delete_task":
		var in struct {
			ID string `json:"id"`
		}
		if err := strictJSON(arguments, &in); err != nil {
			return nil, err
		}
		return s.toolChange(in.ID, changed, func() (Change, error) { return s.DeleteTask(ctx, actor, in.ID) })

	case "budget_and_time_summary":
		if err := strictJSON(arguments, &struct{}{}); err != nil {
			return nil, err
		}
		return s.toolBudget(ctx)
	}
	return nil, badRequest("there is no tool called %q", name)
}

func (s *Service) toolChange(id string, changed func(Change) any, run func() (Change, error)) (any, error) {
	if !isUUID(id) {
		return nil, badRequest("%q is not a task id. Get the id from list_tasks", id)
	}
	c, err := run()
	if err != nil {
		return nil, err
	}
	return changed(c), nil
}

func gbp(p *int) *float64 {
	if p == nil {
		return nil
	}
	return ptr(float64(*p) / 100)
}

func (s *Service) toolListTasks(ctx context.Context, arguments []byte) (any, error) {
	var in struct {
		Status    string   `json:"status"`
		Area      string   `json:"area"`
		Owner     string   `json:"owner"`
		Query     string   `json:"query"`
		MaxEffort *int     `json:"max_effort_minutes"`
		MaxCost   *float64 `json:"max_cost_gbp"`
	}
	if err := strictJSON(arguments, &in); err != nil {
		return nil, err
	}
	if in.Status != "" && !slices.Contains(listFilters, in.Status) {
		return nil, badRequest("status must be one of %s", strings.Join(listFilters, ", "))
	}
	views, areas, err := s.Views(ctx)
	if err != nil {
		return nil, err
	}
	areaID := ""
	if in.Area != "" {
		area, err := findArea(areas, in.Area)
		if err != nil {
			return nil, err
		}
		areaID = area.ID
	}
	type row struct {
		ID             string   `json:"id"`
		Title          string   `json:"title"`
		Notes          string   `json:"notes,omitempty"`
		Area           string   `json:"area,omitempty"`
		Status         string   `json:"status"`
		Owner          string   `json:"owner"`
		Mode           string   `json:"execution_mode"`
		Urgency        int      `json:"urgency"`
		Impact         int      `json:"impact"`
		Priority       int      `json:"priority_score"`
		EffortMinutes  *int     `json:"effort_minutes,omitempty"`
		CostMin        *float64 `json:"cost_min_gbp,omitempty"`
		CostMax        *float64 `json:"cost_max_gbp,omitempty"`
		ActualCost     *float64 `json:"actual_cost_gbp,omitempty"`
		DueDate        *string  `json:"due_date,omitempty"`
		TargetDate     *string  `json:"target_date,omitempty"`
		RemindAt       string   `json:"remind_at,omitempty"`
		RecurrenceDays *int     `json:"recurrence_days,omitempty"`
		BlockedBy      string   `json:"blocked_by,omitempty"`
	}
	const maxRows = 100
	rows, matches := []row{}, 0
	for _, v := range views {
		_, high, costKnown := v.costRange()
		if !v.matches(in.Status) ||
			areaID != "" && (v.AreaID == nil || *v.AreaID != areaID) ||
			in.Owner != "" && v.Owner != in.Owner ||
			in.Query != "" && !strings.Contains(strings.ToLower(v.Title+" "+v.Description), strings.ToLower(in.Query)) ||
			in.MaxEffort != nil && (v.EffortMinutes == nil || *v.EffortMinutes > *in.MaxEffort) ||
			in.MaxCost != nil && (!costKnown || float64(high)/100 > *in.MaxCost) {
			continue
		}
		if matches++; len(rows) == maxRows {
			continue
		}
		r := row{
			ID: v.ID, Title: v.Title, Area: v.AreaName, Status: v.Status, Owner: v.Owner, Mode: v.ExecutionMode,
			Urgency: v.Urgency, Impact: v.Impact, Priority: v.PriorityScore, EffortMinutes: v.EffortMinutes,
			CostMin: gbp(v.CostMinPence), CostMax: gbp(v.CostMaxPence), ActualCost: gbp(v.ActualCostPence),
			DueDate: v.DueDate, TargetDate: v.TargetDate, RecurrenceDays: v.RecurrenceDays,
		}
		if notes := []rune(v.Description); len(notes) > 400 {
			r.Notes = string(notes[:400]) + "…"
		} else {
			r.Notes = v.Description
		}
		if v.RemindAt != nil {
			r.RemindAt = v.RemindAt.In(s.loc).Format("2006-01-02T15:04")
		}
		if v.Blocked {
			r.BlockedBy = fmt.Sprintf("%s (%s)", v.BlockedByTitle, *v.BlockedByID)
		}
		rows = append(rows, r)
	}
	return map[string]any{"tasks": rows, "matches": matches}, nil
}

func (s *Service) toolBudget(ctx context.Context) (any, error) {
	summary, err := s.Summary(ctx)
	if err != nil {
		return nil, err
	}
	type row struct {
		Name          string  `json:"name"`
		OpenTasks     int     `json:"open_tasks"`
		EffortMinutes int64   `json:"open_effort_minutes"`
		CostMin       float64 `json:"open_cost_min_gbp"`
		CostMax       float64 `json:"open_cost_max_gbp"`
		Spent         float64 `json:"spent_gbp"`
	}
	rowOf := func(name string, open int, t Totals) row {
		return row{name, open, t.EffortMinutes, float64(t.CostMinPence) / 100, float64(t.CostMaxPence) / 100, float64(t.ActualCostPence) / 100}
	}
	rows := func(groups []Group) []row {
		out := []row{}
		for _, g := range groups {
			if g.Open+g.Done > 0 {
				out = append(out, rowOf(g.Name, g.Open, g.Total))
			}
		}
		return out
	}
	return map[string]any{
		"total": rowOf("All", summary.Counts.Open, summary.Totals), "by_area": rows(summary.ByArea), "by_mode": rows(summary.ByMode),
	}, nil
}
