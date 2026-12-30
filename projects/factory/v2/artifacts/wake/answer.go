// Package wake has the two parts of an event-driven wait for a turn or a review
// slot (RFC 5, REV-5): the Hub that wakes a waiter, and the rule that says which
// blobs of a resident turn answer a request. factory-artifacts and its worker
// clients share this rule, so they agree on when a wait ends.
package wake

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
)

// ResidentEnv turns on the resident mode of turn-agent (RFC 2 section 3.4).
const ResidentEnv = "TURN_AGENT_RESIDENT"

// Resident reports whether the environment of an assignment asks for a resident
// actor.
func Resident(env map[string]string) bool {
	on, _ := strconv.ParseBool(env[ResidentEnv])
	return on
}

// Blob is one blob that factory-artifacts recorded for a turn.
type Blob struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
}

var manifest = regexp.MustCompile(`^(wakes/[0-9]{4,}/)manifest\.json$`)

// Prefix returns the directory of a wake, such as wakes/0001/, when name is the
// manifest of that wake. A resident turn-agent uploads this manifest as the last
// blob of the wake. It makes no POST /v1/commit, which would end the grant.
func Prefix(name string) (string, bool) {
	m := manifest.FindStringSubmatch(name)
	if m == nil {
		return "", false
	}
	return m[1], true
}

// latest returns the manifest of the last committed wake.
func latest(blobs []Blob) (Blob, bool) {
	var last Blob
	for _, b := range blobs {
		// A number with more digits is a later wake.
		if _, ok := Prefix(b.Name); ok && b.SHA256 != "" &&
			(len(b.Name) > len(last.Name) || len(b.Name) == len(last.Name) && b.Name > last.Name) {
			last = b
		}
	}
	return last, last.Name != ""
}

// forRequest returns the manifest of the wake that carried a request. The
// turn-agent uploads the marker wakes/NNNN/request-MMMM before that manifest.
func forRequest(blobs []Blob, request int) (Blob, bool) {
	marker := fmt.Sprintf("request-%04d", request)
	for _, b := range blobs {
		dir, ok := Prefix(b.Name)
		if ok && b.SHA256 != "" && slices.ContainsFunc(blobs, func(m Blob) bool { return m.Name == dir+marker }) {
			return b, true
		}
	}
	return Blob{}, false
}

// Answer returns the wake that ends the wait for request, and whether the actor
// stays for a later one. A turn-agent without markers answers only the first
// request, with its last wake. resident says that the assignment asks for a
// resident actor.
func Answer(blobs []Blob, resident bool, request int) (answer Blob, stays, ok bool) {
	if request > 0 {
		if answer, ok = forRequest(blobs, request); ok || request > 1 {
			return answer, ok, ok
		}
	}
	if !resident {
		return Blob{}, false, false
	}
	answer, ok = latest(blobs)
	return answer, false, ok
}
