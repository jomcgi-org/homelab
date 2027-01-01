package author_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/author/featuretest"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/conflict"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/roles"
)

const (
	featureID   = 100
	featureKey  = "HOME-100"
	featurePath = featuretest.Pool + "/feature=" + featureKey
	usd         = 1_000_000
	twoItems    = "Ship it.\n\n## Done when\n\n- [ ] The API answers.\n- [ ] The docs name it.\n"
)

type fakeRuns struct {
	started []author.WorkItemStart
	running map[string]bool
	taken   bool // another run has each work item
	stops   []string
	err     error
}

func (r *fakeRuns) StartWorkItem(_ context.Context, in author.WorkItemStart) (bool, error) {
	if r.err != nil || r.taken {
		return false, r.err
	}
	r.started = append(r.started, in)
	r.running[in.IssueKey] = true
	return true, nil
}

func (r *fakeRuns) StopWorkItem(_ context.Context, _, _, issueKey, by, reason string) error {
	r.stops = append(r.stops, issueKey+"|"+by+"|"+reason)
	r.running[issueKey] = false
	return nil
}

func (r *fakeRuns) WorkItemRunning(_ context.Context, _, _, issueKey string) (bool, error) {
	return r.running[issueKey], nil
}

type feature struct {
	*author.AuthorApplyActivities
	t         *testing.T
	tracker   *featuretest.Tracker
	meter     *featuretest.Meter
	artifacts *featuretest.Artifacts
	runs      *fakeRuns
	turns     int
}

func newFeature(t *testing.T) *feature {
	f := &feature{
		t: t, meter: featuretest.NewMeter(100 * usd), artifacts: featuretest.NewArtifacts(), runs: &fakeRuns{running: map[string]bool{}},
		tracker: featuretest.NewTracker(t, featuretest.Issue{ID: featureID, Title: "A feature", Description: twoItems}),
	}
	f.AuthorApplyActivities = &author.AuthorApplyActivities{
		Meter: f.meter, Artifacts: f.artifacts, WorkItems: f.runs, Tracker: &author.ItsaplanClient{BaseURL: f.tracker.URL, APIKey: "key"},
	}
	return f
}

// commit commits the intents of one turn.
func (f *feature) commit(purpose, intents string) author.OrchestratorTurnRef {
	f.turns++
	ref := author.OrchestratorTurnRef{TurnID: fmt.Sprintf("turn-%d", f.turns), FeatureKey: featureKey, Purpose: purpose}
	ref.ManifestSHA256 = f.artifacts.Commit(ref.TurnID, author.OrchestratorRole, document(featureKey, intents))
	return ref
}

func document(key, intents string) string {
	return fmt.Sprintf(`{"schema": %q, "feature_key": %q, "summary": "s", "intents": [%s]}`, author.OrchestratorIntentsSchema, key, intents)
}

func (f *feature) sync(intents string) (author.SyncFeatureSubtasksResult, error) {
	return f.SyncFeatureSubtasks(f.t.Context(), author.SyncFeatureSubtasksInput{
		Turn: f.commit(author.PurposePlan, intents), Project: "HOME", FeatureIssueID: featureID,
	})
}

func refused(t *testing.T, err error, kind string) {
	t.Helper()
	if got, _ := author.Refusal(err); got != kind {
		t.Fatalf("error = %v, want a refusal %s", err, kind)
	}
}

func TestReadOrchestratorIntentsVerifiesTheCommit(t *testing.T) {
	f := newFeature(t)
	good := document(featureKey, `{"kind": "start_work_item", "issue_key": "HOME-7"}`)
	read := func(ref author.OrchestratorTurnRef) error {
		_, err := f.ReadOrchestratorIntents(t.Context(), ref)
		return err
	}
	ref := author.OrchestratorTurnRef{TurnID: "t", FeatureKey: featureKey, Purpose: author.PurposeCoordinate}

	ref.ManifestSHA256 = f.artifacts.Commit("t", author.OrchestratorRole, "Here it is:\n```json\n"+good+"\n```")
	if err := read(ref); err != nil {
		t.Fatal(err)
	}
	other := ref
	other.ManifestSHA256 = strings.Repeat("0", 64)
	refused(t, read(other), author.RefusedTurn)

	f.artifacts.Blobs["t/result.json"] = []byte(`{"final_text": "{}"}`)
	refused(t, read(ref), author.RefusedTurn)

	// A coder cannot use the bridge with the same words.
	ref.ManifestSHA256 = f.artifacts.Commit("t", "coder", good)
	refused(t, read(ref), author.RefusedTurn)

	// The actor writes the manifest, and the workflow wrote the grant.
	ref.ManifestSHA256 = f.artifacts.Commit("t", author.OrchestratorRole, good)
	f.artifacts.Zones["t"] = "coder"
	refused(t, read(ref), author.RefusedTurn)
	delete(f.artifacts.Zones, "t")
	refused(t, read(ref), author.RefusedTurn)

	for name, text := range map[string]string{
		"no object":            "I am done.",
		"other feature":        document("HOME-9", `{"kind": "start_work_item", "issue_key": "HOME-7"}`),
		"unknown schema":       strings.Replace(good, "_v1", "_v2", 1),
		"unknown field":        document(featureKey, `{"kind": "start_work_item", "issue_key": "HOME-7", "force": true}`),
		"no intent":            document(featureKey, ""),
		"intent of a verify":   document(featureKey, `{"kind": "close_feature", "summary": "s", "done_when_digest": "d", "report": [{"item": 1, "verdict": "pass", "evidence": "e"}]}`),
		"question with others": document(featureKey, `{"kind": "start_work_item", "issue_key": "HOME-7"}, {"kind": "request_human_choice", "question": "q", "options": [{"label": "a", "detail": "", "recommended": true}, {"label": "b", "detail": ""}]}`),
	} {
		t.Run(name, func(t *testing.T) {
			ref.ManifestSHA256 = f.artifacts.Commit("t", author.OrchestratorRole, text)
			refused(t, read(ref), author.RefusedTurn)
		})
	}
}

// A resident turn commits each wake under its own directory.
func TestReadOrchestratorIntentsOfAWake(t *testing.T) {
	f := newFeature(t)
	ref := author.OrchestratorTurnRef{TurnID: "t", FeatureKey: featureKey, Purpose: author.PurposeCoordinate}
	read := func() (string, error) {
		res, err := f.ReadOrchestratorIntents(t.Context(), ref)
		if err != nil {
			return "", err
		}
		return res.Intents[0].IssueKey, nil
	}
	first := f.artifacts.CommitWake(1, "t", author.OrchestratorRole, document(featureKey, `{"kind": "start_work_item", "issue_key": "HOME-7"}`))
	second := f.artifacts.CommitWake(2, "t", author.OrchestratorRole, document(featureKey, `{"kind": "start_work_item", "issue_key": "HOME-8"}`))
	for sum, want := range map[string]string{first: "HOME-7", second: "HOME-8"} {
		ref.ManifestSHA256 = sum
		if key, err := read(); err != nil || key != want {
			t.Fatalf("the intents name %q, %v, want %s", key, err, want)
		}
	}

	ref.ManifestSHA256 = strings.Repeat("0", 64)
	_, err := read()
	refused(t, err, author.RefusedTurn)
	ref.ManifestSHA256 = first
	f.artifacts.Blobs["t/wakes/0001/result.json"] = []byte(`{"final_text": "{}"}`)
	_, err = read()
	refused(t, err, author.RefusedTurn)
}

const planOfTwo = `{"kind": "sync_subtasks", "subtasks": [
	{"slug": "api", "title": "Add the API", "description": "Do it.", "areas": ["projects/a"]},
	{"slug": "docs", "title": "Write the docs", "description": "Do it.", "areas": ["docs"], "blocked_by": ["api"]}]}`

func TestSyncSubtasksIsIdempotent(t *testing.T) {
	f := newFeature(t)
	res, err := f.sync(planOfTwo)
	if err != nil || res.Created != 2 || res.Linked != 1 {
		t.Fatalf("sync = %+v, %v", res, err)
	}
	kids := f.tracker.Children(featureID)
	if len(kids) != 2 || kids[0].Column != featuretest.Todo || !slices.Equal(kids[1].Blockers, []int64{kids[0].ID}) {
		t.Fatalf("children = %+v", kids)
	}

	writes := f.tracker.Writes()
	if res, err = f.sync(planOfTwo); err != nil || res.Kept != 2 || f.tracker.Writes() != writes {
		t.Fatalf("second sync = %+v, %v, %d writes", res, err, f.tracker.Writes()-writes)
	}
	res, err = f.sync(strings.Replace(planOfTwo, "Write the docs", "Write better docs", 1))
	if err != nil || res.Updated != 1 || len(f.tracker.Children(featureID)) != 2 || f.tracker.Get(kids[1].ID).Title != "Write better docs" {
		t.Fatalf("third sync = %+v, %v", res, err)
	}

	snap, err := f.InspectFeature(t.Context(), author.InspectFeatureInput{Project: "HOME", FeatureKey: featureKey, FeatureIssueID: featureID})
	if err != nil || len(snap.Children) != 2 || !slices.Equal(snap.Children[0].Areas, []string{"projects/a"}) ||
		!slices.Equal(snap.Children[1].BlockedBy, []string{kids[0].Key()}) {
		t.Fatalf("snapshot = %+v, %v", snap, err)
	}
}

func TestSyncSubtasksStaysInTheFeature(t *testing.T) {
	f := newFeature(t)
	stranger := f.tracker.Add(featuretest.Issue{Title: "Not in the feature"})
	mine := f.tracker.Add(featuretest.Issue{Title: "Add the API", Description: "Joe wrote this.", Parent: featureID, Assignee: featuretest.Joe})
	human := f.tracker.Add(featuretest.Issue{Title: "Pay the bill", Parent: featureID, Labels: []int64{featuretest.LabelHuman}})
	writes := f.tracker.Writes()
	subtask := func(extra string) string {
		return `{"kind": "sync_subtasks", "subtasks": [{"slug": "x", "title": "New title", "description": "d", "areas": ["a"]` + extra + `}]}`
	}
	for name, intent := range map[string]string{
		"an issue of another parent": subtask(`, "issue_key": "` + stranger.Key() + `"`),
		"a blocker elsewhere":        subtask(`, "blocked_by": ["` + stranger.Key() + `"]`),
		"a link to a person's issue": subtask(`, "blocked_by": ["` + human.Key() + `"]`),
		"a cycle": `{"kind": "sync_subtasks", "subtasks": [{"slug": "a", "title": "A", "description": "d", "areas": ["a"], "blocked_by": ["b"]},
			{"slug": "b", "title": "B", "description": "d", "areas": ["b"], "blocked_by": ["a"]}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := f.sync(intent)
			refused(t, err, author.RefusedIntent)
			if f.tracker.Writes() != writes {
				t.Fatal("a refused intent changed the tracker")
			}
		})
	}

	// A person owns both issues, so their text stays, also when the intent names one.
	for _, issue := range []*featuretest.Issue{mine, human} {
		before := f.tracker.Get(issue.ID)
		res, err := f.sync(subtask(`, "issue_key": "` + issue.Key() + `"`))
		if after := f.tracker.Get(issue.ID); err != nil || res.Kept != 1 || after.Title != before.Title || after.Description != before.Description {
			t.Fatalf("sync = %+v, %v: %+v", res, err, after)
		}
	}
	// The same title adopts the issue and makes no duplicate.
	if res, err := f.sync(planOfTwo[:strings.Index(planOfTwo, ",\n\t{\"slug\": \"docs\"")] + "]}"); err != nil || res.Created != 0 || res.Kept != 1 {
		t.Fatalf("sync = %+v, %v", res, err)
	}
}

func TestStartFeatureWorkItemChecksTheIssueAndTheEnvelope(t *testing.T) {
	f := newFeature(t)
	if err := f.AllocateFeatureBudget(t.Context(), author.FeatureBudgetInput{FeatureKey: featureKey, RunID: "run"}); err != nil {
		t.Fatal(err)
	}
	child := f.tracker.Add(featuretest.Issue{Title: "Child", Parent: featureID})
	open := f.tracker.Add(featuretest.Issue{Title: "Blocker"})
	in := author.StartFeatureWorkItemInput{
		Binding: "homelab", Project: "HOME", FeatureKey: featureKey, FeatureIssueID: featureID, FeatureWorkflowID: "feature/homelab/HOME/HOME-100",
		IssueKey: child.Key(), IssueID: child.ID, BudgetEnabled: true, BudgetRunID: "run-1", InitialUnits: 10 * usd, AmountUnits: 10 * usd,
	}
	for name, edit := range map[string]func(*featuretest.Issue){
		"another parent": func(i *featuretest.Issue) { i.Parent = 0 },
		"human":          func(i *featuretest.Issue) { i.Labels = []int64{featuretest.LabelHuman} },
		"hold":           func(i *featuretest.Issue) { i.Labels = []int64{featuretest.LabelHold} },
		"security":       func(i *featuretest.Issue) { i.Labels = []int64{featuretest.LabelSecurity} },
		"a person":       func(i *featuretest.Issue) { i.Assignee = featuretest.Joe },
		"blocked":        func(i *featuretest.Issue) { i.Blockers = []int64{open.ID} },
		"done":           func(i *featuretest.Issue) { i.Column = featuretest.Done },
	} {
		t.Run(name, func(t *testing.T) {
			before := f.tracker.Get(child.ID)
			f.tracker.Edit(child.ID, edit)
			defer f.tracker.Edit(child.ID, func(i *featuretest.Issue) { *i = before })
			_, err := f.StartFeatureWorkItem(t.Context(), in)
			refused(t, err, author.RefusedIntent)
		})
	}
	childPath := featurePath + "/wi=" + child.Key()
	if funded, _, _, _ := f.meter.Balance(childPath); funded != 0 || len(f.runs.started) != 0 {
		t.Fatalf("a refused start funded %d units and started %v", funded, f.runs.started)
	}

	over := in
	over.FundedUnits = 11 * usd
	_, err := f.StartFeatureWorkItem(t.Context(), over)
	refused(t, err, author.RefusedBudgetCap)
	big := in
	big.InitialUnits, big.AmountUnits = 40*usd, 40*usd
	_, err = f.StartFeatureWorkItem(t.Context(), big)
	refused(t, err, author.RefusedBudgetEmpty)

	// Another run has the item, so the envelope goes back to the feature.
	f.runs.taken = true
	if res, err := f.StartFeatureWorkItem(t.Context(), in); err != nil || res.Started {
		t.Fatalf("start = %+v, %v", res, err)
	}
	if _, _, _, free := f.meter.Balance(featurePath); free != 30*usd {
		t.Fatalf("free = %d", free)
	}

	f.runs.taken = false
	in.BudgetRunID = "run-2"
	for range 2 {
		if res, err := f.StartFeatureWorkItem(t.Context(), in); err != nil || !res.Started {
			t.Fatalf("start = %+v, %v", res, err)
		}
	}
	if funded, _, _, _ := f.meter.Balance(childPath); funded != 10*usd {
		t.Fatalf("funded = %d", funded)
	}
	got := f.runs.started[0]
	if got.FeatureKey != featureKey || !got.BudgetEnabled || got.BudgetRunID != "run-2" || got.FeatureWorkflowID != in.FeatureWorkflowID {
		t.Fatalf("started = %+v", got)
	}
}

func cancelIntent(key, mode, reason string) string {
	return fmt.Sprintf(`{"kind": "cancel_work_item", "issue_key": %q, "mode": %q, "reason": %q}`, key, mode, reason)
}

func TestCancelIntentHasOneShape(t *testing.T) {
	f := newFeature(t)
	good := cancelIntent("HOME-7", "abort_turn", " a sibling has the answer ")
	res, err := f.ReadOrchestratorIntents(t.Context(), f.commit(author.PurposeCoordinate, good+","+cancelIntent("HOME-8", "hard_stop", strings.Repeat("x", 500))))
	if err != nil || len(res.Intents) != 2 || res.Intents[0].Mode != author.CancelAbortTurn || res.Intents[0].IssueKey != "HOME-7" || res.Intents[1].Mode != author.CancelHardStop {
		t.Fatalf("intents = %+v, %v", res, err)
	}
	for name, intents := range map[string]string{
		"no mode":       `{"kind": "cancel_work_item", "issue_key": "HOME-7", "reason": "r"}`,
		"other mode":    cancelIntent("HOME-7", "HARD_STOP", "r"),
		"no reason":     cancelIntent("HOME-7", "hard_stop", " \n "),
		"long reason":   cancelIntent("HOME-7", "hard_stop", strings.Repeat("x", 501)),
		"no HOME key":   cancelIntent("INTSEC-7", "hard_stop", "r"),
		"unknown field": strings.Replace(good, "}", `, "turn_id": "x"}`, 1),
		"two of one":    good + "," + cancelIntent("HOME-7", "hard_stop", "r"),
	} {
		_, err := f.ReadOrchestratorIntents(t.Context(), f.commit(author.PurposeCoordinate, intents))
		if kind, _ := author.Refusal(err); kind != author.RefusedTurn {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, purpose := range []string{author.PurposePlan, author.PurposeVerify} {
		_, err := f.ReadOrchestratorIntents(t.Context(), f.commit(purpose, good))
		refused(t, err, author.RefusedTurn)
	}
}

// VAL-7: only the parent cancels a child, and a person keeps their own work.
func TestCancelChildChecksTheOwner(t *testing.T) {
	const workflowID = "work-item/x"
	f := newFeature(t)
	child := f.tracker.Add(featuretest.Issue{Title: "Child", Parent: featureID})
	other := f.tracker.Add(featuretest.Issue{Title: "Another feature"})
	f.runs.running[child.Key()] = true
	f.artifacts.Turns[workflowID] = author.ChildTurn{TurnID: "turn", AbortGeneration: 4}
	in := author.CancelChildInput{
		Binding: "homelab", Project: "HOME", FeatureKey: featureKey, FeatureIssueID: featureID, IssueKey: child.Key(),
		Reason: "PRIVATE text of a peer", WorkflowID: workflowID, Atespace: "factory-r-homelab",
	}
	stop := func(in author.CancelChildInput) (bool, error) {
		in.Mode = author.CancelHardStop
		return f.StopChild(t.Context(), in)
	}
	find := func(in author.CancelChildInput) (*author.ChildTurn, error) {
		in.Mode = author.CancelAbortTurn
		return f.FindChildTurn(t.Context(), in)
	}
	abort := func(in author.CancelChildInput, turn author.ChildTurn) (bool, error) {
		in.Mode, in.Turn = author.CancelAbortTurn, &turn
		return f.AbortChildTurn(t.Context(), in)
	}

	for name, tc := range map[string]struct {
		input func(*author.CancelChildInput)
		issue func(*featuretest.Issue)
	}{
		"human":                      {issue: func(i *featuretest.Issue) { i.Labels = []int64{featuretest.LabelHuman} }},
		"a person":                   {issue: func(i *featuretest.Issue) { i.Assignee = featuretest.Joe }},
		"no parent and no record":    {issue: func(i *featuretest.Issue) { i.Parent = 0 }},
		"another parent":             {issue: func(i *featuretest.Issue) { i.Parent = other.ID }},
		"another parent on record":   {issue: func(i *featuretest.Issue) { i.Parent = other.ID }, input: func(in *author.CancelChildInput) { in.ChildIssueID = child.ID }},
		"unknown":                    {input: func(in *author.CancelChildInput) { in.IssueKey = "HOME-9999" }},
		"another feature":            {input: func(in *author.CancelChildInput) { in.IssueKey = other.Key() }},
		"the feature itself":         {input: func(in *author.CancelChildInput) { in.IssueKey, in.ChildIssueID = featureKey, featureID }},
		"the record of another item": {input: func(in *author.CancelChildInput) { in.ChildIssueID = other.ID }},
		"no reason":                  {input: func(in *author.CancelChildInput) { in.Reason = " " }},
		"factory without a record":   {input: func(in *author.CancelChildInput) { in.FeatureKey, in.FeatureIssueID = "", 0 }},
		"factory and a sub-issue":    {input: func(in *author.CancelChildInput) { in.FeatureKey, in.FeatureIssueID, in.ChildIssueID = "", 0, child.ID }},
	} {
		t.Run(name, func(t *testing.T) {
			before, in := f.tracker.Get(child.ID), in
			if tc.issue != nil {
				f.tracker.Edit(child.ID, tc.issue)
				defer f.tracker.Edit(child.ID, func(i *featuretest.Issue) { *i = before })
			}
			if tc.input != nil {
				tc.input(&in)
			}
			_, err := stop(in)
			refused(t, err, author.RefusedIntent)
			_, err = find(in)
			refused(t, err, author.RefusedIntent)
			_, err = abort(in, author.ChildTurn{TurnID: "turn", AbortGeneration: 4})
			refused(t, err, author.RefusedIntent)
		})
	}
	if len(f.runs.stops) != 0 || f.artifacts.Turns[workflowID].AbortGeneration != 4 {
		t.Fatalf("a refused cancel changed %v, %v", f.runs.stops, f.artifacts.Turns)
	}

	// An abort ends the turn that the first step read, once.
	turn, err := find(in)
	if err != nil || turn == nil || *turn != (author.ChildTurn{TurnID: "turn", AbortGeneration: 4}) {
		t.Fatalf("turn = %+v, %v", turn, err)
	}
	for range 2 {
		if done, err := abort(in, *turn); err != nil || !done || f.artifacts.Turns[workflowID].AbortGeneration != 5 {
			t.Fatalf("abort = %t, %v, %v", done, err, f.artifacts.Turns)
		}
	}
	if done, err := abort(in, author.ChildTurn{TurnID: "ended"}); err != nil || done {
		t.Fatalf("abort of an ended turn = %t, %v", done, err)
	}
	f.artifacts.OneShot = true
	_, err = find(in)
	refused(t, err, author.RefusedIntent)
	delete(f.artifacts.Turns, workflowID)
	if turn, err := find(in); err != nil || turn != nil {
		t.Fatalf("no turn = %+v, %v", turn, err)
	}

	// The record of the workflow is enough for a child that has no parent issue.
	f.tracker.Edit(child.ID, func(i *featuretest.Issue) { i.Parent = 0 })
	in.ChildIssueID = child.ID
	if running, err := stop(in); err != nil || !running {
		t.Fatalf("stop = %t, %v", running, err)
	}
	if running, err := stop(in); err != nil || running {
		t.Fatalf("second stop = %t, %v", running, err)
	}
	if len(f.runs.stops) != 1 || !strings.HasPrefix(f.runs.stops[0], child.Key()+"|"+featureKey+"|") || strings.Contains(f.runs.stops[0], "PRIVATE") {
		t.Fatalf("stops = %q", f.runs.stops)
	}
}

func TestTransferChildBudgetStopsAtTwiceTheEnvelope(t *testing.T) {
	f := newFeature(t)
	ctx := t.Context()
	child := author.WorkItemBudget{IssueKey: "HOME-101", RunID: "run-1", FeatureKey: featureKey}
	childPath := featurePath + "/wi=HOME-101"
	if err := errors.Join(f.AllocateFeatureBudget(ctx, author.FeatureBudgetInput{FeatureKey: featureKey, RunID: "run"}), f.AllocateWorkItemBudget(ctx, child)); err != nil {
		t.Fatal(err)
	}
	if b, err := f.GetFeatureBudgetBalance(ctx, featureKey); err != nil || b != (author.BudgetBalance{FundedUnits: 30 * usd, AllocatedUnits: 10 * usd, AvailableUnits: 20 * usd}) {
		t.Fatalf("balance = %+v, %v", b, err)
	}
	top := author.ChildBudgetTransferInput{
		FeatureKey: featureKey, IssueKey: "HOME-101", RequestKey: "1", InitialAmountUnits: 10 * usd, FundedUnits: 10 * usd, AmountUnits: 6 * usd,
	}
	for range 2 { // the second call is a retry after a lost reply
		if err := f.TransferChildBudget(ctx, top); err != nil {
			t.Fatal(err)
		}
	}
	if funded, _, _, _ := f.meter.Balance(childPath); funded != 16*usd {
		t.Fatalf("funded = %d", funded)
	}
	edit := func(change func(*author.ChildBudgetTransferInput)) error {
		in := top
		in.RequestKey, in.FundedUnits = "2", 16*usd
		change(&in)
		return f.TransferChildBudget(ctx, in)
	}
	refused(t, edit(func(in *author.ChildBudgetTransferInput) { in.AmountUnits = 5 * usd }), author.RefusedBudgetCap)
	refused(t, edit(func(in *author.ChildBudgetTransferInput) { in.AmountUnits = ^uint64(0) }), author.RefusedBudgetCap)
	// A stale balance in the request does not hide the units of the child.
	refused(t, edit(func(in *author.ChildBudgetTransferInput) { in.FundedUnits, in.AmountUnits = 0, 5*usd }), author.RefusedBudgetCap)
	// The child of another feature, and one with no envelope here.
	refused(t, edit(func(in *author.ChildBudgetTransferInput) { in.FeatureKey = "HOME-200" }), author.RefusedIntent)
	refused(t, edit(func(in *author.ChildBudgetTransferInput) { in.FeatureKey = "HOME-1/wi=HOME-2" }), author.RefusedIntent)
	refused(t, edit(func(in *author.ChildBudgetTransferInput) { in.IssueKey = "HOME-102" }), author.RefusedIntent)
	if err := edit(func(in *author.ChildBudgetTransferInput) { in.AmountUnits = 4 * usd }); err != nil {
		t.Fatal(err)
	}

	f.meter.Spend(childPath, 7*usd)
	for range 2 {
		if err := errors.Join(f.ReclaimWorkItemBudget(ctx, child), f.ReclaimFeatureBudget(ctx, author.FeatureBudgetInput{FeatureKey: featureKey, RunID: "run"})); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, _, free := f.meter.Balance(featuretest.Pool); free != 93*usd {
		t.Fatalf("the pool has %d units", free)
	}
	// A feature that never got its envelope has nothing to return.
	if err := f.ReclaimFeatureBudget(ctx, author.FeatureBudgetInput{FeatureKey: "HOME-300", RunID: "run-300"}); err != nil {
		t.Fatal(err)
	}
	refused(t, f.AllocateFeatureBudget(ctx, author.FeatureBudgetInput{FeatureKey: "INTSEC-1", RunID: "run"}), author.RefusedIntent)
}

func TestFeatureChoiceIsKeyedAndGivesTheMarksBack(t *testing.T) {
	f := newFeature(t)
	ref := f.commit(author.PurposePlan, `{"kind": "request_human_choice", "question": "Which store?", "unconfirmed": "  Backup\nstatus from @ops. ", "options": [
		{"label": "Postgres", "detail": "We run it.", "recommended": true}, {"label": "SQLite", "detail": "Simple."}]}`)
	in := author.RequestFeatureChoiceInput{Turn: &ref, Project: "HOME", FeatureKey: featureKey, FeatureIssueID: featureID, RequestKey: "run-1"}
	marks, err := f.RequestFeatureChoice(t.Context(), in)
	if err != nil || !marks.Labelled || !marks.Assigned {
		t.Fatalf("marks = %+v, %v", marks, err)
	}
	if _, err := f.RequestFeatureChoice(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	issue := f.tracker.Get(featureID)
	if len(issue.Comments) != 1 || !strings.Contains(issue.Comments[0], "Which store?\n\nUnconfirmed: Backup status from ＠ops.\n\n## Choices\n\n1. **Postgres** (Recommended): We run it.") ||
		issue.Assignee != featuretest.Joe || len(issue.Labels) != 1 {
		t.Fatalf("feature = %+v", issue)
	}
	if err := f.ResolveFeatureChoice(t.Context(), author.ResolveFeatureChoiceInput{Project: "HOME", FeatureKey: featureKey, FeatureIssueID: featureID, Marks: marks}); err != nil {
		t.Fatal(err)
	}
	if issue = f.tracker.Get(featureID); issue.Assignee != "" || len(issue.Labels) != 0 {
		t.Fatalf("feature = %+v", issue)
	}
}

type createLabelErrTracker struct {
	author.FeatureTracker
	err error
}

func (c createLabelErrTracker) CreateLabel(context.Context, string, string) (int64, error) {
	return 0, c.err
}

func TestFeatureChoiceFallsBackWhenLabelCreationForbidden(t *testing.T) {
	f := newFeature(t)
	ref := f.commit(author.PurposePlan, `{"kind": "request_human_choice", "question": "Retry?", "options": [
		{"label": "Yes", "detail": "Run again.", "recommended": true}, {"label": "No", "detail": "Stop."}]}`)
	in := author.RequestFeatureChoiceInput{Turn: &ref, Project: "HOME", FeatureKey: featureKey, FeatureIssueID: featureID, RequestKey: "run-403"}

	orig, ok := f.Tracker.(author.FeatureTracker)
	if !ok {
		t.Fatalf("Tracker type %T does not implement FeatureTracker", f.Tracker)
	}
	f.Tracker = createLabelErrTracker{
		FeatureTracker: orig,
		err:            conflict.WrapHTTPStatus(http.StatusForbidden, "itsaplan", "You do not have permission to create labels"),
	}
	marks, err := f.RequestFeatureChoice(t.Context(), in)
	if err != nil || marks.Labelled || !marks.Assigned {
		t.Fatalf("403 CreateLabel: marks = %+v, err = %v", marks, err)
	}
	issue := f.tracker.Get(featureID)
	if len(issue.Comments) != 1 || !strings.Contains(issue.Comments[0], "Retry?\n\n## Choices\n\n") || issue.Assignee != featuretest.Joe || len(issue.Labels) != 0 {
		t.Fatalf("feature after 403 fallback = %+v", issue)
	}

	// Non-403 failures still propagate so transient tracker outages retry.
	f.Tracker = createLabelErrTracker{
		FeatureTracker: orig,
		err:            conflict.WrapHTTPStatus(http.StatusServiceUnavailable, "itsaplan", "unavailable"),
	}
	if _, err := f.RequestFeatureChoice(t.Context(), in); err == nil {
		t.Fatal("503 CreateLabel: want error, got nil")
	}
}

func TestThePlanJoinsTheGatedEdits(t *testing.T) {
	f := newFeature(t)
	for _, purpose := range []string{author.PurposePlan, author.PurposeCoordinate, author.PurposeVerify} {
		if _, err := f.StageOrchestratorInputs(t.Context(), author.StageOrchestratorInputsInput{
			TurnID: purpose, Purpose: purpose, Project: "HOME", FeatureKey: featureKey, FeatureIssueID: featureID,
		}); err != nil {
			t.Fatal(err)
		}
		hasGateRules(t, string(f.artifacts.Inputs[purpose+"/prompt.md"]),
			"Put all gated edits of the feature in one sub-issue", "Do not chain gated sub-issues with `blocked_by`", "Put work that needs no gated path in its own sub-issues")
	}
}

// hasGateRules checks that a prompt names each gated path and keeps the gate.
func hasGateRules(t *testing.T, prompt string, rules ...string) {
	t.Helper()
	for _, p := range roles.DefaultHumanGatePaths {
		rules = append(rules, "`"+p+"`")
	}
	for _, want := range append(rules, "merges only after Joe approves its exact head", "Never plan a way around the gate") {
		if !strings.Contains(prompt, want) {
			t.Errorf("the instructions do not have %q", want)
		}
	}
}

var digestInPrompt = regexp.MustCompile(`"done_when_digest": "([0-9a-f]+)"`)

func TestCloseFeatureNeedsDoneChildrenAndAFullReport(t *testing.T) {
	f := newFeature(t)
	child := f.tracker.Add(featuretest.Issue{Title: "Child", Parent: featureID, Column: featuretest.Doing})
	f.tracker.Add(featuretest.Issue{Title: "Dropped", Parent: featureID, Column: featuretest.Canceled})
	budget := author.FeatureBudgetInput{FeatureKey: featureKey, RunID: "run"}
	if err := f.AllocateFeatureBudget(t.Context(), budget); err != nil {
		t.Fatal(err)
	}
	if _, err := f.StageOrchestratorInputs(t.Context(), author.StageOrchestratorInputsInput{
		TurnID: "verify", Purpose: author.PurposeVerify, Project: "HOME", FeatureKey: featureKey, FeatureIssueID: featureID,
	}); err != nil {
		t.Fatal(err)
	}
	prompt := string(f.artifacts.Inputs["verify/prompt.md"])
	if _, err := f.StageOrchestratorInputs(t.Context(), author.StageOrchestratorInputsInput{
		TurnID: "verify", Request: 2, Purpose: author.PurposeVerify, Project: "HOME", FeatureKey: featureKey, FeatureIssueID: featureID,
	}); err != nil || string(f.artifacts.Inputs["verify/requests/0002/prompt.md"]) != prompt {
		t.Fatalf("a later request has other instructions: %v", err)
	}
	if !strings.Contains(prompt, "2. The docs name it.") {
		t.Fatalf("the instructions do not have the list:\n%s", prompt)
	}
	for _, want := range []string{"do not guess", "`incomplete`", "`incomplete_reason`", `"unconfirmed": "..."`} {
		if !strings.Contains(prompt, want) {
			t.Errorf("verify prompt lacks %q", want)
		}
	}
	sum := digestInPrompt.FindStringSubmatch(prompt)[1]
	closeWith := func(sum string, report ...author.AcceptanceItem) error {
		raw, _ := json.Marshal(report)
		return f.CloseFeature(t.Context(), author.CloseFeatureInput{
			Turn:    f.commit(author.PurposeVerify, fmt.Sprintf(`{"kind": "close_feature", "summary": "All good.", "done_when_digest": %q, "report": %s}`, sum, raw)),
			Project: "HOME", FeatureIssueID: featureID, BudgetRunID: "run",
		})
	}
	one := author.AcceptanceItem{Item: 1, Verdict: "pass", Evidence: "api_test.go"}
	two := author.AcceptanceItem{Item: 2, Verdict: "pass", Evidence: "README.md"}

	refused(t, closeWith(sum, one, two), author.RefusedAcceptance) // the child is open
	f.tracker.Edit(child.ID, func(i *featuretest.Issue) { i.Column = featuretest.Done })
	for _, tc := range []struct {
		field, want string
	}{
		{`"incomplete": true`, "the acceptance report is incomplete"},
		{`"incomplete_reason": "No rollout evidence."`, "No rollout evidence."},
	} {
		raw, _ := json.Marshal([]author.AcceptanceItem{one, two})
		ref := f.commit(author.PurposeVerify, fmt.Sprintf(`{"kind":"close_feature", "summary":"All good.", "done_when_digest":%q, "report":%s, %s}`, sum, raw, tc.field))
		err := f.CloseFeature(t.Context(), author.CloseFeatureInput{Turn: ref, Project: "HOME", FeatureIssueID: featureID, BudgetRunID: "run"})
		refused(t, err, author.RefusedAcceptance)
		if _, text := author.Refusal(err); !strings.Contains(text, tc.want) {
			t.Errorf("refusal text %q lacks %q", text, tc.want)
		}
	}
	refused(t, closeWith(sum), author.RefusedTurn) // no report
	refused(t, closeWith(sum, one), author.RefusedAcceptance)
	refused(t, closeWith(sum, one, one), author.RefusedAcceptance)
	refused(t, closeWith(sum, one, author.AcceptanceItem{Item: 2, Verdict: "fail", Evidence: "none"}), author.RefusedAcceptance)
	refused(t, closeWith(sum, one, author.AcceptanceItem{Item: 2, Verdict: "pass"}), author.RefusedAcceptance)
	refused(t, closeWith("0000000000000000", one, two), author.RefusedAcceptance)
	if issue := f.tracker.Get(featureID); issue.Column != featuretest.Todo || len(issue.Comments) != 0 {
		t.Fatalf("a refused close changed the feature: %+v", issue)
	}

	// A person who follows the feature does not stop its close, and a hold does.
	f.tracker.Edit(featureID, func(i *featuretest.Issue) { i.Assignee, i.Labels = featuretest.Joe, []int64{featuretest.LabelHold} })
	refused(t, closeWith(sum, one, two), author.RefusedAcceptance)
	f.tracker.Edit(featureID, func(i *featuretest.Issue) { i.Labels = nil })
	if err := closeWith(sum, one, two); err != nil {
		t.Fatal(err)
	}
	issue := f.tracker.Get(featureID)
	if issue.Column != featuretest.Done || len(issue.Comments) != 1 || !strings.Contains(issue.Comments[0], "Evidence: README.md") {
		t.Fatalf("feature = %+v", issue)
	}
	if _, _, _, free := f.meter.Balance(featuretest.Pool); free != 100*usd {
		t.Fatalf("the pool has %d units", free)
	}
}
