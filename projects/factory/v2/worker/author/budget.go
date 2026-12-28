package author

import (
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
	factoryPool          = "tenant=homelab/factory-pool"
	WorkItemBudgetMicros = 10_000_000
)

var homeIssue = regexp.MustCompile(`^HOME-[1-9][0-9]*$`)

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
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	res, err := meter.GetBalance(ctx, &meshv1.GetBalanceRequest{Path: factoryPool})
	if err != nil {
		return 0, err
	}
	if res.GetBalance().GetPath() != factoryPool {
		return 0, errors.New("meter returned the wrong factory pool")
	}
	return res.Balance.Available, nil
}

type WorkItemBudget struct {
	IssueKey string `json:"issue_key"`
	RunID    string `json:"run_id"`
}

func (a *AuthorApplyActivities) budgetPath(in WorkItemBudget) (string, error) {
	if a.Meter == nil {
		return "", errors.New("work item budget requires a meter")
	}
	if !homeIssue.MatchString(in.IssueKey) || in.RunID == "" {
		return "", errors.New("work item budget requires a HOME key and run ID")
	}
	return factoryPool + "/wi=" + in.IssueKey, nil
}

func (a *AuthorApplyActivities) AllocateWorkItemBudget(ctx context.Context, in WorkItemBudget) error {
	path, err := a.budgetPath(in)
	if err != nil {
		return err
	}
	_, err = a.Meter.Allocate(ctx, &meshv1.AllocateRequest{
		RequestId: "allocate-" + in.RunID, ParentPath: factoryPool, ChildPath: path,
		AmountUnits: WorkItemBudgetMicros, Reason: "Start " + in.IssueKey,
	})
	return err
}

func (a *AuthorApplyActivities) ReclaimWorkItemBudget(ctx context.Context, in WorkItemBudget) error {
	path, err := a.budgetPath(in)
	if err != nil {
		return err
	}
	_, err = a.Meter.Reclaim(ctx, &meshv1.ReclaimRequest{
		RequestId: "reclaim-" + in.RunID, ParentPath: factoryPool, ChildPath: path,
		Reason: "Finish " + in.IssueKey,
	})
	// A lost Allocate reply also schedules cleanup. It may never have committed.
	if grpcstatus.Code(err) == codes.NotFound {
		return nil
	}
	return err
}
