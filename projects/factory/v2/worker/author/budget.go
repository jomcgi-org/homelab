package author

import (
	"cmp"
	"context"
	"errors"
	"os"
	"regexp"
	"strings"
	"time"

	meshv1 "github.com/jomcgi-org/ate-mesh/proto/mesh/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	grpcstatus "google.golang.org/grpc/status"
)

const (
	factoryPool = "tenant=homelab/factory-pool"
	// PerfPool is the part of the factory pool that pays for the experiments of
	// the perf orchestrator.
	PerfPool = factoryPool + "/perf"

	WorkItemBudgetMicros = 10_000_000
	// FeatureBudgetMicros is the default envelope of a feature ($30).
	FeatureBudgetMicros = 30_000_000
)

var (
	homeIssue  = regexp.MustCompile(`^HOME-[1-9][0-9]*$`)
	explorerID = regexp.MustCompile(`^e[1-9][0-9]{0,2}$`)
)

// BudgetMeter exposes only the RPCs that the budget caller may use.
type BudgetMeter interface {
	Allocate(context.Context, *meshv1.AllocateRequest, ...grpc.CallOption) (*meshv1.AllocateResponse, error)
	Transfer(context.Context, *meshv1.TransferRequest, ...grpc.CallOption) (*meshv1.TransferResponse, error)
	Reclaim(context.Context, *meshv1.ReclaimRequest, ...grpc.CallOption) (*meshv1.ReclaimResponse, error)
	GetBalance(context.Context, *meshv1.GetBalanceRequest, ...grpc.CallOption) (*meshv1.GetBalanceResponse, error)
}

// Read the projected token on each call so kubelet can rotate it.
type meterToken string

func (meterToken) RequireTransportSecurity() bool { return true }

func (path meterToken) GetRequestMetadata(context.Context, ...string) (map[string]string, error) {
	raw, err := os.ReadFile(string(path))
	if err != nil {
		return nil, err
	}
	token := strings.TrimSpace(string(raw))
	if token == "" {
		return nil, errors.New("empty meter token")
	}
	return map[string]string{"authorization": "Bearer " + token}, nil
}

func NewBudgetMeter(endpoint, tokenFile, caFile string) (BudgetMeter, func() error, error) {
	if endpoint == "" || tokenFile == "" || caFile == "" {
		return nil, nil, errors.New("budget meter requires an endpoint, token file and CA file")
	}
	creds, err := credentials.NewClientTLSFromFile(caFile, "")
	if err != nil {
		return nil, nil, err
	}
	conn, err := grpc.NewClient(endpoint, grpc.WithTransportCredentials(creds), grpc.WithPerRPCCredentials(meterToken(tokenFile)))
	if err != nil {
		return nil, nil, err
	}
	return meshv1.NewMeterServiceClient(conn), conn.Close, nil
}

func FactoryPoolAvailable(ctx context.Context, meter BudgetMeter) (uint64, error) {
	return poolAvailable(ctx, meter, factoryPool)
}

// PerfPoolAvailable reads the free units of the perf pool. A ledger without the
// account has no units for experiments.
func PerfPoolAvailable(ctx context.Context, meter BudgetMeter) (uint64, error) {
	units, err := poolAvailable(ctx, meter, PerfPool)
	if grpcstatus.Code(err) == codes.NotFound {
		return 0, nil
	}
	return units, err
}

func poolAvailable(ctx context.Context, meter BudgetMeter, path string) (uint64, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	res, err := meter.GetBalance(ctx, &meshv1.GetBalanceRequest{Path: path})
	if err != nil {
		return 0, err
	}
	if res.GetBalance().GetPath() != path {
		return 0, errors.New("meter returned the wrong pool")
	}
	return res.Balance.Available, nil
}

// WorkItemBudget names the envelope of one run of a work item. With a
// FeatureKey the envelope is a child of the feature, else of the factory pool.
type WorkItemBudget struct {
	IssueKey    string `json:"issue_key"`
	RunID       string `json:"run_id"`
	FeatureKey  string `json:"feature_key,omitempty"`
	AmountUnits uint64 `json:"amount_units,omitempty"` // WorkItemBudgetMicros when zero
}

// FeatureBudgetInput names the envelope of one run of a feature.
type FeatureBudgetInput struct {
	FeatureKey  string `json:"feature_key"`
	RunID       string `json:"run_id"`
	AmountUnits uint64 `json:"amount_units,omitempty"` // FeatureBudgetMicros when zero
}

// ChildBudgetTransferInput asks for a top-up of a child inside one feature.
// The workflow reads FundedUnits from the meter and records it before the
// move, so that a retry after a lost reply is not a second top-up.
type ChildBudgetTransferInput struct {
	FeatureKey         string `json:"feature_key"`
	IssueKey           string `json:"issue_key"`
	RequestKey         string `json:"request_key"` // the same for each attempt of one top-up
	InitialAmountUnits uint64 `json:"initial_amount_units"`
	FundedUnits        uint64 `json:"funded_units"`
	PriorUsedUnits     uint64 `json:"prior_used_units,omitempty"`
	AmountUnits        uint64 `json:"amount_units"`
	Reason             string `json:"reason,omitempty"`
}

// ExperimentBudget names an envelope of one run of an experiment (RFC 4). It is
// the envelope of the experiment in its pool, or with an Explorer the one of that
// explorer in the experiment, or with Replay the one of its reviewer replay.
// Pool is PerfPool, or empty for the factory pool.
type ExperimentBudget struct {
	Pool        string `json:"pool,omitempty"`
	IssueKey    string `json:"issue_key"`
	RunID       string `json:"run_id"`
	Explorer    string `json:"explorer,omitempty"` // such as e1
	Replay      bool   `json:"replay,omitempty"`   // the model calls of the replay evaluator
	AmountUnits uint64 `json:"amount_units,omitempty"`
}

// ExplorerBudgetTransferInput asks for a top-up of an explorer inside one
// experiment, with the rules of ChildBudgetTransferInput.
type ExplorerBudgetTransferInput struct {
	Pool               string `json:"pool,omitempty"`
	IssueKey           string `json:"issue_key"`
	Explorer           string `json:"explorer"`
	RequestKey         string `json:"request_key"`
	InitialAmountUnits uint64 `json:"initial_amount_units"`
	FundedUnits        uint64 `json:"funded_units"`
	PriorUsedUnits     uint64 `json:"prior_used_units,omitempty"`
	AmountUnits        uint64 `json:"amount_units"`
	Reason             string `json:"reason,omitempty"`
}

// BudgetBalance is the compact state of one envelope.
type BudgetBalance struct {
	FundedUnits    uint64 `json:"funded_units"`
	UsedUnits      uint64 `json:"used_units"`
	AllocatedUnits uint64 `json:"allocated_units"`
	AvailableUnits uint64 `json:"available_units"`
}

func featurePath(featureKey string) (string, error) {
	if !homeIssue.MatchString(featureKey) {
		return "", refuse(RefusedIntent, "%q is not the HOME key of a feature", featureKey)
	}
	return factoryPool + "/feature=" + featureKey, nil
}

// budgetPaths gives the parent and the child envelope of a work item.
func (a *AuthorApplyActivities) budgetPaths(in WorkItemBudget) (parent, child string, err error) {
	if a.Meter == nil {
		return "", "", errors.New("work item budget requires a meter")
	}
	if !homeIssue.MatchString(in.IssueKey) || in.RunID == "" {
		return "", "", errors.New("work item budget requires a HOME key and run ID")
	}
	parent = factoryPool
	if in.FeatureKey != "" {
		if parent, err = featurePath(in.FeatureKey); err != nil {
			return "", "", err
		}
	}
	return parent, parent + "/wi=" + in.IssueKey, nil
}

func (a *AuthorApplyActivities) AllocateWorkItemBudget(ctx context.Context, in WorkItemBudget) error {
	parent, child, err := a.budgetPaths(in)
	if err != nil {
		return err
	}
	_, err = a.Meter.Allocate(ctx, &meshv1.AllocateRequest{
		RequestId: "allocate-" + in.RunID, ParentPath: parent, ChildPath: child,
		AmountUnits: cmp.Or(in.AmountUnits, WorkItemBudgetMicros), Reason: "Start " + in.IssueKey,
	})
	return err
}

func (a *AuthorApplyActivities) ReclaimWorkItemBudget(ctx context.Context, in WorkItemBudget) error {
	parent, child, err := a.budgetPaths(in)
	if err != nil {
		return err
	}
	return a.reclaim(ctx, "reclaim-"+in.RunID, child, parent, "Finish "+in.IssueKey)
}

func (a *AuthorApplyActivities) reclaim(ctx context.Context, requestID, child, parent, reason string) error {
	_, err := a.Meter.Reclaim(ctx, &meshv1.ReclaimRequest{
		RequestId: requestID, ParentPath: parent, ChildPath: child, Reason: reason,
	})
	// A lost Allocate reply also schedules cleanup. It may never have committed.
	if grpcstatus.Code(err) == codes.NotFound {
		return nil
	}
	return err
}

func (a *AuthorApplyActivities) featureBudgetPath(in FeatureBudgetInput) (string, error) {
	if a.Meter == nil {
		return "", errors.New("feature budget requires a meter")
	}
	if in.RunID == "" {
		return "", errors.New("feature budget requires a run ID")
	}
	return featurePath(in.FeatureKey)
}

// AllocateFeatureBudget opens the envelope of a feature from the factory pool.
func (a *AuthorApplyActivities) AllocateFeatureBudget(ctx context.Context, in FeatureBudgetInput) error {
	path, err := a.featureBudgetPath(in)
	if err != nil {
		return err
	}
	_, err = a.Meter.Allocate(ctx, &meshv1.AllocateRequest{
		RequestId: "allocate-feature-" + in.RunID, ParentPath: factoryPool, ChildPath: path,
		AmountUnits: cmp.Or(in.AmountUnits, FeatureBudgetMicros), Reason: "Start feature " + in.FeatureKey,
	})
	return budgetError(err)
}

// ReclaimFeatureBudget returns the free units of a feature to the factory pool.
// Units that a child still holds stay with the child.
func (a *AuthorApplyActivities) ReclaimFeatureBudget(ctx context.Context, in FeatureBudgetInput) error {
	path, err := a.featureBudgetPath(in)
	if err != nil {
		return err
	}
	return a.reclaim(ctx, "reclaim-feature-"+in.RunID, path, factoryPool, "Finish feature "+in.FeatureKey)
}

// TransferChildBudget tops up a child from its own feature. All units that the
// child got stay at or below twice its initial envelope (VAL-3). A refusal has
// the type RefusedBudgetCap, and only the factory orchestrator can go above it.
func (a *AuthorApplyActivities) TransferChildBudget(ctx context.Context, in ChildBudgetTransferInput) error {
	if in.FeatureKey == "" {
		return refuse(RefusedIntent, "a top-up of %s needs its feature", in.IssueKey)
	}
	feature, child, err := a.budgetPaths(WorkItemBudget{IssueKey: in.IssueKey, RunID: in.RequestKey, FeatureKey: in.FeatureKey})
	if err != nil {
		return err
	}
	return a.topUp(ctx, feature, child, in.IssueKey, in)
}

// topUp moves units from an envelope to a child in it. name is the child in the
// text of a refusal.
func (a *AuthorApplyActivities) topUp(ctx context.Context, parent, child, name string, in ChildBudgetTransferInput) error {
	if in.AmountUnits == 0 || in.InitialAmountUnits == 0 {
		return refuse(RefusedIntent, "a top-up of %s needs an amount and the initial envelope", name)
	}
	balance, err := a.balance(ctx, child)
	if grpcstatus.Code(err) == codes.NotFound {
		return refuse(RefusedIntent, "%s has no envelope in %s", name, parent)
	}
	if err != nil {
		return err
	}
	// PriorUsedUnits was spent in earlier runs on the same envelope path and
	// cannot be reclaimed. Cap only the units available to this run, bounded by
	// what the meter records as used.
	prior := min(in.PriorUsedUnits, balance.UsedUnits)
	funded := subClamped(balance.FundedUnits, prior)
	expected := subClamped(in.FundedUnits, prior)
	// The balance has this top-up already when the reply of an attempt was lost.
	replay := balance.FundedUnits == in.FundedUnits+in.AmountUnits
	if exceedsChildCap(expected, in.AmountUnits, in.InitialAmountUnits) ||
		(!replay && exceedsChildCap(funded, in.AmountUnits, in.InitialAmountUnits)) {
		return refuse(RefusedBudgetCap, "%s has %d units, and %d more go above twice its initial %d units: escalate to the factory orchestrator",
			name, funded, in.AmountUnits, in.InitialAmountUnits)
	}
	_, err = a.Meter.Transfer(ctx, &meshv1.TransferRequest{
		RequestId: "topup-" + in.RequestKey, FromPath: parent, ToPath: child,
		AmountUnits: in.AmountUnits, Reason: CutText("Top up "+name+": "+cmp.Or(in.Reason, "more work"), 512),
	})
	return budgetError(err)
}

// exceedsChildCap reports whether amount brings a child above twice its initial
// envelope. The amounts come from a model, so the sum must not overflow.
func exceedsChildCap(funded, amount, initial uint64) bool {
	limit := 2 * initial
	return limit < initial || funded > limit || amount > limit-funded
}

func subClamped(a, b uint64) uint64 {
	if a <= b {
		return 0
	}
	return a - b
}

// GetFeatureBudgetBalance reads the envelope of a feature.
func (a *AuthorApplyActivities) GetFeatureBudgetBalance(ctx context.Context, featureKey string) (BudgetBalance, error) {
	path, err := featurePath(featureKey)
	if err != nil {
		return BudgetBalance{}, err
	}
	return a.balance(ctx, path)
}

// GetWorkItemBudgetBalance reads the envelope of a work item. An envelope that
// does not exist has no units.
func (a *AuthorApplyActivities) GetWorkItemBudgetBalance(ctx context.Context, in WorkItemBudget) (BudgetBalance, error) {
	_, child, err := a.budgetPaths(in)
	if err != nil {
		return BudgetBalance{}, err
	}
	balance, err := a.balance(ctx, child)
	if grpcstatus.Code(err) == codes.NotFound {
		return BudgetBalance{}, nil
	}
	return balance, err
}

// TurnSuffix ends the turn ID of an actor that this envelope pays for.
func (in ExperimentBudget) TurnSuffix() string {
	suffix := ExperimentTurnSuffix(in.IssueKey, in.Explorer)
	if in.Replay {
		suffix += ".replay"
	}
	if in.Pool == PerfPool {
		return ".perf" + suffix
	}
	return suffix
}

// experimentPaths gives the envelope and its parent.
func (a *AuthorApplyActivities) experimentPaths(in ExperimentBudget) (parent, path string, err error) {
	pool := cmp.Or(in.Pool, factoryPool)
	switch {
	case a.Meter == nil:
		return "", "", errors.New("experiment budget requires a meter")
	case !homeIssue.MatchString(in.IssueKey) || in.RunID == "":
		return "", "", errors.New("experiment budget requires a HOME key and run ID")
	case pool != factoryPool && pool != PerfPool:
		return "", "", refuse(RefusedIntent, "%q does not pay for experiments", CutText(pool, 64))
	case in.Replay && in.Explorer != "":
		return "", "", refuse(RefusedIntent, "the replay envelope has no explorer")
	case in.Replay:
		parent = pool + "/exp=" + in.IssueKey
		return parent, parent + "/replay=eval", nil
	case in.Explorer == "":
		return pool, pool + "/exp=" + in.IssueKey, nil
	case !explorerID.MatchString(in.Explorer):
		return "", "", refuse(RefusedIntent, "%q is not an explorer", CutText(in.Explorer, 64))
	}
	parent = pool + "/exp=" + in.IssueKey
	return parent, parent + "/explorer=" + in.Explorer, nil
}

// requestKey is the same for each attempt of one move.
func (in ExperimentBudget) requestKey() string {
	if in.Replay {
		return in.RunID + "-replay"
	}
	return strings.TrimSuffix(in.RunID+"-"+in.Explorer, "-")
}

// label names the envelope in the reason of a move.
func (in ExperimentBudget) label() string {
	if in.Replay {
		return in.IssueKey + " replay"
	}
	return strings.TrimSpace(in.IssueKey + " " + in.Explorer)
}

// AllocateExperimentBudget opens an envelope from its parent.
func (a *AuthorApplyActivities) AllocateExperimentBudget(ctx context.Context, in ExperimentBudget) error {
	parent, path, err := a.experimentPaths(in)
	if err != nil {
		return err
	}
	if in.AmountUnits == 0 {
		return refuse(RefusedIntent, "the envelope of %s needs an amount", in.IssueKey)
	}
	_, err = a.Meter.Allocate(ctx, &meshv1.AllocateRequest{
		RequestId: "allocate-exp-" + in.requestKey(), ParentPath: parent, ChildPath: path,
		AmountUnits: in.AmountUnits, Reason: "Start experiment " + in.label(),
	})
	return budgetError(err)
}

// ReclaimExperimentBudget returns the free units of an envelope to its parent.
func (a *AuthorApplyActivities) ReclaimExperimentBudget(ctx context.Context, in ExperimentBudget) error {
	parent, path, err := a.experimentPaths(in)
	if err != nil {
		return err
	}
	return a.reclaim(ctx, "reclaim-exp-"+in.requestKey(), path, parent, "Finish experiment "+in.label())
}

// TransferExplorerBudget tops up an explorer from its own experiment, to at most
// twice its initial envelope (VAL-3).
func (a *AuthorApplyActivities) TransferExplorerBudget(ctx context.Context, in ExplorerBudgetTransferInput) error {
	if in.Explorer == "" {
		return refuse(RefusedIntent, "a top-up in %s needs its explorer", in.IssueKey)
	}
	parent, path, err := a.experimentPaths(ExperimentBudget{Pool: in.Pool, IssueKey: in.IssueKey, RunID: in.RequestKey, Explorer: in.Explorer})
	if err != nil {
		return err
	}
	return a.topUp(ctx, parent, path, in.Explorer, ChildBudgetTransferInput{
		RequestKey: in.RequestKey, InitialAmountUnits: in.InitialAmountUnits, FundedUnits: in.FundedUnits,
		PriorUsedUnits: in.PriorUsedUnits, AmountUnits: in.AmountUnits, Reason: in.Reason,
	})
}

// GetExperimentBudgetBalance reads an envelope of an experiment. An envelope that
// does not exist has no units.
func (a *AuthorApplyActivities) GetExperimentBudgetBalance(ctx context.Context, in ExperimentBudget) (BudgetBalance, error) {
	_, path, err := a.experimentPaths(in)
	if err != nil {
		return BudgetBalance{}, err
	}
	balance, err := a.balance(ctx, path)
	if grpcstatus.Code(err) == codes.NotFound {
		return BudgetBalance{}, nil
	}
	return balance, err
}

func (a *AuthorApplyActivities) balance(ctx context.Context, path string) (BudgetBalance, error) {
	if a.Meter == nil {
		return BudgetBalance{}, errors.New("a budget balance requires a meter")
	}
	res, err := a.Meter.GetBalance(ctx, &meshv1.GetBalanceRequest{Path: path})
	if err != nil {
		return BudgetBalance{}, err
	}
	b := res.GetBalance()
	if b.GetPath() != path {
		return BudgetBalance{}, errors.New("meter returned the wrong account")
	}
	return BudgetBalance{FundedUnits: b.Funded, UsedUnits: b.Used, AllocatedUnits: b.Allocated, AvailableUnits: b.Available}, nil
}

// budgetError marks an empty parent envelope as a refusal. A retry cannot help
// until another envelope gives units back.
func budgetError(err error) error {
	if grpcstatus.Code(err) == codes.ResourceExhausted {
		return refuse(RefusedBudgetEmpty, "the parent envelope does not have enough free units")
	}
	return err
}
