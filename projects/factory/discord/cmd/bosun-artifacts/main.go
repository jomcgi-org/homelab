// Command bosun-artifacts serves Bosun's artifact tools over MCP at /mcp
// (projects/factory/discord/artifacts) and, with NOTES_BUCKET, the notes
// vault tools at /notes/mcp (projects/factory/discord/notes). LINT_MODE says
// what the put tool does with an HTML page that has a fault: warn, the
// default, stores the page, and block refuses it. With GATE_MODE=block, put
// stores a kit page only after the render gate at GATE_URL finds no fault; off,
// the default, calls no gate. SERVER_MAX_MIB and SERVER_MAX_FILES limit the folder
// of each Discord server, and PRIVATE_MAX_MIB and PRIVATE_MAX_FILES its private
// folder.
package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
	"github.com/jomcgi/homelab/projects/factory/discord/artifacts"
	"github.com/jomcgi/homelab/projects/factory/discord/notes"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if err := run(log); err != nil {
		log.Error("bosun-artifacts stopped", "err", err)
		os.Exit(1)
	}
}

func list(name string) []string {
	var out []string
	for _, v := range strings.Split(os.Getenv(name), ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// limit reads the limit of a folder from <folder>_MAX_MIB and <folder>_MAX_FILES.
func limit(folder string) (artifacts.Limit, error) {
	mib, err := whole(folder + "_MAX_MIB")
	if err != nil {
		return artifacts.Limit{}, err
	}
	files, err := whole(folder + "_MAX_FILES")
	return artifacts.Limit{Bytes: int64(mib) << 20, Files: files}, err
}

// whole reads a whole number from 1 to 2^31-1, so its MiB in bytes fit in an int64.
func whole(name string) (int, error) {
	n, err := strconv.ParseUint(os.Getenv(name), 10, 31)
	if err != nil || n == 0 {
		return 0, errorString(name + " must be a whole number of 1 or more")
	}
	return int(n), nil
}

func run(log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	lint, err := artifacts.ParseLintMode(os.Getenv("LINT_MODE"))
	if err != nil {
		return err
	}
	gate, err := artifacts.NewGate(os.Getenv("GATE_MODE"), os.Getenv("GATE_URL"))
	if err != nil {
		return err
	}
	var limits artifacts.Limits
	if limits.Server, err = limit("SERVER"); err != nil {
		return err
	}
	if limits.Private, err = limit("PRIVATE"); err != nil {
		return err
	}
	s3, err := artifacts.NewS3(os.Getenv("AWS_ENDPOINT_URL"), os.Getenv("AWS_REGION"), os.Getenv("BUCKET"),
		os.Getenv("AWS_ACCESS_KEY_ID"), os.Getenv("AWS_SECRET_ACCESS_KEY"))
	if err != nil {
		return err
	}
	servers := map[string]bool{}
	for _, s := range list("ARTIFACT_SERVERS") {
		servers[s] = true
	}
	atespaces := list("ACTOR_JWT_ATESPACES")
	if len(atespaces) == 0 {
		// An empty list would admit every atespace's actors.
		return errorString("ACTOR_JWT_ATESPACES is required")
	}
	verifier, err := actorjwt.New(actorjwt.Options{
		Issuer:           os.Getenv("ACTOR_JWT_ISSUER"),
		Audience:         os.Getenv("ACTOR_JWT_AUDIENCE"),
		CAFile:           os.Getenv("ACTOR_JWT_CA_FILE"),
		AllowedAtespaces: atespaces,
		Logger:           log,
	})
	if err != nil {
		return err
	}
	go verifier.Run(ctx)

	mux := http.NewServeMux()
	mux.Handle("/mcp", &artifacts.Handler{
		Store:    &artifacts.Store{S3: s3, BaseURL: strings.TrimRight(os.Getenv("ARTIFACT_BASE_URL"), "/"), Servers: servers, Lint: lint, Gate: gate, Limits: limits},
		Verifier: verifier,
		Log:      log,
	})
	if os.Getenv("NOTES_BUCKET") != "" {
		h, err := notesHandler(servers, verifier, log)
		if err != nil {
			return err
		}
		mux.Handle("/notes/mcp", h)
	}
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	addr := os.Getenv("ADDR")
	if addr == "" {
		addr = ":8080"
	}
	srv := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: time.Minute}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()
	log.Info("listening", "addr", addr, "servers", len(servers), "atespaces", atespaces, "lint", lint, "gate", gate != nil)
	if err := srv.ListenAndServe(); err != http.ErrServerClosed {
		return err
	}
	return nil
}

// notesHandler serves the notes vault. Its bucket key (NOTES_AWS_*, from
// the bosun-notes-s3 Secret) is separate from the artifact key, and the
// bridge at NOTES_BRIDGE_URL names each calling session's server.
// GLOVES_OFF_ATESPACES lists the gloves-off agent's atespaces, whose notes
// stay in their own folder (notes.GlovesOff, HOME-938).
func notesHandler(servers map[string]bool, verifier *actorjwt.Verifier, log *slog.Logger) (http.Handler, error) {
	bridge := os.Getenv("NOTES_BRIDGE_URL")
	if bridge == "" {
		return nil, errorString("NOTES_BRIDGE_URL is required with NOTES_BUCKET")
	}
	s3, err := artifacts.NewS3(os.Getenv("NOTES_AWS_ENDPOINT_URL"), os.Getenv("NOTES_AWS_REGION"), os.Getenv("NOTES_BUCKET"),
		os.Getenv("NOTES_AWS_ACCESS_KEY_ID"), os.Getenv("NOTES_AWS_SECRET_ACCESS_KEY"))
	if err != nil {
		return nil, err
	}
	gloves := map[string]bool{}
	for _, a := range list("GLOVES_OFF_ATESPACES") {
		gloves[a] = true
	}
	log.Info("notes on", "bucket", os.Getenv("NOTES_BUCKET"), "glovesOff", list("GLOVES_OFF_ATESPACES"))
	return &notes.Handler{
		Store:     &notes.Store{Bucket: s3, Servers: servers},
		Places:    &notes.BridgePlaces{URL: bridge},
		Verifier:  verifier,
		Log:       log.With("service", "notes"),
		GlovesOff: gloves,
	}, nil
}

type errorString string

func (e errorString) Error() string { return string(e) }
