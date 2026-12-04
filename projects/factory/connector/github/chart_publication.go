package github

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

// ChartPublication is the chart version that main declares at a commit and
// the source commit CI built it from (bazel/helm/publication-receipt.sh).
type ChartPublication struct {
	Version string
	// Source is the commit whose main CI run published Version.
	Source string
	// Commit is the write-back commit that carries the receipt.
	Commit string
}

var (
	chartSourceTrailer = regexp.MustCompile(`(?m)^Chart-Source-Commit: ([0-9a-f]{40})$`)
	chartVersion       = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)
)

// chartPublicationScan bounds the commits one lookup reads. A PR may edit
// Chart.yaml (a dependency) without a receipt, so the newest commit that
// touches it is not always the write-back.
const chartPublicationScan = 20

// ChartPublication reads the newest chart-version-bot write-back of chartDir
// at or before ref, from its Chart-Source-Commit and Chart-Published
// trailers (HOME-1522). It returns nil when the newest commits that touch
// chartDir/Chart.yaml carry no receipt for it.
func (c *Client) ChartPublication(ctx context.Context, repo, ref, chartDir string) (*ChartPublication, error) {
	var commits []struct {
		SHA    string `json:"sha"`
		Commit struct {
			Message string `json:"message"`
		} `json:"commit"`
	}
	q := url.Values{"sha": {ref}, "path": {chartDir + "/Chart.yaml"}, "per_page": {"20"}}
	if err := c.do(ctx, repo, http.MethodGet, repoPath(repo)+"/commits?"+q.Encode(), nil, &commits); err != nil {
		return nil, err
	}
	for i, commit := range commits {
		if i == chartPublicationScan {
			break
		}
		if p := parseChartReceipt(commit.Commit.Message, chartDir); p != nil {
			p.Commit = commit.SHA
			return p, nil
		}
	}
	return nil, nil
}

// parseChartReceipt reads one chart's receipt from a write-back message.
func parseChartReceipt(message, chartDir string) *ChartPublication {
	source := chartSourceTrailer.FindStringSubmatch(message)
	if source == nil || !strings.Contains(message, "\nChart-Publication-Complete: true") {
		return nil
	}
	for _, line := range strings.Split(message, "\n") {
		rest, ok := strings.CutPrefix(line, "Chart-Published: ")
		if !ok {
			continue
		}
		dir, version, ok := strings.Cut(strings.TrimSpace(rest), " ")
		if ok && dir == chartDir && chartVersion.MatchString(version) {
			return &ChartPublication{Version: version, Source: source[1]}
		}
	}
	return nil
}
