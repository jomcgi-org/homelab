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
	// Primary is set when the bucket is the only store. Before its first
	// write it records primaryKey, so a later mirror copy knows the bucket
	// may be newer than the volume.
	Primary bool
	marked  bool
	mu      sync.Mutex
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

// primaryKey marks a bucket the bucket store has written as the only
// store. Retention never removes it.
const primaryKey = "state/bucket-primary"

// markPrimary records primaryKey once, before the first bucket-only write.
func (s *BucketGoalAudit) markPrimary(ctx context.Context) error {
	if !s.Primary {
		return nil
	}
	s.mu.Lock()
	done := s.marked
	s.mu.Unlock()
	if done {
		return nil
	}
	if _, err := s.putIfAbsent(ctx, primaryKey, []byte("{}\n"), s.now()); err != nil {
		return err
	}
	s.mu.Lock()
	s.marked = true
	s.mu.Unlock()
	return nil
}

func (s *BucketGoalAudit) primarySeen(ctx context.Context) (bool, error) {
	_, err := s.store.Head(ctx, primaryKey)
	if errors.Is(err, errObjectNotFound) {
		return false, nil
	}
	return err == nil, err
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

// putIfChanged writes a task index unless the bucket holds the same bytes.
// An index changes in place, so the volume's copy wins.
func (s *BucketGoalAudit) putIfChanged(ctx context.Context, key string, body []byte, created time.Time) (bool, error) {
	have, err := s.store.Get(ctx, key)
	if err == nil && string(have) == string(body) {
		return false, nil
	}
	if err != nil && !errors.Is(err, errObjectNotFound) {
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
	if err := s.markPrimary(ctx); err != nil {
		return err
	}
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
	if err := s.markPrimary(ctx); err != nil {
		return err
	}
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
	if err := s.markPrimary(ctx); err != nil {
		return err
	}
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
		if strings.HasPrefix(o.Key, "state/") {
			continue
		}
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
// truth, and every write is also made to the bucket. A bucket failure never
// fails a goal check; it calls OnError, and the next copy (RunCopy) fills
// the gap.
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
	// Mirror the record the volume kept, not the incoming one: a retry
	// carries a later CreatedAt, and the bucket keeps the first receipt.
	id := auditID(r.MessageID, r.TaskID)
	body, created, err := m.Local.raw(id + ".json")
	var kept GoalAuditRecord
	if err == nil {
		err = json.Unmarshal(body, &kept)
	}
	if err == nil {
		ctx, cancel := opContext()
		_, err = m.Bucket.putIfAbsent(ctx, recordKey(kept, id), body, created)
		cancel()
	}
	m.mirror(err)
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

// Copy runs one copy of the volume to the bucket. It holds the volume's lock
// for each file, so a concurrent delete or rewrite of a task index cannot
// race it: the copy sees the file as the mirror leaves it.
func (m *MirrorGoalAudit) Copy() (GoalAuditCopy, error) {
	return copyGoalAudit(m.Local.dir, m.Bucket, &m.Local.mu)
}

const (
	goalCopyRetry = time.Minute
	goalCopyEvery = time.Hour
)

// RunCopy copies the volume to the bucket (HOME-1160) in the background:
// at once, every minute until a copy completes (garage-init fills the key
// within about 10 minutes), then every hour, so a missed mirror write
// reaches the bucket. It never blocks startup or a goal check. report gets
// each finished copy's counts; failed gets each error.
func (m *MirrorGoalAudit) RunCopy(ctx context.Context, report func(GoalAuditCopy), failed func(GoalAuditCopy, error)) {
	for {
		wait := goalCopyEvery
		if c, err := m.Copy(); err != nil {
			failed(c, err)
			wait = goalCopyRetry
		} else {
			report(c)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// GoalAuditCopy counts one copy of a goal audit directory to a bucket.
type GoalAuditCopy struct {
	Records, Tasks, Invalid       int // Files in the directory.
	Copied                        int // Objects this run wrote.
	BucketRecords, BucketTasks    int // Of those files, objects now in the bucket.
	BucketInvalid, TemporarySkips int
	StaleTasks                    int  // Bucket task indexes the volume no longer has, deleted.
	Expired                       int  // Files past retention, not copied.
	FillOnly                      bool // The bucket store ran alone: only absent objects were added.
}

// Complete is true when the bucket holds every file of the directory.
func (c GoalAuditCopy) Complete() bool {
	return c.BucketRecords == c.Records && c.BucketTasks == c.Tasks && c.BucketInvalid == c.Invalid
}

func (c GoalAuditCopy) String() string {
	return fmt.Sprintf("goal audit copy: volume records=%d tasks=%d invalid=%d; bucket records=%d tasks=%d invalid=%d; copied=%d; stale tasks deleted=%d; skipped temporary=%d; skipped expired=%d; fill only=%t",
		c.Records, c.Tasks, c.Invalid, c.BucketRecords, c.BucketTasks, c.BucketInvalid, c.Copied, c.StaleTasks, c.TemporarySkips, c.Expired, c.FillOnly)
}

// CopyGoalAudit copies every record and task index in dir to the bucket
// (HOME-1160), and then checks that each one is there. It only reads dir.
// An object already in the bucket is kept: the mirror wrote it, and it is
// as new as the file or newer. Each object keeps the file's time, which is
// its first receipt, so retention does not restart. It writes counts only,
// never content.
func CopyGoalAudit(dir string, s *BucketGoalAudit, out io.Writer) (GoalAuditCopy, error) {
	c, err := copyGoalAudit(dir, s, nil)
	fmt.Fprintln(out, c.String())
	return c, err
}

type noLock struct{}

func (noLock) Lock()   {}
func (noLock) Unlock() {}

// copyGoalAudit takes lock only to read a file or to decide on a stale
// task index, so a slow bucket never stalls a goal check for long.
func copyGoalAudit(dir string, s *BucketGoalAudit, lock sync.Locker) (GoalAuditCopy, error) {
	if lock == nil {
		lock = noLock{}
	}
	var c GoalAuditCopy
	entries, err := os.ReadDir(dir)
	if err != nil {
		return c, errors.New("goal audit volume unreadable")
	}
	read := func(name string) (os.FileInfo, []byte, error) {
		lock.Lock()
		defer lock.Unlock()
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			return nil, nil, err
		}
		b, err := os.ReadFile(filepath.Join(dir, name))
		return info, b, err
	}
	// dropIfGone deletes a bucket task index when the volume has no file
	// for it. The delete runs outside the lock; a read after it restores
	// the index if the mirror wrote it again meanwhile.
	dropIfGone := func(name, key string) (bool, error) {
		if _, _, err := read(name); !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
		ctx, cancel := opContext()
		err := s.store.Delete(ctx, key)
		cancel()
		if err != nil {
			return false, err
		}
		info, b, err := read(name)
		if errors.Is(err, os.ErrNotExist) {
			return true, nil
		}
		if err != nil {
			return false, err
		}
		ctx, cancel = opContext()
		_, err = s.putIfChanged(ctx, key, b, info.ModTime())
		cancel()
		return false, err
	}
	// After the reviewer ran on the bucket alone, a rollback to mirror finds
	// the bucket newer than the volume: the copy then only adds what the
	// bucket lacks, and never rewrites or deletes a bucket task index.
	ctx, cancel := opContext()
	fillOnly, err := s.primarySeen(ctx)
	cancel()
	if err != nil {
		return c, fmt.Errorf("goal audit bucket check failed: %w", err)
	}
	c.FillOnly = fillOnly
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
		info, b, err := read(name)
		if errors.Is(err, os.ErrNotExist) {
			continue // The reviewer pruned or deleted it.
		}
		if err != nil {
			return c, errors.New("goal audit volume unreadable")
		}
		if !info.ModTime().After(time.Now().Add(-goalAuditRetention)) {
			c.Expired++ // Past retention: the volume's prune removes it.
			continue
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
		syncTask := kind == &c.Tasks && !fillOnly
		deleted := false
		for attempt := 0; ; attempt++ {
			ctx, cancel := opContext()
			var wrote bool
			if syncTask {
				wrote, err = s.putIfChanged(ctx, key, b, info.ModTime())
			} else {
				wrote, err = s.putIfAbsent(ctx, key, b, info.ModTime())
			}
			cancel()
			if err != nil {
				return c, fmt.Errorf("goal audit bucket write failed after %d objects: %w", c.Copied, err)
			}
			if wrote {
				c.Copied++
			}
			if !syncTask {
				break // Records never change; fill-only keeps the bucket's index.
			}
			// The mirror may have rewritten or deleted the index while this
			// copy wrote it. Read it again.
			_, now, err := read(name)
			if errors.Is(err, os.ErrNotExist) {
				deleted, err = dropIfGone(name, key)
				if err != nil {
					return c, fmt.Errorf("goal audit copy recheck failed: %w", err)
				}
				if deleted {
					break
				}
				// The mirror wrote it again; dropIfGone copied that version.
				break
			}
			if err != nil {
				return c, errors.New("goal audit volume unreadable")
			}
			if string(now) == string(b) {
				break
			}
			if attempt == 2 {
				return c, errors.New("goal audit task index kept changing during the copy")
			}
			if info, b, err = read(name); err != nil {
				return c, errors.New("goal audit volume unreadable")
			}
		}
		if deleted {
			continue // The mirror deleted it; the bucket no longer has it.
		}
		*kind++
		keys = append(keys, copied{key: key, kind: bucketKind})
	}
	if !fillOnly {
		// A task index the volume no longer has was deleted or pruned there; a
		// failed mirror delete must not leave it to be recovered from the bucket.
		ctx, cancel := opContext()
		tasks, err := s.store.List(ctx, "tasks/")
		cancel()
		if err != nil {
			return c, fmt.Errorf("goal audit bucket check failed: %w", err)
		}
		for _, o := range tasks {
			deleted, err := dropIfGone(strings.TrimPrefix(o.Key, "tasks/"), o.Key)
			if err != nil {
				return c, fmt.Errorf("goal audit bucket cleanup failed: %w", err)
			}
			if deleted {
				c.StaleTasks++
			}
		}
	}
	for _, k := range keys {
		ctx, cancel := opContext()
		_, err := s.store.Head(ctx, k.key)
		cancel()
		if err == nil {
			*k.kind++
		} else if !errors.Is(err, errObjectNotFound) {
			return c, fmt.Errorf("goal audit bucket check failed: %w", err)
		}
	}
	if !c.Complete() {
		return c, errors.New("goal audit bucket is missing copied objects")
	}
	return c, nil
}
