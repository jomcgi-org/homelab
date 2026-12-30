package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/artifacts/pgtest"
)

func testCandidateCI() CandidateCI {
	now := time.Now().UTC().Truncate(time.Microsecond)
	return CandidateCI{
		CandidateCIKey: CandidateCIKey{
			Repository:    "jomcgi-org/homelab",
			MergeBase:     strings.Repeat("a", 40),
			HeadSHA:       strings.Repeat("b", 40),
			TreeSHA:       strings.Repeat("c", 40),
			ProfileDigest: strings.Repeat("d", 64),
		},
		RunnerImageDigest: "sha256:" + strings.Repeat("e", 64),
		AttesterSubject:   "system:serviceaccount:ate-ci:attester",
		PassedAt:          now.Add(-time.Minute),
		ExpiresAt:         now.Add(time.Hour),
	}
}

func TestCandidateCIWriteOnceUntilExpiry(t *testing.T) {
	ctx := context.Background()
	ownerDB := openTestDB(t)
	st := &Store{DB: pgtest.OpenAsRole(t, ownerDB, "factory_v2_artifacts")}
	in := testCandidateCI()

	if _, err := st.GetCandidateCI(ctx, in.CandidateCIKey); !errors.Is(err, ErrNotFound) {
		t.Fatalf("read before the write: %v, want ErrNotFound", err)
	}
	first, created, err := st.PutCandidateCI(ctx, in)
	if err != nil || !created {
		t.Fatalf("first write: created=%v err=%v", created, err)
	}
	if first.Schema != CandidateCISchema || !strings.HasPrefix(first.AttestationID, "cci-") {
		t.Fatalf("first write = %+v", first)
	}
	want := in
	want.Schema, want.AttestationID = first.Schema, first.AttestationID
	if first != want {
		t.Fatalf("first write = %+v, want %+v", first, want)
	}

	// The same image again gives the stored record: a repeat cannot extend it.
	again := in
	again.ExpiresAt = in.ExpiresAt.Add(time.Hour)
	if got, created, err := st.PutCandidateCI(ctx, again); err != nil || created || got != first {
		t.Fatalf("repeat = %+v created=%v err=%v, want the first record", got, created, err)
	}
	other := in
	other.RunnerImageDigest = "sha256:" + strings.Repeat("f", 64)
	if _, _, err := st.PutCandidateCI(ctx, other); !errors.Is(err, ErrConflict) {
		t.Fatalf("other image: %v, want ErrConflict", err)
	}
	if got, err := st.GetCandidateCI(ctx, in.CandidateCIKey); err != nil || got != first {
		t.Fatalf("read = %+v err=%v, want the first record", got, err)
	}

	// Each part of the key counts.
	for name, change := range map[string]func(*CandidateCIKey){
		"repository":     func(k *CandidateCIKey) { k.Repository = "jomcgi-org/other" },
		"merge_base":     func(k *CandidateCIKey) { k.MergeBase = strings.Repeat("0", 40) },
		"head_sha":       func(k *CandidateCIKey) { k.HeadSHA = strings.Repeat("0", 40) },
		"tree_sha":       func(k *CandidateCIKey) { k.TreeSHA = strings.Repeat("0", 40) },
		"profile_digest": func(k *CandidateCIKey) { k.ProfileDigest = strings.Repeat("0", 64) },
	} {
		key := in.CandidateCIKey
		change(&key)
		if _, err := st.GetCandidateCI(ctx, key); !errors.Is(err, ErrNotFound) {
			t.Errorf("other %s: %v, want ErrNotFound", name, err)
		}
	}

	if _, err := ownerDB.ExecContext(ctx, `
		UPDATE factory_v2.candidate_ci
		SET passed_at = now() - interval '2 hours', expires_at = now() - interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetCandidateCI(ctx, in.CandidateCIKey); !errors.Is(err, ErrNotFound) {
		t.Fatalf("read of an expired record: %v, want ErrNotFound", err)
	}
	next, created, err := st.PutCandidateCI(ctx, other)
	if err != nil || !created || next.AttestationID == first.AttestationID || next.RunnerImageDigest != other.RunnerImageDigest {
		t.Fatalf("write after expiry = %+v created=%v err=%v, want a new record", next, created, err)
	}
}

func TestCandidateCIRefusesInvalidInput(t *testing.T) {
	st := &Store{} // The store must refuse before it uses the database.
	for name, change := range map[string]func(*CandidateCI){
		"repository":      func(c *CandidateCI) { c.Repository = "homelab" },
		"short head":      func(c *CandidateCI) { c.HeadSHA = "abc" },
		"upper-case tree": func(c *CandidateCI) { c.TreeSHA = strings.Repeat("C", 40) },
		"merge base":      func(c *CandidateCI) { c.MergeBase = "" },
		"profile digest":  func(c *CandidateCI) { c.ProfileDigest = strings.Repeat("d", 40) },
		"image tag":       func(c *CandidateCI) { c.RunnerImageDigest = "runner:latest" },
		"attester":        func(c *CandidateCI) { c.AttesterSubject = " " },
		"no passed_at":    func(c *CandidateCI) { c.PassedAt = time.Time{} },
		"expiry":          func(c *CandidateCI) { c.ExpiresAt = c.PassedAt },
	} {
		in := testCandidateCI()
		change(&in)
		if _, _, err := st.PutCandidateCI(context.Background(), in); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("%s: %v, want ErrInvalidInput", name, err)
		}
	}
	if _, err := st.GetCandidateCI(context.Background(), CandidateCIKey{}); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("empty key: %v, want ErrInvalidInput", err)
	}
}

func TestCandidateCILeastPrivilege(t *testing.T) {
	ctx := context.Background()
	ownerDB := openTestDB(t)
	artifactsDB := pgtest.OpenAsRole(t, ownerDB, "factory_v2_artifacts")
	if _, _, err := (&Store{DB: artifactsDB}).PutCandidateCI(ctx, testCandidateCI()); err != nil {
		t.Fatal(err)
	}
	if _, err := artifactsDB.ExecContext(ctx, `DELETE FROM factory_v2.candidate_ci`); err == nil {
		t.Error("factory_v2_artifacts can delete an attestation")
	}
	for _, role := range []string{"factory_v2_intsec", "factory_v2_worker", "factory_broker_accounting"} {
		db := pgtest.OpenAsRole(t, ownerDB, role)
		for _, q := range []string{
			`SELECT attestation_id FROM factory_v2.candidate_ci`,
			`UPDATE factory_v2.candidate_ci SET expires_at = now() + interval '1 year'`,
			`DELETE FROM factory_v2.candidate_ci`,
			`INSERT INTO factory_v2.candidate_ci SELECT * FROM factory_v2.candidate_ci`,
		} {
			if _, err := db.ExecContext(ctx, q); err == nil || !strings.Contains(err.Error(), "permission denied") {
				t.Errorf("role %s on %q: %v, want permission denied", role, q, err)
			}
		}
	}
}
