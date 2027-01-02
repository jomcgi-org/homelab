// Package homemanager is the household manager at home.jomcgi.dev: tasks,
// reminders, budget, calendar feed and chat assistant over one PostgreSQL
// database.
package homemanager

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// DefaultModel is the OpenRouter model of the chat assistant.
const DefaultModel = "anthropic/claude-sonnet-5.6"

// Config holds the settings that the process reads from its environment.
type Config struct {
	DatabaseURL      string
	ListenAddr       string
	ProbeAddr        string
	WebDir           string
	HomeAssistantURL string
	PublicBaseURL    string
	BrokerURL        string // empty: the chat is off
	Model            string
}

// LoadConfig reads the configuration through getenv, which is os.Getenv
// outside tests.
func LoadConfig(getenv func(string) string) (Config, error) {
	get := func(key, fallback string) string {
		if v := strings.TrimSpace(getenv(key)); v != "" {
			return v
		}
		return fallback
	}
	c := Config{
		DatabaseURL:      get("DATABASE_URL", ""),
		ListenAddr:       get("LISTEN_ADDR", ":8080"),
		ProbeAddr:        get("PROBE_ADDR", ":9090"),
		WebDir:           get("WEB_DIR", "/app/web"),
		HomeAssistantURL: get("HOME_ASSISTANT_URL", "https://ha.jomcgi.dev"),
		PublicBaseURL:    strings.TrimRight(get("PUBLIC_BASE_URL", "https://home.jomcgi.dev"), "/"),
		BrokerURL:        strings.TrimRight(get("LLM_BROKER_URL", ""), "/"),
		Model:            get("LLM_MODEL", DefaultModel),
	}
	if c.DatabaseURL == "" {
		return Config{}, errors.New("DATABASE_URL is not set")
	}
	for key, value := range map[string]string{
		"HOME_ASSISTANT_URL": c.HomeAssistantURL,
		"PUBLIC_BASE_URL":    c.PublicBaseURL,
		"LLM_BROKER_URL":     c.BrokerURL,
	} {
		if value == "" {
			continue
		}
		u, err := url.Parse(value)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return Config{}, fmt.Errorf("%s is not an http or https URL", key)
		}
	}
	return c, nil
}
