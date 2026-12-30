package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// EphemeralSessionConfig describes the fresh per-turn CLI configuration directory.
type EphemeralSessionConfig struct {
	ConfigDir           string
	RestoredSessionPath string
	Env                 []string
}

// ClaudeWorkspaceSlug maps a workspace path (e.g. "/workspace") to Claude
// Code's native project directory name (e.g. "-workspace").
func ClaudeWorkspaceSlug(workspaceDir string) string {
	cleaned := filepath.ToSlash(filepath.Clean(workspaceDir))
	return strings.ReplaceAll(cleaned, "/", "-")
}

// PrepareEphemeralConfigDir creates a fresh ephemeral config directory for the
// turn with static seed config and optional restored native cli_state.jsonl.gz,
// guaranteeing zero SQLite files and zero credentials.
func PrepareEphemeralConfigDir(workDir, workspaceDir, cli, staticConfigPath, sessionID string, cliStateGz []byte, now time.Time) (*EphemeralSessionConfig, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	baseDir := filepath.Join(workDir, "cli-config")
	if err := os.RemoveAll(baseDir); err != nil {
		return nil, fmt.Errorf("reset ephemeral config dir: %w", err)
	}
	if err := os.MkdirAll(baseDir, 0o700); err != nil {
		return nil, fmt.Errorf("mkdir ephemeral config dir: %w", err)
	}

	out := &EphemeralSessionConfig{}
	switch strings.ToLower(strings.TrimSpace(cli)) {
	case "claude":
		cfgDir := filepath.Join(baseDir, "claude")
		if err := os.MkdirAll(cfgDir, 0o700); err != nil {
			return nil, err
		}
		out.ConfigDir = cfgDir
		out.Env = []string{"CLAUDE_CONFIG_DIR=" + cfgDir}

		src := staticConfigPath
		if src == "" {
			src = "/etc/factory-v2/claude/settings.json"
		}
		if err := copyOptionalFile(src, filepath.Join(cfgDir, "settings.json")); err != nil {
			return nil, fmt.Errorf("copy static claude settings.json: %w", err)
		}

		if len(cliStateGz) > 0 {
			if sessionID == "" {
				return nil, errors.New("session_id is required when restoring claude cli_state.jsonl.gz")
			}
			if err := validateSessionID(sessionID); err != nil {
				return nil, err
			}
			raw, err := gunzipBounded(cliStateGz, MaxSessionRawBytes)
			if err != nil {
				return nil, fmt.Errorf("decompress claude cli_state.jsonl.gz: %w", err)
			}
			projDir := filepath.Join(cfgDir, "projects", ClaudeWorkspaceSlug(workspaceDir))
			if err := os.MkdirAll(projDir, 0o700); err != nil {
				return nil, err
			}
			dst := filepath.Join(projDir, sessionID+".jsonl")
			if err := os.WriteFile(dst, raw, 0o600); err != nil {
				return nil, err
			}
			out.RestoredSessionPath = dst
		}

	case "codex":
		cfgDir := filepath.Join(baseDir, "codex")
		if err := os.MkdirAll(cfgDir, 0o700); err != nil {
			return nil, err
		}
		out.ConfigDir = cfgDir
		out.Env = []string{"CODEX_HOME=" + cfgDir}

		src := staticConfigPath
		if src == "" {
			src = "/etc/factory-v2/codex/config.toml"
		}
		if err := copyOptionalFile(src, filepath.Join(cfgDir, "config.toml")); err != nil {
			return nil, fmt.Errorf("copy static codex config.toml: %w", err)
		}

		if len(cliStateGz) > 0 {
			if sessionID == "" {
				return nil, errors.New("session_id is required when restoring codex cli_state.jsonl.gz")
			}
			if err := validateSessionID(sessionID); err != nil {
				return nil, err
			}
			raw, err := gunzipBounded(cliStateGz, MaxSessionRawBytes)
			if err != nil {
				return nil, fmt.Errorf("decompress codex cli_state.jsonl.gz: %w", err)
			}
			dayDir := filepath.Join(cfgDir, "sessions", now.Format("2006"), now.Format("01"), now.Format("02"))
			if err := os.MkdirAll(dayDir, 0o700); err != nil {
				return nil, err
			}
			fileName := fmt.Sprintf("rollout-%s-%s.jsonl", now.Format("2006-01-02T15-04-05"), sessionID)
			dst := filepath.Join(dayDir, fileName)
			if err := os.WriteFile(dst, raw, 0o600); err != nil {
				return nil, err
			}
			out.RestoredSessionPath = dst
		}

	default:
		out.ConfigDir = baseDir
	}

	return out, nil
}

// WriteClaudeMCPConfig writes an ephemeral Claude CLI --mcp-config JSON file
// inside configDir. It registers the cluster-internal session-mesh and
// factory-run MCP servers and the loopback T3 Code MCP server, each only when
// its URL is not empty.
// Substrate's atenet-egress replaces existing headers via replace_headers, so
// session-mesh gets the x-mesh-authorization placeholder (never Authorization),
// factory-run gets the Authorization placeholder, and the config holds zero real
// credentials. alwaysLoad shows the tools from the first step: without it Claude
// Code hides them behind its ToolSearch tool.
func WriteClaudeMCPConfig(configDir, meshURL, factoryRunURL, t3MCPURL string) (string, error) {
	if strings.TrimSpace(configDir) == "" {
		return "", errors.New("claude mcp config: empty config dir")
	}
	type server struct {
		Type       string            `json:"type"`
		URL        string            `json:"url"`
		Headers    map[string]string `json:"headers,omitempty"`
		AlwaysLoad bool              `json:"alwaysLoad"`
	}
	servers := make(map[string]server, 3)
	if meshURL = strings.TrimSpace(meshURL); meshURL != "" {
		servers["session-mesh"] = server{
			Type:       "http",
			URL:        meshURL,
			Headers:    map[string]string{"x-mesh-authorization": actorJWTPlaceholder},
			AlwaysLoad: true,
		}
	}
	if factoryRunURL = strings.TrimSpace(factoryRunURL); factoryRunURL != "" {
		servers["factory-run"] = server{
			Type:       "http",
			URL:        factoryRunURL,
			Headers:    map[string]string{"Authorization": factoryRunPlaceholder},
			AlwaysLoad: true,
		}
	}
	if t3MCPURL = strings.TrimSpace(t3MCPURL); t3MCPURL != "" {
		servers["t3-code"] = server{Type: "http", URL: t3MCPURL, AlwaysLoad: true}
	}
	if len(servers) == 0 {
		return "", errors.New("claude mcp config: no MCP server URL")
	}
	payload := struct {
		MCPServers map[string]server `json:"mcpServers"`
	}{MCPServers: servers}
	raw, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return "", fmt.Errorf("marshal claude mcp config: %w", err)
	}
	raw = append(raw, '\n')
	dst := filepath.Join(configDir, "mcp-config.json")
	if err := os.WriteFile(dst, raw, 0o600); err != nil {
		return "", fmt.Errorf("write claude mcp config: %w", err)
	}
	return dst, nil
}

func validateSessionID(sessionID string) error {
	if sessionID == "" {
		return errors.New("empty session_id")
	}
	if strings.ContainsAny(sessionID, `/\`) || strings.Contains(sessionID, "..") || strings.ContainsRune(sessionID, 0) {
		return fmt.Errorf("invalid session_id %q", sessionID)
	}
	return nil
}

func copyOptionalFile(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	return os.WriteFile(dst, data, 0o600)
}

func gunzipBounded(gz []byte, maxBytes int64) ([]byte, error) {
	gr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		return nil, err
	}
	defer gr.Close()
	data, err := io.ReadAll(io.LimitReader(gr, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("decompressed session exceeds %d bytes", maxBytes)
	}
	return data, nil
}

// FindNativeSessionFile locates the native CLI .jsonl session file inside
// configDir while strictly excluding SQLite and credential files.
func FindNativeSessionFile(configDir, cli, workspaceDir, sessionID string) (string, error) {
	if configDir == "" {
		return "", os.ErrNotExist
	}
	var searchRoot string
	switch strings.ToLower(strings.TrimSpace(cli)) {
	case "claude":
		searchRoot = filepath.Join(configDir, "projects", ClaudeWorkspaceSlug(workspaceDir))
		if _, err := os.Stat(searchRoot); errors.Is(err, os.ErrNotExist) {
			searchRoot = filepath.Join(configDir, "projects")
		}
	case "codex":
		searchRoot = filepath.Join(configDir, "sessions")
	default:
		return "", os.ErrNotExist
	}

	type candidate struct {
		path    string
		modTime time.Time
		matches bool
	}
	var candidates []candidate
	err := filepath.WalkDir(searchRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if errors.Is(walkErr, os.ErrNotExist) {
				return nil
			}
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		if IsForbiddenSessionFile(path) {
			return nil
		}
		if !strings.HasSuffix(strings.ToLower(d.Name()), ".jsonl") {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		matches := sessionID != "" && strings.Contains(d.Name(), sessionID)
		candidates = append(candidates, candidate{
			path:    path,
			modTime: info.ModTime(),
			matches: matches,
		})
		return nil
	})
	if err != nil {
		return "", err
	}
	if len(candidates) == 0 {
		return "", os.ErrNotExist
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].matches != candidates[j].matches {
			return candidates[i].matches
		}
		if !candidates[i].modTime.Equal(candidates[j].modTime) {
			return candidates[i].modTime.After(candidates[j].modTime)
		}
		return candidates[i].path < candidates[j].path
	})
	return candidates[0].path, nil
}
