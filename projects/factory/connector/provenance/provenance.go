// Package provenance defines the run records that the broker accepts from a
// reviewer (projects/factory/broker/usage). Only factory v1 sent them.
package provenance

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
)

// Record holds the inputs of one agent run.
type Record struct {
	Model           string `json:"model"`
	ReasoningEffort string `json:"reasoningEffort"`
	Arm             string `json:"arm"`
	BaseSHA         string `json:"baseSHA"`
	PromptHash      string `json:"promptHash"`
	TaskClass       string `json:"taskClass"`
}

func (r Record) Validate() error {
	if strings.TrimSpace(r.Model) == "" || strings.TrimSpace(r.ReasoningEffort) == "" || strings.TrimSpace(r.Arm) == "" {
		return errors.New("run provenance requires model, reasoningEffort and arm")
	}
	sha, err := hex.DecodeString(r.BaseSHA)
	if err != nil || len(sha) != 20 {
		return errors.New("run provenance requires a commit SHA")
	}
	hash, err := hex.DecodeString(r.PromptHash)
	if err != nil || len(hash) != sha256.Size {
		return errors.New("run provenance requires a SHA-256 prompt hash")
	}
	if strings.TrimSpace(r.TaskClass) == "" {
		return errors.New("run provenance requires task class")
	}
	return nil
}
