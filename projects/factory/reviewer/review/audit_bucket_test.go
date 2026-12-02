package review

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// memObjects is an in-memory bucket. modified is the write time S3 lists;
// created is the createdMeta value a write sent.
type memObjects struct {
	mu      sync.Mutex
	now     func() time.Time
	objects map[string]memObject
	fail    error // Every call fails with it when set.
	dropPut bool  // Puts succeed but store nothing.
	heads   int
}

type memObject struct {
	body              []byte
	created, modified time.Time
}

func newMemObjects(now func() time.Time) *memObjects {
	return &memObjects{now: now, objects: map[string]memObject{}}
}

func (m *memObjects) Get(_ context.Context, key string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail != nil {
		return nil, m.fail
	}
	o, ok := m.objects[key]
	if !ok {
		return nil, errObjectNotFound
	}
	return append([]byte(nil), o.body...), nil
}

func (m *memObjects) Head(_ context.Context, key string) (time.Time, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.heads++
	if m.fail != nil {
		return time.Time{}, m.fail
	}
	o, ok := m.objects[key]
	if !ok {
		return time.Time{}, errObjectNotFound
	}
	return o.created, nil
}

func (m *memObjects) Put(_ context.Context, key string, body []byte, created time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail != nil {
		return m.fail
	}
	if !m.dropPut {
		m.objects[key] = memObject{body: append([]byte(nil), body...), created: created, modified: m.now()}
	}
	return nil
}

func (m *memObjects) Delete(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail != nil {
		return m.fail
	}
	delete(m.objects, key)
	return nil
}

func (m *memObjects) List(_ context.Context, prefix string) ([]objectInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail != nil {
		return nil, m.fail
	}
	var out []objectInfo
	for k, o := range m.objects {
		if strings.HasPrefix(k, prefix) {
			out = append(out, objectInfo{Key: k, LastModified: o.modified})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

func (m *memObjects) keys() []string {
	l, _ := m.List(context.Background(), "")
	var keys []string
	for _, o := range l {
		keys = append(keys, o.Key)
	}
	return keys
}

func TestBucketGoalAuditKeepsFirstRecordAndRetention(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	objects := newMemObjects(func() time.Time { return now })
	s := newBucketGoalAudit(objects)
	head := strings.Repeat("a", 40)
	r := GoalAuditRecord{
		Repository: "o/r", PullRequest: 7, Head: head, Issue: "HOME-1", Digest: "d1",
		MessageID: "m", TaskID: "t", CreatedAt: now, Reply: "first reply",
	}
	if err := s.Save(r); err != nil {
		t.Fatal(err)
	}
	retry := r
	retry.CreatedAt, retry.Reply = now.Add(time.Hour), "retry reply"
	if err := s.Save(retry); err != nil {
		t.Fatal(err)
	}
	if got, ok := s.Reply("o/r", 7, head, "HOME-1", "d1"); !ok || got != "first reply" {
		t.Fatalf("history = %q, %v; a retry must keep the first record", got, ok)
	}
	newer := r
	newer.MessageID, newer.CreatedAt, newer.Reply = "m2", now.Add(time.Minute), "newer reply"
	if err := s.Save(newer); err != nil {
		t.Fatal(err)
	}
	if got, ok := s.Reply("o/r", 7, head, "HOME-1", "d1"); !ok || got != "newer reply" {
		t.Fatalf("history = %q, %v; want the newest reply", got, ok)
	}
	if _, ok := s.Reply("o/r", 7, head, "HOME-1", "d2"); ok {
		t.Fatal("another digest found a reply")
	}
	got, ok, err := s.record("o/r", 7, head, "HOME-1", "d1", auditID("m", "t"))
	if err != nil || !ok || got.Reply != "first reply" {
		t.Fatalf("record = %+v, %v, %v", got, ok, err)
	}
	// A rewrite (a copy, a mirror retry) moves the write time, not retention.
	// A restarted reviewer reads the created time from each object.
	for k, o := range objects.objects {
		o.modified = now.Add(10 * 24 * time.Hour)
		objects.objects[k] = o
	}
	s = newBucketGoalAudit(objects)
	if err := s.Prune(now.Add(goalAuditRetention - time.Second)); err != nil || len(objects.keys()) != 2 {
		t.Fatal("audit expired before 14 days", err, objects.keys())
	}
	if err := s.Prune(now.Add(goalAuditRetention)); err != nil {
		t.Fatal(err)
	}
	if keys := objects.keys(); len(keys) != 1 || !strings.HasSuffix(keys[0], auditID("m2", "t")+".json") {
		t.Fatal("retention kept an expired reply or removed a newer one", keys)
	}
	if _, ok, err := s.record("o/r", 7, head, "HOME-1", "d1", auditID("m", "t")); err != nil || ok {
		t.Fatal("a pruned record must read as not found", err)
	}
	objects.fail = errors.New("unreachable")
	if _, _, err := s.record("o/r", 7, head, "HOME-1", "d1", auditID("m2", "t")); err == nil {
		t.Fatal("an unreachable bucket must be an error, not absence")
	}
	if _, ok := s.Reply("o/r", 7, head, "HOME-1", "d1"); ok {
		t.Fatal("an unreachable bucket must find no history")
	}
}

func TestBucketGoalAuditPruneReadsCreatedOnce(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	objects := newMemObjects(func() time.Time { return now })
	// Objects another process wrote: the cache is empty.
	objects.objects["tasks/goal-x.json"] = memObject{body: []byte("{}"), created: now, modified: now}
	s := newBucketGoalAudit(objects)
	for i := 0; i < 3; i++ {
		if err := s.Prune(now.Add(time.Duration(i) * time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	if objects.heads != 1 {
		t.Fatalf("prune read metadata %d times, want once", objects.heads)
	}
	// An object written before the cutoff needs no metadata read.
	old := now.Add(-goalAuditRetention - time.Hour)
	objects.objects["records/old.json"] = memObject{body: []byte("{}"), created: old, modified: old}
	if err := s.Prune(now); err != nil {
		t.Fatal(err)
	}
	if _, ok := objects.objects["records/old.json"]; ok || objects.heads != 1 {
		t.Fatal("an object last written before the cutoff must go without a metadata read")
	}
}

func TestBucketGoalTaskIndex(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	objects := newMemObjects(func() time.Time { return now })
	s := newBucketGoalAudit(objects)
	if got, err := s.LoadGoalTask("goal"); err != nil || got != nil {
		t.Fatal("a missing index must be absence", err)
	}
	r := GoalTask{Key: "../../goal", MessageID: "message", CreatedAt: now}
	if err := s.SaveGoalTask(r); err != nil {
		t.Fatal(err)
	}
	r.TaskID = "own-task"
	if err := s.SaveGoalTask(r); err != nil {
		t.Fatal(err)
	}
	if got, err := s.LoadGoalTask(r.Key); err != nil || got == nil || *got != r {
		t.Fatal("lost task index", err)
	}
	// The key is the file store's file name, so the copy keeps lookups.
	file := &FileGoalAudit{dir: "d"}
	if want := "tasks/" + filepath.Base(file.goalTaskName(r.Key)); objects.keys()[0] != want {
		t.Fatalf("task key %v, want %s", objects.keys(), want)
	}
	if err := s.Prune(now.Add(goalAuditRetention - time.Second)); err != nil {
		t.Fatal(err)
	}
	if got, err := s.LoadGoalTask(r.Key); err != nil || got == nil {
		t.Fatal("task index expired early", err)
	}
	if err := s.DeleteGoalTask(r.Key); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteGoalTask(r.Key); err != nil {
		t.Fatal("deleting an absent index must be idempotent", err)
	}
	for _, data := range []string{`{`, `{}`, `{"key":"another-goal","message_id":"message"}`} {
		objects.objects[taskKey("goal")] = memObject{body: []byte(data), created: now, modified: now}
		if _, err := s.LoadGoalTask("goal"); err == nil {
			t.Fatal("corrupt index must prevent a new dispatch")
		}
	}
}

func TestBucketGoalReasonsMatchTheFileStore(t *testing.T) {
	head := strings.Repeat("a", 40)
	r := GoalAuditRecord{
		Repository: "o/r", PullRequest: 7, Head: head, Issue: "HOME-1", Digest: "d1",
		MessageID: "m", TaskID: "t", ReplyRevision: 17, CreatedAt: time.Now(),
		Reply: "Criterion 1: Searched x; missing y.\n```json\n{\"criteria\":[{\"criterion\":1,\"verdict\":\"not_met\"}],\"overall\":\"not_met\"}\n```",
	}
	file, err := OpenGoalAudit(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bucket := newBucketGoalAudit(newMemObjects(time.Now))
	selected := &GoalCheck{AuditID: auditID("m", "t"), Head: head, Digest: "d1", Overall: goalNotMet, Criteria: []GoalVerdict{{1, goalNotMet}}}
	var answers []GoalReasons
	for _, s := range []interface {
		GoalAudit
		goalRecords
	}{file, bucket} {
		if err := s.Save(r); err != nil {
			t.Fatal(err)
		}
		g, ok, err := selectedReasons(s, "o/r", 7, head, "HOME-1", selected)
		if err != nil || !ok {
			t.Fatalf("reasons = %v, %v", ok, err)
		}
		answers = append(answers, g)
		if _, ok, _ := selectedReasons(s, "o/r", 7, head, "HOME-2", selected); ok {
			t.Error("another issue answered")
		}
		if _, ok, _ := selectedReasons(s, "o/r", 7, head, "HOME-1", &GoalCheck{AuditID: auditID("m", "other"), Digest: "d1"}); ok {
			t.Error("another audit ID answered")
		}
	}
	if answers[0].Reasons != answers[1].Reasons || len(answers[1].Findings) != 1 || answers[1].ReplyRevision != 17 {
		t.Fatalf("bucket answer %+v differs from file answer %+v", answers[1], answers[0])
	}
}

func TestCopyGoalAuditCopiesTheVolumeAndChecksCounts(t *testing.T) {
	dir := t.TempDir()
	local, err := OpenGoalAudit(dir)
	if err != nil {
		t.Fatal(err)
	}
	created := time.Now().UTC().Add(-48 * time.Hour).Truncate(time.Second)
	head := strings.Repeat("b", 40)
	for i, msg := range []string{"m1", "m2"} {
		if err := local.Save(GoalAuditRecord{
			Repository: "o/r", PullRequest: 9, Head: head, Issue: "HOME-2", Digest: "d",
			MessageID: msg, TaskID: "t", CreatedAt: created.Add(time.Duration(i) * time.Minute), Reply: "reply " + msg,
		}); err != nil {
			t.Fatal(err)
		}
	}
	task := GoalTask{Key: "goal", MessageID: "m2", CreatedAt: created}
	if err := local.SaveGoalTask(task); err != nil {
		t.Fatal(err)
	}
	invalid := filepath.Join(dir, strings.Repeat("c", 64)+".json")
	if err := os.WriteFile(invalid, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(invalid, created, created); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".reply-123"), []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	objects := newMemObjects(time.Now)
	bucket := newBucketGoalAudit(objects)
	var out strings.Builder
	c, err := CopyGoalAudit(dir, bucket, &out)
	if err != nil {
		t.Fatal(err)
	}
	want := GoalAuditCopy{Records: 2, Tasks: 1, Invalid: 1, Copied: 4, BucketRecords: 2, BucketTasks: 1, BucketInvalid: 1, TemporarySkips: 1}
	if c != want || !strings.Contains(out.String(), "volume records=2 tasks=1 invalid=1; bucket records=2 tasks=1 invalid=1") {
		t.Fatalf("copy = %+v, %q", c, out.String())
	}
	if strings.Contains(out.String(), "reply") {
		t.Fatal("the copy report must carry counts only")
	}
	// The bucket answers as the volume does, and keeps first receipt times.
	if got, ok := bucket.Reply("o/r", 9, head, "HOME-2", "d"); !ok || got != "reply m2" {
		t.Fatalf("bucket history = %q, %v", got, ok)
	}
	if got, err := bucket.LoadGoalTask("goal"); err != nil || got == nil || *got != task {
		t.Fatal("task index not copied", err)
	}
	for _, o := range objects.objects {
		if o.created.After(created.Add(time.Minute)) {
			t.Fatal("a copy must keep the file's first receipt time")
		}
	}
	// A rerun copies nothing and still checks every file.
	if c, err := CopyGoalAudit(dir, bucket, io.Discard); err != nil || c.Copied != 0 || !c.Complete() {
		t.Fatalf("rerun = %+v, %v", c, err)
	}
	// A bucket that loses writes fails the count check.
	lossy := newMemObjects(time.Now)
	lossy.dropPut = true
	if c, err := CopyGoalAudit(dir, newBucketGoalAudit(lossy), io.Discard); err == nil || c.Complete() {
		t.Fatalf("a lost write passed the count check: %+v", c)
	}
}

func TestMirrorGoalAuditKeepsTheVolumeAuthoritative(t *testing.T) {
	local, err := OpenGoalAudit(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	objects := newMemObjects(time.Now)
	failures := 0
	m := &MirrorGoalAudit{Local: local, Bucket: newBucketGoalAudit(objects), OnError: func() { failures++ }}
	head := strings.Repeat("d", 40)
	r := GoalAuditRecord{Repository: "o/r", PullRequest: 3, Head: head, Issue: "HOME-3", Digest: "d", MessageID: "m", TaskID: "t", CreatedAt: time.Now(), Reply: "reply"}
	if err := m.Save(r); err != nil {
		t.Fatal(err)
	}
	task := GoalTask{Key: "goal", MessageID: "m", CreatedAt: time.Now()}
	if err := m.SaveGoalTask(task); err != nil {
		t.Fatal(err)
	}
	if len(objects.objects) != 2 || failures != 0 {
		t.Fatalf("mirror wrote %d objects, %d failures", len(objects.objects), failures)
	}
	if err := m.DeleteGoalTask("goal"); err != nil || len(objects.objects) != 1 {
		t.Fatal("mirror did not delete the bucket index", err)
	}
	// A bucket outage never fails a goal check write.
	objects.fail = errors.New("unreachable")
	r.MessageID = "m2"
	if err := m.Save(r); err != nil {
		t.Fatal(err)
	}
	if err := m.SaveGoalTask(task); err != nil {
		t.Fatal(err)
	}
	if failures != 2 {
		t.Fatalf("failures = %d, want 2", failures)
	}
	if got, ok := m.Reply("o/r", 3, head, "HOME-3", "d"); !ok || got != "reply" {
		t.Fatal("mirror must read the volume")
	}
	if got, err := m.LoadGoalTask("goal"); err != nil || got == nil {
		t.Fatal("mirror must read the volume's index", err)
	}
	// A retried save writes the bucket once it is back.
	objects.fail = nil
	if err := m.Save(r); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := m.Bucket.record("o/r", 3, head, "HOME-3", "d", auditID("m2", "t")); err != nil || !ok {
		t.Fatal("a retried save must fill the bucket", err)
	}
}
