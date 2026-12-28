package main

import (
	"log/slog"
	"os"
	"strings"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
)

// listEnv reads a list with commas, without its empty items.
func listEnv(name string) []string {
	var out []string
	for _, v := range strings.Split(os.Getenv(name), ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// newPeerVerifier checks the actor JWTs of the peer tools at /peers/mcp
// (HOME-2791). It is nil, and the tools are off, without PEER_MCP_AUDIENCE. The
// tools stay off with an error in the log when another variable is missing: an
// empty PEER_MCP_ATESPACES would admit the actors of every atespace.
func newPeerVerifier(log *slog.Logger) (*actorjwt.Verifier, error) {
	audience := os.Getenv("PEER_MCP_AUDIENCE")
	if audience == "" {
		return nil, nil
	}
	issuer, ca, atespaces := os.Getenv("ACTOR_JWT_ISSUER"), os.Getenv("ACTOR_JWT_CA_FILE"), listEnv("PEER_MCP_ATESPACES")
	if issuer == "" || ca == "" || len(atespaces) == 0 {
		log.Error("peer tools off: ACTOR_JWT_ISSUER, ACTOR_JWT_CA_FILE and PEER_MCP_ATESPACES are required with PEER_MCP_AUDIENCE")
		return nil, nil
	}
	v, err := actorjwt.New(actorjwt.Options{
		Issuer: issuer, Audience: audience, CAFile: ca, AllowedAtespaces: atespaces, Logger: log,
	})
	if err != nil {
		return nil, err
	}
	log.Info("peer tools on", "atespaces", atespaces)
	return v, nil
}
