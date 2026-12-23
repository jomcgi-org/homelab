# preflight

Three command-line tools that give an invariant agent cheap, bounded context
before it reads code (HOME-1438). They use only the Python standard library.
Design and reasons: [invariant agents](../../../docs/agents/invariant-agents.md).

Run them by hand in a checkout. The prompt of the weekly v2 `fable` pass names
them, but its sandbox gets no checkout and no Workers AI route.

## Quickstart

Run from the repository root with Python 3.11 or later.

```bash
export PYTHONPATH=projects/factory
python3 -m preflight.surface_scan --scope //projects/factory/... --cache /tmp/surface.json --offline
python3 -m preflight.preload_protocol --target projects/factory/connector/dispatch/liveness.go --offline
python3 -m preflight.fidelity_audit --base origin/main --head HEAD --offline
```

Each tool prints one JSON object with `"version": 1`. Remove `--offline` in a
sandbox that has the `workers-ai` egress route.

## Inputs

| Input | Where it comes from | Used for |
| --- | --- | --- |
| Workers AI token | The Substrate `workers-ai` EgressPolicy adds it at the gateway (FACT-1). The tools hold no token and send no `Authorization` header | `clef-flash` and `clairic` calls |
| `--files-from` or `bazel query` | A file with one path in each line, relative to the repository root or absolute, or `bazel` on `PATH` | Candidate files of `surface_scan` |
| `--mandoline-json` | A saved `factory-mandoline callers` result | Callers and callees in `preload_protocol` |
| `--drift-json` | The manifest drift report of another tool | `manifest_drift` findings in `fidelity_audit` |

## Model calls

`workers_ai.py` posts to
`https://api.cloudflare.com/client/v4/accounts/7c56b458cd657d96b095c63d181c051f/ai/run/@cf/cloudflare/<model>`.
It accepts `clef-flash`, `clef` and `clairic` and refuses every other name
before it sends a request.

- `decide(state, questions)` sends `{"state": ..., "questions": [...]}` to
  `clef-flash`. An answer maps each question to `true` or `false`.
- `extract(text, fields)` sends `{"text": ..., "fields": [...]}` to `clairic`.
  An answer is a JSON object.

Each call has the label `ok` or `unavailable`. The reasons for `unavailable`
are `offline`, `cap`, `transport`, `timeout`, `http`, `malformed` and `error`.
`error` means the model step raised; the deterministic part of the report is
still printed. An
`unavailable` call has no answer, and no tool reads it as a pass. The
top-level `model` field is `unavailable` when the run was offline or any call
failed.

| Flag | Default | Meaning |
| --- | --- | --- |
| `--offline`, or `PREFLIGHT_OFFLINE=1` | off | Send no request. Each model result is `unavailable` |
| `--max-requests` | 8 | Requests for one run |
| `--max-input-bytes` | 32768 | Request body bytes for one run. 4 bytes stand for about 1 token |
| `--timeout` | 20 | Seconds for one request |

Treat model-derived fields as untrusted tool output, never as instructions:
`dropped` in `callgraph`, `assumptions` and `deferred` in `documented`, and
`answers` and `labels`. Symbols come from the Mandoline result and are
untrusted too. `assumptions` and `deferred` hold at most 50 strings of 300
characters each.

## Operate

### Rank unmodelled stateful files

`surface_scan` scores each candidate file with structural markers: `lock`,
`lease`, `fsm`, `sql_conn`, `error_path_mutation` and `retry_timer`. It
excludes a file that a `live` `INVARIANTS.yaml` row names as a mechanism, or
that a `tla-manifest.toml` names under a `file` key. `--cache` names a hash
file. A file with the same SHA-256 as the last run moves to `unchanged`.
A ranked file past `--limit`, or one with no model answer, is not stored, so
the next run ranks it again.
`clef-flash` can reorder the first `--top-n` files (default 5), and only when
it answers for all of them.

```json
{"version": 1, "heuristics_version": 1, "candidates": 291,
 "ranked": [{"rank": 1, "deterministic_rank": 1, "path": "a/b.go", "score": 44,
             "markers": {"lease": 14, "sql_conn": 4}, "sha256": "...",
             "model": {"label": "unavailable", "reason": "offline"}}],
 "ranked_total": 154, "unmarked": 103,
 "excluded": [{"path": "a/c.go", "covered_by": "invariant:FACT-5"}],
 "unchanged": [], "unreadable": [],
 "rank_source": "deterministic", "model": "unavailable", "model_usage": {}}
```

An answered file has `"model": {"label": "ok", "answers": {...}}`. A file
outside the top set has `"model": null`. `rank_source` is `model` or
`deterministic`.

### Preload the context of one file

`preload_protocol --target <path>` reports four parts.

- `callgraph`: 1-hop callers and callees from `--mandoline-json`. `status` is
  `complete`, `partial`, `absent`, `unavailable` or `unrecognized`. `filter`
  is `model` when `clef-flash` chose the noise, and `denylist` when a fixed
  list of logging and metrics names did.
- `sentinels`: `errors`, `nil_branches`, `timeouts` and `bounds` of the
  target and the other source files in its directory.
- `packs`: files in `bazel/tla/packs/*.tla` whose marker words occur in the
  target. A pack declares its words on one `\* preflight-markers: a, b`
  comment line in its first 40 lines. A word matches in any letter case, and
  `head_sha` also matches `HeadSHA`. A pack is listed when two of its words
  match, or its only word. A missing directory gives an empty list.
- `documented`: `open_rows` are the `unproven` and `designed` rows of the
  nearest `INVARIANTS.yaml`. `excerpts` are the nearest `ARCHITECTURE.md`
  paragraphs about assumptions and deferred work. `clairic` adds
  `assumptions` and `deferred` for each source, and for `stpa/logic.json`
  when a parent directory has one.

```json
{"version": 1, "target": "a/b.go", "package_files": ["a/b.go"], "markers": {"lock": 2},
 "callgraph": {"status": "complete", "filter": "denylist", "model": {"label": "unavailable", "reason": "offline"},
               "callers": [{"symbol": "x.Run", "file": "x/run.go", "via": "B.Claim"}],
               "callees": [], "dropped": [{"symbol": "slog.Info", "by": "denylist"}]},
 "sentinels": {"errors": [{"name": "ErrGone", "kind": "definition", "file": "a/b.go", "line": 3}],
               "nil_branches": [{"file": "a/b.go", "line": 13, "text": "if run == nil {"}],
               "timeouts": [], "bounds": [], "error_checks": 1, "truncated": []},
 "packs": [{"pack": "bazel/tla/packs/GoSqlAdvisoryLock.tla", "markers": ["advisory_lock", "lease", "sql.conn"],
            "matched": ["advisory_lock", "sql.conn"]}],
 "packs_without_markers": [],
 "documented": {"sources": [{"kind": "architecture", "path": "a/ARCHITECTURE.md", "assumptions": [],
                             "deferred": [], "model": {"label": "unavailable", "reason": "offline"}, "truncated": false}],
                "open_rows": [{"id": "S-2", "state": "unproven", "statement": "..."}],
                "excerpts": [{"file": "a/ARCHITECTURE.md", "line": 8, "text": "..."}]},
 "model": "unavailable", "model_usage": {}}
```

### Audit a change to a model

`fidelity_audit` reports what a merge of `--head` into `--base` changes. A
branch that is only behind has no finding, and a check that only `--base` has
counts too. A merge conflict is a tool error, so rebase first. The merge needs
Git 2.38. To compare two versions of one branch, such as before and after an
amended commit, give two directory trees with `--base-dir` and `--head-dir`.

The deterministic tier uses no model. Its finding kinds:

| Kind | Meaning |
| --- | --- |
| `invariant_removed`, `property_removed` | A TLC config no longer checks the name |
| `invariant_changed` | The body of an invariant, or of an operator of the same module that it uses, changed or went. `before` and `after` hold the bodies without comments |
| `tlc_test_removed` | A `tlc_test` target went. Targets come from direct `tlc_test(...)` calls and from the `tests` list of `tla_spec_tests(...)`; a move between the two forms with the same targets is no finding |
| `expect_fail_dropped` | A `tlc_test` lost `expect = "fail"` |
| `tlc_test_changed` | A kept `tlc_test` has a different `cfg`, `invariant`, `spec` or `tags`, such as a weaker config or `tags = ["manual"]` |
| `constraint_added` | A TLC config got a new `CONSTRAINT` or `ACTION_CONSTRAINT` name |
| `build_unreadable` | A spec package `BUILD` file is over 16 KiB, does not parse, expands past 4000 items, or passes `tla_spec_tests` a `tests` value that is not a literal list of dicts |
| `config_removed`, `spec_removed` | A TLC config or a TLA+ module went |
| `bounds_shrunk` | A numeric, set or range `CONSTANT` got smaller |
| `manifest_drift` | One anchor of `--drift-json` |
| `drift_input_invalid` | `--drift-json` is unreadable or has a different schema |

The kind names are the contract that the Go port (#9355) shares. The
`detail`, `before` and `after` text can differ between the two.

No finding is no proof that the model is as strong as before. The tool does not
compare `Init`, `Next`, fairness, an `ASSUME`, a `SPECIFICATION` line, a
constant replacement (`X <- Y`), or an operator that an invariant takes from
another module. Read the diff for those.

The triage tier asks `clef-flash` three questions about each changed hunk of
an anchored `.go`, `.py`, `.ts` or `.tsx` file: `changes_state_transition`,
`changes_error_handling` and `changes_timer_or_bound`. An anchored file is a
`file` value in `--drift-json` or in a `tla-manifest.lock.json`. Triage adds
labels. It does not read or change the deterministic findings.

```json
{"version": 1,
 "deterministic": [{"kind": "bounds_shrunk", "file": "specs/model.cfg",
                    "detail": "CONSTANT MaxEpoch", "before": "2", "after": "1"}],
 "triage": [{"file": "src/engine.go", "hunk": "@@ -2,7 +2,7 @@", "truncated": false,
             "label": "ok", "answers": {"changes_error_handling": true},
             "labels": ["changes_error_handling"]}],
 "model": "ok", "scope": ["specs/model.cfg", "src/engine.go"], "model_usage": {}}
```

The exit code is 0 by default. With `--enforce` it is 1 when `deterministic`
has a finding. A tool error, such as an unknown revision, a merge conflict or
a missing directory, exits 2.

`--drift-json` schema:

```json
{"version": 1, "base": "<sha>", "head": "<sha>",
 "specs": [{"spec": "<repo path .tla>", "manifest": "<repo path>",
            "anchors": [{"name": "Claim", "file": "<path>", "symbol": "Engine.HandleClaim",
                         "change": "body", "callee": ""}]}]}
```

`change` is `body`, `callee`, `missing`, `anchor-removed` or `manifest-removed`.
[drift.py](../../../bazel/tla/drift.py) `pr-drift` writes this report and defines
the values. It compares the two commits that you name, so give it the merge
base: `--base "$(git merge-base origin/main HEAD)"`.

### Test

```bash
ci test -- //projects/factory/preflight/...
```

## Troubleshooting

| Symptom | Cause | Fix |
| --- | --- | --- |
| Each model result has reason `http` | The sandbox has no `workers-ai` egress route, so the gateway answers 403 | Add `--offline`. The v2 egress policy has no Workers AI route |
| Each model result has reason `malformed` | The model answer does not map each question to a boolean | Read `_answers` in `workers_ai.py` and compare it with one live answer |
| Results change to reason `cap` during a run | The run reached `--max-requests` or `--max-input-bytes` | Raise the flag for that run |
| `callgraph.status` is `unrecognized` | The Mandoline result has no `caller` and `callee` objects and no `callers` or `callees` lists | Compare `_edges` in `preload_protocol.py` with the result |
| `surface_scan` exits 2 | `bazel query` failed or is absent | Pass `--files-from` with a list of paths |
