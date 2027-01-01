// Command bosun-gallery serves gallery.jomcgi.dev behind the Authentik edge.
package main

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	_ "github.com/lib/pq"

	"github.com/jomcgi/homelab/projects/factory/discord/archive"
	"github.com/jomcgi/homelab/projects/factory/discord/artifacts"
	"github.com/jomcgi/homelab/projects/factory/discord/gallery"
	"github.com/jomcgi/homelab/projects/factory/discord/hindsightview"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if err := run(log); err != nil {
		log.Error("bosun-gallery stopped", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	servers := strings.Split(os.Getenv("GALLERY_SERVERS"), ",")
	for _, server := range servers {
		if !hindsightview.ValidServerID(server) {
			return errors.New("GALLERY_SERVERS must list Discord server IDs")
		}
	}
	places := &hindsightview.PlacesCache{URL: os.Getenv("PLACES_URL"), TTL: time.Minute, Log: log}
	if places.URL == "" || os.Getenv("DATABASE_URL") == "" || os.Getenv("BUCKET") != "bosun-images" {
		return errors.New("PLACES_URL, DATABASE_URL and the bosun-images bucket are required")
	}
	s3, err := artifacts.NewS3(os.Getenv("AWS_ENDPOINT_URL"), os.Getenv("AWS_REGION"), "bosun-images",
		os.Getenv("AWS_ACCESS_KEY_ID"), os.Getenv("AWS_SECRET_ACCESS_KEY"))
	if err != nil {
		return err
	}
	db, err := sql.Open("postgres", os.Getenv("DATABASE_URL"))
	if err != nil {
		return errors.New("invalid database configuration")
	}
	defer db.Close()
	// The image viewer login permits four connections, including during rollout.
	db.SetMaxOpenConns(2)
	db.SetConnMaxIdleTime(5 * time.Minute)
	view := &gallery.Handler{Servers: servers, Places: places, Store: &archive.Store{DB: db}, Bucket: s3}
	srv := &http.Server{
		Addr:              ":8080",
		Handler:           view,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      time.Minute,
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	go places.Poll(ctx)
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()
	log.Info("listening", "addr", srv.Addr, "servers", len(servers))
	if err := srv.ListenAndServe(); err != http.ErrServerClosed {
		return err
	}
	return nil
}
