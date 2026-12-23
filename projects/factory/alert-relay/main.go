package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"maps"
	"math/bits"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path"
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
	if a.Status == unknown {
		const suffix = " · state unknown: no answer from Prometheus"
		return embed{Title: clip("⚪ "+summary, 256-len([]rune(suffix))) + suffix, Color: 0x95a5a6}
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
	clock                    func() time.Time
	mu                       sync.Mutex
	inFlight                 map[deliveryKey]*delivery
	delivered                map[deliveryKey]time.Time
	outage                   outage
	success, failed, skipped atomic.Uint64
	client                   *http.Client
	prometheus, webhookFile  string
	outageFile               string
}

// newRelay continues the outage of the earlier process of this pod.
func newRelay(prometheus, webhookFile, outageFile string) *relay {
	o, err := loadOutage(outageFile)
	if err != nil {
		log.Print("Prometheus outage of the earlier process: ", err)
	}
	return &relay{
		client: &http.Client{Timeout: 15 * time.Second}, prometheus: prometheus,
		webhookFile: webhookFile, outageFile: outageFile, outage: o,
	}
}

func (r *relay) deliver(ctx context.Context, a alert) error {
	var png []byte
	if a.Status != "resolved" && a.Status != unknown && a.Annotations["graph"] != "" {
		var err error
		png, err = r.graph(ctx, a, time.Now())
		if err != nil {
			log.Printf("%s: graph unavailable: %v", a.Labels["alertname"], err)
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
			// A url.Error prints the webhook URL. Its last part is a secret, and
			// the cause can repeat it, such as for a broken redirect.
			var failure *url.Error
			if errors.As(err, &failure) {
				err = failure.Err
			}
			return errors.New("Discord request failed: " + strings.ReplaceAll(err.Error(), path.Base(req.URL.Path), "…"))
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
	start, observed     time.Time
}

const (
	scrapeFingerprint = "prometheus/AlertmanagerScrapeDown"
	// unknown replaces resolved when an alert ended because Prometheus stopped
	// sending it.
	unknown = "unknown"
	// alertValidity is how long Alertmanager keeps an alert that Prometheus
	// stops sending: four times the resend delay of one minute. An alert whose
	// rules run less often than that delay is kept longer.
	alertValidity = 4 * time.Minute
	// An outage opens when outageOpens of the latest outageWindow polls failed.
	// It closes when at most outageCloses of them did. A reboot is too short to
	// open it, and the space between the limits keeps most crash loops in one outage.
	outageWindow = 20
	outageOpens  = 10
	outageCloses = 5
	pollInterval = time.Minute
	reminder     = 12 * time.Hour
	// remembered is how long a posted alert in the same state is no news.
	// Alertmanager sends a whole group again when one alert of it changes. Its
	// own reminder, after a repeat_interval of 12 hours, must still post.
	remembered = reminder - 30*time.Minute
)

// outage is the latest period in which the relay got no answer from Prometheus.
type outage struct {
	First, Last time.Time // failed polls
	// Older says that the relay started in the outage, so First is too late.
	Older bool
	// Polled is the time of the latest poll.
	Polled time.Time
	// Recent has one bit for each of the latest polls: 1 for a failed one.
	Recent uint32
	// Open says that the end of the outage is still to be posted.
	Open   bool
	Posted time.Time // latest notice
}

func loadOutage(file string) (outage, error) {
	raw, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return outage{}, nil
	}
	var o outage
	if err == nil {
		err = json.Unmarshal(raw, &o)
	}
	if err != nil {
		return outage{}, err
	}
	return o, nil
}

func (o outage) save(file string) error {
	raw, err := json.Marshal(o)
	if err != nil {
		return err
	}
	if err := os.WriteFile(file+".new", raw, 0o600); err != nil {
		return err
	}
	return os.Rename(file+".new", file)
}

// record adds the result of one poll.
func (o *outage) record(at time.Time, answered bool) {
	o.Recent = o.Recent << 1 & (1<<outageWindow - 1)
	if !answered {
		if !o.Open && at.Sub(o.Last) > alertValidity {
			o.First, o.Older = at, o.Polled.IsZero()
		}
		o.Last = at
		o.Recent |= 1
		o.Open = o.Open || bits.OnesCount32(o.Recent) >= outageOpens
	}
	o.Polled = at
}

func (r *relay) now() time.Time {
	if r.clock != nil {
		return r.clock()
	}
	return time.Now()
}

// A poll observes a single continuous incident from pending start through
// observation. Its webhook firing timestamp lies inside that interval, even
// if Prometheus missed an evaluation during the pending period.
func (k deliveryKey) matches(other deliveryKey) bool {
	if k.fingerprint != scrapeFingerprint || other.fingerprint != scrapeFingerprint {
		return k == other
	}
	if k.status != other.status {
		return false
	}
	if k.observed.IsZero() == other.observed.IsZero() {
		return k.start.Equal(other.start)
	}
	if k.observed.IsZero() {
		k, other = other, k
	}
	return !other.start.Before(k.start) && !other.start.After(k.observed)
}

type delivery struct {
	done chan struct{}
	err  error
}

func (r *relay) deliverOnce(ctx context.Context, a alert) error {
	key := deliveryKey{fingerprint: a.Fingerprint, status: a.Status, start: a.StartsAt.UTC()}
	if a.Labels["alertname"] == "AlertmanagerScrapeDown" {
		key.fingerprint = scrapeFingerprint
	}
	// The key keeps the status of the webhook, so a repeat of it is no second post.
	if a.Status == "resolved" && r.lostPrometheus(a.StartsAt, a.EndsAt) {
		a.Status = unknown
	}
	return r.deliverWithKey(ctx, a, key)
}

func (r *relay) deliverWithKey(ctx context.Context, a alert, key deliveryKey) error {
	var pending *delivery
	if key.fingerprint != "" {
		r.mu.Lock()
		now := r.now()
		for k, sentAt := range r.delivered {
			if now.Sub(sentAt) >= remembered {
				delete(r.delivered, k)
			} else if key.matches(k) {
				r.mu.Unlock()
				r.skipped.Add(1)
				return nil
			}
		}
		for k, existing := range r.inFlight {
			if !key.matches(k) {
				continue
			}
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
			// Only the last state counts: an alert that fires again after its end
			// was posted is news, also with the same start. A poll and a webhook
			// give AlertmanagerScrapeDown different starts.
			maps.DeleteFunc(r.delivered, func(k deliveryKey, _ time.Time) bool {
				return k.fingerprint == key.fingerprint && (k.start.Equal(key.start) || k.fingerprint == scrapeFingerprint)
			})
			r.delivered[key] = r.now()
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
		if err := r.deliverOnce(req.Context(), a); err != nil {
			log.Printf("%s (%s): %v", a.Labels["alertname"], a.Status, err)
			failed = true
		}
	}
	if failed {
		http.Error(w, "delivery failed", 502)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// lostPrometheus reports whether an alert can have ended because Prometheus was
// gone. One failed poll is not enough: Alertmanager ends an alert at the earliest
// 2.5 minutes after Prometheus stops, which is two polls. The first poll of a new
// pod is enough, because its outage can be older. Two failed polls are one outage
// if they are at most alertValidity apart. An alert that started after the outage
// has a true end.
func (r *relay) lostPrometheus(start, end time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	o := r.outage
	inside := o.Older || o.Last.After(o.First) && end.After(o.First)
	return inside && start.Before(o.Last) && end.Before(o.Last.Add(alertValidity))
}

type activeAlert struct {
	State               string
	ActiveAt            time.Time
	Labels, Annotations map[string]string
}

// activeAlerts reads rule state from Prometheus. It also returns the Date header
// of the answer.
func (r *relay) activeAlerts(ctx context.Context) ([]activeAlert, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(r.prometheus, "/")+"/api/v1/alerts", nil)
	if err != nil {
		return nil, "", err
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("Prometheus alerts returned %s", resp.Status)
	}
	var result struct {
		Status string
		Data   struct{ Alerts []activeAlert }
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, "", err
	}
	if result.Status != "success" {
		return nil, "", errors.New("Prometheus alerts query failed")
	}
	return result.Data.Alerts, resp.Header.Get("Date"), nil
}

// poll reads rule state directly so notification survives loss of Alertmanager.
// It also reports the loss of Prometheus, which no rule can.
func (r *relay) poll(ctx context.Context) error {
	alerts, date, err := r.activeAlerts(ctx)
	if err != nil {
		return errors.Join(err, r.reportOutage(ctx, false))
	}
	return errors.Join(r.reportOutage(ctx, true), r.reportScrapeDown(ctx, alerts, date))
}

// reportOutage records one poll and posts the start, a reminder or the end of an
// outage. A post that fails is due again at the next poll.
func (r *relay) reportOutage(ctx context.Context, answered bool) error {
	now := r.now()
	o := r.outage // only the poll loop writes it
	// The relay was off in a minute without a poll, and Prometheus possibly was too.
	for !o.Polled.IsZero() && now.Sub(o.Polled) >= 2*pollInterval {
		o.record(o.Polled.Add(pollInterval), false)
	}
	o.record(now, answered)
	r.setOutage(o)

	notice := alert{
		Status:   "firing",
		StartsAt: o.First,
		Labels:   map[string]string{"alertname": "PrometheusUnreachable", "severity": "critical"},
		Annotations: map[string]string{
			"summary":     "No answer from Prometheus",
			"action":      "Check the Prometheus pod and its node.",
			"description": "No alert fires while Prometheus is down. An alert that ends now is posted as state unknown.",
		},
	}
	posted := o
	switch {
	case o.Open && !answered && now.Sub(o.Posted) >= reminder:
		posted.Posted = now
	case o.Open && answered && bits.OnesCount32(o.Recent) <= outageCloses:
		notice.Status, notice.EndsAt = "resolved", o.Last
		posted.Open, posted.Posted = false, time.Time{}
	}
	var err error
	if posted != o {
		if err = r.deliverWithKey(ctx, notice, deliveryKey{}); err == nil {
			o = posted
			r.setOutage(o)
		}
	}
	return errors.Join(err, o.save(r.outageFile))
}

func (r *relay) setOutage(o outage) {
	r.mu.Lock()
	r.outage = o
	r.mu.Unlock()
}

func (r *relay) reportScrapeDown(ctx context.Context, alerts []activeAlert, responseDate string) error {
	for _, rule := range alerts {
		if rule.Labels["alertname"] == "AlertmanagerScrapeDown" && rule.State == "firing" {
			// The direct Prometheus response dates the observation in the same
			// clock domain as activeAt and the webhook firing timestamp.
			date, err := http.ParseTime(responseDate)
			if err != nil {
				return fmt.Errorf("invalid Prometheus response date: %w", err)
			}
			// HTTP dates have whole-second precision. Include the entire second.
			key := deliveryKey{
				fingerprint: scrapeFingerprint, status: rule.State,
				start: rule.ActiveAt.UTC(), observed: date.Add(time.Second - time.Nanosecond),
			}
			return r.deliverWithKey(ctx, alert{
				Status:   rule.State,
				StartsAt: rule.ActiveAt, Labels: rule.Labels, Annotations: rule.Annotations,
			}, key)
		}
	}
	return nil
}

func main() {
	addr := flag.String("listen", ":8080", "listen address")
	prom := flag.String("prometheus-url", "http://prometheus:9090", "Prometheus base URL")
	file := flag.String("discord-webhook-file", "/etc/alertmanager/discord/webhook-url", "Discord webhook URL file")
	outageFile := flag.String("outage-file", "/var/lib/alert-relay/outage.json", "file that keeps a Prometheus outage over a restart")
	flag.Parse()
	r := newRelay(*prom, *file, *outageFile)
	poll := func() {
		if err := r.poll(context.Background()); err != nil {
			log.Print("Prometheus poll: ", err)
		}
	}
	// The first webhook can be the end of an alert in an outage.
	poll()
	go func() {
		for range time.Tick(pollInterval) {
			poll()
		}
	}()
	server := http.Server{Addr: *addr, Handler: r, ReadHeaderTimeout: 5 * time.Second}
	log.Fatal(server.ListenAndServe())
}
