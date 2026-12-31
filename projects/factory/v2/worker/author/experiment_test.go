// invariant: HOME-2806-5

package author_test

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/author/featuretest"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/conflict"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
)

const (
	expWorkflow = "exp/homelab/HOME/HOME-100"
	expPath     = featuretest.Pool + "/exp=HOME-100"
)

func experimentDocument(intents string) string {
	return fmt.Sprintf(`{"schema": %q, "experiment_key": %q, "summary": "s", "intents": [%s]}`, author.ExperimentIntentsSchema, featureKey, intents)
}

// decide commits a turn with intents. role and workflowID are of its grant.
func (f *feature) decide(role, workflowID, intents string) author.ExperimentTurnRef {
	f.turns++
	ref := author.ExperimentTurnRef{TurnID: fmt.Sprintf("turn-%d", f.turns), WorkflowID: expWorkflow, IssueKey: featureKey}
	ref.ManifestSHA256 = f.artifacts.Commit(ref.TurnID, role, experimentDocument(intents))
	f.artifacts.Flows[ref.TurnID] = workflowID
	return ref
}

func cancelExplorer(explorer, mode string) string {
	return fmt.Sprintf(`{"kind": "cancel_work_item", "explorer": %q, "mode": %q, "reason": "a dead end"}`, explorer, mode)
}

func TestExperimentIntentsHaveOneShape(t *testing.T) {
	f := newFeature(t)
	owner := author.ExperimentOrchestratorID(expWorkflow)
	top := `{"kind": "transfer_budget", "explorer": "e2", "amount_units": 5, "reason": "r"}`
	read, err := f.ReadExperimentIntents(t.Context(), f.decide(author.OrchestratorRole, owner, cancelExplorer("e1", "abort_turn")+","+top))
	if err != nil || len(read.Intents) != 2 || read.Intents[1].AmountUnits != 5 {
		t.Fatalf("intents = %+v, %v", read, err)
	}
	if read, err := f.ReadExperimentIntents(t.Context(), f.decide(author.OrchestratorRole, owner, "")); err != nil || len(read.Intents) != 0 {
		t.Fatalf("no intents = %+v, %v", read, err)
	}
	for name, intents := range map[string]string{
		"parent on transfer": strings.TrimSuffix(top, "}") + `,"parent_sha":"` + strings.Repeat("a", 40) + `"}`,
		"a path as explorer": cancelExplorer("e1/explorer=e2", "abort_turn"),
		"another mode":       cancelExplorer("e1", "pause"),
		"no reason":          `{"kind": "cancel_work_item", "explorer": "e1", "mode": "hard_stop", "reason": " "}`,
		"two cancels":        cancelExplorer("e1", "abort_turn") + "," + cancelExplorer("e1", "hard_stop"),
		"no amount":          `{"kind": "transfer_budget", "explorer": "e2", "reason": "r"}`,
		"a feature intent":   `{"kind": "start_work_item", "explorer": "e1", "reason": "r"}`,
		"another field":      `{"kind": "cancel_work_item", "explorer": "e1", "mode": "hard_stop", "reason": "r", "best_sha": "x"}`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := f.ReadExperimentIntents(t.Context(), f.decide(author.OrchestratorRole, owner, intents))
			refused(t, err, author.RefusedTurn)
		})
	}
}

func TestAssignHypothesis(t *testing.T) {
	f := newFeature(t)
	read := func(intents string) (author.ReadExperimentIntentsResult, error) {
		return f.ReadExperimentIntents(t.Context(), f.decide(author.OrchestratorRole, author.ExperimentOrchestratorID(expWorkflow), intents))
	}
	assign := func(explorer, reason, extra string) string {
		return fmt.Sprintf(`{"kind":"assign_hypothesis","explorer":%q,"reason":%q%s}`, explorer, reason, extra)
	}
	full := strings.Repeat("x", 500)
	first := assign("e1", full, "")
	got, err := read(strings.Join([]string{first, cancelExplorer("e1", "abort_turn"), assign("e2", "skip @joe", "")}, ","))
	if err != nil || len(got.Intents) != 3 || got.Intents[0].Kind != author.IntentAssignHypothesis ||
		got.Intents[0].Reason != full || got.Intents[2].Reason != "skip ＠joe" {
		t.Fatalf("intents = %+v, %v", got, err)
	}
	for name, intents := range map[string]string{
		"short SHA":        assign("e1", "r", `,"parent_sha":"123abc"`),
		"duplicate":        first + "," + assign("e1", "another idea", ""),
		"invalid explorer": assign("e0", "r", ""),
		"mode":             assign("e1", "r", `,"mode":"abort_turn"`),
		"amount":           assign("e1", "r", `,"amount_units":1`),
		"blank":            assign("e1", "  ", ""),
		"control only":     `{"kind":"assign_hypothesis","explorer":"e1","reason":"\u007f"}`,
		"oversized":        assign("e1", full+"x", ""),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := read(intents)
			refused(t, err, author.RefusedTurn)
		})
	}
}

// Only the orchestrator of the experiment cancels its explorers (VAL-7).
func TestExplorerCancelNeedsItsOwnOrchestrator(t *testing.T) {
	owner := author.ExperimentOrchestratorID(expWorkflow)
	for name, tc := range map[string]struct {
		role, workflowID string
		explorer         string
		hold             bool
		want             string
	}{
		"the owner":                     {author.OrchestratorRole, owner, "e1", false, ""},
		"a peer explorer":               {author.ExplorerRole, author.ExplorerID(expWorkflow, "e2"), "e1", false, author.RefusedTurn},
		"an explorer as orchestrator":   {author.OrchestratorRole, author.ExplorerID(expWorkflow, "e2"), "e1", false, author.RefusedTurn},
		"another experiment":            {author.OrchestratorRole, author.ExperimentOrchestratorID("exp/homelab/HOME/HOME-7"), "e1", false, author.RefusedTurn},
		"an explorer not in the intent": {author.OrchestratorRole, owner, "e2", false, author.RefusedIntent},
		"an experiment on hold":         {author.OrchestratorRole, owner, "e1", true, author.RefusedIntent},
	} {
		for _, mode := range []string{author.CancelHardStop, author.CancelAbortTurn} {
			t.Run(name+"/"+mode, func(t *testing.T) {
				f := newFeature(t)
				if tc.hold {
					f.tracker.Edit(featureID, func(i *featuretest.Issue) { i.Labels = []int64{featuretest.LabelHold} })
				}
				id := author.ExplorerID(expWorkflow, tc.explorer)
				turnID := "exp-t1" + author.ExperimentTurnSuffix(featureKey, tc.explorer)
				f.artifacts.Turns[id] = author.ChildTurn{TurnID: turnID, AbortGeneration: 2}
				in := author.CancelExplorerInput{
					Turn: f.decide(tc.role, tc.workflowID, cancelExplorer("e1", mode)), Project: "HOME", IssueID: featureID, Explorer: tc.explorer, Mode: mode,
				}
				var err error
				done, generation := false, int64(2)
				if mode == author.CancelHardStop {
					err = f.AuthorizeExplorerStop(t.Context(), in)
				} else {
					if tc.want != "" { // the check also holds without the first step
						in.Target = &author.ChildTurn{TurnID: turnID, AbortGeneration: 2}
						_, err = f.AbortExplorerTurn(t.Context(), in)
						refused(t, err, tc.want)
					}
					if in.Target, err = f.FindExplorerTurn(t.Context(), in); err == nil {
						done, err = f.AbortExplorerTurn(t.Context(), in)
						generation = 3
					}
				}
				refused(t, err, tc.want)
				if tc.want == "" && err != nil || done != (generation == 3) || f.artifacts.Turns[id].AbortGeneration != generation {
					t.Fatalf("done = %t, turn = %+v, %v", done, f.artifacts.Turns[id], err)
				}
			})
		}
	}
}

func TestAbortExplorerTurnChecksItsTarget(t *testing.T) {
	f := newFeature(t)
	in := author.CancelExplorerInput{
		Turn:    f.decide(author.OrchestratorRole, author.ExperimentOrchestratorID(expWorkflow), cancelExplorer("e1", "abort_turn")),
		Project: "HOME", IssueID: featureID, Explorer: "e1", Mode: author.CancelAbortTurn,
	}
	for _, turnID := range []string{"wi-HOME-7", "exp-t1.exp.HOME-100.explorer.e11", "exp-t1.exp.HOME-1.explorer.e1"} {
		in.Target = &author.ChildTurn{TurnID: turnID}
		f.artifacts.Turns["x"] = *in.Target
		_, err := f.AbortExplorerTurn(t.Context(), in)
		refused(t, err, author.RefusedIntent)
	}
	in.Target = &author.ChildTurn{TurnID: "exp-t1.exp.HOME-100.explorer.e1"}
	if done, err := f.AbortExplorerTurn(t.Context(), in); done || err != nil {
		t.Fatalf("a turn that ended: %t, %v", done, err)
	}
	if target, err := f.FindExplorerTurn(t.Context(), in); target != nil || err != nil {
		t.Fatalf("no turn: %v, %v", target, err)
	}
}

func TestExperimentBudgetIsConserved(t *testing.T) {
	f := newFeature(t)
	exp := author.ExperimentBudget{IssueKey: featureKey, RunID: "run", AmountUnits: 30 * usd}
	e1 := author.ExperimentBudget{IssueKey: featureKey, RunID: "run", Explorer: "e1", AmountUnits: 10 * usd}
	for _, in := range []author.ExperimentBudget{exp, e1, exp, e1} { // each move once
		if err := f.AllocateExperimentBudget(t.Context(), in); err != nil {
			t.Fatal(err)
		}
	}
	balance := func(in author.ExperimentBudget) author.BudgetBalance {
		t.Helper()
		out, err := f.GetExperimentBudgetBalance(t.Context(), in)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if got := balance(exp); got.FundedUnits != 30*usd || got.AvailableUnits != 20*usd {
		t.Fatalf("experiment = %+v", got)
	}
	if got := balance(author.ExperimentBudget{IssueKey: featureKey, RunID: "run", Explorer: "e2"}); got != (author.BudgetBalance{}) {
		t.Fatalf("an envelope that does not exist = %+v", got)
	}

	top := author.ExplorerBudgetTransferInput{IssueKey: featureKey, Explorer: "e1", RequestKey: "k1", InitialAmountUnits: 10 * usd, FundedUnits: 10 * usd, AmountUnits: 10 * usd}
	for range 2 {
		if err := f.TransferExplorerBudget(t.Context(), top); err != nil {
			t.Fatal(err)
		}
	}
	top.RequestKey, top.FundedUnits, top.AmountUnits = "k2", 20*usd, 1
	if err := f.TransferExplorerBudget(t.Context(), top); err == nil {
		t.Fatal("an explorer got more than twice its envelope")
	}
	top.Explorer = ""
	refused(t, f.TransferExplorerBudget(t.Context(), top), author.RefusedIntent)
	refused(t, f.AllocateExperimentBudget(t.Context(), author.ExperimentBudget{IssueKey: featureKey, RunID: "run", Explorer: "e1/x", AmountUnits: 1}), author.RefusedIntent)

	f.meter.Spend(expPath+"/explorer=e1", 3*usd)
	for _, in := range []author.ExperimentBudget{e1, exp, exp} {
		if err := f.ReclaimExperimentBudget(t.Context(), in); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, _, free := f.meter.Balance(featuretest.Pool); free != 97*usd {
		t.Fatalf("the pool has %d free units", free)
	}
	if _, _, _, free := f.meter.Balance(expPath); free != 0 {
		t.Fatalf("the experiment keeps %d units", free)
	}
}

// The replay envelope is a child of the experiment beside its explorers.
func TestExperimentReplayBudget(t *testing.T) {
	f := newFeature(t)
	exp := author.ExperimentBudget{IssueKey: featureKey, RunID: "run", AmountUnits: 30 * usd}
	replay := author.ExperimentBudget{IssueKey: featureKey, RunID: "run", Replay: true, AmountUnits: 8 * usd}
	e1 := author.ExperimentBudget{IssueKey: featureKey, RunID: "run", Explorer: "e1", AmountUnits: 10 * usd}
	for _, in := range []author.ExperimentBudget{exp, replay, e1, replay} { // each move once
		if err := f.AllocateExperimentBudget(t.Context(), in); err != nil {
			t.Fatal(err)
		}
	}
	f.meter.Spend(expPath+"/replay=eval", 3*usd)
	if got, err := f.GetExperimentBudgetBalance(t.Context(), replay); err != nil || got.UsedUnits != 3*usd || got.AvailableUnits != 5*usd {
		t.Fatalf("replay = %+v, %v", got, err)
	}
	for in, want := range map[author.ExperimentBudget]string{
		replay: ".exp." + featureKey + ".replay",
		{Pool: author.PerfPool, IssueKey: featureKey, Replay: true}: ".perf.exp." + featureKey + ".replay",
	} {
		if got := in.TurnSuffix(); got != want {
			t.Errorf("suffix = %q, want %q", got, want)
		}
	}
	both := replay
	both.Explorer = "e1"
	refused(t, f.AllocateExperimentBudget(t.Context(), both), author.RefusedIntent)
	refused(t, f.ReclaimExperimentBudget(t.Context(), both), author.RefusedIntent)
	for _, in := range []author.ExperimentBudget{replay, e1, exp, replay} {
		if err := f.ReclaimExperimentBudget(t.Context(), in); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, _, free := f.meter.Balance(featuretest.Pool); free != 97*usd {
		t.Fatalf("the pool has %d free units", free)
	}
}

func TestExperimentSecondRunTopUpCap(t *testing.T) {
	f := newFeature(t)
	exp1 := author.ExperimentBudget{IssueKey: featureKey, RunID: "run1", AmountUnits: 30 * usd}
	e1Run1 := author.ExperimentBudget{IssueKey: featureKey, RunID: "run1", Explorer: "e1", AmountUnits: 10 * usd}
	for _, in := range []author.ExperimentBudget{exp1, e1Run1} {
		if err := f.AllocateExperimentBudget(t.Context(), in); err != nil {
			t.Fatal(err)
		}
	}
	// Run 1 spends its whole initial envelope and reclaims.
	f.meter.Spend(expPath+"/explorer=e1", 10*usd)
	for _, in := range []author.ExperimentBudget{e1Run1, exp1} {
		if err := f.ReclaimExperimentBudget(t.Context(), in); err != nil {
			t.Fatal(err)
		}
	}

	// Run 2 opens fresh envelopes on the same issue path.
	exp2 := author.ExperimentBudget{IssueKey: featureKey, RunID: "run2", AmountUnits: 30 * usd}
	e1Run2 := author.ExperimentBudget{IssueKey: featureKey, RunID: "run2", Explorer: "e1", AmountUnits: 10 * usd}
	for _, in := range []author.ExperimentBudget{exp2, e1Run2} {
		if err := f.AllocateExperimentBudget(t.Context(), in); err != nil {
			t.Fatal(err)
		}
	}

	// Without prior-spend accounting, the cap rejects a valid run-2 top-up.
	top := author.ExplorerBudgetTransferInput{
		IssueKey: featureKey, Explorer: "e1", RequestKey: "run2-1",
		InitialAmountUnits: 10 * usd, FundedUnits: 20 * usd, PriorUsedUnits: 10 * usd, AmountUnits: 10 * usd,
	}
	if err := f.TransferExplorerBudget(t.Context(), top); err != nil {
		t.Fatalf("valid second-run top-up failed: %v", err)
	}
	// A further unit exceeds twice the run-2 envelope even with PriorUsedUnits.
	top.RequestKey, top.FundedUnits, top.AmountUnits = "run2-2", 30*usd, 1
	refused(t, f.TransferExplorerBudget(t.Context(), top), author.RefusedBudgetCap)
	// Claiming more prior spend than the meter actually recorded cannot bypass the cap.
	top.RequestKey, top.PriorUsedUnits = "run2-3", 25*usd
	refused(t, f.TransferExplorerBudget(t.Context(), top), author.RefusedBudgetCap)
}

func TestExperimentObjectClient(t *testing.T) {
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		calls = append(calls, r.Method+" "+r.URL.EscapedPath()+" "+string(body))
		switch {
		case strings.HasSuffix(r.URL.Path, "/gone"):
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodPut:
			w.WriteHeader(http.StatusConflict)
		default:
			_, _ = w.Write([]byte("data"))
		}
	}))
	defer srv.Close()
	store := &author.HTTPArtifactsAdapter{Store: &review.HTTPArtifactsStore{BaseURL: srv.URL, HTTPClient: srv.Client()}}
	if data, err := store.GetExperimentObject(t.Context(), "x", "log.jsonl"); err != nil || string(data) != "data" {
		t.Fatalf("get = %q, %v", data, err)
	}
	if _, err := store.GetExperimentObject(t.Context(), "x", "gone"); !errors.Is(err, conflict.ErrNotFound) {
		t.Fatalf("missing = %v", err)
	}
	if err := store.PutExperimentObject(t.Context(), "x", "a/b", []byte("new")); !conflict.IsConflict(err) {
		t.Fatalf("put = %v", err)
	}
	if want := []string{"GET /internal/v1/experiments/x/log.jsonl ", "GET /internal/v1/experiments/x/gone ", "PUT /internal/v1/experiments/x/a%2Fb new"}; !slices.Equal(calls, want) {
		t.Fatalf("calls = %q", calls)
	}
}
