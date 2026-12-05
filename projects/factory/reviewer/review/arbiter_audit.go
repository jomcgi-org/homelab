package review

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// ArbiterAuditRecord is private, like GoalAuditRecord: it must never enter a
// check, a comment or a log. Reply holds the arbiter's whole final reply,
// and Reason and EvidenceRef its free text. The public comment gets only
// Outcome and EvidenceKind, which are fixed names.
type ArbiterAuditRecord struct {
	Repository  string `json:"arbiter_repository"`
	PullRequest int    `json:"arbiter_pull_request"`
	Head        string `json:"arbiter_head"`
	// Outcome is ArbiterUphold, ArbiterAllow, ArbiterInvalid or
	// ArbiterSelfProposal. An unavailable session keeps no record.
	Outcome string `json:"outcome"`
	// Invalid says why a reply was rejected (a fixed name).
	Invalid      string    `json:"invalid,omitempty"`
	EvidenceKind string    `json:"evidence_kind,omitempty"`
	EvidenceRef  string    `json:"evidence_ref,omitempty"`
	Reason       string    `json:"reason,omitempty"`
	Proposal     string    `json:"proposal,omitempty"`
	MessageID    string    `json:"arbiter_message_id,omitempty"`
	TaskID       string    `json:"arbiter_task_id,omitempty"`
	SessionID    string    `json:"arbiter_session_id,omitempty"`
	State        string    `json:"arbiter_state,omitempty"`
	Reply        string    `json:"arbiter_reply,omitempty"`
	CreatedAt    time.Time `json:"arbiter_created_at"`
}

// ArbiterAudit keeps one record for each head the arbiter was asked about.
// The first record of a head stands: a head gets one arbiter session.
type ArbiterAudit interface {
	SaveArbiter(ArbiterAuditRecord) error
	// Arbiter is the head's record, or false. An unreadable store is an error.
	Arbiter(repo string, pr int, head string) (ArbiterAuditRecord, bool, error)
}

// arbiterAuditDirectory holds the file store's arbiter records, apart from
// the goal records: the goal readers and the bucket copy skip directories.
const arbiterAuditDirectory = "arbiter"

func arbiterAuditID(repo string, pr int, head string) string {
	sum := sha256.Sum256([]byte(repo + "\x00" + strconv.Itoa(pr) + "\x00" + head))
	return hex.EncodeToString(sum[:])
}

func (r ArbiterAuditRecord) names(repo string, pr int, head string) bool {
	return r.Repository == repo && r.PullRequest == pr && r.Head == head && r.Outcome != ""
}

func (s *FileGoalAudit) SaveArbiter(r ArbiterAuditRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	dir := filepath.Join(s.dir, arbiterAuditDirectory)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	name := filepath.Join(dir, arbiterAuditID(r.Repository, r.PullRequest, r.Head)+".json")
	if _, err := os.Stat(name); err == nil {
		return nil // The first record of a head stands.
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := s.write(name, r, r.CreatedAt); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func (s *FileGoalAudit) Arbiter(repo string, pr int, head string) (ArbiterAuditRecord, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := os.ReadFile(filepath.Join(s.dir, arbiterAuditDirectory, arbiterAuditID(repo, pr, head)+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return ArbiterAuditRecord{}, false, nil
	}
	if err != nil {
		return ArbiterAuditRecord{}, false, errors.New("arbiter audit unreadable")
	}
	return decodeArbiterRecord(b, repo, pr, head)
}

func decodeArbiterRecord(b []byte, repo string, pr int, head string) (ArbiterAuditRecord, bool, error) {
	var r ArbiterAuditRecord
	if json.Unmarshal(b, &r) != nil || !r.names(repo, pr, head) {
		return ArbiterAuditRecord{}, false, errors.New("arbiter audit record invalid")
	}
	return r, true, nil
}

// pruneArbiter removes expired arbiter records. Caller holds mu.
func (s *FileGoalAudit) pruneArbiter(now time.Time) error {
	dir := filepath.Join(s.dir, arbiterAuditDirectory)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		info, err := entry.Info()
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !info.ModTime().After(now.Add(-goalAuditRetention)) {
			if err := os.Remove(filepath.Join(dir, entry.Name())); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	return nil
}

func arbiterKey(repo string, pr int, head string) string {
	return "arbiter/" + arbiterAuditID(repo, pr, head) + ".json"
}

func (s *BucketGoalAudit) SaveArbiter(r ArbiterAuditRecord) error {
	body, err := encodeJSON(r)
	if err != nil {
		return err
	}
	ctx, cancel := opContext()
	defer cancel()
	if err := s.markPrimary(ctx); err != nil {
		return err
	}
	_, err = s.putIfAbsent(ctx, arbiterKey(r.Repository, r.PullRequest, r.Head), body, r.CreatedAt)
	return err
}

func (s *BucketGoalAudit) Arbiter(repo string, pr int, head string) (ArbiterAuditRecord, bool, error) {
	ctx, cancel := opContext()
	defer cancel()
	b, err := s.store.Get(ctx, arbiterKey(repo, pr, head))
	if errors.Is(err, errObjectNotFound) {
		return ArbiterAuditRecord{}, false, nil
	}
	if err != nil {
		return ArbiterAuditRecord{}, false, errors.New("arbiter audit unreadable")
	}
	return decodeArbiterRecord(b, repo, pr, head)
}

func (m *MirrorGoalAudit) SaveArbiter(r ArbiterAuditRecord) error {
	if err := m.Local.SaveArbiter(r); err != nil {
		return err
	}
	// Mirror the record the volume kept: the first record of a head stands.
	kept, ok, err := m.Local.Arbiter(r.Repository, r.PullRequest, r.Head)
	if err == nil && ok {
		err = m.Bucket.SaveArbiter(kept)
	}
	m.mirror(err)
	return nil
}

func (m *MirrorGoalAudit) Arbiter(repo string, pr int, head string) (ArbiterAuditRecord, bool, error) {
	return m.Local.Arbiter(repo, pr, head)
}

func (s *BucketGoalAudit) arbiterSuspended(ctx context.Context) (bool, error) {
	body, err := s.store.Get(ctx, "state/arbiter-suspended")
	if errors.Is(err, errObjectNotFound) {
		return false, nil // The notice worker has not been activated.
	}
	if err != nil {
		return true, err
	}
	switch string(body) {
	case "true":
		return true, nil
	case "false":
		return false, nil
	default:
		return true, errors.New("invalid arbiter authority record")
	}
}

func (m *MirrorGoalAudit) arbiterSuspended(ctx context.Context) (bool, error) {
	return m.Bucket.arbiterSuspended(ctx)
}
