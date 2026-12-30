// Command ci-attester runs factory-ci-attester, the only writer of
// candidate_ci_v1 (RFC 5, REV-1).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/jomcgi/homelab/projects/factory/broker/auth"
	"github.com/jomcgi/homelab/projects/factory/v2/ci-attester/attester"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(os.Args[1:], logger); err != nil {
		logger.Error("factory-ci-attester stopped", "err", err)
		os.Exit(1)
	}
}

func run(args []string, logger *slog.Logger) error {
	fs := flag.NewFlagSet("factory-ci-attester", flag.ContinueOnError)
	listen := fs.String("listen", ":8080", "address for ServiceAccounts, which TokenReview authenticates")
	sessionListen := fs.String("session-listen", "", "loopback address for kubectl port-forward (empty: none)")
	subjects := fs.String("allowed-subjects", "", "comma-separated ServiceAccount subjects that can ask for a run")
	audience := fs.String("token-review-audience", "factory-ci-attester", "audience of the token of a caller")
	repository := fs.String("repository", "", "the one GitHub repository, as owner/name")
	workDir := fs.String("work-dir", "/work", "directory for git")
	depth := fs.Int("main-depth", 2000, "commits of main to fetch at the start")
	remoteURL := fs.String("remote-url", "", "URL of the ate-ci-runner session server")
	artifactsURL := fs.String("artifacts-url", "", "URL of factory-artifacts")
	artifactsToken := fs.String("artifacts-token-file", "", "token file for factory-artifacts")
	seed := fs.String("seed-image", "", "the image of the sandboxes, as ghcr.io/owner/name:tag")
	timeout := fs.Duration("timeout", 50*time.Minute, "limit of one run")
	ttl := fs.Duration("ttl", 24*time.Hour, "life of a record")
	if err := fs.Parse(args); err != nil {
		return err
	}
	registry, image, _ := strings.Cut(*seed, "/")
	imageName, tag, _ := strings.Cut(image, ":")
	for name, value := range map[string]string{
		"repository": *repository, "remote-url": *remoteURL, "artifacts-url": *artifactsURL,
		"artifacts-token-file": *artifactsToken, "seed-image": tag,
	} {
		if value == "" {
			return fmt.Errorf("--%s is required", name)
		}
	}
	if *sessionListen != "" {
		host, _, err := net.SplitHostPort(*sessionListen)
		if err != nil || !net.ParseIP(host).IsLoopback() {
			return fmt.Errorf("--session-listen %q is not a loopback address: only kubectl port-forward can guard it", *sessionListen)
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	restConfig, err := rest.InClusterConfig()
	if err != nil {
		return err
	}
	client, err := kubernetes.NewForConfig(restConfig)
	if err != nil {
		return err
	}
	reviewer := &auth.Reviewer{Client: client, Audience: *audience, Logger: logger}
	allowed := strings.FieldsFunc(*subjects, func(r rune) bool { return r == ',' })

	repo := &attester.Repo{
		Repository: *repository,
		Remote:     "https://github.com/" + *repository + ".git",
		Dir:        *workDir + "/main.git",
		Depth:      *depth,
	}
	// A process that was killed can leave lock files of git behind.
	if err := os.RemoveAll(repo.Dir); err != nil {
		return err
	}
	if err := repo.Sync(ctx); err != nil {
		return fmt.Errorf("fetch main: %w", err)
	}
	server := &attester.Server{Config: attester.Config{
		Repo:   repo,
		Runner: &attester.Runner{URL: *remoteURL, Client: &http.Client{}, Retry: 15 * time.Second},
		Store:  &attester.Store{URL: *artifactsURL, TokenFile: *artifactsToken, Client: &http.Client{}},
		Image: &attester.SeedImage{
			Registry: "https://" + registry, Repository: imageName, Tag: tag, Client: &http.Client{},
		},
		Timeout: *timeout, TTL: *ttl, MaxBundleBytes: 64 << 20, Logger: logger,
	}}

	listeners := map[string]http.Handler{
		*listen: server.Handler(func(next http.Handler) http.Handler { return reviewer.Require(allowed, next) }),
	}
	if *sessionListen != "" {
		// RBAC for pods/portforward decides who reaches the loopback address.
		listeners[*sessionListen] = server.Handler(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				next.ServeHTTP(w, r.WithContext(auth.WithUser(r.Context(), "kubectl port-forward")))
			})
		})
	}
	errs := make(chan error, len(listeners))
	var servers []*http.Server
	for addr, handler := range listeners {
		srv := &http.Server{
			Addr: addr, Handler: handler, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute,
			// A stop ends the run, which then deletes its sandbox.
			BaseContext: func(net.Listener) context.Context { return ctx },
		}
		servers = append(servers, srv)
		go func() { errs <- srv.ListenAndServe() }()
	}
	logger.Info("factory-ci-attester listening", "addr", *listen, "session_addr", *sessionListen)

	select {
	case err := <-errs:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	for _, srv := range servers {
		err = errors.Join(err, srv.Shutdown(shutdown))
	}
	return err
}
