package wrapper

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Commands of the pinned Mandoline CLI (`mandoline agent-context`). A
// subcommand outside this set is recorded as "unknown".
var commands = map[string]bool{
	"agent-context": true, "ast": true, "audit": true, "cache": true, "completions": true,
	"config": true, "control-deps": true, "dataflow": true, "debug": true, "deps": true,
	"diff": true, "edit-file": true, "explore": true, "export": true, "feedback": true,
	"find": true, "goto": true, "help": true, "hir-dump": true, "identify": true,
	"image": true, "impact": true, "install-skill": true, "login": true, "logout": true,
	"lsp": true, "mcp": true, "memsafety": true, "mir-dump": true, "note": true,
	"outline": true, "output-schema": true, "pack": true, "points-to": true, "profile": true,
	"query": true, "reach": true, "reduce": true, "reindex": true, "rml": true, "run": true,
	"server": true, "slice": true, "summarize": true, "supplychain": true, "surface": true,
	"taint": true, "whoami": true,
	// Wrapper names for the version and help flags without a subcommand.
	"version": true,
}

// Global options that take a separate value. The parser skips that value
// when it looks for the subcommand.
var valueFlags = map[string]bool{
	"--attest": true, "--base": true, "--budget": true, "--cache-dir": true,
	"--changed-files": true, "--color": true, "--compile-commands": true,
	"--config-file": true, "--define": true, "-D": true, "--deliver": true,
	"--dep-root": true, "--di-bean": true, "--di-component": true, "--di-inject": true,
	"--exclude": true, "--expand": true, "--feature": true, "--granularity": true,
	"--head": true, "--http-client": true, "--include": true, "--lang": true,
	"--log-file": true, "--max-depth": true, "--max-file-size": true,
	"--max-results": true, "--max-taint-processed": true, "--max-tokens": true,
	"--min-confidence": true, "--no-feature": true, "--output": true, "-o": true,
	"--page": true, "--page-size": true, "--processes": true, "--profile": true,
	"--profiling": true, "--profiling-dir": true, "--project-root": true, "-C": true,
	"--remote": true, "--route-annotation": true, "--sort": true,
	"--summary-registry": true, "--threads": true, "-j": true, "--timeout": true,
	"--undef": true, "-U": true, "--workspace-scope": true, "-c": true, "--loc": true,
}

var (
	longFlag  = regexp.MustCompile(`^--[a-z][a-z0-9-]{0,39}$`)
	shortFlag = regexp.MustCompile(`^-[A-Za-z]{1,3}$`)
	fileLike  = regexp.MustCompile(`\.([A-Za-z0-9]{1,6})(:\d+){0,2}$`)
	tokenSafe = regexp.MustCompile(`[^a-z0-9_-]+`)
)

// Extensions recorded as themselves; any other file-like path is "other".
var extensions = map[string]string{
	"go": ".go", "py": ".py", "ts": ".ts", "tsx": ".tsx", "js": ".js", "jsx": ".jsx",
	"rs": ".rs", "bzl": ".bzl", "bazel": ".bzl", "yaml": ".yaml", "yml": ".yaml",
	"java": ".java", "rb": ".rb", "c": ".c", "h": ".c", "cc": ".cpp", "cpp": ".cpp",
	"hpp": ".cpp", "sql": ".sql", "sh": ".sh",
}

// invocation is what the wrapper reads from the arguments. It holds flag
// names and enums only: never flag values or positional arguments, except
// the project root, which only the hygiene checks use.
type invocation struct {
	subcommand  string   // a commands key, "unknown", or "slice" by default
	action      string   // the second-level subcommand, if it is a known word
	firstToken  string   // the raw first positional argument; never logged
	flagNames   []string // sorted, unique, names only
	configKeys  []string // keys of -c KEY=VALUE options
	projectRoot string   // the -C value, or ""
	targetExt   string
	quiet       bool
}

func parseArgs(args []string) invocation {
	inv := invocation{targetExt: "none"}
	flags := map[string]bool{}
	var positional []string
	sawOther := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			positional = append(positional, args[i+1:]...)
			break
		}
		if len(arg) < 2 || arg[0] != '-' || isNumber(arg) {
			positional = append(positional, arg)
			continue
		}
		name, value, inline := strings.Cut(arg, "=")
		if longFlag.MatchString(name) || shortFlag.MatchString(name) {
			flags[name] = true
		}
		switch name {
		case "--quiet", "-q":
			inv.quiet = true
		case "--help", "-h":
			if inv.subcommand == "" && len(positional) == 0 {
				inv.subcommand = "help"
			}
		case "--version", "-V":
			if len(positional) == 0 {
				inv.subcommand = "version"
			}
		}
		if !valueFlags[name] || inline {
			if inline {
				inv.note(name, value)
			}
			continue
		}
		if i+1 < len(args) {
			i++
			inv.note(name, args[i])
			if ext, ok := extOf(args[i]); ok {
				inv.setExt(ext)
			} else if strings.Contains(args[i], "/") {
				sawOther = true
			}
		}
	}
	if len(positional) > 0 {
		inv.firstToken = positional[0]
	}
	switch {
	case inv.subcommand == "help" || inv.subcommand == "version":
	case len(positional) == 0:
		inv.subcommand = "slice" // Mandoline's default command.
	case commands[positional[0]]:
		inv.subcommand = positional[0]
		if len(positional) > 1 && actionWord(positional[1]) {
			inv.action = positional[1]
		}
	default:
		inv.subcommand = "unknown"
	}
	for _, arg := range positional {
		if ext, ok := extOf(arg); ok {
			inv.setExt(ext)
		} else if strings.Contains(arg, "/") {
			sawOther = true
		}
	}
	if inv.targetExt == "none" && sawOther {
		inv.targetExt = "other"
	}
	inv.flagNames = make([]string, 0, len(flags))
	for name := range flags {
		inv.flagNames = append(inv.flagNames, name)
	}
	slices.Sort(inv.flagNames)
	return inv
}

func (inv *invocation) note(name, value string) {
	switch name {
	case "-C", "--project-root":
		inv.projectRoot = value
	case "-c":
		key, _, _ := strings.Cut(value, "=")
		inv.configKeys = append(inv.configKeys, strings.ToLower(strings.TrimSpace(key)))
	}
}

func (inv *invocation) setExt(ext string) {
	if inv.targetExt == "none" {
		inv.targetExt = ext
	}
}

func extOf(arg string) (string, bool) {
	m := fileLike.FindStringSubmatch(filepath.Base(arg))
	if m == nil {
		return "", false
	}
	ext, ok := extensions[strings.ToLower(m[1])]
	return ext, ok
}

func isNumber(arg string) bool {
	return strings.Trim(arg[1:], "0123456789.") == ""
}

// actionWord reports a second-level subcommand such as "note add".
func actionWord(arg string) bool {
	return len(arg) <= 24 && tokenSafe.ReplaceAllString(arg, "") == arg && arg != ""
}

// rawToken is the sanitized first positional argument, recorded only when
// Mandoline itself rejected it as an unrecognized subcommand.
func rawToken(arg string) string {
	token := tokenSafe.ReplaceAllString(strings.ToLower(arg), "")
	if len(token) > 32 {
		token = token[:32]
	}
	return token
}
