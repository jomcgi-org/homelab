package author

import (
	"context"
	"encoding/pem"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	meshv1 "github.com/jomcgi-org/ate-mesh/proto/mesh/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

type budgetServer struct {
	meshv1.UnimplementedMeterServiceServer
	t *testing.T
}

func (s budgetServer) check(ctx context.Context, token string) {
	if got := metadata.ValueFromIncomingContext(ctx, "authorization"); len(got) != 1 || got[0] != "Bearer "+token {
		s.t.Error("missing or stale meter credential")
	}
}

const testItem = "tenant=homelab/factory-pool/wi=HOME-2795"

func (s budgetServer) Allocate(ctx context.Context, q *meshv1.AllocateRequest) (*meshv1.AllocateResponse, error) {
	s.check(ctx, "first")
	if q.RequestId != "allocate-run1" || q.ParentPath != factoryPool || q.ChildPath != testItem || q.AmountUnits != 10_000_000 || q.Reason == "" {
		s.t.Errorf("allocate = %v", q)
	}
	return &meshv1.AllocateResponse{}, nil
}

func (s budgetServer) Transfer(ctx context.Context, q *meshv1.TransferRequest) (*meshv1.TransferResponse, error) {
	s.check(ctx, "second")
	return &meshv1.TransferResponse{}, nil
}

func (s budgetServer) Reclaim(ctx context.Context, q *meshv1.ReclaimRequest) (*meshv1.ReclaimResponse, error) {
	s.check(ctx, "second")
	if q.RequestId != "reclaim-run1" || q.ParentPath != factoryPool || q.ChildPath != testItem || q.Reason == "" {
		s.t.Errorf("reclaim = %v", q)
	}
	return &meshv1.ReclaimResponse{ReclaimedUnits: 100}, nil
}

func (s budgetServer) GetBalance(ctx context.Context, q *meshv1.GetBalanceRequest) (*meshv1.GetBalanceResponse, error) {
	s.check(ctx, "second")
	return &meshv1.GetBalanceResponse{Balance: &meshv1.AccountBalance{Path: q.Path, Available: 1234}}, nil
}

func TestBudgetActivitiesUseTLSAndRotateToken(t *testing.T) {
	server := grpc.NewServer()
	meshv1.RegisterMeterServiceServer(server, budgetServer{t: t})
	srv := httptest.NewUnstartedServer(server)
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	dir := t.TempDir()
	write := func(name string, data []byte) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	ca := write("ca.crt", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
	token := write("token", []byte("first\n"))
	meter, closeMeter, err := NewBudgetMeter(strings.TrimPrefix(srv.URL, "https://"), token, ca)
	if err != nil {
		t.Fatal(err)
	}
	defer closeMeter()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	a := AuthorApplyActivities{Meter: meter}
	in := WorkItemBudget{IssueKey: "HOME-2795", RunID: "run1"}
	for range 2 {
		if err := a.AllocateWorkItemBudget(ctx, in); err != nil {
			t.Fatal(err)
		}
	}
	write("token", []byte("second"))
	if got, err := FactoryPoolAvailable(ctx, meter); err != nil || got != 1234 {
		t.Fatalf("balance = %d, %v", got, err)
	}
	if _, err := meter.Transfer(ctx, &meshv1.TransferRequest{RequestId: "move", FromPath: testItem, ToPath: factoryPool, AmountUnits: 1, Reason: "test"}); err != nil {
		t.Fatal(err)
	}
	if err := a.ReclaimWorkItemBudget(ctx, in); err != nil {
		t.Fatal(err)
	}
	write("token", nil)
	if _, err := FactoryPoolAvailable(ctx, meter); err == nil {
		t.Fatal("accepted an empty credential")
	}
}

func TestBudgetRejectsInvalidInput(t *testing.T) {
	if _, _, err := NewBudgetMeter("endpoint", "", ""); err == nil {
		t.Fatal("accepted a partial configuration")
	}
	a := AuthorApplyActivities{}
	if err := a.AllocateWorkItemBudget(t.Context(), WorkItemBudget{IssueKey: "HOME-1", RunID: "run"}); err == nil {
		t.Fatal("allocated without a meter")
	}
	a.Meter = meshv1.NewMeterServiceClient(nil)
	for _, key := range []string{"", "INTSEC-1", "HOME-1/wi=x"} {
		if err := a.ReclaimWorkItemBudget(t.Context(), WorkItemBudget{IssueKey: key, RunID: "run"}); err == nil {
			t.Fatalf("accepted %q", key)
		}
	}
}
