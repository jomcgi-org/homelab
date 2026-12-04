// Package telemetry is the contract between the Mandoline wrapper and
// factory-broker: one Event per call, with enum fields only (HOME-1461).
package telemetry

import (
	"errors"
	"slices"
)

// Path is the broker route. The egress gateway injects the actor JWT for
// the broker origin, on Authorization for Codex actors and on x-api-key for
// Claude actors.
const Path = "/v1/telemetry/mandoline"

// MaxBytes bounds an encoded Event.
const MaxBytes = 512

// Roles are the actor roles. Every role except "coder" runs read-only.
var Roles = []string{"coder", "reviewer", "planner", "fable", "arbiter", "mythos", "intsec", "unknown"}

// Subcommands of the pinned Mandoline CLI (`mandoline agent-context`), plus
// "version" for the bare version flag and "unknown" for anything else.
var Subcommands = []string{
	"agent-context", "ast", "audit", "cache", "completions", "config", "control-deps",
	"dataflow", "debug", "deps", "diff", "edit-file", "explore", "export", "feedback",
	"find", "goto", "help", "hir-dump", "identify", "image", "impact", "install-skill",
	"login", "logout", "lsp", "mcp", "memsafety", "mir-dump", "note", "outline",
	"output-schema", "pack", "points-to", "profile", "query", "reach", "reduce",
	"reindex", "rml", "run", "server", "slice", "summarize", "supplychain", "surface",
	"taint", "whoami", "version", "unknown",
}

// Outcomes are the wrapper's error classes. "parse_warning" is legacy:
// older wrappers send it for a successful call with a WARN line on stderr,
// and the broker counts it as "ok" with Warning set. Newer wrappers send
// "ok" and set Warning.
var Outcomes = []string{
	"ok", "empty_result", "unknown_cmd", "unknown_flag", "parse_warning", "timeout", "blocked", "error",
}

// Langs are target languages by file extension, plus "none" and "other".
var Langs = []string{
	"go", "py", "ts", "tsx", "js", "jsx", "rs", "bzl", "yaml", "java", "rb", "c", "cpp",
	"sql", "sh", "none", "other",
}

// Event is one call. It never holds source, symbols, paths, flag values or
// prompt text.
type Event struct {
	Role        string `json:"role"`
	Subcommand  string `json:"subcommand"`
	Outcome     string `json:"outcome"`
	Lang        string `json:"lang"`
	DurationMS  int64  `json:"duration_ms"`
	StdoutBytes int64  `json:"stdout_bytes"`
	EmptyResult bool   `json:"empty_result"`
	// Warning marks a call whose Mandoline run logged a WARN line, such as
	// a file it could not parse anywhere in the indexed checkout. It does
	// not change Outcome.
	Warning bool `json:"warning,omitempty"`
	// Scoped marks a call that narrowed its target with a file path,
	// --lang, --include, or a subdirectory -C/--project-root.
	Scoped bool `json:"scoped,omitempty"`
}

// Validate rejects any field outside its enum or range.
func (e Event) Validate() error {
	switch {
	case !slices.Contains(Roles, e.Role):
		return errors.New("role")
	case !slices.Contains(Subcommands, e.Subcommand):
		return errors.New("subcommand")
	case !slices.Contains(Outcomes, e.Outcome):
		return errors.New("outcome")
	case !slices.Contains(Langs, e.Lang):
		return errors.New("lang")
	case e.DurationMS < 0 || e.DurationMS > 24*3600*1000:
		return errors.New("duration_ms")
	case e.StdoutBytes < 0:
		return errors.New("stdout_bytes")
	case e.EmptyResult && e.Outcome != "empty_result":
		return errors.New("empty_result")
	}
	return nil
}
