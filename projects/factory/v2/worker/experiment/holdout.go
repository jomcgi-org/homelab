// invariant: HOME-2849-1

package experiment

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"

	"github.com/jomcgi/homelab/projects/factory/v2/evaluation"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/conflict"
)

const (
	holdoutID  = "replay-holdout"
	holdoutPin = "holdout.sha256"
)

var holdoutName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// PutHoldout checks the archive before the first write. The ledger also
// refuses a different body if another operator wins the race.
func PutHoldout(ctx context.Context, store Ledger, name string, raw []byte) (string, error) {
	if !holdoutName.MatchString(name) {
		return "", errors.New("invalid holdout name")
	}
	if !validHoldout(raw, maxReplayPRs) {
		return "", errors.New("invalid replay holdout package")
	}
	object := name + ".tar"
	if _, err := store.GetExperimentObject(ctx, holdoutID, object); err == nil {
		return "", fmt.Errorf("%s already exists", object)
	} else if !errors.Is(err, conflict.ErrNotFound) {
		return "", fmt.Errorf("cannot check %s", object)
	}
	if err := store.PutExperimentObject(ctx, holdoutID, object, raw); err != nil {
		return "", fmt.Errorf("cannot store %s", object)
	}
	return digest(raw), nil
}

// validHoldout checks the container made by make_holdout.py without extracting
// files or returning diagnostics from private data. The runner owns scoring
// and checks the case identities against the bundle and the public split.
func validHoldout(raw []byte, maxPRs int) bool {
	// make_holdout.py writes USTAR blocks and two zero end blocks.
	const block = 512
	if len(raw) > evaluation.MaxHoldoutBytes || len(raw)%block != 0 {
		return false
	}
	var meta struct {
		Schema string `json:"schema"`
		Limit  *int   `json:"max_control_false_blocks"`
	}
	var manifest struct {
		Schema, Repository string
		Notes              []string
		Cases              []struct {
			PR                       int
			File, SHA256, Base, Head string
		}
	}
	seen := map[string]bool{}
	fixtures := map[string]string{}
	src := bytes.NewBuffer(raw)
	r := tar.NewReader(src)
	for {
		h, err := r.Next()
		if err == io.EOF {
			break
		}
		if err != nil || h.Format != tar.FormatUSTAR || seen[h.Name] || h.Linkname != "" || h.Size > int64(src.Len())-2*block {
			return false
		}
		seen[h.Name] = true
		if h.Typeflag == tar.TypeDir && (h.Name == "fixtures/" || h.Name == "fixtures") && h.Size == 0 {
			continue
		}
		if h.Typeflag != tar.TypeReg || h.Size <= 0 {
			return false
		}
		// Skip the large bundle after its signature. Only the runner uses it.
		if h.Name == "replay-cases.bundle" {
			const signature = "# v2 git bundle\n"
			var header [len(signature)]byte
			if _, err := io.ReadFull(r, header[:]); err != nil || string(header[:]) != signature {
				return false
			}
			continue
		}
		data := make([]byte, h.Size)
		if _, err := io.ReadFull(r, data); err != nil {
			return false
		}
		switch h.Name {
		case "package.json":
			if evaluation.DecodeStrict(data, &meta) != nil || meta.Schema != "reviewer_replay_holdout_v1" || meta.Limit == nil || *meta.Limit < 0 {
				return false
			}
		case "cases.json", "rubrics.json":
			want := byte('[')
			if h.Name == "rubrics.json" {
				want = '{'
			}
			if !json.Valid(data) || bytes.TrimSpace(data)[0] != want {
				return false
			}
		case "fixtures/manifest.json":
			if evaluation.DecodeStrict(data, &manifest) != nil || manifest.Schema != "reviewer_replay_fixture_v1" {
				return false
			}
		default:
			var f struct{ PR int }
			if len(fixtures) >= maxPRs || json.Unmarshal(data, &f) != nil || f.PR <= 0 || h.Name != fmt.Sprintf("fixtures/%d.json", f.PR) {
				return false
			}
			fixtures[h.Name] = digest(data)
		}
	}
	if !seen["package.json"] || !seen["cases.json"] || !seen["rubrics.json"] || !seen["replay-cases.bundle"] ||
		len(fixtures) < 2 || len(fixtures) != len(manifest.Cases) || len(bytes.Trim(src.Bytes(), "\x00")) != 0 {
		return false
	}
	for _, entry := range manifest.Cases {
		name := "fixtures/" + entry.File
		if entry.File != fmt.Sprintf("%d.json", entry.PR) || entry.SHA256 == "" || fixtures[name] != entry.SHA256 {
			return false
		}
		delete(fixtures, name)
	}
	return true
}

func (a *Activities) readHoldout(ctx context.Context, h *HoldoutConfig) ([]byte, error) {
	name := h.Name + ".tar"
	raw, err := a.object(ctx, holdoutID, name)
	if err != nil {
		return nil, fmt.Errorf("cannot read %s/%s", holdoutID, name)
	}
	if len(raw) == 0 {
		return nil, fault(InvalidContract, fmt.Errorf("missing %s/%s", holdoutID, name))
	}
	return raw, nil
}

func (a *Activities) pinHoldout(ctx context.Context, expID string, h *HoldoutConfig) error {
	raw, err := a.readHoldout(ctx, h)
	if err != nil {
		return err
	}
	if !validHoldout(raw, h.MaxPRs) {
		return fault(InvalidContract, fmt.Errorf("invalid package or too many reviews in %s/%s.tar", holdoutID, h.Name))
	}
	// A retry must pin identical bytes. Unlike putOnce, a conflict is fatal.
	err = a.Ledger.PutExperimentObject(ctx, expID, holdoutPin, []byte(digest(raw)))
	if conflict.IsConflict(err) {
		return fault(InvalidContract, fmt.Errorf("changed package %s/%s.tar", holdoutID, h.Name))
	}
	return err
}
