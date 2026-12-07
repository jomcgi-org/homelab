package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/jomcgi/homelab/projects/factory/connector/intsectriage"
	"github.com/jomcgi/homelab/projects/factory/connector/itsaplan"
	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
	"github.com/jomcgi/homelab/projects/factory/connector/semgreptriage"
)

// runIntsecTriage is the INTSEC triage job (HOME-86,
// templates/intsec-triage.yaml). It reads and comments in INTSEC with the
// homelab-intsec key, files HOME tickets with the homelab-intsec-fix key,
// and holds the only Semgrep key in the triage path: the agent sandbox has
// none.
func runIntsecTriage(log *slog.Logger) error {
	var missing []error
	get := func(name string) string {
		v := os.Getenv(name)
		if v == "" {
			missing = append(missing, errors.New(name+" is required"))
		}
		return v
	}
	configFile := get("INTSEC_TRIAGE_CONFIG")
	itsaplanURL := get("ITSAPLAN_URL")
	keyFile := get("ITSAPLAN_KEY_FILE")
	fixKeyFile := get("ITSAPLAN_FIX_KEY_FILE")
	semgrepKeyFile := get("SEMGREP_KEY_FILE")
	kagentURL := get("KAGENT_URL")
	grpcTarget := get("KAGENT_GRPC_TARGET")
	tokenFile := get("KAGENT_TOKEN_FILE")
	writerURL := get("INTSEC_WRITER_URL")
	runID := get("INTSEC_TRIAGE_RUN")
	if err := errors.Join(missing...); err != nil {
		return err
	}
	raw, err := os.ReadFile(configFile)
	if err != nil {
		return err
	}
	var cfg intsectriage.Config
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return err
	}
	keyOf := func(want, file string) func(string) (string, error) {
		return func(agent string) (string, error) {
			if agent != want {
				return "", errors.New("this client holds only the " + want + " key")
			}
			b, err := os.ReadFile(file)
			return strings.TrimSpace(string(b)), err
		}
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
	job := &intsectriage.Job{
		RecordAttempt: record,
		Config:        cfg,
		Tracker:       &itsaplan.Client{BaseURL: itsaplanURL, KeyFunc: keyOf(cfg.AgentKey, keyFile), Coordinator: cfg.AgentKey},
		Fixes:         &itsaplan.Client{BaseURL: itsaplanURL, KeyFunc: keyOf(cfg.FixAgentKey, fixKeyFile), Coordinator: cfg.FixAgentKey},
		Semgrep:       &semgrepAPI{keyFile: semgrepKeyFile, slug: cfg.Deployment, client: semgreptriage.Client(nil)},
		Sessions:      sessions,
		Tasks:         &kagent.A2A{BaseURL: kagentURL, Tokens: tokens, SendTimeout: kagent.CoderSendTimeout},
		RunID:         runID,
		Log:           log,
	}
	// The chart sets the token file only while intsecTriage.dependabot is on.
	if file := os.Getenv("DEPENDABOT_TOKEN_FILE"); file != "" {
		job.Dependabot = &intsectriage.GitHubAlerts{
			BaseURL: "https://api.github.com",
			Repo:    strings.TrimPrefix(cfg.Repository, "https://github.com/"),
			Token: func() (string, error) {
				b, err := os.ReadFile(file)
				return strings.TrimSpace(string(b)), err
			},
			Client: semgreptriage.Client(nil),
		}
	}
	return job.Run(ctx)
}

// semgrepAPI reads the key from its mounted file on each call.
type semgrepAPI struct {
	keyFile string
	slug    string
	client  *http.Client
}

func (s *semgrepAPI) key() string {
	b, err := os.ReadFile(s.keyFile)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func (s *semgrepAPI) Deployment(ctx context.Context) (string, error) {
	return semgreptriage.Deployment(ctx, s.client, s.key(), s.slug)
}

// Ignore accepts an answer that includes the requested finding: Semgrep
// also triages its same-fingerprint copies on other branches.
func (s *semgrepAPI) Ignore(ctx context.Context, org, issueType string, id int64, reason, note string) ([]int64, bool) {
	return semgreptriage.IgnoreIncluding(ctx, s.client, s.key(), org, issueType, id, reason, note)
}
