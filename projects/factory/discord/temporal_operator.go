package discord

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"os"
	"strings"

	"go.temporal.io/sdk/client"
)

type (
	OperatorTemporal struct{ Address, Namespace, ServerName, CertFile, CAFile, WorkflowID string }
	SteerArgs        struct {
		Instructions   string `json:"instructions,omitempty"`
		Action         string `json:"action,omitempty"`
		IdempotencyKey string `json:"idempotency_key"`
	}
)

// Operator calls are infrequent. Read both projected bundles on each dial,
// including after a trust root rotation.
func (t OperatorTemporal) run(ctx context.Context, steer *SteerArgs) (any, error) {
	if t.Address == "" || t.Namespace == "" || t.ServerName == "" || t.WorkflowID == "" {
		return nil, errors.New("Temporal unavailable")
	}
	bundle, err := os.ReadFile(t.CertFile)
	if err != nil {
		return nil, err
	}
	pair, err := tls.X509KeyPair(bundle, bundle)
	if err != nil {
		return nil, err
	}
	roots := x509.NewCertPool()
	ca, err := os.ReadFile(t.CAFile)
	if err != nil || !roots.AppendCertsFromPEM(ca) {
		return nil, errors.New("Temporal CA unavailable")
	}
	c, err := client.DialContext(ctx, client.Options{
		HostPort: t.Address, Namespace: t.Namespace,
		ConnectionOptions: client.ConnectionOptions{TLS: &tls.Config{
			MinVersion: tls.VersionTLS12, ServerName: t.ServerName,
			RootCAs: roots, Certificates: []tls.Certificate{pair},
		}},
	})
	if err != nil {
		return nil, err
	}
	defer c.Close()
	var result map[string]any
	if steer == nil {
		value, err := c.QueryWorkflow(ctx, t.WorkflowID, "", "factory-orchestrator-status")
		if err != nil {
			return nil, err
		}
		err = value.Get(&result)
		return result, err
	}
	opts, err := t.update(*steer)
	if err != nil {
		return nil, err
	}
	handle, err := c.UpdateWorkflow(ctx, opts)
	if err != nil {
		return nil, err
	}
	err = handle.Get(ctx, &result)
	return result, err
}

func (t OperatorTemporal) update(a SteerArgs) (client.UpdateWorkflowOptions, error) {
	if (a.Action != "" && a.Action != "wake" && a.Action != "stop") || (a.Action == "" && strings.TrimSpace(a.Instructions) == "") {
		return client.UpdateWorkflowOptions{}, errors.New("invalid steer")
	}
	if a.IdempotencyKey == "" {
		a.IdempotencyKey = rand.Text()
	}
	payload := struct {
		Operator string `json:"operator"`
		SteerArgs
	}{"jomcgi", a}
	return client.UpdateWorkflowOptions{
		WorkflowID: t.WorkflowID, UpdateName: "factory-orchestrator-human-steer",
		UpdateID: "bosun-" + a.IdempotencyKey, Args: []any{payload},
		WaitForStage: client.WorkflowUpdateStageCompleted,
	}, nil
}
