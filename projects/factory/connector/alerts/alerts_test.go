package alerts

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/internal/pgtest"
	"github.com/jomcgi/homelab/projects/factory/connector/itsaplan"
)

func TestMain(m *testing.M) { os.Exit(pgtest.Main(m)) }

type fakeSource struct {
	firing  []Alert
	history map[string]time.Duration
}

func (f *fakeSource) Firing(context.Context) ([]Alert, error) { return f.firing, nil }
func (f *fakeSource) FiringTime(context.Context, time.Duration) (map[string]time.Duration, error) {
	return f.history, nil
}

type fakeTracker struct {
	issues   map[int64]*itsaplan.Issue
	comments map[int64][]string
	creates  int
	updates  int
	next     int64
	labels   []string
}

func newTracker() *fakeTracker {
	return &fakeTracker{issues: map[int64]*itsaplan.Issue{}, comments: map[int64][]string{}, next: 100, labels: []string{"Factory", "Alerts"}}
}

func (f *fakeTracker) GetProject(context.Context, string) (*itsaplan.Project, error) {
	p := &itsaplan.Project{}
	p.Project.ID = 1
	p.Project.Key = "HOME"
	p.Columns = []itsaplan.Column{{ID: 1, Name: "Backlog"}, {ID: 2, Name: "Todo"}}
	for i, name := range f.labels {
		p.Labels = append(p.Labels, itsaplan.ProjectLabel{ID: int64(36 + i), Name: name})
	}
	return p, nil
}

func (f *fakeTracker) SearchIssues(_ context.Context, _, marker string) ([]itsaplan.Issue, error) {
	var out []itsaplan.Issue
	for _, is := range f.issues {
		if strings.Contains(is.Description, marker) {
			out = append(out, itsaplan.Issue{ID: is.ID})
		}
	}
	return out, nil
}

func (f *fakeTracker) GetIssue(_ context.Context, id int64) (*itsaplan.Issue, error) {
	is, ok := f.issues[id]
	if !ok {
		return nil, itsaplan.ErrNotFound
	}
	c := *is
	return &c, nil
}

func (f *fakeTracker) CreateIssue(_ context.Context, _ string, in itsaplan.NewIssue) (*itsaplan.Issue, error) {
	f.creates++
	f.next++
	if in.AssigneeUserID != "" || in.DelegateUserID != "" {
		panic("alert issues have no assignee and no delegate")
	}
	is := &itsaplan.Issue{ID: f.next, ProjectID: 1, Identifier: "HOME-" + string(rune('0'+f.next%10)), Title: in.Title, Description: in.Description, ColumnID: in.ColumnID}
	f.issues[is.ID] = is
	c := *is
	return &c, nil
}

func (f *fakeTracker) AddIssueLabels(_ context.Context, _ string, id int64, labelIDs ...int64) error {
	f.updates++
	f.issues[id].LabelIDs = append(f.issues[id].LabelIDs, labelIDs...)
	return nil
}

func (f *fakeTracker) Comment(_ context.Context, id int64, body string) error {
	f.comments[id] = append(f.comments[id], body)
	return nil
}

func (f *fakeTracker) HasComment(_ context.Context, id int64, body string, _ func(int) error) (bool, error) {
	for _, c := range f.comments[id] {
		if c == body {
			return true, nil
		}
	}
	return false, nil
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func setup(t *testing.T) (*Syncer, *fakeSource, *fakeTracker, *clock, *sql.DB) {
	t.Helper()
	db, err := sql.Open("postgres", pgtest.NewDB(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	src := &fakeSource{history: map[string]time.Duration{}}
	plan := newTracker()
	c := &clock{t: time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)}
	s := &Syncer{
		DB: db, Plan: plan, Source: src, Now: c.now,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Config: Config{
			Project: "HOME", Label: "Alerts", MinFiring: 24 * time.Hour, Window: 7 * 24 * time.Hour,
			ResolveAfter: time.Hour, MaxWrites: 5, GrafanaURL: "https://grafana.example",
			NoticeGap: 24 * time.Hour,
		},
	}
	return s, src, plan, c, db
}

var disk = Alert{
	Labels: map[string]string{"alertname": "NodeDiskFilling", "node": "worker-a", "severity": "warning"},
	Annotations: map[string]string{
		"summary": "worker-a disk fills within 24 h", "action": "Free space on worker-a.",
		"graph": `node_filesystem_avail_bytes{node="worker-a"}`, "threshold": "0",
		"runbook": "https://factory-runbooks.jomcgi.dev/NodeDiskFilling",
	},
}

func runPass(t *testing.T, s *Syncer) {
	t.Helper()
	if err := s.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestPassLogsASummary(t *testing.T) {
	s, src, _, _, _ := setup(t)
	var buf strings.Builder
	s.Log = slog.New(slog.NewTextHandler(&buf, nil))
	src.firing = []Alert{disk}
	src.history[Key(disk.Labels)] = 30 * time.Hour
	runPass(t, s)
	for _, want := range []string{`msg="alert tickets pass"`, "firing=1", "qualifying=1", "writes=2", "errors=0", "longest=NodeDiskFilling", "longest_hours=30"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("log lacks %s:\n%s", want, buf.String())
		}
	}
}

func TestShortAlertFilesNothing(t *testing.T) {
	s, src, plan, c, _ := setup(t)
	a := disk
	a.ActiveAt = c.t.Add(-2 * time.Hour)
	src.firing = []Alert{a}
	src.history[Key(a.Labels)] = 23 * time.Hour
	runPass(t, s)
	if plan.creates != 0 {
		t.Fatalf("filed %d issues for an alert under 24 h", plan.creates)
	}
}

func TestLongAlertFilesOneLabelledTodoIssue(t *testing.T) {
	s, src, plan, c, db := setup(t)
	a := disk
	a.ActiveAt = c.t.Add(-90 * time.Minute) // restarted, but 77 h in total
	src.firing = []Alert{a}
	src.history[Key(a.Labels)] = 77 * time.Hour
	runPass(t, s)
	if plan.creates != 1 {
		t.Fatalf("creates = %d, want 1", plan.creates)
	}
	var is *itsaplan.Issue
	for _, v := range plan.issues {
		is = v
	}
	if is.ColumnID != 2 {
		t.Errorf("column = %d, want Todo", is.ColumnID)
	}
	if len(is.LabelIDs) != 1 || is.LabelIDs[0] != 37 {
		t.Errorf("labels = %v, want the Alerts label", is.LabelIDs)
	}
	if utf := []rune(is.Title); len(utf) > 70 {
		t.Errorf("title over 70 characters: %q", is.Title)
	}
	fp := Fingerprint(Key(a.Labels))
	for _, want := range []string{
		"worker-a disk fills within 24 h", "about 77 hours in total in the last 168 hours", "Free space on worker-a.",
		"`node_filesystem_avail_bytes{node=\"worker-a\"}`", "https://factory-runbooks.jomcgi.dev/NodeDiskFilling",
		"https://grafana.example/explore?", "`node=worker-a`", "<!-- " + Marker(fp) + " -->",
	} {
		if !strings.Contains(is.Description, want) {
			t.Errorf("description lacks %q:\n%s", want, is.Description)
		}
	}
	if strings.Contains(is.Description, "```") {
		t.Error("description has a fenced block")
	}
	var key string
	if err := db.QueryRow(`SELECT issue_key FROM alert_ticket WHERE fingerprint=$1`, fp).Scan(&key); err != nil || key != is.Identifier {
		t.Fatalf("stored key %q (%v), want %q", key, err, is.Identifier)
	}

	// Still firing: no second issue and no comment.
	c.t = c.t.Add(10 * time.Minute)
	runPass(t, s)
	if plan.creates != 1 || len(plan.comments[is.ID]) != 0 {
		t.Fatalf("creates = %d, comments = %v", plan.creates, plan.comments[is.ID])
	}
}

func TestContinuousFiringCountsActiveTime(t *testing.T) {
	s, src, plan, c, _ := setup(t)
	a := disk
	a.ActiveAt = c.t.Add(-25 * time.Hour)
	src.firing = []Alert{a}
	runPass(t, s)
	if plan.creates != 1 {
		t.Fatalf("creates = %d, want 1 for 25 h of continuous firing", plan.creates)
	}
}

func TestResolveAndRefireComment(t *testing.T) {
	s, src, plan, c, db := setup(t)
	a := disk
	src.firing = []Alert{a}
	src.history[Key(a.Labels)] = 30 * time.Hour
	runPass(t, s)
	var id int64
	for k := range plan.issues {
		id = k
	}

	// Gone for under an hour: no comment yet.
	src.firing = nil
	c.t = c.t.Add(30 * time.Minute)
	runPass(t, s)
	if n := len(plan.comments[id]); n != 0 {
		t.Fatalf("comments after 30 min quiet = %d", n)
	}
	// Quiet for an hour: one resolve comment; the issue stays where it is.
	c.t = c.t.Add(31 * time.Minute)
	runPass(t, s)
	runPass(t, s)
	if n := len(plan.comments[id]); n != 1 || !strings.HasPrefix(plan.comments[id][0], "The alert resolved") {
		t.Fatalf("comments = %q, want one resolve", plan.comments[id])
	}
	if plan.issues[id].ColumnID != 2 {
		t.Fatal("resolve moved the issue")
	}
	// It fires again within a day: no comment yet, no new issue.
	src.firing = []Alert{a}
	c.t = c.t.Add(time.Hour)
	runPass(t, s)
	if n := len(plan.comments[id]); n != 1 || plan.creates != 1 {
		t.Fatalf("comments = %d, creates = %d within the notice gap", n, plan.creates)
	}
	// A day after the resolve comment: one refire comment.
	c.t = c.t.Add(23 * time.Hour)
	runPass(t, s)
	runPass(t, s)
	if plan.creates != 1 {
		t.Fatalf("creates = %d, want 1", plan.creates)
	}
	if n := len(plan.comments[id]); n != 2 || !strings.HasPrefix(plan.comments[id][1], "The alert is firing again") {
		t.Fatalf("comments = %q, want resolve then refire", plan.comments[id])
	}
	var state string
	if err := db.QueryRow(`SELECT state FROM alert_ticket`).Scan(&state); err != nil || state != "firing" {
		t.Fatalf("state = %q (%v)", state, err)
	}
}

func TestFlappingAlertCommentsOncePerDay(t *testing.T) {
	s, src, plan, c, _ := setup(t)
	a := disk
	src.firing = []Alert{a}
	src.history[Key(a.Labels)] = 30 * time.Hour
	runPass(t, s)
	var id int64
	for k := range plan.issues {
		id = k
	}
	// 10 minutes firing, 70 minutes quiet, for 20 hours.
	for range 15 {
		src.firing = nil
		c.t = c.t.Add(70 * time.Minute)
		runPass(t, s)
		src.firing = []Alert{a}
		c.t = c.t.Add(10 * time.Minute)
		runPass(t, s)
	}
	if n := len(plan.comments[id]); n != 1 {
		t.Fatalf("comments = %d over 20 hours of flapping, want 1", n)
	}
	// It keeps firing past the gap: one comment reports the new state.
	c.t = c.t.Add(6 * time.Hour)
	runPass(t, s)
	runPass(t, s)
	if n := len(plan.comments[id]); n != 2 || !strings.HasPrefix(plan.comments[id][1], "The alert is firing again") {
		t.Fatalf("comments = %q, want a refire after the gap", plan.comments[id])
	}
}

func TestOneFailingAlertDoesNotBlockOthers(t *testing.T) {
	s, src, plan, _, db := setup(t)
	for _, node := range []string{"a", "b"} {
		a := Alert{Labels: map[string]string{"alertname": "NodeDiskFilling", "node": node}}
		src.firing = append(src.firing, a)
		src.history[Key(a.Labels)] = 30 * time.Hour
	}
	runPass(t, s)
	// One issue is hard-deleted: its reads now fail with 404.
	var gone int64
	for k := range plan.issues {
		gone = k
		break
	}
	delete(plan.issues, gone)
	if _, err := db.Exec(`UPDATE alert_ticket SET labeled=false`); err != nil {
		t.Fatal(err)
	}
	plan.labels = []string{"Factory", "Alerts"}
	if err := s.Pass(context.Background()); err == nil {
		t.Fatal("pass hid the failure")
	}
	var labeled int
	if err := db.QueryRow(`SELECT count(*) FROM alert_ticket WHERE labeled`).Scan(&labeled); err != nil || labeled != 1 {
		t.Fatalf("labeled rows = %d (%v), want the healthy one", labeled, err)
	}
}

func TestLostCreateIsAdopted(t *testing.T) {
	s, src, plan, _, db := setup(t)
	a := disk
	src.firing = []Alert{a}
	src.history[Key(a.Labels)] = 30 * time.Hour
	runPass(t, s)
	// The database lost the receipt (a lost response or a restore).
	if _, err := db.Exec(`UPDATE alert_ticket SET issue_id=NULL,issue_key=NULL`); err != nil {
		t.Fatal(err)
	}
	runPass(t, s)
	if plan.creates != 1 {
		t.Fatalf("creates = %d, want the marker to find the first issue", plan.creates)
	}
}

func TestPendingNoticeIsNotSentTwice(t *testing.T) {
	s, src, plan, c, db := setup(t)
	a := disk
	src.firing = []Alert{a}
	src.history[Key(a.Labels)] = 30 * time.Hour
	runPass(t, s)
	var id int64
	for k := range plan.issues {
		id = k
	}
	// A comment that was sent before the row recorded it.
	at := c.t.Add(time.Minute)
	fp := Fingerprint(Key(a.Labels))
	plan.comments[id] = []string{Notice("resolved", fp, at, time.Hour)}
	if _, err := db.Exec(`UPDATE alert_ticket SET notice='resolved',notice_at=$1`, at); err != nil {
		t.Fatal(err)
	}
	runPass(t, s)
	if n := len(plan.comments[id]); n != 1 {
		t.Fatalf("comments = %d, want the first one only", n)
	}
}

func TestMissingLabelRetries(t *testing.T) {
	s, src, plan, _, db := setup(t)
	plan.labels = []string{"Factory"}
	src.firing = []Alert{disk}
	src.history[Key(disk.Labels)] = 30 * time.Hour
	runPass(t, s)
	plan.labels = []string{"Factory", "Alerts"}
	runPass(t, s)
	var labeled bool
	if err := db.QueryRow(`SELECT labeled FROM alert_ticket`).Scan(&labeled); err != nil || !labeled {
		t.Fatalf("labeled = %v (%v)", labeled, err)
	}
	if plan.creates != 1 {
		t.Fatalf("creates = %d", plan.creates)
	}
}

func TestWriteCap(t *testing.T) {
	s, src, plan, _, _ := setup(t)
	s.MaxWrites = 2
	for _, node := range []string{"a", "b", "c", "d"} {
		a := Alert{Labels: map[string]string{"alertname": "NodeDiskFilling", "node": node}}
		src.firing = append(src.firing, a)
		src.history[Key(a.Labels)] = 30 * time.Hour
	}
	runPass(t, s)
	// Each new issue is one create and one label write.
	if plan.creates != 1 {
		t.Fatalf("creates = %d, want 1 under a cap of 2 writes", plan.creates)
	}
	for range 3 {
		runPass(t, s)
	}
	if plan.creates != 4 {
		t.Fatalf("creates = %d after four passes, want 4", plan.creates)
	}
}

func TestTitleClips(t *testing.T) {
	a := Alert{Labels: map[string]string{"alertname": "X"}, Annotations: map[string]string{"summary": strings.Repeat("long words ", 20)}}
	if n := len([]rune(Title(a))); n != 70 {
		t.Fatalf("title has %d runes", n)
	}
	if got := Title(Alert{Labels: map[string]string{"alertname": "AlertPathTest"}}); got != "Fix the alert: AlertPathTest" {
		t.Fatalf("title = %q", got)
	}
}

func TestPrometheusReadsFiringAndHistory(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/alerts":
			io.WriteString(w, `{"status":"success","data":{"alerts":[
 {"labels":{"alertname":"NodeDiskFilling","node":"worker-a"},"annotations":{"summary":"s"},"state":"firing","activeAt":"2026-12-02T10:00:00Z"},
 {"labels":{"alertname":"Pending"},"annotations":{},"state":"pending","activeAt":"2026-12-02T10:00:00Z"}]}}`)
		case "/api/v1/query":
			if q := r.URL.Query().Get("query"); q != `count_over_time(ALERTS{alertstate="firing"}[604800s:300s])` {
				t.Errorf("query = %q", q)
			}
			io.WriteString(w, `{"status":"success","data":{"resultType":"vector","result":[
 {"metric":{"alertname":"NodeDiskFilling","alertstate":"firing","node":"worker-a"},"value":[1796000000,"924"]}]}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	p := &Prometheus{BaseURL: srv.URL, HTTP: srv.Client()}
	firing, err := p.Firing(context.Background())
	if err != nil || len(firing) != 1 || firing[0].Name() != "NodeDiskFilling" {
		t.Fatalf("firing = %+v (%v)", firing, err)
	}
	hist, err := p.FiringTime(context.Background(), 7*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if got := hist[Key(firing[0].Labels)]; got != 77*time.Hour {
		t.Fatalf("history = %s, want 77h", got)
	}
}

func TestFilingThreshold(t *testing.T) {
	const threshold = 24 * time.Hour
	for _, tc := range []struct {
		name    string
		history time.Duration
		active  time.Duration
		creates int
	}{
		{"overlapping durations just below threshold", threshold - time.Nanosecond, threshold - time.Nanosecond, 0},
		{"history reaches threshold", threshold, time.Minute, 1},
		{"continuous firing reaches threshold", time.Minute, threshold, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, src, plan, c, _ := setup(t)
			s.MinFiring = threshold
			a := disk
			a.ActiveAt = c.t.Add(-tc.active)
			src.firing = []Alert{a}
			src.history[Key(a.Labels)] = tc.history
			runPass(t, s)
			if plan.creates != tc.creates {
				t.Errorf("creates = %d, want %d", plan.creates, tc.creates)
			}
		})
	}
}

func TestAdoptionRequiresProjectAndMarker(t *testing.T) {
	marker := Marker(Fingerprint(Key(disk.Labels)))
	for _, tc := range []struct {
		name        string
		projectID   int64
		description string
		adopt       bool
	}{
		{"exact marker in project", 1, "<!-- " + marker + " -->", true},
		{"exact marker in another project", 2, "<!-- " + marker + " -->", false},
		{"marker in prose", 1, marker, false},
		{"longer marker", 1, "<!-- " + marker + "0 -->", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, src, plan, _, db := setup(t)
			const candidateID = 42
			plan.issues[candidateID] = &itsaplan.Issue{ID: candidateID, ProjectID: tc.projectID, Identifier: "TEST-42", Description: tc.description}
			src.firing = []Alert{disk}
			src.history[Key(disk.Labels)] = s.MinFiring
			runPass(t, s)
			var linked int64
			if err := db.QueryRow("SELECT issue_id FROM alert_ticket").Scan(&linked); err != nil {
				t.Fatal(err)
			}
			if (linked == candidateID) != tc.adopt {
				t.Errorf("linked issue = %d, want adoption of %d = %t", linked, candidateID, tc.adopt)
			}
		})
	}
}
