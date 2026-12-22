// Command bosun-hindsight-view serves the members' read-only viewer of Bosun's
// Hindsight memory banks (projects/factory/discord/hindsightview) behind the
// edge at hindsight.jomcgi.dev/<server-id>/.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jomcgi/homelab/projects/factory/discord/hindsightview"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if err := run(log); err != nil {
		log.Error("bosun-hindsight-view stopped", "err", err)
		os.Exit(1)
	}
}

// fileValue reads a mounted Secret file on each request so a rotated tenant
// key takes effect without restarting the pod.
func fileValue(path string) func() (string, error) {
	return func() (string, error) {
		b, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		v := strings.TrimSpace(string(b))
		if v == "" {
			return "", fmt.Errorf("%s is empty", path)
		}
		return v, nil
	}
}

// parseServers parses a comma-separated list of Discord guild IDs, each
// optionally followed by "=display-name".
func parseServers(raw string) (map[string]string, error) {
	servers := map[string]string{}
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		id, name, _ := strings.Cut(entry, "=")
		id = strings.TrimSpace(id)
		name = strings.TrimSpace(name)
		if !hindsightview.ValidServerID(id) {
			return nil, fmt.Errorf("invalid server ID %q in HINDSIGHT_SERVERS", id)
		}
		servers[id] = name
	}
	if len(servers) == 0 {
		return nil, errors.New("HINDSIGHT_SERVERS is required")
	}
	return servers, nil
}

func run(log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	baseURL := strings.TrimSpace(os.Getenv("HINDSIGHT_URL"))
	if baseURL == "" {
		return errors.New("HINDSIGHT_URL is required")
	}
	keyFile := strings.TrimSpace(os.Getenv("HINDSIGHT_KEY_FILE"))
	if keyFile == "" {
		return errors.New("HINDSIGHT_KEY_FILE is required")
	}
	servers, err := parseServers(os.Getenv("HINDSIGHT_SERVERS"))
	if err != nil {
		return err
	}
	recallRPM := 10
	if raw := strings.TrimSpace(os.Getenv("RECALL_RPM")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			return fmt.Errorf("RECALL_RPM must be a positive integer: %q", raw)
		}
		recallRPM = n
	}

	client := &hindsightview.Client{
		BaseURL: baseURL,
		Key:     fileValue(keyFile),
		Servers: servers,
		HTTP:    &http.Client{Timeout: 30 * time.Second},
	}
	var places hindsightview.PlacesProvider
	if placesURL := strings.TrimSpace(os.Getenv("PLACES_URL")); placesURL != "" {
		places = &hindsightview.PlacesCache{
			URL: placesURL,
			TTL: time.Minute,
			Log: log,
		}
	}
	addr := strings.TrimSpace(os.Getenv("ADDR"))
	if addr == "" {
		addr = ":8080"
	}
	srv := &http.Server{
		Addr:              addr,
		Handler:           hindsightview.NewHandler(client, log, hindsightview.Options{RecallRPM: recallRPM, Places: places}),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()
	log.Info("listening", "addr", addr, "servers", len(servers), "hindsight_url", baseURL)
	if err := srv.ListenAndServe(); err != http.ErrServerClosed {
		return err
	}
	return nil
}
