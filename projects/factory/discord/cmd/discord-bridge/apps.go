package main

import (
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"strings"

	"github.com/jomcgi/homelab/projects/factory/discord"
)

// The archive's database keeps which apps exist.
var _ discord.AppStore = (*lazyStore)(nil)

// wireApps turns on the live apps of OpenRouter turns (HOME-2798, discord/apps.go)
// with SESSION_MESH_CONTROL_URL, SESSION_MESH_INGRESS_URL and
// SESSION_MESH_TOKEN_FILE. The bridge does not start with only a part of them, or
// without the archive that keeps the apps. Each request reads the token file.
func wireApps(log *slog.Logger, b *discord.Bridge, store *lazyStore) error {
	control, ingress, token := os.Getenv("SESSION_MESH_CONTROL_URL"), os.Getenv("SESSION_MESH_INGRESS_URL"), os.Getenv("SESSION_MESH_TOKEN_FILE")
	if control == "" && ingress == "" && token == "" {
		return nil
	}
	if control == "" || ingress == "" || token == "" {
		return errors.New("apps: SESSION_MESH_CONTROL_URL, SESSION_MESH_INGRESS_URL and SESSION_MESH_TOKEN_FILE are required together")
	}
	if store == nil {
		return errors.New("apps: ARCHIVE_DATABASE_URL_FILE is required, because the archive keeps the apps")
	}
	for name, value := range map[string]*string{"SESSION_MESH_CONTROL_URL": &control, "SESSION_MESH_INGRESS_URL": &ingress} {
		*value = strings.TrimRight(*value, "/")
		if u, err := url.Parse(*value); err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" || u.Path != "" {
			return fmt.Errorf("apps: %s is no base URL", name)
		}
	}
	b.Apps = &discord.Apps{
		Mesh:  &discord.AppMesh{ControlURL: control, IngressURL: ingress, Token: fileValue(token)},
		Store: store,
	}
	log.Info("live apps on", "control", control, "ingress", ingress)
	return nil
}
