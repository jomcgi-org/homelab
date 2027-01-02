# Gate 1 mutation audit

Use this command to find changes that an offline Go or Rust experiment would
accept. Run it from a clean checkout with the matching oracle layer unpacked
outside the checkout. Put the Bazel outputs `mutation-audit` and `mutator` on
`PATH`.

```sh
mutation-audit --oracle-root /tmp/layer --format json projects/example/experiment.yaml
```

The layer root contains `opt/`. Omit `--oracle-root` when the gates already
live under `/opt`. Use `--root` for a different checkout. Paths in the
contract and the path to the contract start at that root.

The Go runner reads `correctness_gate` and runs its checks in order under
`/bin/sh`. Only use trusted contracts and layers. The runner copies files
and limits process time. It does not sandbox arbitrary shell commands.
Run it in an offline evaluator or a Bazel test for network isolation.

The runner takes a snapshot of regular files, excluding Git metadata and
symlinks. It runs the unchanged tree first. Each check gets a fresh copy
of the candidate, just as it does in the evaluator. The checks share
`correctness_gate.timeout_s`. The runner never runs Gate 2.

## Choose the mutations

The Rust `mutator` uses tree-sitter for both languages. It needs only the
source bytes. The oracle supplies the compiler and dependencies, so no gate
needs Cargo, Bazel or a network connection.

- In `editable_paths`, `*` stays within one path segment and `**` matches zero
  or more segments. The runner rejects a pattern that matches no files.
  `immutable_paths` protects files and whole directories, including overlaps.
  Go test files, formal specs and the experiment evaluator stay protected.
- The mutator changes comparisons, boolean and arithmetic operators, and
  conditions. It shifts integer literals by one in both directions and drops
  early returns. It skips imports, comments, strings, Rust macro token trees
  and items under `#[cfg(test)]` or `#[test]`.
- The runner orders edits by file, byte range, mutation and replacement.
  Use `--max-mutants 20` for a repeatable prefix. Use `--time-limit 5m` to
  bound gate time after the baseline. The number completed can vary with
  machine speed. An interrupted mutant counts as `not_run`.

## Read the report

Text is the default. Both formats give each editable Go or Rust file's
counts and individual edits. Lines and byte columns start at one.

| Status | Meaning |
| --- | --- |
| `killed` | A check failed or timed out. The report names that check. |
| `surviving` | All checks passed on an unreviewed change. |
| `accepted` | All checks passed and the reviewed list explains why. |
| `not_compiled` | A check reported a build failure. |
| `not_run` | The count or time limit stopped the audit before a verdict. |

The existing gates return the same exit code for compiler and test failures.
The runner recognizes Go compiler locations, Go build failures and rustc
error diagnostics in the first 64 KiB of output. A new gate can use exit 65
to identify a compile failure explicitly.

Use `--accepted projects/example/accepted.yaml` to supply a reviewed list.
Copy each exact `id` from the report and add a reason. The ID includes a
digest of the source at that position and the replacement.

```yaml
- id: "less.go:3:11:comparison:5252636dad2fb468"
  reason: The caller checks that the two inputs differ before it calls less.
```

Exit 1 means a mutant survived without an entry, or an entry matched no
survivor. The latter includes killed and unrun mutants. Exit 2 means the
audit failed. Examples include an invalid contract, a failed or timed out
baseline and exit 70 for an oracle from another tree. Otherwise the
command exits 0. Check `not_run` before you claim full coverage.

## Add a Bazel test

In the contract's `evaluator/BUILD`, pass the source inputs of `gate_test`,
the contract and the packed layer. Include any extra inputs that the gate
reads, such as `//:go.mod`. The macro unpacks the layer once and stages
the named files at their repository paths.

```starlark
load("//projects/factory/v2/mutation-audit:audit.bzl", "mutation_audit_test")

mutation_audit_test(
    name = "mutation_audit_test",
    srcs = ORACLE_INPUTS + ["//projects/example:editable"],
    contract = "//projects/example:experiment.yaml",
    layer = ":layer",
)
```

The macro also accepts `accepted` (a file label), `format`, `max_mutants`
and `time_limit`. Set `shard_count` to split the ordered edits across Bazel
shards in turn. Each shard runs the baseline and reports only its own edits.
Sum the counts across shards. The mutant limit applies to the whole list.
Each shard gets its own time limit. Outside Bazel, use `--shard-count N`
and `--shard-index I` for each index from 0 through N minus one.

The [Rust fixture](BUILD) uses a layer with rustc. The
[Go fixture](go_fixture_test.sh) first leaves out the equal-input case,
then adds it to kill the surviving comparison.

```sh
ci test -- //projects/factory/v2/mutation-audit:all
```
