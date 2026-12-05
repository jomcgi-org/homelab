package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf16"
)

type alert struct {
	Fingerprint         string
	Status              string
	Labels, Annotations map[string]string
	StartsAt, EndsAt    time.Time
}

type embed struct {
	Title       string            `json:"title"`
	URL         string            `json:"url,omitempty"`
	Description string            `json:"description,omitempty"`
	Color       int               `json:"color"`
	Image       map[string]string `json:"image,omitempty"`
}

// clip fits text into a Discord field without splitting a surrogate pair.
func clip(text string, budget int) string {
	for i, r := range text {
		budget -= utf16.RuneLen(r)
		if budget < 0 {
			return text[:i]
		}
	}
	return text
}

// exploreURL uses the datasource UID provisioned in home-cluster/platform/grafana.
func exploreURL(expr string) string {
	if expr == "" {
		return ""
	}
	pane := map[string]any{
		"datasource": "prometheus",
		"queries": []map[string]any{{
			"refId":      "A",
			"datasource": map[string]string{"type": "prometheus", "uid": "prometheus"},
			"expr":       expr,
			"range":      true,
		}},
		"range": map[string]string{"from": "now-6h", "to": "now"},
	}
	panes, err := json.Marshal(map[string]any{"ale": pane})
	if err != nil {
		return ""
	}
	link := "https://factory-grafana.jomcgi.dev/explore?" + url.Values{
		"orgId": {"1"}, "schemaVersion": {"1"}, "panes": {string(panes)},
	}.Encode()
	if len(link) > 2048 {
		return ""
	}
	return link
}

func message(a alert, graph bool) embed {
	summary := a.Annotations["summary"]
	if summary == "" {
		summary = a.Labels["alertname"]
	}
	if a.Status == "resolved" {
		suffix := fmt.Sprintf(" · resolved after %s", a.EndsAt.Sub(a.StartsAt).Round(time.Second))
		return embed{Title: clip("🟢 "+summary, 256-len([]rune(suffix))) + suffix, Color: 0x57f287}
	}
	e := embed{Title: "🟠 " + summary, URL: exploreURL(a.Annotations["graph"]), Color: 0xf39c12}
	if a.Labels["severity"] == "critical" {
		e.Title = "🔴 " + summary
		e.Color = 0xe74c3c
	}
	e.Title = clip(e.Title, 256)
	started := fmt.Sprintf("Started <t:%d:R>", a.StartsAt.Unix())
	budget := 4096 - len(started) - 1
	var lines []string
	link := a.Annotations["runbook"]
	if strings.HasPrefix(link, "https://factory-runbooks.jomcgi.dev/") {
		params := url.Values{}
		for key, value := range a.Labels {
			params.Set(key, value)
		}
		link += "?" + params.Encode()
	}
	runbook := "[Runbook](" + link + ")"
	linkLen := len(utf16.Encode([]rune(runbook)))
	includeLink := a.Annotations["runbook"] != "" && linkLen < budget
	if includeLink {
		budget -= linkLen + 1
	}
	if v := a.Annotations["action"]; v != "" {
		action := clip(v, budget)
		lines = append(lines, action)
		budget -= len(utf16.Encode([]rune(action))) + 1
	}
	if detail := a.Annotations["description"]; detail != "" && budget > 0 {
		lines = append(lines, clip(detail, budget))
	}
	if includeLink {
		lines = append(lines, runbook)
	}
	lines = append(lines, started)
	e.Description = strings.Join(lines, "\n")
	if graph {
		e.Image = map[string]string{"url": "attachment://graph.png"}
	}
	return e
}

type relay struct {
	mu                       sync.Mutex
	inFlight                 map[deliveryKey]*delivery
	delivered                map[deliveryKey]time.Time
	success, failed, skipped atomic.Uint64
	client                   *http.Client
	prometheus, webhookFile  string
}

func (r *relay) deliver(ctx context.Context, a alert) error {
	var png []byte
	if a.Status != "resolved" && a.Annotations["graph"] != "" {
		var err error
		png, err = r.graph(ctx, a, time.Now())
		if err != nil {
			log.Print("graph unavailable: ", err)
			png = nil
		}
	}
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	payload, err := json.Marshal(map[string]any{"embeds": []embed{message(a, len(png) > 0)}})
	if err != nil {
		return err
	}
	if err = w.WriteField("payload_json", string(payload)); err != nil {
		return err
	}
	if len(png) > 0 {
		part, err := w.CreateFormFile("files[0]", "graph.png")
		if err != nil {
			return err
		}
		if _, err = part.Write(png); err != nil {
			return err
		}
	}
	if err = w.Close(); err != nil {
		return err
	}
	webhook, err := os.ReadFile(r.webhookFile)
	if err != nil {
		return errors.New("cannot read Discord webhook file")
	}
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, "POST", strings.TrimSpace(string(webhook)), bytes.NewReader(body.Bytes()))
		if err != nil {
			return errors.New("invalid Discord URL")
		}
		req.Header.Set("Content-Type", w.FormDataContentType())
		resp, err := r.client.Do(req)
		if err != nil {
			return errors.New("Discord request failed")
		}
		resp.Body.Close()
		if resp.StatusCode == http.StatusTooManyRequests && attempt < 3 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(retryDelay(resp.Header.Get("Retry-After"))):
				continue
			}
		}
		if resp.StatusCode/100 != 2 {
			return fmt.Errorf("Discord returned %d", resp.StatusCode)
		}
		return nil
	}
}

func retryDelay(header string) time.Duration {
	if seconds, err := strconv.ParseFloat(header, 64); err == nil && seconds >= 0 {
		return time.Duration(min(seconds, 10) * float64(time.Second))
	}
	if until, err := http.ParseTime(header); err == nil {
		return min(max(time.Until(until), 0), 10*time.Second)
	}
	return time.Second
}

type deliveryKey struct {
	fingerprint, status string
	start               time.Time
}

type delivery struct {
	done chan struct{}
	err  error
}

func (r *relay) deliverOnce(ctx context.Context, a alert) error {
	key := deliveryKey{a.Fingerprint, a.Status, a.StartsAt.UTC()}
	return r.deliverWithKey(ctx, a, key)
}

func (r *relay) deliverWithKey(ctx context.Context, a alert, key deliveryKey) error {
	var pending *delivery
	if key.fingerprint != "" {
		r.mu.Lock()
		now := time.Now()
		for k, sentAt := range r.delivered {
			if now.Sub(sentAt) >= 15*time.Minute {
				delete(r.delivered, k)
			}
		}
		if _, ok := r.delivered[key]; ok {
			r.mu.Unlock()
			r.skipped.Add(1)
			return nil
		}
		if existing := r.inFlight[key]; existing != nil {
			r.mu.Unlock()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-existing.done:
				if existing.err == nil {
					r.skipped.Add(1)
				}
				return existing.err
			}
		}
		if r.inFlight == nil {
			r.inFlight = make(map[deliveryKey]*delivery)
		}
		pending = &delivery{done: make(chan struct{})}
		r.inFlight[key] = pending
		r.mu.Unlock()
	}

	err := r.deliver(ctx, a)
	if pending != nil {
		r.mu.Lock()
		if err == nil {
			if r.delivered == nil {
				r.delivered = make(map[deliveryKey]time.Time)
			}
			r.delivered[key] = time.Now()
		}
		pending.err = err
		delete(r.inFlight, key)
		close(pending.done)
		r.mu.Unlock()
	}
	if err != nil {
		r.failed.Add(1)
	} else {
		r.success.Add(1)
	}
	return err
}

func (r *relay) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.URL.Path == "/metrics" && req.Method == "GET" {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		fmt.Fprintln(w, "# TYPE alert_relay_deliveries_total counter")
		for outcome, count := range map[string]uint64{"delivered": r.success.Load(), "failed": r.failed.Load(), "skipped": r.skipped.Load()} {
			fmt.Fprintf(w, "alert_relay_deliveries_total{outcome=%q} %d\n", outcome, count)
		}
		return
	}
	if req.Method != "POST" {
		w.Header().Set("Allow", "POST")
		http.Error(w, "POST required", 405)
		return
	}
	var batch struct {
		Version string
		Alerts  []alert
	}
	err := json.NewDecoder(http.MaxBytesReader(w, req.Body, 8<<20)).Decode(&batch)
	if err != nil || batch.Version != "4" {
		http.Error(w, "expected Alertmanager v4 webhook", 400)
		return
	}
	failed := false
	for _, a := range batch.Alerts {
		if a.Labels["alertname"] == "AlertmanagerScrapeDown" && a.Status == "firing" {
			// A recovered or newer outage cannot identify this webhook. Keep
			// its payload and retry identity when the current rule cannot match.
			current, lookupErr := r.firingScrapeDown(req.Context())
			if lookupErr == nil && current != nil && !a.StartsAt.Before(current.StartsAt) {
				err = r.deliverWithKey(req.Context(), a, deliveryKey{current.Fingerprint, a.Status, current.StartsAt.UTC()})
			} else {
				err = r.deliverOnce(req.Context(), a)
			}
		} else {
			err = r.deliverOnce(req.Context(), a)
		}
		if err != nil {
			log.Print(err)
			failed = true
		}
	}
	if failed {
		http.Error(w, "delivery failed", 502)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// pollScrapeDown reads rule state directly so notification survives loss of Alertmanager.
func (r *relay) pollScrapeDown(ctx context.Context) error {
	a, err := r.firingScrapeDown(ctx)
	if err != nil || a == nil {
		return err
	}
	return r.deliverOnce(ctx, *a)
}

func (r *relay) firingScrapeDown(ctx context.Context) (*alert, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(r.prometheus, "/")+"/api/v1/alerts", nil)
	if err != nil {
		return nil, err
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Prometheus alerts returned %s", resp.Status)
	}
	var result struct {
		Status string
		Data   struct {
			Alerts []struct {
				State               string
				ActiveAt            time.Time
				Labels, Annotations map[string]string
			}
		}
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, err
	}
	if result.Status != "success" {
		return nil, errors.New("Prometheus alerts query failed")
	}
	for _, rule := range result.Data.Alerts {
		if rule.Labels["alertname"] == "AlertmanagerScrapeDown" && rule.State == "firing" {
			return &alert{
				Fingerprint: "prometheus/AlertmanagerScrapeDown",
				Status:      rule.State,
				StartsAt:    rule.ActiveAt, Labels: rule.Labels, Annotations: rule.Annotations,
			}, nil
		}
	}
	return nil, nil
}

func main() {
	addr := flag.String("listen", ":8080", "listen address")
	prom := flag.String("prometheus-url", "http://prometheus:9090", "Prometheus base URL")
	file := flag.String("discord-webhook-file", "/etc/alertmanager/discord/webhook-url", "Discord webhook URL file")
	flag.Parse()
	r := relay{client: &http.Client{Timeout: 15 * time.Second}, prometheus: *prom, webhookFile: *file}
	go func() {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			if err := r.pollScrapeDown(context.Background()); err != nil {
				log.Print("AlertmanagerScrapeDown poll: ", err)
			}
			<-ticker.C
		}
	}()
	server := http.Server{Addr: *addr, Handler: &r, ReadHeaderTimeout: 5 * time.Second}
	log.Fatal(server.ListenAndServe())
}
