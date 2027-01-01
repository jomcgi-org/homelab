// Command mutation-audit runs the offline Gate 1 checks on one edit at a time.
package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	killed      = "killed"
	surviving   = "surviving"
	accepted    = "accepted"
	notCompiled = "not_compiled"
	notRun      = "not_run"
)

// The mutator receives only one source. It cannot select another path.
type edit struct {
	Start, End        int
	Kind, Replacement string
}

func enumerate(program string, f source) ([]edit, error) {
	cmd := exec.Command(program, filepath.Ext(f.path)[1:])
	cmd.Stdin = bytes.NewReader(f.data)
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	var edits []edit
	if err := json.Unmarshal(out, &edits); err != nil {
		return nil, err
	}
	for _, e := range edits {
		if e.Start < 0 || e.Start >= e.End || e.End > len(f.data) || e.Kind == "" || string(f.data[e.Start:e.End]) == e.Replacement {
			return nil, fmt.Errorf("invalid %s edit at bytes %d..%d", e.Kind, e.Start, e.End)
		}
	}
	slices.SortFunc(edits, func(a, b edit) int {
		return cmp.Or(cmp.Compare(a.Start, b.Start), cmp.Compare(a.End, b.End), strings.Compare(a.Kind, b.Kind), strings.Compare(a.Replacement, b.Replacement))
	})
	return slices.Compact(edits), nil
}

type mutant struct {
	ID       string `json:"id"`
	Line     int    `json:"line"`
	Column   int    `json:"column"`
	Mutation string `json:"mutation"`
	Before   string `json:"before"`
	After    string `json:"after"`
	Status   string `json:"status"`
	Check    string `json:"check,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

func (e edit) describe(f source) mutant {
	prefix := f.data[:e.Start]
	line := bytes.Count(prefix, []byte{'\n'}) + 1
	start := bytes.LastIndexByte(prefix, '\n') + 1
	column := e.Start - start + 1
	suffix, _, _ := bytes.Cut(f.data[e.End:], []byte{'\n'})
	// Bind an exception to this exact source site and replacement.
	site := string(f.data[start : e.End+len(suffix)])
	sum := sha256.Sum256([]byte(site + "\x00" + e.Replacement))
	id := fmt.Sprintf("%s:%d:%d:%s:%x", f.path, line, column, e.Kind, sum[:8])
	return mutant{ID: id, Line: line, Column: column, Mutation: e.Kind, Before: string(f.data[e.Start:e.End]), After: e.Replacement, Status: notRun}
}

type fileReport struct {
	Path    string         `json:"path"`
	Counts  map[string]int `json:"counts"`
	Mutants []mutant       `json:"mutants"`
}

type report struct {
	Files     []fileReport `json:"files"`
	Unmatched []exception  `json:"unmatched"`
}

func (r report) failed() bool {
	return len(r.Unmatched) > 0 || slices.ContainsFunc(r.Files, func(f fileReport) bool { return f.Counts[surviving] > 0 })
}

func (r report) print(w io.Writer, format string) error {
	if format == "json" {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		enc.SetEscapeHTML(false)
		return enc.Encode(r)
	}
	var out strings.Builder
	for _, file := range r.Files {
		fmt.Fprint(&out, file.Path)
		for _, status := range []string{killed, surviving, accepted, notCompiled, notRun} {
			fmt.Fprintf(&out, " %s=%d", status, file.Counts[status])
		}
		fmt.Fprintln(&out)
		for _, m := range file.Mutants {
			fmt.Fprintf(&out, "  %s %s %q -> %q", m.Status, m.ID, m.Before, m.After)
			if m.Check != "" {
				fmt.Fprintf(&out, " check=%q", m.Check)
			}
			if m.Reason != "" {
				fmt.Fprintf(&out, " reason=%q", m.Reason)
			}
			fmt.Fprintln(&out)
		}
	}
	for _, e := range r.Unmatched {
		fmt.Fprintf(&out, "unmatched %s reason=%q\n", e.ID, e.Reason)
	}
	_, err := io.WriteString(w, out.String())
	return err
}

type options struct {
	root, contract, oracle, exceptions, mutator, format string
	limit                                               int
	shardIndex, shardCount                              int
	budget                                              time.Duration
}

func audit(o options) (report, error) {
	r := report{Unmatched: []exception{}}
	root, err := os.OpenRoot(o.root)
	if err != nil {
		return r, err
	}
	defer root.Close()
	c, err := loadContract(root, o.contract)
	if err != nil {
		return r, err
	}
	exceptions, err := loadExceptions(root, o.exceptions)
	if err != nil {
		return r, err
	}
	tree, err := capture(root, c)
	if err != nil {
		return r, err
	}
	tmp, err := outsideTempDir(o.root)
	if err != nil {
		return r, err
	}
	if o.oracle != "" {
		o.oracle, err = filepath.Abs(o.oracle)
		if err != nil {
			return r, err
		}
	}

	ctx := context.Background()
	if _, _, err := c.Gate.run(ctx, tmp, o.oracle, candidate{tree: tree}); err != nil {
		return r, fmt.Errorf("unchanged tree: %w", err)
	}
	if o.budget > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, o.budget)
		defer cancel()
	}
	ordinal := 0
	for _, f := range tree.editable {
		edits, err := enumerate(o.mutator, f)
		if err != nil {
			return r, fmt.Errorf("%s: %w", f.path, err)
		}
		fr := fileReport{Path: f.path, Mutants: []mutant{}, Counts: map[string]int{killed: 0, surviving: 0, accepted: 0, notCompiled: 0, notRun: 0}}
		for _, e := range edits {
			m := e.describe(f)
			index := ordinal
			ordinal++
			if index%o.shardCount != o.shardIndex {
				// Only the owning shard checks this exception. A stale ID
				// that no edit produces stays unmatched on every shard.
				delete(exceptions, m.ID)
				continue
			}
			if (o.limit < 0 || index < o.limit) && ctx.Err() == nil {
				data := slices.Replace(slices.Clone(f.data), e.Start, e.End, []byte(e.Replacement)...)
				status, check, err := c.Gate.run(ctx, tmp, o.oracle, candidate{tree, f.path, data})
				switch {
				case errors.Is(err, context.DeadlineExceeded):
					// A budget expiry leaves this candidate unjudged.
				case err != nil:
					return r, fmt.Errorf("%s: %w", m.ID, err)
				default:
					m.Status, m.Check = status, check
					if reason, ok := exceptions[m.ID]; ok && status == surviving {
						m.Status, m.Reason = accepted, reason
						delete(exceptions, m.ID)
					}
				}
			}
			fr.Counts[m.Status]++
			fr.Mutants = append(fr.Mutants, m)
		}
		r.Files = append(r.Files, fr)
	}
	for id, reason := range exceptions {
		r.Unmatched = append(r.Unmatched, exception{id, reason})
	}
	slices.SortFunc(r.Unmatched, func(a, b exception) int { return strings.Compare(a.ID, b.ID) })
	return r, nil
}

func outsideTempDir(root string) (string, error) {
	canonical := func(path string) (string, error) {
		abs, err := filepath.Abs(path)
		if err != nil {
			return "", err
		}
		return filepath.EvalSymlinks(abs)
	}
	base, err := canonical(root)
	if err != nil {
		return "", err
	}
	tmp, err := canonical(os.TempDir())
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(base, tmp)
	if err != nil || filepath.IsLocal(rel) {
		return "", errors.New("set TMPDIR outside the source tree")
	}
	return tmp, nil
}

func run(args []string, out io.Writer) (int, error) {
	var o options
	flags := flag.NewFlagSet("mutation-audit", flag.ContinueOnError)
	flags.StringVar(&o.root, "root", cmp.Or(os.Getenv("BUILD_WORKSPACE_DIRECTORY"), "."), "source tree root")
	flags.StringVar(&o.oracle, "oracle-root", "", "unpacked layer containing opt/")
	flags.StringVar(&o.exceptions, "accepted", "", "repository-relative YAML list of reviewed survivors")
	flags.StringVar(&o.mutator, "mutator", "mutator", "path to the tree-sitter executable")
	flags.StringVar(&o.format, "format", "text", "text or json")
	flags.IntVar(&o.limit, "max-mutants", -1, "number to run (-1 for all)")
	flags.IntVar(&o.shardIndex, "shard-index", 0, "zero-based shard index")
	flags.IntVar(&o.shardCount, "shard-count", 1, "number of shards")
	flags.DurationVar(&o.budget, "time-limit", 0, "time for mutants after the baseline, e.g. 5m (0 for unlimited)")
	flags.Usage = func() {
		fmt.Fprintln(flags.Output(), "usage: mutation-audit [options] path/to/experiment.yaml")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0, nil
		}
		return 2, err
	}
	if flags.NArg() != 1 || o.limit < -1 || o.budget < 0 || o.shardIndex < 0 || o.shardIndex >= o.shardCount ||
		(o.format != "text" && o.format != "json") {
		flags.Usage()
		return 2, errors.New("invalid arguments")
	}
	o.contract = flags.Arg(0)
	r, err := audit(o)
	if err != nil {
		return 2, err
	}
	if err := r.print(out, o.format); err != nil {
		return 2, err
	}
	if r.failed() {
		return 1, nil
	}
	return 0, nil
}

func main() {
	code, err := run(os.Args[1:], os.Stdout)
	if err != nil {
		fmt.Fprintln(os.Stderr, "mutation-audit:", err)
	}
	os.Exit(code)
}
