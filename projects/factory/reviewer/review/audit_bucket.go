package review

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Goal audit storage in a Garage bucket (HOME-1160), so the reviewer has no
// node-pinned volume. The records and task indexes keep their JSON format
// and their 14-day retention from first receipt.
//
// Object keys:
//
//	records/<lookup>/<audit ID>.json  a reply; lookup hashes the PR, head,
//	                                  issue and evidence digest it judged
//	tasks/goal-<key hash>.json        a goal dispatch's task index
//	invalid/<file name>               a copied file that does not parse
//
// The lookup prefix lets history and the reasons API read only the
// records for one head, not every record. Each object carries its first
// receipt time (createdMeta): retention follows it, not the write time.

const goalAuditOpTimeout = 10 * time.Second

// BucketGoalAudit stores replies and task indexes in a bucket. One service
// instance writes it (the reviewer has one replica).
type BucketGoalAudit struct {
	store objectStore
	now   func() time.Time
	mu    sync.Mutex
	// created caches object created times, so each sweep reads an object's
	// metadata once.
	created map[string]time.Time
}

// OpenBucketGoalAudit returns the store for the key Secret mounted at dir.
// It does not contact the bucket: a missing key or an unreachable bucket
// fails a goal check as unavailable, and never stops the reviewer.
func OpenBucketGoalAudit(dir string) *BucketGoalAudit {
	return newBucketGoalAudit(newS3Client(S3Credentials(dir)))
}

func newBucketGoalAudit(store objectStore) *BucketGoalAudit {
	return &BucketGoalAudit{store: store, now: time.Now, created: map[string]time.Time{}}
}

func goalLookup(repo string, pr int, head, issue, digest string) string {
	sum := sha256.Sum256([]byte(repo + "\x00" + strconv.Itoa(pr) + "\x00" + head + "\x00" + issue + "\x00" + digest))
	return hex.EncodeToString(sum[:])
}

func recordKey(r GoalAuditRecord, id string) string {
	return "records/" + goalLookup(r.Repository, r.PullRequest, r.Head, r.Issue, r.Digest) + "/" + id + ".json"
}

func taskKey(key string) string {
	sum := sha256.Sum256([]byte(key))
	return "tasks/goal-" + hex.EncodeToString(sum[:]) + ".json"
}

func opContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), goalAuditOpTimeout)
}

// putIfAbsent writes key unless it exists. A retry keeps the first write and
// its retention.
func (s *BucketGoalAudit) putIfAbsent(ctx context.Context, key string, body []byte, created time.Time) (bool, error) {
	if _, err := s.store.Head(ctx, key); err == nil {
		return false, nil
	} else if !errors.Is(err, errObjectNotFound) {
		return false, err
	}
	if err := s.store.Put(ctx, key, body, created); err != nil {
		return false, err
	}
	s.mu.Lock()
	s.created[key] = created
	s.mu.Unlock()
	return true, nil
}

func encodeJSON(v any) ([]byte, error) {
	var b strings.Builder
	if err := json.NewEncoder(&b).Encode(v); err != nil {
		return nil, err
	}
	return []byte(b.String()), nil
}

func (s *BucketGoalAudit) Save(r GoalAuditRecord) error {
	body, err := encodeJSON(r)
	if err != nil {
		return err
	}
	ctx, cancel := opContext()
	defer cancel()
	_, err = s.putIfAbsent(ctx, recordKey(r, auditID(r.MessageID, r.TaskID)), body, r.CreatedAt)
	return err
}

// Reply implements GoalHistory. A read error finds nothing, as in the file
// store.
func (s *BucketGoalAudit) Reply(repo string, pr int, head, issue, digest string) (string, bool) {
	ctx, cancel := opContext()
	defer cancel()
	objects, err := s.store.List(ctx, "records/"+goalLookup(repo, pr, head, issue, digest)+"/")
	if err != nil {
		return "", false
	}
	var best GoalAuditRecord
	found := false
	for _, o := range objects {
		b, err := s.store.Get(ctx, o.Key)
		if err != nil {
			continue
		}
		var r GoalAuditRecord
		if json.Unmarshal(b, &r) != nil || !r.answers(repo, pr, head, issue, digest) {
			continue
		}
		if !found || r.CreatedAt.After(best.CreatedAt) {
			best, found = r, true
		}
	}
	return best.Reply, found
}

func (s *BucketGoalAudit) record(repo string, pr int, head, issue, digest, id string) (GoalAuditRecord, bool, error) {
	ctx, cancel := opContext()
	defer cancel()
	key := recordKey(GoalAuditRecord{Repository: repo, PullRequest: pr, Head: head, Issue: issue, Digest: digest}, id)
	b, err := s.store.Get(ctx, key)
	if errors.Is(err, errObjectNotFound) {
		return GoalAuditRecord{}, false, nil // Pruned.
	}
	if err != nil {
		return GoalAuditRecord{}, false, errors.New("goal audit unreadable")
	}
	var r GoalAuditRecord
	if json.Unmarshal(b, &r) != nil {
		return GoalAuditRecord{}, false, nil
	}
	return r, true, nil
}

func (s *BucketGoalAudit) LoadGoalTask(key string) (*GoalTask, error) {
	ctx, cancel := opContext()
	defer cancel()
	data, err := s.store.Get(ctx, taskKey(key))
	if errors.Is(err, errObjectNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return decodeGoalTask(key, data)
}

func (s *BucketGoalAudit) SaveGoalTask(r GoalTask) error {
	body, err := encodeJSON(r)
	if err != nil {
		return err
	}
	ctx, cancel := opContext()
	defer cancel()
	k := taskKey(r.Key)
	if err := s.store.Put(ctx, k, body, r.CreatedAt); err != nil {
		return err
	}
	s.mu.Lock()
	s.created[k] = r.CreatedAt
	s.mu.Unlock()
	return nil
}

func (s *BucketGoalAudit) DeleteGoalTask(key string) error {
	ctx, cancel := opContext()
	defer cancel()
	k := taskKey(key)
	if err := s.store.Delete(ctx, k); err != nil {
		return err
	}
	s.mu.Lock()
	delete(s.created, k)
	s.mu.Unlock()
	return nil
}

// Prune removes objects first received at least 14 days before now. An
// object last written before then is older still; any other object's
// created time comes from its metadata.
func (s *BucketGoalAudit) Prune(now time.Time) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	objects, err := s.store.List(ctx, "")
	if err != nil {
		return err
	}
	cutoff := now.Add(-goalAuditRetention)
	listed := make(map[string]bool, len(objects))
	var firstErr error
	for _, o := range objects {
		listed[o.Key] = true
		expired := !o.LastModified.After(cutoff)
		if !expired {
			s.mu.Lock()
			created, ok := s.created[o.Key]
			s.mu.Unlock()
			if !ok {
				created, err = s.store.Head(ctx, o.Key)
				if errors.Is(err, errObjectNotFound) {
					continue // Deleted since the list.
				}
				if err != nil {
					if firstErr == nil {
						firstErr = err
					}
					continue
				}
				s.mu.Lock()
				s.created[o.Key] = created
				s.mu.Unlock()
			}
			expired = !created.After(cutoff)
		}
		if !expired {
			continue
		}
		if err := s.store.Delete(ctx, o.Key); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		listed[o.Key] = false
	}
	s.mu.Lock()
	for k := range s.created {
		if !listed[k] {
			delete(s.created, k)
		}
	}
	s.mu.Unlock()
	return firstErr
}

// Run prunes every sweep interval until ctx ends.
func (s *BucketGoalAudit) Run(ctx context.Context, onError func()) {
	runPrune(ctx, s.Prune, onError)
}

func runPrune(ctx context.Context, prune func(time.Time) error, onError func()) {
	ticker := time.NewTicker(goalAuditSweep)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			if err := prune(now); err != nil {
				onError() // Never pass storage errors or reply content to logs.
			}
		}
	}
}

// MirrorGoalAudit is the migration store: the volume stays the source of
// truth, and every write is also made to the bucket, so the bucket gains
// each record the one-shot copy did not. A bucket failure never fails a
// goal check; it calls onError, and the copy Job's rerun fills the gap.
type MirrorGoalAudit struct {
	Local   *FileGoalAudit
	Bucket  *BucketGoalAudit
	OnError func()
}

func (m *MirrorGoalAudit) mirror(err error) {
	if err != nil && m.OnError != nil {
		m.OnError()
	}
}

func (m *MirrorGoalAudit) Save(r GoalAuditRecord) error {
	if err := m.Local.Save(r); err != nil {
		return err
	}
	m.mirror(m.Bucket.Save(r))
	return nil
}

func (m *MirrorGoalAudit) Reply(repo string, pr int, head, issue, digest string) (string, bool) {
	return m.Local.Reply(repo, pr, head, issue, digest)
}

func (m *MirrorGoalAudit) record(repo string, pr int, head, issue, digest, id string) (GoalAuditRecord, bool, error) {
	return m.Local.record(repo, pr, head, issue, digest, id)
}

func (m *MirrorGoalAudit) LoadGoalTask(key string) (*GoalTask, error) {
	return m.Local.LoadGoalTask(key)
}

func (m *MirrorGoalAudit) SaveGoalTask(r GoalTask) error {
	if err := m.Local.SaveGoalTask(r); err != nil {
		return err
	}
	m.mirror(m.Bucket.SaveGoalTask(r))
	return nil
}

func (m *MirrorGoalAudit) DeleteGoalTask(key string) error {
	if err := m.Local.DeleteGoalTask(key); err != nil {
		return err
	}
	m.mirror(m.Bucket.DeleteGoalTask(key))
	return nil
}

// Prune applies retention to both stores. Only a volume error fails it.
func (m *MirrorGoalAudit) Prune(now time.Time) error {
	err := m.Local.Prune(now)
	m.mirror(m.Bucket.Prune(now))
	return err
}

func (m *MirrorGoalAudit) Run(ctx context.Context, onError func()) {
	runPrune(ctx, m.Prune, onError)
}

// GoalAuditCopy counts one copy of a goal audit directory to a bucket.
type GoalAuditCopy struct {
	Records, Tasks, Invalid       int // Files in the directory.
	Copied                        int // Objects this run wrote.
	BucketRecords, BucketTasks    int // Of those files, objects now in the bucket.
	BucketInvalid, TemporarySkips int
}

// Complete is true when the bucket holds every file of the directory.
func (c GoalAuditCopy) Complete() bool {
	return c.BucketRecords == c.Records && c.BucketTasks == c.Tasks && c.BucketInvalid == c.Invalid
}

func (c GoalAuditCopy) String() string {
	return fmt.Sprintf("goal audit copy: volume records=%d tasks=%d invalid=%d; bucket records=%d tasks=%d invalid=%d; copied=%d; skipped temporary=%d",
		c.Records, c.Tasks, c.Invalid, c.BucketRecords, c.BucketTasks, c.BucketInvalid, c.Copied, c.TemporarySkips)
}

// CopyGoalAudit copies every record and task index in dir to the bucket
// (HOME-1160), and then checks that each one is there. It only reads dir, so
// the old volume can be mounted read-only. An object already in the bucket
// is kept: the mirror wrote it, and it is as new as the file or newer. Each
// object keeps the file's time, which is its first receipt, so retention
// does not restart. It reports counts only, never content.
func CopyGoalAudit(dir string, s *BucketGoalAudit, out io.Writer) (GoalAuditCopy, error) {
	var c GoalAuditCopy
	entries, err := os.ReadDir(dir)
	if err != nil {
		return c, errors.New("goal audit volume unreadable")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	type copied struct {
		key  string
		kind *int
	}
	var keys []copied
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() {
			continue
		}
		if strings.HasPrefix(name, ".reply-") {
			c.TemporarySkips++ // An interrupted write; the file store prunes it.
			continue
		}
		if !strings.HasSuffix(name, ".json") {
			continue
		}
		info, err := entry.Info()
		if errors.Is(err, os.ErrNotExist) {
			continue // The reviewer pruned or deleted it.
		}
		if err != nil {
			return c, errors.New("goal audit volume unreadable")
		}
		b, err := os.ReadFile(filepath.Join(dir, name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return c, errors.New("goal audit volume unreadable")
		}
		var key string
		var kind, bucketKind *int
		var r GoalAuditRecord
		switch {
		case strings.HasPrefix(name, "goal-"):
			key, kind, bucketKind = "tasks/"+name, &c.Tasks, &c.BucketTasks
		case auditHash.MatchString(strings.TrimSuffix(name, ".json")) && json.Unmarshal(b, &r) == nil:
			key, kind, bucketKind = recordKey(r, strings.TrimSuffix(name, ".json")), &c.Records, &c.BucketRecords
		default:
			key, kind, bucketKind = "invalid/"+name, &c.Invalid, &c.BucketInvalid
		}
		*kind++
		wrote, err := s.putIfAbsent(ctx, key, b, info.ModTime())
		if err != nil {
			return c, fmt.Errorf("goal audit bucket write failed after %d objects: %w", c.Copied, err)
		}
		if wrote {
			c.Copied++
		}
		keys = append(keys, copied{key: key, kind: bucketKind})
	}
	for _, k := range keys {
		if _, err := s.store.Head(ctx, k.key); err == nil {
			*k.kind++
		} else if !errors.Is(err, errObjectNotFound) {
			return c, fmt.Errorf("goal audit bucket check failed: %w", err)
		}
	}
	fmt.Fprintln(out, c.String())
	if !c.Complete() {
		return c, errors.New("goal audit bucket is missing copied objects")
	}
	return c, nil
}
