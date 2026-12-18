// Package bootstrap initializes Temporal PostgreSQL schemas from Temporal's
// embedded SQL assets and idempotently registers configured namespaces.
package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	persistencespb "go.temporal.io/server/api/persistence/v1"
	"go.temporal.io/server/common"
	"go.temporal.io/server/common/config"
	"go.temporal.io/server/common/headers"
	"go.temporal.io/server/common/log"
	"go.temporal.io/server/common/log/tag"
	"go.temporal.io/server/common/metrics"
	"go.temporal.io/server/common/persistence"
	persistenceClient "go.temporal.io/server/common/persistence/client"
	"go.temporal.io/server/common/persistence/serialization"
	"go.temporal.io/server/common/resolver"
	"go.temporal.io/server/common/telemetry"
	"go.temporal.io/server/temporal"
	"go.temporal.io/server/tools/common/schema"
	sqltool "go.temporal.io/server/tools/sql"
	"google.golang.org/protobuf/types/known/durationpb"
)

const (
	// Embedded PostgreSQL v12 schema paths inside go.temporal.io/server/schema.Assets().
	SchemaTemporalPG12   = "postgresql/v12/temporal"
	SchemaVisibilityPG12 = "postgresql/v12/visibility"

	// DefaultNamespaceRetention is the retention period applied to bootstrapped namespaces.
	DefaultNamespaceRetention = 7 * 24 * time.Hour
)

// SchemaTarget identifies one SQL store and its embedded Temporal schema directory.
type SchemaTarget struct {
	StoreName  string
	SchemaName string
	SQL        *config.SQL
}

// ExtractSQLTargets returns the configured default and visibility SQL stores from cfg.
func ExtractSQLTargets(cfg *config.Config) ([]SchemaTarget, error) {
	if cfg == nil {
		return nil, errors.New("temporal config is nil")
	}
	var targets []SchemaTarget
	if cfg.Persistence.DefaultStore != "" {
		ds, ok := cfg.Persistence.DataStores[cfg.Persistence.DefaultStore]
		if !ok {
			return nil, fmt.Errorf("default persistence store %q not found in dataStores", cfg.Persistence.DefaultStore)
		}
		if ds.SQL != nil {
			targets = append(targets, SchemaTarget{
				StoreName:  cfg.Persistence.DefaultStore,
				SchemaName: SchemaTemporalPG12,
				SQL:        ds.SQL,
			})
		}
	}
	if cfg.Persistence.VisibilityStore != "" {
		ds, ok := cfg.Persistence.DataStores[cfg.Persistence.VisibilityStore]
		if !ok {
			return nil, fmt.Errorf("visibility persistence store %q not found in dataStores", cfg.Persistence.VisibilityStore)
		}
		if ds.SQL != nil {
			targets = append(targets, SchemaTarget{
				StoreName:  cfg.Persistence.VisibilityStore,
				SchemaName: SchemaVisibilityPG12,
				SQL:        ds.SQL,
			})
		}
	}
	if len(targets) == 0 {
		return nil, errors.New("no SQL dataStores configured for schema setup")
	}
	return targets, nil
}

// SetupSchemas idempotently creates the schema version tables (initial version 0.0)
// and applies all embedded PostgreSQL v12 schema migrations for default and visibility stores.
func SetupSchemas(cfg *config.Config, logger log.Logger) error {
	targets, err := ExtractSQLTargets(cfg)
	if err != nil {
		return err
	}
	for _, target := range targets {
		if err := applySchemaTarget(target, logger); err != nil {
			return fmt.Errorf("setup schema for store %q (%s): %w", target.StoreName, target.SchemaName, err)
		}
	}
	return nil
}

func applySchemaTarget(target SchemaTarget, logger log.Logger) error {
	conn, err := sqltool.NewConnection(target.SQL, logger)
	if err != nil {
		return fmt.Errorf("connect sql store: %w", err)
	}
	defer conn.Close()

	setupTask := schema.NewSetupSchemaTask(conn, &schema.SetupConfig{
		InitialVersion: "0.0",
	}, logger)
	if err := setupTask.Run(); err != nil {
		return fmt.Errorf("initialize schema version tables: %w", err)
	}

	updateTask := schema.NewUpdateSchemaTask(conn, &schema.UpdateConfig{
		DBName:     target.SQL.DatabaseName,
		SchemaName: target.SchemaName,
	}, logger)
	if err := updateTask.Run(); err != nil {
		return fmt.Errorf("apply embedded schema migrations: %w", err)
	}
	return nil
}

// BuildNamespaceRequest builds a persistence CreateNamespaceRequest for a local namespace.
func BuildNamespaceRequest(name, clusterName string, retention time.Duration) (*persistence.CreateNamespaceRequest, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, errors.New("namespace name is empty")
	}
	if strings.TrimSpace(clusterName) == "" {
		return nil, errors.New("cluster name is empty")
	}
	if retention <= 0 {
		retention = DefaultNamespaceRetention
	}
	return &persistence.CreateNamespaceRequest{
		Namespace: &persistencespb.NamespaceDetail{
			Info: &persistencespb.NamespaceInfo{
				Id:          uuid.NewString(),
				Name:        name,
				State:       enumspb.NAMESPACE_STATE_REGISTERED,
				Description: "Factory v2 bootstrapped namespace",
			},
			Config: &persistencespb.NamespaceConfig{
				Retention:               durationpb.New(retention),
				HistoryArchivalState:    enumspb.ARCHIVAL_STATE_DISABLED,
				VisibilityArchivalState: enumspb.ARCHIVAL_STATE_DISABLED,
			},
			ReplicationConfig: &persistencespb.NamespaceReplicationConfig{
				ActiveClusterName: clusterName,
				Clusters:          []string{clusterName},
			},
			FailoverVersion:             common.EmptyVersion,
			FailoverNotificationVersion: -1,
		},
		IsGlobalNamespace: false,
	}, nil
}

// EnsureNamespaces idempotently registers each requested namespace directly in
// Temporal metadata persistence before the frontend starts serving.
func EnsureNamespaces(ctx context.Context, cfg *config.Config, namespaces []string, retention time.Duration, logger log.Logger) error {
	cleaned := ParseNamespaceList(namespaces)
	if len(cleaned) == 0 {
		return nil
	}
	if cfg == nil {
		return errors.New("temporal config is nil")
	}
	clusterName := cfg.ClusterMetadata.CurrentClusterName
	if strings.TrimSpace(clusterName) == "" {
		clusterName = "active"
	}

	serializer := serialization.NewSerializer()
	dataStoreFactory := persistenceClient.DataStoreFactoryProvider(
		persistenceClient.ClusterName(clusterName),
		resolver.NewNoopResolver(),
		&cfg.Persistence,
		nil,
		logger,
		metrics.NoopMetricsHandler,
		telemetry.NoopTracerProvider,
		serializer,
	)
	return EnsureNamespacesWithDataStoreFactory(ctx, dataStoreFactory, &cfg.Persistence, clusterName, cleaned, retention, logger)
}

// EnsureNamespacesWithDataStoreFactory builds a Temporal persistence factory
// with a non-nil serializer (required by Temporal v1.33+ metadataManagerImpl)
// and registers each namespace idempotently.
func EnsureNamespacesWithDataStoreFactory(
	ctx context.Context,
	dataStoreFactory persistence.DataStoreFactory,
	persistenceCfg *config.Persistence,
	clusterName string,
	namespaces []string,
	retention time.Duration,
	logger log.Logger,
) error {
	factory := temporal.PersistenceFactoryProvider()(persistenceClient.NewFactoryParams{
		DataStoreFactory: dataStoreFactory,
		Cfg:              persistenceCfg,
		ClusterName:      persistenceClient.ClusterName(clusterName),
		MetricsHandler:   metrics.NoopMetricsHandler,
		Logger:           logger,
		Serializer:       serialization.NewSerializer(),
	})
	defer factory.Close()

	metadataManager, err := factory.NewMetadataManager()
	if err != nil {
		return fmt.Errorf("initialize metadata manager: %w", err)
	}
	defer metadataManager.Close()

	return EnsureNamespacesWithManager(ctx, metadataManager, clusterName, namespaces, retention, logger)
}

// EnsureNamespacesWithManager registers each namespace using manager, ignoring NamespaceAlreadyExists.
func EnsureNamespacesWithManager(
	ctx context.Context,
	manager persistence.MetadataManager,
	clusterName string,
	namespaces []string,
	retention time.Duration,
	logger log.Logger,
) error {
	ctx, cancel := context.WithTimeout(
		headers.SetCallerInfo(ctx, headers.SystemBackgroundHighCallerInfo),
		30*time.Second,
	)
	defer cancel()

	for _, ns := range ParseNamespaceList(namespaces) {
		req, err := BuildNamespaceRequest(ns, clusterName, retention)
		if err != nil {
			return err
		}
		_, err = manager.CreateNamespace(ctx, req)
		if err != nil {
			var existsErr *serviceerror.NamespaceAlreadyExists
			if errors.As(err, &existsErr) {
				logger.Info("Namespace already registered", tag.WorkflowNamespace(ns))
				continue
			}
			return fmt.Errorf("register namespace %q: %w", ns, err)
		}
		logger.Info("Bootstrapped namespace", tag.WorkflowNamespace(ns))
	}
	return nil
}

// ParseNamespaceList trims whitespace, drops empty entries, and deduplicates names.
func ParseNamespaceList(raw []string) []string {
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, entry := range raw {
		for _, part := range strings.Split(entry, ",") {
			ns := strings.TrimSpace(part)
			if ns == "" {
				continue
			}
			if _, ok := seen[ns]; ok {
				continue
			}
			seen[ns] = struct{}{}
			out = append(out, ns)
		}
	}
	return out
}
