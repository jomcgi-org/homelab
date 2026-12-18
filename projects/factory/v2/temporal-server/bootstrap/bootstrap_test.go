package bootstrap_test

import (
	"context"
	"io/fs"
	"testing"
	"time"

	"go.temporal.io/api/serviceerror"
	"go.temporal.io/server/common/config"
	"go.temporal.io/server/common/log"
	"go.temporal.io/server/common/persistence"
	dbschemas "go.temporal.io/server/schema"

	"github.com/jomcgi/homelab/projects/factory/v2/temporal-server/bootstrap"
)

func TestEmbeddedPG12SchemasPresent(t *testing.T) {
	assets := dbschemas.Assets()
	for _, dir := range []string{bootstrap.SchemaTemporalPG12, bootstrap.SchemaVisibilityPG12} {
		entries, err := fs.ReadDir(assets, dir+"/versioned")
		if err != nil || len(entries) == 0 {
			t.Fatalf("embedded schema %s/versioned unavailable: entries=%d err=%v", dir, len(entries), err)
		}
	}
}

func TestExtractSQLTargets(t *testing.T) {
	cfg := &config.Config{
		Persistence: config.Persistence{
			DefaultStore:    "default",
			VisibilityStore: "visibility",
			DataStores: map[string]config.DataStore{
				"default": {
					SQL: &config.SQL{PluginName: "postgres12", DatabaseName: "temporal"},
				},
				"visibility": {
					SQL: &config.SQL{PluginName: "postgres12", DatabaseName: "temporal_visibility"},
				},
			},
		},
	}
	targets, err := bootstrap.ExtractSQLTargets(cfg)
	if err != nil {
		t.Fatalf("ExtractSQLTargets: %v", err)
	}
	if len(targets) != 2 {
		t.Fatalf("got %d targets, want 2", len(targets))
	}
	if targets[0].SchemaName != bootstrap.SchemaTemporalPG12 || targets[1].SchemaName != bootstrap.SchemaVisibilityPG12 {
		t.Fatalf("unexpected schema targets: %+v", targets)
	}
}

type fakeMetadataManager struct {
	persistence.MetadataManager
	existing map[string]bool
	created  []string
}

func (f *fakeMetadataManager) CreateNamespace(_ context.Context, req *persistence.CreateNamespaceRequest) (*persistence.CreateNamespaceResponse, error) {
	name := req.Namespace.Info.Name
	if f.existing[name] {
		return nil, serviceerror.NewNamespaceAlreadyExists("exists")
	}
	f.existing[name] = true
	f.created = append(f.created, name)
	return &persistence.CreateNamespaceResponse{ID: req.Namespace.Info.Id}, nil
}

func TestEnsureNamespacesWithManagerIdempotent(t *testing.T) {
	mgr := &fakeMetadataManager{existing: map[string]bool{"factory": true}}
	err := bootstrap.EnsureNamespacesWithManager(
		context.Background(),
		mgr,
		"active",
		[]string{"factory, factory-intsec", "factory-intsec"},
		7*24*time.Hour,
		log.NewNoopLogger(),
	)
	if err != nil {
		t.Fatalf("EnsureNamespacesWithManager: %v", err)
	}
	if len(mgr.created) != 1 || mgr.created[0] != "factory-intsec" {
		t.Fatalf("expected only factory-intsec to be created, got %v", mgr.created)
	}
}

type fakeMetadataStore struct {
	persistence.MetadataStore
	created []string
}

func (f *fakeMetadataStore) Close() {}

func (f *fakeMetadataStore) CreateNamespace(_ context.Context, req *persistence.InternalCreateNamespaceRequest) (*persistence.CreateNamespaceResponse, error) {
	if req.Namespace == nil || len(req.Namespace.Data) == 0 {
		return nil, serviceerror.NewInvalidArgument("expected serialized namespace blob")
	}
	f.created = append(f.created, req.Name)
	return &persistence.CreateNamespaceResponse{ID: req.ID}, nil
}

type fakeDataStoreFactory struct {
	persistence.DataStoreFactory
	store *fakeMetadataStore
}

func (f *fakeDataStoreFactory) Close() {}

func (f *fakeDataStoreFactory) NewMetadataStore() (persistence.MetadataStore, error) {
	return f.store, nil
}

func TestEnsureNamespacesWithDataStoreFactorySerializesNamespaces(t *testing.T) {
	store := &fakeMetadataStore{}
	err := bootstrap.EnsureNamespacesWithDataStoreFactory(
		context.Background(),
		&fakeDataStoreFactory{store: store},
		&config.Persistence{},
		"active",
		[]string{"factory", "factory-intsec"},
		7*24*time.Hour,
		log.NewNoopLogger(),
	)
	if err != nil {
		t.Fatalf("EnsureNamespacesWithDataStoreFactory: %v", err)
	}
	if len(store.created) != 2 || store.created[0] != "factory" || store.created[1] != "factory-intsec" {
		t.Fatalf("created = %v, want [factory factory-intsec]", store.created)
	}
}
