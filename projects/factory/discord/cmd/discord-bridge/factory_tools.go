package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
	"github.com/jomcgi/homelab/projects/factory/discord"
	"github.com/jomcgi/homelab/projects/factory/discord/archive"
)

func wireFactoryTools(ctx context.Context, log *slog.Logger, mux *http.ServeMux, b *discord.Bridge, rest *discord.REST, store *lazyStore) error {
	if key := os.Getenv("REQUESTS_ITSAPLAN_KEY_FILE"); key != "" {
		if store == nil || os.Getenv("REQUESTS_ITSAPLAN_URL") == "" || os.Getenv("REQUESTS_PROJECT") != "HOME" || os.Getenv("REQUESTS_LABEL") != "bosun-fr" {
			return errors.New("feature requests need the archive and HOME bosun-fr tracker configuration")
		}
		b.FeatureRequests = &discord.FeatureRequests{Store: store, Tracker: discord.Itsaplan{BaseURL: os.Getenv("REQUESTS_ITSAPLAN_URL"), KeyFile: key}, Project: "HOME", Label: "bosun-fr"}
		go b.RunFeatureRequests(ctx, rest)
	}
	audience := os.Getenv("OPERATOR_MCP_AUDIENCE")
	if audience == "" {
		return nil
	}
	if audience != "bosun-operator-mcp" || os.Getenv("OPERATOR_ITSAPLAN_KEY_FILE") == "" || os.Getenv("OPERATOR_ITSAPLAN_URL") == "" ||
		os.Getenv("OPERATOR_PROJECT") != "HOME" || os.Getenv("OPERATOR_REPO_OWNER") != "jomcgi-org" ||
		os.Getenv("OPERATOR_REPO_NAME") != "homelab" || os.Getenv("OPERATOR_REPO_REF") != "main" {
		return errors.New("operator tools require the homelab main and HOME configuration")
	}
	v, err := actorjwt.New(actorjwt.Options{Issuer: os.Getenv("ACTOR_JWT_ISSUER"), Audience: audience, CAFile: os.Getenv("ACTOR_JWT_CA_FILE"), AllowedAtespaces: []string{"factory-discord-operator"}, Logger: log})
	if err != nil {
		return err
	}
	go v.Run(ctx)
	mux.Handle("/operator/mcp", &discord.OperatorHandler{
		Verifier: v,
		Tracker:  discord.Itsaplan{BaseURL: os.Getenv("OPERATOR_ITSAPLAN_URL"), KeyFile: os.Getenv("OPERATOR_ITSAPLAN_KEY_FILE")},
		Temporal: discord.OperatorTemporal{
			Address: os.Getenv("TEMPORAL_ADDRESS"), Namespace: os.Getenv("TEMPORAL_NAMESPACE"),
			ServerName: os.Getenv("TEMPORAL_SERVER_NAME"), CertFile: os.Getenv("TEMPORAL_CLIENT_CERT_FILE"),
			CAFile: os.Getenv("TEMPORAL_CA_FILE"), WorkflowID: os.Getenv("FACTORY_ORCHESTRATOR_WORKFLOW_ID"),
		},
	})
	return nil
}

// wireTickets gives each part that keeps or lists messages the one set of ticket
// threads (HOME-2862). It needs the archive's database, but not the request tools:
// an earlier bridge can have opened threads.
// invariant: HOME-2862-1
func wireTickets(b *discord.Bridge, rest *discord.REST, archiver *discord.Archiver, store *lazyStore, backfill *discord.Backfill) {
	tickets := discord.NewTicketThreads(store, rest)
	b.Tickets, archiver.Tickets, b.Places.Hidden = tickets, tickets, tickets.Hides
	if backfill != nil {
		backfill.Importer.Tickets = tickets
	}
}

func (l *lazyStore) CreateFeatureRequest(ctx context.Context, row archive.FeatureRequest, operator bool, create func(context.Context) (int64, string, error)) (archive.FeatureRequest, error) {
	s, err := l.store()
	if err != nil {
		return row, err
	}
	return s.CreateFeatureRequest(ctx, row, operator, create)
}

func (l *lazyStore) ListFeatureRequests(ctx context.Context, guild string, channels []string, limit int) ([]archive.FeatureRequest, error) {
	s, err := l.store()
	if err != nil {
		return nil, err
	}
	return s.ListFeatureRequests(ctx, guild, channels, limit)
}

func (l *lazyStore) OpenFeatureRequests(ctx context.Context, guilds []string) ([]archive.FeatureRequest, error) {
	s, err := l.store()
	if err != nil {
		return nil, err
	}
	return s.OpenFeatureRequests(ctx, guilds)
}

func (l *lazyStore) UpdateFeatureRequestState(ctx context.Context, id int64, thread, state string) error {
	s, err := l.store()
	if err != nil {
		return err
	}
	return s.UpdateFeatureRequestState(ctx, id, thread, state)
}

func (l *lazyStore) GetFeatureRequest(ctx context.Context, guild string, channels []string, issueKey string) (archive.FeatureRequest, bool, error) {
	s, err := l.store()
	if err != nil {
		return archive.FeatureRequest{}, false, err
	}
	return s.GetFeatureRequest(ctx, guild, channels, issueKey)
}

func (l *lazyStore) UpdateFeatureRequestTitle(ctx context.Context, id int64, title string) error {
	s, err := l.store()
	if err != nil {
		return err
	}
	return s.UpdateFeatureRequestTitle(ctx, id, title)
}
