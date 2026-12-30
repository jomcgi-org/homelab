package discord

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"
)

const (
	repoAPI   = "https://api.github.com/repos/jomcgi-org/homelab"
	repoLimit = 32 << 10
)

func repoPath(path string) bool {
	return path == "" || fs.ValidPath(path) && !strings.Contains(path, "..") && !strings.ContainsAny(path, "\\?#")
}

func githubJSON(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, "GET", repoAPI+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	raw, err := readBounded(req, 8<<20)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

// GitHub code search needs authentication. Search the public main tree by
// path instead, with a literal text search when scoped to a file.
func searchMain(ctx context.Context, query, path string) ([]string, error) {
	if !repoPath(path) || strings.TrimSpace(query) == "" {
		return nil, errors.New("invalid search")
	}
	var tree struct{ Tree []struct{ Path, Type string } }
	if err := githubJSON(ctx, "/git/trees/main?recursive=1", &tree); err != nil {
		return nil, err
	}
	matches := []string{}
	for _, entry := range tree.Tree {
		if entry.Path == path && entry.Type == "blob" {
			text, err := repoReadFull(ctx, path)
			if err != nil {
				return nil, err
			}
			for _, line := range strings.Split(text, "\n") {
				if strings.Contains(strings.ToLower(line), strings.ToLower(query)) {
					matches = append(matches, clipRunes(line, 300))
					if len(matches) == 30 {
						break
					}
				}
			}
			break
		}
		if (path == "" || strings.HasPrefix(entry.Path, path+"/")) && strings.Contains(strings.ToLower(entry.Path), strings.ToLower(query)) {
			matches = append(matches, entry.Path)
			if len(matches) == 30 {
				break
			}
		}
	}
	return matches, nil
}

func repoReadFull(ctx context.Context, path string) (string, error) {
	if !repoPath(path) {
		return "", errors.New("invalid path or range")
	}
	var raw json.RawMessage
	u := url.URL{Path: "/contents/" + path}
	if err := githubJSON(ctx, u.EscapedPath()+"?ref=main", &raw); err != nil {
		return "", err
	}
	if raw[0] == '[' {
		var entries []struct{ Path, Type string }
		if err := json.Unmarshal(raw, &entries); err != nil {
			return "", err
		}
		var lines []string
		for _, e := range entries {
			lines = append(lines, e.Type+" "+e.Path)
		}
		return strings.Join(lines, "\n"), nil
	}
	var file struct{ Encoding, Content string }
	if json.Unmarshal(raw, &file) != nil || file.Encoding != "base64" {
		return "", errors.New("unsupported file")
	}
	b, err := base64.StdEncoding.DecodeString(file.Content)
	if err != nil || !utf8.Valid(b) || strings.ContainsRune(string(b), 0) {
		return "", errors.New("not a text file")
	}
	return string(b), nil
}

func repoRead(ctx context.Context, path string, start, end int) (string, error) {
	if !repoPath(path) || start < 0 || end < 0 || end > 0 && start > end {
		return "", errors.New("invalid path or range")
	}
	text, err := repoReadFull(ctx, path)
	if err != nil {
		return "", err
	}
	lines := strings.Split(text, "\n")
	if end == 0 || end > len(lines) {
		end = len(lines)
	}
	text = strings.Join(lines[min(max(start-1, 0), end):end], "\n")
	if len(text) > repoLimit {
		text = strings.ToValidUTF8(text[:repoLimit], "")
	}
	return text, nil
}
