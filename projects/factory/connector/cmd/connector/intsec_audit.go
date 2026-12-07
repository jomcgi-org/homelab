package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/jomcgi/homelab/projects/factory/connector/intsecaudit"
	"github.com/jomcgi/homelab/projects/factory/connector/itsaplan"
	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
)

// runIntsecAudit is the weekly INTSEC audit job (HOME-235,
// templates/intsec-audit.yaml). It runs as its own ServiceAccount, so its
// kagent sessions are not the connector's, and writes to itsaplan only with
// the homelab-intsec key.
func runIntsecAudit(log *slog.Logger) error {
	env := func(name string) (string, error) {
		v := os.Getenv(name)
		if v == "" {
			return "", errors.New(name + " is required")
		}
		return v, nil
	}
	var missing []error
	get := func(name string) string {
		v, err := env(name)
		if err != nil {
			missing = append(missing, err)
		}
		return v
	}
	configFile := get("INTSEC_AUDIT_CONFIG")
	itsaplanURL := get("ITSAPLAN_URL")
	keyFile := get("ITSAPLAN_KEY_FILE")
	kagentURL := get("KAGENT_URL")
	grpcTarget := get("KAGENT_GRPC_TARGET")
	tokenFile := get("KAGENT_TOKEN_FILE")
	writerURL := get("INTSEC_WRITER_URL")
	runID := get("INTSEC_AUDIT_RUN")
	if err := errors.Join(missing...); err != nil {
		return err
	}
	raw, err := os.ReadFile(configFile)
	if err != nil {
		return err
	}
	var cfg intsecaudit.Config
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return err
	}
	key := func(agent string) (string, error) {
		if agent != cfg.AgentKey {
			return "", errors.New("the job holds only its own key")
		}
		b, err := os.ReadFile(keyFile)
		return strings.TrimSpace(string(b)), err
	}
	tokens := &kagent.TokenSource{Path: tokenFile}
	sessions, err := kagent.DialSessions(grpcTarget, tokens)
	if err != nil {
		return err
	}
	defer sessions.Close()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	record, err := remoteReminderWriter(ctx, writerURL, runID)
	if err != nil {
		return err
	}
	job := &intsecaudit.Job{
		RecordAttempt: record,
		Config:        cfg,
		Tracker:       &itsaplan.Client{BaseURL: itsaplanURL, KeyFunc: key, Coordinator: cfg.AgentKey},
		Sessions:      sessions,
		Tasks:         &kagent.A2A{BaseURL: kagentURL, Tokens: tokens, SendTimeout: kagent.CoderSendTimeout},
		RunID:         runID,
		Log:           log,
	}
	return job.Run(ctx)
}
