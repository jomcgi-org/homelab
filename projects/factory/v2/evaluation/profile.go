package evaluation

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
)

const ProfileSchema = "cachegrind_profile_v1"

// ProfileSummary contains per-operation costs. The totals include the tail
// outside the two lists of hot spots.
type ProfileSummary struct {
	Schema         string            `json:"schema"`
	TotalEstCycles float64           `json:"total_est_cycles"`
	TotalIR        float64           `json:"total_ir"`
	TotalL1Misses  float64           `json:"total_l1_misses"`
	TotalLLMisses  float64           `json:"total_ll_misses"`
	Functions      []ProfileFunction `json:"functions"`
	Lines          []ProfileLine     `json:"lines"`
}

type ProfileFunction struct {
	Name      string  `json:"name"`
	File      string  `json:"file"`
	EstCycles float64 `json:"est_cycles"`
	IR        float64 `json:"ir"`
	L1Misses  float64 `json:"l1_misses"`
	LLMisses  float64 `json:"ll_misses"`
	Pct       float64 `json:"pct"`
}

type ProfileLine struct {
	File      string  `json:"file"`
	Line      int     `json:"line"`
	Fn        string  `json:"fn"`
	EstCycles float64 `json:"est_cycles"`
	Pct       float64 `json:"pct"`
}

// ParseProfile reads the optional, single profile line of one benchmark run.
func ParseProfile(output []byte) (*ProfileSummary, error) {
	var profile *ProfileSummary
	for line := range bytes.Lines(output) {
		line = bytes.TrimSuffix(line, []byte("\n"))
		raw, ok := bytes.CutPrefix(line, []byte("PROFILE_JSON "))
		if !ok {
			continue
		}
		if profile != nil || len(line) > 16<<10 {
			return nil, errors.New("repeated or oversized PROFILE_JSON line")
		}
		profile = new(ProfileSummary)
		// v2 also rejects duplicate keys, invalid UTF-8 and non-finite numbers.
		if err := json.Unmarshal(raw, profile, json.RejectUnknownMembers(true)); err != nil {
			return nil, fmt.Errorf("PROFILE_JSON: %w", err)
		}
		if profile.Schema != ProfileSchema || len(profile.Functions) > 40 || len(profile.Lines) > 40 || !completeProfile(raw, profile) {
			return nil, errors.New("invalid PROFILE_JSON schema or list size")
		}
		if min(profile.TotalEstCycles, profile.TotalIR, profile.TotalL1Misses, profile.TotalLLMisses) < 0 {
			return nil, errors.New("negative PROFILE_JSON total")
		}
		for _, f := range profile.Functions {
			if min(f.EstCycles, f.IR, f.L1Misses, f.LLMisses, f.Pct) < 0 || f.Pct > 100 {
				return nil, errors.New("invalid PROFILE_JSON function costs")
			}
		}
		for _, l := range profile.Lines {
			if l.Line < 0 || min(l.EstCycles, l.Pct) < 0 || l.Pct > 100 {
				return nil, errors.New("invalid PROFILE_JSON line costs")
			}
		}
	}
	return profile, nil
}

// The typed decoder rejects extra and repeated members, but accepts missing
// and null values as zeros. Every member of v1 is required.
func completeProfile(raw []byte, p *ProfileSummary) bool {
	// The root and each function have seven members. Each line has five.
	want := 7 + 7*len(p.Functions) + 5*len(p.Lines)
	dec := jsontext.NewDecoder(bytes.NewReader(raw))
	for {
		if dec.PeekKind() == jsontext.KindEndObject {
			_, n := dec.StackIndex(dec.StackDepth()) // counts names and values
			want -= int(n / 2)
		}
		token, err := dec.ReadToken()
		if err != nil {
			return err == io.EOF && want == 0
		}
		if token.Kind() == jsontext.KindNull {
			return false
		}
	}
}
